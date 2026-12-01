package main

import (
	"fmt"
	"image"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thebanri/limoni-voice/internal/engine"
	"github.com/thebanri/limoni-voice/internal/p2p"
	"github.com/thebanri/limoni/core/cell"
	"github.com/thebanri/limoni/core/driver"
	"github.com/thebanri/limoni/core/terminal"
	"github.com/thebanri/limoni/layout"
	"github.com/thebanri/limoni/widgets"
)

type RoomMessage struct {
	Timestamp time.Time
	Sender    string
	SenderID  string
	Text      string
	IsChat    bool
	IsSelf    bool
	MediaID   string      // a picture or sound sent in the chat: a click opens it
	Preview   image.Image // a picture's preview, shown under it once decoded
}

type RoomView struct {
	mu                     sync.Mutex
	StartTime              time.Time
	ToastMsg               string
	ToastTimer             int
	Logs                   []string
	Messages               []RoomMessage
	ChatInputState         *widgets.TextInputState
	IsChatFocused          bool
	ChatScrollOffset       int // screen lines above the newest, not messages
	chatMaxScroll          int // the most ChatScrollOffset can be, from the last draw (-1: not drawn yet)
	chatPageRows           int // message rows the chat panel shows
	chatLineCount          int // screen lines of the chat at the last draw, and their width
	chatLineWidth          int
	lineCache              map[lineCacheKey][]roomDisplayLine // each message's wrapped lines, from the last draw
	lineCacheMu            sync.Mutex
	lastClickMessage       string    // the message clicked last, for a double click
	lastClickAt            time.Time // and when
	UnreadChatCount        int
	chatHistory            []string
	historyIndex           int
	savedCurrentChat       string
	IsCompactMode          bool
	OnLeave                func()
	OnOpenTestModal        func()
	OnOpenScreenShareModal func()
	OnSendChat             func(text string)
	OnSendFile             func(filePath string)
	OnSendClipboardImage   func() // /file with no path: the image on the clipboard
	OnSendCode             func(title, code string)
	OnLockRoom             func(pin string)
	OnUnlockRoom           func()
	OnSetPeerVolume        func(target string, vol float64)
	OnAdjustPeerVolume     func(peerID string, delta float64)
	OnOpenEditor           func(filePath string)
	OnOpenFolder           func(dirPath string)
	OnOpenMedia            func(id string)
	OnOpenInvite           func(link string)
	OnCopyInvite           func()
	OnToggleKnock          func()
	OnKickMember           func(target string, ban bool)
	OnTriggerHop           func()
	OnChangeNick           func(newNick string)
	OnTriggerMute          func()
	OnTriggerDeafen        func()
	OnTriggerSFX           func()
	LastStageArea          cell.Rect
	stageTiles             map[string]*stageTile // the stage's stream tiles, by member
	pointer                atomic.Uint32         // the mouse's cell, x<<16 | y, for hover
	LastLogArea            cell.Rect
	// ChatHeight is the footer's inner height the user chose by dragging its top border or
	// with the chat panel's ▲/▼ buttons (0 = default). Render keeps it within the window.
	ChatHeight        int
	ChatWidth         int       // the chat's percent of the footer width, dragged at its left border (0 = default)
	chatResizing      int       // resizeNone, resizeHeight or resizeWidth
	lastFooterArea    cell.Rect // the footer as last drawn; empty in the mini HUD
	lastRoomArea      cell.Rect
	lastResizeButtons cell.Rect
	SelectionActive   bool
	SelectionDragging bool
	SelectionStartX   int
	SelectionStartY   int
	SelectionEndX     int
	SelectionEndY     int
	SelectedText      string
	renderedLines     []renderedChatLine
}

type renderedChatChar struct {
	X uint16
	Y uint16
	R rune
}

type renderedChatLine struct {
	RowY           uint16
	StartX         uint16
	EndX           uint16
	Chars          []renderedChatChar
	IsContinuation bool
	Glue           string
	RawMessage     string
	CopyText       string
	ClickURL       string
}

func NewRoomView() *RoomView {
	return &RoomView{
		StartTime:      time.Now(),
		Logs:           make([]string, 0),
		Messages:       make([]RoomMessage, 0, 64),
		ChatInputState: widgets.NewTextInputState(),
		chatHistory:    make([]string, 0, 32),
		renderedLines:  make([]renderedChatLine, 0, 64),
		chatMaxScroll:  -1,
	}
}

// cleanFilePath turns a path as people paste it into one the file system takes: Explorer's
// "Copy as path" and a file dragged into Windows Terminal wrap it in quotes, some terminals
// drop a file:// URL, and a shell user writes ~ for home.
func cleanFilePath(p string) string {
	p = strings.TrimSpace(p)
	if len(p) >= 2 && (p[0] == '"' || p[0] == '\'') && p[len(p)-1] == p[0] {
		p = p[1 : len(p)-1]
	}
	if rest, ok := strings.CutPrefix(p, "file://"); ok {
		if u, err := url.PathUnescape(rest); err == nil {
			rest = u
		}
		// file:///C:/x on Windows, file:///home/x elsewhere
		if len(rest) > 2 && rest[0] == '/' && rest[2] == ':' {
			rest = rest[1:]
		}
		p = filepath.FromSlash(rest)
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[1:])
		}
	}
	return p
}

func (r *RoomView) AddLog(msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	ts := now.Format("15:04:05")
	formatted := fmt.Sprintf("[%s] %s", ts, msg)
	r.Logs = append(r.Logs, formatted)
	if len(r.Logs) > 200 {
		r.Logs = r.Logs[len(r.Logs)-100:]
	}
	r.Messages = append(r.Messages, RoomMessage{
		Timestamp: now,
		Text:      msg,
		IsChat:    false,
	})
	if len(r.Messages) > 300 {
		r.Messages = r.Messages[len(r.Messages)-200:]
	}
}

func (r *RoomView) AddChatMessage(nickname string, senderID string, text string, isSelf bool, ts time.Time) {
	r.addChatMessage(nickname, senderID, text, "", isSelf, ts)
}

// AddMediaMessage shows a picture or sound file as a chat message (label, e.g. "/image a.png")
// that opens it when clicked.
func (r *RoomView) AddMediaMessage(nickname, senderID, label, mediaID string, isSelf bool) {
	r.addChatMessage(nickname, senderID, label, mediaID, isSelf, time.Time{})
}

func (r *RoomView) addChatMessage(nickname, senderID, text, mediaID string, isSelf bool, ts time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ts.IsZero() {
		ts = time.Now()
	}
	formattedTs := ts.Format("15:04:05")
	dispName := nickname
	if isSelf {
		dispName = "You"
	}
	r.Logs = append(r.Logs, fmt.Sprintf("[%s] %s: %s", formattedTs, dispName, text))
	if len(r.Logs) > 200 {
		r.Logs = r.Logs[len(r.Logs)-100:]
	}
	r.Messages = append(r.Messages, RoomMessage{
		Timestamp: ts,
		Sender:    nickname,
		SenderID:  senderID,
		Text:      text,
		IsChat:    true,
		IsSelf:    isSelf,
		MediaID:   mediaID,
	})
	if len(r.Messages) > 300 {
		r.Messages = r.Messages[len(r.Messages)-200:]
	}
	if !r.IsChatFocused && !isSelf {
		r.UnreadChatCount++
	}
	if isSelf {
		r.ChatScrollOffset = 0 // what you send shows; others' messages leave a scrolled view alone
	}
}

// SetPointer notes where the mouse is, for what it hovers.
func (r *RoomView) SetPointer(x, y uint16) { r.pointer.Store(uint32(x)<<16 | uint32(y)) }

func (r *RoomView) pointerAt() (x, y uint16) {
	p := r.pointer.Load()
	return uint16(p >> 16), uint16(p)
}

// SetMediaPreview shows a picture's preview under its message.
func (r *RoomView) SetMediaPreview(mediaID string, img image.Image) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.Messages {
		if r.Messages[i].MediaID == mediaID {
			r.Messages[i].Preview = img
		}
	}
}

// AddChatHistory places messages sent before we joined among the ones shown, by time, so
// a member who comes in later reads the conversation so far. Ones already shown are skipped.
func (r *RoomView) AddChatHistory(entries []p2p.ChatEntry, localID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range entries {
		ts := e.Timestamp
		text, mediaID := chatDisplay(e.Text)
		if slices.ContainsFunc(r.Messages, func(m RoomMessage) bool {
			return m.IsChat && m.SenderID == e.SenderID && m.Text == text && m.Timestamp.UnixMilli() == ts.UnixMilli()
		}) {
			continue
		}
		i := sort.Search(len(r.Messages), func(i int) bool { return r.Messages[i].Timestamp.After(ts) })
		r.Messages = slices.Insert(r.Messages, i, RoomMessage{
			Timestamp: ts,
			Sender:    e.Nickname,
			SenderID:  e.SenderID,
			Text:      text,
			IsChat:    true,
			IsSelf:    e.SenderID == localID,
			MediaID:   mediaID,
		})
		if !r.IsChatFocused {
			r.UnreadChatCount++
		}
	}
	if len(r.Messages) > 300 {
		r.Messages = r.Messages[len(r.Messages)-200:]
	}
}

func (r *RoomView) SetChatFocused(focused bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.IsChatFocused = focused
	if focused {
		r.UnreadChatCount = 0
		r.historyIndex = len(r.chatHistory)
		r.savedCurrentChat = ""
	}
}

func (r *RoomView) HistoryUp() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.chatHistory) == 0 {
		return
	}
	if r.historyIndex == len(r.chatHistory) {
		r.savedCurrentChat = r.ChatInputState.Value()
	}
	if r.historyIndex > 0 {
		r.historyIndex--
		r.ChatInputState.SetValue(r.chatHistory[r.historyIndex])
	}
}

func (r *RoomView) HistoryDown() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.chatHistory) == 0 || r.historyIndex >= len(r.chatHistory) {
		return
	}
	r.historyIndex++
	if r.historyIndex < len(r.chatHistory) {
		r.ChatInputState.SetValue(r.chatHistory[r.historyIndex])
	} else {
		r.ChatInputState.SetValue(r.savedCurrentChat)
	}
}

func (r *RoomView) SendCurrentChat() {
	r.mu.Lock()
	text := strings.TrimSpace(r.ChatInputState.Value())
	if text == "" {
		r.mu.Unlock()
		return
	}
	r.ChatInputState.SetValue("")
	r.ChatScrollOffset = 0 // sending shows the newest lines
	r.chatHistory = append(r.chatHistory, text)
	if len(r.chatHistory) > 100 {
		r.chatHistory = r.chatHistory[len(r.chatHistory)-50:]
	}
	r.historyIndex = len(r.chatHistory)
	r.savedCurrentChat = ""

	// Slash commands
	if strings.HasPrefix(text, "/") {
		parts := strings.Fields(text)
		cmd := strings.ToLower(parts[0])
		switch cmd {
		case "/clear", "/c":
			r.Messages = make([]RoomMessage, 0, 64)
			r.Logs = make([]string, 0)
			r.ToastMsg = "Chat & room logs cleared"
			r.ToastTimer = 60
			r.mu.Unlock()
			return

		case "/help", "/?":
			r.Messages = append(r.Messages, RoomMessage{
				Timestamp: time.Now(),
				Text:      "Commands: /invite, /knock, /copy <text>, /vol [user] [0-200], /send [path], /image <path>, /sound <path>, /music [name path], /player [folder], /rename <name>, /code <snippet>, /folder, /lock [pin], /unlock, /history [on|off], /limit [2-10], /kick <user>, /ban <user>, /compact, /mute, /deafen, /sfx, /hop, /nick <name>, /clear",
				IsChat:    false,
			})
			r.mu.Unlock()
			return

		case "/copy", "/cp", "/kopyala":
			if len(parts) < 2 {
				r.Messages = append(r.Messages, RoomMessage{
					Timestamp: time.Now(),
					Text:      "📋 Usage: /copy <text_to_copy> (e.g. /copy 192.168.1.50:9000 or /copy git clone ...)",
					IsChat:    false,
				})
				r.mu.Unlock()
				return
			}
			rawCopyText := strings.TrimSpace(strings.TrimPrefix(text, parts[0]))
			if rawCopyText == "" {
				r.mu.Unlock()
				return
			}
			formattedMsg := fmt.Sprintf("📋 [Copy: %s]", rawCopyText)
			onSend := r.OnSendChat
			r.mu.Unlock()
			if onSend != nil {
				onSend(formattedMsg)
			}
			return

		case "/kick", "/ban":
			if len(parts) < 2 {
				r.Messages = append(r.Messages, RoomMessage{
					Timestamp: time.Now(),
					Text:      "Usage: " + cmd + " <user> (host only; /ban also keeps them out while the room is open)",
					IsChat:    false,
				})
				r.mu.Unlock()
				return
			}
			kick := r.OnKickMember
			r.mu.Unlock()
			if kick != nil {
				kick(strings.Join(parts[1:], " "), cmd == "/ban")
			}
			return

		case "/knock", "/kapi":
			toggle := r.OnToggleKnock
			r.mu.Unlock()
			if toggle != nil {
				toggle()
			}
			return

		case "/invite", "/davet":
			copyInvite := r.OnCopyInvite
			r.mu.Unlock()
			if copyInvite != nil {
				copyInvite()
			}
			return

		case "/folder", "/downloads", "/files", "/dir":
			openFolderCb := r.OnOpenFolder
			r.mu.Unlock()
			if openFolderCb != nil {
				openFolderCb(p2p.GetLimoniTransfersDir())
			} else {
				_ = OpenPath(p2p.GetLimoniTransfersDir())
			}
			return

		case "/vol", "/volume":
			if len(parts) < 2 {
				r.Messages = append(r.Messages, RoomMessage{
					Timestamp: time.Now(),
					Text:      "Usage: /vol <user> <0-200> (e.g. /vol alice 150) or /vol <0-200>",
					IsChat:    false,
				})
				r.mu.Unlock()
				return
			}
			var target string
			var volVal int
			var err error
			if len(parts) == 2 {
				volVal, err = strconv.Atoi(parts[1])
				if err != nil {
					target = strings.TrimPrefix(parts[1], "@")
					volVal = 100
				}
			} else {
				target = strings.TrimPrefix(parts[1], "@")
				volVal, err = strconv.Atoi(parts[2])
				if err != nil {
					r.Messages = append(r.Messages, RoomMessage{
						Timestamp: time.Now(),
						Text:      "Invalid volume percentage. Use 0 - 200.",
						IsChat:    false,
					})
					r.mu.Unlock()
					return
				}
			}
			if volVal < 0 {
				volVal = 0
			} else if volVal > 200 {
				volVal = 200
			}
			setPeerVol := r.OnSetPeerVolume
			r.mu.Unlock()
			if setPeerVol != nil {
				setPeerVol(target, float64(volVal)/100.0)
			}
			return

		case "/send", "/file", "/image":
			if len(parts) < 2 {
				if sendImage := r.OnSendClipboardImage; sendImage != nil {
					r.mu.Unlock()
					go sendImage()
					return
				}
				r.Messages = append(r.Messages, RoomMessage{
					Timestamp: time.Now(),
					Text:      "Usage: /send <file_path> (e.g. /send ./main.go)",
					IsChat:    false,
				})
				r.mu.Unlock()
				return
			}
			filePath := cleanFilePath(strings.TrimPrefix(text, parts[0]))
			sendFileCb := r.OnSendFile
			r.mu.Unlock()
			if sendFileCb != nil {
				go sendFileCb(filePath)
			}
			return

		case "/code", "/paste":
			if len(parts) < 2 {
				r.Messages = append(r.Messages, RoomMessage{
					Timestamp: time.Now(),
					Text:      "Usage: /code <snippet_or_file> (e.g. /code main.go or /code fmt.Println(\"hi\"))",
					IsChat:    false,
				})
				r.mu.Unlock()
				return
			}
			rawSnippet := strings.TrimSpace(strings.TrimPrefix(text, parts[0]+" "))
			sendCodeCb := r.OnSendCode
			r.mu.Unlock()
			if sendCodeCb != nil {
				// Check if rawSnippet is a path to an existing local file
				trimmedPath := cleanFilePath(rawSnippet)
				if fi, err := os.Stat(trimmedPath); err == nil && !fi.IsDir() {
					if content, err := os.ReadFile(trimmedPath); err == nil {
						go sendCodeCb(filepath.Base(trimmedPath), string(content))
						return
					}
				}

				// Infer file extension from snippet content
				title := "snippet.txt"
				if strings.Contains(rawSnippet, "package ") || strings.Contains(rawSnippet, "func ") {
					title = "snippet.go"
				} else if strings.Contains(rawSnippet, "def ") || strings.Contains(rawSnippet, "import ") {
					title = "snippet.py"
				} else if strings.Contains(rawSnippet, "#include") {
					title = "snippet.c"
				} else if strings.Contains(rawSnippet, "function") || strings.Contains(rawSnippet, "const ") || strings.Contains(rawSnippet, "let ") {
					title = "snippet.js"
				} else if strings.Contains(rawSnippet, "<html>") || strings.Contains(rawSnippet, "</div>") {
					title = "snippet.html"
				}

				go sendCodeCb(title, rawSnippet)
			}
			return

		case "/lock":
			var pin string
			if len(parts) >= 2 {
				pin = parts[1]
			}
			lockCb := r.OnLockRoom
			r.mu.Unlock()
			if lockCb != nil {
				lockCb(pin)
			}
			return

		case "/unlock":
			unlockCb := r.OnUnlockRoom
			r.mu.Unlock()
			if unlockCb != nil {
				unlockCb()
			}
			return

		case "/compact", "/hud", "/mini":
			newVal := ToggleCompactHUD()
			r.IsCompactMode = newVal
			if newVal {
				r.ToastMsg = "Compact HUD Mode Enabled"
			} else {
				r.ToastMsg = "Full UI Restored"
			}
			r.ToastTimer = 90
			r.mu.Unlock()
			return

		case "/mute", "/m":
			if len(parts) >= 2 {
				sub := strings.ToLower(parts[1])
				if sub == "sfx" || sub == "sound" || sub == "chat" {
					sfxCb := r.OnTriggerSFX
					r.mu.Unlock()
					if sfxCb != nil {
						sfxCb()
					}
					return
				} else if sub == "deafen" || sub == "all" {
					deafenCb := r.OnTriggerDeafen
					r.mu.Unlock()
					if deafenCb != nil {
						deafenCb()
					}
					return
				}
			}
			muteCb := r.OnTriggerMute
			r.mu.Unlock()
			if muteCb != nil {
				muteCb()
			}
			return

		case "/deafen", "/d":
			deafenCb := r.OnTriggerDeafen
			r.mu.Unlock()
			if deafenCb != nil {
				deafenCb()
			}
			return

		case "/sound", "/sfx":
			if cmd == "/sound" && len(parts) > 1 { // /sound <path> sends a sound file; alone it toggles the effects
				sendFileCb := r.OnSendFile
				r.mu.Unlock()
				if sendFileCb != nil {
					go sendFileCb(cleanFilePath(strings.TrimPrefix(text, parts[0])))
				}
				return
			}
			sfxCb := r.OnTriggerSFX
			r.mu.Unlock()
			if sfxCb != nil {
				sfxCb()
			}
			return

		case "/hop":
			hopCb := r.OnTriggerHop
			r.ToastMsg = "[SECURITY] Port hop triggered"
			r.ToastTimer = 90
			r.mu.Unlock()
			if hopCb != nil {
				go hopCb()
			}
			return
		case "/nick":
			if len(parts) >= 2 {
				newNick := strings.Join(parts[1:], " ")
				changeNick := r.OnChangeNick
				r.ToastMsg = fmt.Sprintf("Nickname changed to %s", newNick)
				r.ToastTimer = 90
				r.mu.Unlock()
				if changeNick != nil {
					go changeNick(newNick)
				}
				return
			}
			r.Messages = append(r.Messages, RoomMessage{
				Timestamp: time.Now(),
				Text:      "⚠️ Usage: /nick <new_name>",
				IsChat:    false,
			})
			r.mu.Unlock()
			return
		}
	}

	onSend := r.OnSendChat
	r.mu.Unlock()

	if onSend != nil {
		onSend(text)
	}
}

func (r *RoomView) ScrollChat(delta int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ChatScrollOffset += delta
	if r.ChatScrollOffset < 0 {
		r.ChatScrollOffset = 0
	}
	// The limit is in screen lines: one long message (a pasted log) wraps into many, so
	// capping at the message count stopped the scroll a few lines up.
	if r.chatMaxScroll >= 0 && r.ChatScrollOffset > r.chatMaxScroll {
		r.ChatScrollOffset = r.chatMaxScroll
	}
}

// ScrollChatPage scrolls the chat by one panel height, pages up for dir > 0.
func (r *RoomView) ScrollChatPage(dir int) {
	r.mu.Lock()
	page := max(1, r.chatPageRows-1) // one line of context stays
	r.mu.Unlock()
	if dir < 0 {
		page = -page
	}
	r.ScrollChat(page)
}

func (r *RoomView) SetToast(msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ToastMsg = msg
	r.ToastTimer = 90 // ~3 seconds at 30 FPS
}

func (r *RoomView) Update() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ToastTimer > 0 {
		r.ToastTimer--
		if r.ToastTimer == 0 {
			r.ToastMsg = ""
		}
	}
}

// minGridHeight is the least room the member grid needs before the room falls back to
// the mini HUD.
const minGridHeight = 4

func (r *RoomView) Render(frame *terminal.Frame, area cell.Rect, node *p2p.P2PNode, audio *engine.AudioEngine) {
	r.mu.Lock()
	r.lastFooterArea, r.lastResizeButtons = cell.Rect{}, cell.Rect{} // set again when drawn
	r.mu.Unlock()
	if r.IsCompactMode || GetCompactHUD() || area.Height <= 6 {
		r.renderCompactHUD(frame, area, node, audio)
		return
	}

	// The controls wrap onto as many rows as the width needs; the footer grows to fit
	// them, spaced out when there is room and packed when the terminal is short. The chat
	// shares the footer, so its height is the one the user picked when there is one.
	items := r.controlItems(node, audio)
	var ctrlWidth int
	r.mu.Lock()
	footerInner, chatPct := r.ChatHeight, r.ChatWidth
	r.mu.Unlock()
	if cols := footerSplit(cell.NewRect(area.X, 0, area.Width, 3), chatPct); len(cols) == 2 {
		ctrlWidth = int(controlsArea(cols[0]).Width)
	}
	if footerInner <= 0 {
		footerInner = defaultFooterRowsFor(area)
	}
	fl := layoutFlow(items, ctrlWidth, footerGap, 3)
	rows := len(fl.rows)
	footerInner = max(footerInner, rows+(rows-1)*flowSpacing(rows, footerInner))
	if limit := maxFooterRows(area); footerInner > limit {
		footerInner = max(limit, rows, minFooterRows)
	}
	if int(area.Height)-3-(footerInner+2) < minGridHeight {
		r.renderCompactHUD(frame, area, node, audio)
		return
	}

	vSplits := layout.NewFlexLayout(layout.Vertical, 0,
		layout.Fixed(3),                     // Header
		layout.Fill(),                       // 2x2 Participant Cards or Big Stream Stage
		layout.Fixed(uint16(footerInner+2)), // Controls & Mini Logs
	).Split(area)
	if len(vSplits) < 3 {
		return
	}
	r.mu.Lock()
	r.lastFooterArea, r.lastRoomArea = vSplits[2], area
	r.mu.Unlock()

	r.renderHeader(frame, vSplits[0], node)
	// The cards and the stream stage are laid out for more height than a short window
	// leaves them; keep what they draw off their area from spilling over.
	drawClipped(frame, vSplits[1], func() { r.renderGrid(frame, vSplits[1], node, audio) })
	r.renderFooter(frame, vSplits[2], node, audio, items, fl)
}

func (r *RoomView) renderHeader(frame *terminal.Frame, area cell.Rect, node *p2p.P2PNode) {
	theme := CurrentTheme()
	block := widgets.Block{
		Title:         T(" LIMONI VOICE ROOM "),
		Borders:       widgets.BorderAll,
		BorderSymbols: widgets.SymbolsRounded,
		BorderStyle:   cell.Style{Fg: theme.BorderFocused},
		Style:         cell.Style{Bg: theme.HeaderBg},
	}

	inner := block.Inner(area)
	frame.RenderWidget(block, area)
	drawVersionTag(frame, area, block.Title)

	buf := frame.Buffer
	for y := inner.Y; y < inner.Y+inner.Height; y++ {
		for x := inner.X; x < inner.X+inner.Width; x++ {
			buf.SetCell(x, y, cell.Cell{Content: ' ', Style: cell.Style{Bg: theme.HeaderBg}})
		}
	}

	peers := node.GetPeersList()
	totalCount := len(peers) + 1 // +1 for self

	durStr := Tf("Duration: %s", formatDuration(time.Since(r.StartTime)))
	durLen := uint16(len([]rune(durStr)))
	durX := inner.X + inner.Width - durLen - 1

	if inner.Width > durLen+4 {
		buf.SetString(durX, inner.Y, durStr, cell.Style{
			Fg: theme.TextMuted,
			Bg: theme.HeaderBg,
		})
	}

	curX := inner.X + 1
	limitX := durX - 2
	if inner.Width <= durLen+4 {
		limitX = inner.X + inner.Width
	}

	// 1. App Title
	titleStr := "LIMONI VOICE"
	titleLen := uint16(len([]rune(titleStr)))
	if curX+titleLen <= limitX {
		buf.SetString(curX, inner.Y, titleStr, cell.Style{
			Fg:       theme.Accent,
			Bg:       theme.HeaderBg,
			Modifier: cell.ModifierBold,
		})
		curX += titleLen + 2
	}

	// 2. Room Code Badge
	codeBadge := Tf(" Room: %s ", node.RoomCode)
	codeLen := uint16(len([]rune(codeBadge)))
	if curX+codeLen <= limitX {
		buf.SetString(curX, inner.Y, codeBadge, cell.Style{
			Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
			Bg:       theme.Warning,
			Modifier: cell.ModifierBold,
		})
		badgeRect := cell.NewRect(curX, inner.Y, codeLen, 1)
		clickable(frame, badgeRect, func(_ driver.MouseEvent) {
			CopyToClipboard(node.RoomCode)
			r.SetToast(fmt.Sprintf("Room code copied: %s", node.RoomCode))
		})
		curX += codeLen + 2
	}

	// 3. Role Badge
	var roleBadge string
	var roleStyle cell.Style
	if node.IsHost {
		roleBadge = T(" HOST (YOU) ")
		roleStyle = cell.Style{
			Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
			Bg:       theme.Warning,
			Modifier: cell.ModifierBold,
		}
	} else {
		hostName := node.HostNick
		if hostName == "" {
			hostName = T("Host")
		}
		roleBadge = Tf(" MEMBER (Host: %s) ", hostName)
		roleStyle = cell.Style{
			Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
			Bg:       theme.Secondary,
			Modifier: cell.ModifierBold,
		}
	}
	roleLen := uint16(len([]rune(roleBadge)))
	if curX+roleLen <= limitX {
		buf.SetString(curX, inner.Y, roleBadge, roleStyle)
		curX += roleLen + 2
	}

	// 4. Member Count
	countStr := Tf("Members: %d/%d", totalCount, node.RoomLimit())
	countLen := uint16(len([]rune(countStr)))
	if curX+countLen <= limitX {
		buf.SetString(curX, inner.Y, countStr, cell.Style{
			Fg:       theme.Success,
			Bg:       theme.HeaderBg,
			Modifier: cell.ModifierBold,
		})
		curX += countLen + 2
	}

	// 5. Port / Security Badge
	remHop := node.NextHopRemaining()
	var hopMin int
	if remHop > 0 {
		hopMin = int(remHop.Minutes())
	}
	portBadge := Tf(" Port: :%d (%dm) ", node.Port, hopMin)
	portLen := uint16(len([]rune(portBadge)))
	if curX+portLen <= limitX {
		buf.SetString(curX, inner.Y, portBadge, cell.Style{
			Fg:       theme.Accent,
			Bg:       theme.SurfaceBg,
			Modifier: cell.ModifierBold,
		})
		pRect := cell.NewRect(curX, inner.Y, portLen, 1)
		clickable(frame, pRect, func(_ driver.MouseEvent) {
			r.SetToast(fmt.Sprintf("Port Hopping Active: Port :%d (Next in %dm, Epoch %d)", node.Port, hopMin, node.HopEpoch()))
		})
		curX += portLen + 2
	}

	// 6. Lock Status Badge
	if node.IsLocked {
		var lockBadge string
		if node.IsHost && node.RoomPIN != "" {
			lockBadge = Tf(" LOCKED (PIN: %s) ", node.RoomPIN)
		} else {
			lockBadge = T(" LOCKED ")
		}
		lockLen := uint16(len([]rune(lockBadge)))
		if curX+lockLen <= limitX {
			buf.SetString(curX, inner.Y, lockBadge, cell.Style{
				Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
				Bg:       theme.Danger,
				Modifier: cell.ModifierBold,
			})
			lRect := cell.NewRect(curX, inner.Y, lockLen, 1)
			clickable(frame, lRect, func(_ driver.MouseEvent) {
				if node.IsHost {
					node.UnlockRoom()
					r.SetToast("Room unlocked")
				} else {
					r.SetToast("Room is locked by host")
				}
			})
			curX += lockLen + 2
		}
	}

	// 7. Relay Status Badge
	var relayBadge string
	var relayStyle cell.Style
	if node.IsRelayConnected() {
		relayBadge = T(" 🌐 RELAY: CONNECTED ")
		relayStyle = cell.Style{
			Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
			Bg:       theme.Success,
			Modifier: cell.ModifierBold,
		}
	} else if node.LanOnly || node.RelayURL == "" || strings.EqualFold(node.RelayURL, "none") || strings.EqualFold(node.RelayURL, "off") || strings.EqualFold(node.RelayURL, "lan") {
		relayBadge = T(" 🏠 LAN ONLY ")
		relayStyle = cell.Style{
			Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
			Bg:       theme.Secondary,
			Modifier: cell.ModifierBold,
		}
	} else if node.Connecting || node.RelayStatus() == "Connecting..." {
		relayBadge = T(" ⏳ RELAY: CONNECTING... ")
		relayStyle = cell.Style{
			Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
			Bg:       theme.Warning,
			Modifier: cell.ModifierBold,
		}
	} else {
		relayBadge = T(" ⚠ RELAY: OFFLINE (LAN MODE) ")
		relayStyle = cell.Style{
			Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
			Bg:       theme.Danger,
			Modifier: cell.ModifierBold,
		}
	}
	relayLen := uint16(len([]rune(relayBadge)))
	if curX+relayLen <= limitX {
		buf.SetString(curX, inner.Y, relayBadge, relayStyle)
		curX += relayLen + 2
	}
}

func (r *RoomView) renderGrid(frame *terminal.Frame, area cell.Rect, node *p2p.P2PNode, audio *engine.AudioEngine) {
	peers := node.GetPeersList()

	// Find all peers sharing screen in the room
	var streamingPeers []*p2p.PeerInfo
	for _, p := range peers {
		if p.IsSharingScreen {
			streamingPeers = append(streamingPeers, p)
		}
	}

	isStreamActive := (len(streamingPeers) > 0) || node.IsSharingScreen || node.IsWatchingScreen

	// If a screen is being shared, switch to Discord-style Layout (Sidebar Members on Left + Big Stream Stage on Right)
	if isStreamActive {
		fl := layout.NewFlexLayout(layout.Horizontal, 0,
			layout.Percentage(32), // Left: Discord Voice Channel Members
			layout.Percentage(68), // Right: Big Stream Stage
		)
		splits := fl.Split(area)
		if len(splits) >= 2 {
			r.renderSidebarMembers(frame, splits[0], node, audio, peers)
			r.renderStreamStage(frame, splits[1], streamingPeers, node, audio)
			return
		}
	}

	// Classic 2x2 Grid Layout when no screen is shared
	r.renderClassicGrid(frame, area, node, audio, peers)
}

// Room view: the footer with chat input, logs and controls.

package main

import (
	"fmt"
	"strings"

	"github.com/thebanri/limoni-voice/internal/engine"
	"github.com/thebanri/limoni-voice/internal/p2p"
	"github.com/thebanri/limoni-voice/screenshare"
	"github.com/thebanri/limoni/core/cell"
	"github.com/thebanri/limoni/core/driver"
	"github.com/thebanri/limoni/core/terminal"
	"github.com/thebanri/limoni/layout"
	"github.com/thebanri/limoni/widgets"
)

// footerGap is the column gap between control buttons.
const footerGap = 2

// The footer's inner height: the least by default, the least a resize leaves, and a ▲/▼
// step. The chat's share of the footer width: the default and the bounds of a resize.
const (
	defaultFooterRows = 6
	minFooterRows     = 2
	footerResizeStep  = 2

	defaultChatWidth = 58
	minChatWidth     = 30
	maxChatWidth     = 80
)

// defaultFooterRowsFor is the footer height before the user resizes it: about two fifths of
// the room, so a tall window shows more chat, and never less than defaultFooterRows.
func defaultFooterRowsFor(area cell.Rect) int {
	return max(defaultFooterRows, (int(area.Height)-3)*2/5-2)
}

// Resize modes of the footer's borders.
const (
	resizeNone = iota
	resizeHeight
	resizeWidth
)

// maxFooterRows is the tallest footer (inner rows) that leaves the header and the member
// grid their rows in area.
func maxFooterRows(area cell.Rect) int {
	return int(area.Height) - 3 - 2 - minGridHeight
}

// clampChatHeight keeps a chosen footer height within what the last drawn room allows.
// Callers hold r.mu.
func (r *RoomView) clampChatHeight(rows int) int {
	rows = max(rows, minFooterRows)
	if r.lastRoomArea.Height > 0 {
		rows = min(rows, max(maxFooterRows(r.lastRoomArea), minFooterRows))
	}
	return rows
}

// ResizeChat makes the chat panel delta rows taller (or shorter, when negative).
func (r *RoomView) ResizeChat(delta int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cur := r.ChatHeight
	if r.lastFooterArea.Height > 2 {
		cur = int(r.lastFooterArea.Height) - 2 // what is on screen, after any clamping
	} else if cur <= 0 {
		cur = defaultFooterRowsFor(r.lastRoomArea)
	}
	r.ChatHeight = r.clampChatHeight(cur + delta)
}

// StartChatResize begins a resize when (x, y) is on a border of the chat panel that moves:
// the footer's top border (not its ▲/▼ buttons) sets the height, the line between the
// controls and the chat sets the width. It reports whether it began one.
func (r *RoomView) StartChatResize(x, y uint16) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, chat := r.lastFooterArea, r.LastLogArea
	switch {
	case f.Height == 0 || x < f.X || x >= f.X+f.Width || y < f.Y || y >= f.Y+f.Height:
		return false
	case y == f.Y && !r.lastResizeButtons.Contains(x, y):
		r.chatResizing = resizeHeight
	case y > f.Y && chat.Width > 0 && (x == chat.X || x+1 == chat.X):
		r.chatResizing = resizeWidth
	default:
		return false
	}
	return true
}

// DragChatResize moves the border being dragged to (x, y); false when no resize is going on.
func (r *RoomView) DragChatResize(x, y uint16) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch r.chatResizing {
	case resizeHeight:
		if bottom := int(r.lastRoomArea.Y) + int(r.lastRoomArea.Height); int(y) < bottom {
			r.ChatHeight = r.clampChatHeight(bottom - int(y) - 2)
		}
	case resizeWidth:
		if f := r.lastFooterArea; f.Width > 0 {
			right := int(f.X) + int(f.Width)
			r.ChatWidth = clampChatWidth((right - int(x)) * 100 / int(f.Width))
		}
	default:
		return false
	}
	return true
}

// EndChatResize ends a resize and reports whether one was going on.
func (r *RoomView) EndChatResize() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	was := r.chatResizing != resizeNone
	r.chatResizing = resizeNone
	return was
}

func clampChatWidth(pct int) int {
	if pct <= 0 {
		return defaultChatWidth
	}
	return max(minChatWidth, min(pct, maxChatWidth))
}

// footerSplit divides the footer into the controls and the chat panel, which takes chatPct
// percent of the width (0: the default).
func footerSplit(area cell.Rect, chatPct int) []cell.Rect {
	chatPct = clampChatWidth(chatPct)
	return layout.NewFlexLayout(layout.Horizontal, 0,
		layout.Percentage(uint16(100-chatPct)), // controls
		layout.Percentage(uint16(chatPct)),     // chat & room logs
	).Split(area)
}

// controlsArea is where the buttons go inside the controls panel: the block's inner area
// less a column of padding on each side.
func controlsArea(panel cell.Rect) cell.Rect {
	if panel.Width < 5 || panel.Height < 3 {
		return cell.Rect{}
	}
	return cell.NewRect(panel.X+2, panel.Y+1, panel.Width-4, panel.Height-2)
}

func (r *RoomView) renderFooter(frame *terminal.Frame, area cell.Rect, node *p2p.P2PNode, audio *engine.AudioEngine, items []flowItem, fl flowLayout) {
	r.mu.Lock()
	chatPct := r.ChatWidth
	r.mu.Unlock()
	cols := footerSplit(area, chatPct)
	if len(cols) < 2 {
		return
	}

	ctrlArea := cols[0]
	logArea := cols[1]
	theme := CurrentTheme()

	// 1. Controls Panel
	ctrlBlock := widgets.Block{
		Title:         T(" CONTROLS "),
		Borders:       widgets.BorderAll,
		BorderSymbols: widgets.SymbolsRounded,
		BorderStyle:   cell.Style{Fg: theme.Accent},
		Style:         cell.Style{Bg: theme.SurfaceBg},
	}
	frame.RenderWidget(ctrlBlock, ctrlArea)
	ctrlInner := ctrlBlock.Inner(ctrlArea)

	buf := frame.Buffer
	for y := ctrlInner.Y; y < ctrlInner.Y+ctrlInner.Height; y++ {
		for x := ctrlInner.X; x < ctrlInner.X+ctrlInner.Width; x++ {
			buf.SetCell(x, y, cell.Cell{Content: ' ', Style: cell.Style{Bg: theme.SurfaceBg}})
		}
	}
	drawFlow(frame, controlsArea(ctrlArea), items, fl, footerGap)

	// 2. Chat & Room Logs Area
	r.mu.Lock()
	r.LastLogArea = logArea
	isFocused := r.IsChatFocused
	toastMsg := tr(r.ToastMsg)
	messagesCopy := make([]RoomMessage, len(r.Messages))
	copy(messagesCopy, r.Messages)
	r.mu.Unlock()

	blockTitle := T(" CHAT & ROOM LOG ")
	borderStyle := cell.Style{Fg: theme.Border}
	if isFocused {
		blockTitle = T(" CHAT & LOG [Enter: Send | Esc: Exit] ")
		borderStyle = cell.Style{Fg: theme.BorderFocused, Modifier: cell.ModifierBold}
	}

	logBlock := widgets.Block{
		Title:         blockTitle,
		Borders:       widgets.BorderAll,
		BorderSymbols: widgets.SymbolsRounded,
		BorderStyle:   borderStyle,
		Style:         cell.Style{Bg: theme.SurfaceBg},
	}
	frame.RenderWidget(logBlock, logArea)
	logInner := logBlock.Inner(logArea)

	// ▲/▼ on the top border make the chat taller or shorter; the border itself drags.
	const resizeBtns = "[▲][▼]"
	btnX := logArea.X + logArea.Width - 2 - uint16(cell.StringWidth(resizeBtns))
	if int(btnX) > int(logArea.X)+3+cell.StringWidth(blockTitle) {
		btnStyle := cell.Style{Fg: theme.Accent, Bg: theme.SurfaceBg, Modifier: cell.ModifierBold}
		buf.SetString(btnX, logArea.Y, resizeBtns, btnStyle)
		clickable(frame, cell.NewRect(btnX, logArea.Y, 3, 1), func(_ driver.MouseEvent) { r.ResizeChat(footerResizeStep) })
		clickable(frame, cell.NewRect(btnX+3, logArea.Y, 3, 1), func(_ driver.MouseEvent) { r.ResizeChat(-footerResizeStep) })
		r.mu.Lock()
		r.lastResizeButtons = cell.NewRect(btnX, logArea.Y, 6, 1)
		r.mu.Unlock()
	}

	for y := logInner.Y; y < logInner.Y+logInner.Height; y++ {
		for x := logInner.X; x < logInner.X+logInner.Width; x++ {
			buf.SetCell(x, y, cell.Cell{Content: ' ', Style: cell.Style{Bg: theme.SurfaceBg}})
		}
	}

	maxW := int(logInner.Width) - 2
	if maxW < 5 {
		maxW = 5
	}

	truncate := func(s string, limit int) string {
		runes := []rune(s)
		if len(runes) <= limit {
			return s
		}
		if limit <= 3 {
			return string(runes[:limit])
		}
		return string(runes[:limit-1]) + "…"
	}

	hasInputLine := logInner.Height >= 2
	msgHeight := int(logInner.Height)
	inputY := logInner.Y + logInner.Height - 1
	if hasInputLine {
		msgHeight = int(logInner.Height) - 1
	}

	// Draw Toast if active
	if toastMsg != "" && msgHeight > 0 {
		toastStyle := cell.Style{
			Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
			Bg:       theme.Success,
			Modifier: cell.ModifierBold,
		}
		toastText := truncate(" 🔔 "+toastMsg+" ", maxW)
		buf.SetString(logInner.X+1, logInner.Y, toastText, toastStyle)
	}

	// Message rendering
	startRow := logInner.Y
	availRows := msgHeight
	if toastMsg != "" && msgHeight > 1 {
		startRow++
		availRows--
	}

	lines := r.buildDisplayLines(messagesCopy, maxW)
	maxScroll := max(0, len(lines)-max(availRows, 0))
	r.mu.Lock()
	// Scrolled up, what is on screen stays put while messages arrive below it.
	if r.ChatScrollOffset > 0 && maxW == r.chatLineWidth && len(lines) > r.chatLineCount {
		r.ChatScrollOffset += len(lines) - r.chatLineCount
	}
	r.chatLineCount, r.chatLineWidth = len(lines), maxW
	r.chatMaxScroll, r.chatPageRows = maxScroll, availRows
	r.ChatScrollOffset = min(r.ChatScrollOffset, maxScroll)
	scrollOffset := r.ChatScrollOffset
	r.mu.Unlock()

	if len(lines) > 0 && availRows > 0 {
		startIdx := 0
		if len(lines) > availRows {
			startIdx = len(lines) - availRows - scrollOffset
			if startIdx < 0 {
				startIdx = 0
			}
		}
		endIdx := startIdx + availRows
		if endIdx > len(lines) {
			endIdx = len(lines)
		}

		visibleLines := lines[startIdx:endIdx]
		var currentRenderedLines []renderedChatLine
		for i, line := range visibleLines {
			rowY := startRow + uint16(i)
			if hasInputLine && rowY >= inputY {
				break
			}
			if p := line.Preview; p != nil {
				// The picture is drawn once, from its first row in view, over
				// as many of its rows as fit; each row opens it on a click.
				if i == 0 || line.PreviewRow == 0 {
					shown := min(p.rows-line.PreviewRow, len(visibleLines)-i)
					if hasInputLine {
						shown = min(shown, int(inputY)-int(rowY))
					}
					x := logInner.X + 1 + uint16(cell.StringWidth(line.Timestamp))
					p.widget.Img = p.slice(line.PreviewRow, line.PreviewRow+shown)
					p.widget.Background, p.widget.OpaqueBackground = theme.SurfaceBg, true
					frame.RenderWidget(&p.widget, cell.NewRect(x, rowY, uint16(min(p.cols, int(logInner.X+logInner.Width)-int(x)-1)), uint16(shown)))
				}
				currentRenderedLines = append(currentRenderedLines, renderedChatLine{RowY: rowY, StartX: logInner.X + 1, EndX: logInner.X + 1, ClickURL: p.link})
				continue
			}
			timeStyle := cell.Style{Fg: theme.TextMuted, Bg: theme.SurfaceBg}

			curX := logInner.X + 1
			startX := curX
			var lineChars []renderedChatChar

			appendChars := func(str string, fromCol uint16) uint16 {
				col := fromCol
				for _, r := range str {
					w := cell.RuneWidth(r)
					if w > 0 {
						lineChars = append(lineChars, renderedChatChar{X: col, Y: rowY, R: r})
						col += uint16(w)
					}
				}
				return col
			}

			buf.SetString(curX, rowY, line.Timestamp, timeStyle)
			// Later lines of a message are indented under its text; the indent is not copied.
			if strings.TrimSpace(line.Timestamp) != "" {
				curX = appendChars(line.Timestamp, curX)
			} else {
				curX += uint16(cell.StringWidth(line.Timestamp))
			}

			if line.Badge != "" {
				buf.SetString(curX, rowY, line.Badge, line.BadgeStyle)
				curX = appendChars(line.Badge, curX)
			}

			remW := int(logInner.X+logInner.Width) - int(curX) - 1
			if remW > 0 {
				if line.IsChat {
					var spanChars []renderedChatChar
					spanChars, curX = r.renderChatSpans(frame, buf, curX, rowY, line.Spans, remW)
					lineChars = append(lineChars, spanChars...)
				} else {
					buf.SetString(curX, rowY, line.Text, line.TextStyle)
					curX = appendChars(line.Text, curX)
				}
			}

			var lineCopyText, lineClickURL string
			if line.IsChat {
				for _, s := range line.Spans {
					if s.IsCopy && lineCopyText == "" {
						lineCopyText = s.CopyText
					}
					if s.IsLink && lineClickURL == "" {
						lineClickURL = s.ClickURL
					}
				}
			}

			currentRenderedLines = append(currentRenderedLines, renderedChatLine{
				RowY:           rowY,
				StartX:         startX,
				EndX:           curX,
				Chars:          lineChars,
				IsContinuation: line.IsContinuation,
				Glue:           line.Glue,
				RawMessage:     line.RawMessage,
				CopyText:       lineCopyText,
				ClickURL:       lineClickURL,
			})
		}

		r.mu.Lock()
		r.renderedLines = currentRenderedLines
		selActive := r.SelectionActive
		r.mu.Unlock()

		// If selection is active, highlight the selected cells
		if selActive {
			for _, rl := range currentRenderedLines {
				for _, ch := range rl.Chars {
					if r.isCellSelected(ch.X, ch.Y) {
						if cellPtr := buf.Get(ch.X, ch.Y); cellPtr != nil {
							cellPtr.Style.Fg = cell.NewColorRGB(0x00, 0x00, 0x00)
							cellPtr.Style.Bg = theme.Accent
							cellPtr.Style.Modifier |= cell.ModifierBold
						}
					}
				}
			}
		}

		if scrollOffset > 0 {
			scrollBadge := fmt.Sprintf(" ↑ +%d ", scrollOffset)
			badgeLen := uint16(len([]rune(scrollBadge)))
			if logInner.Width > badgeLen+2 {
				badgeX := logInner.X + logInner.Width - badgeLen - 1
				buf.SetString(badgeX, logInner.Y, scrollBadge, cell.Style{
					Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
					Bg:       theme.Warning,
					Modifier: cell.ModifierBold,
				})
			}
		}
	} else if len(lines) == 0 && toastMsg == "" && availRows > 0 {
		placeholder := truncate(T("Waiting for connections... Messages & events will appear here."), maxW)
		buf.SetString(logInner.X+1, startRow, placeholder, cell.Style{Fg: theme.TextMuted, Bg: theme.SurfaceBg})
	}

	// Bottom Input Row
	if hasInputLine {
		if isFocused {
			inputBg := cell.Style{Bg: theme.InputBg}
			for x := logInner.X; x < logInner.X+logInner.Width; x++ {
				buf.SetCell(x, inputY, cell.Cell{Content: ' ', Style: inputBg})
			}
			prompt := "> "
			promptLen := uint16(len([]rune(prompt)))
			buf.SetString(logInner.X+1, inputY, prompt, cell.Style{
				Fg:       theme.Accent,
				Bg:       theme.InputBg,
				Modifier: cell.ModifierBold,
			})
			if logInner.Width > promptLen+3 {
				inputArea := cell.NewRect(logInner.X+promptLen+1, inputY, logInner.Width-promptLen-2, 1)
				chatInput := widgets.TextInput{
					ID:          "room_chat_input",
					State:       r.ChatInputState,
					Placeholder: T("Type message... (Enter: Send, Esc: Exit)"),
					Style:       cell.Style{Fg: theme.Text, Bg: theme.InputBg},
					FocusedStyle: cell.Style{
						Fg:       theme.Text,
						Bg:       theme.InputBg,
						Modifier: cell.ModifierBold,
					},
					PlaceholderStyle: cell.Style{Fg: theme.TextMuted, Bg: theme.InputBg},
					Focused:          true,
				}
				renderTextInput(frame, chatInput, inputArea)
			}
		} else {
			if r.UnreadChatCount > 0 {
				unfocusedPrompt := Tf(" %d New Messages - [Enter] to Chat ", r.UnreadChatCount)
				buf.SetString(logInner.X+1, inputY, clipToWidth(unfocusedPrompt, int(logInner.Width)-2), cell.Style{
					Fg:       cell.NewColorRGB(0x00, 0x00, 0x00),
					Bg:       theme.Warning,
					Modifier: cell.ModifierBold,
				})
			} else {
				unfocusedPrompt := T("[ Press Enter or / to Chat ]")
				buf.SetString(logInner.X+1, inputY, clipToWidth(unfocusedPrompt, int(logInner.Width)-2), cell.Style{
					Fg: theme.TextMuted,
					Bg: theme.SurfaceBg,
				})
			}
		}
	}
}

// controlItems lists the room's control buttons in display order.
func (r *RoomView) controlItems(node *p2p.P2PNode, audio *engine.AudioEngine) []flowItem {
	theme := CurrentTheme()
	black := cell.NewColorRGB(0x00, 0x00, 0x00)
	filled := func(bg cell.Color) cell.Style {
		return cell.Style{Fg: black, Bg: bg, Modifier: cell.ModifierBold}
	}
	plain := func(fg cell.Color) cell.Style {
		return cell.Style{Fg: fg, Bg: theme.SurfaceBg}
	}

	mute := flowItem{label: T("[M] Mute Mic"), short: T("[M] Mute"), style: plain(theme.Success)}
	if audio.Muted {
		mute = flowItem{label: T("[M] Unmute Mic"), short: T("[M] Unmute"), style: filled(theme.Danger)}
	}
	mute.onClick = func(_ driver.MouseEvent) {
		isMuted := audio.ToggleMute()
		node.SendMuteState(isMuted)
		if isMuted {
			r.SetToast("Microphone Off (Muted)")
		} else {
			r.SetToast("Microphone On")
		}
	}

	deafen := flowItem{label: T("[D] Deafen"), style: plain(theme.Secondary)}
	if audio.Deafened {
		deafen = flowItem{label: T("[D] Undeafen"), style: filled(theme.Warning)}
	}
	deafen.onClick = func(_ driver.MouseEvent) {
		isDeaf := audio.ToggleDeafen()
		node.SendDeafenState(isDeaf)
		node.SendMuteState(audio.Muted)
		if isDeaf {
			r.SetToast("Audio Off (Deafened)")
		} else {
			r.SetToast("Audio On")
		}
	}

	mode := flowItem{label: T("[P] Voice"), style: plain(theme.TextMuted)}
	if audio.InputMode == engine.InputModePushToTalk {
		mode = flowItem{label: T("[P] PTT"), style: filled(theme.Warning)}
		if audio.IsTransmitting() {
			mode.style = filled(theme.Success)
		}
	}
	mode.onClick = func(_ driver.MouseEvent) {
		if audio.CycleInputMode() == engine.InputModePushToTalk {
			r.SetToast(fmt.Sprintf("Mode: Push-to-Talk (Hold %s to talk)", audio.GetPTTKeyName()))
		} else {
			r.SetToast("Mode: Voice Activity (Always on / VAD)")
		}
	}

	noiseStr := tr(audio.SuppressionModeString())
	noise := flowItem{
		label: Tf("[N] Noise: %s", noiseStr),
		style: plain(theme.TextMuted),
		onClick: func(_ driver.MouseEvent) {
			audio.CycleSuppressionMode()
			r.SetToast(fmt.Sprintf("Noise Filter: %s", audio.SuppressionModeString()))
		},
	}
	if audio.SuppressionMode > 0 {
		noise.style = cell.Style{Fg: theme.Success, Bg: theme.SurfaceBg, Modifier: cell.ModifierBold}
	}

	share := flowItem{label: T("[V] Share Screen"), short: T("[V] Share"), style: plain(theme.Secondary)}
	if node.IsSharingScreen {
		share = flowItem{label: T("[V] Stop Sharing"), short: T("[V] Stop"), style: filled(theme.Danger)}
	}
	share.onClick = func(_ driver.MouseEvent) {
		if node.IsSharingScreen {
			_ = node.StopScreenShare()
			r.SetToast("Screen share stopped")
		} else if r.OnOpenScreenShareModal != nil {
			r.OnOpenScreenShareModal()
		} else {
			go func() {
				err := node.StartScreenShare("", 50100)
				if err != nil {
					r.SetToast(fmt.Sprintf("Error: %v", err))
				} else {
					localFPS := node.ActiveScreenShareFPS
					if localFPS <= 0 {
						localFPS = 60
					}
					r.SetToast(fmt.Sprintf("Screen share started (%d FPS)", localFPS))
				}
			}()
		}
	}

	var streamingPeer *p2p.PeerInfo
	for _, p := range node.GetPeersList() {
		if p.IsSharingScreen {
			streamingPeer = p
			break
		}
	}
	watch := flowItem{label: T("[W] Watch Screen"), short: T("[W] Watch"), style: plain(theme.TextMuted)}
	if node.IsWatchingScreen {
		watch = flowItem{label: T("[W] Stop Watching"), short: T("[W] Stop"), style: filled(theme.Warning)}
	} else if streamingPeer != nil {
		watch = flowItem{label: Tf("[W] Watch %s", streamingPeer.Nickname), short: T("[W] Watch"), style: filled(theme.Success)}
	}
	watch.onClick = func(_ driver.MouseEvent) {
		if node.IsWatchingScreen {
			go func() {
				_ = node.StopWatchingScreen()
				r.SetToast("Screen viewer closed")
			}()
		} else if streamingPeer != nil {
			port := streamingPeer.VideoPort
			if port <= 0 {
				port = 50100
			}
			fps := streamingPeer.VideoFPS
			if fps <= 0 {
				fps = 60
			}
			opts := screenshare.DefaultReceiverOptions(fps)
			opts.WindowTitle = Tf("Limoni Voice - %s Live Stream (%d FPS)", streamingPeer.Nickname, fps)
			r.SetToast("Starting stream viewer...")
			go func() {
				err := node.StartWatchingScreen(streamingPeer.ID, port, opts)
				if err != nil {
					r.SetToast(fmt.Sprintf("Error: %v", err))
				} else {
					r.SetToast(fmt.Sprintf("%s stream opened (%d FPS)", streamingPeer.Nickname, fps))
				}
			}()
		} else {
			r.SetToast("No one is sharing screen in this room")
		}
	}

	test := flowItem{
		label: T("[T] Test"),
		style: cell.Style{Fg: theme.Secondary, Bg: theme.SurfaceBg, Modifier: cell.ModifierBold},
		onClick: func(_ driver.MouseEvent) {
			if r.OnOpenTestModal != nil {
				r.OnOpenTestModal()
			}
		},
	}

	// "[+" raises, "/-]" lowers, clicking the value itself raises.
	increase := func(_ driver.MouseEvent) {
		gain := audio.AdjustGain(0.1)
		if gain > 3.0 {
			audio.AdjustGain(-2.5) // loop back from 300% to 50%
		}
		r.SetToast(fmt.Sprintf("Mic Volume: %.0f%%", audio.Gain*100))
	}
	decrease := func(_ driver.MouseEvent) {
		r.SetToast(fmt.Sprintf("Mic Volume: %.0f%%", audio.AdjustGain(-0.1)*100))
	}
	volume := flowItem{
		label: Tf("[+/-] Vol: %.0f%%", audio.Gain*100),
		short: Tf("[+/-] %.0f%%", audio.Gain*100),
		style: plain(theme.Warning),
		zones: []flowZone{{0, 2, increase}, {2, 3, decrease}, {5, 64, increase}},
	}

	copyCode := flowItem{
		label: T("[C] Copy"),
		style: plain(theme.Accent),
		onClick: func(_ driver.MouseEvent) {
			CopyToClipboard(node.RoomCode)
			r.SetToast(fmt.Sprintf("Room Code Copied: %s", node.RoomCode))
		},
	}

	leave := flowItem{
		label:    T("[Esc] Leave"),
		style:    cell.Style{Fg: theme.Danger, Bg: theme.SurfaceBg, Modifier: cell.ModifierBold},
		pinRight: true,
		onClick: func(_ driver.MouseEvent) {
			if r.OnLeave != nil {
				r.OnLeave()
			}
		},
	}

	items := append([]flowItem{mute, deafen, mode, noise, share, watch, test, volume, copyCode}, r.playerItems(node, audio)...)
	return append(items, leave)
}

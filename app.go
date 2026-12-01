package main

import (
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/thebanri/limoni-voice/internal/applog"
	"github.com/thebanri/limoni-voice/internal/engine"
	"github.com/thebanri/limoni-voice/internal/p2p"
	"github.com/thebanri/limoni-voice/internal/ptt"
	"github.com/thebanri/limoni-voice/screenshare"
	"github.com/thebanri/limoni/animation"
	"github.com/thebanri/limoni/core/cell"
	"github.com/thebanri/limoni/core/driver"
	"github.com/thebanri/limoni/core/terminal"
	"github.com/thebanri/limoni/widgets"
)

// App owns the terminal UI state and routes events between the views, the audio engine and
// the network node. Behaviour is split by concern across app_*.go files.
type App struct {
	dropHintShown bool // the dropped-files hint was shown this session
	backend       *driver.Backend
	term          *terminal.Terminal
	node          *p2p.P2PNode
	audio         *engine.AudioEngine
	lobby         *LobbyView
	room          *RoomView

	notifier *desktopNotifier
	knocks   knockQueue
	kicked   atomic.Pointer[string] // set when the host removed us; the event loop acts on it

	currentScreen AppScreen
	windowTitle   string // last title written to the terminal
	appStartTime  time.Time
	lastTime      time.Time
	lastScreen    cell.Rect

	// Modals
	showTestModal        bool
	showLeaveModal       bool
	showExitModal        bool
	showScreenShareModal bool
	showDebugModal       bool
	showRelayModal       bool
	debugView            *DebugView
	pendingInvite        string      // room key an invite link opened the app with, until answered
	inviteShownAt        time.Time   // keys are ignored for inviteArmDelay after the dialog opens
	invites              chan string // invite links handed over by processes started for them
	inviteListener       io.Closer   // the socket they arrive on; nil when another copy has it

	screenShareTargets     []screenshare.WindowInfo
	selectedScreenShareIdx int
	screenPreset           int
	shareSystemAudio       bool
	shareCamera            string // camera target shown over a screen share, or ""
	screenShareDeps        screenshare.DependencyStatus
	screenShareDepsFresh   atomic.Pointer[screenshare.DependencyStatus] // result of a background recheck
	screenShareDepsBusy    atomic.Bool
	screenShareDepsChecked time.Time

	settingsMu        sync.Mutex
	savedSettings     *settingsSnapshot // what the settings file holds, see persistSettings
	settingsCheckedAt time.Time

	relayDialogAnim       *animation.Float
	exitDialogAnim        *animation.Float
	leaveDialogAnim       *animation.Float
	screenShareDialogAnim *animation.Float
	fileOfferDialogAnim   *animation.Float

	relayURLInput         *widgets.TextInputState
	relayTokenInput       *widgets.TextInputState
	relayModalActiveField int // 0: URL, 1: Token, 2: Save, 3: Reset, 4: Cancel
	relaySelStart         int
	relaySelEnd           int
	relaySelField         int

	// File offers
	fileOfferMu       sync.Mutex
	currentFileOffer  *p2p.FileOffer
	pendingFileOffers []*p2p.FileOffer

	// Pictures and sounds from the chat (media.go), under fileOfferMu
	media      map[string]*p2p.FileOffer
	mediaOrder []string
	mediaView  *p2p.FileOffer
	mediaImage *widgets.Image
	imhaAt     time.Time // the /imha easter egg started
	imha       *imhaPlay // the /imha easter egg, nil when none plays
	mediaNote  string

	// The server we are in (app_servers.go)
	serverMu sync.Mutex
	server   *serverSession

	// Global push-to-talk
	pttMu      sync.Mutex
	pttWatcher ptt.Watcher
	pttKey     string
}

// NewApp builds the application and wires network / audio callbacks.
func NewApp(b *driver.Backend, t *terminal.Terminal, node *p2p.P2PNode, audio *engine.AudioEngine, cfg AppConfig) *App {
	app := &App{
		backend:               b,
		term:                  t,
		node:                  node,
		audio:                 audio,
		lobby:                 NewLobbyView(),
		room:                  NewRoomView(),
		notifier:              newDesktopNotifier(),
		currentScreen:         ScreenLobby,
		appStartTime:          time.Now(),
		lastTime:              time.Now(),
		screenPreset:          screenshare.DefaultPreset,
		relayDialogAnim:       animation.NewFloat(0.0),
		exitDialogAnim:        animation.NewFloat(0.0),
		leaveDialogAnim:       animation.NewFloat(0.0),
		screenShareDialogAnim: animation.NewFloat(0.0),
		fileOfferDialogAnim:   animation.NewFloat(0.0),
		relayURLInput:         widgets.NewTextInputState(),
		relayTokenInput:       widgets.NewTextInputState(),
		relaySelStart:         -1,
		relaySelEnd:           -1,
		relaySelField:         -1,
		invites:               make(chan string, 4),
	}
	// Over SSH a desktop notification would pop up on the remote machine; the terminal's
	// own notification reaches the user, where the terminal can show one.
	app.notifier.viaTerminal.Store(remoteSession() && t.Capabilities().Notify != terminal.NotifyNone)
	app.applySettings(cfg)
	app.lobby.RoomLimit = node.SetRoomLimit(cfg.RoomLimit)
	app.wireNodeCallbacks()
	app.wireLobbyCallbacks()
	app.probeRelayStatus(node.RelayURL, node.RelayToken)

	// Background auto-updater check
	go CheckAndUpdateAsync(func(msg string) {
		app.toast(msg)
		app.room.AddLog(fmt.Sprintf("[UPDATE] %s", msg))
	})
	return app
}

// toast shows a message on the active screen.
func (a *App) toast(msg string) {
	if a.currentScreen == ScreenLobby {
		a.lobby.SetToast(msg)
	} else {
		a.room.SetToast(msg)
	}
}

func (a *App) wireNodeCallbacks() {
	node, audio := a.node, a.audio

	screenshare.SetLogCallback(func(msg string) {
		AddDebugLog("[SCREEN] " + msg)
		applog.Print("[SCREEN] " + msg) // the debug view keeps 1000 lines; why a share failed must outlive them
	})

	node.OnLog = func(msg string) {
		AddDebugLog("[ROOM] " + msg)
		isUserEvent := strings.HasPrefix(msg, "[+]") || strings.HasPrefix(msg, "[-]") ||
			strings.HasPrefix(msg, "[HOST]") || strings.HasPrefix(msg, "[ERROR]") ||
			strings.HasPrefix(msg, "[E2EE]") || strings.Contains(msg, "joined") || strings.Contains(msg, "left")
		if isUserEvent {
			a.room.AddLog(msg)
		}
		if a.currentScreen == ScreenLobby {
			a.lobby.SetToast(msg)
		} else if strings.HasPrefix(msg, "[WARN]") || strings.HasPrefix(msg, "[ERROR]") || strings.HasPrefix(msg, "⚠️") || strings.HasPrefix(msg, "❌") || strings.Contains(msg, "⚠️") {
			a.room.SetToast(msg)
		}
	}

	node.OnDebugLog = func(msg string) {
		AddDebugLog("[NET] " + msg)
	}

	node.OnKnock = a.onKnock
	node.OnKicked = a.onKicked
	node.OnJoinWaiting = func() {
		a.lobby.SetToast("Room key verified: waiting for the host to let you in...")
	}

	node.OnPeerEvent = func(event string, peer *p2p.PeerInfo) {
		if event == "join" {
			audio.PlaySound(engine.SoundJoin)
			a.room.AddLog(fmt.Sprintf("[+] %s joined the room.", peer.Nickname))
			a.notifier.Notify(notifyTitle, Tf("%s joined the room", peer.Nickname))
		} else if event == "leave" {
			audio.PlaySound(engine.SoundLeave)
			a.room.AddLog(fmt.Sprintf("[-] %s left the room.", peer.Nickname))
			a.notifier.Notify(notifyTitle, Tf("%s left the room", peer.Nickname))
		}
	}

	node.OnRoomCodeChanged = func(newCode string) {
		a.lobby.CurrentCode = newCode
		a.room.AddLog(fmt.Sprintf("[ROOM] Room key changed to %s (share the new key)", newCode))
		a.room.SetToast(fmt.Sprintf("Room key is now %s", newCode))
	}

	node.OnChatMessage = func(senderID string, nickname string, text string, ts time.Time) {
		if a.showServerMessage(senderID, nickname, text, ts) {
			return
		}
		audio.PlaySound(engine.SoundChat)
		a.room.AddChatMessage(nickname, senderID, text, false, ts)
		a.notifier.Notify(nickname, text)
	}

	node.OnChatHistory = a.showChatHistory
	node.OnMediaRequest = a.sendServerMedia
	node.OnChatHistoryToggled = a.chatHistoryNotice

	node.OnFileTransferProgress = func(transferID string, fileName string, transferred int64, total int64, speed float64, isUpload bool, done bool, err error) {
		if err != nil {
			a.room.SetToast(fmt.Sprintf("File error (%s): %v", fileName, err))
			a.room.AddLog(fmt.Sprintf("[FILE] Transfer error for %s: %v", fileName, err))
			return
		}
		pct := 0
		if total > 0 {
			pct = int(transferred * 100 / total)
		}
		barLen := 10
		filled := min(pct*barLen/100, barLen)
		bar := strings.Repeat("=", filled) + strings.Repeat(" ", barLen-filled)
		direction := "Downloading"
		if isUpload {
			direction = "Uploading"
		}
		if done {
			a.room.SetToast(fmt.Sprintf("✓ %s completed: %s", direction, fileName))
			a.room.AddLog(fmt.Sprintf("[FILE] %s '%s' completed (%s)", direction, fileName, formatBytes(total)))
		} else {
			a.room.SetToast(fmt.Sprintf("%s %s [%s] %d%% (%.1f KB/s)", direction, fileName, bar, pct, speed/1024.0))
		}
	}

	node.OnFileOfferReceived = a.enqueueFileOffer

	node.OnFileReceived = func(transferID string, fileName string, filePath string, isCode bool, content string) {
		audio.PlaySound(engine.SoundChat)
		var size int64
		if fi, err := os.Stat(filePath); err == nil {
			size = fi.Size()
		}
		if isCode {
			a.room.AddLog(fmt.Sprintf("[CODE] Received code snippet '%s' (%s) saved to %s", fileName, formatBytes(size), filePath))
			a.room.SetToast(fmt.Sprintf("Code snippet received: %s", fileName))
		} else {
			a.room.AddLog(fmt.Sprintf("[FILE] Received file '%s' (%s) saved to %s", fileName, formatBytes(size), filePath))
			a.room.SetToast(fmt.Sprintf("File received: %s", fileName))
		}
	}

	node.OnRoomLocked = func(isLocked bool, pin string) {
		if a.currentScreen == ScreenRoom {
			switch {
			case isLocked && pin != "" && node.IsHost:
				a.room.SetToast(fmt.Sprintf("Room locked with PIN: %s", pin))
				a.room.AddLog(fmt.Sprintf("[ROOM] Room locked with PIN: %s (Host only)", pin))
			case isLocked && pin != "":
				a.room.SetToast("Room is locked with PIN")
				a.room.AddLog("[ROOM] Room is locked with PIN by host")
			case isLocked:
				a.room.SetToast("Room locked")
				a.room.AddLog("[ROOM] Room locked by host")
			default:
				a.room.SetToast("Room unlocked")
				a.room.AddLog("[ROOM] Room unlocked by host")
			}
		}
		a.term.ForceFullRedraw()
	}
}

func (a *App) wireLobbyCallbacks() {
	a.lobby.OnStartHost = a.startHost
	a.lobby.OnJoinRoom = a.joinRoom
	a.lobby.OnCancelJoin = a.cancelJoin
	a.lobby.OnCopyCode = func(code string) {
		CopyToClipboard(code)
		a.lobby.SetToast(fmt.Sprintf("Room key copied: %s", code))
	}
	a.lobby.OnRoomLimit = func(delta int) { a.setRoomLimit(a.lobby.RoomLimit + delta) }
	a.lobby.OnNewCode = func() {
		a.lobby.CurrentCode = GenerateRoomCode()
		a.lobby.SetToast("New room key generated!")
	}
	a.lobby.OnOpenTestModal = a.openTestModal
	a.lobby.Servers = LoadServers()
	a.lobby.OnOpenServer = a.openServer
	a.lobby.OnNewServer = a.newServer
	a.lobby.OnAddServer = a.addServerFromKey
	a.lobby.OnRemoveServer = a.removeServer
	a.lobby.OnOpenRelayModal = a.openRelayModal
	a.lobby.OnCycleLanguage = a.cycleLanguage
	a.lobby.RelayURL = a.node.RelayURL
}

// wireRoomCallbacks binds the room view actions (the room view is recreated per session).
func (a *App) wireRoomCallbacks() {
	node, audio, room := a.node, a.audio, a.room
	room.OnLeave = a.openLeaveModal
	room.OnOpenTestModal = a.openTestModal
	room.OnOpenScreenShareModal = a.openScreenShareModal
	room.OnSendChat = func(text string) {
		trimmed := strings.TrimSpace(text)
		if strings.EqualFold(trimmed, "/relay") || strings.EqualFold(trimmed, "/server") {
			a.openRelayModal()
			return
		}
		if strings.EqualFold(trimmed, "/imha") {
			a.startImha()
			return
		}
		if f := strings.Fields(trimmed); len(f) > 1 && strings.EqualFold(f[0], "/rename") {
			a.renameServer(strings.TrimSpace(trimmed[len(f[0]):]))
			return
		}
		if f := strings.Fields(trimmed); len(f) > 0 && strings.EqualFold(f[0], "/player") {
			a.playerCommand(trimmed)
			return
		}
		if f := strings.Fields(trimmed); len(f) > 0 && strings.EqualFold(f[0], "/music") {
			a.musicCommand(trimmed)
			return
		}
		if a.playSound(trimmed) {
			return
		}
		if f := strings.Fields(trimmed); len(f) > 0 && strings.EqualFold(f[0], "/history") {
			a.setChatHistory(f[1:])
			return
		}
		if f := strings.Fields(trimmed); len(f) > 0 && (strings.EqualFold(f[0], "/limit") || strings.EqualFold(f[0], "/max")) {
			a.roomLimitCommand(f[1:])
			return
		}
		if strings.EqualFold(trimmed, "/net") || strings.EqualFold(trimmed, "/stats") {
			for _, line := range node.Diagnostics().Lines() {
				room.AddLog("[NET] " + line)
			}
			return
		}
		if text = strings.TrimSpace(text); len(text) > p2p.MaxChatBytes {
			room.SetToast(Tf("Message cut to %d KB, the most one message carries", p2p.MaxChatBytes/1024))
			text = p2p.ClipChat(text)
		}
		ts := node.SendChatMessage(text)
		room.AddChatMessage(node.Nickname, node.LocalID, text, true, ts)
	}
	room.OnTriggerHop = func() {
		_ = node.RotatePort()
	}
	room.OnChangeNick = func(newNick string) {
		node.Nickname = newNick
		node.SendMuteState(audio.Muted)
		_ = UpdateAppConfig(func(c *AppConfig) { c.Nickname = newNick })
	}
	room.OnTriggerMute = func() {
		isMuted := audio.ToggleMute()
		node.SendMuteState(isMuted)
		if isMuted {
			room.SetToast("Microphone Off (Muted)")
			room.AddLog("[MIC] Microphone muted")
		} else {
			room.SetToast("Microphone On")
			room.AddLog("[MIC] Microphone unmuted")
		}
	}
	room.OnTriggerDeafen = func() {
		isDeaf := audio.ToggleDeafen()
		node.SendDeafenState(isDeaf)
		node.SendMuteState(audio.Muted)
		if isDeaf {
			room.SetToast("Audio Off (Deafened)")
			room.AddLog("[AUDIO] Audio deafened (Sound & Mic off)")
		} else {
			room.SetToast("Audio On")
			room.AddLog("[AUDIO] Audio undeafened")
		}
	}
	room.OnTriggerSFX = func() {
		if audio.ToggleSFXMute() {
			room.SetToast("Sound Effects Muted")
			room.AddLog("[SFX] Sound effects (join/leave/chat) muted")
		} else {
			room.SetToast("Sound Effects Enabled")
			room.AddLog("[SFX] Sound effects enabled")
		}
	}
	room.OnSetPeerVolume = func(target string, vol float64) {
		peers := node.GetPeersList()
		if len(peers) == 0 {
			room.SetToast("No other users in the room")
			return
		}
		var matched *p2p.PeerInfo
		if target == "" {
			if len(peers) != 1 {
				room.SetToast("Multiple peers in room. Use: /vol <nickname> <0-200>")
				return
			}
			matched = peers[0]
		} else {
			tLower := strings.ToLower(target)
			for _, p := range peers {
				if strings.ToLower(p.Nickname) == tLower || strings.HasPrefix(strings.ToLower(p.Nickname), tLower) || p.ID == target {
					matched = p
					break
				}
			}
		}
		if matched == nil {
			room.SetToast(fmt.Sprintf("User '%s' not found", target))
			return
		}
		audio.SetPeerVolume(matched.ID, vol)
		pct := int(math.Round(vol * 100))
		room.SetToast(fmt.Sprintf("Volume for %s set to %d%%", matched.Nickname, pct))
		room.AddLog(fmt.Sprintf("[VOL] Volume for %s set to %d%%", matched.Nickname, pct))
	}
	// aloneInRoom tells the user a file has nobody to go to, instead of a transfer error.
	aloneInRoom := func() bool {
		if len(node.GetPeersList()) > 0 {
			return false
		}
		room.SetToast(T("Nobody else is in the room to send it to"))
		return true
	}
	room.OnSendFile = func(filePath string) {
		if sess := a.serverImageToSend(filePath); sess != nil {
			go func() {
				if data, err := os.ReadFile(filePath); err != nil {
					room.SetToast(fmt.Sprintf("Send error: %v", err))
				} else {
					a.sendServerImage(sess, filePath, data)
				}
			}()
			return
		}
		if aloneInRoom() {
			return
		}
		room.AddLog(fmt.Sprintf("[FILE] Sending %s...", filePath))
		go func() {
			if err := node.SendFile(filePath); err != nil {
				room.SetToast(fmt.Sprintf("Send error: %v", err))
				room.AddLog(fmt.Sprintf("[FILE] Error sending %s: %v", filePath, err))
			} else {
				room.SetToast("File transfer started")
				if mediaLabel(filePath) != "" {
					if data, err := os.ReadFile(filePath); err == nil {
						a.addSentMedia(filepath.Base(filePath), data)
					}
				}
			}
		}()
	}
	room.OnSendClipboardImage = func() {
		if a.serverImageToSend("clipboard.png") == nil && aloneInRoom() {
			return
		}
		// Files copied in a file manager first: they keep their names.
		if files := GetClipboardFiles(); len(files) > 0 {
			for _, f := range files {
				room.OnSendFile(f)
			}
			return
		}
		data, ext, err := GetClipboardImage()
		switch {
		case err != nil && len(data) == 0:
			room.SetToast(Tf("Could not read the clipboard: %v", err))
			return
		case len(data) == 0:
			room.SetToast(T("Nothing to send on the clipboard. Copy a file in the file manager (Ctrl+C) or an image, or: /file <path>"))
			return
		}
		name := "clipboard-" + time.Now().Format("20060102-150405") + "." + ext
		if sess := a.serverImageToSend(name); sess != nil {
			a.sendServerImage(sess, name, data)
			return
		}
		if aloneInRoom() {
			return
		}
		room.AddLog(Tf("[FILE] Sending the clipboard image as %s (%s)...", name, formatBytes(int64(len(data)))))
		if err := node.SendFileBytes(name, data, false); err != nil {
			room.SetToast(fmt.Sprintf("Send error: %v", err))
			room.AddLog(fmt.Sprintf("[FILE] Error sending %s: %v", name, err))
		} else {
			room.SetToast("File transfer started")
			a.addSentMedia(name, data)
		}
	}
	room.OnSendCode = func(title, code string) {
		room.AddLog(fmt.Sprintf("[CODE] Sharing code snippet (%d bytes)...", len(code)))
		go func() {
			if err := node.SendCodeSnippet(title, code); err != nil {
				room.SetToast(fmt.Sprintf("Code send error: %v", err))
			} else {
				room.SetToast("Code snippet sent to room")
			}
		}()
	}
	room.OnLockRoom = func(pin string) {
		if !node.IsHost {
			room.SetToast("Only the room host can lock the room")
			return
		}
		node.LockRoom(pin)
		if pin != "" {
			room.SetToast(fmt.Sprintf("Room locked with PIN: %s", pin))
			room.AddLog(fmt.Sprintf("[ROOM] Room locked with PIN: %s", pin))
		} else {
			room.SetToast("Room locked")
			room.AddLog("[ROOM] Room locked by host")
		}
	}
	room.OnUnlockRoom = func() {
		if !node.IsHost {
			room.SetToast("Only the room host can unlock the room")
			return
		}
		node.UnlockRoom()
		room.SetToast("Room unlocked")
		room.AddLog("[ROOM] Room unlocked by host")
	}
	room.OnOpenEditor = func(filePath string) {
		if err := OpenInEditor(filePath); err != nil {
			room.SetToast(fmt.Sprintf("Could not open editor: %v", err))
		} else {
			room.SetToast(fmt.Sprintf("Opened %s in editor", filepath.Base(filePath)))
		}
	}
	room.OnToggleKnock = a.toggleKnock
	room.OnKickMember = a.kickMember
	room.OnCopyInvite = func() {
		link := inviteLink(node.RoomCode)
		CopyToClipboard(link)
		room.SetToast("Invite link copied: " + link)
		room.AddLog("[ROOM] Invite link copied. Clicked, it opens Limoni Voice with this room filled in (installed on Linux, Windows or macOS); anyone with it can join, like the room key.")
	}
	room.OnOpenMedia = a.openMedia
	room.OnOpenInvite = a.receiveInvite
	room.OnOpenFolder = func(dirPath string) {
		if err := OpenPath(dirPath); err != nil {
			room.SetToast(fmt.Sprintf("Could not open folder: %v", err))
		} else {
			room.SetToast(fmt.Sprintf("Opened folder: %s", dirPath))
		}
	}
}

func (a *App) nickname(fallback string) string {
	nick := strings.TrimSpace(a.lobby.NickState.Value())
	if nick == "" {
		nick = fallback
	} else {
		_ = UpdateAppConfig(func(c *AppConfig) { c.Nickname = nick })
	}
	return nick
}

func (a *App) startHost() {
	fallback := "User_Host"
	if len(a.lobby.CurrentCode) >= 4 {
		fallback = "User_" + a.lobby.CurrentCode[:4]
	}
	a.node.Nickname = a.nickname(fallback)
	s := a.currentServer()
	a.node.KeepRoomCode = s != nil && s.Code != ""
	if a.node.KeepRoomCode {
		limit := p2p.MaxPeers // a server holds as many as a room can, unless its members said less
		if s.Limit > 0 {
			limit = s.Limit
		}
		a.node.SetRoomLimit(limit)
	} else {
		a.node.SetRoomLimit(a.lobby.RoomLimit)
	}
	a.node.HostRoom(a.lobby.CurrentCode)
	if a.lobby.IsPinProtected {
		pinVal := strings.TrimSpace(a.lobby.PinState.Value())
		if pinVal == "" {
			pinVal = "1234"
		}
		a.node.LockRoom(pinVal)
	} else {
		a.node.UnlockRoom()
	}
	a.room = NewRoomView()
	if a.node.SetChatHistory(!LoadAppConfig().NoChatHistory) {
		a.chatHistoryNotice(true)
	}
	a.currentScreen = ScreenRoom
	a.audio.PlaySound(engine.SoundJoin)
	a.showDropHint()
}

// setChatHistory handles /history [on|off] (alone it toggles): the host decides for the room
// whether members who join see the earlier chat, and the choice holds for the rooms it hosts next.
func (a *App) setChatHistory(args []string) {
	if !a.node.IsHost {
		a.room.SetToast("Only the room host can turn chat history on or off")
		return
	}
	on := !a.node.ChatHistoryOn()
	if len(args) > 0 {
		on = !strings.EqualFold(args[0], "off")
	}
	a.node.SetChatHistory(on)
	_ = UpdateAppConfig(func(c *AppConfig) { c.NoChatHistory = !on })
	a.chatHistoryNotice(!on)
}

// setRoomLimit sets how many members the rooms this user hosts hold, the room it hosts now
// included, and keeps the choice.
func (a *App) setRoomLimit(limit int) {
	a.lobby.RoomLimit = a.node.SetRoomLimit(limit)
	_ = UpdateAppConfig(func(c *AppConfig) { c.RoomLimit = a.lobby.RoomLimit })
	a.toast(Tf("Room limit: %d members", a.lobby.RoomLimit))
}

// roomLimitCommand handles /limit [2-10]: the host sets the room's member limit; alone it
// shows the limit. Members already in stay when it is set below their number.
func (a *App) roomLimitCommand(args []string) {
	if len(args) == 0 {
		a.room.SetToast(Tf("Room limit: %d members (the host sets it with /limit %d-%d)", a.node.RoomLimit(), p2p.MinRoomLimit, p2p.MaxPeers))
		return
	}
	if !a.node.IsHost {
		a.room.SetToast("Only the room host can change the room limit")
		return
	}
	n, err := strconv.Atoi(args[0])
	if err != nil {
		a.room.SetToast(Tf("Usage: /limit <%d-%d>", p2p.MinRoomLimit, p2p.MaxPeers))
		return
	}
	if s := a.currentServer(); s != nil && s.Code != "" {
		n = a.node.SetRoomLimit(n) // the server's own: kept in its list entry (syncServerLimit), not the default
		a.syncServerLimit(s)
		a.room.SetToast(Tf("Room limit: %d members", n))
	} else {
		a.setRoomLimit(n)
	}
	a.room.AddLog(Tf("[ROOM] Room limit set to %d members", a.node.RoomLimit()))
}

func (a *App) chatHistoryNotice(off bool) {
	if off {
		a.room.SetToast("Chat history off")
		a.room.AddLog("[ROOM] Chat history off: members who join do not see earlier messages")
	} else {
		a.room.SetToast("Chat history on")
		a.room.AddLog("[ROOM] Chat history on: members who join see the messages from now on")
	}
}

// showDropHint tells, once a session, how to send a file from a terminal that passes no
// dragged files on.
func (a *App) showDropHint() {
	if terminalDropsBlocked && !a.dropHintShown {
		a.dropHintShown = true
		a.room.AddLog(dropsBlockedHint)
	}
}

func (a *App) joinRoom(code string) {
	cleanCode, ok := parseJoinArg(code) // a pasted invite link works as well as the key
	if !ok {
		a.lobby.SetToast("Please enter a valid room key")
		return
	}
	a.node.Nickname = a.nickname("User_" + a.lobby.CurrentCode[:4])
	a.lobby.IsConnecting = true
	a.lobby.ConnectingTarget = cleanCode
	a.lobby.SetToast(fmt.Sprintf("Searching for room '%s' and verifying host...", cleanCode))

	a.node.RequestJoinRoom(cleanCode, 15*time.Second,
		func(hostNick string) {
			a.lobby.IsConnecting = false
			a.enterJoinedRoom(cleanCode, hostNick)
			if s, ok := serverByCode(cleanCode); ok {
				a.enterServer(s) // a server of the list, joined by its key
			}
		},
		func(reason string) {
			a.lobby.IsConnecting = false
			a.lobby.SetToast(fmt.Sprintf("❌ %s", reason))
		},
	)
}

// enterJoinedRoom shows the room we joined.
func (a *App) enterJoinedRoom(name, hostNick string) {
	a.room = NewRoomView()
	a.currentScreen = ScreenRoom
	a.audio.PlaySound(engine.SoundJoin)
	a.room.AddLog(fmt.Sprintf("[+] Successfully joined room %s! (Host: %s)", name, hostNick))
	a.room.SetToast(fmt.Sprintf("Joined Room! Host: %s", hostNick))
	a.showDropHint()
}

func (a *App) cancelJoin() {
	a.node.CancelJoin()
	a.lobby.IsConnecting = false
	a.lobby.SetToast("Room search cancelled.")
}

func (a *App) leaveRoom() {
	a.audio.PlaySound(engine.SoundLeave)
	a.closeServer()
	a.node.LeaveRoom()
	a.resetToLobby()
}

// resetToLobby clears the room screen's state and shows the lobby with a fresh room key.
func (a *App) resetToLobby() {
	a.closeServer()
	a.lobby.CurrentCode = GenerateRoomCode()
	a.lobby.IsPinProtected = false
	a.lobby.PinState.SetValue("")
	a.lobby.ActiveInput = 2
	a.fileOfferMu.Lock()
	a.currentFileOffer = nil
	a.pendingFileOffers = nil
	a.media, a.mediaOrder = nil, nil
	a.fileOfferMu.Unlock()
	a.closeMedia()
	a.closeScreenShareModal()
	a.closeDebugModal()
	a.closeTestModal()
	a.currentScreen = ScreenLobby
	a.closeLeaveModal()
}

func (a *App) cleanExit() {
	if a.inviteListener != nil {
		_ = a.inviteListener.Close() // os.Exit skips deferred calls: the socket file goes now
	}
	a.persistSettings()
	a.stopGlobalPTT()
	a.node.Close()
	a.audio.Stop()
	a.term.RestoreTitle()
	a.backend.Close()
	restoreConsole()
	os.Exit(0)
}

// watchAudioDevices lists the audio devices again every few seconds, so a headset or
// microphone plugged in while the app runs can be picked, and announces the new ones. It also
// reopens a device stream that went silent.
func (a *App) watchAudioDevices() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		capture, playback := a.audio.ReopenStalledStreams()
		if capture {
			AddDebugLog("[AUDIO] Microphone stopped delivering sound; reopened it")
			applog.Print("[AUDIO] Microphone stopped delivering sound; reopened it")
		}
		if playback {
			AddDebugLog("[AUDIO] Speakers stopped playing; reopened them")
			applog.Print("[AUDIO] Speakers stopped playing; reopened them")
		}
		for _, name := range a.audio.RefreshDevices() {
			msg := Tf("New audio device: %s", name)
			AddDebugLog("[AUDIO] " + msg)
			if a.currentScreen == ScreenLobby {
				a.lobby.SetToast(msg)
			} else {
				a.room.SetToast(msg)
			}
		}
	}
}

// backgroundFrame is how often the window is redrawn while the terminal is in the background:
// nobody watches the meters move then, and a game in front wants the CPU (the lobby's turning
// microphone alone took a tenth of a core at 30 frames a second).
const backgroundFrame = 100 * time.Millisecond

// skipFrame reports whether this tick's frame is left out: in the background, only one frame
// in every backgroundFrame is drawn.
func skipFrame(background bool, now, lastFrame time.Time) bool {
	return background && now.Sub(lastFrame) < backgroundFrame
}

// Run starts audio and processes events until the application exits.
func (a *App) Run() {
	a.audio.Start(func(rms float64, speaking bool, pcm []byte) {
		if a.currentScreen == ScreenRoom && !a.audio.InTestMode && !a.audio.Muted {
			if a.audio.InputMode == engine.InputModeVoiceActivity || a.audio.IsTransmitting() {
				a.node.SendAudio(rms, speaking, pcm)
			}
		}
	})
	a.syncGlobalPTT()
	a.warnIfMicBlocked()
	go a.watchAudioDevices()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)

	renderTicker := time.NewTicker(33 * time.Millisecond) // ~30 FPS
	defer renderTicker.Stop()

	for {
		select {
		case sig := <-sigCh:
			if sig == syscall.SIGHUP || sig == syscall.SIGTERM {
				a.cleanExit()
			} else if sig == os.Interrupt {
				switch {
				case a.showExitModal || a.showLeaveModal:
					a.cleanExit()
				case a.currentScreen == ScreenRoom:
					a.openLeaveModal()
				default:
					a.openExitModal()
				}
			}
		case ev := <-a.backend.Events():
			switch ev.Type {
			case driver.EventPaste:
				a.handlePaste(ev.Paste.Text)
			case driver.EventKey:
				a.handleKey(ev.Key)
			case driver.EventMouse:
				a.handleMouse(ev.Mouse)
			case driver.EventFocus:
				a.notifier.SetFocused(ev.Focus.Gained)
			}
		case link := <-a.invites:
			a.notifier.NotifyNow(notifyTitle, T("Invite link opened: confirm in Limoni Voice"))
			a.receiveInvite(link)
		case now := <-renderTicker.C:
			a.applyKicked()
			if skipFrame(a.notifier.background.Load(), now, a.lastTime) {
				continue
			}
			a.render(now)
		}
	}
}

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/thebanri/limoni-voice/internal/engine"
	"github.com/thebanri/limoni-voice/internal/p2p"
)

const (
	serverJoinWait   = 6 * time.Second  // a server nobody has open is opened by us after this
	serverRetryWait  = 5 * time.Second  // the relay keeps a server just closed for up to a minute
	serverOpenTries  = 12               // about that minute
	serverTick       = 3 * time.Second  // how often the chat is saved and missing pictures asked for
	serverMediaRetry = 20 * time.Second // a member asked for a picture that did not come: ask another
)

// serverSession is the server we are in. One with no Code is a room we did not open as a
// server whose chat names server pictures (we came in by its key): they are fetched and shown,
// but nothing is kept on disk.
type serverSession struct {
	Server
	stop    chan struct{}
	saved   string                   // key of the newest chat message saved
	missing map[string]*missingMedia // pictures the chat names that we do not have, by SHA-256
}

type missingMedia struct {
	name, from string // its file name, and who sent it
	asked      map[string]bool
	askedAt    time.Time
}

// currentServer is the server we are in, or nil.
func (a *App) currentServer() *serverSession {
	a.serverMu.Lock()
	defer a.serverMu.Unlock()
	return a.server
}

// mediaSession is the server we are in, or, in any other room, a session that only fetches
// the pictures its chat names.
func (a *App) mediaSession() *serverSession {
	a.serverMu.Lock()
	defer a.serverMu.Unlock()
	if a.server == nil {
		a.server = &serverSession{stop: make(chan struct{}), missing: map[string]*missingMedia{}}
		go a.serverLoop(a.server)
	}
	return a.server
}

// refreshServers shows the list of servers on disk in the lobby.
func (a *App) refreshServers(list []Server, err error) {
	a.lobby.Servers = list
	if err != nil {
		a.lobby.SetToast(err.Error())
	}
}

// newServer makes a server of a fresh key and opens it.
func (a *App) newServer() {
	code := GenerateRoomCode()
	_, words, _ := strings.Cut(code, "-")
	s := Server{Name: words, Code: code}
	list, err := AddServer(s)
	a.refreshServers(list, err)
	if err == nil {
		a.openServer(s)
	}
}

// addServerFromKey puts the server whose key is in the join field in the list.
func (a *App) addServerFromKey() {
	code, ok := parseJoinArg(a.lobby.CodeState.Value())
	if !ok || strings.ContainsAny(code, ":#@/") {
		a.lobby.SetToast(T("Paste a server's key in the join field first, then add it"))
		return
	}
	_, words, _ := strings.Cut(code, "-")
	list, err := AddServer(Server{Name: words, Code: code})
	a.refreshServers(list, err)
	if err == nil {
		a.lobby.CodeState.SetValue("")
		a.lobby.SetToast(T("Server added"))
	}
}

func (a *App) removeServer(s Server) {
	a.refreshServers(RemoveServer(s.Code))
	a.lobby.SetToast(Tf("%s removed from the list (its messages stay on this computer)", s.Name))
}

// openServer joins the server, or opens it when nobody has it open.
func (a *App) openServer(s Server) {
	if a.lobby.IsConnecting {
		return
	}
	a.tryServer(s, 0)
}

func (a *App) tryServer(s Server, try int) {
	a.node.Nickname = a.nickname("User_" + a.lobby.CurrentCode[:4])
	a.lobby.IsConnecting = true
	a.lobby.ConnectingTarget = s.Name
	a.lobby.SetToast(Tf("Opening %s...", s.Name))
	a.node.RequestJoinRoom(s.Code, serverJoinWait,
		func(hostNick string) {
			a.lobby.IsConnecting = false
			a.enterJoinedRoom(s.Name, hostNick)
			a.enterServer(s)
		},
		func(reason string) {
			a.lobby.IsConnecting = false
			if p2p.RoomClosing(reason) {
				a.retryServer(s, try)
				return
			}
			if !p2p.RoomNotOpen(reason) {
				a.lobby.SetToast(fmt.Sprintf("❌ %s", tr(reason)))
				return
			}
			a.hostServer(s, try)
		},
	)
}

// hostServer opens the server as its host. When the relay still has it (it closed a moment
// ago, or someone opened it at the same time) we go back and try again.
func (a *App) hostServer(s Server, try int) {
	a.serverMu.Lock()
	a.server = &serverSession{Server: s, stop: make(chan struct{}), missing: map[string]*missingMedia{}}
	a.serverMu.Unlock()
	a.node.OnRoomInUse = func() {
		a.leaveRoom()
		a.retryServer(s, try)
	}
	a.lobby.CurrentCode = s.Code
	a.lobby.IsPinProtected = false
	a.startHost()
	a.enterServer(s)
}

// retryServer tries the server again in a moment, while the relay still has it.
func (a *App) retryServer(s Server, try int) {
	if try+1 >= serverOpenTries {
		a.lobby.SetToast(Tf("%s could not be opened; try again in a minute", s.Name))
		return
	}
	a.lobby.IsConnecting = true // keeps another open from starting meanwhile
	a.lobby.ConnectingTarget = s.Name
	a.lobby.SetToast(Tf("%s is still closing on the relay; trying again...", s.Name))
	time.AfterFunc(serverRetryWait, func() {
		if a.lobby.IsConnecting && a.lobby.ConnectingTarget == s.Name {
			a.tryServer(s, try+1)
		}
	})
}

// serverByCode is the server in the list whose key is code.
func serverByCode(code string) (Server, bool) {
	for _, s := range LoadServers() {
		if s.Code == code {
			return s, true
		}
	}
	return Server{}, false
}

// enterServer brings the server's kept chat into the room we just entered and starts keeping
// what is said in it.
func (a *App) enterServer(s Server) {
	a.serverMu.Lock()
	if a.server == nil || a.server.Code != s.Code {
		if a.server != nil {
			close(a.server.stop) // a session that only fetched pictures
		}
		a.server = &serverSession{Server: s, stop: make(chan struct{}), missing: map[string]*missingMedia{}}
	}
	sess := a.server
	a.serverMu.Unlock()

	// A member may become the server's host: the key stays fixed for it too.
	a.node.KeepRoomCode = true
	if a.node.OnRoomInUse == nil {
		a.node.OnRoomInUse = func() {
			a.leaveRoom()
			a.retryServer(s, 0)
		}
	}
	a.node.SetChatHistory(true) // a server keeps its chat, whatever the user's /history is
	entries := LoadServerChat(s.Code)
	a.node.SeedChatHistory(entries)
	a.showChatHistory(entries)
	a.node.ShareChatHistory()
	a.room.AddLog(Tf("[SERVER] %s: messages and pictures are kept on this computer and shared with the members", s.Name))
	go a.serverLoop(sess)
}

// showChatHistory shows earlier messages, fetching the pictures among them.
func (a *App) showChatHistory(entries []p2p.ChatEntry) {
	a.room.AddChatHistory(entries, a.node.LocalID)
	for _, e := range entries {
		if sum, name, ok := parseImageMarker(e.Text); ok {
			a.wantServerMedia(sum, name, e.SenderID)
		}
	}
}

// closeServer saves the chat of the server we are in and stops keeping it. It is called
// before the room is left, while the chat is still there.
func (a *App) closeServer() {
	a.serverMu.Lock()
	sess := a.server
	a.server = nil
	a.serverMu.Unlock()
	a.node.OnRoomInUse, a.node.KeepRoomCode = nil, false
	if sess != nil {
		close(sess.stop)
		a.saveServerChat(sess)
	}
}

func (a *App) serverLoop(sess *serverSession) {
	t := time.NewTicker(serverTick)
	defer t.Stop()
	for {
		select {
		case <-sess.stop:
			return
		case <-t.C:
		}
		a.saveServerChat(sess)
		a.syncServerLimit(sess)
		a.askMissingMedia(sess)
	}
}

// syncServerLimit keeps the server's member limit, as its host set it, in the list, so the
// server holds as many whoever opens it next.
func (a *App) syncServerLimit(sess *serverSession) {
	limit := a.node.KnownRoomLimit()
	a.serverMu.Lock()
	changed := sess.Code != "" && limit > 0 && limit != sess.Limit
	if changed {
		sess.Limit = limit
	}
	a.serverMu.Unlock()
	if changed {
		list, err := SetServerLimit(sess.Code, limit)
		a.refreshServers(list, err)
	}
}

// saveServerChat writes the room's chat to the server's file when it changed.
func (a *App) saveServerChat(sess *serverSession) {
	if sess.Code == "" {
		return
	}
	entries := a.node.ChatHistory()
	if len(entries) == 0 {
		return // never wipe a server's chat with a room that has none (left, or history off)
	}
	last := entries[len(entries)-1]
	key := fmt.Sprintf("%d/%s/%d", len(entries), last.SenderID, last.Timestamp.UnixMilli())
	a.serverMu.Lock()
	same := sess.saved == key
	a.serverMu.Unlock()
	if same {
		return
	}
	if err := SaveServerChat(sess.Code, entries); err != nil {
		a.room.AddLog(Tf("[SERVER] Could not save the chat: %v", err))
		return
	}
	a.serverMu.Lock()
	sess.saved = key
	a.serverMu.Unlock()
}

// wantServerMedia shows a picture the chat names: from disk, or asked of the members.
func (a *App) wantServerMedia(sum, name, from string) {
	sess := a.mediaSession()
	if sess.Code != "" {
		if _, data, ok := LoadServerMedia(sess.Code, sum); ok {
			a.keepMedia(&p2p.FileOffer{TransferID: "sum:" + sum, SenderID: from, FileName: name, FileSize: int64(len(data)), Checksum: sum, Data: data})
			return
		}
	}
	a.serverMu.Lock()
	if sess.missing[sum] == nil {
		sess.missing[sum] = &missingMedia{name: name, from: from, asked: map[string]bool{}}
	}
	a.serverMu.Unlock()
}

// askMissingMedia asks for each missing picture: its sender first, then each other member in
// turn, one at a time so it comes once.
func (a *App) askMissingMedia(sess *serverSession) {
	peers := a.node.GetPeersList()
	if len(peers) == 0 {
		return
	}
	type ask struct{ to, sum string }
	var asks []ask
	a.serverMu.Lock()
	for sum, m := range sess.missing {
		if time.Since(m.askedAt) < serverMediaRetry {
			continue
		}
		to := ""
		for _, p := range peers {
			if !m.asked[p.ID] && (to == "" || p.ID == m.from) {
				to = p.ID
			}
		}
		if to == "" {
			clear(m.asked) // everyone was asked; one may have it by now
			continue
		}
		m.asked[to], m.askedAt = true, time.Now()
		asks = append(asks, ask{to, sum})
	}
	a.serverMu.Unlock()
	for _, q := range asks {
		a.node.RequestMedia(q.to, q.sum)
	}
}

// sendServerMedia answers a member's request for a picture we keep, on disk or in memory.
func (a *App) sendServerMedia(from, sum string) {
	if sess := a.currentServer(); sess != nil && sess.Code != "" {
		if name, data, ok := LoadServerMedia(sess.Code, sum); ok {
			_ = a.node.SendFileBytesTo(from, name, data)
			return
		}
	}
	a.fileOfferMu.Lock()
	m := a.media["sum:"+sum]
	a.fileOfferMu.Unlock()
	if m != nil {
		_ = a.node.SendFileBytesTo(from, m.FileName, m.Data)
	}
}

// takeServerMedia keeps a picture that came because we asked for it; it reports false for
// any other file.
func (a *App) takeServerMedia(m *p2p.FileOffer) bool {
	sess := a.currentServer()
	if sess == nil || m.Checksum == "" {
		return false
	}
	a.serverMu.Lock()
	want := sess.missing[m.Checksum]
	delete(sess.missing, m.Checksum)
	a.serverMu.Unlock()
	if want == nil {
		return false
	}
	if sess.Code != "" {
		if err := SaveServerMedia(sess.Code, m.Checksum, want.name, m.Data); err != nil {
			a.room.AddLog(Tf("[SERVER] Could not keep %s: %v", want.name, err))
		}
	}
	m.TransferID, m.FileName = "sum:"+m.Checksum, want.name
	a.keepMedia(m)
	return true
}

// sendServerImage keeps a picture we send to the server and tells the room of it with a
// marker message; the members fetch it from us, now or when they next come in.
func (a *App) sendServerImage(sess *serverSession, name string, data []byte) {
	if len(data) > p2p.MaxFileTransferSize {
		a.room.SetToast(Tf("%s is too large to send", name))
		return
	}
	h := sha256.Sum256(data)
	sum := hex.EncodeToString(h[:])
	name = filepath.Base(name)
	if err := SaveServerMedia(sess.Code, sum, name, data); err != nil {
		a.room.SetToast(Tf("[SERVER] Could not keep %s: %v", name, err))
		return
	}
	ts := a.node.SendChatMessage(imageMarker(sum, name))
	a.room.addChatMessage(a.node.Nickname, a.node.LocalID, "/image "+name, "sum:"+sum, true, ts)
	a.keepMedia(&p2p.FileOffer{TransferID: "sum:" + sum, SenderID: a.node.LocalID, SenderNick: a.node.Nickname, FileName: name, FileSize: int64(len(data)), Checksum: sum, Data: data})
}

// serverImageToSend is the server a picture we send goes to as a server picture, or nil.
func (a *App) serverImageToSend(name string) *serverSession {
	if sess := a.currentServer(); sess != nil && sess.Code != "" && imageFileExts[strings.ToLower(filepath.Ext(name))] {
		return sess
	}
	return nil
}

// showServerMessage shows a live chat message of a server, a picture marker as its picture;
// it reports false for a message that is not a marker.
func (a *App) showServerMessage(senderID, nickname, text string, ts time.Time) bool {
	sum, name, ok := parseImageMarker(text)
	if !ok {
		return false
	}
	a.audio.PlaySound(engine.SoundChat)
	a.room.addChatMessage(nickname, senderID, "/image "+name, "sum:"+sum, false, ts)
	a.notifier.Notify(nickname, "/image "+name)
	a.wantServerMedia(sum, name, senderID)
	return true
}

// renameServer handles /rename <name> in a server.
func (a *App) renameServer(name string) {
	sess := a.currentServer()
	if sess == nil || sess.Code == "" {
		a.room.SetToast(T("Only a server can be renamed"))
		return
	}
	list, err := RenameServer(sess.Code, name)
	a.refreshServers(list, err)
	a.room.SetToast(Tf("Server renamed to %s", cleanServerName(name)))
}

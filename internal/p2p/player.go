package p2p

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/thebanri/limoni-voice/internal/engine"
	"github.com/thebanri/limoni-voice/internal/protocol"
	"github.com/thebanri/limoni-voice/internal/voice"
)

// The room's /player: one member (the owner) plays a folder of songs, streaming each as Opus
// frames in real time; every member can pause, seek or skip it by asking the owner.

// PlayerCommand is what a member asks of the room's player.
type PlayerCommand byte

const (
	PlayerToggle PlayerCommand = iota + 1 // pause, or play on
	PlayerSeekBy                          // argument: milliseconds forward (negative: back)
	PlayerSeekTo                          // argument: milliseconds from the start of the song
	PlayerSkip                            // argument: songs forward (negative: back)
	PlayerStop
)

const (
	playerBitrate      = 64000
	playerFrame        = 20 * time.Millisecond
	playerStateEvery   = time.Second
	playerStateTimeout = 4 * time.Second // a player not heard from this long is gone
	playerMaxTitle     = 200
)

// ErrPlayerBusy is returned when another member's player is on.
var ErrPlayerBusy = errors.New("someone else's player is on")

// PlayerState is what the room's player plays.
type PlayerState struct {
	OwnerID, OwnerNick string
	Title              string
	Index, Count       int           // song Index (from 0) of Count
	Pos, Dur           time.Duration // Dur is 0 when not known
	Paused             bool
	At                 time.Time // when Pos was current
}

// Position is where the song is now.
func (s PlayerState) Position() time.Duration {
	if s.Paused {
		return s.Pos
	}
	p := s.Pos + time.Since(s.At)
	if s.Dur > 0 {
		p = min(p, s.Dur)
	}
	return p
}

// PlayerSource opens a song as the engine's mono 16-bit PCM from `from` on, with its length
// (0 when not known).
type PlayerSource func(path string, from time.Duration) (io.ReadCloser, time.Duration, error)

type playerCmd struct {
	cmd PlayerCommand
	arg int32
}

// StartPlayer plays songs (paths opened with open) to the room, replacing our own player if
// one is on.
func (n *P2PNode) StartPlayer(songs []string, titles []string, open PlayerSource) error {
	if len(songs) == 0 || len(titles) != len(songs) {
		return errors.New("no songs")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.IsConnected {
		return errors.New("not in a room")
	}
	if st := n.player; n.playerCtrl == nil && st.OwnerID != "" && st.OwnerID != n.LocalID && time.Since(st.At) < playerStateTimeout {
		return ErrPlayerBusy
	}
	n.stopPlayerLocked()
	ctrl := make(chan playerCmd, 16)
	n.playerCtrl = ctrl
	go n.runPlayer(ctrl, songs, titles, open)
	return nil
}

// ControlPlayer asks the room's player to do cmd; it reports false when no player is on.
func (n *P2PNode) ControlPlayer(cmd PlayerCommand, arg int32) bool {
	n.mu.Lock()
	if n.playerCtrl != nil {
		select {
		case n.playerCtrl <- playerCmd{cmd, arg}:
		default:
		}
		n.mu.Unlock()
		return true
	}
	st, room := n.player, n.roomID
	if st.OwnerID == "" || time.Since(st.At) > playerStateTimeout {
		n.mu.Unlock()
		return false
	}
	n.seqCounter++
	seq := n.seqCounter
	n.mu.Unlock()
	n.sendToMember(st.OwnerID, &P2PPacket{
		Type:      PacketPlayerControl,
		RoomCode:  room,
		SenderID:  n.LocalID,
		Nickname:  n.Nickname,
		TargetID:  st.OwnerID,
		Seq:       seq,
		Payload:   binary.BigEndian.AppendUint32([]byte{byte(cmd)}, uint32(arg)),
		Timestamp: time.Now().UnixMilli(),
	}, protocol.FrameReliable)
	return true
}

// Player is what the room's player plays; ok is false when none is on.
func (n *P2PNode) Player() (st PlayerState, ok bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	st = n.player
	return st, st.OwnerID != "" && (n.playerCtrl != nil || time.Since(st.At) < playerStateTimeout)
}

// stopPlayerLocked stops our own player, if it is on.
func (n *P2PNode) stopPlayerLocked() {
	if n.playerCtrl != nil {
		select {
		case n.playerCtrl <- playerCmd{cmd: PlayerStop}:
		default:
		}
		n.playerCtrl = nil
	}
	if n.player.OwnerID == n.LocalID {
		n.player = PlayerState{}
	}
}

func (n *P2PNode) runPlayer(ctrl chan playerCmd, songs, titles []string, open PlayerSource) {
	var src io.ReadCloser
	defer func() {
		if src != nil {
			src.Close()
		}
		n.mu.Lock()
		mine := n.playerCtrl == ctrl
		if mine {
			n.playerCtrl = nil
			n.player = PlayerState{}
		}
		n.mu.Unlock()
		if mine {
			n.sendPlayerState(nil)
			if n.audio != nil {
				n.audio.StopMusic()
			}
		}
	}()
	enc, err := voice.NewMusicEncoder(engine.AudioSampleRate, engine.AudioFrameSamples, playerBitrate)
	if err != nil {
		n.log(fmt.Sprintf("[PLAYER] %v", err))
		return
	}

	idx, pos, paused := 0, time.Duration(0), false
	var dur time.Duration
	// load opens songs[idx] at pos, moving on past songs that do not open.
	load := func() bool {
		for range songs {
			if src != nil {
				src.Close()
				src = nil
			}
			if src, dur, err = open(songs[idx], pos); err == nil {
				return true
			}
			n.log(fmt.Sprintf("[PLAYER] %s: %v", titles[idx], err))
			idx, pos = (idx+1)%len(songs), 0
		}
		return false
	}
	if !load() {
		return
	}

	var seq uint32
	frame := make([]byte, engine.AudioChunkSize)
	tick := time.NewTicker(playerFrame / 2)
	defer tick.Stop()
	start, sent := time.Now(), 0
	var lastState time.Time
	for {
		select {
		case c := <-ctrl:
			switch c.cmd {
			case PlayerStop:
				return
			case PlayerToggle:
				paused = !paused
			case PlayerSeekBy, PlayerSeekTo:
				if c.cmd == PlayerSeekBy {
					pos += time.Duration(c.arg) * time.Millisecond
				} else {
					pos = time.Duration(c.arg) * time.Millisecond
				}
				pos = max(pos, 0)
				if !load() {
					return
				}
			case PlayerSkip:
				idx = ((idx+int(c.arg))%len(songs) + len(songs)) % len(songs)
				pos = 0
				if !load() {
					return
				}
			}
			start, sent, lastState = time.Now(), 0, time.Time{}
		case <-tick.C:
		}

		n.mu.RLock()
		on := n.IsConnected && n.playerCtrl == ctrl
		n.mu.RUnlock()
		if !on {
			return
		}

		due := int(time.Since(start)/playerFrame) + 1
		if due-sent > 10 {
			sent = due - 1 // we stalled; skip ahead instead of bursting
		}
		for !paused && sent < due {
			k, rerr := io.ReadFull(src, frame)
			if k == 0 && rerr != nil {
				if idx+1 >= len(songs) {
					return // the end of the folder
				}
				idx, pos = idx+1, 0
				if !load() {
					return
				}
				lastState = time.Time{}
				continue
			}
			clear(frame[k:])
			opus, eerr := enc.EncodePCM16LE(frame)
			if eerr != nil {
				return
			}
			seq++
			n.sendMusicFrame(seq, opus)
			pos += playerFrame
			sent++
		}

		if time.Since(lastState) >= playerStateEvery {
			lastState = time.Now()
			st := PlayerState{OwnerID: n.LocalID, OwnerNick: n.Nickname, Title: titles[idx], Index: idx, Count: len(songs), Pos: pos, Dur: dur, Paused: paused, At: lastState}
			n.mu.Lock()
			if n.playerCtrl == ctrl {
				n.player = st
			}
			n.mu.Unlock()
			n.sendPlayerState(&st)
		}
	}
}

func (n *P2PNode) sendMusicFrame(seq uint32, opus []byte) {
	ts := time.Now().UnixMilli()
	if n.audio != nil {
		n.audio.PlayMusic(n.LocalID, seq, ts, opus)
	}
	n.mu.RLock()
	room := n.roomID
	n.mu.RUnlock()
	n.sendToRoom(&P2PPacket{Type: PacketMusic, RoomCode: room, SenderID: n.LocalID, Seq: seq, Timestamp: ts, Payload: opus}, protocol.FrameRealtime)
}

// sendPlayerState tells the room what our player plays; nil: it stopped.
func (n *P2PNode) sendPlayerState(st *PlayerState) {
	var payload []byte
	if st != nil {
		payload = encodePlayerState(*st)
	}
	n.mu.RLock()
	room := n.roomID
	n.mu.RUnlock()
	n.sendToRoom(&P2PPacket{Type: PacketPlayerState, RoomCode: room, SenderID: n.LocalID, Nickname: n.Nickname, Payload: payload, Timestamp: time.Now().UnixMilli()}, protocol.FrameRealtime)
}

// handlePlayerPacketLocked takes a /player packet from another member; it reports whether pkt
// was one.
func (n *P2PNode) handlePlayerPacketLocked(pkt *P2PPacket) bool {
	switch pkt.Type {
	case PacketMusic:
		if n.audio != nil && n.player.OwnerID == pkt.SenderID && n.playerCtrl == nil {
			n.audio.PlayMusic(pkt.SenderID, pkt.Seq, pkt.Timestamp, pkt.Payload)
		}
	case PacketPlayerState:
		if pkt.Timestamp <= n.playerTs && n.player.OwnerID == pkt.SenderID {
			return true // a late or second copy
		}
		if len(pkt.Payload) == 0 {
			if n.player.OwnerID == pkt.SenderID {
				n.player = PlayerState{}
				if n.audio != nil {
					n.audio.StopMusic()
				}
			}
			return true
		}
		st, ok := decodePlayerState(pkt.Payload)
		if !ok {
			return true
		}
		if n.playerCtrl != nil {
			if pkt.SenderID > n.LocalID {
				return true // two players started at once: the lower ID keeps playing
			}
			n.stopPlayerLocked()
		}
		st.OwnerID, st.OwnerNick, st.At = pkt.SenderID, pkt.Nickname, time.Now()
		n.player, n.playerTs = st, pkt.Timestamp
	case PacketPlayerControl:
		if pkt.TargetID != n.LocalID || n.playerCtrl == nil || len(pkt.Payload) != 5 {
			return true
		}
		c := playerCmd{PlayerCommand(pkt.Payload[0]), int32(binary.BigEndian.Uint32(pkt.Payload[1:]))}
		select {
		case n.playerCtrl <- c:
		default:
		}
	default:
		return false
	}
	return true
}

// encodePlayerState lays out [paused u8][index u16][count u16][pos ms u32][dur ms u32][title].
func encodePlayerState(st PlayerState) []byte {
	b := []byte{byte(btoi(st.Paused))}
	b = binary.BigEndian.AppendUint16(b, uint16(st.Index))
	b = binary.BigEndian.AppendUint16(b, uint16(st.Count))
	b = binary.BigEndian.AppendUint32(b, uint32(st.Pos.Milliseconds()))
	b = binary.BigEndian.AppendUint32(b, uint32(st.Dur.Milliseconds()))
	return append(b, clipText(st.Title, playerMaxTitle)...)
}

func decodePlayerState(b []byte) (st PlayerState, ok bool) {
	if len(b) < 13 {
		return st, false
	}
	st.Paused = b[0] == 1
	st.Index, st.Count = int(binary.BigEndian.Uint16(b[1:])), int(binary.BigEndian.Uint16(b[3:]))
	st.Pos = time.Duration(binary.BigEndian.Uint32(b[5:])) * time.Millisecond
	st.Dur = time.Duration(binary.BigEndian.Uint32(b[9:])) * time.Millisecond
	st.Title = clipText(string(b[13:]), playerMaxTitle)
	return st, st.Count > 0 && st.Index < st.Count
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

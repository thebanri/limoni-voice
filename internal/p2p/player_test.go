package p2p

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
	"time"

	"github.com/thebanri/limoni-voice/internal/engine"
)

func TestPlayerStateRoundTrip(t *testing.T) {
	in := PlayerState{Title: "şarkı.mp3", Index: 2, Count: 5, Pos: 61500 * time.Millisecond, Dur: 3 * time.Minute, Paused: true}
	got, ok := decodePlayerState(encodePlayerState(in))
	if !ok || got.Title != in.Title || got.Index != 2 || got.Count != 5 || got.Pos != in.Pos || got.Dur != in.Dur || !got.Paused {
		t.Fatalf("got %+v, ok=%v", got, ok)
	}
	if _, ok := decodePlayerState(encodePlayerState(in)[:12]); ok {
		t.Fatal("a cut state decoded")
	}
}

// waitPlayer polls n's player until cond holds.
func waitPlayer(t *testing.T, n *P2PNode, cond func(PlayerState, bool) bool) PlayerState {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		st, ok := n.Player()
		if cond(st, ok) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("player stuck at %+v (on=%v)", st, ok)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Our own player pauses, skips, takes a member's command and stops.
func TestPlayerControls(t *testing.T) {
	n := testRoomNode("me", "room")
	opened := make(chan string, 8)
	src := func(path string, from time.Duration) (io.ReadCloser, time.Duration, error) {
		opened <- path
		return io.NopCloser(bytes.NewReader(make([]byte, 10*engine.AudioSampleRate*2))), 10 * time.Second, nil
	}
	if err := n.StartPlayer([]string{"/a.mp3", "/b.mp3"}, []string{"a", "b"}, src); err != nil {
		t.Fatal(err)
	}
	st := waitPlayer(t, n, func(st PlayerState, ok bool) bool { return ok })
	if st.OwnerID != "me" || st.Count != 2 || st.Title != "a" || st.Dur != 10*time.Second {
		t.Fatalf("state %+v", st)
	}

	n.ControlPlayer(PlayerToggle, 0)
	waitPlayer(t, n, func(st PlayerState, ok bool) bool { return st.Paused })

	// A member's command comes as a packet addressed to us.
	n.mu.Lock()
	n.handlePlayerPacketLocked(&P2PPacket{Type: PacketPlayerControl, SenderID: "you", TargetID: "me", Payload: binary.BigEndian.AppendUint32([]byte{byte(PlayerSkip)}, 1)})
	n.mu.Unlock()
	waitPlayer(t, n, func(st PlayerState, ok bool) bool { return st.Index == 1 && st.Title == "b" })

	n.ControlPlayer(PlayerStop, 0)
	waitPlayer(t, n, func(st PlayerState, ok bool) bool { return !ok })
	if got := len(opened); got != 2 {
		t.Fatalf("opened %d songs, want 2", got)
	}
}

// A member's state shows its player here; its stop clears it, and a busy room refuses ours.
func TestPlayerRemoteState(t *testing.T) {
	n := testRoomNode("me", "room")
	now := time.Now().UnixMilli()
	n.mu.Lock()
	n.handlePlayerPacketLocked(&P2PPacket{Type: PacketPlayerState, SenderID: "you", Nickname: "You", Timestamp: now, Payload: encodePlayerState(PlayerState{Title: "x", Count: 1})})
	n.mu.Unlock()
	if st, ok := n.Player(); !ok || st.OwnerID != "you" || st.OwnerNick != "You" {
		t.Fatalf("state %+v, on=%v", st, ok)
	}
	if err := n.StartPlayer([]string{"/a"}, []string{"a"}, nil); err != ErrPlayerBusy {
		t.Fatalf("start over a member's player: %v", err)
	}
	n.mu.Lock()
	n.handlePlayerPacketLocked(&P2PPacket{Type: PacketPlayerState, SenderID: "you", Timestamp: now + 1})
	n.mu.Unlock()
	if _, ok := n.Player(); ok {
		t.Fatal("player still on after its stop")
	}
}

// A member hears of the host's player over the relay and pauses it; the host's stop reaches it.
func TestPlayerOverRelay(t *testing.T) {
	relayURL, _ := startTestRelay(t)
	host := newRelayNode(t, "player_host", "Alice", relayURL)
	joiner := newRelayNode(t, "player_joiner", "Bob", relayURL)
	code := "4242-amber-falcon-river"
	host.HostRoom(code)
	waitFor(t, "host registered on relay", 3*time.Second, func() bool {
		host.mu.RLock()
		defer host.mu.RUnlock()
		return host.hostToken != ""
	})
	if res := joinAndWait(t, joiner, code, 5*time.Second); !res.ok {
		t.Fatalf("join failed: %+v", res)
	}
	waitFor(t, "host sees joiner", 3*time.Second, func() bool { return host.GetPeer("player_joiner") != nil })

	src := func(string, time.Duration) (io.ReadCloser, time.Duration, error) {
		return io.NopCloser(bytes.NewReader(make([]byte, 60*engine.AudioSampleRate*2))), time.Minute, nil
	}
	if err := host.StartPlayer([]string{"/s.mp3"}, []string{"s"}, src); err != nil {
		t.Fatal(err)
	}
	waitPlayer(t, joiner, func(st PlayerState, ok bool) bool { return ok && st.OwnerNick == "Alice" && st.Title == "s" })
	if !joiner.ControlPlayer(PlayerToggle, 0) {
		t.Fatal("the joiner sees no player to control")
	}
	waitPlayer(t, host, func(st PlayerState, ok bool) bool { return st.Paused })
	waitPlayer(t, joiner, func(st PlayerState, ok bool) bool { return st.Paused })
	host.ControlPlayer(PlayerStop, 0)
	waitPlayer(t, joiner, func(st PlayerState, ok bool) bool { return !ok })
}

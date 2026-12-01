package p2p

import (
	"sync"
	"testing"
	"time"
)

// Two members of a server, each with chat the other lacks, end up with both; a picture asked
// of one member goes to the asker only.
func TestServerSyncOverRelay(t *testing.T) {
	relayURL, _ := startTestRelay(t)
	host := newRelayNode(t, "srv_host", "Alice", relayURL)
	joiner := newRelayNode(t, "srv_joiner", "Bob", relayURL)
	third := newRelayNode(t, "srv_third", "Cem", relayURL)
	code := "4242-amber-falcon-river"
	var mu sync.Mutex
	asked := ""
	host.OnMediaRequest = func(from, sum string) {
		mu.Lock()
		asked = from + "/" + sum
		mu.Unlock()
		_ = host.SendFileBytesTo(from, "a.png", []byte("picture"))
	}
	got := map[string]string{}
	for _, n := range []*P2PNode{joiner, third} {
		n.OnFileOfferReceived = func(o *FileOffer) {
			mu.Lock()
			got[n.LocalID] = string(o.Data)
			mu.Unlock()
		}
	}

	host.SetRoomLimit(5)
	joiner.SetRoomLimit(2) // left from a room it hosted before: forgotten on joining
	host.HostRoom(code)
	host.SeedChatHistory([]ChatEntry{{SenderID: "old1", Nickname: "Old", Text: "from the host", Timestamp: time.UnixMilli(1000)}})
	waitFor(t, "host registered on relay", 3*time.Second, func() bool {
		host.mu.RLock()
		defer host.mu.RUnlock()
		return host.hostToken != ""
	})
	for _, n := range []*P2PNode{joiner, third} {
		if res := joinAndWait(t, n, code, 5*time.Second); !res.ok {
			t.Fatalf("join failed: %+v", res)
		}
	}
	if l := joiner.KnownRoomLimit(); l != 0 && l != 5 {
		t.Fatalf("a joiner knows the limit as %d before the host said it", l)
	}
	waitFor(t, "the host's limit heard", 6*time.Second, func() bool { return joiner.KnownRoomLimit() == 5 })
	joiner.SeedChatHistory([]ChatEntry{{SenderID: "old2", Nickname: "Old", Text: "from the joiner", Timestamp: time.UnixMilli(2000)}})
	joiner.ShareChatHistory()

	has := func(n *P2PNode, text string) bool {
		for _, e := range n.ChatHistory() {
			if e.Text == text {
				return true
			}
		}
		return false
	}
	waitFor(t, "chat merged both ways", 6*time.Second, func() bool {
		return has(host, "from the joiner") && has(joiner, "from the host") && has(third, "from the joiner")
	})

	sum := "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	joiner.RequestMedia("srv_host", sum)
	waitFor(t, "picture sent to the asker", 5*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return got["srv_joiner"] == "picture"
	})
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if asked != "srv_joiner/"+sum {
		t.Fatalf("host was asked %q", asked)
	}
	if _, ok := got["srv_third"]; ok {
		t.Fatal("a picture sent to one member reached another")
	}
}

package p2p

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thebanri/limoni-voice/internal/relay"
)

// A restarted relay (a rebooted server) has forgotten every room. The host opens its room on
// it again and the member must get back in, even when it reconnects first: when the host then
// leaves, the member holds the room and whoever opens the same key meets it there.
func TestRelayRestartKeepsMemberInRoom(t *testing.T) {
	var current atomic.Pointer[http.Handler]
	restart := func() {
		h := relay.New(relay.Config{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).Handler()
		current.Store(&h)
	}
	restart()
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		(*current.Load()).ServeHTTP(w, r)
	}))
	t.Cleanup(hs.Close)
	relayURL := "ws" + strings.TrimPrefix(hs.URL, "http") + "/ws"

	host := newRelayNode(t, "rr_host", "Alice", relayURL)
	member := newRelayNode(t, "rr_member", "Bob", relayURL)
	code := "9696-amber-falcon-river"
	host.HostRoom(code)
	waitFor(t, "host registered", 3*time.Second, func() bool {
		host.mu.RLock()
		defer host.mu.RUnlock()
		return host.hostToken != ""
	})
	if res := joinAndWait(t, member, code, 5*time.Second); !res.ok {
		t.Fatalf("join failed: %+v", res)
	}
	token := func(n *P2PNode) string {
		n.mu.RLock()
		defer n.mu.RUnlock()
		return n.memberToken
	}
	drop := func(n *P2PNode) {
		n.mu.RLock()
		defer n.mu.RUnlock()
		_ = n.wsConn.Close()
	}
	old := token(member)

	restart()
	drop(member) // it finds no room yet
	time.Sleep(time.Second)
	drop(host)

	waitFor(t, "member admitted to the new relay", 20*time.Second, func() bool { return token(member) != old })

	host.LeaveRoom()
	waitFor(t, "member holds the room", 5*time.Second, func() bool {
		member.mu.RLock()
		defer member.mu.RUnlock()
		return member.IsConnected && member.IsHost
	})
	late := newRelayNode(t, "rr_late", "Alice", relayURL)
	if res := joinAndWait(t, late, code, 5*time.Second); !res.ok || res.host != "Bob" {
		t.Fatalf("the returning host did not meet the member: %+v", res)
	}
}

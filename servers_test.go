package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thebanri/limoni-voice/internal/p2p"
)

func useTempConfig(t *testing.T) string {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	t.Setenv("AppData", dir)
	return dir
}

// The list keeps keys sealed on disk; add, rename and remove keep the rest of it.
func TestServerList(t *testing.T) {
	dir := useTempConfig(t)
	a := Server{Name: "  Bizim\n sunucu ", Code: "1234-amber-falcon-river"}
	b := Server{Name: "", Code: "5678-neon-lunar-wave"}
	if _, err := AddServer(a); err != nil {
		t.Fatal(err)
	}
	if _, err := AddServer(b); err != nil {
		t.Fatal(err)
	}
	if list, _ := AddServer(a); len(list) != 2 {
		t.Fatalf("adding a key twice made %d servers", len(list))
	}
	list := LoadServers()
	if len(list) != 2 || list[0].Name != "Bizim sunucu" || list[0].Code != a.Code || list[1].Name != T("Server") {
		t.Fatalf("list %+v", list)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "limoni-voice", "servers", "servers.json"))
	if len(raw) == 0 || bytes.Contains(raw, []byte("amber-falcon")) {
		t.Fatalf("servers.json holds the key in the clear: %s", raw)
	}
	RenameServer(b.Code, "Oyun")
	SetServerLimit(b.Code, 5)
	RemoveServer(a.Code)
	if list := LoadServers(); len(list) != 1 || list[0].Name != "Oyun" || list[0].Limit != 5 {
		t.Fatalf("after rename and remove: %+v", list)
	}
}

func TestServerChatAndMedia(t *testing.T) {
	useTempConfig(t)
	code := "1234-amber-falcon-river"
	if LoadServerChat(code) != nil {
		t.Fatal("a new server has chat")
	}
	chat := []p2p.ChatEntry{{SenderID: "p1", Nickname: "Ali", Text: "selam", Timestamp: time.UnixMilli(1700000000000)}}
	if err := SaveServerChat(code, chat); err != nil {
		t.Fatal(err)
	}
	if got := LoadServerChat(code); len(got) != 1 || got[0].Text != "selam" || !got[0].Timestamp.Equal(chat[0].Timestamp) {
		t.Fatalf("chat %+v", got)
	}

	data := []byte("not really a png")
	h := sha256.Sum256(data)
	sum := hex.EncodeToString(h[:])
	if err := SaveServerMedia(code, sum, "a.png", data); err != nil {
		t.Fatal(err)
	}
	if name, got, ok := LoadServerMedia(code, sum); !ok || name != "a.png" || !bytes.Equal(got, data) {
		t.Fatalf("picture %q %q %v", name, got, ok)
	}
	if err := SaveServerMedia(code, "../../evil", "a.png", data); err == nil {
		t.Fatal("a checksum naming another folder was taken")
	}
	if _, _, ok := LoadServerMedia(code, "../servers.json"); ok {
		t.Fatal("read a file outside the pictures")
	}

	// Past maxServerMedia the oldest go.
	dir, _ := serverDataDir(code)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(dir, "media", sum), old, old)
	for i := range maxServerMedia {
		s := sha256.Sum256([]byte(fmt.Sprint(i)))
		if err := SaveServerMedia(code, hex.EncodeToString(s[:]), "b.png", nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, ok := LoadServerMedia(code, sum); ok {
		t.Fatal("the oldest picture was kept past the limit")
	}
}

func TestImageMarker(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	if s, name, ok := parseImageMarker(imageMarker(sum, "ekran görüntüsü.png")); !ok || s != sum || name != "ekran görüntüsü.png" {
		t.Fatalf("got %q %q %v", s, name, ok)
	}
	if label, id := chatDisplay(imageMarker(sum, "x.jpg")); label != "/image x.jpg" || id != "sum:"+sum {
		t.Fatalf("shown as %q %q", label, id)
	}
	for _, text := range []string{"selam", imageMarker("12", "x.png"), imageMarker(sum, "x.exe"), serverImageMarker + sum} {
		if _, _, ok := parseImageMarker(text); ok {
			t.Fatalf("%q read as a picture", text)
		}
	}
	if _, name, _ := parseImageMarker(imageMarker(sum, "../../a.png")); strings.ContainsAny(name, "/\\") {
		t.Fatalf("name keeps a path: %q", name)
	}
}

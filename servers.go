package main

// Servers: rooms with a fixed key, listed in the lobby. Every member keeps a server's chat and
// pictures on its own disk, sealed with a key of this computer, and the members hand each
// other what they lack when they meet, so whoever opens the server next opens it with what
// was said in it. Nothing of it is kept on the relay.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/thebanri/limoni-voice/internal/p2p"
)

const (
	// serverImageMarker starts a chat message standing for a picture the server's members
	// keep: marker, its SHA-256 in hex, a space, its file name.
	serverImageMarker = "\x01img "
	maxServerMedia    = 200 // pictures a server keeps on disk; the oldest go first
	maxServers        = 20
	maxServerName     = 32
)

// Server is a server in the lobby's list.
type Server struct {
	Name  string
	Code  string
	Limit int // members it holds; 0: p2p.MaxPeers
}

// serverDisk is a server as servers.json holds it: the key sealed.
type serverDisk struct {
	Name  string `json:"name"`
	Code  []byte `json:"code"`
	Limit int    `json:"limit,omitempty"`
}

var serverFilesMu sync.Mutex // servers.json and the servers' folders

// serversDir is the folder of servers.json, the sealing key and each server's folder.
func serversDir() (string, error) {
	path, err := getConfigFilePath()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(filepath.Dir(path), "servers")
	return dir, os.MkdirAll(dir, 0o700)
}

// serverAEAD seals the servers' files with a key kept beside them, made on first use.
// shortcut: the key sits on the same disk, so this keeps the files unreadable when copied on
// their own, not from someone with the user's account; a passphrase would be the upgrade.
func serverAEAD() (cipher.AEAD, error) {
	serverKeyMu.Lock()
	defer serverKeyMu.Unlock()
	if serverKey != nil {
		return serverKey, nil
	}
	dir, err := serversDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "key")
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		if _, err = rand.Read(key); err == nil {
			err = writePrivateFile(path, key)
		}
	}
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, errors.New("servers key is damaged")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	serverKey, err = cipher.NewGCM(block)
	return serverKey, err
}

var (
	serverKeyMu sync.Mutex
	serverKey   cipher.AEAD
)

func sealServerData(plain []byte) ([]byte, error) {
	aead, err := serverAEAD()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, plain, nil), nil
}

func openServerData(sealed []byte) ([]byte, error) {
	aead, err := serverAEAD()
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, errors.New("sealed data too short")
	}
	return aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], nil)
}

// LoadServers is the lobby's list of servers.
func LoadServers() []Server {
	serverFilesMu.Lock()
	defer serverFilesMu.Unlock()
	return loadServersLocked()
}

func loadServersLocked() []Server {
	dir, err := serversDir()
	if err != nil {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(dir, "servers.json"))
	if err != nil {
		return nil
	}
	var disk []serverDisk
	if json.Unmarshal(data, &disk) != nil {
		return nil
	}
	var out []Server
	for _, d := range disk {
		if code, err := openServerData(d.Code); err == nil {
			out = append(out, Server{Name: d.Name, Code: string(code), Limit: d.Limit})
		}
	}
	return out
}

func saveServersLocked(list []Server) error {
	dir, err := serversDir()
	if err != nil {
		return err
	}
	disk := make([]serverDisk, 0, len(list))
	for _, s := range list {
		code, err := sealServerData([]byte(s.Code))
		if err != nil {
			return err
		}
		disk = append(disk, serverDisk{Name: s.Name, Code: code, Limit: s.Limit})
	}
	data, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(filepath.Join(dir, "servers.json"), data)
}

// updateServers changes the list of servers on disk and returns it.
func updateServers(mutate func([]Server) []Server) ([]Server, error) {
	serverFilesMu.Lock()
	defer serverFilesMu.Unlock()
	list := mutate(loadServersLocked())
	return list, saveServersLocked(list)
}

// AddServer puts a server in the list, unless one with its key is there; it returns the list.
func AddServer(s Server) ([]Server, error) {
	s.Name = cleanServerName(s.Name)
	var full bool
	list, err := updateServers(func(list []Server) []Server {
		if slices.ContainsFunc(list, func(o Server) bool { return o.Code == s.Code }) {
			return list
		}
		if full = len(list) >= maxServers; full {
			return list
		}
		return append(list, s)
	})
	if err == nil && full {
		err = errors.New(Tf("You have %d servers already; remove one first", maxServers))
	}
	return list, err
}

// RemoveServer takes the server with code off the list. Its chat and pictures stay on disk:
// adding it again brings them back.
func RemoveServer(code string) ([]Server, error) {
	return updateServers(func(list []Server) []Server {
		return slices.DeleteFunc(list, func(o Server) bool { return o.Code == code })
	})
}

// SetServerLimit keeps how many members the server with code holds.
func SetServerLimit(code string, limit int) ([]Server, error) {
	return updateServers(func(list []Server) []Server {
		for i := range list {
			if list[i].Code == code {
				list[i].Limit = limit
			}
		}
		return list
	})
}

// RenameServer names the server with code.
func RenameServer(code, name string) ([]Server, error) {
	return updateServers(func(list []Server) []Server {
		for i := range list {
			if list[i].Code == code {
				list[i].Name = cleanServerName(name)
			}
		}
		return list
	})
}

func cleanServerName(name string) string {
	name = strings.Join(strings.FieldsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if name == "" {
		name = T("Server")
	}
	return clipToWidth(name, maxServerName)
}

// serverDataDir is the folder of a server's chat and pictures.
func serverDataDir(code string) (string, error) {
	dir, err := serversDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(code))
	d := filepath.Join(dir, hex.EncodeToString(sum[:8]))
	return d, os.MkdirAll(filepath.Join(d, "media"), 0o700)
}

// LoadServerChat is the chat kept for the server with code, oldest first.
func LoadServerChat(code string) []p2p.ChatEntry {
	serverFilesMu.Lock()
	defer serverFilesMu.Unlock()
	dir, err := serverDataDir(code)
	if err != nil {
		return nil
	}
	sealed, err := os.ReadFile(filepath.Join(dir, "chat"))
	if err != nil {
		return nil
	}
	plain, err := openServerData(sealed)
	if err != nil {
		return nil
	}
	var entries []p2p.ChatEntry
	_ = json.Unmarshal(plain, &entries)
	return entries
}

// SaveServerChat keeps entries as the server's chat.
func SaveServerChat(code string, entries []p2p.ChatEntry) error {
	plain, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	sealed, err := sealServerData(plain)
	if err != nil {
		return err
	}
	serverFilesMu.Lock()
	defer serverFilesMu.Unlock()
	dir, err := serverDataDir(code)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, "chat.tmp")
	if err := writePrivateFile(tmp, sealed); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "chat")) // a crash mid-write leaves the old chat
}

// validMediaSum reports whether s is a SHA-256 in lowercase hex, safe as a file name.
func validMediaSum(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// SaveServerMedia keeps a picture of the server, by its SHA-256 (sum), dropping the oldest
// past maxServerMedia.
func SaveServerMedia(code, sum, name string, data []byte) error {
	if !validMediaSum(sum) {
		return errors.New("bad picture checksum")
	}
	sealed, err := sealServerData(append([]byte(name+"\x00"), data...))
	if err != nil {
		return err
	}
	serverFilesMu.Lock()
	defer serverFilesMu.Unlock()
	dir, err := serverDataDir(code)
	if err != nil {
		return err
	}
	media := filepath.Join(dir, "media")
	if err := writePrivateFile(filepath.Join(media, sum), sealed); err != nil {
		return err
	}
	entries, err := os.ReadDir(media)
	if err != nil || len(entries) <= maxServerMedia {
		return nil
	}
	type kept struct {
		name string
		at   time.Time
	}
	var all []kept
	for _, e := range entries {
		if fi, err := e.Info(); err == nil {
			all = append(all, kept{e.Name(), fi.ModTime()})
		}
	}
	slices.SortFunc(all, func(a, b kept) int { return a.at.Compare(b.at) })
	for _, k := range all[:max(0, len(all)-maxServerMedia)] {
		_ = os.Remove(filepath.Join(media, k.name))
	}
	return nil
}

// LoadServerMedia is a picture the server keeps, by its SHA-256.
func LoadServerMedia(code, sum string) (name string, data []byte, ok bool) {
	if !validMediaSum(sum) {
		return "", nil, false
	}
	serverFilesMu.Lock()
	defer serverFilesMu.Unlock()
	dir, err := serverDataDir(code)
	if err != nil {
		return "", nil, false
	}
	sealed, err := os.ReadFile(filepath.Join(dir, "media", sum))
	if err != nil {
		return "", nil, false
	}
	plain, err := openServerData(sealed)
	if err != nil {
		return "", nil, false
	}
	name, rest, found := strings.Cut(string(plain), "\x00")
	return name, []byte(rest), found
}

// imageMarker is the chat message standing for a server picture.
func imageMarker(sum, name string) string { return serverImageMarker + sum + " " + name }

// parseImageMarker reads a picture's SHA-256 and file name from a chat message; ok is false
// for any other message, or a marker naming no picture.
func parseImageMarker(text string) (sum, name string, ok bool) {
	rest, found := strings.CutPrefix(text, serverImageMarker)
	if !found {
		return "", "", false
	}
	sum, name, _ = strings.Cut(rest, " ")
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '/' || r == '\\' {
			return -1
		}
		return r
	}, name)
	return sum, name, validMediaSum(sum) && imageFileExts[strings.ToLower(filepath.Ext(name))]
}

// chatDisplay is how a chat message shows: a picture marker as the picture's message, which
// opens mediaID; anything else as itself.
func chatDisplay(text string) (label, mediaID string) {
	if sum, name, ok := parseImageMarker(text); ok {
		return "/image " + name, "sum:" + sum
	}
	return text, ""
}

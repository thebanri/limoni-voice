package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/thebanri/limoni-voice/internal/audioio"
	"github.com/thebanri/limoni-voice/internal/engine"
)

func TestParseFFmpegDuration(t *testing.T) {
	if got := parseFFmpegDuration("00:03:21.45, start: 0.000000, bitrate: 320 kb/s"); got != 3*time.Minute+21450*time.Millisecond {
		t.Fatalf("got %v", got)
	}
	if got := parseFFmpegDuration("N/A, start"); got != 0 {
		t.Fatalf("N/A read as %v", got)
	}
}

// A folder plays its sound files by name; a song opens at a point with its length.
func TestPlayerSongsAndOpen(t *testing.T) {
	ffmpeg := audioio.FindTool("ffmpeg")
	if ffmpeg == "" {
		t.Skip("no ffmpeg")
	}
	dir := t.TempDir()
	song := filepath.Join(dir, "b.wav")
	if out, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=duration=3", song).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, name := range []string{"a.mp3.txt", "notes.txt"} {
		_ = os.WriteFile(filepath.Join(dir, name), nil, 0o644)
	}
	songs, err := playerSongs(dir)
	if err != nil || len(songs) != 1 || songs[0] != song {
		t.Fatalf("songs %v, %v", songs, err)
	}

	r, dur, err := openSong(song, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	pcm, _ := io.ReadAll(r)
	r.Close()
	if dur != 3*time.Second {
		t.Fatalf("length %v", dur)
	}
	if want := engine.AudioSampleRate * 2; len(pcm) < want*9/10 || len(pcm) > want*11/10 {
		t.Fatalf("1 s left of the song is %d bytes, want about %d", len(pcm), want)
	}
	if _, _, err := openSong(filepath.Join(dir, "notes.txt"), 0); err == nil {
		t.Fatal("a text file opened as a song")
	}
}

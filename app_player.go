package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/thebanri/limoni-voice/internal/audioio"
	"github.com/thebanri/limoni-voice/internal/engine"
	"github.com/thebanri/limoni-voice/internal/p2p"
	"github.com/thebanri/limoni/core/cell"
	"github.com/thebanri/limoni/core/driver"
)

// playerCommand handles /player: /player <folder or file> plays it to the room, /player alone
// pauses or plays on, and /player next, prev or stop do what they say. Anyone in the room can
// control the player, whoever started it.
func (a *App) playerCommand(text string) {
	arg := strings.TrimSpace(text[len("/player"):])
	switch strings.ToLower(arg) {
	case "":
		if !a.node.ControlPlayer(p2p.PlayerToggle, 0) {
			a.room.SetToast(T("Usage: /player <folder or file>, then /player to pause, /player next, prev or stop"))
		}
		return
	case "next", "prev", "stop":
		cmd, n := p2p.PlayerSkip, int32(1)
		if arg == "prev" {
			n = -1
		} else if arg == "stop" {
			cmd = p2p.PlayerStop
		}
		if !a.node.ControlPlayer(cmd, n) {
			a.room.SetToast(T("No player is on"))
		}
		return
	}
	songs, err := playerSongs(cleanFilePath(arg))
	if err != nil {
		a.room.SetToast(err.Error())
		return
	}
	titles := make([]string, len(songs))
	for i, s := range songs {
		titles[i] = strings.TrimSuffix(filepath.Base(s), filepath.Ext(s))
	}
	switch err := a.node.StartPlayer(songs, titles, openSong); {
	case errors.Is(err, p2p.ErrPlayerBusy):
		st, _ := a.node.Player()
		a.room.SetToast(Tf("%s's player is on; stop it first: /player stop", st.OwnerNick))
	case err != nil:
		a.room.SetToast(Tf("Could not start the player: %v", err))
	default:
		a.room.SetToast(Tf("Playing %d songs to the room", len(songs)))
	}
}

// playerSongs is the sound files of a folder, by name, or the one file path names.
func playerSongs(path string) ([]string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, errors.New(Tf("File not found: %s", path))
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	if !fi.IsDir() {
		return []string{path}, nil
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	var songs []string
	for _, e := range entries {
		if !e.IsDir() && soundFileExts[strings.ToLower(filepath.Ext(e.Name()))] {
			songs = append(songs, filepath.Join(path, e.Name()))
		}
	}
	if len(songs) == 0 {
		return nil, errors.New(Tf("No songs in %s", path))
	}
	slices.Sort(songs)
	return songs, nil
}

// openSong decodes a song from `from` on with ffmpeg, as the player wants it.
func openSong(path string, from time.Duration) (io.ReadCloser, time.Duration, error) {
	ffmpeg := audioio.FindTool("ffmpeg")
	if ffmpeg == "" {
		return nil, 0, errors.New(T("ffmpeg not found"))
	}
	cmd := exec.Command(ffmpeg, "-hide_banner", "-nostdin", "-nostats",
		"-ss", strconv.FormatFloat(from.Seconds(), 'f', 3, 64), "-i", path,
		"-vn", "-f", "s16le", "-ac", "1", "-ar", strconv.Itoa(engine.AudioSampleRate), "pipe:1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, 0, err
	}
	if err := cmd.Start(); err != nil {
		return nil, 0, err
	}
	// ffmpeg names the input's length, then its output, before it writes any sound.
	var dur time.Duration
	var last string
	sc := bufio.NewScanner(stderr)
	started := false
	for sc.Scan() {
		last = strings.TrimSpace(sc.Text())
		if i := strings.Index(last, "Duration: "); i >= 0 {
			dur = parseFFmpegDuration(last[i+len("Duration: "):])
		}
		if strings.HasPrefix(last, "Output #0") {
			started = true
			break
		}
	}
	if !started {
		_ = cmd.Wait()
		return nil, 0, errors.New(last)
	}
	go func() { _, _ = io.Copy(io.Discard, stderr) }()
	return &songReader{cmd: cmd, ReadCloser: out}, dur, nil
}

// parseFFmpegDuration reads ffmpeg's "00:03:21.45, start: ..."; 0 when it is not a length.
func parseFFmpegDuration(s string) time.Duration {
	s, _, _ = strings.Cut(s, ",")
	var h, m int
	var sec float64
	if n, _ := fmt.Sscanf(s, "%d:%d:%f", &h, &m, &sec); n != 3 {
		return 0
	}
	return time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(sec*float64(time.Second))
}

type songReader struct {
	io.ReadCloser
	cmd *exec.Cmd
}

func (s *songReader) Close() error {
	_ = s.cmd.Process.Kill()
	s.ReadCloser.Close()
	return s.cmd.Wait()
}

// playerBarWidth is how many columns the player's progress bar takes.
const playerBarWidth = 20

// playerItems are the room's player controls while it is on: what plays, the buttons, a bar
// that seeks where it is clicked, and the volume it plays at here.
func (r *RoomView) playerItems(node *p2p.P2PNode, audio *engine.AudioEngine) []flowItem {
	st, ok := node.Player()
	if !ok {
		return nil
	}
	theme := CurrentTheme()
	style := cell.Style{Fg: theme.Accent, Bg: theme.SurfaceBg, Modifier: cell.ModifierBold}
	ctl := func(cmd p2p.PlayerCommand, arg int32) func(driver.MouseEvent) {
		return func(driver.MouseEvent) { node.ControlPlayer(cmd, arg) }
	}

	pos := st.Position()
	title := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, st.Title)
	info := flowItem{
		label:   fmt.Sprintf("♪ %s (%d/%d) %s", clipToWidth(title, 28), st.Index+1, st.Count, st.OwnerNick),
		short:   "♪ " + clipToWidth(title, 14),
		style:   style,
		onClick: ctl(p2p.PlayerToggle, 0),
	}

	play := " || "
	if st.Paused {
		play = " >  "
	}
	buttons := flowItem{
		label: "[|<][-10][" + play + "][+10][>|][x]",
		style: style,
		zones: []flowZone{
			{0, 4, ctl(p2p.PlayerSkip, -1)},
			{4, 5, ctl(p2p.PlayerSeekBy, -10000)},
			{9, 6, ctl(p2p.PlayerToggle, 0)},
			{15, 5, ctl(p2p.PlayerSeekBy, 10000)},
			{20, 4, ctl(p2p.PlayerSkip, 1)},
			{24, 3, ctl(p2p.PlayerStop, 0)},
		},
	}

	clock := formatClock(pos)
	if st.Dur > 0 {
		clock += "/" + formatClock(st.Dur)
	}
	bar := flowItem{label: clock, style: style}
	if st.Dur > 0 {
		filled := int(int64(pos) * playerBarWidth / int64(st.Dur))
		bar.label = strings.Repeat("━", filled) + "●" + strings.Repeat("─", max(0, playerBarWidth-filled-1)) + " " + clock
		for i := range playerBarWidth {
			to := int32(st.Dur.Milliseconds() * int64(i) / playerBarWidth)
			bar.zones = append(bar.zones, flowZone{uint16(i), 1, ctl(p2p.PlayerSeekTo, to)})
		}
	}

	setVol := func(d float64) func(driver.MouseEvent) {
		return func(driver.MouseEvent) {
			r.SetToast(Tf("Player volume: %.0f%%", audio.SetMusicVolume(audio.MusicVolume()+d)*100))
		}
	}
	vol := flowItem{
		label: Tf("[+/-] Music: %.0f%%", audio.MusicVolume()*100),
		short: fmt.Sprintf("[+/-] ♪%.0f%%", audio.MusicVolume()*100),
		style: cell.Style{Fg: theme.Warning, Bg: theme.SurfaceBg},
		zones: []flowZone{{0, 2, setVol(0.1)}, {2, 3, setVol(-0.1)}, {5, 64, setVol(0.1)}},
	}
	return []flowItem{info, buttons, bar, vol}
}

// formatClock shows d as m:ss.
func formatClock(d time.Duration) string {
	s := int(d.Seconds())
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

package engine

import (
	"time"

	"github.com/thebanri/limoni-voice/internal/dsp"
	"github.com/thebanri/limoni-voice/internal/voice"
)

// Screen share audio: playback of the watched sharer's system audio, and removal of our own
// playback from captured system audio before we share it.

// screenAudioDelayFrames delays shared system audio to line up with the video player, which
// adds its own decode / display latency.
const screenAudioDelayFrames = 6 // 120 ms

type screenAudio struct {
	peerID string
	jitter *voice.JitterBuffer
	delay  [][]int16
	pos    int
}

// SetScreenAudioSource selects whose system audio is played ("" stops it).
func (a *AudioEngine) SetScreenAudioSource(peerID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.screen = nil
	if peerID == "" {
		return
	}
	a.screen = newStreamAudio(peerID, screenAudioDelayFrames)
}

// newStreamAudio is a sender's Opus stream played delayFrames (at least 1) behind; nil when no
// decoder can be made.
func newStreamAudio(peerID string, delayFrames int) *screenAudio {
	dec, err := voice.NewDecoder(AudioSampleRate, AudioFrameSamples)
	if err != nil {
		return nil
	}
	sa := &screenAudio{peerID: peerID, jitter: voice.NewJitterBuffer(dec, 20*time.Millisecond)}
	for range delayFrames {
		sa.delay = append(sa.delay, make([]int16, AudioFrameSamples))
	}
	return sa
}

// ScreenAudioVolumeFor returns how loud a sharer's stream sound plays (1 = as sent). Each
// sharer has its own level, kept while the app runs, so switching streams restores it.
func (a *AudioEngine) ScreenAudioVolumeFor(peerID string) float64 {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.screenVolumeLocked(peerID)
}

// SetScreenAudioVolumeFor sets a sharer's stream volume, kept within 0 (silent) and 2, and
// returns it.
func (a *AudioEngine) SetScreenAudioVolumeFor(peerID string, v float64) float64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	v = max(0, min(v, 2))
	if a.screenVolumes == nil {
		a.screenVolumes = make(map[string]float64)
	}
	a.screenVolumes[peerID] = v
	return v
}

func (a *AudioEngine) screenVolumeLocked(peerID string) float64 {
	if v, ok := a.screenVolumes[peerID]; ok {
		return v
	}
	return 1
}

// PlayScreenAudio queues an Opus frame of the watched sharer's system audio.
func (a *AudioEngine) PlayScreenAudio(peerID string, seq uint32, timestampMs int64, frame []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.screen == nil || a.screen.peerID != peerID || len(frame) == 0 {
		return
	}
	a.screen.jitter.Push(seq, timestampMs, frame, true, time.Now())
}

// mixScreenAudioLocked adds the delayed screen audio frame to accum. Caller holds a.mu.
func (a *AudioEngine) mixScreenAudioLocked(accum []float64, audible bool) bool {
	if a.screen == nil {
		return false
	}
	return a.mixStreamLocked(a.screen, a.screenVolumeLocked(a.screen.peerID), accum, audible)
}

// mixStreamLocked adds sa's delayed frame to accum at vol. Caller holds a.mu.
func (a *AudioEngine) mixStreamLocked(sa *screenAudio, vol float64, accum []float64, audible bool) bool {
	kind := sa.jitter.Pull(a.mixScratch)
	slot := sa.delay[sa.pos]
	played := false
	if audible {
		for i, s := range slot {
			if s != 0 {
				played = true
			}
			accum[i] += float64(s) * vol
		}
	}
	if kind == voice.FrameNone {
		clear(slot)
	} else {
		copy(slot, a.mixScratch)
	}
	sa.pos = (sa.pos + 1) % len(sa.delay)
	return played
}

// EnableLoopbackExclusion starts (or stops) tracking our own playback so CancelOwnPlayback can
// remove it from captured system audio.
func (a *AudioEngine) EnableLoopbackExclusion(on bool) {
	a.sysMu.Lock()
	defer a.sysMu.Unlock()
	switch {
	case on && a.sysAEC == nil:
		a.sysAEC = dsp.NewLoopbackCanceller()
		a.sysOut = make([]int16, AudioFrameSamples)
	case !on:
		a.sysAEC = nil
	}
}

// CancelOwnPlayback removes what Limoni Voice itself played (other participants' voices, sound
// effects) from a captured 20 ms system audio frame. The returned slice is reused.
func (a *AudioEngine) CancelOwnPlayback(frame []int16) []int16 {
	a.sysMu.Lock()
	defer a.sysMu.Unlock()
	if a.sysAEC == nil || len(frame) != AudioFrameSamples {
		return frame
	}
	a.sysAEC.Capture(frame, a.sysOut)
	return a.sysOut
}

// feedLoopbackReference gives the exclusion canceller the frame we are about to play.
func (a *AudioEngine) feedLoopbackReference(out []int16) {
	a.sysMu.Lock()
	defer a.sysMu.Unlock()
	if a.sysAEC == nil {
		return
	}
	a.sysAEC.Playback(out)
}

// musicVolumeKey keeps the /player volume among the stream volumes.
const musicVolumeKey = "\x00music"

// PlayMusic queues an Opus frame of the room's /player stream, sent by peerID (our own ID for
// our own player). A frame from another sender starts its stream over.
func (a *AudioEngine) PlayMusic(peerID string, seq uint32, timestampMs int64, frame []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(frame) == 0 {
		return
	}
	if a.music == nil || a.music.peerID != peerID {
		if a.music = newStreamAudio(peerID, 1); a.music == nil {
			return
		}
	}
	a.music.jitter.Push(seq, timestampMs, frame, true, time.Now())
}

// StopMusic stops playing the /player stream.
func (a *AudioEngine) StopMusic() {
	a.mu.Lock()
	a.music = nil
	a.mu.Unlock()
}

// MusicVolume is how loud the /player stream plays here (1 = as sent).
func (a *AudioEngine) MusicVolume() float64 { return a.ScreenAudioVolumeFor(musicVolumeKey) }

// SetMusicVolume sets the /player volume, kept within 0 and 2, and returns it.
func (a *AudioEngine) SetMusicVolume(v float64) float64 {
	return a.SetScreenAudioVolumeFor(musicVolumeKey, v)
}

func (a *AudioEngine) mixMusicLocked(accum []float64, audible bool) bool {
	if a.music == nil {
		return false
	}
	return a.mixStreamLocked(a.music, a.screenVolumeLocked(musicVolumeKey), accum, audible)
}

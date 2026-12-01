package p2p

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/thebanri/limoni-voice/internal/engine"
	"github.com/thebanri/limoni-voice/internal/protocol"
	"github.com/thebanri/limoni-voice/internal/voice"
)

// A /music sound goes to the room in parts of soundboardPartSeconds, each one packet:
// [name length, high bit set on a later part][name], then each 20 ms Opus frame as
// [length][frame]. A part is sent soundboardLead before the one before it ends, so members
// queue it in order. Members with sound effects off (/sfx) do not play it.
const (
	// SoundboardMaxSeconds is the most of a sound that is sent.
	SoundboardMaxSeconds = 60
	// soundboardPartSeconds of sound at soundboardBitrate (50 bytes a frame) fit one packet,
	// as a chat part does.
	soundboardPartSeconds = 5
	soundboardLead        = 2 * time.Second
	soundboardBitrate     = 20000
	soundboardMaxFrames   = soundboardPartSeconds * engine.AudioSampleRate / engine.AudioFrameSamples
	soundboardMaxName     = 32
	soundboardContFlag    = 0x80
)

// SendSoundboard sends pcm (the engine's mono 16-bit PCM) to the room as the sound name. A
// sound longer than a part returns once its last part went out.
func (n *P2PNode) SendSoundboard(name string, pcm []byte) error {
	partBytes := soundboardMaxFrames * engine.AudioChunkSize
	pcm = pcm[:min(len(pcm), SoundboardMaxSeconds*engine.AudioSampleRate*2)]
	start := time.Now()
	for i := 0; i == 0 || i*partBytes < len(pcm); i++ {
		payload, err := encodeSoundboard(name, pcm[min(i*partBytes, len(pcm)):], i > 0)
		if err != nil {
			return err
		}
		if i > 0 {
			time.Sleep(time.Until(start.Add(time.Duration(i)*soundboardPartSeconds*time.Second - soundboardLead)))
		}
		n.mu.Lock()
		if !n.IsConnected {
			n.mu.Unlock()
			return nil
		}
		room := n.roomID
		n.seqCounter++
		seq := n.seqCounter
		n.mu.Unlock()
		n.sendToRoom(&P2PPacket{
			Type:      PacketSoundboard,
			RoomCode:  room,
			SenderID:  n.LocalID,
			Nickname:  n.Nickname,
			Seq:       seq,
			Payload:   payload,
			Timestamp: time.Now().UnixMilli(),
		}, protocol.FrameReliable)
	}
	return nil
}

// encodeSoundboard is a packet of the first part of pcm; cont marks a later part.
func encodeSoundboard(name string, pcm []byte, cont bool) ([]byte, error) {
	if len(name) > soundboardMaxName {
		return nil, errors.New("sound name too long")
	}
	enc, err := voice.NewMusicEncoder(engine.AudioSampleRate, engine.AudioFrameSamples, soundboardBitrate)
	if err != nil {
		return nil, err
	}
	head := byte(len(name))
	if cont {
		head |= soundboardContFlag
	}
	payload := append([]byte{head}, name...)
	frame := make([]byte, engine.AudioChunkSize)
	for i := 0; i < len(pcm) && i < soundboardMaxFrames*engine.AudioChunkSize; i += engine.AudioChunkSize {
		clear(frame)
		copy(frame, pcm[i:])
		opus, err := enc.EncodePCM16LE(frame)
		if err != nil {
			return nil, err
		}
		if len(opus) > 255 {
			return nil, errors.New("sound frame too large")
		}
		payload = append(append(payload, byte(len(opus))), opus...)
	}
	return payload, nil
}

// decodeSoundboard is the name and PCM of a part encodeSoundboard made, and whether it is a
// later part; ok is false for a malformed one.
func decodeSoundboard(payload []byte) (name string, pcm []byte, cont, ok bool) {
	if len(payload) == 0 {
		return "", nil, false, false
	}
	cont = payload[0]&soundboardContFlag != 0
	nl := int(payload[0] &^ soundboardContFlag)
	if nl > soundboardMaxName || 1+nl > len(payload) {
		return "", nil, false, false
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(string(payload[1:1+nl]), ""))
	rest := payload[1+nl:]
	dec, err := voice.NewDecoder(engine.AudioSampleRate, engine.AudioFrameSamples)
	if err != nil {
		return "", nil, false, false
	}
	out := make([]int16, engine.AudioFrameSamples)
	for frames := 0; len(rest) > 0 && frames < soundboardMaxFrames; frames++ {
		l := int(rest[0])
		if 1+l > len(rest) || dec.Decode(rest[1:1+l], out) != nil {
			return "", nil, false, false
		}
		for _, s := range out {
			pcm = binary.LittleEndian.AppendUint16(pcm, uint16(s))
		}
		rest = rest[1+l:]
	}
	return name, pcm, cont, len(pcm) > 0
}

func (n *P2PNode) playSoundboard(nickname string, payload []byte) {
	name, pcm, cont, ok := decodeSoundboard(payload)
	if !ok {
		return
	}
	n.audio.PlaySoundboard(pcm, cont)
	if !cont {
		n.log(fmt.Sprintf("[SFX] %s played /%s", nickname, name))
	}
}

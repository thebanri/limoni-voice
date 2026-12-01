package p2p

import (
	"encoding/binary"
	"math"
	"testing"

	"github.com/thebanri/limoni-voice/internal/engine"
)

// A part holds at most soundboardPartSeconds of sound and still fits one packet; a later
// part says so.
func TestSoundboardRoundTrip(t *testing.T) {
	pcm := make([]byte, 0, 8*engine.AudioSampleRate*2)
	for i := range 8 * engine.AudioSampleRate {
		pcm = binary.LittleEndian.AppendUint16(pcm, uint16(int16(8000*math.Sin(float64(i)*0.05))))
	}
	for _, cont := range []bool{false, true} {
		payload, err := encodeSoundboard("tıpa", pcm, cont)
		if err != nil {
			t.Fatal(err)
		}
		if len(payload) > chatPartSize {
			t.Fatalf("payload is %d bytes, more than one packet's %d", len(payload), chatPartSize)
		}
		name, got, gotCont, ok := decodeSoundboard(payload)
		if !ok || name != "tıpa" || gotCont != cont || len(got) != soundboardPartSeconds*engine.AudioSampleRate*2 {
			t.Fatalf("decoded %q, %d bytes, cont=%v, ok=%v", name, len(got), gotCont, ok)
		}
		if _, _, _, ok := decodeSoundboard(payload[:len(payload)-10]); ok {
			t.Fatal("a cut payload decoded")
		}
	}
}

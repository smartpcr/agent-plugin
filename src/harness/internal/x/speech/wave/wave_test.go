package wave_test

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

func TestParseCanonical(t *testing.T) {
	r, err := wave.Parse(wave.Silence(1500 * time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if r.Samples != 24000 || r.Duration != 1500*time.Millisecond || r.Seconds() != 1.5 {
		t.Fatalf("got %+v", r)
	}
	// An extra chunk before the data, with an odd size and its pad byte, is skipped.
	b := wave.Silence(time.Second)
	extra := append([]byte("LIST\x03\x00\x00\x00abc\x00"), b[36:]...)
	b = append(b[:36:36], extra...)
	binary.LittleEndian.PutUint32(b[4:8], uint32(len(b)-8))
	if r, err := wave.Parse(b); err != nil || r.Samples != 16000 {
		t.Fatalf("with a LIST chunk: %+v, %v", r, err)
	}
}

// TestParseRefusesBadRecordings is DH-T-XCUA-7's table of bad recordings.
func TestParseRefusesBadRecordings(t *testing.T) {
	good := func() []byte { return wave.Silence(100 * time.Millisecond) }
	set16 := func(off int, v uint16) []byte { b := good(); binary.LittleEndian.PutUint16(b[off:], v); return b }
	set32 := func(off int, v uint32) []byte { b := good(); binary.LittleEndian.PutUint32(b[off:], v); return b }
	for name, b := range map[string][]byte{
		"empty":         nil,
		"not riff":      append([]byte("RIFX"), good()[4:]...),
		"not wave":      append(append([]byte{}, good()[:8]...), append([]byte("AVI "), good()[12:]...)...),
		"truncated":     good()[:60],
		"float":         set16(20, 3),
		"stereo":        set16(22, 2),
		"44.1 kHz":      set32(24, 44100),
		"8-bit":         set16(34, 8),
		"bad align":     set16(32, 4),
		"chunk overrun": set32(40, 1<<20),
		"half sample": func() []byte {
			b := append(good(), 0)
			binary.LittleEndian.PutUint32(b[4:8], uint32(len(b)-8))
			binary.LittleEndian.PutUint32(b[40:44], uint32(len(b)-44))
			return b
		}(),
		"no data": func() []byte {
			b := good()[:36]
			binary.LittleEndian.PutUint32(b[4:8], 28)
			return b
		}(),
		"no format": func() []byte {
			b := append([]byte("RIFF\x00\x00\x00\x00WAVE"), good()[36:]...)
			binary.LittleEndian.PutUint32(b[4:8], uint32(len(b)-8))
			return b
		}(),
	} {
		if r, err := wave.Parse(b); err == nil {
			t.Errorf("%s: accepted as %+v", name, r)
		}
	}
}

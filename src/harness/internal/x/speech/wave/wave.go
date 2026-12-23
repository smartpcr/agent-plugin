// Package wave validates the canonical recording of the speech capability
// (docs/harness/areas/x-cua-browser-voice.md, "Canonical recording"): a RIFF
// WAVE file holding one channel of 16-bit PCM at 16,000 samples per second.
// The core refuses anything else before a provider sees it.
package wave

import (
	"encoding/binary"
	"fmt"
	"time"
)

// The canonical format.
const (
	SampleRate    = 16000
	Channels      = 1
	BitsPerSample = 16
	// BytesPerSecond is how many data bytes one second of the canonical
	// recording holds.
	BytesPerSecond = SampleRate * Channels * BitsPerSample / 8
)

const pcm = 1

// Recording is what Parse found in a canonical recording.
type Recording struct {
	// Samples is the number of samples in the data chunk.
	Samples int
	// Duration is how long the recording plays.
	Duration time.Duration
}

// Seconds is the duration in seconds.
func (r Recording) Seconds() float64 { return r.Duration.Seconds() }

// Parse checks that b is a canonical recording and returns its length. The
// error says what is wrong and quotes none of b, for it reaches the log; the
// caller attaches its own reason.
func Parse(b []byte) (Recording, error) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return Recording{}, fmt.Errorf("not a RIFF WAVE file")
	}
	if riff := int(binary.LittleEndian.Uint32(b[4:8])); riff != len(b)-8 {
		return Recording{}, fmt.Errorf("the RIFF size is not that of the %d bytes received", len(b))
	}
	var sawFormat bool
	for off := 12; off+8 <= len(b); {
		id, size := string(b[off:off+4]), int(binary.LittleEndian.Uint32(b[off+4:off+8]))
		body := off + 8
		if size < 0 || size > len(b)-body {
			return Recording{}, fmt.Errorf("the chunk at byte %d runs past the end of the file", off)
		}
		switch id {
		case "fmt ":
			if err := checkFormat(b[body : body+size]); err != nil {
				return Recording{}, err
			}
			sawFormat = true
		case "data":
			if !sawFormat {
				return Recording{}, fmt.Errorf("the data chunk comes before the format chunk")
			}
			if size%2 != 0 {
				return Recording{}, fmt.Errorf("the data chunk holds a partial sample")
			}
			n := size / 2
			return Recording{Samples: n, Duration: time.Duration(n) * time.Second / SampleRate}, nil
		}
		off = body + size + size%2
	}
	if !sawFormat {
		return Recording{}, fmt.Errorf("no format chunk")
	}
	return Recording{}, fmt.Errorf("no data chunk")
}

func checkFormat(f []byte) error {
	if len(f) < 16 {
		return fmt.Errorf("the format chunk is %d bytes, want at least 16", len(f))
	}
	format := binary.LittleEndian.Uint16(f[0:2])
	channels := binary.LittleEndian.Uint16(f[2:4])
	rate := binary.LittleEndian.Uint32(f[4:8])
	byteRate := binary.LittleEndian.Uint32(f[8:12])
	align := binary.LittleEndian.Uint16(f[12:14])
	bits := binary.LittleEndian.Uint16(f[14:16])
	switch {
	case format != pcm:
		return fmt.Errorf("the format is not PCM")
	case channels != Channels:
		return fmt.Errorf("the recording has not one channel")
	case rate != SampleRate:
		return fmt.Errorf("the sample rate is not %d", SampleRate)
	case bits != BitsPerSample:
		return fmt.Errorf("the samples are not %d-bit", BitsPerSample)
	case align != Channels*BitsPerSample/8 || byteRate != BytesPerSecond:
		return fmt.Errorf("the block align or the byte rate disagrees with the format")
	}
	return nil
}

// Encode returns samples as a canonical recording.
func Encode(samples []int16) []byte {
	data := len(samples) * 2
	b := make([]byte, 44+data)
	copy(b[0:4], "RIFF")
	binary.LittleEndian.PutUint32(b[4:8], uint32(36+data))
	copy(b[8:16], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:20], 16)
	binary.LittleEndian.PutUint16(b[20:22], pcm)
	binary.LittleEndian.PutUint16(b[22:24], Channels)
	binary.LittleEndian.PutUint32(b[24:28], SampleRate)
	binary.LittleEndian.PutUint32(b[28:32], BytesPerSecond)
	binary.LittleEndian.PutUint16(b[32:34], Channels*BitsPerSample/8)
	binary.LittleEndian.PutUint16(b[34:36], BitsPerSample)
	copy(b[36:40], "data")
	binary.LittleEndian.PutUint32(b[40:44], uint32(data))
	for i, s := range samples {
		binary.LittleEndian.PutUint16(b[44+2*i:], uint16(s))
	}
	return b
}

// Silence is a canonical recording of d of silence.
func Silence(d time.Duration) []byte {
	return Encode(make([]int16, int(d*SampleRate/time.Second)))
}

package scenario

import (
	"bufio"
	"encoding/binary"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// xcua4Clip and xcua4Words are DH-E-XCUA-4's committed probe clip and the
// file whose first line is the words it speaks (P-34). They stay with the
// scenario; this check of them runs in the default test run (P-220).
var (
	xcua4Clip  = filepath.Join("..", "scenarios", "testdata", "xcua4", "probe.wav")
	xcua4Words = filepath.Join("..", "scenarios", "testdata", "xcua4", "probe.txt")
)

// wavFormat is a RIFF WAVE file's format chunk and the length of its data.
type wavFormat struct {
	tag, channels, bits uint16
	rate                uint32
	data                uint32
}

// readWAV walks b's RIFF chunks for "fmt " and "data".
func readWAV(t *testing.T, b []byte) wavFormat {
	t.Helper()
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		t.Fatalf("%s is not a RIFF WAVE file", xcua4Clip)
	}
	var f wavFormat
	var fmtSeen, dataSeen bool
	for o := 12; o+8 <= len(b); {
		id, n := string(b[o:o+4]), binary.LittleEndian.Uint32(b[o+4:o+8])
		body := o + 8
		if uint64(body)+uint64(n) > uint64(len(b)) {
			t.Fatalf("%s: chunk %q at %d runs past the file", xcua4Clip, id, o)
		}
		switch id {
		case "fmt ":
			if n < 16 {
				t.Fatalf("%s: format chunk of %d bytes", xcua4Clip, n)
			}
			f.tag = binary.LittleEndian.Uint16(b[body:])
			f.channels = binary.LittleEndian.Uint16(b[body+2:])
			f.rate = binary.LittleEndian.Uint32(b[body+4:])
			f.bits = binary.LittleEndian.Uint16(b[body+14:])
			fmtSeen = true
		case "data":
			f.data = n
			dataSeen = true
		}
		o = body + int(n) + int(n%2)
	}
	if !fmtSeen || !dataSeen {
		t.Fatalf("%s: format chunk %v, data chunk %v", xcua4Clip, fmtSeen, dataSeen)
	}
	return f
}

// The DH-E-XCUA-4 probe clip is committed and readable (P-34): 16 kHz mono
// 16-bit PCM of at most 2 s whose words are probe.txt's first line, and no
// clip variable is read anywhere: the scenario plays and transcribes this
// file.
func TestXCUA4ProbeClip(t *testing.T) {
	b, err := os.ReadFile(xcua4Clip)
	if err != nil {
		t.Fatal(err)
	}
	f := readWAV(t, b)
	if f.tag != 1 || f.rate != 16000 || f.channels != 1 || f.bits != 16 {
		t.Errorf("%s: format %d, %d Hz, %d channels, %d bits; want PCM (1), 16000 Hz, 1 channel, 16 bits", xcua4Clip, f.tag, f.rate, f.channels, f.bits)
	}
	if f.data == 0 {
		t.Errorf("%s holds no audio", xcua4Clip)
	}
	if d := time.Duration(f.data) * time.Second / time.Duration(16000*2); d > 2*time.Second {
		t.Errorf("%s lasts %s, want at most 2s", xcua4Clip, d)
	}

	words, err := os.Open(xcua4Words)
	if err != nil {
		t.Fatal(err)
	}
	defer words.Close()
	sc := bufio.NewScanner(words)
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "hello world" {
		t.Errorf("%s: first line %q, want %q", xcua4Words, sc.Text(), "hello world")
	}
	if !sc.Scan() || strings.TrimSpace(sc.Text()) == "" {
		t.Errorf("%s names no generating command after the words", xcua4Words)
	}

	// No Go source of the harness but this one names the retired clip
	// variable (the name is split so this file's own search finds only it).
	retired := "DSH_SCENARIO_" + "XCUA4_CLIP"
	self, err := filepath.Abs("xcua4_clip_check_test.go")
	if err != nil {
		t.Fatal(err)
	}
	harness, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(harness, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n != "." && (strings.HasPrefix(n, ".") || n == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" || path == self {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(src), retired) {
			t.Errorf("%s names %s; the scenario reads the committed clip (P-34)", path, retired)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

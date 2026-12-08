// Package fakesoffice is the test kit's service:fake-soffice (TC-23): Build
// compiles the fake LibreOffice (./cmd/soffice) as `soffice` into a test's temp
// directory, and Options render the FAKE_SOFFICE_* switches that steer it. The
// fake answers `--version`, and for `--convert-to <fmt> --outdir <dir> <in>`
// writes PDF (the fixed bytes below), for a png:draw_png_Export page export a
// blank PNG of the PixelWidth x PixelHeight asked for, for a png:calc_png_Export
// range image the fixed RangePNG (recording the copy's print area), or, for any other format,
// a copy of the input to <dir>/<stem>.<fmt>, as soffice names its output.
package fakesoffice

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// Package is the fake's import path.
const Package = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice/cmd/soffice"

// Version is what the fake prints for --version unless Options.Version is set.
const Version = "LibreOffice 24.2.0.3 420(Build:3)"

// PDF is the fixed document the fake writes for a PDF conversion.
const PDF = "%PDF-1.7\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n2 0 obj << /Type /Pages /Kids [3 0 R] /Count 1 >> endobj\n3 0 obj << /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >> endobj\ntrailer << /Root 1 0 R >>\n%%EOF\n"

// RangePNG is the fixed image the fake writes for a range image: 4x2 pixels
// with a diagonal, so it is not mistaken for a blank page export.
var RangePNG = func() []byte {
	img := image.NewGray(image.Rect(0, 0, 4, 2))
	img.SetGray(0, 0, color.Gray{Y: 255})
	img.SetGray(3, 1, color.Gray{Y: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err)
	}
	return b.Bytes()
}()

// Build compiles the fake into a temp directory and returns its absolute path;
// the file is named soffice (soffice.exe on Windows).
func Build(t testing.TB) string {
	t.Helper()
	return launcher.Build(t, ".", Package)
}

// Options steer one fake.
type Options struct {
	// Version, when set, is what --version prints.
	Version string
	// Noise, when positive, is how many bytes the fake writes to its standard
	// error before converting: a chatty LibreOffice.
	Noise int
	// Sleep, when positive, is how long the fake waits before converting: a
	// LibreOffice that hangs.
	Sleep time.Duration
	// Exit, when not zero, is the exit code of a conversion that writes nothing.
	Exit int
	// WrongPNGSize makes a page export one pixel wider than asked.
	WrongPNGSize bool
	// Record, when set, is a file the fake appends "start <pid>" and
	// "convert <pid> <argv...>" lines to, "page <pid> <page> <w>x<h>" for a
	// page export and "range <pid> <print area> tab=<active tab> sheet=<its localSheetId>" for a range
	// image.
	Record string
}

// Env is the switches as KEY=VALUE entries for the fake's environment.
func (o Options) Env() []string {
	var env []string
	if o.Version != "" {
		env = append(env, "FAKE_SOFFICE_VERSION="+o.Version)
	}
	if o.Noise > 0 {
		env = append(env, "FAKE_SOFFICE_NOISE="+strconv.Itoa(o.Noise))
	}
	if o.Sleep > 0 {
		env = append(env, "FAKE_SOFFICE_SLEEP="+o.Sleep.String())
	}
	if o.Exit != 0 {
		env = append(env, "FAKE_SOFFICE_EXIT="+strconv.Itoa(o.Exit))
	}
	if o.WrongPNGSize {
		env = append(env, "FAKE_SOFFICE_PNG_SIZE=1")
	}
	if o.Record != "" {
		env = append(env, "FAKE_SOFFICE_RECORD="+o.Record)
	}
	return env
}

// Records reads the record file's lines.
func Records(t testing.TB, path string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(path))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("fakesoffice: read records: %v", err)
	}
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

// Pids are the process ids of the "start" records.
func Pids(t testing.TB, path string) []int {
	t.Helper()
	var pids []int
	for _, l := range Records(t, path) {
		if rest, ok := strings.CutPrefix(l, "start "); ok {
			pid, err := strconv.Atoi(rest)
			if err != nil {
				t.Fatalf("fakesoffice: bad record %q", l)
			}
			pids = append(pids, pid)
		}
	}
	return pids
}

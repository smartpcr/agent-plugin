package attachments_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color/palette"
	"image/gif"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/corpus"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// countDecodes counts the full decodes of one test.
func countDecodes(t *testing.T) *int {
	n := new(int)
	attachments.SetDecodeFull(t, func(typ string, data []byte) (image.Image, error) {
		*n++
		return attachments.DecodeFull(typ, data)
	})
	return n
}

// gifFrames is a GIF with an w x h canvas and n frames covering it, each with
// a minimal (clear, end) LZW stream: small on disk however large the frames.
func gifFrames(w, h uint16, n int) []byte {
	b := []byte("GIF89a")
	b = binary.LittleEndian.AppendUint16(b, w)
	b = binary.LittleEndian.AppendUint16(b, h)
	b = append(b, 0x80, 0, 0, 0, 0, 0, 0xff, 0xff, 0xff) // two-colour global table
	for range n {
		b = append(b, 0x2c, 0, 0, 0, 0)
		b = binary.LittleEndian.AppendUint16(b, w)
		b = binary.LittleEndian.AppendUint16(b, h)
		b = append(b, 0, 2, 1, 0x44, 0)
	}
	return append(b, 0x3b)
}

// storedObjects counts the objects (files named by a sha256) below the
// store's blob directory.
func storedObjects(t *testing.T, s *attachments.Store, ref blob.Ref) int {
	t.Helper()
	object, ok := s.HostPath(attachments.FileRef{Ref: ref})
	if !ok {
		t.Fatalf("%s has no object", ref)
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(object)))
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	n := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && digest.MatchString(d.Name()) {
			n++
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// DH-D-STORAGE-4 scenario: a decompression-bomb PNG and a 4000x3000 JPEG from
// testkit/corpus are admitted into a fresh home. The PNG is refused as too
// large from its header, before any full decode; the JPEG is stored once,
// downscaled to the normalized form, its name, type and sizes equal to the golden
// facts in testdata/attachments/photo-4000x3000.golden and its pixels within
// a tolerance of a box downscale of the source.
func TestAdmitImageBombRefusedAndPhotoStoredOnceDownscaled(t *testing.T) {
	decodes := countDecodes(t)
	s := newStore(t, attachments.Config{})
	for _, bomb := range [][]byte{corpus.BombPNG(100_000, 100_000), corpus.BombPNG(70_000, 1), corpus.BombPNG(9_000, 9_000)} {
		_, err := s.SaveImage(bg, "bomb.png", bytes.NewReader(bomb), attachments.DefaultImageLimits)
		if !herr.Has(err, blob.ReasonTooLarge) {
			t.Fatalf("the bomb: %v, want %s", err, blob.ReasonTooLarge)
		}
	}
	if *decodes != 0 {
		t.Fatalf("a refused bomb reached %d full decodes", *decodes)
	}

	photo := corpus.PhotoJPEG(4000, 3000)
	first, err := s.SaveImage(bg, "photo.jpg", bytes.NewReader(photo), attachments.DefaultImageLimits)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.SaveImage(bg, "photo.jpg", bytes.NewReader(photo), attachments.DefaultImageLimits)
	if err != nil || again.Ref != first.Ref {
		t.Fatalf("a second admission: %+v, %v; want %s", again, err, first.Ref)
	}
	if n := storedObjects(t, s, first.Ref); n != 1 {
		t.Fatalf("%d objects stored, want the one admitted form", n)
	}
	r, err := s.Open(bg, first.Ref)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cfg, format, err := image.DecodeConfig(r)
	if err != nil || format != "jpeg" || cfg.Width != first.Width || cfg.Height != first.Height {
		t.Fatalf("the stored form reads back as %s %dx%d, %v", format, cfg.Width, cfg.Height, err)
	}
	if px := int64(first.Width) * int64(first.Height); px > attachments.DefaultImageLimits.BudgetPixels ||
		abs(first.Width*3-first.Height*4) > 4 || first.DownscaledFrom != image.Pt(4000, 3000) {
		t.Fatalf("%dx%d from %v is over the budget or off the 4:3 aspect", first.Width, first.Height, first.DownscaledFrom)
	}
	stored, err := os.ReadFile(mustHostPath(t, s, first.FileRef))
	if err != nil {
		t.Fatal(err)
	}
	// The admitted bytes come from a float scaler (CatmullRom, where the
	// compiler may fuse FMA) and a lossy JPEG encoder, so they are not
	// byte-stable across platforms and CPUs: the golden holds the portable facts
	// of the admission exactly, and the pixels are checked within a tolerance of
	// an integer-only box-filter downscale of the same source.
	meta := fmt.Sprintf("name: %s\nmedia_type: %s\nsize: %dx%d\ndownscaled_from: %dx%d\n",
		first.Name, first.MediaType, first.Width, first.Height, first.DownscaledFrom.X, first.DownscaledFrom.Y)
	if want := portableLines(t, "attachments/photo-4000x3000"); meta != want {
		t.Errorf("the admitted photo differs from its golden\n%s", golden.Diff(want, meta))
	}
	src, _, err := image.Decode(bytes.NewReader(photo))
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := image.Decode(bytes.NewReader(stored))
	if err != nil {
		t.Fatal(err)
	}
	if mean, peak := pixelDiff(t, boxDownscale(src, first.Width, first.Height), got); mean > photoMeanTolerance || peak > photoPeakTolerance {
		t.Errorf("the admitted photo is %.3f mean, %d peak 8-bit levels from a box downscale of its source, want at most %.1f and %d",
			mean, peak, photoMeanTolerance, photoPeakTolerance)
	}
}

// photoMeanTolerance and photoPeakTolerance bound how far, in 8-bit levels per
// channel, the admitted photo may decode from an integer box downscale of its
// source: the mean over every channel of every pixel, and the largest single
// difference. Measured on windows/amd64 at 0.48 and 6, they leave room for the
// filter difference (CatmullRom against a box), float rounding and JPEG
// quantization on other platforms, and still fail a wrong frame, mirror or
// colour (a mirrored frame is 67 and 255).
const (
	photoMeanTolerance = 1.5
	photoPeakTolerance = 16
)

// portableLines returns the lines of the golden called name that hold the
// platform-independent facts of an admission; bytes and sha256 lines, which
// describe one platform's encoding alone, are ignored.
func portableLines(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(golden.Path(name))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, line := range strings.SplitAfter(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if key, _, _ := strings.Cut(line, ":"); key != "bytes" && key != "sha256" && line != "" {
			b.WriteString(line)
		}
	}
	return b.String()
}

// boxDownscale averages src onto a w x h RGBA image with integer arithmetic
// alone, so the reference is the same on every platform.
func boxDownscale(src image.Image, w, h int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	rgb := make([]uint8, 3*sw*sh)
	for y := range sh {
		for x := range sw {
			r, g, b, _ := src.At(sb.Min.X+x, sb.Min.Y+y).RGBA()
			i := 3 * (y*sw + x)
			rgb[i], rgb[i+1], rgb[i+2] = uint8(r>>8), uint8(g>>8), uint8(b>>8)
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		y0, y1 := y*sh/h, max((y+1)*sh/h, y*sh/h+1)
		for x := range w {
			x0, x1 := x*sw/w, max((x+1)*sw/w, x*sw/w+1)
			var sum [3]int
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					i := 3 * (sy*sw + sx)
					sum[0] += int(rgb[i])
					sum[1] += int(rgb[i+1])
					sum[2] += int(rgb[i+2])
				}
			}
			n := (y1 - y0) * (x1 - x0)
			o := dst.PixOffset(x, y)
			for c := range 3 {
				dst.Pix[o+c] = uint8((sum[c] + n/2) / n)
			}
			dst.Pix[o+3] = 0xff
		}
	}
	return dst
}

// pixelDiff returns the mean and largest absolute per-channel difference, in
// 8-bit levels, between two images of one size.
func pixelDiff(t *testing.T, want, got image.Image) (float64, int) {
	t.Helper()
	if want.Bounds().Size() != got.Bounds().Size() {
		t.Fatalf("the admitted form is %v, want %v", got.Bounds().Size(), want.Bounds().Size())
	}
	wb, gb := want.Bounds(), got.Bounds()
	var sum, n int64
	peak := 0
	for y := range wb.Dy() {
		for x := range wb.Dx() {
			r1, g1, b1, _ := want.At(wb.Min.X+x, wb.Min.Y+y).RGBA()
			r2, g2, b2, _ := got.At(gb.Min.X+x, gb.Min.Y+y).RGBA()
			for _, d := range [3]int{int(r1>>8) - int(r2>>8), int(g1>>8) - int(g2>>8), int(b1>>8) - int(b2>>8)} {
				sum += int64(abs(d))
				peak = max(peak, abs(d))
				n++
			}
		}
	}
	return float64(sum) / float64(n), peak
}
func abs(n int) int { return max(n, -n) }

func mustHostPath(t *testing.T, s *attachments.Store, fr attachments.FileRef) string {
	t.Helper()
	p, ok := s.HostPath(fr)
	if !ok {
		t.Fatalf("%s is not stored", fr.Ref)
	}
	return p
}

// A clean image within every limit is stored byte for byte; a transparent one
// over the budget becomes a PNG of the normalized size, its name following.
func TestAdmitImagePassThroughAndTransparentDownscale(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	a, err := attachments.AdmitImage(bg, b.Bytes(), attachments.DefaultImageLimits)
	if err != nil || !bytes.Equal(a.Data, b.Bytes()) || a.MediaType != "image/png" || a.Width != 3 || a.DownscaledFrom != (image.Point{}) {
		t.Fatalf("a clean PNG: %+v, %v", a, err)
	}

	clear := image.NewNRGBA(image.Rect(0, 0, 40, 10))
	b.Reset()
	if err := png.Encode(&b, clear); err != nil {
		t.Fatal(err)
	}
	lim := attachments.DefaultImageLimits
	lim.BudgetPixels, lim.MaxLongEdge = 100, 15
	s := newStore(t, attachments.Config{})
	ir, err := s.SaveImage(bg, "clear.webp", bytes.NewReader(b.Bytes()), lim)
	if err != nil || ir.MediaType != "image/png" || ir.Width != 15 || ir.Height != 3 || ir.DownscaledFrom != image.Pt(40, 10) || ir.Name != "clear.png" {
		t.Fatalf("a transparent PNG over the budget: %+v, %v", ir, err)
	}
}

// Every refusal carries its reason; a decoder panic is an invalid image.
func TestAdmitImageRefusals(t *testing.T) {
	lim := attachments.DefaultImageLimits
	small := lim
	small.MaxBytes = 8
	for name, tc := range map[string]struct {
		data   []byte
		lim    attachments.ImageLimits
		reason herr.Reason
		msg    string
	}{
		"text":             {[]byte("not an image\n"), lim, attachments.ReasonUnsupportedType, "text/plain"},
		"over the bytes":   {corpus.BombPNG(1, 1), small, blob.ReasonTooLarge, "bytes"},
		"a cut png":        {corpus.BombPNG(1, 1)[:40], lim, attachments.ReasonInvalidImage, ""},
		"gif frame pixels": {gifFrames(6000, 6000, 2), lim, blob.ReasonTooLarge, "pixels"},
		"gif frames":       {gifFrames(1, 1, lim.MaxGIFFrames+1), lim, blob.ReasonTooLarge, "frames"},
		"a cut gif":        {gifFrames(6000, 6000, 2)[:30], lim, attachments.ReasonInvalidImage, "truncated"},
	} {
		_, err := attachments.AdmitImage(bg, tc.data, tc.lim)
		if !herr.Has(err, tc.reason) || !strings.Contains(fmt.Sprint(err), tc.msg) {
			t.Errorf("%s: %v, want %s naming %q", name, err, tc.reason, tc.msg)
		}
	}
	if _, err := attachments.AdmitImage(bg, gifFrames(1, 1, lim.MaxGIFFrames), lim); err != nil {
		t.Errorf("a GIF at the frame limit: %v", err)
	}
	attachments.SetDecodeFull(t, func(string, []byte) (image.Image, error) { panic("boom") })
	if _, err := attachments.AdmitImage(bg, corpus.BombPNG(1, 1), lim); !herr.Has(err, attachments.ReasonInvalidImage) {
		t.Errorf("a decoder panic: %v", err)
	}
}

// An animated GIF is stored as its first frame alone, re-encoded, however
// small (DH-LIB-SHARP-R7); a one-frame GIF within the limits is kept verbatim.
func TestAdmitImageAnimatedGIFKeepsTheFirstFrame(t *testing.T) {
	first := image.NewPaletted(image.Rect(0, 0, 4, 2), palette.Plan9)
	second := image.NewPaletted(image.Rect(0, 0, 4, 2), palette.Plan9)
	for i := range second.Pix {
		second.Pix[i] = 0xff
	}
	var anim, still bytes.Buffer
	if err := gif.EncodeAll(&anim, &gif.GIF{Image: []*image.Paletted{first, second}, Delay: []int{0, 0}}); err != nil {
		t.Fatal(err)
	}
	if err := gif.Encode(&still, first, nil); err != nil {
		t.Fatal(err)
	}
	a, err := attachments.AdmitImage(bg, anim.Bytes(), attachments.DefaultImageLimits)
	if err != nil || bytes.Equal(a.Data, anim.Bytes()) || a.MediaType == "image/gif" || a.Width != 4 || a.Height != 2 || a.DownscaledFrom != (image.Point{}) {
		t.Fatalf("an animated GIF: %s %dx%d from %v, %v", a.MediaType, a.Width, a.Height, a.DownscaledFrom, err)
	}
	img, _, err := image.Decode(bytes.NewReader(a.Data))
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b, _ := img.At(0, 0).RGBA(); r>>8 > 8 || g>>8 > 8 || b>>8 > 8 {
		t.Fatalf("the stored frame is not the first: pixel %d,%d,%d", r>>8, g>>8, b>>8)
	}
	if a, err := attachments.AdmitImage(bg, still.Bytes(), attachments.DefaultImageLimits); err != nil || !bytes.Equal(a.Data, still.Bytes()) {
		t.Fatalf("a still GIF: %v", err)
	}
}

// Concurrent admissions together hold at most DecodePixels decoded pixels: a
// second image waits while the first holds the gate, runs once it is released,
// and a cancelled wait fails with its context's error and never decodes.
func TestAdmitImageDecodesShareAPixelBudget(t *testing.T) {
	photo := corpus.PhotoJPEG(40, 30) // 1200 source + 1200 normalized pixels
	attachments.SetDecodePixels(t, 3000)
	var inside, peak atomic.Int32
	release := make(chan struct{})
	entered := make(chan struct{}, 4)
	attachments.SetDecodeFull(t, func(typ string, data []byte) (image.Image, error) {
		n := inside.Add(1)
		defer inside.Add(-1)
		if n > peak.Load() {
			peak.Store(n)
		}
		entered <- struct{}{}
		<-release
		return attachments.DecodeFull(typ, data)
	})
	var releaseOnce sync.Once
	open := func() { releaseOnce.Do(func() { close(release) }) }
	actx, acancel := context.WithCancel(bg)
	released := []chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	t.Cleanup(func() {
		acancel()
		open()
		for _, r := range released {
			select {
			case <-r:
			case <-time.After(5 * time.Second):
				t.Error("goroutine not released")
			}
		}
	})
	done := make(chan error, 2)
	for i := range 2 {
		go func() {
			defer close(released[i])
			_, err := attachments.AdmitImage(actx, photo, attachments.DefaultImageLimits)
			done <- err
		}()
	}
	<-entered
	select {
	case <-entered:
		t.Fatal("a second decode started while the first held the pixel budget")
	case <-time.After(50 * time.Millisecond):
	}
	ctx, cancel := context.WithCancel(bg)
	cancelled := make(chan error, 1)
	go func() {
		defer close(released[2])
		_, err := attachments.AdmitImage(ctx, photo, attachments.DefaultImageLimits)
		cancelled <- err
	}()
	cancel()
	if err := <-cancelled; !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait: %v", err)
	}
	open()
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if peak.Load() != 1 {
		t.Fatalf("%d decodes ran at once", peak.Load())
	}
}

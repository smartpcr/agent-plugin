package attachments_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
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

// bombPNG is a whole 1x1 PNG whose header is rewritten to claim w x h pixels
// (with a valid header checksum): a decompression bomb's header in 70 bytes.
func bombPNG(t *testing.T, w, h uint32) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	data := b.Bytes()
	binary.BigEndian.PutUint32(data[16:], w)
	binary.BigEndian.PutUint32(data[20:], h)
	binary.BigEndian.PutUint32(data[29:], crc32.ChecksumIEEE(data[12:29]))
	return data
}

// photoJPEG is a deterministic w x h opaque JPEG: a colour gradient.
func photoJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), uint8((x + y) % 256), 0xff})
		}
	}
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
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

// DH-D-STORAGE-4 scenario: a decompression-bomb PNG and a 4000x3000 JPEG are
// admitted into a fresh home. The PNG is refused as too large from its header,
// before any full decode; the JPEG is stored once, downscaled to the
// normalized form, its bytes equal to the committed golden digest.
func TestAdmitImageBombRefusedAndPhotoStoredOnceDownscaled(t *testing.T) {
	decodes := countDecodes(t)
	s := newStore(t, attachments.Config{})
	for _, bomb := range [][]byte{bombPNG(t, 100_000, 100_000), bombPNG(t, 70_000, 1), bombPNG(t, 9_000, 9_000)} {
		_, err := s.SaveImage(bg, "bomb.png", bytes.NewReader(bomb), attachments.DefaultImageLimits)
		if !herr.Has(err, blob.ReasonTooLarge) {
			t.Fatalf("the bomb: %v, want %s", err, blob.ReasonTooLarge)
		}
	}
	if *decodes != 0 {
		t.Fatalf("a refused bomb reached %d full decodes", *decodes)
	}

	photo := photoJPEG(t, 4000, 3000)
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
	sum := sha256.Sum256(stored)
	golden.Assert(t, "attachments/photo-4000x3000", fmt.Sprintf(
		"name: %s\nmedia_type: %s\nsize: %dx%d\ndownscaled_from: %dx%d\nbytes: %d\nsha256: %s\n",
		first.Name, first.MediaType, first.Width, first.Height, first.DownscaledFrom.X, first.DownscaledFrom.Y,
		len(stored), hex.EncodeToString(sum[:])))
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
	a, err := attachments.AdmitImage(b.Bytes(), attachments.DefaultImageLimits)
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
		"over the bytes":   {bombPNG(t, 1, 1), small, blob.ReasonTooLarge, "bytes"},
		"a cut png":        {bombPNG(t, 1, 1)[:40], lim, attachments.ReasonInvalidImage, ""},
		"gif frame pixels": {gifFrames(6000, 6000, 2), lim, blob.ReasonTooLarge, "pixels"},
		"gif frames":       {gifFrames(1, 1, lim.MaxGIFFrames+1), lim, blob.ReasonTooLarge, "frames"},
		"a cut gif":        {gifFrames(6000, 6000, 2)[:30], lim, attachments.ReasonInvalidImage, "truncated"},
	} {
		_, err := attachments.AdmitImage(tc.data, tc.lim)
		if !herr.Has(err, tc.reason) || !strings.Contains(fmt.Sprint(err), tc.msg) {
			t.Errorf("%s: %v, want %s naming %q", name, err, tc.reason, tc.msg)
		}
	}
	if _, err := attachments.AdmitImage(gifFrames(1, 1, lim.MaxGIFFrames), lim); err != nil {
		t.Errorf("a GIF at the frame limit: %v", err)
	}
	attachments.SetDecodeFull(t, func(string, []byte) (image.Image, error) { panic("boom") })
	if _, err := attachments.AdmitImage(bombPNG(t, 1, 1), lim); !herr.Has(err, attachments.ReasonInvalidImage) {
		t.Errorf("a decoder panic: %v", err)
	}
}

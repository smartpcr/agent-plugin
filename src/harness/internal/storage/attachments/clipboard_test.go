package attachments_test

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/corpus"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// A PNG reaches the clipboard byte for byte with no decode; a JPEG becomes a
// PNG of the same size.
func TestClipboardPNG(t *testing.T) {
	decodes := countDecodes(t)
	stored := corpus.BombPNG(1, 1)
	if out, err := attachments.ClipboardPNG(bg, stored, attachments.DefaultImageLimits); err != nil || !bytes.Equal(out, stored) || *decodes != 0 {
		t.Errorf("a PNG: %d bytes after %d decodes, %v; want its %d bytes after none", len(out), *decodes, err, len(stored))
	}
	out, err := attachments.ClipboardPNG(bg, corpus.PhotoJPEG(40, 30), attachments.DefaultImageLimits)
	if err != nil {
		t.Fatal(err)
	}
	if img, err := png.Decode(bytes.NewReader(out)); err != nil || img.Bounds() != image.Rect(0, 0, 40, 30) {
		t.Errorf("a JPEG does not read back as a 40x30 PNG: %v", err)
	}
}

// Every refusal carries its reason, and an image over the limits is refused from
// its header, before any decode; a decoder panic is an invalid image.
func TestClipboardPNGRefusals(t *testing.T) {
	decodes := countDecodes(t)
	lim := attachments.DefaultImageLimits
	bytesLim, sideLim, pixelLim := lim, lim, lim
	bytesLim.MaxBytes, sideLim.MaxSide, pixelLim.MaxPixels = 8, 39, 1199
	photo := corpus.PhotoJPEG(40, 30)
	for name, tc := range map[string]struct {
		data   []byte
		lim    attachments.ImageLimits
		reason herr.Reason
		msg    string
	}{
		"text":            {[]byte("not an image\n"), lim, attachments.ReasonUnsupportedType, "text/plain"},
		"over the bytes":  {photo, bytesLim, blob.ReasonTooLarge, "bytes"},
		"over a side":     {photo, sideLim, blob.ReasonTooLarge, "a side"},
		"over the pixels": {photo, pixelLim, blob.ReasonTooLarge, "pixels"},
		"a cut header":    {gifFrames(4, 4, 1)[:8], lim, attachments.ReasonInvalidImage, "image/gif"},
	} {
		_, err := attachments.ClipboardPNG(bg, tc.data, tc.lim)
		if !herr.Has(err, tc.reason) || !strings.Contains(fmt.Sprint(err), tc.msg) {
			t.Errorf("%s: %v, want %s naming %q", name, err, tc.reason, tc.msg)
		}
	}
	if *decodes != 0 {
		t.Errorf("%d refused images were decoded", *decodes)
	}
	attachments.SetDecodeFull(t, func(string, []byte) (image.Image, error) { panic("boom") })
	if _, err := attachments.ClipboardPNG(bg, photo, lim); !herr.Has(err, attachments.ReasonInvalidImage) {
		t.Errorf("a decoder panic: %v", err)
	}
}

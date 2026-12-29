package attachments_test

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/png"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/corpus"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// A PNG keeps its pixels and nothing else: neither a text chunk nor what follows
// its end is answered. A JPEG becomes a PNG of the same size.
func TestClipboardPNG(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	for i := range src.Pix {
		src.Pix[i] = byte(i * 10)
	}
	var clean bytes.Buffer
	if err := png.Encode(&clean, src); err != nil {
		t.Fatal(err)
	}
	const hostile = "<script>alert(1)</script>"
	text := binary.BigEndian.AppendUint32(nil, uint32(len("Comment\x00"+hostile)))
	text = append(text, "tEXtComment\x00"+hostile...)
	text = binary.BigEndian.AppendUint32(text, crc32.ChecksumIEEE(text[4:]))
	const ihdrEnd = 8 + 25 // the signature, then the 25 bytes of the IHDR chunk
	for name, stored := range map[string][]byte{
		"as encoded":          clean.Bytes(),
		"bytes after its end": append(bytes.Clone(clean.Bytes()), hostile...),
		"a text chunk":        slices.Insert(bytes.Clone(clean.Bytes()), ihdrEnd, text...),
	} {
		out, err := attachments.ClipboardPNG(bg, stored, attachments.DefaultImageLimits)
		if err != nil {
			t.Errorf("a PNG, %s: %v", name, err)
			continue
		}
		img, err := png.Decode(bytes.NewReader(out))
		if err != nil {
			t.Errorf("a PNG, %s: the answer does not decode: %v", name, err)
			continue
		}
		if got, ok := img.(*image.NRGBA); !ok || got.Rect != src.Rect || !bytes.Equal(got.Pix, src.Pix) {
			t.Errorf("a PNG, %s: the pixels changed", name)
		}
		if bytes.Contains(out, []byte(hostile)) || !bytes.HasSuffix(out, []byte("IEND\xaeB`\x82")) {
			t.Errorf("a PNG, %s: the answer holds more than the picture: %q", name, out)
		}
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
	photo, bomb := corpus.PhotoJPEG(40, 30), corpus.BombPNG(40, 30)
	for name, tc := range map[string]struct {
		data   []byte
		lim    attachments.ImageLimits
		reason herr.Reason
		msg    string
	}{
		"text":                  {[]byte("not an image\n"), lim, attachments.ReasonUnsupportedType, "text/plain"},
		"over the bytes":        {photo, bytesLim, blob.ReasonTooLarge, "bytes"},
		"over a side":           {photo, sideLim, blob.ReasonTooLarge, "a side"},
		"over the pixels":       {photo, pixelLim, blob.ReasonTooLarge, "pixels"},
		"a PNG over a side":     {bomb, sideLim, blob.ReasonTooLarge, "a side"},
		"a PNG over the pixels": {bomb, pixelLim, blob.ReasonTooLarge, "pixels"},
		"a cut header":          {gifFrames(4, 4, 1)[:8], lim, attachments.ReasonInvalidImage, "image/gif"},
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

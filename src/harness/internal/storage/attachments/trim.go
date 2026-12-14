package attachments

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net/http"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// blankPaper is the least value of every colour channel (of 0xFFFF) of a pixel
// TrimImage takes for blank paper.
const blankPaper = 0xFA00

// TrimImage crops the PNG data to what is drawn on it: the smallest rectangle
// holding every pixel that is not blank paper (near white, or transparent).
// It is for a page image whose content sits on a sheet of paper, such as a
// worksheet range printed on one page (DH-D-MEDIA-7), and returns the PNG of
// that rectangle and the rectangle. Like AdmitImage it bounds the data in
// bytes and the picture in pixels and per side from its header before
// anything proportional to the picture is allocated (attachment/too-large),
// decodes inside recover (attachment/invalid-image) only once decodeGate
// admits its pixels, and returns ctx's error when ctx ends while it waits or
// scans. A blank picture, or one with no margin, is returned as it is, with
// its whole bounds.
func TrimImage(ctx context.Context, data []byte, lim ImageLimits) ([]byte, image.Rectangle, error) {
	if int64(len(data)) > lim.MaxBytes {
		return nil, image.Rectangle{}, herr.Newf(blob.ReasonTooLarge, "the image is larger than %d bytes", lim.MaxBytes)
	}
	if typ := http.DetectContentType(data); typ != "image/png" {
		return nil, image.Rectangle{}, herr.Newf(ReasonUnsupportedType, "%s, not a PNG", typ)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, image.Rectangle{}, herr.Wrap(ReasonInvalidImage, err, "not a valid image/png")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > lim.MaxSide || cfg.Height > lim.MaxSide ||
		int64(cfg.Width)*int64(cfg.Height) > lim.MaxPixels {
		return nil, image.Rectangle{}, herr.Newf(blob.ReasonTooLarge, "%dx%d pixels is outside 1..%d pixels, %d a side", cfg.Width, cfg.Height, lim.MaxPixels, lim.MaxSide)
	}
	weight := int64(cfg.Width) * int64(cfg.Height)
	if err := decodeGate.acquire(ctx, weight); err != nil {
		return nil, image.Rectangle{}, err
	}
	defer decodeGate.release(weight)
	img, err := decodeSafely("image/png", data)
	if err != nil {
		return nil, image.Rectangle{}, herr.Wrap(ReasonInvalidImage, err, "not a valid image/png")
	}
	b := img.Bounds()
	box := image.Rectangle{Min: b.Max, Max: b.Min}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		if err := ctx.Err(); err != nil {
			return nil, image.Rectangle{}, err
		}
		for x := b.Min.X; x < b.Max.X; x++ {
			if r, g, bl, a := img.At(x, y).RGBA(); a == 0 || min(r, g, bl) >= blankPaper {
				continue
			}
			box.Min.X, box.Min.Y = min(box.Min.X, x), min(box.Min.Y, y)
			box.Max.X, box.Max.Y = max(box.Max.X, x+1), max(box.Max.Y, y+1)
		}
	}
	sub, ok := img.(interface {
		SubImage(image.Rectangle) image.Image
	})
	if box.Empty() || box == b || !ok {
		return data, b, nil
	}
	var out bytes.Buffer
	if err := png.Encode(&out, sub.SubImage(box)); err != nil {
		return nil, image.Rectangle{}, herr.Wrap(ReasonInvalidImage, err, "encode the trimmed image")
	}
	return out.Bytes(), box, nil
}

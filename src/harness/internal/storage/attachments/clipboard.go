package attachments

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net/http"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// ClipboardPNG is a stored image as PNG, the one image type every browser's
// clipboard accepts (DH-ADR-UICHAT-9): one of ImageTypes, bounded as AdmitImage
// bounds it (bytes, pixels and sides from its header) and decoded, inside
// recover and the shared pixel budget, then encoded as PNG. A stored PNG takes
// the same way, so what an uploader put after its end or in its text chunks is
// never answered. Bytes that do not sniff as an image are
// attachment/unsupported-type.
func ClipboardPNG(ctx context.Context, data []byte, lim ImageLimits) ([]byte, error) {
	if int64(len(data)) > lim.MaxBytes {
		return nil, herr.Newf(blob.ReasonTooLarge, "the image is larger than %d bytes", lim.MaxBytes)
	}
	typ := http.DetectContentType(data)
	if !slices.Contains(ImageTypes, typ) {
		return nil, herr.Newf(ReasonUnsupportedType, "%s, not an image (png, jpeg, gif or webp)", typ)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, herr.Wrap(ReasonInvalidImage, err, "not a valid "+typ)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > lim.MaxSide || cfg.Height > lim.MaxSide ||
		int64(cfg.Width)*int64(cfg.Height) > lim.MaxPixels {
		return nil, herr.Newf(blob.ReasonTooLarge, "%dx%d pixels is outside 1..%d pixels, %d a side", cfg.Width, cfg.Height, lim.MaxPixels, lim.MaxSide)
	}
	weight := int64(cfg.Width) * int64(cfg.Height)
	if err := decodeGate.acquire(ctx, weight); err != nil {
		return nil, err
	}
	defer decodeGate.release(weight)
	img, err := decodeSafely(typ, data)
	if err != nil {
		return nil, herr.Wrap(ReasonInvalidImage, err, "not a valid "+typ)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return nil, herr.Wrap(ReasonInvalidImage, err, "encode the clipboard image")
	}
	return b.Bytes(), nil
}

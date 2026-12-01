package attachments

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

// The image admission reasons (storage.md §6.4); an image over a limit is
// blob.ReasonTooLarge (attachment/too-large).
const (
	ReasonInvalidImage    herr.Reason = "attachment/invalid-image"
	ReasonUnsupportedType herr.Reason = "attachment/unsupported-type"
)

// ImageTypes are the media types an image may sniff as (vocab.Image).
var ImageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// ImageLimits are the fixed limits of image admission (DH-D-STORAGE-4,
// libs/sharp.md §6): the source is bounded in bytes, in pixels and per side
// from its header before it is decoded; an admitted image larger than the
// normalized form is downscaled to it.
type ImageLimits struct {
	MaxBytes     int64 // one source file
	MaxPixels    int64 // width × height at admission; for a GIF, all frames together
	MaxSide      int   // either side at admission
	MaxGIFFrames int   // frames of one GIF, counted before any is decoded
	BudgetPixels int64 // width × height of the normalized form
	MaxLongEdge  int   // the long edge of the normalized form
	TargetBytes  int   // the encoded size the normalized form aims at
}

// DefaultImageLimits are the documented defaults (libs/sharp.md:53).
var DefaultImageLimits = ImageLimits{
	MaxBytes:     50 << 20,
	MaxPixels:    64_000_000,
	MaxSide:      65_535,
	MaxGIFFrames: 1024,
	BudgetPixels: 2048 * 2048,
	MaxLongEdge:  8192,
	TargetBytes:  4 << 20,
}

// jpegLadder is the JPEG quality tried in order until the output meets the
// target; when none does, the smallest is kept.
var jpegLadder = []int{85, 75, 60}

// AdmittedImage is the one stored form of an admitted image.
type AdmittedImage struct {
	Data           []byte // the bytes stored: the source verbatim, or its normalized re-encoding
	MediaType      string
	Width, Height  int
	DownscaledFrom image.Point // the source size when it was downscaled, else zero
}

// AdmitImage runs the admission pipeline over the bytes of one untrusted
// image, in order: byte limit; format sniffed from the bytes (PNG, JPEG, GIF,
// WebP, else attachment/unsupported-type); header-only size check of pixels
// and sides, and for a GIF of every frame, before anything proportional to the
// picture is allocated (attachment/too-large); a full decode inside recover
// (attachment/invalid-image); then, when the picture exceeds the normalized
// form or the target size, a deterministic downscale (never enlarging, aspect
// kept) and re-encode (PNG when it has transparency, else the JPEG ladder),
// whose output is decoded once more before it is returned. A file within every
// limit is returned byte for byte, except an animated GIF, whose first frame
// alone is re-encoded (DH-LIB-SHARP-R7). The decode, scale and re-encode run
// only once decodeGate admits their pixels, so concurrent admissions together
// hold a bounded number of decoded pixels (DH-LIB-SHARP-R4); a cancelled wait
// is ctx's error. The package is the only decoder of untrusted images
// (archtest.ImageDecoders).
func AdmitImage(ctx context.Context, data []byte, lim ImageLimits) (AdmittedImage, error) {
	if int64(len(data)) > lim.MaxBytes {
		return AdmittedImage{}, herr.Newf(blob.ReasonTooLarge, "the image is larger than %d bytes", lim.MaxBytes)
	}
	typ := http.DetectContentType(data)
	if !slices.Contains(ImageTypes, typ) {
		return AdmittedImage{}, herr.Newf(ReasonUnsupportedType, "%s, not an image (png, jpeg, gif or webp)", typ)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return AdmittedImage{}, herr.Wrap(ReasonInvalidImage, err, "not a valid "+typ)
	}
	if "image/"+format != typ {
		return AdmittedImage{}, herr.Newf(ReasonInvalidImage, "not a valid %s: it decodes as %s", typ, format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > lim.MaxSide || cfg.Height > lim.MaxSide ||
		int64(cfg.Width)*int64(cfg.Height) > lim.MaxPixels {
		return AdmittedImage{}, herr.Newf(blob.ReasonTooLarge, "%dx%d pixels is outside 1..%d pixels, %d a side", cfg.Width, cfg.Height, lim.MaxPixels, lim.MaxSide)
	}
	frames := 1
	if typ == "image/gif" {
		if frames, err = gifWithinBounds(data, lim); err != nil {
			return AdmittedImage{}, err
		}
	}
	w, h := normalizedSize(cfg.Width, cfg.Height, lim)
	weight := int64(cfg.Width)*int64(cfg.Height) + int64(w)*int64(h)
	if err := decodeGate.acquire(ctx, weight); err != nil {
		return AdmittedImage{}, err
	}
	defer decodeGate.release(weight)
	img, err := decodeSafely(typ, data)
	if err != nil {
		return AdmittedImage{}, herr.Wrap(ReasonInvalidImage, err, "not a valid "+typ)
	}
	if w == cfg.Width && h == cfg.Height && len(data) <= lim.TargetBytes && frames == 1 {
		return AdmittedImage{Data: data, MediaType: typ, Width: w, Height: h}, nil
	}
	out, outType, err := reencode(img, cfg.Width, cfg.Height, w, h, lim.TargetBytes)
	if err != nil {
		return AdmittedImage{}, err
	}
	if c, _, err := image.DecodeConfig(bytes.NewReader(out)); err != nil || c.Width != w || c.Height != h {
		return AdmittedImage{}, herr.Newf(ReasonInvalidImage, "the normalized image does not read back as %dx%d: %v", w, h, err)
	}
	if _, err := decodeSafely(outType, out); err != nil {
		return AdmittedImage{}, herr.Wrap(ReasonInvalidImage, err, "the normalized image does not decode")
	}
	a := AdmittedImage{Data: out, MediaType: outType, Width: w, Height: h}
	if w != cfg.Width || h != cfg.Height {
		a.DownscaledFrom = image.Pt(cfg.Width, cfg.Height)
	}
	return a, nil
}

// decodeFull decodes a whole picture; a GIF for its first frame only. Tests
// replace it to see whether a refused file reached a decode.
var decodeFull = func(typ string, data []byte) (image.Image, error) {
	if typ == "image/gif" {
		return gif.Decode(bytes.NewReader(data))
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	return img, err
}

// decodeSafely runs decodeFull, turning a decoder panic into an error.
func decodeSafely(typ string, data []byte) (img image.Image, err error) {
	defer func() {
		if r := recover(); r != nil {
			img, err = nil, fmt.Errorf("the decoder failed: %v", r)
		}
	}()
	return decodeFull(typ, data)
}

// normalizedSize is w×h scaled down, aspect kept, to fit the pixel budget and
// then the long-edge cap; it never enlarges and never reaches zero.
func normalizedSize(w, h int, lim ImageLimits) (int, int) {
	s := 1.0
	if px := float64(w) * float64(h); px > float64(lim.BudgetPixels) {
		s = math.Sqrt(float64(lim.BudgetPixels) / px)
	}
	if long := float64(max(w, h)) * s; long > float64(lim.MaxLongEdge) {
		s *= float64(lim.MaxLongEdge) / long
	}
	if s >= 1 {
		return w, h
	}
	return max(1, int(float64(w)*s)), max(1, int(float64(h)*s))
}

// reencode draws img, placed on the sw×sh canvas, at w×h (CatmullRom) and
// encodes it: PNG when it has transparency, else JPEG at the first ladder
// quality within target, or the smallest when none is. A GIF's first frame
// may cover only part of its logical screen; it is scaled into its own
// scaled rectangle at its scaled offset and the rest stays transparent.
func reencode(img image.Image, sw, sh, w, h, target int) ([]byte, string, error) {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	src := img.Bounds().Intersect(image.Rect(0, 0, sw, sh))
	if !src.Empty() {
		dr := image.Rect(src.Min.X*w/sw, src.Min.Y*h/sh, ceilDiv(src.Max.X*w, sw), ceilDiv(src.Max.Y*h, sh))
		draw.CatmullRom.Scale(dst, dr, img, src, draw.Src, nil)
	}
	var b bytes.Buffer
	if !dst.Opaque() {
		if err := png.Encode(&b, dst); err != nil {
			return nil, "", herr.Wrap(ReasonInvalidImage, err, "encode the normalized image")
		}
		return b.Bytes(), "image/png", nil
	}
	var best []byte
	for _, q := range jpegLadder {
		b.Reset()
		if err := jpeg.Encode(&b, dst, &jpeg.Options{Quality: q}); err != nil {
			return nil, "", herr.Wrap(ReasonInvalidImage, err, "encode the normalized image")
		}
		if best == nil || b.Len() < len(best) {
			best = bytes.Clone(b.Bytes())
		}
		if b.Len() <= target {
			break
		}
	}
	return best, "image/jpeg", nil
}

func ceilDiv(a, b int) int { return (a + b - 1) / b }

// gifWithinBounds walks a GIF's blocks without decoding them and refuses more
// than lim.MaxGIFFrames frames or frames whose pixels sum past lim.MaxPixels,
// and returns how many frames it holds. A block that runs past the end is an
// error.
func gifWithinBounds(data []byte, lim ImageLimits) (int, error) {
	invalid := func(msg string) error { return herr.New(ReasonInvalidImage, "not a valid image/gif: "+msg) }
	if len(data) < 13 {
		return 0, invalid("a truncated GIF header")
	}
	at := 13
	if flags := data[10]; flags&0x80 != 0 {
		at += 3 << (flags&7 + 1)
	}
	// skipSubBlocks moves past a chain of data sub-blocks and its terminator.
	skipSubBlocks := func() error {
		for {
			if at >= len(data) {
				return invalid("a truncated GIF block")
			}
			n := int(data[at])
			at += 1 + n
			if n == 0 {
				return nil
			}
		}
	}
	frames, pixels := 0, int64(0)
	for {
		if at >= len(data) {
			return 0, invalid("a GIF with no trailer")
		}
		switch data[at] {
		case 0x3b:
			return frames, nil
		case 0x21:
			at += 2
			if err := skipSubBlocks(); err != nil {
				return 0, err
			}
		case 0x2c:
			if at+10 > len(data) {
				return 0, invalid("a truncated GIF frame header")
			}
			w := int64(binary.LittleEndian.Uint16(data[at+5:]))
			h := int64(binary.LittleEndian.Uint16(data[at+7:]))
			flags := data[at+9]
			at += 10
			if flags&0x80 != 0 {
				at += 3 << (flags&7 + 1)
			}
			frames++
			pixels += w * h
			if frames > lim.MaxGIFFrames {
				return 0, herr.Newf(blob.ReasonTooLarge, "a GIF of more than %d frames", lim.MaxGIFFrames)
			}
			if pixels > lim.MaxPixels {
				return 0, herr.Newf(blob.ReasonTooLarge, "a GIF whose frames hold more than %d pixels", lim.MaxPixels)
			}
			at++ // LZW minimum code size
			if err := skipSubBlocks(); err != nil {
				return 0, err
			}
		default:
			return 0, invalid(fmt.Sprintf("an unknown GIF block 0x%02x", data[at]))
		}
	}
}

// ImageRef is a stored admitted image: its file and what admission made of it.
type ImageRef struct {
	FileRef
	MediaType      string
	Width, Height  int
	DownscaledFrom image.Point
}

// SaveImage admits the image read from r (at most lim.MaxBytes are read) and
// stores its one admitted form as a file named name, its extension replaced
// when it does not name the stored type. Equal admitted bytes are one object (SaveFile).
func (s *Store) SaveImage(ctx context.Context, name string, r io.Reader, lim ImageLimits) (ImageRef, error) {
	data, err := io.ReadAll(io.LimitReader(r, lim.MaxBytes+1))
	if err != nil {
		return ImageRef{}, herr.Wrap(blob.ReasonReadFailed, err, "attachments: read the image "+name)
	}
	a, err := AdmitImage(ctx, data, lim)
	if err != nil {
		return ImageRef{}, err
	}
	return s.SaveAdmitted(ctx, name, a)
}

// SaveAdmitted stores an image AdmitImage returned, as SaveImage does.
func (s *Store) SaveAdmitted(ctx context.Context, name string, a AdmittedImage) (ImageRef, error) {
	if typeOfName(name) != a.MediaType {
		name = strings.TrimSuffix(name, filepath.Ext(name)) + extOf(a.MediaType)
	}
	fr, err := s.SaveFile(ctx, name, bytes.NewReader(a.Data))
	if err != nil {
		return ImageRef{}, err
	}
	ir := ImageRef{FileRef: fr, MediaType: a.MediaType, Width: a.Width, Height: a.Height, DownscaledFrom: a.DownscaledFrom}
	if f := s.published.Load(); f != nil {
		object, _ := s.blobs.Path(fr.Ref)
		if err := (*f)(ctx, ir, object); err != nil {
			return ImageRef{}, err
		}
	}
	return ir, nil
}

func extOf(mediaType string) string {
	if mediaType == "image/jpeg" {
		return ".jpg"
	}
	return "." + strings.TrimPrefix(mediaType, "image/")
}

// typeOfName is the image type a name's extension claims, if any.
func typeOfName(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".jpe", ".jfif":
		return "image/jpeg"
	case ".png", ".gif", ".webp":
		return "image/" + strings.ToLower(filepath.Ext(name))[1:]
	}
	return ""
}

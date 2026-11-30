package headless

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
)

// imageTypes are the media types an --attach file may sniff as (vocab.Image).
var imageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// maxAttachPixels bounds an attached image's width times height, checked from
// its header before it is decoded.
const maxAttachPixels = 1 << 26

// attachment is one admitted --attach file: its path, sniffed media type and
// the bytes that were validated, which are the bytes stored.
type attachment struct {
	path, mediaType string
	data            []byte
}

// admit checks every --attach file before any route is used: each must be a
// readable regular file, within attachments.DefaultConfig.MaxFileBytes, whose
// bytes sniff as an image and decode whole as that image (webp: its RIFF
// container and frame header are checked, as the standard library has no webp
// decoder). A relative path is against the run's working directory: the
// scenario's workspace/ for --replay (the run works in a copy of it), else the
// launch's. Every refusal is a usage error (status 64).
func admit(args Args, cwd string) ([]attachment, error) {
	base := cwd
	if args.Replay != "" {
		base = filepath.Join(absAgainst(args.Replay, cwd), replay.WorkspaceDir)
	}
	out := make([]attachment, 0, len(args.Attach))
	for _, name := range args.Attach {
		path := absAgainst(name, base)
		data, err := readAttachment(path, attachments.DefaultConfig.MaxFileBytes)
		if err != nil {
			return nil, output.Usagef("--attach %s: %v", name, err)
		}
		typ := http.DetectContentType(data)
		if !slices.Contains(imageTypes, typ) {
			return nil, output.Usagef("--attach %s is %s, not an image (png, jpeg, gif or webp)", name, typ)
		}
		if err := validImage(typ, data); err != nil {
			return nil, output.Usagef("--attach %s is not a valid %s: %v", name, typ, err)
		}
		out = append(out, attachment{path: path, mediaType: typ, data: data})
	}
	return out, nil
}

// readAttachment reads the regular file at path, refusing one over limit bytes.
func readAttachment(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return nil, err
	} else if !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	return data, nil
}

// validImage decodes data whole as typ: a signature-only or truncated file fails.
func validImage(typ string, data []byte) error {
	if typ == "image/webp" {
		return validWebP(data)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return err
	}
	if "image/"+format != typ {
		return fmt.Errorf("it decodes as %s", format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxAttachPixels {
		return fmt.Errorf("%dx%d pixels is outside 1..%d", cfg.Width, cfg.Height, maxAttachPixels)
	}
	if typ == "image/gif" {
		_, err = gif.DecodeAll(bytes.NewReader(data))
	} else {
		_, _, err = image.Decode(bytes.NewReader(data))
	}
	return err
}

// validWebP checks a webp file's RIFF container (its declared size is the
// file's, every chunk is within it) and that its first chunk is a VP8, VP8L
// or VP8X header naming a picture of at least one pixel.
func validWebP(data []byte) error {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return errors.New("no RIFF WEBP header")
	}
	if n := int64(binary.LittleEndian.Uint32(data[4:8])) + 8; n != int64(len(data)) {
		return fmt.Errorf("the RIFF header declares %d bytes, the file has %d", n, len(data))
	}
	var first string
	var payload []byte
	for rest := data[12:]; len(rest) > 0; {
		if len(rest) < 8 {
			return errors.New("a truncated chunk header")
		}
		size := int64(binary.LittleEndian.Uint32(rest[4:8]))
		end := 8 + size + size&1
		if end > int64(len(rest)) && 8+size != int64(len(rest)) {
			return fmt.Errorf("chunk %q runs past the end of the file", rest[:4])
		}
		if first == "" {
			first, payload = string(rest[:4]), rest[8:8+size]
		}
		rest = rest[min(end, int64(len(rest))):]
	}
	var w, h int
	switch {
	case first == "VP8 " && len(payload) >= 10 && payload[3] == 0x9d && payload[4] == 0x01 && payload[5] == 0x2a:
		w = int(binary.LittleEndian.Uint16(payload[6:8]) & 0x3fff)
		h = int(binary.LittleEndian.Uint16(payload[8:10]) & 0x3fff)
	case first == "VP8L" && len(payload) >= 5 && payload[0] == 0x2f:
		bits := binary.LittleEndian.Uint32(payload[1:5])
		w, h = int(bits&0x3fff)+1, int(bits>>14&0x3fff)+1
	case first == "VP8X" && len(payload) >= 10:
		w = int(uint32(payload[4])|uint32(payload[5])<<8|uint32(payload[6])<<16) + 1
		h = int(uint32(payload[7])|uint32(payload[8])<<8|uint32(payload[9])<<16) + 1
	default:
		return fmt.Errorf("no VP8, VP8L or VP8X frame header (first chunk %q)", first)
	}
	if w <= 0 || h <= 0 || int64(w)*int64(h) > maxAttachPixels {
		return fmt.Errorf("%dx%d pixels is outside 1..%d", w, h, maxAttachPixels)
	}
	return nil
}

// saveAttachments saves the validated bytes of each admitted file in the
// attachment store, in order, and returns the images the task message carries.
func saveAttachments(ctx context.Context, att *attachments.Store, files []attachment) ([]vocab.Image, error) {
	images := make([]vocab.Image, 0, len(files))
	for _, a := range files {
		fr, err := att.SaveFile(ctx, filepath.Base(a.path), bytes.NewReader(a.data))
		if err != nil {
			return nil, fmt.Errorf("attach %s: %w", a.path, err)
		}
		images = append(images, vocab.Image{MediaType: a.mediaType, Ref: fr.Ref.String()})
	}
	return images, nil
}

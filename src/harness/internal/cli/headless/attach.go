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
	_ "golang.org/x/image/webp"
)

// imageTypes are the media types an --attach file may sniff as (vocab.Image).
var imageTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// maxAttachPixels bounds an attached image's width times height, checked from
// its header before it is decoded.
const maxAttachPixels = 1 << 26

// maxGIFFrames bounds an attached GIF's frames; their pixels together are
// bounded by maxAttachPixels.
const maxGIFFrames = 1024

// attachment is one admitted --attach file: its path, sniffed media type and
// the bytes that were validated, which are the bytes stored.
type attachment struct {
	path, mediaType string
	data            []byte
}

// admit checks every --attach file before any route is used: each must be a
// readable regular file, within attachments.DefaultConfig.MaxFileBytes, whose
// bytes sniff as an image and decode whole as that image (webp through
// golang.org/x/image/webp). A relative path is against the run's working directory: the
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

// validImage decodes data whole as typ: a signature-only, header-only or
// truncated file fails.
func validImage(typ string, data []byte) error {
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
		// DecodeAll keeps every frame: bound them all before any is decoded.
		if err := gifWithinBounds(data); err != nil {
			return err
		}
		_, err = gif.DecodeAll(bytes.NewReader(data))
	} else {
		_, _, err = image.Decode(bytes.NewReader(data))
	}
	return err
}

// gifWithinBounds walks a GIF's blocks without decoding them and refuses more
// than maxGIFFrames frames or frames whose pixels sum past maxAttachPixels.
// A block that runs past the end is an error.
func gifWithinBounds(data []byte) error {
	if len(data) < 13 {
		return errors.New("a truncated GIF header")
	}
	at := 13
	if flags := data[10]; flags&0x80 != 0 {
		at += 3 << (flags&7 + 1)
	}
	// skipSubBlocks moves past a chain of data sub-blocks and its terminator.
	skipSubBlocks := func() error {
		for {
			if at >= len(data) {
				return errors.New("a truncated GIF block")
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
			return errors.New("a GIF with no trailer")
		}
		switch data[at] {
		case 0x3b:
			return nil
		case 0x21:
			at += 2
			if err := skipSubBlocks(); err != nil {
				return err
			}
		case 0x2c:
			if at+10 > len(data) {
				return errors.New("a truncated GIF frame header")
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
			if frames > maxGIFFrames {
				return fmt.Errorf("more than %d frames", maxGIFFrames)
			}
			if pixels > maxAttachPixels {
				return fmt.Errorf("its frames hold more than %d pixels", maxAttachPixels)
			}
			at++ // LZW minimum code size
			if err := skipSubBlocks(); err != nil {
				return err
			}
		default:
			return fmt.Errorf("an unknown GIF block 0x%02x", data[at])
		}
	}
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

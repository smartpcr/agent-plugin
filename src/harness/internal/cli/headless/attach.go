package headless

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
)

// attachment is one admitted --attach file: its path and its admitted form,
// which is what is stored.
type attachment struct {
	path string
	attachments.AdmittedImage
}

// admit checks every --attach file before any route is used: each must be a
// readable regular file admitted by attachments.AdmitImage under
// attachments.DefaultImageLimits (sniffed as png, jpeg, gif or webp, within the
// byte, pixel and side limits before it is decoded, decoded whole, and
// downscaled when larger than the normalized form; an animated GIF keeps its
// first frame). A relative path is against the run's working directory: the
// scenario's workspace/ for --replay (the run works in a copy of it), else the
// launch's. Every refusal is a usage error (status 64).
func admit(ctx context.Context, args Args, cwd string) ([]attachment, error) {
	base := cwd
	if args.Replay != "" {
		base = filepath.Join(absAgainst(args.Replay, cwd), replay.WorkspaceDir)
	}
	out := make([]attachment, 0, len(args.Attach))
	for _, name := range args.Attach {
		path := absAgainst(name, base)
		data, err := readAttachment(path, attachments.DefaultImageLimits.MaxBytes)
		if err != nil {
			return nil, output.Usagef("--attach %s: %v", name, err)
		}
		img, err := attachments.AdmitImage(ctx, data, attachments.DefaultImageLimits)
		if err != nil {
			return nil, output.Usagef("--attach %s is refused: %v", name, err)
		}
		out = append(out, attachment{path: path, AdmittedImage: img})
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

// saveAttachments saves the admitted form of each admitted file in the
// attachment store, in order, and returns the images the task message carries.
func saveAttachments(ctx context.Context, att *attachments.Store, files []attachment) ([]vocab.Image, error) {
	images := make([]vocab.Image, 0, len(files))
	for _, a := range files {
		ir, err := att.SaveAdmitted(ctx, filepath.Base(a.path), a.AdmittedImage)
		if err != nil {
			return nil, fmt.Errorf("attach %s: %w", a.path, err)
		}
		images = append(images, vocab.Image{MediaType: ir.MediaType, Ref: ir.Ref.String()})
	}
	return images, nil
}

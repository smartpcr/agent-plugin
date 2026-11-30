package headless

import (
	"context"
	"errors"
	"fmt"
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

// attachment is one admitted --attach file: its path and sniffed media type.
type attachment struct {
	path, mediaType string
}

// admit checks every --attach file before any route is used: each must be a
// readable regular file whose first bytes sniff as an image. A relative path is
// against the run's working directory: the scenario's workspace/ for --replay
// (the run works in a copy of it), else the launch's. Every refusal is a usage
// error (status 64).
func admit(args Args, cwd string) ([]attachment, error) {
	base := cwd
	if args.Replay != "" {
		base = filepath.Join(absAgainst(args.Replay, cwd), replay.WorkspaceDir)
	}
	out := make([]attachment, 0, len(args.Attach))
	for _, name := range args.Attach {
		path := absAgainst(name, base)
		typ, err := sniff(path)
		if err != nil {
			return nil, output.Usagef("--attach %s: %v", name, err)
		}
		if !slices.Contains(imageTypes, typ) {
			return nil, output.Usagef("--attach %s is %s, not an image (png, jpeg, gif or webp)", name, typ)
		}
		out = append(out, attachment{path: path, mediaType: typ})
	}
	return out, nil
}

// sniff is the media type of path's first bytes.
func sniff(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return "", err
	} else if !st.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", err
	}
	return http.DetectContentType(head[:n]), nil
}

// saveAttachments saves each admitted file in the attachment store, in order, and returns
// the images the task message carries.
func saveAttachments(ctx context.Context, att *attachments.Store, files []attachment) ([]vocab.Image, error) {
	images := make([]vocab.Image, 0, len(files))
	for _, a := range files {
		f, err := os.Open(a.path)
		if err != nil {
			return nil, fmt.Errorf("attach %s: %w", a.path, err)
		}
		fr, err := att.SaveFile(ctx, filepath.Base(a.path), f)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("attach %s: %w", a.path, err)
		}
		images = append(images, vocab.Image{MediaType: a.mediaType, Ref: fr.Ref.String()})
	}
	return images, nil
}

package tools

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// ReadImageName is read_image's model-facing name (DH-D-FS-7).
const ReadImageName = "read_image"

// ReasonNoImageInput is read_image's refusal on a route whose model declares no
// image input.
const ReasonNoImageInput herr.Reason = "fs/no-image-input"

// ReadImageIn is read_image's input.
type ReadImageIn struct {
	// FilePath is the image file, or an attachment reference (kind:digest); a
	// relative path is from the session's working directory.
	FilePath string `json:"file_path" dsh:"required"`
}

// Images is what read_image needs: the attachment store that admits and keeps
// the image, and the catalogue that says whether a route accepts images.
type Images struct {
	Store *attachments.Store
	// Catalogue is looked up at each use, so a catalogue mounted after the
	// tools is seen; nil or a nil result accepts no image.
	Catalogue func() *llm.Catalogue
	Limits    attachments.ImageLimits
}

// acceptsImages reports whether the route's model declares image input; with no
// catalogue nothing does, so a text route's history never holds an image.
func (im Images) acceptsImages(route vocab.RouteID) bool {
	if im.Catalogue == nil || route == "" {
		return false
	}
	cat := im.Catalogue()
	if cat == nil {
		return false
	}
	e, err := cat.Lookup(route)
	return err == nil && e.Images.Accepts()
}

// ReadImage is the read_image declaration over o and im. It is visible only to
// a target whose route accepts images, and its body checks the same again.
func ReadImage(o *ops.Service, im Images) *htools.Declaration {
	if im.Limits == (attachments.ImageLimits{}) {
		im.Limits = attachments.DefaultImageLimits
	}
	return htools.Define(htools.Spec[ReadImageIn, htools.Content]{
		Name: ReadImageName,
		Description: "Look at an image file (PNG, JPEG, WebP or GIF; the content decides the type, not the extension). " +
			"The image is stored as an attachment and shown to you; an attachment reference is shown again without a new copy.",
		When: func(t htools.Target) (bool, error) { return im.acceptsImages(t.Model.Route), nil },
		Run: func(ctx context.Context, in ReadImageIn, run htools.Run) (htools.Content, error) {
			if im.Store == nil {
				return htools.Content{}, herr.New(ReasonNoImageInput, "read_image: no attachment store is mounted")
			}
			return readImage(ctx, o, im, call(run), in.FilePath)
		},
		Overlap:         func(in ReadImageIn) htools.Overlap { return htools.Reads(pathKey(in.FilePath)) },
		BoundsOwnOutput: true,
	})
}

func readImage(ctx context.Context, o *ops.Service, im Images, c ops.Call, path string) (htools.Content, error) {
	if ref, ok := attachments.ParseRef(path); ok {
		host, ok := im.Store.HostPath(attachments.FileRef{Ref: ref})
		if ok {
			ref, ok = im.Store.LookupPath(host)
		}
		if !ok {
			return htools.Content{}, herr.Newf(fs.CodeNotFound, "the attachment %s is not stored", path)
		}
		return existingImage(ctx, im, ref, path)
	}
	info, err := o.Stat(ctx, c, fs.Ref{Path: path})
	if err != nil {
		return htools.Content{}, err
	}
	if !info.Exists {
		return htools.Content{}, herr.Newf(fs.CodeNotFound, "%s does not exist", info.Target.Display)
	}
	if info.Type != fs.TypeFile {
		return htools.Content{}, herr.Newf(fs.CodeInvalidPath, "%s is a %s, not a file", info.Target.Display, info.Type)
	}
	if info.Size > im.Limits.MaxBytes {
		return htools.Content{}, herr.Newf(blob.ReasonTooLarge, "%s is %d bytes, more than the %d an image may be", info.Target.Display, info.Size, im.Limits.MaxBytes)
	}
	if ref, ok := im.Store.LookupPath(info.Target.Display); ok {
		return existingImage(ctx, im, ref, info.Target.Display)
	}
	rc, in, err := o.Open(ctx, c, fs.Ref{Path: path})
	if err != nil {
		return htools.Content{}, err
	}
	data, err := io.ReadAll(io.LimitReader(rc, im.Limits.MaxBytes+1))
	_ = rc.Close()
	if err != nil {
		return htools.Content{}, herr.Wrap(fs.CodeIO, err, "read "+in.Target.Display)
	}
	a, err := attachments.AdmitImage(ctx, data, im.Limits)
	if err != nil {
		return htools.Content{}, err
	}
	ir, err := im.Store.SaveAdmitted(ctx, filepath.Base(in.Target.Display), a)
	if err != nil {
		return htools.Content{}, err
	}
	text := fmt.Sprintf("%s: %s, %dx%d", in.Target.Display, ir.MediaType, ir.Width, ir.Height)
	if p := ir.DownscaledFrom; p.X > 0 {
		text += fmt.Sprintf(" (downscaled from %dx%d)", p.X, p.Y)
	}
	return imageContent(text+", attachment "+ir.Ref.String(), ir.MediaType, ir.Ref), nil
}

// existingImage is an object the store already holds. When admission keeps
// its bytes as they are, its reference is returned with nothing stored again;
// when admission changes them (an animated GIF or an oversized picture stored
// as a plain file), the admitted form is stored and its own reference
// returned, so the type and size shown always describe the referenced bytes.
func existingImage(ctx context.Context, im Images, ref blob.Ref, shown string) (htools.Content, error) {
	rc, err := im.Store.Open(ctx, ref)
	if err != nil {
		return htools.Content{}, err
	}
	data, err := io.ReadAll(io.LimitReader(rc, im.Limits.MaxBytes+1))
	_ = rc.Close()
	if err != nil {
		return htools.Content{}, herr.Wrap(fs.CodeIO, err, "read the attachment "+ref.String())
	}
	a, err := attachments.AdmitImage(ctx, data, im.Limits)
	if err != nil {
		return htools.Content{}, err
	}
	if !bytes.Equal(a.Data, data) {
		ir, err := im.Store.SaveAdmitted(ctx, filepath.Base(shown), a)
		if err != nil {
			return htools.Content{}, err
		}
		return imageContent(fmt.Sprintf("%s: %s, %dx%d, attachment %s (admitted from %s)", shown, ir.MediaType, ir.Width, ir.Height, ir.Ref, ref), ir.MediaType, ir.Ref), nil
	}
	return imageContent(fmt.Sprintf("%s: %s, %dx%d, attachment %s (already stored)", shown, a.MediaType, a.Width, a.Height, ref), a.MediaType, ref), nil
}

func imageContent(text, mediaType string, ref blob.Ref) htools.Content {
	return htools.Content{Parts: []vocab.Part{vocab.TextPart(text), vocab.ImagePart(mediaType, ref.String())}}
}

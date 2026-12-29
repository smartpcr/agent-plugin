package sessions

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// sniffBytes is how much of a part is read to tell an image from a file.
const sniffBytes = 512

// StoreAttachments is the session routes' Attachments over A07's attachment
// store (DH-D-UICORE-8). A part whose first bytes sniff as one of
// attachments.ImageTypes goes through C88's admission (Store.SaveImage under
// attachments.DefaultImageLimits), so an image is validated when it is added;
// any other part is stored verbatim (Store.SaveFile). A ref is the stored
// object's "kind:digest", which the composer's draft lists. Each upload is
// recorded in owners, and a ref is read back only through a session that
// uploaded it or was recorded as holding it (Hold).
func StoreAttachments(s *attachments.Store, owners *Owners) Attachments {
	return storeAttachments{s, owners}
}

type storeAttachments struct {
	s      *attachments.Store
	owners *Owners
}

func (a storeAttachments) Save(ctx context.Context, id session.ID, name string, r io.Reader) (Attachment, error) {
	at, err := a.save(ctx, name, r)
	if err != nil {
		return Attachment{}, err
	}
	if err := a.owners.add(ctx, id, at.Ref); err != nil {
		return Attachment{}, err
	}
	return at, nil
}

func (a storeAttachments) save(ctx context.Context, name string, r io.Reader) (Attachment, error) {
	head, err := readHead(r, sniffBytes)
	if err != nil {
		return Attachment{}, herr.Wrap(blob.ReasonReadFailed, err, "routes/sessions: read the upload "+name)
	}
	body := io.MultiReader(bytes.NewReader(head), r)
	if slices.Contains(attachments.ImageTypes, http.DetectContentType(head)) {
		ir, err := a.s.SaveImage(ctx, name, body, attachments.DefaultImageLimits)
		if err != nil {
			return Attachment{}, err
		}
		return Attachment{Ref: ir.Ref.String(), Name: ir.Name, Size: ir.Size}, nil
	}
	fr, err := a.s.SaveFile(ctx, name, body)
	if err != nil {
		return Attachment{}, err
	}
	return Attachment{Ref: fr.Ref.String(), Name: fr.Name, Size: fr.Size}, nil
}

// readHead reads up to n bytes of r. Unlike io.ReadFull it keeps a reader's
// own io.ErrUnexpectedEOF (a multipart body cut mid-part) apart from a short,
// complete part, which ends with io.EOF.
func readHead(r io.Reader, n int) ([]byte, error) {
	head := make([]byte, n)
	got := 0
	for got < n {
		m, err := r.Read(head[got:])
		got += m
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return head[:got], nil
}

// Referenced is an Attachments that also records which uploads a session's
// transcript references: an upload is referenced once a message the session
// admitted carries it. session.attachment serves a principal other than the
// owner (a share viewer, C228) only referenced uploads, so a staged upload
// never sent stays the owner's; a store without the record serves them none.
type Referenced interface {
	Refer(ctx context.Context, id session.ID, refs []string) error
	Referenced(ctx context.Context, id session.ID, ref string) (bool, error)
}

// Refer implements Referenced.
func (a storeAttachments) Refer(ctx context.Context, id session.ID, refs []string) error {
	return a.owners.send(ctx, id, refs)
}

// Holder is an Attachments that can also record that a session holds a stored
// object it did not upload: an image one of its tool results carries.
type Holder interface {
	Hold(ctx context.Context, id session.ID, ref string) error
}

// Hold implements Holder.
func (a storeAttachments) Hold(ctx context.Context, id session.ID, ref string) error {
	return a.owners.add(ctx, id, ref)
}

// Referenced implements Referenced: ref must also be one session id holds.
func (a storeAttachments) Referenced(ctx context.Context, id session.ID, ref string) (bool, error) {
	if ok, err := a.owners.sent(ctx, id, ref); err != nil || !ok {
		return false, err
	}
	return a.owners.has(ctx, id, ref)
}

// Open reads the object ref names when session id uploaded or holds it. Refs
// are content addresses shared by every session; a ref only another session
// holds is answered as unknown, so its existence is not revealed either.
func (a storeAttachments) Open(ctx context.Context, id session.ID, ref string) (string, io.ReadCloser, error) {
	owned, err := a.owners.has(ctx, id, ref)
	if err != nil {
		return "", nil, err
	}
	r, ok := attachments.ParseRef(ref)
	if ok && !owned {
		ok = false
	}
	if ok {
		// A ref names no size; the stored object's own is read, and Open still
		// verifies the digest while streaming.
		var p string
		if p, ok = a.s.HostPath(attachments.FileRef{Ref: r}); ok {
			r, ok = a.s.LookupPath(p)
		}
	}
	if !ok {
		return "", nil, herr.Newf(blob.ReasonNotFound, "routes/sessions: %q is not a stored attachment", ref)
	}
	body, err := a.s.Open(ctx, r)
	if err != nil {
		return "", nil, err
	}
	return "", body, nil
}

// Images reads each of refs as Open does and answers those whose bytes sniff
// as one of attachments.ImageTypes (each stored through admission) as images.
func (a storeAttachments) Images(ctx context.Context, id session.ID, refs []string) ([]vocab.Image, error) {
	var out []vocab.Image
	for _, ref := range refs {
		_, body, err := a.Open(ctx, id, ref)
		if err != nil {
			return nil, err
		}
		head, err := readHead(body, sniffBytes)
		_ = body.Close()
		if err != nil {
			return nil, herr.Wrap(blob.ReasonReadFailed, err, "routes/sessions: read the attachment "+ref)
		}
		if t := http.DetectContentType(head); slices.Contains(attachments.ImageTypes, t) {
			out = append(out, vocab.Image{MediaType: t, Ref: ref})
		}
	}
	return out, nil
}

// attachmentProblem is the answer to an attachment store's refusal, nil for an
// error it does not name: a refused image is 422, a file over the limit 413, a
// body that ends or fails mid-part 400 and an unknown ref 404.
func attachmentProblem(err error) web.Response {
	switch {
	case herr.Has(err, attachments.ReasonInvalidImage), herr.Has(err, attachments.ReasonUnsupportedType):
		return &web.Problem{Status: http.StatusUnprocessableEntity, Code: web.CodeBadRequest, Detail: "the image is refused"}
	case herr.Has(err, blob.ReasonTooLarge):
		return &web.Problem{Status: http.StatusRequestEntityTooLarge, Detail: "the file is too large"}
	case herr.Has(err, blob.ReasonReadFailed), errors.Is(err, io.ErrUnexpectedEOF):
		return &web.Problem{Status: http.StatusBadRequest, Code: web.CodeBadRequest, Detail: "the upload body is malformed"}
	case herr.Has(err, blob.ReasonNotFound):
		return &web.Problem{Status: http.StatusNotFound, Detail: "no such attachment"}
	}
	return nil
}

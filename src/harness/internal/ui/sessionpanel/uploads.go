package sessionpanel

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Uploads is C176 as the upload section reads it (*upload.Service is one).
type Uploads interface {
	Latest(ctx context.Context, id session.ID) (upload.Preview, error)
	Preview(ctx context.Context, id session.ID, through event.Seq) (upload.Preview, error)
	Records(ctx context.Context, p upload.Preview, page upload.Page) ([]upload.Record, error)
	Authorise(ctx context.Context, p upload.Preview) (upload.State, error)
}

var errNoUploads = herr.New(upload.ReasonUnavailable, "ui/sessionpanel: no session upload service")

// WithUploads is d with Upload, Authorise and Page over the service svc returns
// (looked up on each call, so an unloaded service draws no section), and
// identity the installation identifier the upload would be sent under ("" when
// authorising creates one; nil is always "").
func (d Deps) WithUploads(svc func() (Uploads, bool), identity func(context.Context) string) Deps {
	get := func() (Uploads, error) {
		u, ok := svc()
		if !ok || u == nil {
			return nil, errNoUploads
		}
		return u, nil
	}
	draw := func(ctx context.Context, u Uploads, p upload.Preview, offset int) (UploadPreview, error) {
		recs, err := u.Records(ctx, p, upload.Page{Offset: offset, Limit: UploadPage})
		if err != nil {
			return UploadPreview{}, err
		}
		pv := UploadFrom(p, recs)
		if identity != nil {
			pv.Identity = identity(ctx)
		}
		return pv, nil
	}
	d.Upload = func(ctx context.Context, id session.ID) (UploadPreview, error) {
		u, err := get()
		if err != nil {
			return UploadPreview{}, err
		}
		p, err := u.Latest(ctx, id)
		if err != nil {
			return UploadPreview{}, err
		}
		return draw(ctx, u, p, 0)
	}
	d.Page = func(ctx context.Context, id session.ID, c UploadConsent, offset int) (UploadPreview, error) {
		u, err := get()
		if err != nil {
			return UploadPreview{}, err
		}
		p, err := u.Preview(ctx, id, event.Seq(c.Through))
		if err != nil {
			return UploadPreview{}, err
		}
		if p.Fingerprint != c.Fingerprint || p.Digest != c.Digest || p.Destination != c.Destination {
			return UploadPreview{}, herr.Newf(upload.ReasonChanged, "ui/sessionpanel: the preview of %s changed; preview again", id)
		}
		return draw(ctx, u, p, offset)
	}
	d.Authorise = func(ctx context.Context, id session.ID, c UploadConsent) error {
		u, err := get()
		if err != nil {
			return err
		}
		_, err = u.Authorise(ctx, Consent(id, c))
		return err
	}
	return d
}

// Consent is the preview c names, as Authorise takes it.
func Consent(id session.ID, c UploadConsent) upload.Preview {
	return upload.Preview{Session: id, Through: event.Seq(c.Through), Fingerprint: c.Fingerprint, Digest: c.Digest, Destination: c.Destination}
}

// UploadFrom is p drawn with recs, the page of its records to show.
func UploadFrom(p upload.Preview, recs []upload.Record) UploadPreview {
	pv := UploadPreview{Through: int64(p.Through), Fingerprint: p.Fingerprint, Digest: p.Digest, Count: p.Count, Destination: p.Destination}
	for _, r := range recs {
		pv.Records = append(pv.Records, UploadRecord{Seq: int64(r.Seq), Type: r.Type, Withheld: r.Withheld, Body: string(r.Canonical())})
	}
	return pv
}

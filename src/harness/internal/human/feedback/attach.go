package feedback

import (
	"context"
	"io"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Uploads is C176 as feedback uses it (C182, DH-D-HUMAN-10): the session is
// previewed, exported and sent only through these calls, so the only bytes of
// the session that leave the machine are the redacted records of a preview the
// user authorised (architecture.md F1: "feedback (C182) -> same
// Preview/Records/Authorise; nothing else sends"). *upload.Service is one.
type Uploads interface {
	Status(ctx context.Context, id session.ID) (upload.State, error)
	Preview(ctx context.Context, id session.ID, through event.Seq) (upload.Preview, error)
	Records(ctx context.Context, p upload.Preview, page upload.Page) ([]upload.Record, error)
	Authorise(ctx context.Context, p upload.Preview) (upload.State, error)
}

// Attachment is the session upload a feedback report names: the authorised
// consent boundary and the digest of exactly the records that upload sends,
// and the seq of the authorisation that began it. It carries no record.
type Attachment struct {
	Session     session.ID `json:"session"`
	Through     event.Seq  `json:"through"`
	Fingerprint string     `json:"fingerprint"`
	Digest      string     `json:"digest"`
	Destination string     `json:"destination"`
	// Authorisation is the upload's session-upload/authorised seq: an upload
	// authorised again of the same preview is another upload.
	Authorisation event.Seq `json:"authorisation"`
}

// Report is the feedback request of a session: its active items and, when the
// user ticked "attach session" and an upload of the session was authorised,
// the Attachment naming it. It never carries session records.
type Report struct {
	Session    session.ID  `json:"session"`
	Items      []Item      `json:"items"`
	Attachment *Attachment `json:"attachment,omitempty"`
}

// Report is the feedback request of id. With attach, it names the session's
// authorised upload, one that has not ended or that completed; without one,
// or one that ended otherwise, the report attaches nothing.
func (s *Service) Report(ctx context.Context, id session.ID, attach bool, up Uploads) (Report, error) {
	items, err := s.List(ctx, id)
	if err != nil {
		return Report{}, err
	}
	r := Report{Session: id}
	for _, it := range items {
		if it.State() == Active {
			r.Items = append(r.Items, it)
		}
	}
	if !attach {
		return r, nil
	}
	if up == nil {
		return Report{}, herr.New(ReasonInvalid, "feedback: no session upload to attach")
	}
	st, err := up.Status(ctx, id)
	if err != nil {
		return Report{}, err
	}
	if st.Digest != "" && (st.Active() || st.Reason == upload.Completed) {
		a := attachment(id, st)
		r.Attachment = &a
	}
	return r, nil
}

// Attached is the session's upload state while it is still the upload a
// names: the same authorisation, consent boundary, fingerprint, digest and
// destination. Once another upload of the session replaced it, even one
// authorised again of the same preview, ok is false and the state, which
// is that other upload's, says nothing about a.
func (s *Service) Attached(ctx context.Context, a Attachment, up Uploads) (st upload.State, ok bool, err error) {
	if up == nil {
		return upload.State{}, false, herr.New(ReasonInvalid, "feedback: no session upload to track")
	}
	st, err = up.Status(ctx, a.Session)
	if err != nil {
		return upload.State{}, false, err
	}
	return st, st.Phase != upload.PhaseNone && st.Authorisation == a.Authorisation && st.Through == a.Through && st.Fingerprint == a.Fingerprint &&
		st.Digest == a.Digest && st.Destination == a.Destination, nil
}

// PreviewAttachment fixes what attaching the session through through would
// send: C176's Preview. It sends nothing.
func (s *Service) PreviewAttachment(ctx context.Context, id session.ID, through event.Seq, up Uploads) (upload.Preview, error) {
	if up == nil {
		return upload.Preview{}, herr.New(ReasonInvalid, "feedback: no session upload to preview")
	}
	return up.Preview(ctx, id, through)
}

// ExportAttachment writes every record p fixes to w, one canonical line each:
// exactly the redacted bytes Authorise of p would send, so the export's
// upload.Digest is p's. It sends nothing; a p that no longer matches is
// upload/needs-reconfirmation.
func (s *Service) ExportAttachment(ctx context.Context, p upload.Preview, up Uploads, w io.Writer) error {
	if up == nil {
		return herr.New(ReasonInvalid, "feedback: no session upload to export")
	}
	for off := 0; off < p.Count; {
		recs, err := up.Records(ctx, p, upload.Page{Offset: off})
		if err != nil {
			return err
		}
		if len(recs) == 0 {
			return herr.Newf(upload.ReasonChanged, "feedback: the preview of %s ended at record %d of %d", p.Session, off, p.Count)
		}
		for _, r := range recs {
			if _, err := w.Write(append(r.Canonical(), '\n')); err != nil {
				return err
			}
		}
		off += len(recs)
	}
	return nil
}

// AttachUpload authorises p, the preview the user confirmed, through C176 and
// returns the Attachment a later Report carries.
func (s *Service) AttachUpload(ctx context.Context, p upload.Preview, up Uploads) (Attachment, error) {
	if up == nil {
		return Attachment{}, herr.New(ReasonInvalid, "feedback: no session upload to authorise")
	}
	st, err := up.Authorise(ctx, p)
	if err != nil {
		return Attachment{}, err
	}
	return attachment(p.Session, st), nil
}

// attachment is the Attachment naming st, the upload of id.
func attachment(id session.ID, st upload.State) Attachment {
	return Attachment{Session: id, Through: st.Through, Fingerprint: st.Fingerprint, Digest: st.Digest,
		Destination: st.Destination, Authorisation: st.Authorisation}
}

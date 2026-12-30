// Package upload is session.upload (DH-D-VIEW-9, C176;
// docs/harness/areas/session-views.md §6): a session leaves the machine only
// after the user confirmed exactly what is sent.
//
// Preview(through) fixes the upper bound and computes, from events 0..through
// passed through the redactor registry (the baseline always last), the records
// that would be sent: their count, bytes and first and last time, the rule
// set's Fingerprint and the Digest (SHA-256 over the records' canonical
// lines). Records pages exactly those records. Nothing is sent before
// Authorise, which recomputes the records, refuses when the fingerprint or the
// digest differs from the preview or a secret value in the records was released
// or withdrawn meanwhile, takes a permit of kind session-upload from the sharing
// gate and appends session-upload/authorised carrying both, with the references
// and places of the released values the records hold (architecture.md I-9). The
// uploader then sends the records (watermark, through] through the permit's
// exporter channel; each acknowledged batch appends session-upload/delivered,
// the new watermark.
//
// After a restart Resume reads the upload fold: an upload authorised and not
// ended resumes after its watermark only when the mounted redactors'
// fingerprint, the recomputed digest and the places of the released values
// still equal the authorised ones (recheck); otherwise it ends
// needs-reconfirmation and nothing more is sent. The off-switch, or the kind
// turned off, ends the permit: the upload ends cancelled and is never resumed
// (INV-M5-2).
package upload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the component's catalogue name.
const Name = "session.upload"

// FoldKey is the upload fold's key.
const FoldKey = "upload"

// The reasons of the package's errors.
const (
	ReasonInvalid  herr.Reason = "upload/invalid"
	ReasonRedactor herr.Reason = "upload/redactor"
	// ReasonChanged refuses an Authorise whose preview no longer matches the
	// records: the redactors or the redacted bytes changed.
	ReasonChanged herr.Reason = "upload/needs-reconfirmation"
	// ReasonBusy refuses an Authorise while an upload of the session runs, or
	// while another process holding the session has its consent only queued.
	ReasonBusy herr.Reason = "upload/busy"
	// ReasonNone: Cancel or Resume found no upload to act on.
	ReasonNone herr.Reason = "upload/none"
	// ReasonUnavailable: the sender has no permit (off, disabled, no endpoint).
	ReasonUnavailable herr.Reason = "upload/unavailable"
	// ReasonUnrecorded: an upload's end could not be appended; the upload
	// stays authorised in the log and the service retries the end first.
	ReasonUnrecorded herr.Reason = "upload/unrecorded"
)

// EndReason is why an upload ended.
type EndReason string

// The end reasons.
const (
	Completed           EndReason = "completed"
	Cancelled           EndReason = "cancelled"
	NeedsReconfirmation EndReason = "needs-reconfirmation"
	Unavailable         EndReason = "unavailable"
	Failed              EndReason = "failed"
)

// Record is one event as it is sent: its position, type and time (unix ms),
// and its payload after every redactor ran. Withheld is set, and Payload
// empty, when a redactor withheld the event.
type Record struct {
	Seq      event.Seq       `json:"seq"`
	Type     string          `json:"type"`
	Time     int64           `json:"time"`
	Payload  json.RawMessage `json:"payload,omitempty"`
	Withheld bool            `json:"withheld,omitempty"`
}

// Canonical is the record's one-line JSON encoding: the body that is sent, and
// the line Digest hashes.
func (r Record) Canonical() []byte {
	b, err := json.Marshal(r)
	if err != nil {
		// Payloads are checked JSON (from the log, or checked after each
		// redactor), so only a broken invariant gets here.
		panic("upload: record does not encode: " + err.Error())
	}
	return b
}

// Digest is "sha256:" and the hex SHA-256 over each record's Canonical line
// followed by a newline, in order. A receiver computes the same value from
// the bodies it got.
func Digest(records []Record) string {
	h := sha256.New()
	for _, r := range records {
		h.Write(r.Canonical())
		h.Write([]byte{'\n'})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// Preview is what the user confirms: the upper bound, the redactor rule set
// and the digest of the records it fixes, with what the confirmation shows.
type Preview struct {
	Session     session.ID `json:"session"`
	Through     event.Seq  `json:"through"`
	Fingerprint string     `json:"fingerprint"`
	Digest      string     `json:"digest"`
	Count       int        `json:"count"`
	Bytes       int        `json:"bytes"`
	First       time.Time  `json:"first"`
	Last        time.Time  `json:"last"`
	Destination string     `json:"destination,omitempty"`
	Identity    string     `json:"identity,omitempty"`
	// Masked counts, per redactor id, the records it changed or withheld.
	Masked map[string]int `json:"masked,omitempty"`
}

// Page selects records of a preview: Limit records from Offset; a Limit of 0
// is DefaultPage.
type Page struct {
	Offset, Limit int
}

// DefaultPage is the records a Page with no Limit returns.
const DefaultPage = 100

// Authorised is session-upload/authorised: the immutable consent boundary.
// Consent is the head the user saw when confirming (the session's Len).
type Authorised struct {
	Through     event.Seq `json:"through"`
	Consent     event.Seq `json:"consent"`
	Destination string    `json:"destination"`
	Fingerprint string    `json:"fingerprint"`
	Digest      string    `json:"digest"`
	Count       int       `json:"count"`
	// MaskedRefs are the sorted secret references of which a released value
	// stands in the raw records, and MaskedAt the hash of where (marks). MaskedAt
	// is always written; only an event of a host older than both fields has none,
	// and such an upload is never resumed.
	MaskedRefs []string `json:"masked_refs,omitempty"`
	MaskedAt   string   `json:"masked_at,omitempty"`
}

// Delivered is session-upload/delivered: every record through Through was
// acknowledged.
type Delivered struct {
	Through event.Seq `json:"through"`
}

// Ended is session-upload/ended; terminal.
type Ended struct {
	Reason EndReason `json:"reason"`
}

// The upload events: durable and log-only (session-views.md §6.2).
var (
	AuthorisedType = event.MustDefine(event.Default(), event.Spec[Authorised]{Name: "session-upload/authorised", Version: 1, Detached: true,
		Validate: func(a Authorised) error {
			if a.Fingerprint == "" || a.Digest == "" || a.Destination == "" {
				return errors.New("session-upload/authorised: a fingerprint, a digest and a destination are required")
			}
			return nil
		}})
	DeliveredType = event.MustDefine(event.Default(), event.Spec[Delivered]{Name: "session-upload/delivered", Version: 1, Detached: true})
	EndedType     = event.MustDefine(event.Default(), event.Spec[Ended]{Name: "session-upload/ended", Version: 1, Detached: true,
		Validate: func(e Ended) error {
			if !slices.Contains([]EndReason{Completed, Cancelled, NeedsReconfirmation, Unavailable, Failed}, e.Reason) {
				return errors.New("session-upload/ended: an unknown reason")
			}
			return nil
		}})
)

// Phase is where a session's latest upload stands.
type Phase string

// The phases of the upload fold.
const (
	PhaseNone       Phase = "none"
	PhaseAuthorised Phase = "authorised"
	PhaseDelivering Phase = "delivering"
	PhaseEnded      Phase = "ended"
)

// State is the upload fold's state: the session's latest upload.
type State struct {
	Phase       Phase     `json:"phase"`
	Through     event.Seq `json:"through"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	Digest      string    `json:"digest,omitempty"`
	Destination string    `json:"destination,omitempty"`
	// MaskedRefs and MaskedAt are the authorised event's.
	MaskedRefs []string `json:"masked_refs,omitempty"`
	MaskedAt   string   `json:"masked_at,omitempty"`
	// Authorisation is the seq of the session-upload/authorised event that
	// began this upload: it tells apart two authorisations of the same
	// preview.
	Authorisation event.Seq `json:"authorisation,omitempty"`
	// Next is the first seq not yet acknowledged: the watermark plus one.
	Next   event.Seq `json:"next"`
	Reason EndReason `json:"reason,omitempty"`
	// Cut is a fork's last inherited seq: the parent's upload events, at or
	// below it, are ignored. Forked says Cut is set.
	Cut    event.Seq `json:"cut,omitempty"`
	Forked bool      `json:"forked,omitempty"`
	// Unrecorded, set by Status and never persisted, is the end this service
	// reached but could not append: the log still reads active, and the end
	// is recorded before anything else is done for the session.
	Unrecorded EndReason `json:"-"`
}

// Active reports whether an upload was authorised and has not ended.
func (s State) Active() bool { return s.Phase == PhaseAuthorised || s.Phase == PhaseDelivering }

// Fold is the upload fold over session-upload/*.
func Fold() views.Definition[State] {
	return views.Definition[State]{
		// Version 2: the state names its authorisation event. Version 3: it has
		// MaskedRefs and MaskedAt.
		Key: FoldKey, Version: 3, Stored: true,
		Types: []string{AuthorisedType.Name(), DeliveredType.Name(), EndedType.Name()},
		Init: func(h session.Header) State {
			return State{Phase: PhaseNone, Cut: h.ForkThrough, Forked: h.ForkSource != ""}
		},
		Apply: func(s State, ev event.Event) (State, bool) {
			if s.Forked && ev.Seq() <= s.Cut {
				return s, false
			}
			switch ev.Type() {
			case AuthorisedType.Name():
				p, err := AuthorisedType.As(ev)
				if err != nil || s.Active() {
					return s, false
				}
				return State{Phase: PhaseAuthorised, Through: p.Through, Fingerprint: p.Fingerprint, Digest: p.Digest,
					Destination: p.Destination, MaskedRefs: p.MaskedRefs, MaskedAt: p.MaskedAt, Authorisation: ev.Seq(), Cut: s.Cut, Forked: s.Forked}, true
			case DeliveredType.Name():
				p, err := DeliveredType.As(ev)
				if err != nil || !s.Active() || p.Through > s.Through || p.Through+1 <= s.Next {
					return s, false
				}
				s.Phase, s.Next = PhaseDelivering, p.Through+1
				return s, true
			case EndedType.Name():
				p, err := EndedType.As(ev)
				if err != nil || !s.Active() {
					return s, false
				}
				s.Phase, s.Reason = PhaseEnded, p.Reason
				return s, true
			}
			return s, false
		},
	}
}

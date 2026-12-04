// Package composer is area C7's message composer (docs/harness/areas/ui-chat.md
// §6.1, DH-D-UICHAT-1, C77 ui.composer): a plain form that posts session.prompt
// and works without script, and the draft behind it. A Draft is kept per session
// and principal in the authoritative kv namespace draft of the home database
// (storage.db), so unsent text survives a reconnect, a reload and another tab.
//
// The request id a send carries is minted with the draft, not at the click: a
// double click or a retry after a cut sends the same id, which the conversation
// commands fold to the first receipt (agent/duplicate-message, C61), so the
// session shows one message (flow F3). Every save names the revision it read; a
// save over a newer revision is refused with the stored draft (StaleError, the
// 409 of architecture.md §5.3). Clear empties the draft once its send is
// admitted, naming the request id and revision that were sent: the row stays
// with a new request id at the next revision, so revisions never repeat and a
// tab still holding the sent draft is refused, not written into the next one.
// Text saved after the sent revision is kept, under a new request id. Uploads
// the send carried are released with it; uploads listed after it are kept.
package composer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
)

// Namespace is the kv namespace the drafts are kept in.
const Namespace = "draft"

// Attachment is a file uploaded through session.upload, listed on the draft by
// its reference; the bytes stay in the attachment store.
type Attachment struct {
	Ref  string `json:"ref"`
	Name string `json:"name,omitempty"`
	// Since is the draft revision that first listed the upload: a send read at
	// revision rev carried every upload with Since <= rev (Hook.Staged), which
	// Clear releases even when the draft was revised after it. 0 is unknown.
	Since uint64 `json:"since,omitempty"`
}

// Draft is the unsent message of one principal in one session.
type Draft struct {
	Session     session.ID   `json:"session"`
	Text        string       `json:"text,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	// RequestID is the id the send carries as its message id.
	RequestID string `json:"requestId"`
	// Rev counts the stored draft's writes; 1 is a draft just opened.
	Rev uint64 `json:"rev"`
}

// ErrStale matches a *StaleError with errors.Is.
var ErrStale = errors.New("composer: stale draft revision")

// StaleError is a save that named a revision other than the stored one. Draft
// is what is stored, for the 409 to carry back.
type StaleError struct{ Draft Draft }

func (e *StaleError) Error() string {
	return "composer: the draft was saved elsewhere since it was read"
}

func (e *StaleError) Is(target error) bool { return target == ErrStale }

// Store keeps the drafts. It is safe for concurrent use, and over storage.db
// across processes too: each change runs in one write transaction that first
// reads what other instances committed.
type Store struct {
	ns *kv.Namespace[Draft] // nil for a memory store

	mu  sync.Mutex
	mem map[string]Draft
}

// Open opens the store over the home database db: the namespace draft, created
// on first use.
func Open(ctx context.Context, db kv.DB) (*Store, error) {
	ns, err := kv.Open(ctx, db, kv.Spec[Draft]{Namespace: Namespace, Version: 1, Authority: kv.Authoritative})
	if err != nil {
		return nil, err
	}
	return &Store{ns: ns}, nil
}

// NewMemory is a store that keeps its drafts in memory only.
func NewMemory() *Store { return &Store{mem: map[string]Draft{}} }

// rowKey is the draft's row: principal kind, principal id and session, each
// path-escaped so no part can run into the next.
func rowKey(who access.Principal, id session.ID) string {
	return url.PathEscape(who.Kind) + "/" + url.PathEscape(who.ID) + "/" + url.PathEscape(string(id))
}

// op is what a change does with the row.
type op int

const (
	keep op = iota
	put
)

// change runs fn over the row of (who, id) in one transaction.
func (s *Store) change(ctx context.Context, who access.Principal, id session.ID, fn func(cur Draft, ok bool) (Draft, op, error)) error {
	key := rowKey(who, id)
	if s.ns == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		cur, ok := s.mem[key]
		next, o, err := fn(clone(cur), ok)
		if err != nil {
			return err
		}
		switch o {
		case put:
			s.mem[key] = clone(next)
		}
		return nil
	}
	return s.ns.Update(ctx, func(tx *kv.Txn[Draft]) error {
		cur, ok, err := tx.Get(key)
		if err != nil {
			return err
		}
		next, o, err := fn(clone(cur), ok)
		if err != nil {
			return err
		}
		switch o {
		case put:
			return tx.Put(key, next)
		}
		return nil
	})
}

func clone(d Draft) Draft {
	d.Attachments = slices.Clone(d.Attachments)
	return d
}

// Referenced reports whether any principal's draft in any session lists an
// attachment naming ref ("<kind>:<digest>", or the digest alone): an upload
// not yet sent is cited only here. It is a reference source of the retention
// collector (storage/retention, DH-D-STORAGE-9), so an aged upload on an
// unsent draft is kept. It reads what other instances committed first.
func (s *Store) Referenced(ctx context.Context, ref string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	names := func(d Draft) bool {
		return slices.ContainsFunc(d.Attachments, func(a Attachment) bool { return sameRef(a.Ref, ref) })
	}
	if s.ns == nil {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, d := range s.mem {
			if names(d) {
				return true, nil
			}
		}
		return false, nil
	}
	if err := s.ns.Fresh(ctx); err != nil {
		return false, err
	}
	for _, k := range s.ns.Keys() {
		d, ok, err := s.ns.Get(k)
		if err != nil {
			return true, err // an unreadable draft keeps what it may cite
		}
		if ok && names(d) {
			return true, nil
		}
	}
	return false, nil
}

// sameRef reports whether two references name one object: equal, or equal
// digests after an optional "<kind>:".
func sameRef(a, b string) bool {
	digest := func(s string) string {
		if _, d, ok := strings.Cut(s, ":"); ok {
			return d
		}
		return s
	}
	return a == b || (digest(a) != "" && digest(a) == digest(b))
}

// MintRequestID is a new random request id: 16 bytes, hex.
func MintRequestID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // crypto/rand.Read never fails
	return hex.EncodeToString(b)
}

// Get is the draft of who in session id: the stored one, or a new empty draft
// stored at Rev 1 with a freshly minted request id, so a reload keeps the id.
func (s *Store) Get(ctx context.Context, who access.Principal, id session.ID) (Draft, error) {
	var out Draft
	err := s.change(ctx, who, id, func(cur Draft, ok bool) (Draft, op, error) {
		if ok {
			out = cur
			return cur, keep, nil
		}
		out = Draft{Session: id, RequestID: MintRequestID(), Rev: 1}
		return out, put, nil
	})
	return out, err
}

// Save stores text as the draft's text if the stored revision is still ifRev,
// and answers the draft at its next revision. A save over another revision, or
// over a draft cleared (sent) since it was read, fails with a *StaleError
// holding what is stored now. A requestID other than "" must also be the stored
// draft's, so a save read from a sent draft never lands in the next one. The
// attachments named in detach (their chips taken out of the text) are no
// longer listed, in the same write.
func (s *Store) Save(ctx context.Context, who access.Principal, id session.ID, text string, ifRev uint64, requestID string, detach ...string) (Draft, error) {
	var out Draft
	err := s.change(ctx, who, id, func(cur Draft, ok bool) (Draft, op, error) {
		if !ok || cur.Rev != ifRev || (requestID != "" && cur.RequestID != requestID) {
			if !ok {
				cur = Draft{Session: id}
			}
			return cur, keep, &StaleError{Draft: cur}
		}
		cur.Text = text
		cur.Attachments = slices.DeleteFunc(cur.Attachments, func(a Attachment) bool { return slices.Contains(detach, a.Ref) })
		cur.Rev++
		out = cur
		return cur, put, nil
	})
	return out, err
}

// Attach lists a on the draft at its next revision; a reference already listed
// is not listed twice. It checks no revision: an upload adds to what is there.
// The attachment's Since is set to the revision that lists it.
func (s *Store) Attach(ctx context.Context, who access.Principal, id session.ID, a Attachment) (Draft, error) {
	return s.revise(ctx, who, id, 0, func(d *Draft) {
		if !slices.ContainsFunc(d.Attachments, func(x Attachment) bool { return x.Ref == a.Ref }) {
			a.Since = d.Rev + 1
			d.Attachments = append(d.Attachments, a)
		}
	})
}

// Detach removes the attachment ref from the draft if the stored revision is
// still ifRev.
func (s *Store) Detach(ctx context.Context, who access.Principal, id session.ID, ref string, ifRev uint64) (Draft, error) {
	return s.revise(ctx, who, id, ifRev, func(d *Draft) {
		d.Attachments = slices.DeleteFunc(d.Attachments, func(x Attachment) bool { return x.Ref == ref })
	})
}

// revise applies edit to the stored draft at its next revision; ifRev 0 skips
// the revision check, opening a missing draft first.
func (s *Store) revise(ctx context.Context, who access.Principal, id session.ID, ifRev uint64, edit func(*Draft)) (Draft, error) {
	var out Draft
	err := s.change(ctx, who, id, func(cur Draft, ok bool) (Draft, op, error) {
		switch {
		case ok && ifRev != 0 && cur.Rev != ifRev:
			return cur, keep, &StaleError{Draft: cur}
		case !ok && ifRev != 0:
			// Sent and cleared since it was read: the caller's text belongs to
			// a message already sent.
			return cur, keep, &StaleError{Draft: Draft{Session: id}}
		case !ok:
			cur = Draft{Session: id, RequestID: MintRequestID()}
		}
		edit(&cur)
		cur.Rev++
		out = cur
		return cur, put, nil
	})
	return out, err
}

// Clear empties the draft's text once the send carrying requestID at revision
// rev was admitted: the row is kept with a newly minted request id at the next
// revision, its attachments released with the text: the send at the draft's
// own revision carried them (session.prompt admits the attachment tokens in
// its text and the uploads this draft lists at that revision, Hook.Staged).
// When the stored draft carries requestID
// at a later revision (or rev is 0, unknown), it holds text saved after what
// was sent: that text is kept and only the request id is renewed, so it is
// sent as a message of its own. The uploads the send carried (listed at or
// before rev, Attachment.Since) are released all the same, so the next send
// does not carry them again; uploads listed after rev are kept. A draft with
// another request id (already renewed, or a newer draft) is left alone. Clear
// reports whether it emptied the draft's text.
func (s *Store) Clear(ctx context.Context, who access.Principal, id session.ID, requestID string, rev uint64) (bool, error) {
	var cleared bool
	err := s.change(ctx, who, id, func(cur Draft, ok bool) (Draft, op, error) {
		if !ok || cur.RequestID != requestID {
			return cur, keep, nil
		}
		switch {
		case rev != 0 && cur.Rev == rev:
			cleared = true
			cur.Text = ""
			cur.Attachments = nil
		case rev != 0:
			cur.Attachments = slices.DeleteFunc(cur.Attachments, func(a Attachment) bool { return a.Since != 0 && a.Since <= rev })
			if len(cur.Attachments) == 0 {
				cur.Attachments = nil
			}
		}
		cur.RequestID = MintRequestID()
		cur.Rev++
		return cur, put, nil
	})
	return cleared, err
}

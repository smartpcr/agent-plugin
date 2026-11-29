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
// 409 of architecture.md §5.3). Clear removes the draft, revision and all, once
// its send is admitted; the next Get mints a new request id.
package composer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"slices"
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
	drop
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
		case drop:
			delete(s.mem, key)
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
		case drop:
			return tx.Delete(key)
		}
		return nil
	})
}

func clone(d Draft) Draft {
	d.Attachments = slices.Clone(d.Attachments)
	return d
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
// holding what is stored now.
func (s *Store) Save(ctx context.Context, who access.Principal, id session.ID, text string, ifRev uint64) (Draft, error) {
	return s.revise(ctx, who, id, ifRev, func(d *Draft) { d.Text = text })
}

// Attach lists a on the draft at its next revision; a reference already listed
// is not listed twice. It checks no revision: an upload adds to what is there.
func (s *Store) Attach(ctx context.Context, who access.Principal, id session.ID, a Attachment) (Draft, error) {
	return s.revise(ctx, who, id, 0, func(d *Draft) {
		if !slices.ContainsFunc(d.Attachments, func(x Attachment) bool { return x.Ref == a.Ref }) {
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

// Clear removes the draft once the send carrying requestID was admitted, so the
// next Get mints a new request id. A draft with another request id (a newer
// draft, or none) is left alone; Clear reports whether it removed one.
func (s *Store) Clear(ctx context.Context, who access.Principal, id session.ID, requestID string) (bool, error) {
	var cleared bool
	err := s.change(ctx, who, id, func(cur Draft, ok bool) (Draft, op, error) {
		if !ok || cur.RequestID != requestID {
			return cur, keep, nil
		}
		cleared = true
		return cur, drop, nil
	})
	return cleared, err
}

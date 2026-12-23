// Package quarantine sets aside an image in a session's history that can no
// longer be read, so the session continues (DH-D-STORAGE-10, component C167).
//
// attachment/quarantined is a log-only event naming the image's reference and
// its failure class; its version-1 rewrite replaces every image of history
// carrying that reference with Placeholder, a fixed text naming the image, a
// prefix of its identifier and the class, so a request rebuilt from the log
// carries the text and never reads the object again. attachment/recovered
// records that the object was later read back whole and verified; the
// placeholders it follows stay, since a quarantined image is never restored
// automatically (storage.md §7).
//
// A Quarantiner serialises its work per session and reference, so concurrent
// readers that hit the same unreadable object append one event and get the
// same placeholder. A session is driven by one process at a time, so the
// lock is in memory.
package quarantine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Failure classes of an unreadable image.
const (
	// ClassNotFound is an object missing from the store.
	ClassNotFound = "not-found"
	// ClassCorrupt is an object whose bytes do not match its digest.
	ClassCorrupt = "corrupt"
	// ClassReadFailed is an object that could not be read twice in a row.
	ClassReadFailed = "read-failed"
)

// Quarantined is the attachment/quarantined payload. Name is the image's
// display name when the quarantine was recorded.
type Quarantined struct {
	Ref   string `json:"ref"`
	Class string `json:"class" dsh:"enum=not-found|corrupt|read-failed"`
	Name  string `json:"name,omitempty"`
}

// Recovered is the attachment/recovered payload: the reference read back
// whole and the class of the quarantine it follows.
type Recovered struct {
	Ref   string `json:"ref"`
	Class string `json:"class" dsh:"enum=not-found|corrupt|read-failed"`
}

func validRef(ref, class string) error {
	if _, ok := attachments.ParseRef(ref); !ok {
		return fmt.Errorf("%q is not a stored reference", ref)
	}
	switch class {
	case ClassNotFound, ClassCorrupt, ClassReadFailed:
		return nil
	}
	return fmt.Errorf("unknown failure class %q", class)
}

// QuarantinedType is attachment/quarantined, whose version-1 rewrite replaces
// the images carrying its reference with Placeholder.
var QuarantinedType = event.MustDefine(event.Default(), event.Spec[Quarantined]{Name: "attachment/quarantined", Version: 1, Ignorable: true,
	Validate: func(p Quarantined) error { return validRef(p.Ref, p.Class) },
	Rewrites: map[int]event.RewriteFunc{1: rewrite}})

// RecoveredType is attachment/recovered, log-only and without a rewrite.
var RecoveredType = event.MustDefine(event.Default(), event.Spec[Recovered]{Name: "attachment/recovered", Version: 1, Ignorable: true,
	Validate: func(p Recovered) error { return validRef(p.Ref, p.Class) }})

// Placeholder is the text a quarantined image becomes: a function of the
// payload alone, so every reader of the log renders the same bytes.
func Placeholder(p Quarantined) string {
	name := p.Name
	if name == "" {
		name = "image"
	}
	id := p.Ref
	if ref, ok := attachments.ParseRef(p.Ref); ok {
		id = string(ref.Kind) + ":" + ref.Digest[:12]
	}
	return fmt.Sprintf("[image unavailable: %s (%s), %s; the stored image could not be read and was set aside]", name, id, p.Class)
}

func rewrite(ev event.Event, h event.HistoryView, emit func(event.NodeRewrite) error) error {
	var p Quarantined
	if err := json.Unmarshal([]byte(ev.Raw()), &p); err != nil {
		return err
	}
	text := Placeholder(p)
	var out []event.NodeRewrite
	for n, err := range h.All() {
		if err != nil {
			return err
		}
		blocks, changed := replace(n.Message.Blocks(), p.Ref, text)
		if !changed {
			continue
		}
		m, err := restore(n.Message, blocks)
		if err != nil {
			return err
		}
		out = append(out, event.NodeRewrite{Seq: n.Seq, Message: m})
	}
	for _, r := range out {
		if err := emit(r); err != nil {
			return err
		}
	}
	return nil
}

// replace is blocks with every image carrying ref, as a block or a tool-result
// part, replaced by text.
func replace(blocks []vocab.Block, ref, text string) ([]vocab.Block, bool) {
	out := make([]vocab.Block, len(blocks))
	changed := false
	for k, b := range blocks {
		out[k] = b.Clone()
		switch {
		case b.Image != nil && b.Image.Ref == ref:
			out[k] = vocab.TextBlock(text)
			changed = true
		case b.ToolResult != nil:
			for j, part := range out[k].ToolResult.Parts {
				if part.Image != nil && part.Image.Ref == ref {
					out[k].ToolResult.Parts[j] = vocab.TextPart(text)
					changed = true
				}
			}
		}
	}
	return out, changed
}

func restore(m vocab.Message, blocks []vocab.Block) (vocab.Message, error) {
	var src *vocab.Source
	if s, ok := m.Source(); ok {
		src = &s
	}
	return vocab.RestoreMessage(m.ID(), m.Role(), src, blocks...)
}

// Class is the failure class of an error reading a stored object; ok is false
// for an error that is no reason to quarantine (cancellation, or a failure
// the store did not classify).
func Class(err error) (string, bool) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", false
	}
	switch r, _ := herr.ReasonOf(err); r {
	case blob.ReasonNotFound:
		return ClassNotFound, true
	case blob.ReasonCorrupt:
		return ClassCorrupt, true
	case blob.ReasonReadFailed:
		return ClassReadFailed, true
	}
	return "", false
}

// Log is the part of a live session a quarantine reads and appends to.
type Log interface {
	ID() session.ID
	History() surface.History
	Read(ctx context.Context, from session.Offset, limit int, opts ...session.ReadOption) ([]event.Event, error)
	Append(ctx context.Context, d event.Draft) (event.Receipt, error)
}

// Source reads a stored object by the reference string a message carries,
// verified against its digest; attachments.Store is one. When it also has
// DisplayName(blob.Ref) string, the name is recorded in the quarantine.
type Source interface {
	OpenRef(ctx context.Context, ref string) (io.ReadCloser, error)
}

type namer interface {
	DisplayName(ref blob.Ref) string
}

// ErrNotOnHistory is a quarantine of a reference that no image of the
// session's history carries and that the session never quarantined.
var ErrNotOnHistory = errors.New("quarantine: no image of the session's history carries the reference")

// ErrNotQuarantined is a recovery of a reference whose latest quarantine
// record is not an open attachment/quarantined.
var ErrNotQuarantined = errors.New("quarantine: the reference is not quarantined in the session")

// Resolved is what a reader of one image gets: the verified bytes, or, when
// the image is set aside, the placeholder and the quarantine event's seq.
type Resolved struct {
	Data        []byte
	Quarantined bool
	Placeholder string
	Seq         event.Seq
}

// Quarantiner records quarantines and recoveries for the images of the
// sessions its callers drive.
type Quarantiner struct {
	src   Source
	mu    sync.Mutex
	locks map[string]*keyLock
}

type keyLock struct {
	mu   sync.Mutex
	refs int
}

// New is a Quarantiner reading objects from src.
func New(src Source) *Quarantiner {
	return &Quarantiner{src: src, locks: map[string]*keyLock{}}
}

// lock serialises the work on one reference of one session.
func (q *Quarantiner) lock(id session.ID, ref string) (unlock func()) {
	key := string(id) + "\x00" + ref
	q.mu.Lock()
	l := q.locks[key]
	if l == nil {
		l = &keyLock{}
		q.locks[key] = l
	}
	l.refs++
	q.mu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		q.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(q.locks, key)
		}
		q.mu.Unlock()
	}
}

// read is the whole object ref names, verified against its digest.
func (q *Quarantiner) read(ctx context.Context, ref string) ([]byte, error) {
	rc, err := q.src.OpenRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	return io.ReadAll(rc)
}

// Resolve reads the image ref of log's history. When the object is
// unreadable for a reason Class names, the image is quarantined (Quarantine)
// and the result is its placeholder; a cancelled read quarantines nothing.
func (q *Quarantiner) Resolve(ctx context.Context, log Log, ref string) (Resolved, error) {
	data, err := q.read(ctx, ref)
	if err == nil {
		return Resolved{Data: data}, nil
	}
	if cerr := ctx.Err(); cerr != nil {
		return Resolved{}, cerr
	}
	class, ok := Class(err)
	if !ok {
		return Resolved{}, err
	}
	return q.Quarantine(ctx, log, ref, class)
}

// Quarantine sets the image ref of log's history aside for class: it appends
// one attachment/quarantined, whose rewrite puts the placeholder in place of
// every image carrying ref. A not-found or corrupt object is quarantined at
// once; a read-failed one only after one more read fails, and when that read
// succeeds its bytes are returned and nothing is appended. When another
// caller has already quarantined ref, so that no image of history carries it,
// the result is that quarantine and nothing is appended. Cancellation before
// the append quarantines nothing.
func (q *Quarantiner) Quarantine(ctx context.Context, log Log, ref, class string) (Resolved, error) {
	if err := validRef(ref, class); err != nil {
		return Resolved{}, fmt.Errorf("quarantine: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Resolved{}, err
	}
	unlock := q.lock(log.ID(), ref)
	defer unlock()
	mediaType, onHistory, err := carrying(log.History(), ref)
	if err != nil {
		return Resolved{}, err
	}
	if !onHistory {
		last, ok, err := latest(ctx, log, ref)
		switch {
		case err != nil:
			return Resolved{}, err
		case !ok || last.recovered:
			return Resolved{}, fmt.Errorf("%w: %s in session %s", ErrNotOnHistory, ref, log.ID())
		}
		return Resolved{Quarantined: true, Placeholder: Placeholder(last.Quarantined), Seq: last.seq}, nil
	}
	if class == ClassReadFailed {
		data, err := q.read(ctx, ref)
		if err == nil {
			return Resolved{Data: data}, nil
		}
		if cerr := ctx.Err(); cerr != nil {
			return Resolved{}, cerr
		}
		c, ok := Class(err)
		if !ok {
			return Resolved{}, err
		}
		class = c
	}
	p := Quarantined{Ref: ref, Class: class, Name: q.name(ref)}
	if p.Name == "" {
		p.Name = mediaType
	}
	d, err := QuarantinedType.Draft(p)
	if err != nil {
		return Resolved{}, err
	}
	if err := ctx.Err(); err != nil {
		return Resolved{}, err
	}
	r, err := log.Append(ctx, d)
	if err != nil {
		return Resolved{}, err
	}
	return Resolved{Quarantined: true, Placeholder: Placeholder(p), Seq: r.Seq}, nil
}

// Recover appends attachment/recovered for ref when its latest record in log
// is a quarantine and the object now reads back whole and verified. The
// placeholders stay in history.
func (q *Quarantiner) Recover(ctx context.Context, log Log, ref string) (event.Seq, error) {
	unlock := q.lock(log.ID(), ref)
	defer unlock()
	last, ok, err := latest(ctx, log, ref)
	if err != nil {
		return 0, err
	}
	if !ok || last.recovered {
		return 0, fmt.Errorf("%w: %s in session %s", ErrNotQuarantined, ref, log.ID())
	}
	if _, err := q.read(ctx, ref); err != nil {
		return 0, fmt.Errorf("quarantine: recover %s: %w", ref, err)
	}
	d, err := RecoveredType.Draft(Recovered{Ref: ref, Class: last.Class})
	if err != nil {
		return 0, err
	}
	r, err := log.Append(ctx, d)
	if err != nil {
		return 0, err
	}
	return r.Seq, nil
}

func (q *Quarantiner) name(ref string) string {
	n, ok := q.src.(namer)
	if !ok {
		return ""
	}
	r, ok := attachments.ParseRef(ref)
	if !ok {
		return ""
	}
	return n.DisplayName(r)
}

// Sweep resolves every image of log's history (Resolve) and returns how many
// it quarantined: the repair of a request a provider could not be sent
// because one of its images is unreadable. The next request rebuilt from the
// history carries each quarantined image's placeholder.
func (q *Quarantiner) Sweep(ctx context.Context, log Log) (int, error) {
	var refs []string
	h := log.History()
	for i := range h.Len() {
		m, err := h.At(i).Message()
		if err != nil {
			return 0, err
		}
		for _, b := range m.Blocks() {
			if b.Image != nil {
				refs = append(refs, b.Image.Ref)
			}
			if b.ToolResult != nil {
				for _, p := range b.ToolResult.Parts {
					if p.Image != nil {
						refs = append(refs, p.Image.Ref)
					}
				}
			}
		}
	}
	n := 0
	for _, ref := range slices.Compact(slices.Sorted(slices.Values(refs))) {
		r, err := q.Resolve(ctx, log, ref)
		if err != nil {
			return n, err
		}
		if r.Quarantined {
			n++
		}
	}
	return n, nil
}

// carrying reports whether an image of h carries ref, with its media type.
func carrying(h surface.History, ref string) (string, bool, error) {
	for i := range h.Len() {
		m, err := h.At(i).Message()
		if err != nil {
			return "", false, err
		}
		for _, b := range m.Blocks() {
			if b.Image != nil && b.Image.Ref == ref {
				return b.Image.MediaType, true, nil
			}
			if b.ToolResult != nil {
				for _, p := range b.ToolResult.Parts {
					if p.Image != nil && p.Image.Ref == ref {
						return p.Image.MediaType, true, nil
					}
				}
			}
		}
	}
	return "", false, nil
}

// record is the latest quarantine record of one reference in a log.
type record struct {
	Quarantined
	seq       event.Seq
	recovered bool
}

const readBatch = 256

// latest is the last attachment/quarantined or attachment/recovered of ref in
// log; ok is false when there is none.
func latest(ctx context.Context, log Log, ref string) (record, bool, error) {
	var last record
	found := false
	for from := event.Seq(0); ; {
		evs, err := log.Read(ctx, from, readBatch)
		if err != nil {
			return record{}, false, err
		}
		for _, e := range evs {
			switch e.Type() {
			case QuarantinedType.Name():
				p, err := QuarantinedType.As(e)
				if err != nil {
					return record{}, false, err
				}
				if p.Ref == ref {
					last, found = record{Quarantined: p, seq: e.Seq()}, true
				}
			case RecoveredType.Name():
				p, err := RecoveredType.As(e)
				if err != nil {
					return record{}, false, err
				}
				if p.Ref == ref {
					last, found = record{Quarantined: Quarantined{Ref: p.Ref, Class: p.Class}, seq: e.Seq(), recovered: true}, true
				}
			}
		}
		if len(evs) < readBatch {
			return last, found, nil
		}
		from = evs[len(evs)-1].Seq() + 1
	}
}

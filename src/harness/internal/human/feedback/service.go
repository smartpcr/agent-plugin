package feedback

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the component's catalogue name.
const Name = "human.feedback"

// Key is the feedback service (ctx.messageFeedback and ctx.sessionFeedback).
var Key = cordis.NewServiceKey[*Service](Name)

// Component is human.feedback: it registers the feedback fold in the process's
// fold registry (views.Key) and provides the *Service under Key. It opens no
// connection and starts nothing.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	s, err := New(reg, sessions, cfg)
	if err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(views.Key.Name(), session.Key.Name()))

// CatalogItem is human.feedback's catalogue item.
func CatalogItem() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}

// Service records, withdraws, rates and lists a session's feedback. Every
// write is one session.Service.RecordLogOnly call (DH-ADR-HUMAN-13): applied
// through this process's live session, by a maintenance append to a session
// nobody holds, or queued for the process that holds it.
type Service struct {
	cfg      Config
	reg      *views.Registry
	sessions session.Service
	h        views.Handle[Items]
	mu       sync.Mutex // serializes read-check-record, so versions are not raced
}

// New registers the feedback fold in reg and returns the service writing
// through sessions.
func New(reg *views.Registry, sessions session.Service, cfg Config) (*Service, error) {
	if reg == nil || sessions == nil {
		return nil, herr.New(ReasonInvalid, "feedback: the service needs the view registry and the session service")
	}
	h, err := views.Register(reg, Fold())
	if err != nil {
		return nil, err
	}
	return &Service{cfg: cfg.withDefaults(), reg: reg, sessions: sessions, h: h}, nil
}

// Limits is the service's configuration with its defaults: the bounds a form
// carries as field attributes.
func (s *Service) Limits() Config { return s.cfg }

// Outcome is how a change reached the session's log.
type Outcome string

// The outcomes.
const (
	// Applied: the change is in the log and its item is in Result.Item.
	Applied Outcome = "applied"
	// Pending: another process holds the session; the change is filed in its
	// request table, under Result.Request, for that holder to apply.
	Pending Outcome = "pending"
	// Refused: the change was not taken; the call also returns an error:
	// ReasonRefused when the holder settled the filed change without applying
	// it, ReasonFull when the session held MaxEventsPerSession feedback events
	// where it was applied, ReasonStale when another change of its item came
	// first. Expired: the holder let it expire (ReasonRefused).
	Refused Outcome = "refused"
	Expired Outcome = "expired"
)

// Result is what a change did. Item is the item as the log now holds it when
// Applied; otherwise it carries only ID and Kind.
type Result struct {
	Outcome Outcome
	Item    Item
	// Version is the version the change makes.
	Version int
	// Request is the request id the change was filed under; Settle follows a
	// pending change by it.
	Request string

	draft event.Draft
	max   int // the bound the draft carries
}

// Remark is a remark to record (ID empty, Version 0) or edit (ID and the
// Version the caller last saw).
type Remark struct {
	ID       string
	Category string // "" is general
	Text     string
	Ref      event.Seq // an optional cited event
	Version  int
}

// Rate is a rating of the message at Seq; an empty Rating removes it. Version
// is the version of the rating the caller last saw, 0 for none.
type Rate struct {
	Seq     event.Seq
	Rating  Rating
	Note    string
	Version int
}

// List returns the session's items in the order they were first recorded. The
// items are copies: changing them changes nothing stored.
func (s *Service) List(ctx context.Context, id session.ID) ([]Item, error) {
	st, err := s.read(ctx, id)
	if err != nil {
		return nil, err
	}
	out := make([]Item, len(st.Items))
	for i, it := range st.Items {
		out[i] = it.clone()
	}
	return out, nil
}

// Record records a remark, or edits one.
func (s *Service) Record(ctx context.Context, id session.ID, by By, r Remark) (Result, error) {
	if r.Category == "" {
		r.Category = "general"
	}
	if r.Text == "" || len(r.Text) > s.cfg.MaxTextBytes {
		return Result{}, herr.Newf(ReasonInvalid, "feedback: the text must be 1 to %d bytes", s.cfg.MaxTextBytes)
	}
	return s.change(ctx, id, KindRemark, func(st Items) (string, int, event.Draft, error) {
		item := r.ID
		if item == "" {
			if r.Version != 0 {
				return "", 0, event.Draft{}, herr.New(ReasonInvalid, "feedback: a new remark has no version")
			}
			// Independent of the fold: two remarks queued before either is
			// applied must not share an id.
			var b [8]byte
			_, _ = rand.Read(b[:])
			item = "remark-" + hex.EncodeToString(b[:])
		} else if err := current(st, item, KindRemark, r.Version); err != nil {
			return "", 0, event.Draft{}, err
		}
		d, err := RecordType.Draft(Recorded{ID: item, Category: r.Category, Text: r.Text, Ref: r.Ref, Version: r.Version + 1, By: by, Max: s.cfg.MaxEventsPerSession})
		return item, r.Version + 1, d, err
	})
}

// Withdraw withdraws remark item at the version the caller last saw.
func (s *Service) Withdraw(ctx context.Context, id session.ID, by By, item string, version int) (Result, error) {
	return s.change(ctx, id, KindRemark, func(st Items) (string, int, event.Draft, error) {
		if err := current(st, item, KindRemark, version); err != nil {
			return "", 0, event.Draft{}, err
		}
		d, err := WithdrawnType.Draft(Withdrawn{ID: item, Version: version + 1, By: by, Max: s.cfg.MaxEventsPerSession})
		return item, version + 1, d, err
	})
}

// RateMessage puts or removes the rating of one message.
func (s *Service) RateMessage(ctx context.Context, id session.ID, by By, r Rate) (Result, error) {
	if len(r.Note) > s.cfg.MaxNoteBytes {
		return Result{}, herr.Newf(ReasonInvalid, "feedback: the note is over %d bytes", s.cfg.MaxNoteBytes)
	}
	item := "rating-" + strconv.FormatInt(int64(r.Seq), 10)
	return s.change(ctx, id, KindRating, func(st Items) (string, int, event.Draft, error) {
		cur, i := st.find(item)
		if i >= 0 && cur.Current.Version != r.Version || i < 0 && r.Version != 0 {
			return "", 0, event.Draft{}, herr.Newf(ReasonStale, "feedback: %s is at version %d, not %d", item, cur.Current.Version, r.Version)
		}
		if r.Rating == "" {
			if i < 0 || cur.State() == StateWithdrawn {
				return "", 0, event.Draft{}, herr.Newf(ReasonUnknown, "feedback: message %d has no rating", r.Seq)
			}
			d, err := MessageDeleteType.Draft(MessageDelete{ID: item, Seq: r.Seq, Version: r.Version + 1, By: by, Max: s.cfg.MaxEventsPerSession})
			return item, r.Version + 1, d, err
		}
		d, err := MessagePutType.Draft(MessagePut{ID: item, Seq: r.Seq, Rating: r.Rating, Note: r.Note, Version: r.Version + 1, By: by, Max: s.cfg.MaxEventsPerSession})
		return item, r.Version + 1, d, err
	})
}

// current checks that item is a live item of kind at version.
func current(st Items, item string, kind Kind, version int) error {
	it, i := st.find(item)
	switch {
	case i < 0 || it.Kind != kind:
		return herr.Newf(ReasonUnknown, "feedback: no %s %q", kind, item)
	case it.State() == StateWithdrawn:
		return herr.Newf(ReasonWithdrawn, "feedback: %s was withdrawn", item)
	case it.Current.Version != version:
		return herr.Newf(ReasonStale, "feedback: %s is at version %d, not %d", item, it.Current.Version, version)
	}
	return nil
}

// change records the draft next makes from the current state as one log-only
// change. An applied change is acknowledged from the fold once flushed; the
// fold drops a change whose version is no longer the next one (one queued
// behind another edit), reported stale, or that would pass the session's bound,
// reported full; both are Refused.
func (s *Service) change(ctx context.Context, id session.ID, kind Kind, next func(Items) (string, int, event.Draft, error)) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.read(ctx, id)
	if err != nil {
		return Result{}, err
	}
	if st.Events >= s.cfg.MaxEventsPerSession {
		return Result{}, herr.Newf(ReasonFull, "feedback: the session holds %d feedback events, the most allowed", st.Events)
	}
	item, version, d, err := next(st)
	if err != nil {
		if herr.Kind(err) == "" {
			err = herr.Newf(ReasonInvalid, "feedback: %v", err)
		}
		return Result{}, err
	}
	return s.submit(ctx, id, Result{Item: Item{ID: item, Kind: kind}, Version: version, draft: d, max: s.cfg.MaxEventsPerSession})
}

// Settle reports what became of a pending change: it submits the change again
// under its request id, which files nothing new; the holder that applied,
// refused or let it expire decides the outcome, and a session its holder left
// applies it now.
func (s *Service) Settle(ctx context.Context, id session.ID, res Result) (Result, error) {
	if res.Outcome != Pending {
		return res, nil
	}
	if res.Request == "" || len(res.draft.Raw()) == 0 {
		return res, herr.New(ReasonInvalid, "feedback: the result was not returned by this service")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.submit(ctx, id, res)
}

// submit records res's draft under res.Request (a new id when empty) and
// reports res with its outcome.
func (s *Service) submit(ctx context.Context, id session.ID, res Result) (Result, error) {
	out, err := s.sessions.RecordLogOnly(ctx, id, []event.Draft{res.draft}, session.LogOnlyOptions{Request: res.Request})
	if out.Request != "" {
		res.Request = out.Request
	}
	res.Outcome = ""
	switch out.Route {
	case session.LogOnlyQueued:
		res.Outcome = Pending
	case session.LogOnlyRefused, session.LogOnlyExpired:
		res.Outcome = Refused
		if out.Route == session.LogOnlyExpired {
			res.Outcome = Expired
		}
		if errors.Is(err, session.ErrOverBudget) {
			return res, herr.Wrap(ReasonFull, err, "feedback: the session held MaxEventsPerSession feedback events where "+res.Item.ID+" was applied")
		}
		return res, herr.Wrap(ReasonRefused, err, "feedback: the session's holder did not apply "+res.Item.ID)
	}
	// A direct append (no request table) refused at the session's bound
	// carries no route; the core may count stale events the fold dropped.
	if res.Outcome == "" && errors.Is(err, session.ErrOverBudget) {
		res.Outcome = Refused
		return res, herr.Wrap(ReasonFull, err, "feedback: the session held MaxEventsPerSession feedback events where "+res.Item.ID+" was applied")
	}
	if err != nil || res.Outcome == Pending {
		return res, err
	}
	if sess, ok := s.sessions.Get(id); ok {
		if _, err := sess.Flush(ctx); err != nil {
			return res, err
		}
	}
	res.Outcome = Applied
	st, err := s.read(ctx, id)
	if err != nil {
		return res, err
	}
	if len(out.Receipts) != 1 {
		return res, herr.Newf(ReasonInvalid, "feedback: %d receipts for one change", len(out.Receipts))
	}
	// The change is in the item's history at its receipt, also once later
	// changes of the item followed it; otherwise the fold dropped it.
	seq := out.Receipts[0].Seq
	it, _ := st.find(res.Item.ID)
	if slices.ContainsFunc(it.Versions, func(v Version) bool { return v.Seq == seq }) {
		res.Item = it.clone()
		return res, nil
	}
	res.Outcome = Refused
	if n := st.before(seq); res.max > 0 && n >= res.max {
		return res, herr.Newf(ReasonFull, "feedback: the session held %d feedback events, the most allowed, when %s was applied", n, res.Item.ID)
	}
	return res, herr.Newf(ReasonStale, "feedback: %s changed before this change was applied", res.Item.ID)
}

// read folds session id: through this process's live session, or a read-only
// view of the stored log when another process, or nobody, holds it.
func (s *Service) read(ctx context.Context, id session.ID) (Items, error) {
	var r session.ReadSession
	if sess, ok := s.sessions.Get(id); ok {
		r = sess
	} else {
		rd, done, err := s.sessions.OpenRead(ctx, id)
		if err != nil {
			return Items{}, err
		}
		defer done()
		r = rd
	}
	snap, err := s.reg.Read(ctx, r, FoldKey)
	if err != nil {
		return Items{}, err
	}
	return s.h.Get(snap)
}

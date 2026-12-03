package feedback

import (
	"context"
	"reflect"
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
	s, err := New(reg, cfg)
	if err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(views.Key.Name()))

// CatalogItem is human.feedback's catalogue item.
func CatalogItem() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}

// Service records, withdraws, rates and lists a session's feedback.
type Service struct {
	cfg Config
	reg *views.Registry
	h   views.Handle[Items]
	mu  sync.Mutex // serializes read-check-append, so versions are not raced
}

// New registers the feedback fold in reg and returns the service.
func New(reg *views.Registry, cfg Config) (*Service, error) {
	if reg == nil {
		return nil, herr.New(ReasonInvalid, "feedback: the service needs the view registry")
	}
	h, err := views.Register(reg, Fold())
	if err != nil {
		return nil, err
	}
	return &Service{cfg: cfg.withDefaults(), reg: reg, h: h}, nil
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

// List returns the session's items in the order they were first recorded.
func (s *Service) List(ctx context.Context, sess session.Session) ([]Item, error) {
	st, err := s.read(ctx, sess)
	return st.Items, err
}

// Record records a remark, or edits one, and returns it once its event is
// flushed.
func (s *Service) Record(ctx context.Context, sess session.Session, by By, r Remark) (Item, error) {
	if r.Category == "" {
		r.Category = "general"
	}
	if r.Text == "" || len(r.Text) > s.cfg.MaxTextBytes {
		return Item{}, herr.Newf(ReasonInvalid, "feedback: the text must be 1 to %d bytes", s.cfg.MaxTextBytes)
	}
	return s.change(ctx, sess, func(st Items) (string, event.Draft, error) {
		id := r.ID
		if id == "" {
			if r.Version != 0 {
				return "", event.Draft{}, herr.New(ReasonInvalid, "feedback: a new remark has no version")
			}
			id = "remark-" + strconv.Itoa(len(st.Items)+1)
			for _, i := st.find(id); i >= 0; _, i = st.find(id) {
				id += "x"
			}
		} else if err := current(st, id, KindRemark, r.Version); err != nil {
			return "", event.Draft{}, err
		}
		d, err := RecordType.Draft(Recorded{ID: id, Category: r.Category, Text: r.Text, Ref: r.Ref, Version: r.Version + 1, By: by})
		return id, d, err
	})
}

// Withdraw withdraws remark id at the version the caller last saw.
func (s *Service) Withdraw(ctx context.Context, sess session.Session, by By, id string, version int) (Item, error) {
	return s.change(ctx, sess, func(st Items) (string, event.Draft, error) {
		if err := current(st, id, KindRemark, version); err != nil {
			return "", event.Draft{}, err
		}
		d, err := WithdrawnType.Draft(Withdrawn{ID: id, Version: version + 1, By: by})
		return id, d, err
	})
}

// RateMessage puts or removes the rating of one message.
func (s *Service) RateMessage(ctx context.Context, sess session.Session, by By, r Rate) (Item, error) {
	if len(r.Note) > s.cfg.MaxNoteBytes {
		return Item{}, herr.Newf(ReasonInvalid, "feedback: the note is over %d bytes", s.cfg.MaxNoteBytes)
	}
	id := "rating-" + strconv.FormatInt(int64(r.Seq), 10)
	return s.change(ctx, sess, func(st Items) (string, event.Draft, error) {
		cur, i := st.find(id)
		if i >= 0 && cur.Current.Version != r.Version || i < 0 && r.Version != 0 {
			return "", event.Draft{}, herr.Newf(ReasonStale, "feedback: %s is at version %d, not %d", id, cur.Current.Version, r.Version)
		}
		if r.Rating == "" {
			if i < 0 || cur.State() == StateWithdrawn {
				return "", event.Draft{}, herr.Newf(ReasonUnknown, "feedback: message %d has no rating", r.Seq)
			}
			d, err := MessageDeleteType.Draft(MessageDelete{ID: id, Seq: r.Seq, Version: r.Version + 1, By: by})
			return id, d, err
		}
		d, err := MessagePutType.Draft(MessagePut{ID: id, Seq: r.Seq, Rating: r.Rating, Note: r.Note, Version: r.Version + 1, By: by})
		return id, d, err
	})
}

// current checks that id is a live item of kind at version.
func current(st Items, id string, kind Kind, version int) error {
	it, i := st.find(id)
	switch {
	case i < 0 || it.Kind != kind:
		return herr.Newf(ReasonUnknown, "feedback: no %s %q", kind, id)
	case it.State() == StateWithdrawn:
		return herr.Newf(ReasonWithdrawn, "feedback: %s was withdrawn", id)
	case it.Current.Version != version:
		return herr.Newf(ReasonStale, "feedback: %s is at version %d, not %d", id, it.Current.Version, version)
	}
	return nil
}

// change appends the draft next makes from the current state, flushes it and
// returns the item from the fold: the acknowledgement follows the flush.
func (s *Service) change(ctx context.Context, sess session.Session, next func(Items) (string, event.Draft, error)) (Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.read(ctx, sess)
	if err != nil {
		return Item{}, err
	}
	if st.Events >= s.cfg.MaxEventsPerSession {
		return Item{}, herr.Newf(ReasonFull, "feedback: the session holds %d feedback events, the most allowed", st.Events)
	}
	id, d, err := next(st)
	if err != nil {
		if herr.Kind(err) == "" {
			err = herr.Newf(ReasonInvalid, "feedback: %v", err)
		}
		return Item{}, err
	}
	if _, err := sess.Append(ctx, d); err != nil {
		return Item{}, err
	}
	if _, err := sess.Flush(ctx); err != nil {
		return Item{}, err
	}
	if st, err = s.read(ctx, sess); err != nil {
		return Item{}, err
	}
	it, _ := st.find(id)
	return it, nil
}

func (s *Service) read(ctx context.Context, sess session.Session) (Items, error) {
	snap, err := s.reg.Read(ctx, sess, FoldKey)
	if err != nil {
		return Items{}, err
	}
	return s.h.Get(snap)
}

package bind

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Rows are the fold rows stored of one session: its last known state, read
// without its log.
type Rows struct {
	header session.Header
	cps    []store.Checkpoint
	head   event.Seq
}

// StateOf is d's last known state in r, the zero state when r has no usable row.
func StateOf[S any](r Rows, d views.Definition[S]) S {
	s, _ := views.StoredState(d, r.header, r.cps, r.head)
	return s
}

// Rows reads the fold rows stored of id. A session the store does not have, or
// lost since it was listed, has none and no error.
func (s *Service) Rows(ctx context.Context, id session.ID) (Rows, error) {
	st, ok := session.StoreKey.Lookup(s.ctx)
	if !ok {
		return Rows{}, nil
	}
	rows, err := readRows(ctx, st, string(id))
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDeleted) {
		return Rows{}, nil
	}
	return rows, err
}

func readRows(ctx context.Context, st store.Store, id string) (Rows, error) {
	r, err := st.OpenRead(ctx, id)
	if err != nil {
		return Rows{}, err
	}
	defer func() { _ = r.Close(ctx) }()
	cps, err := r.Checkpoints(ctx)
	if err != nil {
		return Rows{}, err
	}
	// The head is read after the rows, so that no row is past it.
	sum, err := st.Stat(ctx, id)
	return Rows{header: r.Header(), cps: cps, head: sum.NextSeq}, err
}

// Known is ChangeRequests' items as last known: of a session that is not live
// it takes the stored row and never the log, so that a list can ask for each of
// its sessions. rows are id's own, unused while id is live.
func (s *Service) Known(ctx context.Context, id session.ID, rows Rows) ([]Item, error) {
	children, err := s.family.children(ctx, s, id)
	if err != nil {
		return nil, err
	}
	return s.items(id, children, func(from session.ID) (Bindings, error) {
		if _, live := s.sessions.Get(from); live {
			return s.bindings(ctx, from)
		}
		if from == id {
			return StateOf(rows, Fold()), nil
		}
		of, err := s.Rows(ctx, from)
		return StateOf(of, Fold()), err
	})
}

// familyFor is how long one read of who created which session serves Known,
// which a session list asks once per row.
const familyFor = time.Second

// family is the last read of the sessions each stored session created.
type family struct {
	mu sync.Mutex
	at time.Time
	of map[session.ID][]session.ID
}

// children is Service.children over that read; a live child is always in it.
func (f *family) children(ctx context.Context, s *Service, id session.ID) ([]session.ID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.of == nil || time.Since(f.at) > familyFor {
		of := map[session.ID][]session.ID{}
		if err := s.stored(ctx, store.Query{}, func(h session.Header) {
			if h.Creator != "" {
				of[session.ID(h.Creator)] = append(of[session.ID(h.Creator)], session.ID(h.ID))
			}
		}); err != nil {
			return nil, err
		}
		f.of, f.at = of, time.Now()
	}
	return s.withLive(id, f.of[id]), nil
}

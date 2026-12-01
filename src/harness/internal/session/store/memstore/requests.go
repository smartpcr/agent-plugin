package memstore

import (
	"context"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
)

var _ store.Requests = (*Store)(nil)

// request is the row id of ss; nil when none. s.mu held.
func (ss *session) request(id string) *store.Request {
	for _, r := range ss.requests {
		if r.ID == id {
			return r
		}
	}
	return nil
}

func cloneRequest(r store.Request) store.Request {
	r.Records = slices.Clone(r.Records)
	for i := range r.Records {
		r.Records[i] = r.Records[i].Clone()
	}
	return r
}

// FileRequest implements store.Requests.
func (s *Store) FileRequest(ctx context.Context, r store.Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.ID == "" || len(r.Records) == 0 {
		return store.Errorf(store.CodeInvalidBatch, "a request needs an id and at least one record")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ss, err := s.live(r.Session)
	if err != nil {
		return err
	}
	for _, o := range s.sessions {
		if o.request(r.ID) != nil {
			return store.Errorf(store.CodeExists, "request %q was already filed", r.ID)
		}
	}
	if r.IfHeld && ss.holder == nil {
		return store.Errorf(store.CodeNotHeld, "session %q is not held", r.Session)
	}
	r = cloneRequest(r)
	r.State, r.Seq, r.Error, r.IfHeld = store.RequestPending, 0, "", false
	if r.CreatedAt.IsZero() {
		r.CreatedAt = s.now()
	}
	ss.requests = append(ss.requests, &r)
	return nil
}

// Requests implements store.Requests.
func (s *Store) Requests(ctx context.Context, session string, state store.RequestState) ([]store.Request, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ss, err := s.live(session)
	if err != nil {
		return nil, err
	}
	var out []store.Request
	for _, r := range ss.requests {
		if state == "" || r.State == state {
			out = append(out, cloneRequest(*r))
		}
	}
	return out, nil
}

// Request implements store.Requests.
func (s *Store) Request(ctx context.Context, id string) (store.Request, error) {
	if err := ctx.Err(); err != nil {
		return store.Request{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ss := range s.sessions {
		if r := ss.request(id); r != nil && !ss.deleted {
			return cloneRequest(*r), nil
		}
	}
	return store.Request{}, store.Errorf(store.CodeNotFound, "request %q", id)
}

// SettleRequest implements store.Requests.
func (s *Store) SettleRequest(ctx context.Context, id string, state store.RequestState, reason string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if state != store.RequestRefused && state != store.RequestExpired {
		return store.Errorf(store.CodeInvalidBatch, "request %q can only be settled refused or expired, not %q", id, state)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ss := range s.sessions {
		if r := ss.request(id); r != nil {
			if r.State != store.RequestPending {
				return store.Errorf(store.CodeRequestSettled, "request %q is %s", id, r.State)
			}
			r.State, r.Error, r.SettledAt = state, reason, s.now()
			return nil
		}
	}
	return store.Errorf(store.CodeNotFound, "request %q", id)
}

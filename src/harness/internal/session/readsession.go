package session

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// readSession is a ReadSession over folds that do not change: an OpenRead, whose
// in-memory closers are served past the stored end, or the frozen view a Folder
// receives.
type readSession struct {
	id      ID
	header  Header
	key     scope.Key
	r       store.Reader
	st      *surface.State
	stored  event.Seq      // records below this are read from r
	extra   []event.Record // closers folded in memory, from stored on
	durable event.Seq
	reg     *event.Registry // set by OpenRead, which serves RequestFrom
}

// RequestRebuilder is a ReadSession that rebuilds the auxiliary request a
// stored event describes without holding the session: OpenRead's sessions are,
// and a live Session is.
type RequestRebuilder interface {
	RequestFrom(seq event.Seq) (Request, error)
}

// RequestFrom is the auxiliary request the stored event at seq describes,
// rebuilt from the log as a live session's RequestFrom does.
func (s *readSession) RequestFrom(seq event.Seq) (Request, error) {
	if s.reg == nil {
		return Request{}, errorf(CodeNoBuilder, "a fold's frozen view rebuilds no request")
	}
	if seq >= s.stored {
		return Request{}, errorf(CodeNotCommitted, "seq %d is not a stored event; the log ends at %d", seq, s.stored)
	}
	recs, err := s.r.ReadSeqs(context.Background(), []event.Seq{seq}, store.ReadOptions{WithAux: true})
	if err != nil {
		return Request{}, err
	}
	if len(recs) != 1 || recs[0].Seq != seq {
		return Request{}, brokenStore(s.id, "a read of seq %d returned %d records", seq, len(recs))
	}
	if !surface.HasBuilder(recs[0].Type) {
		return Request{}, errorf(CodeNoBuilder, "type %q at seq %d declares no request builder", recs[0].Type, seq)
	}
	b, err := surface.RebuildFrom(context.Background(), s.reg, readFunc(s.r), string(s.id), seq)
	if err != nil {
		return Request{}, err
	}
	return Request{b: b}, nil
}

func (s *readSession) ID() ID                                       { return s.id }
func (s *readSession) Header() Header                               { return s.header }
func (s *readSession) Len() Offset                                  { return s.st.Len() }
func (s *readSession) Durable() Offset                              { return s.durable }
func (s *readSession) History() surface.History                     { return s.st.History() }
func (s *readSession) RequestHeader() (surface.RequestHeader, bool) { return s.st.RequestHeader() }
func (s *readSession) ToolHistory() surface.ToolHistory             { return s.st.ToolHistory() }
func (s *readSession) Open() surface.Brackets                       { return s.st.Open() }
func (s *readSession) Scope() scope.Key                             { return s.key }

func (s *readSession) Checkpoints(ctx context.Context) ([]store.Checkpoint, error) {
	return s.r.Checkpoints(ctx)
}

func (s *readSession) Read(ctx context.Context, from Offset, limit int, opts ...ReadOption) ([]event.Event, error) {
	out, err := readRange(ctx, s.r, from, limit, s.stored, opts)
	if err != nil {
		return nil, err
	}
	for _, rec := range s.extra {
		if limit > 0 && len(out) >= limit {
			break
		}
		if rec.Seq >= from {
			out = append(out, event.Of(rec))
		}
	}
	return out, nil
}

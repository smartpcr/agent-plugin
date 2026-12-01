package session

import (
	"context"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// ForkOptions are Fork's options (DH-D-SESSION-7).
type ForkOptions struct {
	// Source is the stored session to fork; it may be live in this process,
	// in another one, or closed.
	Source ID
	// Through is the last seq of Source the child inherits: the child's first
	// Through+1 records are the parent's, byte for byte.
	Through event.Seq
	// Header is the child's header; an empty ID is generated. The store fills
	// the lineage fields (ForkSource, ForkThrough, InheritedCount).
	Header Header
	// Scope is the agent scope the child's live events are dispatched with.
	Scope scope.Key
}

// ForkReport tells the caller of Fork what the cut closed.
type ForkReport struct {
	// Was is the brackets open at the cut, as inherited.
	Was surface.Brackets
	// Closers are the receipts of the end seed and of the closers the fork
	// appended for a turn, step or call left open at the cut.
	Closers []event.Receipt
}

// Fork copies Source's events 0..Through into a new session holding a lineage
// header and returns the child live and leased (ADR-SESSION-11). The parent is
// only read: its rows are never rewritten. The child's log continues with an
// end seed (cause "forked") and, when the cut fell inside a turn, the closers
// that bracket it, so the child never inherits an open turn. A Through at or
// past Source's end is session/invalid-boundary.
func (v *service) Fork(ctx context.Context, owner *cordis.Context, o ForkOptions) (Handle, ForkReport, error) {
	// The store refuses to fork a prefix that is not durable; a parent live in
	// this process flushes first so a fresh tail can be forked.
	v.mu.Lock()
	src := v.live[o.Source]
	v.mu.Unlock()
	if src != nil {
		if _, err := src.Flush(ctx); err != nil {
			return nil, ForkReport{}, err
		}
	}
	h := o.Header
	if h.ID == "" {
		h.ID = string(newID())
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = time.UnixMilli(v.cfg.Clock()).UTC()
	}
	w, err := v.store.Create(ctx, h, store.CreateOptions{ForkOf: &store.ForkOf{ID: string(o.Source), Through: o.Through}})
	if err != nil {
		return nil, ForkReport{}, err
	}
	id := ID(w.Header().ID)
	fail := func(err error) (Handle, ForkReport, error) {
		ctx := context.WithoutCancel(ctx)
		_ = w.Close(ctx)
		_ = v.store.Delete(ctx, string(id), store.DeleteOptions{})
		return nil, ForkReport{}, err
	}
	sum, err := v.store.Stat(ctx, string(id))
	if err != nil {
		return fail(err)
	}
	if sum.NextSeq != o.Through+1 {
		return fail(brokenStore(id, "a fork through seq %d holds %d records", o.Through, sum.NextSeq))
	}
	st, _, err := replay(ctx, v.cfg.Registry, w, sum.NextSeq, id)
	if err != nil {
		return fail(err)
	}
	s := newLive(v, id, w.Header(), o.Scope, w, st, sum.NextSeq, sum.Durable)
	report := ForkReport{Was: st.Open()}
	seed, err := event.EndSeed.Draft(event.EndSeedPayload{Epoch: w.Epoch(), Cause: string(surface.CauseForked)})
	if err != nil {
		return fail(err)
	}
	drafts := []event.Draft{seed}
	if report.Was.IsOpen() {
		closers, err := surface.Closers(report.Was, surface.CauseForked, st.Len()+1)
		if err != nil {
			return fail(err)
		}
		drafts = append(drafts, closers...)
	}
	s.mu.Lock()
	report.Closers, err = s.appendLocked(ctx, drafts, true, true)
	s.mu.Unlock()
	if err != nil {
		return fail(err)
	}
	if _, err := s.Flush(ctx); err != nil {
		return fail(err)
	}
	if r, ok := v.cfg.Folder.(Restorer); ok {
		s.restoreFolds(ctx, r)
	}
	if err := v.publish(ctx, owner, s); err != nil {
		// publish released the lease; a vetoed child must not stay stored, or a
		// retry under the same id finds it taken.
		_ = v.store.Delete(context.WithoutCancel(ctx), string(id), store.DeleteOptions{})
		return nil, ForkReport{}, err
	}
	return s, report, nil
}

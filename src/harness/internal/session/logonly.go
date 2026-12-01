package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

// The log-only codes (DH-ADR-SESSION-12).
const (
	CodeNotDetachable = event.CodeNotDetachable
	// CodeHeldElsewhere refuses a Detached change that is not Queueable while
	// another process holds the session; nothing was filed or appended.
	CodeHeldElsewhere event.Code = "session/held-elsewhere"
)

// Sentinels for errors.Is.
var (
	ErrNotDetachable = event.ErrNotDetachable
	ErrHeldElsewhere = &event.Error{Code: CodeHeldElsewhere}
)

// LogOnlyRoute is how RecordLogOnly delivered a change.
type LogOnlyRoute string

// The routes.
const (
	// LogOnlyApplied: appended, by this process's live session or by a
	// maintenance append to a session nobody held.
	LogOnlyApplied LogOnlyRoute = "applied"
	// LogOnlyQueued: filed in the request table for the holder to apply.
	LogOnlyQueued LogOnlyRoute = "queued"
	// LogOnlyHeldElsewhere: refused, another process holds the session.
	LogOnlyHeldElsewhere LogOnlyRoute = "held-elsewhere"
)

// LogOnlyOptions tunes RecordLogOnly.
type LogOnlyOptions struct {
	// Request is the request id when the change is queued; empty generates
	// one. A retried filing with the same id is refused with session/exists.
	Request string
}

// LogOnlyOutcome is what RecordLogOnly did.
type LogOnlyOutcome struct {
	Route LogOnlyRoute
	// Receipts are the appended events' positions when applied.
	Receipts []event.Receipt
	// Request is the filed request's id when queued.
	Request string
	// Holder is the other process holding the session when queued or held
	// elsewhere.
	Holder *store.Holder
}

// RecordLogOnly appends Detached log-only drafts to a session as one group
// without activating its agent (DH-D-SESSION-9): through the live session
// when this process drives it, by a maintenance append when nobody holds it,
// and through the store's request table when another process holds it.
func (v *service) RecordLogOnly(ctx context.Context, id ID, drafts []event.Draft, o LogOnlyOptions) (LogOnlyOutcome, error) {
	if len(drafts) == 0 {
		return LogOnlyOutcome{}, errorf(CodeEmptyGroup, "an append group needs at least one draft")
	}
	queueable := true
	for _, d := range drafts {
		q, err := v.cfg.Registry.Detachable(d.Type())
		if err != nil {
			return LogOnlyOutcome{}, err
		}
		queueable = queueable && q
		if err := d.Check(false); err != nil {
			return LogOnlyOutcome{}, err
		}
		if n := len(d.Raw()) + len(d.ColdRaw()); n > v.cfg.MaxEventBytes {
			return LogOnlyOutcome{}, errorf(CodeTooLarge, "type %q is %d bytes, above the %d byte limit", d.Type(), n, v.cfg.MaxEventBytes)
		}
	}
	v.mu.Lock()
	s := v.live[id]
	v.mu.Unlock()
	if s != nil {
		rs, err := s.appendDrafts(ctx, drafts, false, false)
		if err != nil {
			return LogOnlyOutcome{}, err
		}
		return LogOnlyOutcome{Route: LogOnlyApplied, Receipts: rs}, nil
	}
	rs, err := v.maintenanceAppend(ctx, id, drafts)
	var owned *store.OwnedError
	if !errors.As(err, &owned) {
		if err != nil {
			return LogOnlyOutcome{}, err
		}
		return LogOnlyOutcome{Route: LogOnlyApplied, Receipts: rs}, nil
	}
	holder := owned.Holder
	rq, ok := v.store.(store.Requests)
	if !queueable || !ok {
		return LogOnlyOutcome{Route: LogOnlyHeldElsewhere, Holder: &holder},
			errorf(CodeHeldElsewhere, "session %q is held by instance %s (pid %d)", id, holder.Instance, holder.PID)
	}
	recs := make([]event.Record, len(drafts))
	for i, d := range drafts {
		if recs[i], err = d.Stamp(event.Seq(i), 0); err != nil {
			return LogOnlyOutcome{}, err
		}
	}
	req := o.Request
	if req == "" {
		var b [12]byte
		_, _ = rand.Read(b[:])
		req = "req_" + hex.EncodeToString(b[:])
	}
	r := store.Request{ID: req, Session: string(id), Kind: drafts[0].Type(), Requester: fmt.Sprintf("pid %d", os.Getpid()),
		CreatedAt: time.UnixMilli(v.cfg.Clock()).UTC(), Records: recs}
	if err := rq.FileRequest(ctx, r); err != nil {
		return LogOnlyOutcome{}, err
	}
	return LogOnlyOutcome{Route: LogOnlyQueued, Request: req, Holder: &holder}, nil
}

// maintenanceAppend takes a free session's lease, closes an interrupted turn
// as Open does, appends drafts as one group and releases the lease, without
// publishing the session: no Created, no deliverer, no agent. A held session
// refuses with *store.OwnedError.
func (v *service) maintenanceAppend(ctx context.Context, id ID, drafts []event.Draft) ([]event.Receipt, error) {
	w, err := v.store.OpenWrite(ctx, string(id), store.OpenOptions{Takeover: store.IfFree})
	if err != nil {
		return nil, err
	}
	defer func() { _ = w.Close(context.WithoutCancel(ctx)) }()
	sum, err := v.store.Stat(ctx, string(id))
	if err != nil {
		return nil, err
	}
	st, _, err := replay(ctx, v.cfg.Registry, w, sum.NextSeq, id)
	if err != nil {
		return nil, err
	}
	s := newLive(v, id, w.Header(), scope.Key{}, w, st, sum.NextSeq, sum.Durable)
	s.mu.Lock()
	if was := st.Open(); was.IsOpen() {
		closers, err := surface.Closers(was, surface.CauseInterrupted, st.Len())
		if err == nil {
			var seed event.Draft
			if seed, err = event.EndSeed.Draft(event.EndSeedPayload{Epoch: w.Epoch(), Cause: string(surface.CauseInterrupted)}); err == nil {
				_, err = s.appendLocked(ctx, append(closers, seed), true, true)
			}
		}
		if err != nil {
			s.mu.Unlock()
			return nil, err
		}
	}
	rs, err := s.appendLocked(ctx, drafts, false, false)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if _, err := s.Flush(ctx); err != nil {
		return nil, err
	}
	return rs, nil
}

// DefaultRequestPoll is how often a holder looks for queued log-only changes.
const DefaultRequestPoll = time.Second

// drainLoop applies queued log-only changes now and every RequestPoll until
// the session finishes.
func (s *live) drainLoop() {
	poll := s.svc.cfg.RequestPoll
	if poll < 0 {
		if err := s.applyRequests(context.Background()); err != nil && !errors.Is(err, ErrClosed) {
			s.svc.base.Logger().Error(fmt.Errorf("session %q: applying queued log-only changes: %w", s.id, err))
		}
		return
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		if err := s.applyRequests(context.Background()); err != nil && !errors.Is(err, ErrClosed) {
			s.svc.base.Logger().Error(fmt.Errorf("session %q: applying queued log-only changes: %w", s.id, err))
		}
		select {
		case <-t.C:
		case <-s.finished:
			return
		}
	}
}

// applyRequests appends each pending request, in filing order, as its own
// group whose batch marks the request applied in the same transaction, so a
// request is applied exactly once across crashes and takeovers. A request that
// cannot be redrafted is refused; one settled meanwhile is skipped.
func (s *live) applyRequests(ctx context.Context) error {
	rq, ok := s.svc.store.(store.Requests)
	if !ok {
		return nil
	}
	rows, err := rq.Requests(ctx, string(s.id), store.RequestPending)
	if err != nil {
		return err
	}
	for _, r := range rows {
		ds := make([]event.Draft, len(r.Records))
		for i, rec := range r.Records {
			if ds[i], err = s.svc.cfg.Registry.Redraft(rec); err != nil {
				break
			}
		}
		if err == nil && len(ds) == 0 {
			err = errorf(CodeEmptyGroup, "request %q holds no change", r.ID)
		}
		if err != nil {
			if serr := rq.SettleRequest(ctx, r.ID, store.RequestRefused, err.Error()); serr != nil && !errors.Is(serr, store.ErrRequestSettled) {
				return serr
			}
			err = nil
			continue
		}
		s.mu.Lock()
		_, err = s.appendWith(ctx, ds, []store.Apply{{Request: r.ID, Seq: s.st.Len()}}, false, false)
		s.mu.Unlock()
		if errors.Is(err, store.ErrRequestSettled) {
			err = nil
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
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
	// LogOnlyRefused and LogOnlyExpired: the holder settled the filed change
	// without applying it; RecordLogOnly also returns CodeRequestRefused.
	LogOnlyRefused LogOnlyRoute = "refused"
	LogOnlyExpired LogOnlyRoute = "expired"
)

// LogOnlyOptions tunes RecordLogOnly.
type LogOnlyOptions struct {
	// Request is the change's idempotency key; empty generates one. A
	// Queueable change is filed under it on every route, so a retry with the
	// same id, by this or another process and whatever the route now is,
	// returns the first submission's outcome and changes nothing.
	Request string
	// Guard, when set, is called with the session as it stands under the
	// ownership the append takes (this process's live session, or the
	// maintenance lease of a free one), right before the drafts are appended;
	// an error refuses the change, nothing is appended and RecordLogOnly
	// returns that error. A check that must hold when the change lands, such
	// as "this request has no outcome yet", cannot be raced by another process
	// taking the session between it and the append. It needs drafts that are
	// not Queueable: a filed change is applied later, under no check.
	Guard func(ctx context.Context, rs ReadSession) error
}

// LogOnlyOutcome is what RecordLogOnly did.
type LogOnlyOutcome struct {
	Route LogOnlyRoute
	// Receipts are the appended events' positions when applied.
	Receipts []event.Receipt
	// Request is the request id a Queueable change was filed under.
	Request string
	// Holder is the other process holding the session when queued or held
	// elsewhere.
	Holder *store.Holder
}

// CodeRequestRefused is a retried request id whose first submission the
// holder refused or let expire; Msg says why.
const CodeRequestRefused event.Code = "session/request-refused"

// RecordLogOnly appends Detached log-only drafts to a session as one group
// without activating its agent (DH-D-SESSION-9): through the live session
// when this process drives it, by a maintenance append when nobody holds it,
// and through the store's request table when another process holds it.
//
// A Queueable change, with a store that has a request table, is always filed
// first and then applied by whoever holds the lease, which applies the
// session's pending requests in filing order, each marked applied in its own
// append's transaction: the change lands exactly once, after every change
// filed before it, also when this call is retried or a process dies midway.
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
	rq, _ := v.store.(store.Requests)
	if !queueable {
		rq = nil
	}
	if o.Guard != nil && rq != nil {
		return LogOnlyOutcome{}, errorf(CodeNotDetachable, "a guarded log-only change cannot be Queueable: a filed change is applied under no check")
	}
	var req store.Request
	if rq != nil {
		req.ID = o.Request
		if req.ID == "" {
			var b [12]byte
			_, _ = rand.Read(b[:])
			req.ID = "req_" + hex.EncodeToString(b[:])
		}
		// A retry of a settled request reports its first outcome; one still
		// pending takes the route below, which applies it if it can.
		if r, err := rq.Request(ctx, req.ID); err == nil && (r.State != store.RequestPending || r.Session != string(id)) {
			return withRequest(v.settled(ctx, id, rq, req.ID, nil))(req.ID, "")
		} else if err != nil && !errors.Is(err, store.ErrNotFound) {
			return LogOnlyOutcome{Request: req.ID}, err
		}
		req.Records = make([]event.Record, len(drafts))
		for i, d := range drafts {
			var err error
			if req.Records[i], err = d.Queued(); err != nil {
				return LogOnlyOutcome{}, err
			}
		}
		req.Session, req.Kind = string(id), drafts[0].Type()
		req.Requester = fmt.Sprintf("pid %d", os.Getpid())
		req.CreatedAt = time.UnixMilli(v.cfg.Clock()).UTC()
	}
	// filed reports an error once req may be in the table: the row stays
	// pending and is applied later, so the caller gets its id to retry with
	// instead of filing the change a second time under a new one.
	filed := func(out LogOnlyOutcome, err error) (LogOnlyOutcome, error) {
		return withRequest(out, err)(req.ID, LogOnlyQueued)
	}
	// file files req, with ifHeld only while a live instance holds the
	// session; a concurrent retry that filed it first is fine, settled reports
	// its outcome.
	file := func(ifHeld bool) error {
		r := req
		r.IfHeld = ifHeld
		if err := rq.FileRequest(ctx, r); err != nil && !errors.Is(err, store.ErrExists) {
			return err
		}
		return nil
	}

	v.mu.Lock()
	s := v.live[id]
	v.mu.Unlock()
	if s != nil {
		if rq == nil {
			if o.Guard != nil {
				if err := o.Guard(ctx, s); err != nil {
					return LogOnlyOutcome{}, err
				}
			}
			rs, err := s.appendDrafts(ctx, drafts, false, false)
			if err != nil {
				return LogOnlyOutcome{}, err
			}
			return LogOnlyOutcome{Route: LogOnlyApplied, Receipts: rs}, nil
		}
		if err := file(false); err != nil {
			return LogOnlyOutcome{Request: req.ID}, err
		}
		if err := s.applyRequests(ctx); err != nil {
			return filed(LogOnlyOutcome{}, err)
		}
		return filed(v.settled(ctx, id, rq, req.ID, nil))
	}

	var w store.Writer
	var unlock func()
	for attempt := 0; ; attempt++ {
		var err error
		if unlock, err = v.lockSession(ctx, id); err != nil {
			return LogOnlyOutcome{}, err
		}
		w, err = v.store.OpenWrite(ctx, string(id), store.OpenOptions{Takeover: store.IfFree})
		owned := (*store.OwnedError)(nil)
		if !errors.As(err, &owned) {
			if err != nil {
				unlock()
				return LogOnlyOutcome{}, err
			}
			break
		}
		unlock()
		holder := owned.Holder
		if rq == nil {
			return LogOnlyOutcome{Route: LogOnlyHeldElsewhere, Holder: &holder},
				errorf(CodeHeldElsewhere, "session %q is held by instance %s (pid %d)", id, holder.Instance, holder.PID)
		}
		// Filed only while still held, in the store's own transaction: a
		// holder that left since OpenWrite refused us leaves the session free
		// to write here, so the change never waits for a consumer that is gone.
		err = file(true)
		if errors.Is(err, store.ErrNotHeld) && attempt < maxFilingAttempts {
			continue
		}
		if err != nil {
			return LogOnlyOutcome{Request: req.ID}, err
		}
		out, err := filed(v.settled(ctx, id, rq, req.ID, &holder))
		if err != nil && out.Holder == nil {
			out.Holder = &holder
		}
		return out, err
	}
	defer v.release(context.WithoutCancel(ctx), id, w, unlock)
	m, err := v.maintain(ctx, id, w)
	if err != nil {
		return LogOnlyOutcome{}, err
	}
	if rq == nil {
		// The lease is held: no other process can append before these drafts.
		if o.Guard != nil {
			if err := o.Guard(ctx, m); err != nil {
				return LogOnlyOutcome{}, err
			}
		}
		m.mu.Lock()
		rs, err := m.appendLocked(ctx, drafts, false, false)
		m.mu.Unlock()
		if err == nil {
			_, err = m.Flush(ctx)
		}
		if err != nil {
			return LogOnlyOutcome{}, err
		}
		return LogOnlyOutcome{Route: LogOnlyApplied, Receipts: rs}, nil
	}
	if err := file(false); err != nil {
		return LogOnlyOutcome{Request: req.ID}, err
	}
	if err := m.applyRequests(ctx); err != nil {
		return filed(LogOnlyOutcome{}, err)
	}
	if _, err := m.Flush(ctx); err != nil {
		return filed(LogOnlyOutcome{}, err)
	}
	return filed(v.settled(ctx, id, rq, req.ID, nil))
}

// withRequest fills an error outcome that names no request with request rid
// and, when given, route: a filed change's id must reach the caller on every
// path so a retry under it settles the same row rather than filing another.
func withRequest(out LogOnlyOutcome, err error) func(rid string, route LogOnlyRoute) (LogOnlyOutcome, error) {
	return func(rid string, route LogOnlyRoute) (LogOnlyOutcome, error) {
		if err != nil && out.Request == "" {
			out.Request = rid
			if out.Route == "" {
				out.Route = route
			}
		}
		return out, err
	}
}

// maxFilingAttempts bounds how often RecordLogOnly retries a session whose
// holder kept leaving between the lease probe and the filing.
const maxFilingAttempts = 4

// release ends a maintenance lease and then the session's gate (lockSession)
// taken with it. A filer that saw this lease held left its request to us,
// possibly after our last drain: once the lease is gone, any request still
// pending is applied by drainPending, so every queued change keeps a consumer
// across every way a lease is released.
func (v *service) release(ctx context.Context, id ID, w store.Writer, unlock func()) {
	err := w.Close(ctx)
	unlock()
	if err != nil {
		v.base.Logger().Error(fmt.Errorf("session %q: releasing the maintenance lease: %w", id, err))
		return
	}
	if err := v.drainPending(ctx, id); err != nil && !errors.Is(err, store.ErrNotFound) {
		v.base.Logger().Error(fmt.Errorf("session %q: applying log-only changes filed while it was held: %w", id, err))
	}
}

// drainPending applies session id's pending requests under maintenance leases
// until none is pending, unless another instance takes the session, which
// then drains them itself. Each pass checks again after releasing its lease,
// so a request filed against that lease is never left without a consumer.
//
// There is no pass limit: a further pass runs only when the previous one
// settled every row it found and new ones were filed since, so the loop ends
// once filers stop, each pass consuming at least one filing. A pass that
// leaves a row it found still pending is an error, not a spin.
func (v *service) drainPending(ctx context.Context, id ID) error {
	rq, ok := v.store.(store.Requests)
	if !ok {
		return nil
	}
	var seen map[string]bool
	for {
		rows, err := rq.Requests(ctx, string(id), store.RequestPending)
		if err != nil || len(rows) == 0 {
			return err
		}
		for _, r := range rows {
			if seen[r.ID] {
				return fmt.Errorf("session %q: request %q is still pending after a drain pass", id, r.ID)
			}
		}
		seen = make(map[string]bool, len(rows))
		for _, r := range rows {
			seen[r.ID] = true
		}
		unlock, err := v.lockSession(ctx, id)
		if err != nil {
			return err
		}
		w, err := v.store.OpenWrite(ctx, string(id), store.OpenOptions{Takeover: store.IfFree})
		if owned := (*store.OwnedError)(nil); errors.As(err, &owned) {
			unlock()
			return nil
		}
		if err != nil {
			unlock()
			return err
		}
		m, err := v.maintain(ctx, id, w)
		if err == nil {
			_, err = m.Flush(ctx)
		}
		if cerr := w.Close(ctx); err == nil {
			err = cerr
		}
		unlock()
		if err != nil {
			return err
		}
	}
}

// settled is the outcome of request rid as the table now records it.
func (v *service) settled(ctx context.Context, id ID, rq store.Requests, rid string, holder *store.Holder) (LogOnlyOutcome, error) {
	r, err := rq.Request(ctx, rid)
	if err != nil {
		return LogOnlyOutcome{}, err
	}
	if r.Session != string(id) {
		return LogOnlyOutcome{}, store.Errorf(store.CodeExists, "request %q was filed for session %q", rid, r.Session)
	}
	switch r.State {
	case store.RequestPending:
		return LogOnlyOutcome{Route: LogOnlyQueued, Request: rid, Holder: holder}, nil
	case store.RequestApplied:
		seqs := make([]event.Seq, len(r.Records))
		for i := range seqs {
			seqs[i] = r.Seq + event.Seq(i)
		}
		rd, err := v.store.OpenRead(ctx, string(id))
		if err != nil {
			return LogOnlyOutcome{}, err
		}
		defer func() { _ = rd.Close(context.WithoutCancel(ctx)) }()
		recs, err := rd.ReadSeqs(ctx, seqs, store.ReadOptions{})
		if err != nil {
			return LogOnlyOutcome{}, err
		}
		if len(recs) != len(seqs) {
			return LogOnlyOutcome{}, brokenStore(id, "request %q is applied at seq %d but %d of its %d records read back", rid, r.Seq, len(recs), len(seqs))
		}
		out := LogOnlyOutcome{Route: LogOnlyApplied, Request: rid}
		for _, rec := range recs {
			out.Receipts = append(out.Receipts, event.Receipt{Seq: rec.Seq, Time: rec.Time})
		}
		return out, nil
	default:
		route := LogOnlyRefused
		if r.State == store.RequestExpired {
			route = LogOnlyExpired
		}
		err := error(errorf(CodeRequestRefused, "request %q is %s: %s", rid, r.State, r.Error))
		if strings.HasPrefix(r.Error, string(CodeOverBudget)+":") {
			// The holder refused it at its bound: errors.Is matches ErrOverBudget too.
			err = fmt.Errorf("%w (%w)", err, ErrOverBudget)
		}
		return LogOnlyOutcome{Route: route, Request: rid}, err
	}
}

// CloseInterrupted closes the turn a dead writer left open in session id, as
// Open would, without publishing the session: under a maintenance lease it
// appends the closers and the end-seed, applies any log-only change still
// pending, and makes them durable. A session live in this process, or held by
// a live writer elsewhere, is left to its holder and nothing is written; so is
// one with nothing open, apart from its pending changes.
//
// A session this service already left with no open turn and no pending
// request is skipped without a lease, a replay or a checkpoint restore while
// its log's NextSeq is the one recorded then and no log-only change is
// pending: so a completed session is folded at most once per process until a
// record is appended to its log or a log-only change is filed for it.
//
// The lease is held under the session's gate (lockSession), so an Open of id
// in this process waits for it to be released rather than being refused as
// owned by a holder no one can see.
func (v *service) CloseInterrupted(ctx context.Context, id ID) error {
	if _, ok := v.Get(id); ok {
		return nil
	}
	if v.unchangedSince(ctx, id) {
		return nil
	}
	unlock, err := v.lockSession(ctx, id)
	if err != nil {
		return err
	}
	w, err := v.store.OpenWrite(ctx, string(id), store.OpenOptions{Takeover: store.IfFree})
	if owned := (*store.OwnedError)(nil); errors.As(err, &owned) {
		unlock()
		return nil
	}
	if err != nil {
		unlock()
		return err
	}
	defer v.release(context.WithoutCancel(ctx), id, w, unlock)
	m, err := v.maintain(ctx, id, w)
	if err != nil {
		return err
	}
	if _, err := m.Flush(ctx); err != nil {
		return err
	}
	v.recordSettled(ctx, id, m)
	return nil
}

// sessionGate is one session's in-process gate: a one-slot semaphore and the
// number of callers holding or waiting for it.
type sessionGate struct {
	slot chan struct{}
	refs int
}

// lockSession takes session id's in-process gate, waiting while another caller
// in this process holds it, and returns its idempotent release. Open holds it
// across its OpenWrite and each maintenance lease from its OpenWrite to its
// Close, so this process never refuses its own Open with session/owned for a
// lease it took only to maintain the log. Other processes are not gated: a
// lease held there is a real holder.
func (v *service) lockSession(ctx context.Context, id ID) (func(), error) {
	v.gatesMu.Lock()
	g := v.gates[id]
	if g == nil {
		g = &sessionGate{slot: make(chan struct{}, 1)}
		v.gates[id] = g
	}
	g.refs++
	v.gatesMu.Unlock()
	drop := func() {
		v.gatesMu.Lock()
		if g.refs--; g.refs == 0 {
			delete(v.gates, id)
		}
		v.gatesMu.Unlock()
	}
	select {
	case g.slot <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-g.slot; drop() }) }, nil
	case <-ctx.Done():
		drop()
		return nil, ctx.Err()
	}
}

// unchangedSince reports whether session id is as CloseInterrupted last left
// it: settled at a NextSeq that its log still has, with no log-only change
// pending. Any failure to tell answers false, which takes the leased path.
func (v *service) unchangedSince(ctx context.Context, id ID) bool {
	v.settledMu.Lock()
	at, ok := v.settledAt[id]
	v.settledMu.Unlock()
	if !ok {
		return false
	}
	sum, err := v.store.Stat(ctx, string(id))
	if err != nil || sum.NextSeq != at {
		return false
	}
	return !v.hasPending(ctx, id)
}

// recordSettled records the NextSeq at which m, folded and flushed under the
// lease it still holds, leaves session id with no open turn and no pending
// request; otherwise it forgets any earlier record.
func (v *service) recordSettled(ctx context.Context, id ID, m *live) {
	m.mu.Lock()
	open := m.st.Open().IsOpen()
	m.mu.Unlock()
	sum, err := v.store.Stat(ctx, string(id))
	settled := err == nil && !open && !v.hasPending(ctx, id)
	v.settledMu.Lock()
	defer v.settledMu.Unlock()
	if settled {
		v.settledAt[id] = sum.NextSeq
	} else {
		delete(v.settledAt, id)
	}
}

// hasPending reports whether session id has a pending log-only request, or
// whether the request table cannot say.
func (v *service) hasPending(ctx context.Context, id ID) bool {
	rq, ok := v.store.(store.Requests)
	if !ok {
		return false
	}
	rows, err := rq.Requests(ctx, string(id), store.RequestPending)
	return err != nil || len(rows) > 0
}

// maintain folds a free session under the lease w took, closes an interrupted
// turn as Open does and applies every request still pending from earlier
// filings, without publishing the session: no Created, no deliverer, no agent.
func (v *service) maintain(ctx context.Context, id ID, w store.Writer) (*live, error) {
	sum, err := v.store.Stat(ctx, string(id))
	if err != nil {
		return nil, err
	}
	st, _, err := replay(ctx, v.cfg.Registry, w, sum.NextSeq, id)
	if err != nil {
		return nil, err
	}
	s := newLive(v, id, w.Header(), scope.Key{}, w, st, sum.NextSeq, sum.Durable)
	if was := st.Open(); was.IsOpen() {
		closers, err := surface.Closers(was, surface.CauseInterrupted, st.Len())
		if err == nil {
			var seed event.Draft
			if seed, err = event.EndSeed.Draft(event.EndSeedPayload{Epoch: w.Epoch(), Cause: string(surface.CauseInterrupted)}); err == nil {
				s.mu.Lock()
				_, err = s.appendLocked(ctx, append(closers, seed), true, true)
				s.mu.Unlock()
			}
		}
		if err != nil {
			return nil, err
		}
	}
	if err := s.applyRequests(ctx); err != nil {
		return nil, err
	}
	return s, nil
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
	s.drainMu.Lock()
	defer s.drainMu.Unlock()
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
		if s.closed {
			s.mu.Unlock()
			return s.closedErr()
		}
		// A change the log refuses at its real position (sources, surface
		// rules, size, budget) will never be admitted: refuse it and go on, so
		// it does not block every request filed after it. A store failure,
		// here (the budget scan) or past this check, is no verdict on the
		// change: it stays pending for the next drain.
		refusal, aerr := s.admits(ctx, ds)
		if aerr != nil {
			s.mu.Unlock()
			return aerr
		}
		if refusal != nil {
			s.mu.Unlock()
			if serr := rq.SettleRequest(ctx, r.ID, store.RequestRefused, refusal.Error()); serr != nil && !errors.Is(serr, store.ErrRequestSettled) {
				return serr
			}
			continue
		}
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

// admits judges whether ds would be admitted as the next group, stamping and
// planning each on a copy of the state as appendWith does, budgets included;
// s.mu is held. refusal is the verdict against ds, which no retry changes; err
// is a failure to judge (the budget scan's store read), which leaves ds
// unjudged.
func (s *live) admits(ctx context.Context, ds []event.Draft) (refusal, err error) {
	st := s.st.Clone()
	recs := make([]event.Record, 0, len(ds))
	for _, d := range ds {
		if n := len(d.Raw()) + len(d.ColdRaw()); n > s.svc.cfg.MaxEventBytes {
			return errorf(CodeTooLarge, "type %q is %d bytes, above the %d byte limit", d.Type(), n, s.svc.cfg.MaxEventBytes), nil
		}
		rec, err := d.Stamp(st.Len(), st.LastTime())
		if err != nil {
			return err, nil
		}
		p, err := st.Plan(rec, false)
		if err != nil {
			return err, nil
		}
		st.Apply(p)
		recs = append(recs, rec)
	}
	return s.judgeBudgets(ctx, recs)
}

// budgetPage is how many records one read of the budget scan takes.
const budgetPage = 512

// checkBudgets is judgeBudgets as one error, for an append that fails either way.
func (s *live) checkBudgets(ctx context.Context, recs []event.Record) error {
	refusal, err := s.judgeBudgets(ctx, recs)
	if err != nil {
		return err
	}
	return refusal
}

// judgeBudgets refuses recs, the next group, with CodeOverBudget when one of
// them would put its Spec.Budget group past the bound it carries: the log's
// records of the group, counted once and then kept up to the head, plus the
// group's earlier records in recs. The refusal is a verdict on recs; err is a
// failure of the scan that counts the log, after which the count resumes where
// it stopped. s.mu is held.
func (s *live) judgeBudgets(ctx context.Context, recs []event.Record) (refusal, err error) {
	reg := s.svc.cfg.Registry
	type bound struct {
		group string
		max   int
	}
	var bs []bound
	for _, rec := range recs {
		g, n, err := reg.Budget(rec)
		if err != nil {
			return err, nil
		}
		bs = append(bs, bound{g, n})
	}
	if !slices.ContainsFunc(bs, func(b bound) bool { return b.group != "" }) {
		return nil, nil
	}
	if s.budget == nil {
		s.budget = map[string]int{}
	}
	for head := s.st.Len(); s.budgetAt < head; {
		page, err := s.w.Read(ctx, s.budgetAt, budgetPage, store.ReadOptions{})
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			return nil, brokenStore(s.id, "the log ends at seq %d, before its head %d", s.budgetAt, head)
		}
		for _, rec := range page {
			if g, _, err := reg.Budget(rec); err == nil && g != "" {
				s.budget[g]++
			}
			s.budgetAt = rec.Seq + 1
		}
	}
	added := map[string]int{}
	for i, b := range bs {
		if b.group == "" {
			continue
		}
		if n := s.budget[b.group] + added[b.group]; b.max > 0 && n >= b.max {
			return errorf(CodeOverBudget, "type %q: the session holds %d events of group %q, the most allowed", recs[i].Type, n, b.group), nil
		}
		added[b.group]++
	}
	return nil, nil
}

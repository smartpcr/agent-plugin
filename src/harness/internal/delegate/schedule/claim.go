package schedule

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/caltime"
)

// MessageID is the deterministic id of an occurrence's message,
// sch:<schedule id>:<occurrence>:<attempt generation> (DH-ADR-JOBS-7): a
// takeover after the send re-sends the same id, which the target's inbox
// refuses as a duplicate, so an occurrence reaches the log at most once.
func MessageID(id ID, occurrence time.Time, generation int) string {
	return "sch:" + string(id) + ":" + stored(occurrence) + ":" + strconv.Itoa(generation)
}

// Lease is one process's claim of one due occurrence: what it delivers and the
// epoch its receipt must still match.
type Lease struct {
	Schedule       ID
	Instance       string
	Epoch          int64
	Revision       int64
	Occurrence     time.Time
	Generation     int
	MessageID      string
	Due            Due
	Target         Target
	PendingSession string
	// TargetSession is the session this occurrence goes to: the named one, or
	// the id reserved in the claim transaction for a new or new_once target.
	TargetSession string
	// Create: the target may be created under TargetSession; a session that
	// already exists is success (a retry after the creation).
	Create        bool
	Title, Prompt string
	Author        Author
	Creator       string
	// Takeover: the occurrence was claimed before, by a holder that died or by
	// a delivery that failed and is retried; the send may already be durable.
	Takeover bool
}

// isDue reports whether sch is due at now: a pending retry decides alone;
// otherwise next_at.
func isDue(sch Schedule, now time.Time) bool {
	if sch.Status != StatusActive {
		return false
	}
	if !sch.RetryAt.IsZero() {
		return !sch.RetryAt.After(now)
	}
	return !sch.NextAt.IsZero() && !sch.NextAt.After(now)
}

// DueAt is step 1 of firing: the valid active rows due at now, by next_at or
// retry_at. An invalid row is never returned.
func (s *Store) DueAt(ctx context.Context, now time.Time) ([]Schedule, error) {
	at := stored(now)
	var out []Schedule
	err := s.home.ReadTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+columns+` FROM schedules WHERE status = 'active'
			AND ((retry_at IS NULL AND next_at <= ?) OR retry_at <= ?) ORDER BY next_at, id`, at, at)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			sch, err := scanSchedule(rows)
			if err != nil {
				return err
			}
			if isDue(sch, now) {
				out = append(out, sch)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return nil, &Error{Code: CodeUnavailable, Msg: err.Error(), Err: err}
	}
	return out, nil
}

// flights are the claims this process has in flight: claimed and not yet
// settled (recorded, failed, abandoned or released) or given up with the
// claiming context. The row alone cannot tell a delivery in flight from a claim
// this instance left behind (a cancelled pass, a settle that failed), so a
// claim held by this instance is refused only while it is here, and otherwise
// taken over like a dead holder's.
var flights = struct {
	sync.Mutex
	m map[flightKey]flight
}{m: map[flightKey]flight{}}

type flightKey struct {
	instance string
	id       ID
}

type flight struct {
	epoch int64
	stop  func() bool
}

func inFlight(instance string, id ID) bool {
	flights.Lock()
	defer flights.Unlock()
	_, ok := flights.m[flightKey{instance, id}]
	return ok
}

// board marks l in flight; done, when set, stops l's context watch.
func board(l Lease, done func() bool) {
	flights.Lock()
	defer flights.Unlock()
	k := flightKey{l.Instance, l.Schedule}
	if f, ok := flights.m[k]; ok && f.stop != nil && f.epoch != l.Epoch {
		f.stop()
	}
	flights.m[k] = flight{epoch: l.Epoch, stop: done}
}

// land ends l's flight; a later claim's flight (another epoch) stays.
func land(l Lease) {
	flights.Lock()
	defer flights.Unlock()
	k := flightKey{l.Instance, l.Schedule}
	if f, ok := flights.m[k]; ok && f.epoch == l.Epoch {
		if f.stop != nil {
			f.stop()
		}
		delete(flights.m, k)
	}
}

// settleTimeout bounds a settle (Fail, Abandon, Release) that runs on after
// its caller's context was cancelled.
const settleTimeout = 15 * time.Second

// settling is the context a settle runs under: the caller's values without its
// cancellation, so a pass cancelled mid-delivery (a fiber unload) still gives
// its claim back instead of leaving it held by a live instance.
func settling(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
}

// Claim is step 3 of firing: one write transaction that takes the due
// occurrence of schedule id for this instance and raises its claim epoch. It
// is refused with schedule/claimed while another live instance holds the claim,
// or this one does with the delivery still in flight; a claim whose holder is
// not live, or that this instance left behind (its delivery no longer in
// flight), is taken over, keeping its occurrence and so its message id. A row
// that is not due is schedule/not-due. The lease is in flight until it is
// settled or ctx ends.
func (s *Store) Claim(ctx context.Context, id ID, now time.Time) (Lease, error) {
	me := s.home.Instance()
	var l Lease
	var boarded []Lease
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		l = Lease{}
		sch, err := s.read(ctx, tx, Caller{}, id)
		if err != nil {
			return err
		}
		if sch.Status == StatusInvalid {
			return Errorf(CodeInvalid, "schedule %q is invalid: %s", id, sch.Err)
		}
		if !isDue(sch, now) {
			return Errorf(CodeNotDue, "schedule %q is not due", id)
		}
		takeover := !sch.Claim.Occurrence.IsZero()
		if holder := sch.Claim.Instance; holder != "" {
			if holder == me {
				if inFlight(me, id) {
					return Errorf(CodeClaimed, "schedule %q is being delivered by this instance", id)
				}
			} else {
				live, err := s.home.Alive(ctx, tx, holder)
				if err != nil {
					return err
				}
				if live {
					return Errorf(CodeClaimed, "schedule %q is claimed by live instance %s", id, holder)
				}
			}
		}
		rule, err := sch.Timing.Rule()
		if err != nil {
			return err
		}
		var d Due
		if takeover {
			// A crash or a failed send left next_at at or before the occurrence;
			// a redelivery (a discard by disposal) finds it already moved past by
			// the recorded delivery, and keeps it, so a boundary passed since is
			// still resolved, not dropped.
			// A redelivery's next_at was already moved past the occurrence, or
			// cleared for an exhausted rule (a one-shot, COUNT or UNTIL); it is
			// not the committed point, so count missed from the occurrence (0)
			// rather than from the zero time.
			next, committed := sch.NextAt, sch.NextAt
			if committed.IsZero() || committed.After(sch.Claim.Occurrence) {
				committed = sch.Claim.Occurrence
			}
			if !next.After(sch.Claim.Occurrence) {
				next, _ = rule.Next(maxTime(now, sch.Claim.Occurrence))
			}
			d = due(rule, committed, sch.Claim.Occurrence, next, now, sch.ExpireAfter)
		} else if d, err = Resolve(rule, sch.NextAt, now, sch.ExpireAfter); err != nil {
			return err
		}
		target, create, err := reserve(ctx, tx, sch)
		if err != nil {
			return err
		}
		if !takeover && !d.Expired {
			if err := floor(ctx, tx, id, now); err != nil {
				return err
			}
		}
		if create && !d.Expired {
			// A retry and a takeover are admitted again too: a failed create
			// never held a slot, and the reservation stays while it waits.
			if err := s.admit(ctx, tx, sch, now); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE schedules SET claim_instance = ?, claim_epoch = claim_epoch + 1,
			claim_occurrence = ?, pending_session = ? WHERE id = ? AND revision = ? AND claim_epoch = ?`,
			me, stored(d.Occurrence), pendingOf(sch.Target, target), id, sch.Revision, sch.Claim.Epoch)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(err, Errorf(CodeClaimed, "schedule %q changed under the claim", id))
		}
		if _, err := bump(ctx, tx); err != nil {
			return err
		}
		l = Lease{Schedule: id, Instance: me, Epoch: sch.Claim.Epoch + 1, Revision: sch.Revision,
			Occurrence: d.Occurrence, Generation: sch.Generation, MessageID: MessageID(id, d.Occurrence, sch.Generation),
			Due: d, Target: sch.Target, PendingSession: pendingOf(sch.Target, target), TargetSession: target, Create: create,
			Title: sch.Title, Prompt: sch.Prompt, Author: sch.Author, Creator: sch.Creator, Takeover: takeover}
		// In flight before the commit, so a claim of this process that runs
		// right after it is refused, not taken over.
		board(l, nil)
		boarded = append(boarded, l)
		return nil
	})
	if err != nil {
		for _, b := range boarded {
			land(b)
		}
		return Lease{}, err
	}
	// A pass that ends (cancelled) without settling its claim leaves no
	// delivery in flight: the next claim of this process takes it over.
	board(l, context.AfterFunc(ctx, func() { land(l) }))
	if ctx.Err() != nil {
		land(l)
	}
	return l, nil
}

// reserve is step 4's target, fixed inside the claim transaction: the named
// session, or for new and new_once the session id already reserved (a retry,
// a takeover or a redelivery reuses it, so a session created before a crash is
// found, not created twice) or a fresh one. Create is whether the reserved
// session may still need creating: schedule_sessions records each session a
// delivery created, so a skipped (expired) first occurrence, which created
// nothing, leaves a new_once target still to create. A new_once session that
// was created must exist from then on.
func reserve(ctx context.Context, tx *sql.Tx, sch Schedule) (string, bool, error) {
	if sch.Target.Kind == TargetSession {
		return sch.Target.Session, false, nil
	}
	if sch.PendingSession == "" {
		return newSessionID(), true, nil
	}
	var created bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM schedule_sessions WHERE session_id = ?)`,
		sch.PendingSession).Scan(&created)
	return sch.PendingSession, !created, err
}

// FiringFloor is §6.2's "a schedule fires at most once per 60 s", whatever
// its target: recurrence spacing alone does not bound it, since a late
// delivery may land just before the next boundary.
const FiringFloor = MinInterval

// floor refuses, with schedule/throttled, a fresh occurrence of id within
// FiringFloor of its last delivery that was sent (a skipped one sent
// nothing). A takeover or a retry finishes an occurrence already counted.
func floor(ctx context.Context, tx *sql.Tx, id ID, now time.Time) error {
	var last sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT MAX(delivered_at) FROM schedule_deliveries
		WHERE schedule_id = ? AND state <> 'skipped'`, id).Scan(&last); err != nil {
		return err
	}
	if t, why := caltime.ParseStored(last.String); last.Valid && why == caltime.OK && now.Sub(t) < FiringFloor {
		return Errorf(CodeThrottled, "schedule %q fired %s ago, under the %s floor", id, now.Sub(t).Round(time.Second), FiringFloor)
	}
	return nil
}

// admit is the resource limit of a claim that creates its target session
// (DH-T-JOBS-16), decided in the claim transaction so every process sharing the
// home sees one count: a new target is created at most once per
// newSessionInterval, and at most maxConcurrentNewSessions sessions created by
// schedules (a creating claim in flight, or a created session whose lease a
// live process holds) run at once. Either limit refuses with
// schedule/throttled and leaves the row due.
func (s *Store) admit(ctx context.Context, tx *sql.Tx, sch Schedule, now time.Time) error {
	if sch.Target.Kind == TargetNew {
		var last sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT MAX(created_at) FROM schedule_sessions
			WHERE schedule_id = ?`, sch.ID).Scan(&last); err != nil {
			return err
		}
		if t, why := caltime.ParseStored(last.String); last.Valid && why == caltime.OK {
			if wait := t.Add(s.cfg.NewSessionInterval).Sub(now); wait > 0 {
				return Errorf(CodeThrottled, "schedule %q created a session %s ago, under newSessionInterval %s",
					sch.ID, now.Sub(t).Round(time.Second), s.cfg.NewSessionInterval)
			}
		}
	}
	holders, err := s.creatingHolders(ctx, tx, sch.ID)
	if err != nil {
		return err
	}
	running, alive := 0, map[string]bool{}
	for _, h := range holders {
		live, seen := alive[h]
		if !seen {
			if live, err = s.home.Alive(ctx, tx, h); err != nil {
				return err
			}
			alive[h] = live
		}
		if live {
			running++
		}
	}
	if running >= s.cfg.MaxConcurrentNewSess {
		return Errorf(CodeThrottled, "%d sessions created by schedules run, at maxConcurrentNewSessions %d",
			running, s.cfg.MaxConcurrentNewSess)
	}
	return nil
}

// creatingHolders is one holder per session created by schedules that runs or
// is being created: the claim instance of every other row whose claim creates
// a session not created yet, and the lease holder of every session in
// schedule_sessions (kept apart from the delivery history, which is pruned
// and goes with a deleted schedule).
func (s *Store) creatingHolders(ctx context.Context, tx *sql.Tx, self ID) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT c.claim_instance FROM schedules c
		WHERE c.id <> ? AND c.claim_instance <> '' AND c.pending_session <> ''
			AND NOT EXISTS (SELECT 1 FROM schedule_sessions o WHERE o.session_id = c.pending_session)
		UNION ALL
		SELECT s.lease_holder FROM sessions s JOIN schedule_sessions o ON o.session_id = s.id
		WHERE s.lease_holder IS NOT NULL AND s.lease_holder <> ''`, self)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// pendingOf is what pending_session holds while target is claimed: the
// reservation of a new or new_once target, nothing for a named session.
func pendingOf(t Target, target string) string {
	if t.Kind == TargetSession {
		return ""
	}
	return target
}

// newSessionID is a session id in the form the session service mints.
func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "ses_" + hex.EncodeToString(b[:])
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// fenced reads the row under l's claim in tx: schedule/stale-claim when the
// row is gone or its claim is no longer l's (another instance took it over).
func (s *Store) fenced(ctx context.Context, tx *sql.Tx, l Lease) (Schedule, error) {
	sch, err := s.read(ctx, tx, Caller{}, l.Schedule)
	if errors.Is(err, ErrNotFound) {
		return sch, Errorf(CodeStaleClaim, "schedule %q was deleted", l.Schedule)
	}
	if err != nil {
		return sch, err
	}
	if sch.Claim.Instance != l.Instance || sch.Claim.Epoch != l.Epoch {
		return sch, Errorf(CodeStaleClaim, "the claim of %q at epoch %d is now %s at epoch %d",
			l.Schedule, l.Epoch, sch.Claim.Instance, sch.Claim.Epoch)
	}
	return sch, nil
}

// Receipt records one delivery of l: the target session the message went to,
// and its state (enqueued after a send; skipped when expire_after passed, or
// with CauseCoalesced when the target still runs the previous delivery).
type Receipt struct {
	TargetSession string
	State         DeliveryState
	Cause         string
}

// CauseCoalesced is the cause of an occurrence skipped because its reused
// target still runs the schedule's previous delivery (§6.2).
const CauseCoalesced = "coalesced"

// Record is step 6 of firing: after the send is durable, one transaction
// guarded by l's claim epoch inserts the delivery row, moves next_at to the
// next occurrence (or ends the schedule), clears the claim and prunes the
// history. A stale epoch changes nothing and is schedule/stale-claim: the
// instance that took over records instead, so there is one row.
func (s *Store) Record(ctx context.Context, l Lease, r Receipt, now time.Time) (Delivery, error) {
	if r.State == "" {
		r.State = DeliveryEnqueued
	}
	if r.TargetSession == "" {
		r.TargetSession = l.TargetSession
	}
	if l.Due.Expired {
		r.State = DeliverySkipped
	}
	d := Delivery{Schedule: l.Schedule, Occurrence: l.Occurrence, MessageID: l.MessageID, TargetSession: r.TargetSession,
		State: r.State, Missed: l.Due.Missed, LateBy: l.Due.LateBy, DeliveredAt: caltime.Stored(now), Prompt: l.Prompt}
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		if s.receiptFault != nil {
			if err := s.receiptFault(); err != nil {
				return err
			}
		}
		sch, err := s.fenced(ctx, tx, l)
		if err != nil {
			return err
		}
		// The message is durable before this receipt, so its target may have
		// claimed or discarded it already (MarkRan, MarkDiscarded): that
		// outcome's row is completed here and its state and waiting kept (a
		// claim wrote it outstanding; an admission or discard may have settled
		// it already). A sent delivery stays outstanding (waiting = 'open',
		// never pruned) until it settles: discarded, or its message admitted by
		// a turn (MarkAdmitted).
		var state, cause string
		if err := tx.QueryRowContext(ctx, `INSERT INTO schedule_deliveries (schedule_id, occurrence, message_id,
			target_session, state, cause, missed, late_by, delivered_at, prompt, waiting)
			VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, CASE WHEN ?5 IN ('enqueued', 'ran') THEN 'open' ELSE '' END)
			ON CONFLICT (message_id) DO UPDATE SET target_session = excluded.target_session, missed = excluded.missed,
			late_by = excluded.late_by, delivered_at = excluded.delivered_at, prompt = excluded.prompt
			RETURNING state, cause`,
			l.Schedule, stored(d.Occurrence), d.MessageID, d.TargetSession, string(d.State), r.Cause, d.Missed,
			d.LateBy.Milliseconds(), stored(d.DeliveredAt), d.Prompt).Scan(&state, &cause); err != nil {
			return err
		}
		d.State, d.Cause = DeliveryState(state), cause
		if l.Create && d.State != DeliverySkipped {
			if _, err := tx.ExecContext(ctx, `INSERT INTO schedule_sessions (session_id, schedule_id, created_at)
				VALUES (?, ?, ?) ON CONFLICT (session_id) DO NOTHING`, d.TargetSession, l.Schedule, stored(now)); err != nil {
				return err
			}
		}
		// redeliver: a disposal discarded the message before this receipt;
		// the occurrence stays claimable under the generation MarkDiscarded
		// raised.
		redeliver := d.State == DeliveryDiscarded && cause == agent.CauseUnadmitted && sch.Status == StatusActive
		claimOcc, retry, gen := "", any(nil), 0
		pending := sch.PendingSession
		if redeliver {
			claimOcc, retry = stored(l.Occurrence), stored(now)
		} else if sch.Status == StatusActive {
			// An older occurrence disposed of while this claim was in flight was
			// parked (MarkDiscarded): it is due now, under the next generation.
			var occ, to string
			err := tx.QueryRowContext(ctx, `UPDATE schedule_deliveries SET waiting = ''
				WHERE message_id = (SELECT message_id FROM schedule_deliveries WHERE schedule_id = ?
					AND waiting = 'redeliver' ORDER BY occurrence LIMIT 1)
				RETURNING occurrence, target_session`, l.Schedule).Scan(&occ, &to)
			switch {
			case err == nil:
				redeliver, claimOcc, retry, gen = true, occ, stored(now), 1
				if sch.Target.Kind != TargetSession {
					pending = to
				}
			case !errors.Is(err, sql.ErrNoRows):
				return err
			}
		}
		next, status, reason := l.Due.Next, sch.Status, sch.StatusReason
		if sch.Revision != l.Revision && status == StatusActive {
			// The rule was edited while the occurrence was in flight: the next
			// occurrence follows the rule as it is now.
			rule, err := sch.Timing.Rule()
			if err != nil {
				return err
			}
			next, _ = rule.Next(maxTime(now, l.Occurrence))
		}
		switch {
		case status != StatusActive:
			next = time.Time{}
		case next.IsZero() && !redeliver:
			status, reason = StatusEnded, "completed"
		}
		if sch.Target.Kind == TargetNew && !redeliver {
			pending = "" // the next occurrence reserves a session of its own
		}
		if _, err := tx.ExecContext(ctx, `UPDATE schedules SET next_at = ?, status = ?, status_reason = ?,
			claim_instance = '', claim_occurrence = ?, attempts = 0, retry_at = ?, pending_session = ?,
			generation = generation + ?, updated_at = ? WHERE id = ? AND claim_epoch = ?`,
			nullable(next), string(status), reason, claimOcc, retry, pending, gen, stored(now), l.Schedule, l.Epoch); err != nil {
			return err
		}
		if _, err := bump(ctx, tx); err != nil {
			return err
		}
		return s.prune(ctx, tx, l.Schedule, d.MessageID, now)
	})
	switch {
	case err == nil || errors.Is(err, ErrStaleClaim):
		land(l)
	case ctx.Err() != nil:
		// The caller gives up on a cancelled receipt: the claim is given back
		// (Release lands it), so the next pass claims the occurrence again and
		// sends the same message id.
		_ = s.Release(ctx, l)
	}
	return d, err
}

// prune bounds a schedule's settled history to deliveryHistoryRecords rows and
// deliveryHistoryDays days. Rows that still carry lifecycle state are not
// history and outlive the bounds: latest; an outstanding delivery (waiting =
// 'open': its message queued, or claimed and not yet known admitted, so a
// disposal may still discard it) or a parked redelivery; and the schedule's
// one latest sent delivery, which the firing floor compares with.
func (s *Store) prune(ctx context.Context, tx *sql.Tx, id ID, latest string, now time.Time) error {
	const keep = ` AND message_id <> ? AND waiting = '' AND message_id NOT IN (
		SELECT message_id FROM schedule_deliveries WHERE schedule_id = ? AND state <> 'skipped'
		ORDER BY delivered_at DESC, occurrence DESC LIMIT 1)`
	if _, err := tx.ExecContext(ctx, `DELETE FROM schedule_deliveries WHERE schedule_id = ?`+keep+`
		AND message_id NOT IN (SELECT message_id FROM schedule_deliveries WHERE schedule_id = ?
		ORDER BY delivered_at DESC, occurrence DESC LIMIT ?)`, id, latest, id, id, s.cfg.DeliveryHistoryRecords); err != nil {
		return err
	}
	cut := now.Add(-time.Duration(s.cfg.DeliveryHistoryDays) * 24 * time.Hour)
	_, err := tx.ExecContext(ctx, `DELETE FROM schedule_deliveries WHERE schedule_id = ?`+keep+`
		AND delivered_at < ?`, id, latest, id, stored(cut))
	return err
}

// Fail releases l after a delivery that did not happen: attempts grows and the
// occurrence is due again at retry_at by retryBackoff, under the same message
// id; after maxDeliveryAttempts the schedule is paused with delivery-failed.
// A stale epoch is schedule/stale-claim. It runs on if ctx is cancelled, and
// l is no longer in flight whatever it returns.
func (s *Store) Fail(ctx context.Context, l Lease, now time.Time) (Schedule, error) {
	defer land(l)
	ctx, cancel := settling(ctx)
	defer cancel()
	var out Schedule
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		sch, err := s.fenced(ctx, tx, l)
		if err != nil {
			return err
		}
		attempts := sch.Attempts + 1
		if attempts >= s.cfg.MaxDeliveryAttempts {
			_, err = tx.ExecContext(ctx, `UPDATE schedules SET status = 'paused', status_reason = 'delivery-failed',
				next_at = NULL, retry_at = NULL, claim_instance = '', claim_occurrence = '', attempts = ?, updated_at = ?
				WHERE id = ?`, attempts, stored(now), l.Schedule)
		} else {
			back := s.cfg.RetryBackoff[min(attempts, len(s.cfg.RetryBackoff))-1]
			_, err = tx.ExecContext(ctx, `UPDATE schedules SET claim_instance = '', attempts = ?, retry_at = ?,
				updated_at = ? WHERE id = ?`, attempts, stored(now.Add(back)), stored(now), l.Schedule)
		}
		if err != nil {
			return err
		}
		if _, err := bump(ctx, tx); err != nil {
			return err
		}
		out, err = s.read(ctx, tx, Caller{}, l.Schedule)
		return err
	})
	return out, err
}

// Abandon pauses the schedule of l with reason (target-missing,
// target-archived) and drops the occurrence; nothing was delivered. A stale
// epoch is schedule/stale-claim. It runs on if ctx is cancelled, and l is no
// longer in flight whatever it returns.
func (s *Store) Abandon(ctx context.Context, l Lease, reason string, now time.Time) error {
	defer land(l)
	ctx, cancel := settling(ctx)
	defer cancel()
	return s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := s.fenced(ctx, tx, l); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE schedules SET status = 'paused', status_reason = ?, next_at = NULL,
			retry_at = NULL, claim_instance = '', claim_occurrence = '', updated_at = ? WHERE id = ?`,
			reason, stored(now), l.Schedule); err != nil {
			return err
		}
		_, err := bump(ctx, tx)
		return err
	})
}

// Release gives l back without a delivery and without counting an attempt:
// the target was held by another live process (step 2 found it free, the
// send did not). The occurrence and its reservation stay, so the next claim
// delivers the same message id. A stale epoch is schedule/stale-claim. It runs
// on if ctx is cancelled, and l is no longer in flight whatever it returns: a
// claim this instance failed to give back is taken over by its next claim.
func (s *Store) Release(ctx context.Context, l Lease) error {
	defer land(l)
	ctx, cancel := settling(ctx)
	defer cancel()
	return s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := s.fenced(ctx, tx, l); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE schedules SET claim_instance = '' WHERE id = ?`, l.Schedule)
		return err
	})
}

// NextDue is the earliest instant an active row is due (next_at or retry_at),
// zero when none is; rows skip reports are left out (a row the caller backs
// off from), so a row that stays overdue does not pull the instant into the past.
func (s *Store) NextDue(ctx context.Context, skip func(ID) bool) (time.Time, error) {
	var out time.Time
	err := s.home.ReadTx(ctx, func(tx *sql.Tx) error {
		// Each row is decoded as DueAt decodes it: a row stored active whose
		// timing, source or version is unreadable is invalid, never due, so it
		// must not pull the instant into the past either.
		rows, err := tx.QueryContext(ctx, `SELECT `+columns+` FROM schedules
			WHERE status = 'active' AND coalesce(retry_at, next_at) IS NOT NULL`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			sch, err := scanSchedule(rows)
			if err != nil {
				return err
			}
			if sch.Status != StatusActive || (skip != nil && skip(sch.ID)) {
				continue
			}
			t := sch.NextAt
			if !sch.RetryAt.IsZero() {
				t = sch.RetryAt
			}
			if !t.IsZero() && (out.IsZero() || t.Before(out)) {
				out = t
			}
		}
		return rows.Err()
	})
	return out, err
}

// Live reports whether the store instance named instance is alive: a lease it
// holds is not free.
func (s *Store) Live(ctx context.Context, instance string) (bool, error) {
	if instance == s.home.Instance() {
		return true, nil
	}
	var live bool
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) (err error) {
		live, err = s.home.Alive(ctx, tx, instance)
		return err
	})
	return live, err
}

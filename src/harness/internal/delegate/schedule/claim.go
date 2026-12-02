package schedule

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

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
	Title, Prompt  string
	Author         Author
	Creator        string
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

// Claim is step 3 of firing: one write transaction that takes the due
// occurrence of schedule id for this instance and raises its claim epoch. It
// is refused with schedule/claimed while another live instance holds the claim
// (or this one does: a delivery is in flight); a claim whose holder is not
// live is taken over, keeping its occurrence and so its message id. A row that
// is not due is schedule/not-due.
func (s *Store) Claim(ctx context.Context, id ID, now time.Time) (Lease, error) {
	me := s.home.Instance()
	var l Lease
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) error {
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
				return Errorf(CodeClaimed, "schedule %q is being delivered by this instance", id)
			}
			live, err := s.home.Alive(ctx, tx, holder)
			if err != nil {
				return err
			}
			if live {
				return Errorf(CodeClaimed, "schedule %q is claimed by live instance %s", id, holder)
			}
		}
		rule, err := sch.Timing.Rule()
		if err != nil {
			return err
		}
		var d Due
		if takeover {
			next, _ := rule.Next(maxTime(now, sch.Claim.Occurrence))
			d = due(rule, sch.NextAt, sch.Claim.Occurrence, next, now, sch.ExpireAfter)
		} else if d, err = Resolve(rule, sch.NextAt, now, sch.ExpireAfter); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `UPDATE schedules SET claim_instance = ?, claim_epoch = claim_epoch + 1,
			claim_occurrence = ? WHERE id = ? AND revision = ? AND claim_epoch = ?`,
			me, stored(d.Occurrence), id, sch.Revision, sch.Claim.Epoch)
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
			Due: d, Target: sch.Target, PendingSession: sch.PendingSession, Title: sch.Title, Prompt: sch.Prompt,
			Author: sch.Author, Creator: sch.Creator, Takeover: takeover}
		return nil
	})
	return l, err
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
// and its state (enqueued after a send; skipped when expire_after passed).
type Receipt struct {
	TargetSession string
	State         DeliveryState
}

// Record is step 6 of firing: after the send is durable, one transaction
// guarded by l's claim epoch inserts the delivery row, moves next_at to the
// next occurrence (or ends the schedule), clears the claim and prunes the
// history. A stale epoch changes nothing and is schedule/stale-claim: the
// instance that took over records instead, so there is one row.
func (s *Store) Record(ctx context.Context, l Lease, r Receipt, now time.Time) (Delivery, error) {
	if r.State == "" {
		r.State = DeliveryEnqueued
	}
	if l.Due.Expired {
		r.State = DeliverySkipped
	}
	d := Delivery{Schedule: l.Schedule, Occurrence: l.Occurrence, MessageID: l.MessageID, TargetSession: r.TargetSession,
		State: r.State, Missed: l.Due.Missed, LateBy: l.Due.LateBy, DeliveredAt: caltime.Stored(now), Prompt: l.Prompt}
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		sch, err := s.fenced(ctx, tx, l)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schedule_deliveries (schedule_id, occurrence, message_id,
			target_session, state, missed, late_by, delivered_at, prompt) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			l.Schedule, stored(d.Occurrence), d.MessageID, d.TargetSession, string(d.State), d.Missed,
			d.LateBy.Milliseconds(), stored(d.DeliveredAt), d.Prompt); err != nil {
			return err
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
		case next.IsZero():
			status, reason = StatusEnded, "completed"
		}
		pending := sch.PendingSession
		if sch.Target.Kind == TargetNewOnce && pending == "" {
			pending = r.TargetSession
		}
		if _, err := tx.ExecContext(ctx, `UPDATE schedules SET next_at = ?, status = ?, status_reason = ?,
			claim_instance = '', claim_occurrence = '', attempts = 0, retry_at = NULL, pending_session = ?,
			updated_at = ? WHERE id = ? AND claim_epoch = ?`,
			nullable(next), string(status), reason, pending, stored(now), l.Schedule, l.Epoch); err != nil {
			return err
		}
		if _, err := bump(ctx, tx); err != nil {
			return err
		}
		return s.prune(ctx, tx, l.Schedule, d.MessageID, now)
	})
	return d, err
}

// prune bounds a schedule's history to deliveryHistoryRecords rows and
// deliveryHistoryDays days, always keeping latest.
func (s *Store) prune(ctx context.Context, tx *sql.Tx, id ID, latest string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM schedule_deliveries WHERE schedule_id = ? AND message_id <> ?
		AND message_id NOT IN (SELECT message_id FROM schedule_deliveries WHERE schedule_id = ?
		ORDER BY delivered_at DESC, occurrence DESC LIMIT ?)`, id, latest, id, s.cfg.DeliveryHistoryRecords); err != nil {
		return err
	}
	cut := now.Add(-time.Duration(s.cfg.DeliveryHistoryDays) * 24 * time.Hour)
	_, err := tx.ExecContext(ctx, `DELETE FROM schedule_deliveries WHERE schedule_id = ? AND message_id <> ?
		AND delivered_at < ?`, id, latest, stored(cut))
	return err
}

// Fail releases l after a delivery that did not happen: attempts grows and the
// occurrence is due again at retry_at by retryBackoff, under the same message
// id; after maxDeliveryAttempts the schedule is paused with delivery-failed.
// A stale epoch is schedule/stale-claim.
func (s *Store) Fail(ctx context.Context, l Lease, now time.Time) (Schedule, error) {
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
// epoch is schedule/stale-claim.
func (s *Store) Abandon(ctx context.Context, l Lease, reason string, now time.Time) error {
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

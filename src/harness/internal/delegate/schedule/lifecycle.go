package schedule

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// MarkRan moves the enqueued delivery of messageID to ran: a turn claimed
// its message. False when no enqueued delivery has that id.
func (s *Store) MarkRan(ctx context.Context, messageID string) (bool, error) {
	var ok bool
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE schedule_deliveries SET state = 'ran'
			WHERE message_id = ? AND state = 'enqueued'`, messageID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if ok = n == 1; err != nil || !ok {
			return err
		}
		_, err = bump(ctx, tx)
		return err
	})
	return ok, err
}

// MarkDiscarded moves the enqueued or ran delivery of messageID to discarded
// with cause. A discard by disposal (agent.CauseUnadmitted: a turn claimed the
// message and ended before it ran) makes the occurrence due again under
// generation+1, so its next send has a new message id the inbox admits; one
// that ended the schedule (a one-shot) reopens it. Any other cause (a
// withdrawal, a retraction) settles the occurrence. False when the delivery
// was already settled: a second report changes nothing.
func (s *Store) MarkDiscarded(ctx context.Context, messageID, cause string, now time.Time) (bool, error) {
	var ok bool
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		var id ID
		var occ string
		err := tx.QueryRowContext(ctx, `UPDATE schedule_deliveries SET state = 'discarded', cause = ?
			WHERE message_id = ? AND state IN ('enqueued', 'ran') RETURNING schedule_id, occurrence`,
			cause, messageID).Scan(&id, &occ)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ok = true
		if cause == agent.CauseUnadmitted {
			if _, err := tx.ExecContext(ctx, `UPDATE schedules SET generation = generation + 1,
				next_at = CASE WHEN next_at IS NULL OR next_at > ? THEN ? ELSE next_at END,
				status = CASE WHEN status = 'ended' AND status_reason = 'completed' THEN 'active' ELSE status END,
				status_reason = CASE WHEN status = 'ended' AND status_reason = 'completed' THEN '' ELSE status_reason END,
				updated_at = ? WHERE id = ? AND status IN ('active', 'ended')`, occ, occ, stored(now), id); err != nil {
				return err
			}
		}
		_, err = bump(ctx, tx)
		return err
	})
	return ok, err
}

// enqueued is the deliveries of id whose message waits in its target's inbox.
func (s *Store) enqueued(ctx context.Context, id ID) ([]Delivery, error) {
	var out []Delivery
	err := s.home.ReadTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT message_id, target_session FROM schedule_deliveries
			WHERE schedule_id = ? AND state = 'enqueued'`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			d := Delivery{Schedule: id, State: DeliveryEnqueued}
			if err := rows.Scan(&d.MessageID, &d.TargetSession); err != nil {
				return err
			}
			out = append(out, d)
		}
		return rows.Err()
	})
	return out, err
}

// Withdrawer is a Deliverer that can take a queued message back.
type Withdrawer interface {
	// Withdraw discards the queued message id from session's inbox; false
	// when it is not queued there (claimed, gone, or the session is gone).
	Withdraw(ctx context.Context, session, id string) (bool, error)
}

// Edit is Store.Edit that also retracts: a pause or a delete withdraws the
// schedule's messages still queued in their targets' inboxes (marked
// discarded with agent.CauseWithdrawn) and reports how many it withdrew. A
// message a turn already claimed runs.
func (s *Service) Edit(ctx context.Context, by Caller, r EditRequest) (Schedule, int, error) {
	var queued []Delivery
	if r.Action == ActionPause || r.Action == ActionDelete {
		var err error
		if queued, err = s.store.enqueued(ctx, r.ID); err != nil {
			return Schedule{}, 0, &Error{Code: CodeUnavailable, Msg: err.Error(), Err: err}
		}
	}
	sch, err := s.store.Edit(ctx, by, r)
	if err != nil {
		return sch, 0, err
	}
	defer s.Wake()
	w, ok := s.to.(Withdrawer)
	if !ok {
		return sch, 0, nil
	}
	n := 0
	for _, d := range queued {
		took, err := w.Withdraw(ctx, d.TargetSession, d.MessageID)
		if err != nil {
			slog.Warn("schedule: retracting a queued occurrence", "schedule", r.ID, "message", d.MessageID, "err", err)
			continue
		}
		if took {
			n++
			if r.Action != ActionDelete {
				_, _ = s.store.MarkDiscarded(ctx, d.MessageID, agent.CauseWithdrawn, s.store.Now())
			}
		}
	}
	return sch, n, nil
}

// Observe follows in, the inbox of an agent this process runs: a claimed
// schedule message marks its delivery ran, and one found discarded when the
// inbox opened (its turn ended before it ran) marks it discarded, due again
// under the next generation. stop ends the claim watch.
func (s *Service) Observe(ctx context.Context, in *agent.Inbox) (stop func()) {
	requeued := false
	for _, d := range in.Discarded() {
		if d.Message.Source != SourceSchedule {
			continue
		}
		ok, err := s.store.MarkDiscarded(ctx, d.Message.ID, d.Cause, s.store.Now())
		if err != nil {
			slog.Warn("schedule: recording a discarded occurrence", "message", d.Message.ID, "err", err)
		}
		requeued = requeued || ok
	}
	if requeued {
		s.Wake()
	}
	return in.OnClaim(func(ms []agent.InboxMessage) {
		for _, m := range ms {
			if m.Source != SourceSchedule {
				continue
			}
			if _, err := s.store.MarkRan(context.WithoutCancel(ctx), m.ID); err != nil {
				slog.Warn("schedule: recording a claimed occurrence", "message", m.ID, "err", err)
			}
		}
	})
}

// Withdraw implements Withdrawer: through the live agent's inbox, or under
// the stored session's lease.
func (d *SessionDeliverer) Withdraw(ctx context.Context, id, msg string) (bool, error) {
	if d.Agents != nil {
		if ag, ok := d.Agents.Get(session.ID(id)); ok {
			in, ok := agent.InboxOf(ag)
			if !ok {
				return false, nil
			}
			return withdrawn(in.Withdraw(ctx, msg))
		}
	}
	h, err := d.open(ctx, id, false)
	if errors.Is(err, ErrTargetMissing) || errors.Is(err, ErrTargetArchived) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	in, err := agent.OpenInbox(ctx, h)
	took := false
	if err == nil {
		took, err = withdrawn(in.Withdraw(ctx, msg))
	}
	if cerr := h.Close(context.WithoutCancel(ctx)); err == nil {
		err = cerr
	}
	return took, err
}

func withdrawn(err error) (bool, error) {
	if errors.Is(err, agent.ErrNotQueued) {
		return false, nil
	}
	return err == nil, err
}

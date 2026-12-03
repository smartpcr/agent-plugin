package schedule

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
)

// MarkRan moves the enqueued delivery of messageID to ran: a turn claimed
// its message. The message is durable before its receipt, so a turn may claim
// it first: the row is then written as ran and Record completes it. False
// when the delivery was already settled.
func (s *Store) MarkRan(ctx context.Context, messageID string) (bool, error) {
	var ok bool
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE schedule_deliveries SET state = 'ran'
			WHERE message_id = ? AND state = 'enqueued'`, messageID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if ok = n == 1; !ok {
			if _, _, ok, err = early(ctx, tx, messageID, DeliveryRan, "", s.Now()); err != nil || !ok {
				return err
			}
		}
		_, err = bump(ctx, tx)
		return err
	})
	return ok, err
}

// MarkAdmitted settles the outstanding delivery of messageID: a turn admitted
// its message to the target's log, so no disposal can discard it any more and
// its row is history, pruned to the bounds. An enqueued row moves to ran.
// False when the delivery was not outstanding.
func (s *Store) MarkAdmitted(ctx context.Context, messageID string) (bool, error) {
	var ok bool
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE schedule_deliveries SET state = 'ran', waiting = ''
			WHERE message_id = ? AND waiting = 'open'`, messageID)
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

// outstanding is the message ids of every outstanding delivery.
func (s *Store) outstanding(ctx context.Context) ([]string, error) {
	var out []string
	err := s.home.ReadTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT message_id FROM schedule_deliveries WHERE waiting = 'open'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}

// MarkDiscarded moves the enqueued or ran delivery of messageID to discarded
// with cause (written ahead of its receipt, as MarkRan). A discard by disposal
// (agent.CauseUnadmitted: a turn claimed the message and ended before it ran)
// makes that occurrence due once more under generation+1, so its next send
// has a new message id the inbox admits: the row keeps the occurrence as its
// claim occurrence with retry_at now, so a recovery after later boundaries
// retries the discarded occurrence itself, not the latest one, and the
// reserved session is reused. One that ended the schedule (a one-shot)
// reopens it. While the occurrence's own claim is in flight, Record does
// this. Any other cause (a withdrawal, a retraction) settles the occurrence.
// False when the delivery was already settled: a second report changes
// nothing.
func (s *Store) MarkDiscarded(ctx context.Context, messageID, cause string, now time.Time) (bool, error) {
	var ok bool
	err := s.home.WriteTx(ctx, func(tx *sql.Tx) error {
		var id ID
		var occ, target string
		err := tx.QueryRowContext(ctx, `UPDATE schedule_deliveries SET state = 'discarded', cause = ?, waiting = ''
			WHERE message_id = ? AND state IN ('enqueued', 'ran') RETURNING schedule_id, occurrence, target_session`,
			cause, messageID).Scan(&id, &occ, &target)
		if errors.Is(err, sql.ErrNoRows) {
			id, occ, ok, err = early(ctx, tx, messageID, DeliveryDiscarded, cause, now)
			if err != nil || !ok {
				return err
			}
		} else if err != nil {
			return err
		}
		ok = true
		if cause == agent.CauseUnadmitted {
			if err := redeliver(ctx, tx, id, occ, target, messageID, now); err != nil {
				return err
			}
		}
		_, err = bump(ctx, tx)
		return err
	})
	return ok, err
}

// redeliver makes occurrence occ of id, whose message messageID a disposal
// discarded, due once more under the next generation. With no claim in
// flight (or one parked on occ itself) the row is armed now; while occ's own
// claim is in flight only the generation moves, and Record arms it; while a
// claim of another occurrence is in flight the delivery row is parked
// (waiting = 'redeliver'), so that claim's receipt arms it and its newer
// occurrence is not overwritten.
func redeliver(ctx context.Context, tx *sql.Tx, id ID, occ, target, messageID string, now time.Time) error {
	res, err := tx.ExecContext(ctx, `UPDATE schedules SET generation = generation + 1, attempts = 0,
		claim_occurrence = ?1, retry_at = ?2,
		pending_session = CASE WHEN ?3 <> '' AND json_extract(target, '$.kind') IN ('new', 'new_once')
			THEN ?3 ELSE pending_session END,
		status = CASE WHEN status = 'ended' AND status_reason = 'completed' THEN 'active' ELSE status END,
		status_reason = CASE WHEN status = 'ended' AND status_reason = 'completed' THEN '' ELSE status_reason END,
		updated_at = ?2 WHERE id = ?4 AND claim_instance = '' AND claim_occurrence IN ('', ?1)
		AND status IN ('active', 'ended')`,
		occ, stored(now), target, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	if res, err = tx.ExecContext(ctx, `UPDATE schedules SET generation = generation + 1
		WHERE id = ? AND claim_instance <> '' AND claim_occurrence = ?`, id, occ); err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 1 {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE schedule_deliveries SET waiting = 'redeliver' WHERE message_id = ?
		AND EXISTS (SELECT 1 FROM schedules WHERE id = ? AND status = 'active')`, messageID, id)
	return err
}

// early writes the delivery row of a schedule message whose outcome arrived
// before its receipt; false when messageID is not a schedule message id or is
// not the message of its schedule's claim in flight (occurrence and
// generation), or the row exists. An outcome replayed after its row was
// pruned (an inbox reports its discards on every open) so writes nothing.
func early(ctx context.Context, tx *sql.Tx, messageID string, state DeliveryState, cause string, now time.Time) (ID, string, bool, error) {
	rest, ok := strings.CutPrefix(messageID, "sch:")
	i, j := strings.IndexByte(rest, ':'), strings.LastIndexByte(rest, ':')
	if !ok || i <= 0 || j <= i {
		return "", "", false, nil
	}
	id, occ := ID(rest[:i]), rest[i+1:j]
	gen, err := strconv.Atoi(rest[j+1:])
	if err != nil {
		return "", "", false, nil
	}
	// A claimed (ran) row is outstanding until admitted or discarded; Record
	// keeps whatever settlement reached it first.
	waiting := map[DeliveryState]string{DeliveryRan: "open"}[state]
	res, err := tx.ExecContext(ctx, `INSERT INTO schedule_deliveries (schedule_id, occurrence, message_id, state,
		cause, delivered_at, waiting) SELECT ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM schedules WHERE id = ?
		AND claim_instance <> '' AND claim_occurrence = ? AND generation = ?)
		ON CONFLICT DO NOTHING`, id, occ, messageID, string(state), cause, stored(now), waiting, id, occ, gen)
	if err != nil {
		return "", "", false, err
	}
	n, err := res.RowsAffected()
	return id, occ, n == 1, err
}

// previous is the latest delivery of id to target that was sent (not
// skipped): its message id and state; "" when there is none.
func (s *Store) previous(ctx context.Context, id ID, target string) (string, DeliveryState, error) {
	var msg, state string
	err := s.home.ReadTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT message_id, state FROM schedule_deliveries
			WHERE schedule_id = ? AND target_session = ? AND state <> 'skipped'
			ORDER BY delivered_at DESC, occurrence DESC LIMIT 1`, id, target).Scan(&msg, &state)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	return msg, DeliveryState(state), err
}

// Running implements Coalescer for the agents this process runs: the
// target's live agent still holds the message queued, or the turn that
// consumed it is the agent's open turn and is still running. A target not
// live here is never running.
func (d *SessionDeliverer) Running(_ context.Context, id, msg string, consuming bool) bool {
	if d.Agents == nil {
		return false
	}
	ag, ok := d.Agents.Get(session.ID(id))
	if !ok {
		return false
	}
	if in, ok := agent.InboxOf(ag); ok {
		for _, l := range []agent.List{agent.ListNextTurn, agent.ListNextStep} {
			for _, m := range in.Pending(l) {
				if m.ID == msg {
					return true
				}
			}
		}
	}
	return consuming && ag.Status() == agent.StatusRunning
}

// turns follows the inboxes Observe watches: which schedule messages the
// open turn of each consumed. A claim of a next-turn message opens a new
// turn, so a schedule message stops counting as running once another turn
// (a human's, say) starts, not only when the agent parks.
type turns struct {
	mu    sync.Mutex
	lists map[string]agent.List     // message id -> the list it was sent on
	open  map[*agent.Inbox][]string // the schedule messages the open turn consumed
	by    map[string]*agent.Inbox   // schedule message id -> the inbox whose open turn consumed it
}

func newTurns() *turns {
	return &turns{lists: map[string]agent.List{}, open: map[*agent.Inbox][]string{}, by: map[string]*agent.Inbox{}}
}

func (t *turns) sent(l agent.List, m agent.InboxMessage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lists[m.ID] = l
}

// claimed records the schedule messages ms of in's claim; a claim that opens
// a new turn ends the previous one and returns what that turn consumed.
func (t *turns) claimed(in *agent.Inbox, ms []agent.InboxMessage) (ended []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, m := range ms {
		// An unknown list is taken as a new turn, as tools.Turns does.
		if l, known := t.lists[m.ID]; !known || l == agent.ListNextTurn {
			ended = t.endLocked(in)
			break
		}
	}
	for _, m := range ms {
		delete(t.lists, m.ID)
		if m.Source == SourceSchedule {
			t.open[in] = append(t.open[in], m.ID)
			t.by[m.ID] = in
		}
	}
	return ended
}

func (t *turns) endLocked(in *agent.Inbox) []string {
	ids := t.open[in]
	for _, id := range ids {
		delete(t.by, id)
	}
	delete(t.open, in)
	return ids
}

func (t *turns) forget(in *agent.Inbox) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.endLocked(in)
}

// consuming: the open turn of an inbox this process watches consumed msg.
func (t *turns) consuming(msg string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.by[msg]
	return ok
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
// under the next generation. An outstanding delivery whose message a turn
// admitted is settled (MarkAdmitted): at open, and when its consuming turn
// ends (the next turn opens, or the watch stops after the driver closed). A
// claimed message not admitted stays outstanding until a reopen reports it
// discarded. stop ends the claim watch.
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
	if ids, err := s.store.outstanding(ctx); err != nil {
		slog.Warn("schedule: reading outstanding deliveries", "err", err)
	} else {
		s.admitted(ctx, in, ids)
	}
	for _, l := range []agent.List{agent.ListNextTurn, agent.ListNextStep} {
		for _, m := range in.Pending(l) {
			s.turns.sent(l, m)
		}
	}
	stopSend := in.OnSend(s.turns.sent)
	stopClaim := in.OnClaim(func(ms []agent.InboxMessage) {
		ended := s.turns.claimed(in, ms)
		for _, m := range ms {
			if m.Source != SourceSchedule {
				continue
			}
			if _, err := s.store.MarkRan(context.WithoutCancel(ctx), m.ID); err != nil {
				slog.Warn("schedule: recording a claimed occurrence", "message", m.ID, "err", err)
			}
		}
		s.admitted(context.WithoutCancel(ctx), in, ended)
	})
	return func() {
		stopSend()
		stopClaim()
		s.admitted(context.WithoutCancel(ctx), in, s.turns.forget(in))
	}
}

// admitted marks admitted each of ids that in's log shows a turn admitted.
func (s *Service) admitted(ctx context.Context, in *agent.Inbox, ids []string) {
	for _, id := range ids {
		ok, err := in.Admitted(ctx, id)
		if err == nil && ok {
			_, err = s.store.MarkAdmitted(ctx, id)
		}
		if err != nil {
			slog.Warn("schedule: settling an admitted occurrence", "message", id, "err", err)
		}
	}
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

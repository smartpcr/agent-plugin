package local

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// Sessions finds the live session a job's events go to; session.Service is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// WithSessions journals every job's start and end to its owner's session
// (DH-D-JOBS-2). Without it the registry keeps no durable record.
func WithSessions(s Sessions) Option { return func(r *Registry) { r.sessions = s } }

// JobLog is a session the journal and the resume closer use.
type JobLog interface {
	Append(ctx context.Context, d event.Draft) (event.Receipt, error)
	Len() event.Offset
	Read(ctx context.Context, from event.Offset, limit int, opts ...session.ReadOption) ([]event.Event, error)
}

func (r *Registry) logOf(owner agent.Ref) (session.Session, bool) {
	if r.sessions == nil {
		return nil, false
	}
	return r.sessions.Get(owner.Session)
}

// journalRegistered appends job/registered. A failure is logged and never
// refuses or blocks the job.
func (r *Registry) journalRegistered(j *job) {
	s, ok := r.logOf(j.spec.Owner)
	if !ok {
		return
	}
	d, err := jobs.RegisteredType.Draft(jobs.Registered{JobID: j.id, Owner: j.spec.Owner.String(), Kind: j.spec.Kind,
		Label: j.spec.Label, ToolCall: j.spec.ToolCall})
	if err == nil {
		_, err = s.Append(context.Background(), d)
	}
	if err != nil {
		slog.Error("jobs: append job/registered failed", "job", j.id, "err", err)
	}
}

// journalSettled appends job/settled. A failure is logged and never blocks
// the settlement; the resume closer ends such a job with host-exit later.
func (r *Registry) journalSettled(j *job, st jobs.Settlement) {
	s, ok := r.logOf(j.spec.Owner)
	if !ok {
		return
	}
	if err := appendSettled(s, jobs.SettledOf(j.id, st)); err != nil {
		slog.Error("jobs: append job/settled failed", "job", j.id, "err", err)
	}
}

func appendSettled(log JobLog, s jobs.Settled) error {
	d, err := jobs.SettledType.Draft(s)
	if err == nil {
		_, err = log.Append(context.Background(), d)
	}
	if err != nil {
		return fmt.Errorf("jobs: append job/settled: %w", err)
	}
	return nil
}

// HostExit is the settlement the resume closer writes for a job whose host died.
func HostExit(id jobs.ID) jobs.Settled {
	return jobs.Settled{JobID: id, Status: jobs.StatusFailed, Cause: jobs.CauseHostExit, Reason: "host-exit",
		Detail: "the host exited before the job settled"}
}

// OpenJobs is every job/registered of log with no job/settled, in log order.
func OpenJobs(ctx context.Context, log JobLog) ([]jobs.ID, error) {
	var open []jobs.ID
	settled := map[jobs.ID]bool{}
	const page = 256
	for from, n := event.Offset(0), log.Len(); from < n; from += page {
		evs, err := log.Read(ctx, from, page)
		if err != nil {
			return nil, err
		}
		for _, ev := range evs {
			switch ev.Type() {
			case jobs.RegisteredType.Name():
				if v, err := jobs.RegisteredType.As(ev); err == nil {
					open = append(open, v.JobID)
				}
			case jobs.SettledType.Name():
				if v, err := jobs.SettledType.As(ev); err == nil {
					settled[v.JobID] = true
				}
			}
		}
	}
	out := open[:0]
	for _, id := range open {
		if !settled[id] {
			out = append(out, id)
			settled[id] = true
		}
	}
	return out, nil
}

// The live host retries a notice group the log or inbox refused: first after
// noticeRetryFirst, doubling up to noticeRetryMost. A group whose job holds
// no admission slot (no resume can tell it) is retried noticeRetryUnheld times.
const (
	noticeRetryFirst  = time.Second
	noticeRetryMost   = time.Minute
	noticeRetryUnheld = 5
)

// endJournal appends j's job/settled; when a notice is due the two are one
// log group. A group the log refuses is retried by this host (retryNotice).
// While the job's job/registered is in the log it stays open with its notice
// owed, holding its admission slot until a retry or the closer of a later
// resume writes both (or host-exit and its notice on another host): a
// completion is never settled in the log yet untold. A job no resume can
// find (no log, or job/registered missing) is retried without holding a slot.
func (r *Registry) endJournal(j *job, v jobs.View, awaited, ownerKilled bool) {
	if !r.noticeDue(v, awaited, ownerKilled) {
		r.journalSettled(j, *v.Settled)
		return
	}
	var also []event.Draft
	if _, ok := r.logOf(j.spec.Owner); ok {
		d, err := jobs.SettledType.Draft(jobs.SettledOf(j.id, *v.Settled))
		if err != nil {
			slog.Error("jobs: job/settled draft", "job", j.id, "err", err)
			return
		}
		also = append(also, d)
	}
	sent, err := r.sendNotice(j, v, nil, also...)
	switch {
	case err != nil:
		held := r.resumable(j)
		if held {
			r.mu.Lock()
			j.noticeOwed = true
			r.mu.Unlock()
		}
		slog.Error("jobs: job/settled and its notice not appended; retrying", "job", j.id, "owed", held, "err", err)
		r.retryNotice(j, held, 1, noticeRetryFirst)
	case !sent:
		r.journalSettled(j, *v.Settled)
	}
}

// resumable reports whether a resume closer can find j: its owner has a log
// holding j's job/registered. A log that cannot be read counts as holding it.
// It reads the whole log, but only on the refused-group path.
func (r *Registry) resumable(j *job) bool {
	s, ok := r.logOf(j.spec.Owner)
	if !ok {
		return false
	}
	ctx := context.Background()
	const page = 256
	for from, n := event.Offset(0), s.Len(); from < n; from += page {
		evs, err := s.Read(ctx, from, page)
		if err != nil {
			return true
		}
		for _, ev := range evs {
			if ev.Type() != jobs.RegisteredType.Name() {
				continue
			}
			if v, err := jobs.RegisteredType.As(ev); err == nil && v.JobID == j.id {
				return true
			}
		}
	}
	return false
}

// retryNotice schedules attempt n of j's refused notice group after d.
func (r *Registry) retryNotice(j *job, held bool, n int, d time.Duration) {
	r.clock.AfterFunc(d, func() { r.redeliver(j, held, n, d) })
}

// redeliver resends j's notice (with its job/settled when held). It stops
// once the registry closed, the record is gone, or a resume closer already
// paid the owed notice. Sent, an owed notice frees its admission slot; with
// no live owner to tell, it stays owed for the next incarnation's closer.
func (r *Registry) redeliver(j *job, held bool, n int, d time.Duration) {
	r.mu.Lock()
	gone := r.closed || r.jobs[j.id] != j || (held && !j.noticeOwed)
	var v jobs.View
	if !gone {
		v = j.viewLocked()
	}
	r.mu.Unlock()
	if gone || v.Settled == nil {
		return
	}
	var also []event.Draft
	if held {
		if _, ok := r.logOf(j.spec.Owner); ok {
			dr, err := jobs.SettledType.Draft(jobs.SettledOf(j.id, *v.Settled))
			if err != nil {
				slog.Error("jobs: job/settled draft", "job", j.id, "err", err)
				return
			}
			also = append(also, dr)
		}
	}
	sent, err := r.sendNotice(j, v, nil, also...)
	switch {
	case err != nil:
		if !held && n >= noticeRetryUnheld {
			slog.Error("jobs: notice not delivered; giving up", "job", j.id, "attempts", n, "err", err)
			return
		}
		r.retryNotice(j, held, n+1, min(2*d, noticeRetryMost))
		return
	case !sent && held:
		return
	}
	if held {
		r.mu.Lock()
		j.noticeOwed = false
		r.pruneLocked(j.spec.Owner.Session)
		r.mu.Unlock()
	}
}

// CloseOnResume appends one job/settled for each job log leaves open, so a
// session opened after a crash shows every job ended (DH-D-JOBS-2, M4-C-10).
// A job this registry still holds settled (its own append failed) gets its
// real settlement; any other gets host-exit. Running it twice appends nothing
// the second time. It returns the jobs it closed.
func (r *Registry) CloseOnResume(ctx context.Context, log JobLog) ([]jobs.Settled, error) {
	return r.closeOnResume(ctx, log, nil)
}

// closeOnResume is CloseOnResume that, given the owner's inbox in, also
// tells it: a job whose notice is owed gets its notice with its settlement,
// and the host-exit settlements go with their one notice, each as one group.
func (r *Registry) closeOnResume(ctx context.Context, log JobLog, in *agent.Inbox) ([]jobs.Settled, error) {
	open, err := OpenJobs(ctx, log)
	if err != nil {
		return nil, err
	}
	var closed, exited []jobs.Settled
	for _, id := range open {
		s := HostExit(id)
		r.mu.Lock()
		j, ok := r.jobs[id]
		running := ok && j.settled == nil
		owed := ok && j.noticeOwed && in != nil
		var v jobs.View
		if ok && j.settled != nil {
			s, v = jobs.SettledOf(id, *j.settled), j.viewLocked()
		}
		r.mu.Unlock()
		switch {
		case running:
			// Still running in this host: its own settlement will be written.
			continue
		case owed:
			d, err := jobs.SettledType.Draft(s)
			if err != nil {
				return closed, err
			}
			sent, err := r.sendNotice(j, v, in, d)
			if err != nil {
				return closed, err
			}
			r.mu.Lock()
			j.noticeOwed = false
			// Leaving the owed backlog frees an admission slot, so the record
			// becomes a retention candidate in the same step (pruneLocked spares
			// it while its subscribers still run).
			r.pruneLocked(j.spec.Owner.Session)
			r.mu.Unlock()
			if sent {
				closed = append(closed, s)
				continue
			}
		case s.Cause == jobs.CauseHostExit && in != nil:
			exited = append(exited, s)
			continue
		}
		if err := appendSettled(log, s); err != nil {
			return closed, err
		}
		closed = append(closed, s)
	}
	if len(exited) > 0 {
		if err := r.sendHostExit(ctx, in, exited); err != nil {
			return closed, err
		}
		closed = append(closed, exited...)
	}
	return closed, nil
}

// sendHostExit appends the host-exit settlements with their one notice as one
// group: a crash keeps both or neither, and the next resume finds the same
// open jobs and sends the same notice id.
func (r *Registry) sendHostExit(ctx context.Context, in *agent.Inbox, exited []jobs.Settled) error {
	also := make([]event.Draft, 0, len(exited))
	for _, s := range exited {
		d, err := jobs.SettledType.Draft(s)
		if err != nil {
			return err
		}
		also = append(also, d)
	}
	m := agent.InboxMessage{ID: HostExitNoticeID(exited), Source: NoticeSource, Text: hostExitText(exited)}
	_, err := in.SendWith(ctx, r.wakeList(in), m, also...)
	if _, folded := in.Seen(m.ID); err == nil || folded {
		return nil
	}
	return fmt.Errorf("jobs: host-exit settlements and notice: %w", err)
}

// Bind runs the resume closer on every agent created under root (a new or a
// resumed incarnation) before it accepts input; a failed close fails the
// creation. While notices are on (Notify), the agent is told through its
// inbox. The handle unbinds.
func (r *Registry) Bind(root *cordis.Context) (*cordis.EffectHandle, error) {
	return agent.Created.On(root, func(_ *cordis.Context, n agent.CreatedNotice) error {
		s, ok := r.logOf(n.Agent.Ref())
		if !ok {
			return nil
		}
		var in *agent.Inbox
		if r.noticesOn() {
			in, _ = agent.InboxOf(n.Agent)
		}
		closed, err := r.closeOnResume(context.Background(), s, in)
		if len(closed) > 0 {
			slog.Info("jobs: closed jobs left open by an earlier host", "session", n.Agent.Ref().Session, "jobs", len(closed))
		}
		return err
	})
}

package local

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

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

// CloseOnResume appends one job/settled for each job log leaves open, so a
// session opened after a crash shows every job ended (DH-D-JOBS-2, M4-C-10).
// A job this registry still holds settled (its own append failed) gets its
// real settlement; any other gets host-exit. Running it twice appends nothing
// the second time. It returns the jobs it closed.
func (r *Registry) CloseOnResume(ctx context.Context, log JobLog) ([]jobs.Settled, error) {
	open, err := OpenJobs(ctx, log)
	if err != nil {
		return nil, err
	}
	var closed []jobs.Settled
	for _, id := range open {
		s := HostExit(id)
		r.mu.Lock()
		j, ok := r.jobs[id]
		running := ok && j.settled == nil
		if ok && j.settled != nil {
			s = jobs.SettledOf(id, *j.settled)
		}
		r.mu.Unlock()
		if running {
			// Still running in this host: its own settlement will be written.
			continue
		}
		if err := appendSettled(log, s); err != nil {
			return closed, err
		}
		closed = append(closed, s)
	}
	return closed, nil
}

// Bind runs CloseOnResume on every agent created under root (a new or a
// resumed incarnation) before it accepts input; a failed close fails the
// creation. The handle unbinds.
func (r *Registry) Bind(root *cordis.Context) (*cordis.EffectHandle, error) {
	return agent.Created.On(root, func(_ *cordis.Context, n agent.CreatedNotice) error {
		s, ok := r.logOf(n.Agent.Ref())
		if !ok {
			return nil
		}
		closed, err := r.CloseOnResume(context.Background(), s)
		if len(closed) > 0 {
			slog.Info("jobs: closed jobs left open by an earlier host", "session", n.Agent.Ref().Session, "jobs", len(closed))
			r.noticeHostExit(n.Agent, closed)
		}
		return err
	})
}

// noticeHostExit queues one notice for the jobs a resume closed with
// host-exit; the inbox refuses its id a second time.
func (r *Registry) noticeHostExit(a agent.Agent, closed []jobs.Settled) {
	var exited []jobs.Settled
	for _, s := range closed {
		if s.Cause == jobs.CauseHostExit {
			exited = append(exited, s)
		}
	}
	in, ok := agent.InboxOf(a)
	if len(exited) == 0 || !ok {
		return
	}
	m := agent.InboxMessage{ID: HostExitNoticeID(exited), Source: NoticeSource, Text: hostExitText(exited)}
	if _, err := in.Send(context.Background(), agent.ListNextTurn, m); err != nil && !errors.Is(err, agent.ErrDuplicateMessage) {
		slog.Error("jobs: host-exit notice not delivered", "session", a.Ref().Session, "err", err)
	}
}

package local

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// NoticeSource is the inbox source kind of a job's notices.
const NoticeSource = "job"

// DefaultInlineOutputBytes is the most output a notice carries inline.
const DefaultInlineOutputBytes = 2048

// NoticeID is the inbox id of job id's job-finished notice: the inbox refuses
// a second send of it, so the model is told at most once, also across hosts.
func NoticeID(id jobs.ID) string { return "job-finished:" + string(id) }

// HostExitNoticeID is the id of the one notice of a resume that closed
// closed; the first job's id names it, since a job is closed only once.
func HostExitNoticeID(closed []jobs.Settled) string {
	return "jobs-host-exit:" + string(closed[0].JobID)
}

// The completion deliveries (jobs-schedule-goal-plan.md sec. 6.2).
const (
	// DeliveryWakeup: a notice wakes the owner while its wake budget lasts.
	DeliveryWakeup = "wakeup"
	// DeliveryQuiet: a notice is always injected, never opens a turn.
	DeliveryQuiet = "quiet"
)

// DefaultMaxConsecutiveWakes and DefaultWakeRefillInterval are the wake
// budget's defaults (DH-ADR-JOBS-3); recommended, not confirmed (sec. 10).
const (
	DefaultMaxConsecutiveWakes = 50
	DefaultWakeRefillInterval  = 10 * time.Minute
)

// noticeState is the registry's notice state. It lives with the registry, not
// with a Notify handle, so a notice queued before a reload of the notifier
// still commits its read when a turn claims it (sec. 6.4).
type noticeState struct {
	mu     sync.Mutex
	on     int
	tokens map[string]jobs.Token // by notice id: the read committed at claim
	hooked map[*agent.Inbox]func()
	wakes  map[*agent.Inbox]*bucket // by owner inbox
}

// bucket is one owner's wake budget: left wakes, refilled one per interval
// since at.
type bucket struct {
	left int
	at   time.Time
}

// Notify turns on job-finished notices while its handle lives (DH-D-JOBS-3).
// The model is told, through the owner's inbox, when a job finishes; a
// settlement that released a live Wait, a job the owner killed, and causes
// teardown and host-exit (told once on resume by Bind) are skipped. A notice
// carries the unread output when all of it fits Config.InlineOutputBytes and
// the job's OutputLimit; that read is committed when a turn claims the notice,
// so a discarded notice commits nothing and job_output still returns it. The
// notice and the job/settled record are one log group (sendNotice).
func (r *Registry) Notify(owner *cordis.Context) (*cordis.EffectHandle, error) {
	return owner.Effect("jobs.notify", func() (cordis.Disposer, error) {
		r.nt.mu.Lock()
		r.nt.on++
		r.nt.mu.Unlock()
		return func() error {
			r.nt.mu.Lock()
			r.nt.on--
			r.nt.mu.Unlock()
			return nil
		}, nil
	})
}

func (r *Registry) noticesOn() bool {
	r.nt.mu.Lock()
	defer r.nt.mu.Unlock()
	return r.nt.on > 0
}

// noticeDue reports whether settlement v of a job is told to its owner.
func (r *Registry) noticeDue(v jobs.View, awaited, ownerKilled bool) bool {
	return r.noticesOn() && v.Settled != nil && !awaited && !ownerKilled &&
		v.Settled.Cause != jobs.CauseTeardown && v.Settled.Cause != jobs.CauseHostExit
}

// sendNotice queues j's job-finished notice on in (nil: the owner's inbox)
// with also (its job/settled) as one group, so a crash keeps both or neither.
// sent reports the group is in the log; false with no error means there is
// no one to tell (no owner, no inbox, already told); an error means the log
// refused the group and nothing of it was kept.
func (r *Registry) sendNotice(j *job, v jobs.View, in *agent.Inbox, also ...event.Draft) (sent bool, err error) {
	if in == nil {
		a, err := r.agents.Resolve(v.Owner)
		if err != nil {
			slog.Info("jobs: no owner to notify", "job", v.ID, "err", err)
			return false, nil
		}
		if in, _ = agent.InboxOf(a); in == nil {
			return false, nil
		}
	}
	rd, tok, err := r.Peek(v.ID, jobs.AgentCaller(v.Owner))
	if err != nil {
		return false, nil
	}
	limit := r.cfg.InlineOutputBytes
	if ol := j.spec.OutputLimit; ol > 0 {
		limit = min(limit, ol)
	}
	fits := rd.Gap == 0 && rd.To == v.Written && len(rd.Text) <= limit
	m := agent.InboxMessage{ID: NoticeID(v.ID), Source: NoticeSource, Text: noticeText(v, rd.Text, fits)}
	if fits && rd.To > rd.From {
		r.hook(in)
		r.nt.mu.Lock()
		r.nt.tokens[m.ID] = tok
		r.nt.mu.Unlock()
	}
	_, err = in.SendWith(context.Background(), r.wakeList(in), m, also...)
	if _, folded := in.Seen(m.ID); err == nil || folded {
		return true, nil // a failed flush leaves the group appended and folded
	}
	r.nt.mu.Lock()
	delete(r.nt.tokens, m.ID)
	r.nt.mu.Unlock()
	if errors.Is(err, agent.ErrDuplicateMessage) {
		return false, nil
	}
	return false, err
}

// wakeList is where the next notice to in goes: next-turn (a waking steer)
// while its owner's wake budget lasts, next-step (an injection that opens no
// turn) once it is spent or when delivery is quiet.
func (r *Registry) wakeList(in *agent.Inbox) agent.List {
	if r.cfg.CompletionDelivery == DeliveryQuiet {
		return agent.ListNextStep
	}
	most := *r.cfg.MaxConsecutiveWakes
	if most == 0 {
		return agent.ListNextTurn
	}
	r.hook(in)
	now := r.clock.Now()
	r.nt.mu.Lock()
	defer r.nt.mu.Unlock()
	b, ok := r.nt.wakes[in]
	if !ok {
		b = &bucket{left: most, at: now}
		r.nt.wakes[in] = b
	}
	if n := int(now.Sub(b.at) / r.cfg.WakeRefillInterval); n > 0 {
		b.left = min(most, b.left+n)
		b.at = b.at.Add(time.Duration(n) * r.cfg.WakeRefillInterval)
	}
	if b.left == 0 {
		slog.Info("jobs: wake budget spent; notice injected")
		return agent.ListNextStep
	}
	if b.left == most {
		b.at = now
	}
	b.left--
	return agent.ListNextTurn
}

// hook watches in's claims: a claimed notice commits its read, and a claimed
// user message restores the owner's wake budget in full.
func (r *Registry) hook(in *agent.Inbox) {
	r.nt.mu.Lock()
	defer r.nt.mu.Unlock()
	if _, ok := r.nt.hooked[in]; ok {
		return
	}
	r.nt.hooked[in] = in.OnClaim(func(ms []agent.InboxMessage) {
		for _, m := range ms {
			switch m.Source {
			case agent.SourceUser:
				r.nt.mu.Lock()
				if b, ok := r.nt.wakes[in]; ok {
					b.left = *r.cfg.MaxConsecutiveWakes
				}
				r.nt.mu.Unlock()
			case NoticeSource:
				r.nt.mu.Lock()
				tok, ok := r.nt.tokens[m.ID]
				delete(r.nt.tokens, m.ID)
				r.nt.mu.Unlock()
				if ok {
					// Stale when the model read the output meanwhile: nothing to commit.
					_ = r.Commit(tok.ID, tok)
				}
			}
		}
	})
}

// unhook removes every claim watch; Close calls it.
func (r *Registry) unhook() {
	r.nt.mu.Lock()
	defer r.nt.mu.Unlock()
	for in, stop := range r.nt.hooked {
		stop()
		delete(r.nt.hooked, in)
	}
}
func noticeText(v jobs.View, out []byte, inline bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Job %s (%s", v.ID, v.Kind)
	if v.Label != "" {
		fmt.Fprintf(&b, ": %s", v.Label)
	}
	fmt.Fprintf(&b, ") finished: %s", v.Settled.Status)
	if v.Settled.ExitCode != nil {
		fmt.Fprintf(&b, ", exit code %d", *v.Settled.ExitCode)
	}
	if v.Settled.Cause != "" {
		fmt.Fprintf(&b, ", cause %s", v.Settled.Cause)
	}
	if v.Settled.Detail != "" {
		fmt.Fprintf(&b, " (%s)", v.Settled.Detail)
	}
	b.WriteString(".")
	switch {
	case v.Unread == 0:
	case inline:
		fmt.Fprintf(&b, "\nOutput:\n%s", out)
	default:
		fmt.Fprintf(&b, "\nIt wrote %d bytes you have not read; read its output with job_output.", v.Unread)
	}
	return b.String()
}

// hostExitText is the one notice of a resume that closed jobs with host-exit.
func hostExitText(closed []jobs.Settled) string {
	ids := make([]string, 0, len(closed))
	for _, s := range closed {
		ids = append(ids, string(s.JobID))
	}
	return fmt.Sprintf("The host exited while %d job(s) ran; they were stopped and will not finish: %s.",
		len(closed), strings.Join(ids, ", "))
}

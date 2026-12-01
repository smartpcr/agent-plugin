package local

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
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

// Notify tells each owner's model, through its inbox, when one of its jobs
// finishes (DH-D-JOBS-3). It skips a settlement that released a live Wait, a
// job the owner killed, and causes teardown and host-exit (reported once on
// resume by Bind). A notice carries the unread output when all of it fits
// inline bytes (0 is DefaultInlineOutputBytes) and the job's OutputLimit; that
// read is committed when a turn claims the notice, so a discarded notice
// commits nothing and job_output still returns the output.
func (r *Registry) Notify(owner *cordis.Context, inline int) (*cordis.EffectHandle, error) {
	if inline <= 0 {
		inline = DefaultInlineOutputBytes
	}
	n := &notifier{r: r, inline: inline, tokens: map[string]jobs.Token{}, hooked: map[*agent.Inbox]func(){}}
	h, err := r.Subscribe(owner, jobs.Filter{}, n.settled)
	if err != nil {
		return nil, err
	}
	if _, err := owner.Effect("jobs.notify", func() (cordis.Disposer, error) {
		return func() error { n.unhook(); return nil }, nil
	}); err != nil {
		h.Dispose()
		return nil, err
	}
	return h, nil
}

type notifier struct {
	r      *Registry
	inline int

	mu     sync.Mutex
	tokens map[string]jobs.Token // by notice id: the read committed at claim
	hooked map[*agent.Inbox]func()
}

func (n *notifier) settled(ev jobs.Event) {
	v := ev.View
	if ev.Kind != jobs.EventSettled || v.Settled == nil || ev.Awaited || ev.OwnerKilled ||
		v.Settled.Cause == jobs.CauseTeardown || v.Settled.Cause == jobs.CauseHostExit {
		return
	}
	a, err := n.r.agents.Resolve(v.Owner)
	if err != nil {
		slog.Info("jobs: no owner to notify", "job", v.ID, "err", err)
		return
	}
	rd, tok, err := n.r.Peek(v.ID, jobs.AgentCaller(v.Owner))
	if err != nil {
		return
	}
	limit := n.inline
	if ol := n.r.outputLimit(v.ID); ol > 0 {
		limit = min(limit, ol)
	}
	fits := rd.Gap == 0 && rd.To == v.Written && len(rd.Text) <= limit
	m := agent.InboxMessage{ID: NoticeID(v.ID), Source: NoticeSource, Text: noticeText(v, rd.Text, fits)}
	if fits && rd.To > rd.From {
		if in, ok := agent.InboxOf(a); ok {
			n.hook(in)
			n.mu.Lock()
			n.tokens[m.ID] = tok
			n.mu.Unlock()
		}
	}
	if _, err := agent.Send(context.Background(), a, agent.ListNextTurn, m); err != nil {
		n.mu.Lock()
		delete(n.tokens, m.ID)
		n.mu.Unlock()
		if !errors.Is(err, agent.ErrDuplicateMessage) {
			slog.Error("jobs: notice not delivered", "job", v.ID, "err", err)
		}
	}
}

// hook commits a notice's read when a turn claims it.
func (n *notifier) hook(in *agent.Inbox) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.hooked[in]; ok {
		return
	}
	n.hooked[in] = in.OnClaim(func(ms []agent.InboxMessage) {
		for _, m := range ms {
			if m.Source != NoticeSource {
				continue
			}
			n.mu.Lock()
			tok, ok := n.tokens[m.ID]
			delete(n.tokens, m.ID)
			n.mu.Unlock()
			if ok {
				// Stale when the model read the output meanwhile: nothing to commit.
				_ = n.r.Commit(tok.ID, tok)
			}
		}
	})
}

func (n *notifier) unhook() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for in, stop := range n.hooked {
		stop()
		delete(n.hooked, in)
	}
}

func (r *Registry) outputLimit(id jobs.ID) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if j, ok := r.jobs[id]; ok {
		return j.spec.OutputLimit
	}
	return 0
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

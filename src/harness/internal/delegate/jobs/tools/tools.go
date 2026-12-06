// Package jobtools is tool.jobs (DH-D-JOBS-3): the model's controls over its
// own jobs, job_output, job_list and job_kill. job_output's wait is released
// by the job's settlement, its timeout or a user steer (delegate/steer).
package jobtools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/steer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// The model-facing names.
const (
	OutputName = "job_output"
	ListName   = "job_list"
	KillName   = "job_kill"
)

// Config is jobtools.Config (jobs-schedule-goal-plan.md sec. 6.2). The
// notice keys (completionDelivery, maxConsecutiveWakes, wakeRefillInterval,
// inlineOutputBytes) are the registry's: its notices outlive this component.
type Config struct {
	WaitTimeout    time.Duration `json:"waitTimeout,omitempty"`
	MaxWaitTimeout time.Duration `json:"maxWaitTimeout,omitempty"`
}

// The defaults; recommended, not confirmed by the owner (sec. 10).
const (
	DefaultWaitTimeout    = 30 * time.Second
	DefaultMaxWaitTimeout = 10 * time.Minute
	// MaxLabel is the most of a label job_list shows.
	MaxLabel = 120
)

func (c Config) withDefaults() Config {
	if c.WaitTimeout <= 0 {
		c.WaitTimeout = DefaultWaitTimeout
	}
	if c.MaxWaitTimeout <= 0 {
		c.MaxWaitTimeout = DefaultMaxWaitTimeout
	}
	c.WaitTimeout = min(c.WaitTimeout, c.MaxWaitTimeout)
	return c
}

// Inboxes finds the inbox of a calling agent, for the steer watch; nil when
// it keeps none (the wait is then released by settlement or timeout only).
type Inboxes func(agent.Ref) *agent.Inbox

// Set is the three tools over one registry.
type Set struct {
	reg     jobs.Registry
	cfg     Config
	inboxes Inboxes
	steer   *steer.Watches

	mu   sync.Mutex
	told map[jobs.ID]bool // jobs whose result a read has carried
}

// New is the tool set over reg; w is the shared steer watch.
func New(reg jobs.Registry, c Config, inboxes Inboxes, w *steer.Watches) *Set {
	return &Set{reg: reg, cfg: c.withDefaults(), inboxes: inboxes, steer: w, told: map[jobs.ID]bool{}}
}

// OutputIn is job_output's input.
type OutputIn struct {
	JobID string `json:"job_id"`
	// Wait blocks until the job settles, the timeout ends or the user steers.
	Wait bool `json:"wait,omitempty"`
	// TimeoutMs bounds the wait; 0 is the default, and it is clamped to the
	// maximum.
	TimeoutMs int `json:"timeout_ms,omitempty"`
}

// OutputOut is job_output's result.
type OutputOut struct {
	// Output is the text since the last read, then "[status: ...]".
	Output string `json:"output"`
	Status string `json:"status"`
	// Result is the job's settlement, carried by the first read after it.
	Result string `json:"result,omitempty"`
	// DroppedBytes is unread output the ring dropped before this read.
	DroppedBytes int64 `json:"dropped_bytes,omitempty"`
	TimedOut     bool  `json:"timed_out,omitempty"`
	Steered      bool  `json:"steered,omitempty"`
}

// ListOut is job_list's result: one line per job, "id kind status label".
type ListOut struct {
	Jobs string `json:"jobs"`
}

// KillIn is job_kill's input.
type KillIn struct {
	JobID  string `json:"job_id"`
	Reason string `json:"reason,omitempty"`
}

// KillOut is job_kill's snapshot.
type KillOut struct {
	Status         string `json:"status"`
	AlreadySettled bool   `json:"already_settled,omitempty"`
}

// WaitFor is the wait a job_output call asks for, clamped to MaxWaitTimeout.
func (s *Set) WaitFor(in OutputIn) time.Duration {
	if in.TimeoutMs <= 0 {
		return s.cfg.WaitTimeout
	}
	return min(time.Duration(in.TimeoutMs)*time.Millisecond, s.cfg.MaxWaitTimeout)
}

// Output is job_output's body: it consumes the unread output once.
func (s *Set) Output(ctx context.Context, in OutputIn, run tools.Run) (OutputOut, error) {
	id, c := jobs.ID(in.JobID), jobs.AgentCaller(run.Agent)
	v, err := s.reg.Get(id, c)
	if err != nil {
		return OutputOut{}, err
	}
	var out OutputOut
	if in.Wait && v.Settled == nil {
		out.TimedOut, out.Steered, err = s.wait(ctx, id, c, run.Agent, s.WaitFor(in))
		if err != nil {
			return OutputOut{}, err
		}
	}
	rd, tok, err := s.reg.Peek(id, c)
	if err != nil {
		return OutputOut{}, err
	}
	if err := s.reg.Commit(id, tok); err != nil && !errors.Is(err, jobs.ErrStaleToken) {
		return OutputOut{}, err
	}
	if v, err = s.reg.Get(id, c); err != nil {
		return OutputOut{}, err
	}
	// rd.Status was taken under the same lock as rd.Text, so a settlement
	// that lands after Peek is reported by the next read, never ahead of
	// output still unread. A settled job appends nothing more, so v.Written
	// is final whenever rd.Status is terminal.
	out.Status, out.DroppedBytes = string(rd.Status), rd.Gap
	text := string(rd.Text)
	if text == "" {
		text = "(no new output)\n"
	}
	switch {
	case !rd.Status.Terminal():
		out.Output = fmt.Sprintf("%s[status: %s]", text, rd.Status)
	case rd.To != v.Written || v.Settled == nil:
		out.Output = text + "[more output unread]"
	default:
		s.mu.Lock()
		first := !s.told[id]
		if first {
			s.pruneToldLocked()
			s.told[id] = true
		}
		s.mu.Unlock()
		if first {
			out.Result = result(*v.Settled)
		}
		out.Output = fmt.Sprintf("%s[status: %s]", text, rd.Status)
	}
	return out, nil
}

// pruneToldLocked drops told entries for jobs the registry has pruned or
// removed, so told stays bounded by the registry's own record limits.
func (s *Set) pruneToldLocked() {
	if len(s.told) == 0 {
		return
	}
	known := map[jobs.ID]struct{}{}
	for _, v := range s.reg.List(jobs.Caller{Principal: true}) {
		known[v.ID] = struct{}{}
	}
	for id := range s.told {
		if _, ok := known[id]; !ok {
			delete(s.told, id)
		}
	}
}

// wait blocks until the job settles, d passes, the user steers or ctx ends.
func (s *Set) wait(ctx context.Context, id jobs.ID, c jobs.Caller, ref agent.Ref, d time.Duration) (timedOut, steered bool, err error) {
	wctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	var sig <-chan struct{}
	if s.steer != nil && s.inboxes != nil {
		if in := s.inboxes(ref); in != nil {
			var release func()
			sig, release = s.steer.Signal(in)
			defer release()
		}
	}
	var mu sync.Mutex
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-sig:
			mu.Lock()
			steered = true
			mu.Unlock()
			cancel()
		case <-stop:
		}
	}()
	_, err = s.reg.Wait(wctx, id, c)
	mu.Lock()
	defer mu.Unlock()
	switch {
	case err == nil, steered:
		return false, steered, nil
	case ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded):
		return true, false, nil
	}
	return false, false, err
}

func result(st jobs.Settlement) string {
	var b strings.Builder
	b.WriteString(string(st.Status))
	if st.ExitCode != nil {
		fmt.Fprintf(&b, ", exit code %d", *st.ExitCode)
	}
	if st.Cause != "" {
		fmt.Fprintf(&b, ", cause %s", st.Cause)
	}
	if st.Detail != "" {
		fmt.Fprintf(&b, ": %s", st.Detail)
	}
	return b.String()
}

// List is job_list's body: the caller's jobs, which the registry bounds to
// MaxConcurrentJobsPerOwner + MaxSettledPerOwner.
func (s *Set) List(_ context.Context, _ struct{}, run tools.Run) (ListOut, error) {
	var b strings.Builder
	for _, v := range s.reg.List(jobs.AgentCaller(run.Agent)) {
		label := v.Label
		if r := []rune(label); len(r) > MaxLabel {
			label = string(r[:MaxLabel])
		}
		fmt.Fprintf(&b, "%s %s %s %s\n", v.ID, v.Kind, v.Status, label)
	}
	if b.Len() == 0 {
		return ListOut{Jobs: "(no jobs)"}, nil
	}
	return ListOut{Jobs: strings.TrimSuffix(b.String(), "\n")}, nil
}

// Kill is job_kill's body: it requests cancellation; the job settles once its
// work has stopped.
func (s *Set) Kill(_ context.Context, in KillIn, run tools.Run) (KillOut, error) {
	r, err := s.reg.Kill(jobs.ID(in.JobID), jobs.AgentCaller(run.Agent), in.Reason)
	if err != nil {
		return KillOut{}, err
	}
	return KillOut{Status: string(r.View.Status), AlreadySettled: r.AlreadySettled}, nil
}

// Declarations are the three tools. job_list overlaps with anything; the
// other two run exclusively. job_output's budget covers its longest wait.
func (s *Set) Declarations() []*tools.Declaration {
	return []*tools.Declaration{
		tools.Define(tools.Spec[OutputIn, OutputOut]{Name: OutputName,
			Description: "Read a background job's output since your last read, then its status. " +
				"With wait, block until the job finishes, timeout_ms passes or the user sends a message. " +
				"The first read after the job finished carries its result.",
			Run: s.Output, Timeout: s.cfg.MaxWaitTimeout + time.Minute, BoundsOwnOutput: true,
			Effects: []tools.Effect{tools.EffectSession}}),
		tools.Define(tools.Spec[struct{}, ListOut]{Name: ListName,
			Description: "List your background jobs, one per line: id, kind, status, label. " +
				"Jobs and terminals end with the host: none survives a restart.",
			Run: s.List, Overlap: func(struct{}) tools.Overlap { return tools.Free },
			Effects: []tools.Effect{tools.EffectNone}}),
		tools.Define(tools.Spec[KillIn, KillOut]{Name: KillName,
			Description: "Stop one of your background jobs; it settles once its work has stopped.",
			Run:         s.Kill, Effects: []tools.Effect{tools.EffectProcess}}),
	}
}

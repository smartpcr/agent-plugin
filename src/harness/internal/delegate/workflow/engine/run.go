package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
)

// ErrBudget is the cause of a run its budget ended.
var ErrBudget = errors.New("the workflow's budget ended")

// ErrCancelled is the cause of a cancel asked with none.
var ErrCancelled = errors.New("the workflow was cancelled")

// run is one run; its goroutine owns the stop.
type run struct {
	e      *Engine
	ctx    context.Context
	req    workflow.Request
	dir    string
	budget time.Duration

	mu     sync.Mutex
	info   workflow.Info
	tree   Tree
	ring   []string
	result workflow.Result

	// Members: slots bounds the concurrent ones; stopping closes admission;
	// open are the admitted slots not yet ended, members counts them.
	slots     chan struct{}
	stopping  chan struct{}
	maxAgents int
	admitted  int
	open      map[int]*slot
	members   sync.WaitGroup
	// memberErrs are the member-ends that were not recorded.
	memberErrs []string
	// rec orders member-end appends against run-end; sealed is set, under
	// it, once run-end is being written.
	rec    sync.Mutex
	sealed bool

	cancelOnce sync.Once
	cancelC    chan struct{}
	cause      error
	revokeOnce sync.Once
	done       chan struct{}
}

func (r *run) Info() workflow.Info {
	r.mu.Lock()
	defer r.mu.Unlock()
	i := r.info
	i.Members = slices.Clone(i.Members)
	return i
}

func (r *run) Done() <-chan struct{} { return r.done }

func (r *run) Result() workflow.Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result
}

func (r *run) Cancel(cause error) {
	r.cancelOnce.Do(func() {
		if cause == nil {
			cause = ErrCancelled
		}
		r.cause = cause
		close(r.cancelC)
	})
}

// narrate keeps one line of standard error in the bounded ring and passes it
// on live; narration never reaches the log.
func (r *run) narrate(line string) {
	if len(line) > maxNarrationLine {
		line = line[:maxNarrationLine]
	}
	r.mu.Lock()
	if len(r.ring) >= r.e.cfg.NarrationLines {
		r.ring = append(r.ring[:0], r.ring[1:]...)
	}
	r.ring = append(r.ring, line)
	r.mu.Unlock()
	if f := r.e.opt.OnNarrate; f != nil {
		f(r.info.ID, line)
	}
	if f := r.req.Output; f != nil {
		f(line)
	}
}

// memberLine passes one line about a member to a background run's job
// output; the log already holds the member's records.
func (r *run) memberLine(format string, a ...any) {
	if f := r.req.Output; f != nil {
		f(fmt.Sprintf(format, a...))
	}
}

// Narration is the run's ring of standard-error lines; a copy.
func (r *run) Narration() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.ring)
}

// revoke takes back the hosting call's token, once.
func (r *run) revoke() {
	r.revokeOnce.Do(func() {
		if r.req.Revoke != nil {
			r.req.Revoke()
		}
	})
}

// loop waits for the first of exit, budget, the hosting call's end and a
// cancel, then runs the stop sequence.
func (r *run) loop(ctx context.Context) {
	budget := r.e.clk.After(r.budget)
	var (
		stop  workflow.StopReason
		code  workflow.Code
		cause error
	)
	select {
	case <-r.tree.Exited():
		// A stop and the exit it provokes can be ready together; a run that
		// was asked to stop before it was seen to fail ends cancelled.
		switch {
		case r.tree.ExitCode() == 0:
			stop = workflow.StopCompleted
		case ctx.Err() != nil:
			stop, code, cause = workflow.StopCancelled, workflow.CodeCancelled, context.Cause(ctx)
		case closed(r.cancelC):
			stop, code, cause = workflow.StopCancelled, workflow.CodeCancelled, r.cause
		default:
			stop, code = workflow.StopFailed, workflow.CodeFailed
		}
	case <-budget:
		stop, code, cause = workflow.StopTimeout, workflow.CodeTimeout, ErrBudget
	case <-ctx.Done():
		stop, code, cause = workflow.StopCancelled, workflow.CodeCancelled, context.Cause(ctx)
	case <-r.cancelC:
		stop, code, cause = workflow.StopCancelled, workflow.CodeCancelled, r.cause
	}
	r.mu.Lock()
	r.info.State = workflow.StateStopping
	r.mu.Unlock()
	// No member is admitted once the run stops; open ones dispose their
	// children when their nested calls end with the tree, or see stopping.
	r.stopAdmitting()
	cleanup := r.ladder()
	r.settle(stop, code, cause, r.settleMembers(cleanup))
}

func closed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// ladder is the stop ladder: revoke the token, interrupt the tree, wait the
// grace, kill the tree, wait up to the settle bound. The revoke rung runs even
// for a tree that is already gone: the token dies with the run.
func (r *run) ladder() workflow.Cleanup {
	r.revoke()
	gone := r.tree.Gone()
	if !closed(gone) {
		_ = r.tree.Interrupt()
		select {
		case <-gone:
		case <-r.e.clk.After(r.e.cfg.Grace):
		}
	}
	if !closed(gone) {
		_ = r.tree.Kill()
		select {
		case <-gone:
		case <-r.e.clk.After(r.e.cfg.SettleTimeout):
		}
	}
	if !closed(gone) {
		s := r.tree.Survivors()
		if len(s) == 0 {
			s = []string{"the process tree was not confirmed gone"}
		}
		return workflow.Cleanup{State: workflow.CleanupIncomplete, Survivors: s}
	}
	return workflow.Cleanup{State: workflow.CleanupComplete}
}

// settle releases the tree, removes the run directory, appends
// workflow/run-end and closes Done.
func (r *run) settle(stop workflow.StopReason, code workflow.Code, cause error, cleanup workflow.Cleanup) {
	r.revoke()
	r.stopAdmitting()
	r.mu.Lock()
	tree := r.tree
	r.mu.Unlock()
	if tree != nil {
		tree.Close()
	}
	if err := os.RemoveAll(r.dir); err != nil && cleanup.State == workflow.CleanupComplete {
		cleanup = workflow.Cleanup{State: workflow.CleanupIncomplete, Survivors: []string{"run directory: " + err.Error()}}
	}
	res := workflow.Result{Stop: stop, Code: code, ExitCode: -1, Cleanup: cleanup}
	if cause != nil {
		res.Cause = cause.Error()
	}
	r.mu.Lock()
	if r.tree != nil {
		if closed(r.tree.Exited()) {
			res.ExitCode = r.tree.ExitCode()
		}
		res.Stdout, res.Total, res.Truncated = r.tree.Stdout()
		res.Sandbox = r.tree.Sandbox()
	}
	res.StderrTail = slices.Clone(r.ring[max(0, len(r.ring)-stderrTail):])
	res.Members = slices.Clone(r.info.Members)
	res.AgentsStarted = len(res.Members)
	r.mu.Unlock()
	if stop == workflow.StopCancelled || stop == workflow.StopTimeout {
		// A stopped script did not exit by itself, whatever status it died with.
		res.ExitCode = -1
	}
	counts := map[string]int{}
	for _, m := range res.Members {
		counts[m.Outcome]++
	}
	end := workflow.RunEnd{RunID: r.info.ID, Stop: stop, Code: code, Cause: res.Cause, ExitCode: res.ExitCode,
		AgentsStarted: res.AgentsStarted, Members: counts, Cleanup: cleanup, Sandbox: res.Sandbox,
		ResultBytes: res.Total, Truncated: res.Truncated}
	r.rec.Lock()
	r.sealed = true
	r.mu.Lock()
	recErrs := slices.Clone(r.memberErrs)
	r.mu.Unlock()
	if err := r.record(end); err != nil {
		recErrs = append(recErrs, err.Error())
	}
	r.rec.Unlock()
	// A member-end or the run-end not recorded: the persisted record is short.
	res.RecordError = strings.Join(recErrs, "; ")
	r.mu.Lock()
	r.result = res
	r.info.State = workflow.StateSettled
	r.mu.Unlock()
	r.e.drop(r.info.ID)
	close(r.done)
}

// record appends and flushes run-end, bounded by the settle timeout and
// detached from the hosting call, whose context may already have ended.
func (r *run) record(end workflow.RunEnd) error {
	d, err := workflow.RunEndType.Draft(end)
	if err != nil {
		return fmt.Errorf("workflow/run-end: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.cfg.SettleTimeout)
	defer cancel()
	if _, err := r.req.Log.Append(ctx, d); err != nil {
		return fmt.Errorf("workflow/run-end append: %w", err)
	}
	if _, err := r.req.Log.Flush(ctx); err != nil {
		return fmt.Errorf("workflow/run-end flush: %w", err)
	}
	return nil
}

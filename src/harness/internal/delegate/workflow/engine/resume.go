package engine

import (
	"context"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// ResumeLog is the session log a resuming writer reads and closes runs in;
// session.Session is one.
type ResumeLog interface {
	workflow.Log
	Len() event.Offset
	Read(ctx context.Context, from event.Offset, limit int, opts ...session.ReadOption) ([]event.Event, error)
}

// CloseOnResume folds log's workflow events into workflow.runs and ends every
// run left open that this engine does not hold: workflow/member-end unknown
// for each open member, then workflow/run-end interrupted, flushed
// (DH-D-PTC-3's honest ending after a crash). Nothing is started again. It
// returns the runs it closed.
func (e *Engine) CloseOnResume(ctx context.Context, log ResumeLog) ([]workflow.RunID, error) {
	var runs workflow.Runs
	const page = 256
	for from, n := event.Offset(0), log.Len(); from < n; from += page {
		evs, err := log.Read(ctx, from, page)
		if err != nil {
			return nil, fmt.Errorf("workflow.engine: reading the log to close runs: %w", err)
		}
		for _, ev := range evs {
			runs, _ = workflow.ApplyRuns(runs, ev)
		}
	}
	var dead workflow.Runs
	for _, r := range runs.Open() {
		if _, live := e.Lookup(r.ID); !live {
			dead.Rows = append(dead.Rows, r)
		}
	}
	if len(dead.Rows) == 0 {
		return nil, nil
	}
	drafts, err := workflow.Closers(dead)
	if err != nil {
		return nil, err
	}
	for _, d := range drafts {
		if _, err := log.Append(ctx, d); err != nil {
			return nil, fmt.Errorf("workflow.engine: closing runs left open: %w", err)
		}
	}
	if _, err := log.Flush(ctx); err != nil {
		return nil, fmt.Errorf("workflow.engine: flushing the closed runs: %w", err)
	}
	out := make([]workflow.RunID, 0, len(dead.Rows))
	for _, r := range dead.Rows {
		out = append(out, r.ID)
	}
	return out, nil
}

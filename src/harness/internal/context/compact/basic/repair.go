package basic

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/imageoffload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/prune"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

// repairedStep is the one step of an agent the engine last repaired.
type repairedStep struct {
	agent      agent.Ref
	turn, step int
}

// Repair is the engine's agent.AttemptFailed listener (architecture F2,
// DH-ADR-CONTEXT-6, DH-D-CONTEXT-5), repairing a refused attempt once per step.
//   - llm/image-offload-required: every image left on the surface is offloaded
//     (reason rejected) and oversized tool output is pruned.
//   - llm/context-window-exceeded: one compaction with trigger overflow runs
//     against the failed attempt's model, regardless of the threshold, the
//     backoff or auto.
//
// The attempt is then retried at once on the request rebuilt from the reduced
// surface. A second refusal in the same step, a failure of another code, a
// surface with nothing to reduce, or a compaction that failed (its bracket closed
// failed) is passed on unchanged, so the turn ends with the provider's own
// failure.
func (e *Engine) Repair(_ *cordis.Context, f agent.AttemptFailure, next func(agent.AttemptFailure) (agent.AttemptDecision, error)) (agent.AttemptDecision, error) {
	if f.Failure == nil || (f.Failure.Code != vocab.CodeImageOffloadRequired && f.Failure.Code != vocab.CodeContextWindowExceeded) {
		return next(f)
	}
	sess, err := e.o.Sessions(f.Agent)
	if err != nil {
		return next(f)
	}
	ctx := f.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	key := repairedStep{agent: f.Agent, turn: f.Turn, step: f.Step}
	e.mu.Lock()
	again := e.repaired[sess.ID()] == key
	e.repaired[sess.ID()] = key
	e.mu.Unlock()
	if again {
		return next(f)
	}
	if f.Failure.Code == vocab.CodeContextWindowExceeded {
		// Consider takes the session's lock itself.
		res, err := e.Consider(ctx, f.Agent, request.Trigger{Kind: request.TriggerOverflow, Turn: f.Turn, Step: f.Step, Selection: f.Selection})
		if err != nil || res == nil {
			return next(f)
		}
		return agent.Retry{Reason: string(vocab.CodeContextWindowExceeded)}, nil
	}
	defer e.lock(sess.ID())()
	occ, err := imageoffload.Session(ctx, sess, 0, imageoffload.ReasonRejected)
	if err != nil {
		return nil, err
	}
	pruned := 0
	if e.o.Config.PruneChars > 0 {
		res, err := prune.Session(ctx, sess, e.o.Config.PruneChars)
		if err != nil {
			return nil, err
		}
		pruned = len(res.Pruned)
	}
	if len(occ) == 0 && pruned == 0 {
		return next(f)
	}
	return agent.Retry{Reason: string(vocab.CodeImageOffloadRequired)}, nil
}

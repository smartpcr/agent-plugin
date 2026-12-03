package rounds

import (
	"fmt"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
)

// Fence is the PreStep listener: a goal message that no longer matches the
// current goal (another goal or revision, not the next round, not active or
// not armed) leaves the batch, so it consumes no round. A batch of stale
// goal messages only is rejected.
func (d *Driver) Fence(_ *cordis.Context, req agent.PreStepRequest,
	next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
	var stale int
	keep := req.Messages[:0:0]
	var view *goal.View
	for _, m := range req.Messages {
		r, ok := goal.RoundOf(m)
		if !ok {
			keep = append(keep, m)
			continue
		}
		if view == nil {
			v, found, err := d.svc.Get(req.Ctx, req.Agent)
			if err != nil {
				return nil, err
			}
			if !found {
				v = goal.View{}
			}
			view = &v
		}
		if !current(*view, r) {
			stale++
			continue
		}
		keep = append(keep, m)
	}
	if stale == 0 {
		return next(req)
	}
	if len(keep) == 0 {
		return agent.Reject{By: By, Reason: fmt.Sprintf("%d stale goal round message(s)", stale)}, nil
	}
	req.Messages = keep
	return next(req)
}

// StrayFence is the PreStep listener that outlives an unload whose
// withdrawals failed: the prompts in strays (by agent) leave the batch when
// they are claimed, so none runs as a round without the driver; a batch of
// strays only is rejected. done is called once every stray has been turned
// away.
func StrayFence(strays map[agent.Ref]string, done func()) func(*cordis.Context, agent.PreStepRequest,
	func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
	var mu sync.Mutex
	left := make(map[agent.Ref]string, len(strays))
	for ref, id := range strays {
		left[ref] = id
	}
	return func(_ *cordis.Context, req agent.PreStepRequest,
		next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
		mu.Lock()
		id, ok := left[req.Agent]
		mu.Unlock()
		if !ok {
			return next(req)
		}
		keep := req.Messages[:0:0]
		for _, m := range req.Messages {
			if m.ID() != id {
				keep = append(keep, m)
			}
		}
		if len(keep) == len(req.Messages) {
			return next(req)
		}
		mu.Lock()
		delete(left, req.Agent)
		empty := len(left) == 0
		mu.Unlock()
		if empty && done != nil {
			done()
		}
		if len(keep) == 0 {
			return agent.Reject{By: By, Reason: "goal round prompt " + id + " left by an unload"}, nil
		}
		req.Messages = keep
		return next(req)
	}
}

func current(v goal.View, r goal.Round) bool {
	return v.ID == r.ID && v.Revision == r.Revision && v.Phase == goal.PhaseActive && v.Armed &&
		r.Round == v.Rounds+1
}

// Prompt is the follow-up text of v's next round: the objective and the
// round against its cap.
func Prompt(v goal.View) string {
	cap := fmt.Sprintf("round %d", v.Rounds+1)
	if v.MaxRounds > 0 {
		cap = fmt.Sprintf("round %d/%d", v.Rounds+1, v.MaxRounds)
	}
	return fmt.Sprintf("Continue working on the goal (%s, %s).\n\nObjective: %s\n\n"+
		"When the objective is achieved, report it with update_goal action complete; if you cannot make "+
		"progress, report it with action blocked and the reason.", v.ID, cap, v.Objective)
}

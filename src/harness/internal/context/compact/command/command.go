// Package command is the /compact command of DH-D-CONTEXT-7 (C105): a manual
// compaction of the caller's agent, registered in the HUMAN-6 command registry
// so the UI, the SDK and the command line reach it the same way.
package command

import (
	"context"
	"errors"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	hcmd "github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the command's name.
const Name = "compact"

// The command's failures, a closed set.
const (
	// CodeNothing is a surface with nothing to reduce.
	CodeNothing herr.Reason = "compact/nothing-to-compact"
	// CodeArguments is a /compact with arguments this build does not take.
	CodeArguments herr.Reason = "compact/invalid-arguments"
)

// Options are the command's dependencies.
type Options struct {
	// Engine runs the compaction.
	Engine request.Considerer
	// Resolve is the agent a call targets.
	Resolve func(agent.Ref) (agent.Agent, error)
}

// New is the /compact command over o. Its handler runs as a maintenance task
// of the agent's loop (agent.Maintain): after a running turn settles and with
// no turn opening meanwhile, it asks the engine for a manual compaction on the
// agent's current model selection: the threshold
// does not apply and the backoff does not stop it. Its output names the
// compaction id, which command/done records.
func New(o Options) (hcmd.Command, error) {
	if o.Engine == nil || o.Resolve == nil {
		return hcmd.Command{}, errors.New("compact/command: engine and resolve are required")
	}
	return hcmd.Command{
		Name:    Name,
		Summary: "summarise the older conversation now, keeping the recent turns",
		Run: func(ctx context.Context, c hcmd.Call) (string, error) {
			if c.Rest != "" {
				return "", herr.Newf(CodeArguments, "/compact takes no arguments yet, got %q", c.Rest)
			}
			a, err := o.Resolve(c.Agent)
			if err != nil {
				return "", err
			}
			var res *request.Result
			// A maintenance task of the agent's loop: no turn opens and no other
			// /compact runs until it returns, so it never overlaps a step's own
			// compaction (DH-ADR-CONTEXT-4).
			err = agent.Maintain(ctx, a, func(ctx context.Context) error {
				sel, _, err := agent.CurrentModel(ctx, a)
				if err != nil {
					return err
				}
				res, err = o.Engine.Consider(ctx, c.Agent, request.Trigger{Kind: request.TriggerManual, Selection: sel})
				return err
			})
			if err != nil {
				return "", err
			}
			if res == nil {
				return "", herr.New(CodeNothing, "/compact: nothing on the surface can be reduced")
			}
			if res.Outcome == compact.OutcomeReduced {
				return fmt.Sprintf("%s: reduced without a summary, about %d tokens freed", res.ID, res.Freed), nil
			}
			return fmt.Sprintf("%s: %d messages summarised, about %d tokens freed", res.ID, len(res.Shadowed), res.Freed), nil
		},
	}, nil
}

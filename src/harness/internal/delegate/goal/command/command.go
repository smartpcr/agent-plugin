// Package command is the /goal command of DH-D-JOBS-7: a person's view and
// control of the session's goal through the HUMAN-6 command registry. The
// control words act only when they are the whole input; anything else is the
// objective of a new goal. Each word is one goal.Service call, so the panel,
// the SDK and the command line reach the same operations without the registry.
package command

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	hcmd "github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Name is the command's name.
const Name = "goal"

// New is the /goal command over svc.
func New(svc *goal.Service) (hcmd.Command, error) {
	if svc == nil {
		return hcmd.Command{}, errors.New("goal/command: the goal service is required")
	}
	return hcmd.Command{
		Name:    Name,
		Summary: "show the goal; /goal <objective> sets one; pause, resume, complete or clear it",
		Run: func(ctx context.Context, c hcmd.Call) (string, error) {
			by := goal.Authority{Person: true, Principal: c.By.Name}
			if by.Principal == "" {
				by.Principal = string(c.By.Channel)
			}
			return Run(ctx, svc, c.Agent, by, c.Rest)
		},
	}, nil
}

// Run is /goal's grammar over svc for ref on behalf of by: "" or "status"
// shows the goal; "pause", "resume", "complete" and "clear" change it at its
// current revision when they are the whole input; any other text creates a
// goal with that objective.
func Run(ctx context.Context, svc *goal.Service, ref agent.Ref, by goal.Authority, rest string) (string, error) {
	rest = strings.TrimSpace(rest)
	var op goal.Op
	switch rest {
	case "", "status":
		v, ok, err := svc.Get(ctx, ref)
		if err != nil {
			return "", err
		}
		if !ok {
			return "no goal", nil
		}
		return describe(v), nil
	case "pause":
		op = goal.OpPause
	case "resume":
		op = goal.OpResume
	case "complete":
		op = goal.OpComplete
	case "clear":
		op = goal.OpClear
	default:
		v, err := svc.Create(ctx, ref, by, goal.CreateRequest{Objective: rest})
		if err != nil {
			return "", err
		}
		return describe(v), nil
	}
	v, ok, err := svc.Get(ctx, ref)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", herr.Newf(goal.CodeNone, "/goal %s: the session has no goal", rest)
	}
	v, err = svc.Update(ctx, ref, by, v.Ref(), goal.Operation{Op: op})
	if err != nil {
		return "", err
	}
	if op == goal.OpClear {
		return "goal cleared", nil
	}
	return describe(v), nil
}

func describe(v goal.View) string {
	s := fmt.Sprintf("goal %s r%d %s: %s (round %d of %d", v.ID, v.Revision, v.Phase, v.Objective, v.Rounds, v.MaxRounds)
	if v.Phase == goal.PhaseActive && !v.Armed {
		s += ", disarmed: /goal resume continues"
	}
	if v.Blocked != nil {
		s += ", blocked: " + v.Blocked.Code
		if v.Blocked.Text != "" {
			s += " " + v.Blocked.Text
		}
	}
	return s + ")"
}

package plan

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	hcmd "github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// CommandName is the /plan command's name.
const CommandName = "plan"

// NewCommand is /plan over c: a person's way into and out of plan mode
// through the HUMAN-6 command registry.
func NewCommand(c *Controller) (hcmd.Command, error) {
	if c == nil {
		return hcmd.Command{}, errors.New("plan/command: the controller is required")
	}
	return hcmd.Command{
		Name:    CommandName,
		Summary: "enter plan mode; /plan off leaves it; /plan status shows it",
		Run: func(ctx context.Context, call hcmd.Call) (string, error) {
			return RunCommand(ctx, c, call.Agent, call.Rest)
		},
	}, nil
}

// RunCommand is /plan's grammar for ref's session: "" (or "on") enters plan
// mode, "off" leaves it, "status" shows it; each change is plan/mode{by:
// command}, appended at once. A person's /plan off also leaves an inherited
// plan mode: it is the escape when no review can be had.
func RunCommand(ctx context.Context, c *Controller, ref agent.Ref, rest string) (string, error) {
	switch arg := strings.ToLower(strings.TrimSpace(rest)); arg {
	case "", "on":
		st, err := c.Set(ctx, ref.Session, Mode{Active: true, By: ByCommand})
		if err != nil {
			return "", err
		}
		return describe(st), nil
	case "off":
		st, err := c.Set(ctx, ref.Session, Mode{Active: false, By: ByCommand})
		if err != nil {
			return "", err
		}
		return describe(st), nil
	case "status":
		st, err := c.State(ctx, ref.Session)
		if err != nil {
			return "", err
		}
		return describe(st), nil
	default:
		return "", herr.Newf(CodeInvalid, "/plan takes nothing, on, off or status, not %q", arg)
	}
}

func describe(st State) string {
	if !st.Active {
		return "plan mode is off"
	}
	return fmt.Sprintf("plan mode is on (by %s): tools that change state are refused until %s is approved or /plan off", st.By, ExitTool)
}

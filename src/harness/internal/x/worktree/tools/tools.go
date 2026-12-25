// Package tools is x.worktree.tools (DH-D-XFORGE-1, C208): the model's two
// worktree tools over the worktree seam. The first enter in a repository asks
// for approval.
package tools

import (
	"context"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// Name is the component's catalogue name; its approval policy has the same.
const Name = "x.worktree.tools"

// The tools' names.
const (
	EnterName = "enter_worktree"
	ExitName  = "exit_worktree"
)

// EnterIn is enter_worktree's input.
type EnterIn struct {
	Name string `json:"name,omitempty"`
	From string `json:"from,omitempty"`
}

// ExitIn is exit_worktree's input: nothing.
type ExitIn struct{}

// Set is the two tools over the seam.
type Set struct{ s worktree.Service }

// New is the tool set over s.
func New(s worktree.Service) *Set { return &Set{s} }

// Declarations are the two tools; both are exclusive, since they move the
// session's working directory.
func (t *Set) Declarations() []*htools.Declaration {
	return []*htools.Declaration{
		htools.Define(htools.Spec[EnterIn, string]{Name: EnterName, Run: t.Enter,
			Timeout: htools.NoDeadline, Effects: []htools.Effect{htools.EffectFiles, htools.EffectProcess, htools.EffectSession},
			Description: "Move this session into a Git worktree of its repository, so its changes stay apart from the user's checkout. " +
				"name enters that worktree, or creates it (with a branch) if there is none; without name a new one is created. " +
				"from is the revision a new worktree starts at (default HEAD); with from the worktree must not exist."}),
		htools.Define(htools.Spec[ExitIn, string]{Name: ExitName, Run: t.Exit, Effects: []htools.Effect{htools.EffectSession},
			Description: "Leave the worktree and return to the directory the session was in. The worktree and its branch stay."}),
	}
}

// Enter is enter_worktree.
func (t *Set) Enter(ctx context.Context, in EnterIn, run htools.Run) (string, error) {
	id := run.Agent.Session
	if in.Name != "" && in.From == "" {
		p, err := t.s.Enter(ctx, id, in.Name)
		if err == nil {
			return fmt.Sprintf("Entered worktree %s on branch %s at %s.", p.Path, p.Branch, p.Base), nil
		}
		if r, _ := herr.ReasonOf(err); r != worktree.CodeNotFound {
			return "", err
		}
	}
	p, err := t.s.Create(ctx, id, worktree.CreateRequest{Name: in.Name, From: in.From})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Created and entered worktree %s on new branch %s at %s.", p.Path, p.Branch, p.Base), nil
}

// Exit is exit_worktree.
func (t *Set) Exit(ctx context.Context, _ ExitIn, run htools.Run) (string, error) {
	p, err := t.s.Exit(ctx, run.Agent.Session)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Left worktree %s (branch %s); the working directory is %s.", p.Path, p.Branch, p.From), nil
}

// Policy is the set's listener on tools.Decide: enter_worktree asks until the
// session has entered a worktree of the repository. The ask names no subject,
// so approving it grants nothing beyond the call.
func (t *Set) Policy(ctx context.Context, c htools.Call) htools.Decision {
	if c.Name() != EnterName {
		return htools.Allow()
	}
	if known, err := t.s.Known(ctx, c.Agent().Session); err == nil && known {
		return htools.Allow()
	}
	return htools.Ask("create or enter a Git worktree of this repository, which adds a directory and a branch to it", "")
}

// Component is x.worktree.tools.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ struct{}) error {
	s, err := worktree.Key.Get(ctx)
	if err != nil {
		return err
	}
	reg, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	set := New(s)
	// The policy comes first: no call may run before it is in force.
	if _, err := reg.Decide(ctx, Name, set.Policy); err != nil {
		return err
	}
	for _, d := range set.Declarations() {
		if _, err := reg.Register(ctx, d); err != nil {
			return err
		}
	}
	return nil
}, cordis.WithInject(worktree.Key.Name(), htools.Key.Name()))

// Item is the x.worktree.tools catalogue item.
func Item() catalog.Item { return catalog.Item{Name: Name, Component: Component} }

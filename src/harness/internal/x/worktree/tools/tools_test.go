package tools_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree/tools"
)

// fake is a seam whose worktrees are the names in it.
type fake struct {
	worktree.Service
	names    map[string]bool
	enterErr error
	known    bool
	knownErr error
	calls    []string
}

func (f *fake) Enter(_ context.Context, id session.ID, name string) (worktree.Payload, error) {
	f.calls = append(f.calls, "enter "+string(id)+" "+name)
	if f.enterErr != nil {
		return worktree.Payload{}, f.enterErr
	}
	if !f.names[name] {
		return worktree.Payload{}, herr.New(worktree.CodeNotFound, "none")
	}
	return worktree.Payload{Path: "/pool/" + name, Branch: "dsh-" + name}, nil
}

func (f *fake) Create(_ context.Context, id session.ID, r worktree.CreateRequest) (worktree.Payload, error) {
	f.calls = append(f.calls, "create "+string(id)+" "+r.Name+" "+r.From)
	return worktree.Payload{Path: "/pool/" + r.Name, Branch: "dsh-" + r.Name}, nil
}

func (f *fake) Known(context.Context, session.ID) (bool, error) { return f.known, f.knownErr }

var who = agent.Ref{Session: "s"}

// enter_worktree enters what exists and creates what does not; any other
// refusal stands, and a revision always means a new worktree.
func TestEnterFallsBackToCreateOnlyWhenAbsent(t *testing.T) {
	refused := herr.New(worktree.CodeOutsideRoots, "no")
	for _, c := range []struct {
		name string
		in   tools.EnterIn
		err  error
		want string
	}{
		{"existing", tools.EnterIn{Name: "old"}, nil, "enter s old"},
		{"absent", tools.EnterIn{Name: "new"}, nil, "enter s new,create s new "},
		{"from", tools.EnterIn{Name: "old", From: "v1"}, nil, "create s old v1"},
		{"unnamed", tools.EnterIn{}, nil, "create s  "},
		{"refused", tools.EnterIn{Name: "old"}, refused, "enter s old"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &fake{names: map[string]bool{"old": true}, enterErr: c.err}
			_, err := tools.New(f).Enter(t.Context(), c.in, htools.Run{Agent: who})
			if !errors.Is(err, c.err) || strings.Join(f.calls, ",") != c.want {
				t.Fatalf("calls %q, error %v; want %q, %v", f.calls, err, c.want, c.err)
			}
		})
	}
}

// Only an enter is asked about, until the repository is known; a fold that
// cannot be read asks.
func TestPolicyAsksForTheFirstEnter(t *testing.T) {
	for _, c := range []struct {
		name, tool string
		f          fake
		ask        bool
	}{
		{"first", tools.EnterName, fake{}, true},
		{"later", tools.EnterName, fake{known: true}, false},
		{"unreadable", tools.EnterName, fake{known: true, knownErr: errors.New("disk")}, true},
		{"exit", tools.ExitName, fake{}, false},
		{"another tool", "read", fake{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := tools.New(&c.f).Policy(t.Context(), htools.NewCall("c1", c.tool, []byte("{}"), htools.OriginModel, "", who, nil, nil))
			if want := map[bool]htools.Verdict{true: htools.VerdictAsk, false: htools.Allow().Verdict}[c.ask]; d.Verdict != want {
				t.Fatalf("decision %+v, want %v", d, want)
			}
		})
	}
}

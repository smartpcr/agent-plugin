package acp_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/acp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// TestMain serves the stub ACP agent when re-executed as one.
func TestMain(m *testing.M) { stubacp.Main(m) }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func launch(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
	return subprocesstest.Launch, nil
}

// stubConfig is the acp agent re-executing this test binary as a stub
// serving the script raw.
func stubConfig(raw string, perm acp.Permission) acp.Config {
	return acp.Config{Command: must(os.Executable()), Env: []string{stubacp.Env + "=" + raw}, Permission: perm,
		StopGrace: 200 * time.Millisecond}
}

func script(t *testing.T, s stubacp.Script) string {
	t.Helper()
	return string(must(json.Marshal(s)))
}

// run starts r on req and returns its settled result.
func run(t *testing.T, r *acp.Runner, req subagent.RunRequest) subagent.Result {
	t.Helper()
	running, err := r.Start(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-running.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not end")
	}
	return running.Result()
}

func TestNewRefusesAnIncompleteConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    acp.Options
		want string
	}{
		{"no command", acp.Options{Config: acp.Config{Command: "  "}, Prepare: launch}, "a command is required"},
		{"unknown permission", acp.Options{Config: acp.Config{Command: "agent", Permission: "sometimes"}, Prepare: launch}, `permission "sometimes"`},
		{"no sandbox seam", acp.Options{Config: acp.Config{Command: "agent"}}, "no sandbox seam"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := acp.New(tc.o)
			if err == nil || r != nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("New = %v, %v; want an error naming %q", r, err, tc.want)
			}
		})
	}
}

// An unnamed runner is "acp" and rejects by default, so it cannot ask; only
// the ask policy declares CanAsk.
func TestProviderNameAndCapabilities(t *testing.T) {
	for _, tc := range []struct {
		cfg    acp.Config
		name   string
		canAsk bool
	}{
		{acp.Config{Command: "agent"}, "acp", false},
		{acp.Config{Command: "agent", Name: "coder", Permission: acp.PermissionAllow}, "coder", false},
		{acp.Config{Command: "agent", Name: "coder", Permission: acp.PermissionAsk}, "coder", true},
	} {
		r := must(acp.New(acp.Options{Config: tc.cfg, Prepare: launch}))
		if r.Provider() != tc.name || r.Capabilities() != (subagent.Capabilities{CanAsk: tc.canAsk}) {
			t.Fatalf("%+v: provider %q, capabilities %+v", tc.cfg, r.Provider(), r.Capabilities())
		}
	}
}

func TestStartFailsWhenTheSandboxRefuses(t *testing.T) {
	refused := errors.New("no sandbox here")
	r := must(acp.New(acp.Options{Config: acp.Config{Command: "agent"},
		Prepare: func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
			return sandbox.Launch{}, refused
		}}))
	if got, err := r.Start(t.Context(), subagent.RunRequest{Prompt: "go"}); !errors.Is(err, refused) || got != nil {
		t.Fatalf("Start = %v, %v; want the sandbox's error", got, err)
	}
}

// The agent is planned at the run's sandbox mode with its configured argv,
// runs in the host's directory when the creator's is unknown, and answers
// with the text it streamed; its tree is registered only while it runs.
func TestRunAnswersWithTheStreamedText(t *testing.T) {
	cfg := stubConfig(script(t, stubacp.Script{Replies: []string{"hello"}}), "")
	cfg.Args = []string{"-test.run=^$"}
	var planned []string
	var mode sandbox.Mode
	reg := subprocess.NewRegistry()
	r := must(acp.New(acp.Options{Config: cfg, Registry: reg,
		Prepare: func(_ context.Context, q subagent.RunRequest, argv []string) (sandbox.Launch, error) {
			mode, planned = q.Sandbox, argv
			return subprocesstest.Launch, nil
		}}))
	got := run(t, r, subagent.RunRequest{Prompt: "say hello", Sandbox: sandbox.ReadOnly})
	if got.Stop != subagent.StopCompleted || got.Output != "hello" || got.Cleanup != subagent.CleanupOK {
		t.Fatalf("result %+v", got)
	}
	if mode != sandbox.ReadOnly || !slices.Equal(planned, []string{cfg.Command, "-test.run=^$"}) {
		t.Fatalf("planned %q at %q", planned, mode)
	}
	if live := reg.Live(); len(live) != 0 {
		t.Fatalf("the registry still holds %d trees", len(live))
	}
}

// A child that does not speak ACP fails the run as a protocol breach.
func TestChildThatIsNotACPBreaksTheProtocol(t *testing.T) {
	r := must(acp.New(acp.Options{Config: stubConfig("{not json", ""), Prepare: launch}))
	got := run(t, r, subagent.RunRequest{Prompt: "go", Cwd: t.TempDir()})
	if got.Stop != subagent.StopError || !strings.HasPrefix(got.Diagnostic, external.ErrProtocol.Error()) || got.Output != "" {
		t.Fatalf("result %+v", got)
	}
}

// The permission policy, end to end through a stub child that asks before
// it replies: reject and allow answer at once, ask goes through
// RunRequest.Ask and fails closed, a one-time allow is never widened, and a
// request the policy can answer with no offered option is cancelled, which
// ends the child's turn other than end_turn.
func TestPermissionPolicy(t *testing.T) {
	allowOnce := acpwire.PermissionOption{ID: "yes", Name: "Allow", Kind: acpwire.AllowOnce}
	allowAlways := acpwire.PermissionOption{ID: "ever", Name: "Always", Kind: acpwire.AllowAlways}
	rejectOnce := acpwire.PermissionOption{ID: "no", Name: "Reject", Kind: acpwire.RejectOnce}
	answer := func(o human.Outcome, err error) func(context.Context, subagent.Question) (human.Answer, error) {
		return func(context.Context, subagent.Question) (human.Answer, error) { return human.Answer{Outcome: o}, err }
	}
	for _, tc := range []struct {
		name    string
		perm    acp.Permission
		options []acpwire.PermissionOption
		ask     func(context.Context, subagent.Question) (human.Answer, error)
		want    string // the output, "" for a protocol failure
	}{
		{"reject", "", []acpwire.PermissionOption{allowOnce, rejectOnce}, nil, stubacp.Rejected},
		{"reject without a reject option", acp.PermissionReject, []acpwire.PermissionOption{allowOnce}, nil, ""},
		{"allow", acp.PermissionAllow, []acpwire.PermissionOption{rejectOnce, allowOnce}, nil, "done"},
		{"allow takes always", acp.PermissionAllow, []acpwire.PermissionOption{rejectOnce, allowAlways}, nil, "done"},
		{"allow without an allow option", acp.PermissionAllow, []acpwire.PermissionOption{rejectOnce}, nil, ""},
		{"ask nobody", acp.PermissionAsk, []acpwire.PermissionOption{allowOnce, rejectOnce}, nil, stubacp.Rejected},
		{"ask unreachable", acp.PermissionAsk, []acpwire.PermissionOption{allowOnce, rejectOnce},
			answer(human.OutcomeAllowedOnce, errors.New("no answerer")), stubacp.Rejected},
		{"ask allowed once", acp.PermissionAsk, []acpwire.PermissionOption{allowAlways, allowOnce, rejectOnce},
			answer(human.OutcomeAllowedOnce, nil), "done"},
		{"ask allowed once is not widened", acp.PermissionAsk, []acpwire.PermissionOption{allowAlways, rejectOnce},
			answer(human.OutcomeAllowedOnce, nil), stubacp.Rejected},
		{"ask allowed for the session", acp.PermissionAsk, []acpwire.PermissionOption{allowOnce, rejectOnce},
			answer(human.OutcomeAllowedSession, nil), "done"},
		{"ask denied", acp.PermissionAsk, []acpwire.PermissionOption{allowOnce, rejectOnce},
			answer(human.OutcomeDenied, nil), stubacp.Rejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := stubacp.Script{Replies: []string{"done"}, Approval: &acpwire.Permission{ToolCallID: "call-1", Title: "write a file", Options: tc.options}}
			r := must(acp.New(acp.Options{Config: stubConfig(script(t, s), tc.perm), Prepare: launch}))
			got := run(t, r, subagent.RunRequest{Prompt: "go", Cwd: t.TempDir(), Ask: tc.ask})
			switch {
			case tc.want == "" && (got.Stop != subagent.StopError || !strings.HasPrefix(got.Diagnostic, external.ErrProtocol.Error())):
				t.Fatalf("result %+v, want a protocol failure", got)
			case tc.want != "" && (got.Stop != subagent.StopCompleted || got.Output != tc.want):
				t.Fatalf("result %+v, want %q", got, tc.want)
			}
		})
	}
}

// Under ask the question is an approval of the child's tool call, posed as
// the configured provider's.
func TestAskPosesAnApproval(t *testing.T) {
	s := stubacp.Script{Replies: []string{"done"}, Approval: &acpwire.Permission{ToolCallID: "call-7", Title: "rm -rf build",
		Options: []acpwire.PermissionOption{{ID: "yes", Kind: acpwire.AllowOnce}, {ID: "no", Kind: acpwire.RejectOnce}}}}
	cfg := stubConfig(script(t, s), acp.PermissionAsk)
	cfg.Name = "coder"
	r := must(acp.New(acp.Options{Config: cfg, Prepare: launch}))
	var mu sync.Mutex
	var asked []subagent.Question
	got := run(t, r, subagent.RunRequest{Prompt: "go", Cwd: t.TempDir(), Child: "child-1",
		Ask: func(_ context.Context, q subagent.Question) (human.Answer, error) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, q)
			return human.Answer{Outcome: human.OutcomeAllowedOnce}, nil
		}})
	if got.Stop != subagent.StopCompleted || got.Output != "done" {
		t.Fatalf("result %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	want := approval.Prompt{Tool: "coder", Call: "call-7", Origin: "acp", Reason: "the ACP child child-1 asks to run a tool", Display: "rm -rf build"}
	if len(asked) != 1 || asked[0].Kind != human.KindApproval || asked[0].Call != "call-7" || asked[0].Payload != want {
		t.Fatalf("asked %+v", asked)
	}
}

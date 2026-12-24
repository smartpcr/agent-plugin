package stubforge_test

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// run starts program from PATH as x/forge's providers do.
func run(t *testing.T, program string, o subprocess.RunOptions, args ...string) (subprocess.Result, error) {
	t.Helper()
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{})
	path, err := subprocess.Lookup(program, env)
	if err != nil {
		t.Fatal(err)
	}
	if o.Timeout == 0 {
		o.Timeout = time.Minute
	}
	return subprocess.Run(context.Background(), subprocess.Spec{Argv: append([]string{path}, args...),
		Env: env, Launch: sandbox.Trusted("stubforge test")}, o)
}

func TestStubAnswersItsScriptAndRefusesWrites(t *testing.T) {
	t.Setenv("STUBFORGE_CANARY", "canary-value")
	s := stubforge.Install(t)
	s.UsePath(t)
	s.Script(stubforge.GH,
		stubforge.Reply{Verb: "pr view", Contains: "/pull/7", Stdout: `{"number":7}`},
		stubforge.Reply{Verb: "pr view", Stderr: "no pull request", Exit: 1},
		stubforge.Reply{Verb: "pr merge", Stdout: "merged"})

	for _, c := range []struct {
		program string
		args    []string
		exit    int
		stdout  string
	}{
		{"gh", []string{"pr", "view", "https://github.com/o/r/pull/7"}, 0, `{"number":7}`},
		{"gh", []string{"pr", "view", "https://github.com/o/r/pull/8"}, 1, ""},
		{"gh", []string{"pr", "list"}, stubforge.ExitUnscripted, ""},
		{"gh", []string{"pr", "merge", "7"}, stubforge.ExitRefused, ""},
		{"gh", []string{"api", "-X", "POST"}, stubforge.ExitRefused, ""},
		{"glab", []string{"mr", "merge", "7"}, stubforge.ExitRefused, ""},
		{"glab", nil, stubforge.ExitRefused, ""},
	} {
		r, err := run(t, c.program, subprocess.RunOptions{}, c.args...)
		if err != nil || r.ExitCode != c.exit || string(r.Stdout.Bytes) != c.stdout {
			t.Errorf("%s %v = exit %d, stdout %q, %v; want exit %d, %q", c.program, c.args, r.ExitCode, r.Stdout.Bytes, err, c.exit, c.stdout)
		}
	}

	s.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Stdout: "second"})
	if r, err := run(t, "gh", subprocess.RunOptions{}, "pr", "view", "7"); err != nil || string(r.Stdout.Bytes) != "second" {
		t.Errorf("after a new script: %q, %v", r.Stdout.Bytes, err)
	}

	calls := s.Calls()
	if len(calls) != 8 {
		t.Fatalf("%d calls logged, want 8", len(calls))
	}
	if c := calls[3]; c.Program != "gh" || !slices.Equal(c.Args, []string{"pr", "merge", "7"}) || !c.Refused || c.At.IsZero() {
		t.Errorf("refused call logged as %+v", c)
	}
	if !slices.Contains(calls[0].Env, "STUBFORGE_CANARY") || slices.Contains(calls[0].Env, "canary-value") {
		t.Errorf("environment logged as %q, want names only", calls[0].Env)
	}
}

func TestSlowAndFloodingStubsAreEndedByTheReader(t *testing.T) {
	s := stubforge.Install(t)
	s.UsePath(t)
	s.Script(stubforge.GLab,
		stubforge.Reply{Verb: "mr view", Slow: time.Hour},
		stubforge.Reply{Verb: "mr list", Flood: 2 << 20})

	_, slow := run(t, "glab", subprocess.RunOptions{Timeout: 2 * time.Second}, "mr", "view")
	_, flood := run(t, "glab", subprocess.RunOptions{MaxOutput: 1 << 20}, "mr", "list")
	if !herr.Has(slow, subprocess.ReasonDeadline) || !herr.Has(flood, subprocess.ReasonOutputLimit) {
		t.Errorf("slow: %v; flood: %v", slow, flood)
	}
	calls := s.Calls()
	if len(calls) != 2 {
		t.Fatalf("%d calls logged, want 2", len(calls))
	}
	for _, c := range calls {
		procwait.Until(context.Background(), t, func() bool { return subprocesstest.Exited(c.PID) })
	}
}

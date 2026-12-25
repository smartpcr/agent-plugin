package stubforge_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
func run(ctx context.Context, t *testing.T, program string, o subprocess.RunOptions, args ...string) (subprocess.Result, error) {
	t.Helper()
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{})
	path, err := subprocess.Lookup(program, env)
	if err != nil {
		t.Fatal(err)
	}
	if o.Timeout == 0 {
		o.Timeout = time.Minute
	}
	return subprocess.Run(ctx, subprocess.Spec{Argv: append([]string{path}, args...),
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
		r, err := run(context.Background(), t, c.program, subprocess.RunOptions{}, c.args...)
		if err != nil || r.ExitCode != c.exit || string(r.Stdout.Bytes) != c.stdout {
			t.Errorf("%s %v = exit %d, stdout %q, %v; want exit %d, %q", c.program, c.args, r.ExitCode, r.Stdout.Bytes, err, c.exit, c.stdout)
		}
	}

	s.Script(stubforge.GH, stubforge.Reply{Verb: "pr view", Stdout: "second"})
	if r, err := run(context.Background(), t, "gh", subprocess.RunOptions{}, "pr", "view", "7"); err != nil || string(r.Stdout.Bytes) != "second" {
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

func TestServeAnswersFromTheScriptBesideIt(t *testing.T) {
	for _, c := range []struct {
		name, script   string
		noDir          bool
		exit           int
		stdout, stderr string
	}{
		{name: "no directory for the call log", noDir: true, exit: stubforge.ExitUnscripted, stderr: "calls.jsonl"},
		{name: "no script", exit: stubforge.ExitUnscripted, stderr: "gh.script.json"},
		{name: "a script that is not JSON", script: "{", exit: stubforge.ExitUnscripted, stderr: "JSON"},
		{name: "a slow reply", script: `[{"verb":"pr view","slow":20000000,"stdout":"late","exit":3}]`, exit: 3, stdout: "late"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if c.script != "" {
				if err := os.WriteFile(filepath.Join(dir, "gh.script.json"), []byte(c.script), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if c.noDir {
				dir = filepath.Join(dir, "missing")
			}
			var stdout, stderr bytes.Buffer
			start := time.Now()
			exit := stubforge.Serve(filepath.Join(dir, "gh"), []string{"pr", "view", "7"}, &stdout, &stderr)
			if exit != c.exit || stdout.String() != c.stdout || !strings.Contains(stderr.String(), c.stderr) {
				t.Errorf("exit %d, stdout %q, stderr %q; want %d, %q, %q", exit, stdout.String(), stderr.String(), c.exit, c.stdout, c.stderr)
			}
			if took := time.Since(start); c.stdout == "late" && took < 20*time.Millisecond {
				t.Errorf("answered after %s, want the reply's wait", took)
			}
		})
	}
}

func TestMainWithoutAnExecutablePathLogsNoCall(t *testing.T) {
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	exit := stubforge.Main(func() (string, error) { return "", errors.New("no path") }, []string{"pr", "view", "7"}, &stdout, &stderr)
	if exit != stubforge.ExitUnscripted || stdout.Len() != 0 || stderr.String() != "stubforge: no path\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", exit, stdout.String(), stderr.String())
	}
	if left, err := os.ReadDir("."); err != nil || len(left) != 0 {
		t.Errorf("current directory holds %v, %v; want nothing", left, err)
	}
}

func TestSlowAndFloodingStubsAreEndedByTheReader(t *testing.T) {
	s := stubforge.Install(t)
	s.UsePath(t)
	s.Script(stubforge.GLab,
		stubforge.Reply{Verb: "mr view", Slow: time.Hour},
		stubforge.Reply{Verb: "mr list", Flood: 2 << 20})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { // stop the slow stub once it has logged its call, however slowly it starts
		defer cancel()
		for len(s.Calls()) == 0 && ctx.Err() == nil {
			<-time.After(20 * time.Millisecond)
		}
	}()
	_, slow := run(ctx, t, "glab", subprocess.RunOptions{}, "mr", "view")
	_, flood := run(context.Background(), t, "glab", subprocess.RunOptions{MaxOutput: 1 << 20}, "mr", "list")
	if !herr.Has(slow, subprocess.ReasonCanceled) || !herr.Has(flood, subprocess.ReasonOutputLimit) {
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

//go:build linux

package hooks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks/dialect"
)

// TestMain lets this binary be the launch stage of a confined hook.
func TestMain(m *testing.M) {
	if code, ok := launch.ServeIfAsked(os.Args[1:], os.Stderr); ok {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// Under bubblewrap a hook cannot write outside the workspace, and the failed
// write is in the session's record. The same hook from a source that says
// confine: none can, and is recorded as unconfined.
//
//dsh:test DH-T-XHOOKS-1
func TestConfinedHookCannotWriteOutsideTheWorkspace(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	box := must(local.New(t.Context(), local.Config{}, []local.Backend{local.Bwrap()}))
	t.Cleanup(func() { _ = box.Close() })
	if st := box.Describe(t.Context()); len(st) != 1 || !st[0].Available {
		t.Skipf("bubblewrap cannot confine here: %+v", st)
	}
	// The sandbox hides the host's temporary files, so the hook's program lies in
	// the workspace and the outside directory in the home.
	project := t.TempDir()
	plugin := filepath.Join(project, "plugin")
	must(0, os.Rename(pluginRoot(t), plugin))
	outside := must(os.MkdirTemp(must(os.UserHomeDir()), "dsh-hooks-outside-"))
	t.Cleanup(func() { _ = os.RemoveAll(outside) })
	held, free := filepath.Join(project, "held.json"), filepath.Join(project, "free.json")
	for path, name := range map[string]string{held: "held", free: "free"} {
		write(t, path, `"`+plugin+`/stub-hook" -record "`+project+`/`+name+`" -touch "`+outside+`/`+name+`"`)
	}
	p := newPlant(t, project, box, hooks.Config{Sources: []hooks.Source{
		{Dialect: dialect.ClaudeCode, Path: held}, {Dialect: dialect.ClaudeCode, Path: free, Confine: hooks.ConfineNone}}}, calls(1)...)
	p.ask("go")
	for name, wrote := range map[string]bool{"held": false, "free": true} {
		if !recorded(filepath.Join(project, name)) {
			t.Errorf("the %s hook did not run", name)
		}
		if _, err := os.Stat(filepath.Join(outside, name)); (err == nil) != wrote {
			t.Errorf("the %s hook's write outside: %v", name, err)
		}
	}
	in, out := p.results()
	if len(in) != 2 {
		t.Fatalf("results %+v", out)
	}
	for i := range in {
		t.Logf("hook/invoked %s", must(json.Marshal(in[i])))
		t.Logf("hook/result %s", must(json.Marshal(out[i])))
		want, failed := "none", false
		if in[i].Source == held {
			want, failed = "session", true
		}
		if in[i].Confine != want || strings.Contains(out[i].StderrSummary, "stub-hook: touch:") != failed {
			t.Errorf("%s: confine %s, stderr %q", in[i].Source, in[i].Confine, out[i].StderrSummary)
		}
	}
}

// The sandbox turns a signal into an exit code. A confined line that is one
// command still tells an interrupted program, which fails as onFailure says, from
// one that chose the code; so do its input and a missing program's failure.
func TestConfinedLineTellsASignalFromACode(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	box := must(local.New(t.Context(), local.Config{}, []local.Backend{local.Bwrap()}))
	t.Cleanup(func() { _ = box.Close() })
	if st := box.Describe(t.Context()); len(st) != 1 || !st[0].Available {
		t.Skipf("bubblewrap cannot confine here: %+v", st)
	}
	dir := t.TempDir()
	for name, body := range map[string]string{"int": "kill -INT $$; sleep 1", "pipe": "kill -PIPE $$; sleep 1", "kill": "kill -9 $$",
		"own": "exit $1", "echo": "cat; exit 0"} {
		must(0, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700))
	}
	dirs := workdirtest.New()
	dirs.Set("s", dir, dir)
	resolver := &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: dirs}
	r := &hooks.Runner{Confine: func(ctx context.Context, id session.ID, argv []string) (sandbox.Launch, error) {
		return box.Prepare(ctx, must(resolver.Resolve(ctx, sandbox.Request{Session: id})), argv)
	}}
	for _, c := range []struct {
		line string
		exit int
		want hooks.Failure
	}{
		{line: "./int", want: hooks.FailureKilled}, {line: "./pipe", want: hooks.FailureKilled}, {line: "./kill", want: hooks.FailureKilled},
		{line: "./own 130", exit: 130}, {line: "./own 141", exit: 141}, {line: "./own 137", exit: 137}, {line: "./own 2", exit: 2},
		{line: "./own 127", exit: 127}, {line: "./no-such", want: hooks.FailureStart},
		{line: "./echo"},
	} {
		out, _ := r.Run(t.Context(), hooks.Command{Line: c.line, Dir: dir, Session: "s"}, []byte(`{"systemMessage":"read"}`), hooks.RunOptions{Point: hooks.PreToolUse})
		if out.Failure != c.want || c.want == "" && (out.Exit == nil || *out.Exit != c.exit) {
			t.Errorf("%s: %+v", c.line, out)
		}
		if strings.Contains(out.Stderr, "[1]") {
			t.Errorf("%s: the job's status shows in %q", c.line, out.Stderr)
		}
		if c.line == "./echo" && !strings.Contains(fmt.Sprintf("%+v", out), "read") {
			t.Errorf("the job did not read its input: %+v", out)
		}
	}
}

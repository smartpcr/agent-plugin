package oar

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/oarstub"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

func TestMain(m *testing.M) { oarstub.Main(m) }

// stubConfig is a claude instance whose Node is this test binary playing s.
func stubConfig(t *testing.T, s oarstub.Script) Config {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pkg := t.TempDir()
	if err := os.WriteFile(filepath.Join(pkg, "package.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	v := s.Value(t)
	return Config{Runtime: "claude", LaunchArgs: []string{"--permission-mode", "dontAsk"}, Node: exe, Package: pkg,
		Env: map[string]*string{oarstub.Env: &v}, StopGrace: 100 * time.Millisecond}
}

func newRunner(t *testing.T, o Options) *Runner {
	t.Helper()
	if o.Home == "" {
		o.Home = filepath.Join(t.TempDir(), "home")
		if err := home.Ensure(home.New(o.Home)); err != nil {
			t.Fatal(err)
		}
	}
	r, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}

// delegate runs one task to its end; a start failure is the error.
func delegate(t *testing.T, r *Runner) (subagent.Result, error) {
	t.Helper()
	run, err := r.Start(t.Context(), subagent.RunRequest{Prompt: "copy the file", Cwd: t.TempDir()})
	if err != nil {
		return subagent.Result{}, err
	}
	<-run.Done()
	return run.Result(), nil
}

// Stage 8.4: a hanging OAR child is stopped at the 1 h cap, settles
// failed{timeout} and is reported outside the sandbox.
func TestHangingRunStoppedAtCap(t *testing.T) {
	dir, clk, reg := t.TempDir(), clock.NewManual(time.Unix(0, 0)), subprocess.NewRegistry()
	r := newRunner(t, Options{Config: stubConfig(t, oarstub.Script{Hang: oarstub.HangTurn, Dir: dir}), Registry: reg, Clock: clk})
	run, err := r.Start(t.Context(), subagent.RunRequest{Prompt: "copy the file", Cwd: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var seen oarstub.Seen
	procwait.Until(t.Context(), t, func() bool { seen, _ = oarstub.Read(dir); return seen.Hanging })
	clk.Advance(time.Hour - time.Second)
	select {
	case <-run.Done():
		t.Fatalf("the run ended before its cap: %+v", run.Result())
	case <-time.After(100 * time.Millisecond):
	}
	clk.Advance(time.Second)
	<-run.Done()
	res := run.Result()
	if res.Stop != subagent.StopError || !strings.Contains(res.Diagnostic, "timeout") || !strings.Contains(res.Diagnostic, "outside the sandbox") {
		t.Errorf("result = %+v; want an error naming the timeout and that it ran outside the sandbox", res)
	}
	if res.Confined != subagent.ConfinedByProduct || res.Cleanup != subagent.CleanupOK {
		t.Errorf("confined, cleanup = %q, %q; want by-product, ok", res.Confined, res.Cleanup)
	}
	if !subprocesstest.Exited(seen.Pid) || len(reg.Live()) != 0 {
		t.Errorf("the child %d is still there", seen.Pid)
	}
}

// The cap covers the start too: a native session that never opens.
func TestHangingStartStoppedAtCap(t *testing.T) {
	dir, clk := t.TempDir(), clock.NewManual(time.Unix(0, 0))
	r := newRunner(t, Options{Config: stubConfig(t, oarstub.Script{Hang: oarstub.HangStart, Dir: dir}), Clock: clk})
	failed := make(chan error, 1)
	go func() {
		_, err := r.Start(t.Context(), subagent.RunRequest{Prompt: "x", Cwd: dir})
		failed <- err
	}()
	procwait.Until(t.Context(), t, func() bool { s, _ := oarstub.Read(dir); return s.Hanging })
	clk.Advance(time.Hour)
	if err := <-failed; err == nil || !strings.Contains(err.Error(), "deadline (timeout)") {
		t.Errorf("Start = %v; want the deadline", err)
	}
	if s, _ := oarstub.Read(dir); !subprocesstest.Exited(s.Pid) {
		t.Error("the child is still there")
	}
}

func TestAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		texts []oarstub.Text
		want  string
	}{
		"last message, joined from its deltas": {[]oarstub.Text{{ID: "a", Text: "looking"}, {ID: "b", Text: "do"}, {ID: "b", Text: "ne"}, {ID: "c", Text: " "}}, "done"},
		"unlabelled text is joined":            {[]oarstub.Text{{Text: "all "}, {Text: "of it"}}, "all of it"},
		"no text":                              {[]oarstub.Text{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := delegate(t, newRunner(t, Options{Config: stubConfig(t, oarstub.Script{Texts: c.texts})}))
			if err != nil || res.Stop != subagent.StopCompleted || res.Output != c.want || res.Confined != subagent.ConfinedByProduct {
				t.Errorf("result = %+v, %v; want completed %q, by-product", res, err, c.want)
			}
		})
	}
}

// What the child does wrong becomes a stage and a category; nothing it wrote on
// standard error or as detail reaches the parent.
func TestFailures(t *testing.T) {
	const secret = "sk-native-detail"
	for name, c := range map[string]struct {
		script oarstub.Script
		want   string
		is     error
	}{
		"old node":          {oarstub.Script{Node: "22.3.0"}, "bridge unavailable (Node.js 24 or later is needed)", subagent.ErrUnavailable},
		"unsupported OAR":   {oarstub.Script{OAR: "0.68.0"}, "is not a 0.67 release", subagent.ErrUnavailable},
		"package broken":    {oarstub.Script{Failure: "load-failed"}, "could not be loaded", subagent.ErrUnavailable},
		"runtime unknown":   {oarstub.Script{Runtimes: []string{"codex"}}, "runtime unavailable (OAR has no runtime claude)", subagent.ErrUnavailable},
		"runtime missing":   {oarstub.Script{Installation: "not_found"}, "the program of claude is not found", subagent.ErrUnavailable},
		"start failed":      {oarstub.Script{StartLines: []string{`{"type":"turn","outcome":"failed","category":"authentication","detail":"` + secret + `"}`}}, "start failed (authentication)", nil},
		"text before open":  {oarstub.Script{StartLines: []string{`{"type":"text","text":"x"}`}}, "protocol (an unknown or misplaced message)", external.ErrProtocol},
		"turn failed":       {oarstub.Script{Stderr: secret, TurnLines: []string{`{"type":"turn","outcome":"failed","category":"rate_limit","detail":"` + secret + `"}`}}, "turn failed (rate_limit)", nil},
		"category is prose": {oarstub.Script{TurnLines: []string{`{"type":"turn","outcome":"rejected","category":"token ` + secret + `"}`}}, "turn failed (unknown)", nil},
		"asks a person":     {oarstub.Script{TurnLines: []string{`{"type":"request"}`}}, "asked for an approval or input", nil},
		"not JSON":          {oarstub.Script{TurnLines: []string{"hello"}}, "protocol (a line is not a message)", nil},
		"unknown message":   {oarstub.Script{TurnLines: []string{`{"type":"surprise"}`}}, "protocol (an unknown or misplaced message)", nil},
		"oversized line":    {oarstub.Script{LongLine: maxLine + 1}, "protocol (a line is too long or unreadable)", nil},
		"after the turn":    {oarstub.Script{TurnLines: []string{`{"type":"turn","outcome":"completed"}`, `{"type":"text","text":"more"}`}}, "protocol (output after the turn)", nil},
		"unknown outcome":   {oarstub.Script{TurnLines: []string{`{"type":"turn","outcome":"paused"}`}}, "protocol (an unknown outcome)", nil},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := delegate(t, newRunner(t, Options{Config: stubConfig(t, c.script)}))
			got := res.Diagnostic
			if err != nil {
				got = err.Error()
			} else if res.Stop != subagent.StopError {
				t.Errorf("stop = %q; want error", res.Stop)
			}
			if !strings.Contains(got, c.want) || strings.Contains(got, secret) {
				t.Errorf("failure = %q; want %q and no native detail", got, c.want)
			}
			if c.is != nil && !errors.Is(err, c.is) {
				t.Errorf("Start = %v; want %v", err, c.is)
			}
		})
	}
}

func TestNativeAbort(t *testing.T) {
	res, err := delegate(t, newRunner(t, Options{Config: stubConfig(t, oarstub.Script{TurnLines: []string{`{"type":"turn","outcome":"aborted"}`}})}))
	if err != nil || res.Stop != subagent.StopAborted {
		t.Errorf("result = %+v, %v; want aborted", res, err)
	}
}

func TestMissingPrerequisites(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	noNode, noPkg := stubConfig(t, oarstub.Script{}), stubConfig(t, oarstub.Script{})
	noNode.Node, noPkg.Package = missing, missing
	for want, c := range map[string]Config{"Node.js was not found: " + missing: noNode, "@botiverse/oar was not found: " + missing: noPkg} {
		if _, err := delegate(t, newRunner(t, Options{Config: c})); !errors.Is(err, subagent.ErrUnavailable) || !strings.Contains(err.Error(), want) {
			t.Errorf("Start = %v; want unavailable, %q", err, want)
		}
	}
}

// The run leaves the host's sandbox, so what only the sandbox could keep is
// refused before a child starts.
func TestRefusesWhatOnlyASandboxKeeps(t *testing.T) {
	dir := t.TempDir()
	c := stubConfig(t, oarstub.Script{Dir: dir})
	r := newRunner(t, Options{Config: c})
	for name, req := range map[string]subagent.RunRequest{
		"isolated":  {Prompt: "x", WriteRoots: []string{dir}},
		"read-only": {Prompt: "x", Sandbox: sandbox.ReadOnly},
		"no task":   {Prompt: " \n"},
	} {
		if _, err := r.Start(t.Context(), req); err == nil {
			t.Errorf("%s: Start succeeded", name)
		}
	}
	if _, started := oarstub.Read(dir); started {
		t.Error("a refused run started a child")
	}
	c.LaunchArgs = []string{"--permission-mode=plan"}
	run, err := newRunner(t, Options{Config: c}).Start(t.Context(), subagent.RunRequest{Prompt: "x", Cwd: dir, Sandbox: sandbox.ReadOnly})
	if err != nil {
		t.Fatalf("a read-only native agent was refused: %v", err)
	}
	<-run.Done()
}

func TestChildInput(t *testing.T) {
	t.Setenv("OAR_TEST_DROPPED", "x")
	t.Setenv("OAR_TEST_API_KEY", "x")
	dir, cwd := t.TempDir(), t.TempDir()
	c := stubConfig(t, oarstub.Script{Dir: dir})
	added := "y"
	c.Env["OAR_TEST_DROPPED"], c.Env["OAR_TEST_ADDED"], c.Model = nil, &added, "m1"
	run, err := newRunner(t, Options{Config: c}).Start(t.Context(), subagent.RunRequest{Prompt: "copy\nit", Cwd: cwd})
	if err != nil {
		t.Fatal(err)
	}
	<-run.Done()
	seen, _ := oarstub.Read(dir)
	has := func(name string) bool {
		return slices.ContainsFunc(seen.Env, func(e string) bool { return strings.HasPrefix(e, name+"=") })
	}
	if has("OAR_TEST_DROPPED") || has("OAR_TEST_API_KEY") || !slices.Contains(seen.Env, "OAR_TEST_ADDED=y") {
		t.Error("the child's environment holds a removed or secret name, or lacks the added one")
	}
	var open struct {
		Runtime, Dir, Model string
		LaunchArgs          []string
	}
	var prompt struct{ ID, Text string }
	if err := errors.Join(json.Unmarshal(seen.Open, &open), json.Unmarshal(seen.Prompt, &prompt)); err != nil {
		t.Fatal(err)
	}
	if open.Runtime != "claude" || open.Dir != cwd || open.Model != "m1" || !slices.Equal(open.LaunchArgs, c.LaunchArgs) || prompt.Text != "copy\nit" || prompt.ID == "" {
		t.Errorf("open = %+v, prompt = %+v", open, prompt)
	}
}

// Unloading stops a live run, waits for its tree and removes the script.
func TestCloseStopsLiveRuns(t *testing.T) {
	dir := t.TempDir()
	r := newRunner(t, Options{Config: stubConfig(t, oarstub.Script{Hang: oarstub.HangTurn, Dir: dir})})
	run, err := r.Start(context.Background(), subagent.RunRequest{Prompt: "x", Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if res := run.Result(); res.Stop != subagent.StopAborted {
		t.Errorf("result = %+v; want aborted", res)
	}
	seen, _ := oarstub.Read(dir)
	if _, err := os.Stat(r.script); !subprocesstest.Exited(seen.Pid) || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("after Close: the child is there, or the script is (%v)", err)
	}
	if _, err := r.Start(t.Context(), subagent.RunRequest{Prompt: "x", Cwd: dir}); !errors.Is(err, subagent.ErrUnavailable) {
		t.Errorf("Start after Close = %v; want unavailable", err)
	}
}

func TestPosture(t *testing.T) {
	for _, c := range []struct {
		runtime, args string
		want          posture
	}{
		{"claude", "", postureOpen},
		{"claude", "--permission-mode dontAsk", postureRestricted},
		{"claude", "--permission-mode=plan", postureReadOnly},
		{"claude", "--permission-mode plan --permission-mode acceptEdits", postureRestricted},
		{"claude", "--permission-mode plan --permission-mode bypassPermissions", postureOpen},
		{"claude", "--permission-mode dontAsk --dangerously-skip-permissions", postureOpen},
		{"claude", "--permission-mode", postureOpen},
		{"codex", "-c sandbox_mode=workspace-write", postureRestricted},
		{"codex", `--config=sandbox_mode="read-only"`, postureReadOnly},
		{"codex", "-csandbox_mode=read-only -c model=x", postureReadOnly},
		{"codex", "-c sandbox_mode=danger-full-access", postureOpen},
		{"codex", "-c model=x", postureOpen},
		{"codex", "-c sandbox_mode=read-only --yolo", postureOpen},
		{"gemini", "--permission-mode plan", postureOpen},
	} {
		if got := postureOf(c.runtime, strings.Fields(c.args)); got != c.want {
			t.Errorf("postureOf(%s, %s) = %d; want %d", c.runtime, c.args, got, c.want)
		}
	}
	open := Config{Runtime: "claude"}
	if err := open.validate(); err == nil || !strings.Contains(err.Error(), "allowPermissionBypass") {
		t.Errorf("validate = %v; want the unrestricted instance refused", err)
	}
	open.AllowPermissionBypass = true
	if err := open.validate(); err != nil {
		t.Errorf("validate = %v; want the bypass accepted", err)
	}
}

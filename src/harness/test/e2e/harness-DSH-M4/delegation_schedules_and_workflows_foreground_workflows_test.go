//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/engine"
	wtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

var (
	fwfOuterT *testing.T
	// fwfBin is the dsh binary built once for the suite, on the test goroutine.
	fwfBin string
)

// fwfSchemaGolden is the schema golden the workflow tool's own package commits.
var fwfSchemaGolden = filepath.Join("..", "..", "..", "internal", "delegate", "workflow", "tools", "testdata", "workflow", "schema.golden")

const fwfRoot = "ROOT-WORKFLOW-PROMPT: loop over dsh tool call"

type fwfState struct {
	tb     *sllTB
	ctx    context.Context
	cancel context.CancelFunc

	// TC-17: the real dsh host.
	home, work, keep, calls, errs, probe string
	loops                                int // 0 loops until stopped
	h                                    *sdk.Harness
	ses                                  *sdk.Session
	stderr                               *testkit.Buffer
	hostClosed                           bool
	accepted                             []string // the calls file as the run left it

	// schema golden.
	decl   *tools.Declaration
	schema []byte

	// stop ladder.
	eng  *engine.Engine
	clk  *fwfClock
	tree *fwfTree
	sup  *fwfSup
	rec  *fwfCalls
	run  workflow.Run
	res  workflow.Result
}

func (s *fwfState) try(f func() error) error { return sllTry(s.tb, f) }

// ---------------------------------------------------------------------------
// TC-17: a real dsh host whose workflow script loops over `dsh tool call`.

// fwfModel is the fake route: its first reply calls the workflow tool with the
// script, every later one ends the turn.
func fwfModel(tb *sllTB, script, interpreter string) string {
	call := amsTool("w1", "workflow", map[string]any{
		"meta":        map[string]string{"name": "token-loop", "description": "loops over dsh tool call"},
		"script":      script,
		"interpreter": interpreter,
	})
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			amsSSE(w, call, amsCalls)
			return
		}
		amsSSE(w, amsAnswer("the workflow ended"))
	}))
	tb.Cleanup(srv.Close)
	return srv.URL
}

// fwfLayer is twmLayer plus the read tool at the root: wire.sdk binds no preset
// to its sessions, so only root tools are in the step the script reaches.
func fwfLayer(url string) string {
	return strings.Replace(twmLayer(url), "    - id: workflow.engine\n",
		"    - id: fwf.read\n      name: fs.tools\n      config: {tools: [read]}\n    - id: workflow.engine\n", 1)
}

// fwfScript keeps the script's endpoint and token in keep, then calls
// `dsh tool call read` loops times (forever when loops is 0), appending each
// call's exit status to calls.
func fwfScript(bin, keep, calls, errs, probe string, loops int) (script, interpreter string) {
	if runtime.GOOS == "windows" {
		q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
		cond, pause := "$true", "Start-Sleep -Milliseconds 100\n"
		if loops > 0 {
			cond, pause = fmt.Sprintf("$i -lt %d", loops), ""
		}
		return "$dsh = " + q(bin) + "\n" +
			"Set-Content -LiteralPath " + q(keep) + " -Value @($env:" + tools.EnvEndpoint + ", $env:" + tools.EnvToken + ")\n" +
			"$i = 0\n" +
			"while (" + cond + ") {\n" +
			"& $dsh tool call read --arg " + q("file_path="+probe) + " > $null 2>> " + q(errs) + "\n" +
			"Add-Content -LiteralPath " + q(calls) + " -Value $LASTEXITCODE\n" +
			"$i++\n" + pause +
			"}\n" +
			"Write-Output ('{\"loops\":' + $i + '}')\n", "pwsh"
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	cond, pause := ":", "sleep 0.1\n"
	if loops > 0 {
		cond, pause = fmt.Sprintf(`[ "$i" -lt %d ]`, loops), ""
	}
	return "dsh=" + q(bin) + "\n" +
		"printf '%s\\n%s\\n' \"$" + tools.EnvEndpoint + "\" \"$" + tools.EnvToken + "\" > " + q(keep) + "\n" +
		"i=0\n" +
		"while " + cond + "; do\n" +
		"\"$dsh\" tool call read --arg " + q("file_path="+probe) + " >/dev/null 2>>" + q(errs) + "\n" +
		"echo $? >> " + q(calls) + "\n" +
		"i=$((i+1))\n" + pause +
		"done\n" +
		"printf '{\"loops\":%d}\\n' \"$i\"\n", "bash"
}

func fwfLines(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Fields(strings.ReplaceAll(string(b), "\r", ""))
}

func (s *fwfState) realDshHost() error {
	return s.try(func() error {
		s.home = temphome.New(s.tb).Root()
		s.work = s.tb.TempDir()
		leak := s.tb.TempDir()
		s.keep, s.calls, s.errs = filepath.Join(leak, "keep"), filepath.Join(leak, "calls"), filepath.Join(leak, "errs")
		s.probe = filepath.Join(s.work, "probe.txt")
		return os.WriteFile(s.probe, []byte("probe\n"), 0o600)
	})
}

func (s *fwfState) scriptLoops(until string) error {
	s.loops = 0
	if until != "until it is stopped" {
		if _, err := fmt.Sscanf(until, "%d times and exits", &s.loops); err != nil || s.loops <= 0 {
			return fmt.Errorf("loop shape %q", until)
		}
	}
	return s.try(func() error {
		script, interpreter := fwfScript(fwfBin, s.keep, s.calls, s.errs, s.probe, s.loops)
		url := fwfModel(s.tb, script, interpreter)
		layer := fwfLayer(url)
		if !strings.Contains(layer, "name: fs.tools") {
			return errors.New("the read tool was not added to the layer")
		}
		temphome.Layer(s.tb, s.home, profile.SDK, layer)
		env := []string{tools.EnvEndpoint + "=", tools.EnvToken + "=", "ANTHROPIC_API_KEY=", "OPENAI_API_KEY="}
		if runtime.GOOS != "windows" {
			// The endpoint's Unix socket path must stay under sun_path's bound.
			rt, err := os.MkdirTemp("", "dshfwf-")
			if err != nil {
				return err
			}
			s.tb.Cleanup(func() { _ = os.RemoveAll(rt) })
			env = append(env, "XDG_RUNTIME_DIR="+rt)
		}
		s.stderr = &testkit.Buffer{}
		h, err := sdk.Start(s.ctx, sdk.Options{Bin: fwfBin, Home: s.home, Dir: s.work, Env: env, Stderr: s.stderr,
			ClientInfo: protocol.Implementation{Name: "fwf-e2e", Version: "1"}})
		if err != nil {
			return fmt.Errorf("start dsh: %w\n%s", err, s.stderr)
		}
		s.h = h
		s.tb.Cleanup(func() {
			if !s.hostClosed {
				_ = h.Close(context.Background())
			}
		})
		ses, err := h.Create(s.ctx, sdk.CreateOptions{Cwd: s.work, Model: &protocol.ModelRoute{Provider: "fake", Model: "scripted"}})
		if err != nil {
			return fmt.Errorf("create session: %w\n%s", err, s.stderr)
		}
		s.ses = ses
		return nil
	})
}

func (s *fwfState) diag() string {
	errs, _ := os.ReadFile(s.errs)
	return fmt.Sprintf("calls %v\nscript stderr:\n%s\ndsh stderr:\n%s", fwfLines(s.calls), errs, s.stderr)
}

func (s *fwfState) runStopped() error {
	if _, err := s.ses.Prompt(s.ctx, sdk.Input{Text: fwfRoot}); err != nil {
		return fmt.Errorf("prompt: %w\n%s", err, s.stderr)
	}
	deadline := time.Now().Add(2 * time.Minute)
	for len(fwfLines(s.calls)) < 2 {
		if time.Now().After(deadline) {
			return fmt.Errorf("the script never looped twice\n%s", s.diag())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(fwfLines(s.keep)) != 2 {
		return fmt.Errorf("the script kept no endpoint and token: %q", fwfLines(s.keep))
	}
	// What the live run saw: a call cut short by the stop is not counted.
	s.accepted = fwfLines(s.calls)
	if err := s.ses.Cancel(s.ctx, sdk.CancelOptions{Scope: "turn"}); err != nil {
		return fmt.Errorf("cancel: %w\n%s", err, s.stderr)
	}
	return nil
}

func (s *fwfState) runFinishes() error {
	res, err := s.ses.Run(s.ctx, sdk.Input{Text: fwfRoot})
	if err != nil {
		return fmt.Errorf("run: %w\n%s", err, s.diag())
	}
	if res.FinalResponse != "the workflow ended" {
		return fmt.Errorf("the turn ended %q (%s), want the model's answer after the workflow call\n%s", res.FinalResponse, res.FinishReason, s.diag())
	}
	s.accepted = fwfLines(s.calls)
	if len(s.accepted) != s.loops {
		return fmt.Errorf("the finished script made %d calls, want %d\n%s", len(s.accepted), s.loops, s.diag())
	}
	return nil
}

func (s *fwfState) callsAccepted() error {
	if len(s.accepted) == 0 {
		return fmt.Errorf("the script made no call while its run lived\n%s", s.diag())
	}
	for i, c := range s.accepted {
		if c != "0" {
			return fmt.Errorf("call %d of the live run exited %s, want 0\n%s", i+1, c, s.diag())
		}
	}
	return nil
}

func (s *fwfState) oldTokenRejected(code string) error {
	kept := fwfLines(s.keep)
	if len(kept) != 2 {
		return fmt.Errorf("kept endpoint and token %q", kept)
	}
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "DSH_") {
			env = append(env, kv)
		}
	}
	// The host, and so its endpoint, is still up: only the token is gone.
	late := exec.CommandContext(s.ctx, fwfBin, "tool", "call", "read", "--arg", "file_path="+s.probe)
	late.Env = append(env, "DSH_HOME="+s.home, tools.EnvEndpoint+"="+kept[0], tools.EnvToken+"="+kept[1])
	out, _ := late.CombinedOutput()
	if late.ProcessState == nil || late.ProcessState.ExitCode() == 0 || !strings.Contains(string(out), code) {
		exit := -1
		if late.ProcessState != nil {
			exit = late.ProcessState.ExitCode()
		}
		return fmt.Errorf("old token: exit %d, want non-zero with %s\n%s", exit, code, out)
	}
	if strings.Contains(string(out), kept[1]) {
		return errors.New("the rejection echoed the token")
	}
	return nil
}

// fwfLog is session id's records of type typ in the home's database.
func fwfLog(ctx context.Context, dir, id, typ string) ([]string, error) {
	st, err := sqlite.Open(ctx, home.New(dir).DB())
	if err != nil {
		return nil, err
	}
	defer func() { _ = st.Close(ctx) }()
	rd, err := st.OpenRead(ctx, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rd.Close(ctx) }()
	recs, err := rd.Read(ctx, 0, 0, store.ReadOptions{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range recs {
		if r.Type == typ {
			out = append(out, r.Payload)
		}
	}
	return out, nil
}

func (s *fwfState) logRecordsRunEnd(stop string) error {
	s.hostClosed = true
	if err := s.h.Close(s.ctx); err != nil {
		s.tb.Logf("close: %v", err)
	}
	ends, err := fwfLog(s.ctx, s.home, s.ses.ID, workflow.RunEndType.Name())
	if err != nil {
		return err
	}
	if len(ends) != 1 {
		return fmt.Errorf("run ends %v, want 1\n%s", ends, s.diag())
	}
	var end workflow.RunEnd
	if err := json.Unmarshal([]byte(ends[0]), &end); err != nil {
		return err
	}
	if string(end.Stop) != stop || end.Cleanup.State != workflow.CleanupComplete {
		return fmt.Errorf("run end %s, want %s with a complete cleanup", ends[0], stop)
	}
	return nil
}

// ---------------------------------------------------------------------------
// The workflow tool's schema against its committed golden.

func (s *fwfState) toolDeclaration(name string) error {
	d := wtools.Declare(wtools.Deps{}, wtools.Config{})
	if err := d.Err(); err != nil {
		return err
	}
	if d.Name() != name {
		return fmt.Errorf("declared %q, want %q", d.Name(), name)
	}
	s.decl = d
	return nil
}

func (s *fwfState) schemaRendered() error {
	b, err := json.MarshalIndent(s.decl.Schema(), "", "  ")
	if err != nil {
		return err
	}
	s.schema = append(b, '\n')
	return nil
}

func (s *fwfState) equalsGolden(name string) error {
	if !strings.HasSuffix(filepath.ToSlash(fwfSchemaGolden), name) {
		return fmt.Errorf("golden %q is not %s", fwfSchemaGolden, name)
	}
	want, err := os.ReadFile(fwfSchemaGolden)
	if err != nil {
		return err
	}
	if string(want) == string(s.schema) {
		return nil
	}
	w, g := strings.Split(string(want), "\n"), strings.Split(string(s.schema), "\n")
	for i := 0; i < max(len(w), len(g)); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			return fmt.Errorf("schema differs from %s at line %d:\n want %q\n  got %q", name, i+1, wl, gl)
		}
	}
	return fmt.Errorf("schema differs from %s", name)
}

// fwfKeys reports whether key names a property or a required field anywhere.
func fwfKeys(v any, key string) bool {
	switch v := v.(type) {
	case map[string]any:
		for k, c := range v {
			if k == key || fwfKeys(c, key) {
				return true
			}
		}
	case []any:
		for _, c := range v {
			if c == key || fwfKeys(c, key) {
				return true
			}
		}
	}
	return false
}

func (s *fwfState) noParameter(name string) error {
	var doc any
	if err := json.Unmarshal(s.schema, &doc); err != nil {
		return err
	}
	if fwfKeys(doc, name) || strings.Contains(string(s.schema), name) {
		return fmt.Errorf("the foreground workflow tool offers %s", name)
	}
	want, err := os.ReadFile(fwfSchemaGolden)
	if err != nil {
		return err
	}
	if strings.Contains(string(want), name) {
		return fmt.Errorf("the committed golden offers %s", name)
	}
	return nil
}

// ---------------------------------------------------------------------------
// The stop ladder over a fake supervisor and a fake clock.

type fwfCalls struct {
	mu sync.Mutex
	l  []string
}

func (c *fwfCalls) add(s string) { c.mu.Lock(); c.l = append(c.l, s); c.mu.Unlock() }
func (c *fwfCalls) get() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.l)
}

// fwfClock fires an After once Advance passes its deadline.
type fwfClock struct {
	mu  sync.Mutex
	now time.Time
	ws  []fwfWaiter
}

type fwfWaiter struct {
	at time.Time
	d  time.Duration
	c  chan time.Time
}

func (k *fwfClock) Now() time.Time { k.mu.Lock(); defer k.mu.Unlock(); return k.now }

func (k *fwfClock) After(d time.Duration) <-chan time.Time {
	k.mu.Lock()
	defer k.mu.Unlock()
	c := make(chan time.Time, 1)
	k.ws = append(k.ws, fwfWaiter{at: k.now.Add(d), d: d, c: c})
	return c
}

func (k *fwfClock) waiting(d time.Duration) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.ContainsFunc(k.ws, func(w fwfWaiter) bool { return w.d == d })
}

func (k *fwfClock) Advance(d time.Duration) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.now = k.now.Add(d)
	keep := k.ws[:0]
	for _, w := range k.ws {
		if !w.at.After(k.now) {
			w.c <- k.now
			continue
		}
		keep = append(keep, w)
	}
	k.ws = keep
}

// fwfTree ignores the interrupt and goes away on the kill.
type fwfTree struct {
	rec          *fwfCalls
	exited, gone chan struct{}
	once         sync.Once
}

func (f *fwfTree) Exited() <-chan struct{} { return f.exited }
func (f *fwfTree) ExitCode() int {
	select {
	case <-f.exited:
		return 137
	default:
		return -1
	}
}
func (f *fwfTree) Gone() <-chan struct{} { return f.gone }
func (f *fwfTree) Interrupt() error      { f.rec.add("interrupt"); return nil }
func (f *fwfTree) Kill() error {
	f.rec.add("kill")
	f.once.Do(func() { close(f.exited); close(f.gone) })
	return nil
}
func (f *fwfTree) Survivors() []string {
	select {
	case <-f.gone:
		return nil
	default:
		return []string{"fake pid 4242"}
	}
}
func (f *fwfTree) Stdout() ([]byte, int64, bool) { return nil, 0, false }
func (f *fwfTree) Sandbox() workflow.Sandbox     { return workflow.Sandbox{} }
func (f *fwfTree) Close()                        { f.rec.add("close") }

type fwfSup struct {
	tree   *fwfTree
	mu     sync.Mutex
	launch []engine.Launch
}

func (s *fwfSup) Launch(_ context.Context, l engine.Launch) (engine.Tree, error) {
	s.mu.Lock()
	s.launch = append(s.launch, l)
	s.mu.Unlock()
	return s.tree, nil
}

// fwfRecLog is the hosting session's log: the types appended, in order.
type fwfRecLog struct {
	mu    sync.Mutex
	types []string
}

func (l *fwfRecLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.types = append(l.types, d.Type())
	return event.Receipt{}, nil
}

func (l *fwfRecLog) Flush(context.Context) (event.Offset, error) { return 0, nil }

func (s *fwfState) fakeEngine(grace string) error {
	g, err := time.ParseDuration(grace)
	if err != nil {
		return err
	}
	s.rec = &fwfCalls{}
	s.clk = &fwfClock{now: time.Unix(1_700_000_000, 0)}
	s.tree = &fwfTree{rec: s.rec, exited: make(chan struct{}), gone: make(chan struct{})}
	s.sup = &fwfSup{tree: s.tree}
	return s.try(func() error {
		e, err := engine.New(engine.Config{Grace: g, SettleTimeout: 30 * time.Second},
			engine.Options{Supervisor: s.sup, RunRoot: s.tb.TempDir(), Clock: s.clk,
				Interpreters: []engine.Interpreter{{Name: "bash", Argv: []string{"/bin/bash"}, Ext: ".sh"}}})
		if err != nil {
			return err
		}
		s.eng = e
		s.tb.Cleanup(func() { _ = e.Close(context.Background()) })
		if e.Config().Grace != g {
			return fmt.Errorf("engine grace %s, want %s", e.Config().Grace, g)
		}
		return nil
	})
}

func (s *fwfState) runningWorkflow() error {
	req := workflow.Request{Owner: agent.Ref{Session: "s-ladder", Incarnation: 1}, Hosting: "call-ladder",
		Meta:      workflow.Meta{Name: "ladder", Description: "a run the test cancels"},
		Script:    workflow.Script{Text: "while :; do dsh tool call read '{}'; done\n"},
		ScriptEnv: []string{tools.EnvEndpoint + "=fake", tools.EnvToken + "=fake-token"},
		Revoke:    func() { s.rec.add("revoke") }, Log: &fwfRecLog{}}
	run, err := s.eng.Start(s.ctx, req)
	if err != nil {
		return err
	}
	s.run = run
	if st := run.Info().State; st != workflow.StateRunning {
		return fmt.Errorf("run state %s, want running", st)
	}
	s.sup.mu.Lock()
	defer s.sup.mu.Unlock()
	if len(s.sup.launch) != 1 || s.sup.launch[0].Grace != s.eng.Config().Grace {
		return fmt.Errorf("supervisor launches %+v, want one carrying the engine's grace", s.sup.launch)
	}
	return nil
}

func (s *fwfState) runCancelled() error {
	s.run.Cancel(errors.New("operator stop"))
	return nil
}

func (s *fwfState) waitFor(what string, ok func() bool) error {
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %s; ladder so far %v", what, s.rec.get())
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

func (s *fwfState) interruptThenGrace(grace string) error {
	g, err := time.ParseDuration(grace)
	if err != nil {
		return err
	}
	if err := s.waitFor("the grace wait", func() bool { return s.clk.waiting(g) }); err != nil {
		return err
	}
	if got := s.rec.get(); !slices.Equal(got, []string{"revoke", "interrupt"}) {
		return fmt.Errorf("while waiting the grace the ladder ran %v, want [revoke interrupt]", got)
	}
	return nil
}

func (s *fwfState) notKilledEarly() error {
	s.clk.Advance(s.eng.Config().Grace - time.Millisecond)
	time.Sleep(20 * time.Millisecond)
	if slices.Contains(s.rec.get(), "kill") {
		return fmt.Errorf("killed before the grace passed: %v", s.rec.get())
	}
	select {
	case <-s.run.Done():
		return errors.New("the run settled before the grace passed")
	default:
	}
	return nil
}

func (s *fwfState) killedAfterGrace() error {
	s.clk.Advance(time.Millisecond)
	if err := s.waitFor("the kill", func() bool { return slices.Contains(s.rec.get(), "kill") }); err != nil {
		return err
	}
	select {
	case <-s.run.Done():
	case <-time.After(10 * time.Second):
		return fmt.Errorf("the run did not settle after the kill; ladder %v", s.rec.get())
	}
	s.res = s.run.Result()
	return nil
}

func (s *fwfState) runEnds(stop string) error {
	r := s.res
	if string(r.Stop) != stop || r.Code != workflow.CodeCancelled || r.Cause != "operator stop" {
		return fmt.Errorf("result stop %s code %s cause %q, want %s by operator stop", r.Stop, r.Code, r.Cause, stop)
	}
	if r.Cleanup.State != workflow.CleanupComplete || len(r.Cleanup.Survivors) != 0 {
		return fmt.Errorf("cleanup %+v, want complete", r.Cleanup)
	}
	if r.ExitCode != -1 {
		return fmt.Errorf("a stopped script reported exit %d, want -1", r.ExitCode)
	}
	if _, held := s.eng.Lookup(s.run.Info().ID); held {
		return errors.New("a settled run is still held")
	}
	return nil
}

func (s *fwfState) ladderRan(order string) error {
	want := strings.Split(order, ", ")
	if got := s.rec.get(); !slices.Equal(got, want) {
		return fmt.Errorf("ladder %v, want %v", got, want)
	}
	return nil
}

// ---------------------------------------------------------------------------

func InitializeScenario_delegation_schedules_and_workflows_foreground_workflows(ctx *godog.ScenarioContext) {
	s := &fwfState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		tctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		*s = fwfState{tb: &sllTB{TB: fwfOuterT}, ctx: tctx, cancel: cancel}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		err := s.tb.finish()
		s.cancel()
		if err != nil && stepErr == nil {
			return c, fmt.Errorf("scenario cleanup: %w", err)
		}
		return c, nil
	})

	ctx.Step(`^a real dsh host on a temp home with the workflow tool mounted$`, s.realDshHost)
	ctx.Step(`^a workflow whose script loops calling "dsh tool call read" (until it is stopped|\d+ times and exits)$`, s.scriptLoops)
	ctx.Step(`^the run is stopped while its script loops$`, s.runStopped)
	ctx.Step(`^the run finishes and its workflow call ends$`, s.runFinishes)
	ctx.Step(`^every "dsh tool call" the script made while its run lived was accepted$`, s.callsAccepted)
	ctx.Step(`^the next "dsh tool call" with the run's old token returns "([^"]+)"$`, s.oldTokenRejected)
	ctx.Step(`^the session log records the run ended "([^"]+)"$`, s.logRecordsRunEnd)

	ctx.Step(`^the "([^"]+)" tool declaration$`, s.toolDeclaration)
	ctx.Step(`^its schema is rendered$`, s.schemaRendered)
	ctx.Step(`^it equals the committed golden "([^"]+)"$`, s.equalsGolden)
	ctx.Step(`^it offers no "([^"]+)" parameter$`, s.noParameter)

	ctx.Step(`^a workflow engine over a fake process supervisor and a fake clock with a (\S+) grace period$`, s.fakeEngine)
	ctx.Step(`^a running workflow whose process tree ignores the interrupt$`, s.runningWorkflow)
	ctx.Step(`^the run is cancelled$`, s.runCancelled)
	ctx.Step(`^the ladder revokes the token and interrupts the tree, then waits the (\S+) grace period$`, s.interruptThenGrace)
	ctx.Step(`^the tree is not killed before the grace period has passed$`, s.notKilledEarly)
	ctx.Step(`^once the grace period passes the ladder kills the tree$`, s.killedAfterGrace)
	ctx.Step(`^the run ends "([^"]+)" with a complete cleanup$`, s.runEnds)
	ctx.Step(`^the ladder ran "([^"]+)" in that order$`, s.ladderRan)
}

func TestE2E_delegation_schedules_and_workflows_foreground_workflows(t *testing.T) {
	fwfOuterT = t
	fwfBin = launcher.Build(t, filepath.Join("..", "..", ".."), "./cmd/dsh", "testhook")
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_delegation_schedules_and_workflows_foreground_workflows,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"delegation_schedules_and_workflows_foreground_workflows.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}

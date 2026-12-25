//go:build e2e

// Stage 8.1 (Hook Runner and Hook File Dialects). The prefix of this file's
// names is hrd. The scenario TB is the mapc suite's, the step trace the mcr one's.
package e2e

import (
	gocmp "cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubhook"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	sblocal "github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks/dialect"
)

const (
	hrdFeature  = "hooks_review_webhooks_loops_oar_and_agent_terminals_hook_runner_and_hook_file_dialects.feature"
	hrdTestdata = "../../../internal/x/hooks/testdata"
	hrdLimit    = 2 * time.Second
	hrdKill     = 5 * time.Second // what stopping a hung hook's tree may add to its limit
	hrdBound    = 4096
)

// hrdSuite is set by the TestE2E entrypoint.
var hrdSuite struct {
	t  *testing.T
	kw map[string][]string
}

func hrdMust[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ---- The rig: x.hooks over the real tools, driver and sessions ----

// hrdPrompter shows the model the step's tools and no more.
type hrdPrompter struct{}

func (hrdPrompter) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Fingerprint: "test"}
	for _, d := range in.View.Tools() {
		a.Tools = append(a.Tools, d.Schema())
	}
	return a, nil
}

func (hrdPrompter) Render(prompt.Assembly) (string, error) { return "", nil }

// hrdSpy keeps the canonical text of each request sent to the scripted model.
type hrdSpy struct {
	driver.Models
	p *hrdPlant
}

func (s hrdSpy) Prepare(ctx context.Context, route vocab.RouteID, model string, c vocab.Controls) (llm.Prepared, error) {
	p, err := s.Models.Prepare(ctx, route, model, c)
	return hrdSpied{p, s.p}, err
}

type hrdSpied struct {
	llm.Prepared
	p *hrdPlant
}

func (s hrdSpied) Stream(ctx context.Context, req session.Request, sink llm.AttemptSink) iter.Seq[vocab.Chunk] {
	s.p.mu.Lock()
	s.p.asked = append(s.p.asked, req.Canonical())
	s.p.mu.Unlock()
	return s.Prepared.Stream(ctx, req, sink)
}

// hrdPlant is one process with the hooks component and the agent lead. Its tools
// are mark, which counts its body's starts, and fail, whose body fails.
type hrdPlant struct {
	t        *mapcTB
	root     *cordis.Context
	sessions session.Service
	agents   agent.Registry
	lead     agent.Handle
	sess     session.Session
	model    *fakemodel.Transport
	bodies   atomic.Int32
	mu       sync.Mutex
	asked    []string
}

// hrdResolver gives the sessions in dir the policy of mode.
func hrdResolver(dir string, mode sandbox.Mode) *sandboxtest.Resolver {
	dirs := workdirtest.New()
	for _, id := range []session.ID{"lead", "child"} {
		dirs.Set(id, dir, dir)
	}
	return &sandboxtest.Resolver{Default: mode, Workdir: dirs}
}

func hrdBoot(t *mapcTB, project string, box sandbox.Service, policy *sandboxtest.Resolver, cfg hooks.Config, turns ...fakemodel.Turn) *hrdPlant {
	p := &hrdPlant{t: t, root: cordis.New(), model: fakemodel.NewTransport(t, turns...)}
	t.Cleanup(p.root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		hrdMust(0, hrdMust(p.root.Use(c, cordis.None{})).Wait())
	}
	var svc tools.Service
	var scopes scope.Table
	hrdMust(0, hrdMust(p.root.Inject([]string{tools.Key.Name(), scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		if svc, err = tools.Key.Get(c); err == nil {
			scopes, err = scope.TableKey.Get(c)
		}
		return err
	})).Wait())
	hrdMust(svc.Register(p.root, tools.Define(tools.Spec[struct{}, string]{Name: "mark", Description: "Mark.",
		Run: func(context.Context, struct{}, tools.Run) (string, error) { p.bodies.Add(1); return "marked", nil }})))
	hrdMust(svc.Register(p.root, tools.Define(tools.Spec[struct{}, string]{Name: "fail", Description: "Fail.",
		Run: func(context.Context, struct{}, tools.Run) (string, error) {
			return "", herr.New("test/broke", "it broke")
		}})))
	st := memstore.New()
	p.agents = agent.NewRegistry(p.root)
	p.sessions = session.NewService(p.root, st, session.Config{})
	hrdMust(session.StoreKey.Provide(p.root, st))
	hrdMust(session.Key.Provide(p.root, p.sessions))
	hrdMust(agent.Agents.Provide(p.root, p.agents))
	hrdMust(workdir.Key.Provide(p.root, policy.Workdir))
	hrdMust(sandbox.ResolverKey.Provide(p.root, policy))
	hrdMust(sandbox.ServiceKey.Provide(p.root, box))
	models := llm.New()
	fakemodel.Register(t, models, "r/a", p.model)
	hrdMust(p.agents.SetFactory(p.root, hrdMust(driver.NewFactory(driver.FactoryOptions{Context: p.root, Scopes: scopes,
		Models: hrdSpy{models, p}, Tools: svc, Prompt: hrdPrompter{}, Sessions: p.sessions}))))
	cfg.Bash = hrdBash()
	hrdMust(0, hrdMust(p.root.Use(hooks.Component, cfg)).Wait())
	p.lead = hrdMust(p.agents.Create(p.root, agent.CreateOptions{Session: "lead", Cwd: project, Model: agent.ModelSelection{Route: "r/a"}}))
	var ok bool
	if p.sess, ok = p.sessions.Get("lead"); !ok {
		t.Fatal("lead has no session")
	}
	return p
}

// hrdBash is this host's bash; on Windows also the one beside the git on PATH.
func hrdBash() string {
	h := shellexec.LocalHost(os.Environ())
	p, err := bash.Find("", h)
	if err != nil && runtime.GOOS == "windows" {
		if g, ok := h.Search("git", nil); ok {
			p, err = bash.Find(filepath.Join(filepath.Dir(filepath.Dir(g)), "bin", "bash.exe"), h)
		}
	}
	return hrdMust(p, err).Path
}

// ask sends lead a prompt and waits for its turn to end.
func (p *hrdPlant) ask(text string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	hrdMust(agent.Send(ctx, p.lead.Agent(), agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: text}))
	hrdMust(0, agent.WaitIdle(ctx, p.lead.Agent()))
}

// requests are the texts of the model requests sent so far.
func (p *hrdPlant) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.asked)
}

// hrdRun is one hook run as the session log has it.
type hrdRun struct {
	in  hooks.Invoked
	out hooks.Result
}

func (p *hrdPlant) runs() (runs []hrdRun) {
	open := map[string]hooks.Invoked{}
	for _, ev := range hrdMust(p.sess.Read(context.Background(), 0, 0)) {
		switch ev.Type() {
		case hooks.InvokedType.Name():
			in := hrdMust(hooks.InvokedType.As(ev))
			open[in.Run] = in
		case hooks.ResultType.Name():
			out := hrdMust(hooks.ResultType.As(ev))
			runs = append(runs, hrdRun{open[out.Run], out})
			delete(open, out.Run)
		}
	}
	if len(open) != 0 {
		p.t.Errorf("hook/invoked without hook/result: %+v", open)
	}
	return runs
}

// ---- One scenario ----

// hrdHook is one hook of a scenario, fired in a session of its own.
type hrdHook struct {
	name string // the scenario's word for it
	bin  string
	at   hooks.Point
	o    stubhook.Options
	// tries are the sessions that fired it: a hung hook may take several, see fire.
	tries []*hrdPlant
}

type hrdState struct {
	tb        *mapcTB
	stub      string
	hooks     []*hrdHook
	onFailure hooks.OnFailure

	box           sandbox.Service
	policy        *sandboxtest.Resolver
	project, home string // the workspace, and the directory outside it
	held, free    string // the hook files without and with confine: none
	plant         *hrdPlant
	events        string // where the nine-point hooks record
}

func (s *hrdState) stubhook() string {
	if s.stub == "" {
		s.stub = stubhook.Build(s.tb)
	}
	return s.stub
}

func (s *hrdState) add(name, bin string, at hooks.Point, o stubhook.Options) {
	s.hooks = append(s.hooks, &hrdHook{name: name, bin: bin, at: at, o: o})
}

func (s *hrdState) hook(name string) *hrdHook {
	i := slices.IndexFunc(s.hooks, func(h *hrdHook) bool { return h.name == name })
	if i < 0 {
		s.tb.Fatalf("the scenario has no %s hook", name)
	}
	return s.hooks[i]
}

// hrdFile writes a Claude Code hook file with one command hook at the point at.
func hrdFile(path string, at hooks.Point, bin string, o stubhook.Options) string {
	h := map[string]any{"type": "command", "command": bin, "args": o.Args()}
	if o.Hang {
		h["timeout"] = hrdLimit.Seconds()
	}
	b := hrdMust(json.Marshal(map[string]any{"hooks": map[string]any{string(at): []any{map[string]any{"hooks": []any{h}}}}}))
	hrdMust(0, os.WriteFile(path, b, 0o600))
	return path
}

// hrdNoBackend is the real sandbox seam on a host that has no backend.
func hrdNoBackend(t *mapcTB) *sblocal.Service {
	box := hrdMust(sblocal.New(context.Background(), sblocal.Config{}, nil))
	t.Cleanup(func() { _ = box.Close() })
	return box
}

func (s *hrdState) exitCodes() {
	s.add("0", s.stubhook(), hooks.PreToolUse, stubhook.Options{
		Stdout: `{"systemMessage":"seen","hookSpecificOutput":{"hookEventName":"PreToolUse","additionalContext":"mind the gap"}}`})
	s.add("2", s.stubhook(), hooks.PreToolUse, stubhook.Options{Exit: 2, Stderr: "not that"})
	s.add("7", s.stubhook(), hooks.PreToolUse, stubhook.Options{Exit: 7, Stderr: "broke"})
}

func (s *hrdState) unanswering() {
	s.add("missing", stubhook.Missing(s.tb), hooks.PreToolUse, stubhook.Options{})
	s.add("killed", s.stubhook(), hooks.PreToolUse, stubhook.Options{Die: true})
	s.add("flooding", s.stubhook(), hooks.PreToolUse, stubhook.Options{Flood: hrdBound + 1})
}

func (s *hrdState) hung(point string) {
	s.add("hung", s.stubhook(), hooks.Point(point), stubhook.Options{Hang: true, Child: true})
}

func (s *hrdState) setOnFailure(v string) { s.onFailure = hooks.OnFailure(v) }

// fire fires each hook in a fresh session. The 2 s limit of a hung hook is the
// product's own clock, and a loaded machine may take longer than that to start
// the hook and its child: every attempt is kept and must settle as the scenario
// says, and there are more until one had both processes running.
func (s *hrdState) fire() {
	for _, h := range s.hooks {
		for range 15 {
			dir := s.tb.TempDir()
			h.o.Record = filepath.Join(dir, "rec")
			path := hrdFile(filepath.Join(dir, "hooks.json"), h.at, h.bin, h.o)
			var turns []fakemodel.Turn
			if h.at == hooks.PreToolUse {
				turns = []fakemodel.Turn{fakemodel.Calls(fakemodel.Tool("c1", "mark", "{}")), fakemodel.Reply("done")}
			}
			p := hrdBoot(s.tb, dir, hrdNoBackend(s.tb), hrdResolver(dir, sandbox.WorkspaceWrite), hooks.Config{
				Sources:   []hooks.Source{{Dialect: dialect.ClaudeCode, Path: path, Confine: hooks.ConfineNone}},
				OnFailure: s.onFailure, MaxOutputBytes: hrdBound}, turns...)
			p.ask("go")
			h.tries = append(h.tries, p)
			recorded := stubhook.Records(s.tb, h.o.Record)
			if len(recorded) == 1 && !strings.Contains(recorded[0].Stdin, `"hook_event_name":"`+string(h.at)+`"`) {
				s.tb.Errorf("the %s hook read %q", h.name, recorded[0].Stdin)
			}
			if h.name == "missing" || len(recorded) == 1 {
				break
			}
			if !h.o.Hang {
				s.tb.Fatalf("the %s hook ran %d times, want once", h.name, len(recorded))
			}
		}
	}
}

// settled checks what every attempt of h left in the log against the decision,
// exit code (-1: none) and failure wanted, and returns the last one's run. A hung
// hook must not be stopped before its limit, nor its last attempt long after it:
// that one had both processes running, while the time of an earlier one may be a
// slow start's, so it is only logged.
func (s *hrdState) settled(h *hrdHook, decision string, exit int, failure hooks.Failure) (last hrdRun) {
	for i, p := range h.tries {
		runs := p.runs()
		if len(runs) != 1 {
			s.tb.Fatalf("the %s hook left %d runs in the log: %+v", h.name, len(runs), runs)
		}
		last = runs[0]
		code := -1
		if last.out.ExitCode != nil {
			code = *last.out.ExitCode
		}
		if last.in.Point != h.at || last.out.Decision != decision || code != exit || last.out.Failure != failure {
			s.tb.Errorf("the %s hook is logged as %+v and %+v (exit %d); want %s, exit %d, failure %q", h.name, last.in, last.out, code, decision, exit, failure)
		}
		if !h.o.Hang {
			continue
		}
		ms := last.out.DurationMs
		s.tb.Logf("the %s hook, attempt %d of %d: stopped after %d ms", h.name, i+1, len(h.tries), ms)
		if ms < hrdLimit.Milliseconds() {
			s.tb.Errorf("the %s hook was stopped after %d ms, before its limit", h.name, ms)
		}
		if most := (hrdLimit + hrdKill).Milliseconds(); i == len(h.tries)-1 && ms > most {
			s.tb.Errorf("the %s hook was stopped after %d ms, want at most %d", h.name, ms, most)
		}
	}
	return last
}

// told checks how often the tool's body started and what the model was told of
// the call in its next request.
func (s *hrdState) told(h *hrdHook, bodies int32, texts ...string) {
	for _, p := range h.tries {
		if n := p.bodies.Load(); n != bodies {
			s.tb.Errorf("%s: the tool started %d times, want %d", h.name, n, bodies)
		}
		sent := p.requests()
		if len(sent) != 2 {
			s.tb.Fatalf("%s: %d model requests, want the call and its result", h.name, len(sent))
		}
		for _, want := range texts {
			if !strings.Contains(sent[1], want) {
				s.tb.Errorf("%s: %q is not in what the model was told: %s", h.name, want, sent[1])
			}
		}
		if bodies == 1 && strings.Contains(sent[1], "hooks/") {
			s.tb.Errorf("%s: the call proceeded but the model was told of a hook failure: %s", h.name, sent[1])
		}
	}
}

func (s *hrdState) exit0() {
	if run := s.settled(s.hook("0"), "none", 0, ""); run.out.Notice != "seen" {
		s.tb.Errorf("the reply's systemMessage is logged as %q", run.out.Notice)
	}
	s.told(s.hook("0"), 1, "marked", "mind the gap")
}

func (s *hrdState) exit2() {
	s.settled(s.hook("2"), "deny", 2, "")
	s.told(s.hook("2"), 0, "not that")
}

func (s *hrdState) exit7(logged string) {
	if run := s.settled(s.hook("7"), "none", 7, ""); !strings.Contains(run.out.Detail, logged) {
		s.tb.Errorf("the log says %q, want %q", run.out.Detail, logged)
	}
	s.told(s.hook("7"), 1, "marked")
}

func (s *hrdState) denied(name, code string) {
	h := s.hook(name)
	run := s.settled(h, "deny", -1, hooks.Failure(code))
	if !strings.Contains(run.in.Handler, filepath.Base(h.bin)) {
		s.tb.Errorf("the log names the hook %q, which is not %s", run.in.Handler, h.bin)
	}
	// The denial quotes the hook's name, and the request is JSON.
	quoted := string(hrdMust(json.Marshal(strconv.Quote(run.in.Handler))))
	s.told(h, 0, code, quoted[1:len(quoted)-1])
}

func (s *hrdState) neverStarts() {
	for _, h := range s.hooks {
		for _, p := range h.tries {
			if n := p.bodies.Load(); n != 0 {
				s.tb.Errorf("%s: the tool started %d times", h.name, n)
			}
		}
	}
}

func (s *hrdState) promptRefused(code string) {
	h := s.hook("hung")
	s.settled(h, "deny", -1, hooks.Failure(code))
	for _, p := range h.tries {
		var end event.Reason
		for _, ev := range hrdMust(p.sess.Read(context.Background(), 0, 0)) {
			if ev.Type() == event.TurnEndType.Name() {
				end = hrdMust(event.TurnEndType.As(ev)).Reason
			}
		}
		if end.Kind != event.ReasonBlocked || end.By != hooks.By || !strings.Contains(end.Detail, code) {
			s.tb.Errorf("the turn ended %+v, want it blocked with %s", end, code)
		}
	}
}

func (s *hrdState) noRequest() {
	for _, p := range s.hook("hung").tries {
		if spied, sent := len(p.requests()), len(p.model.Requests()); spied != 0 || sent != 0 {
			s.tb.Errorf("%d requests streamed, %d sent", spied, sent)
		}
	}
}

func (s *hrdState) proceeds(code string) {
	s.settled(s.hook("hung"), "none", -1, hooks.Failure(code))
	s.told(s.hook("hung"), 1, "marked")
}

func (s *hrdState) gone() {
	runs := stubhook.Records(s.tb, s.hook("hung").o.Record)
	if len(runs) != 1 || runs[0].PID == 0 || runs[0].Child == 0 {
		s.tb.Fatalf("no attempt had the hook and its child running: %+v", runs)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	procwait.Until(ctx, s.tb, func() bool {
		return !subprocesstest.Alive(runs[0].PID) && !subprocesstest.Alive(runs[0].Child)
	})
}

// ---- Confinement ----

func (s *hrdState) backend() {
	box := hrdMust(sblocal.New(context.Background(), sblocal.Config{}, sblocal.Platform()))
	s.tb.Cleanup(func() { _ = box.Close() })
	statuses := box.Describe(context.Background())
	c := sandbox.Expect(statuses)
	if c.State == sandbox.StateUnconfined || !slices.Contains(c.Denied, sandbox.EffectFSWrite) {
		s.tb.Fatalf("no backend of this host governs file writes: %+v", statuses)
	}
	// The wsl lane is where the plan requires bubblewrap itself.
	if b, _ := os.ReadFile("/proc/sys/kernel/osrelease"); strings.Contains(strings.ToLower(string(b)), "microsoft") && c.Backend != sandbox.BackendBwrap {
		s.tb.Fatalf("the wsl lane confines with %s, want bwrap: %+v", c.Backend, statuses)
	}
	s.tb.Logf("backend %s", c.Backend)
	s.box, s.project = box, s.tb.TempDir()
	s.policy = hrdResolver(s.project, sandbox.WorkspaceWrite)
	if runtime.GOOS == "windows" {
		// There a write root needs its owner's consent and a policy that denies the
		// network is refused, so the session is read-only with the network allowed.
		s.policy.Default, s.policy.Network = sandbox.ReadOnly, true
	}
}

// writer is a hook file whose hook tries to create name outside the workspace.
// Its program lies in the workspace: bubblewrap hides the host's /tmp.
func (s *hrdState) writer(name string) string {
	return hrdFile(filepath.Join(s.project, name+".json"), hooks.PreToolUse, s.plugin(s.project), stubhook.Options{Touch: filepath.Join(s.home, name)})
}

// plugin puts the stub in dir under the name the fixture's hooks call.
func (s *hrdState) plugin(dir string) string {
	path := filepath.Join(dir, "stub-hook")
	if runtime.GOOS == "windows" {
		path += ".exe"
	}
	if _, err := os.Stat(path); err != nil {
		hrdMust(0, os.WriteFile(path, hrdMust(os.ReadFile(s.stubhook())), 0o700))
	}
	return path
}

func (s *hrdState) confined() {
	s.home = hrdMust(os.MkdirTemp(hrdMust(os.UserHomeDir()), "dsh-hrd-outside-"))
	s.tb.Cleanup(func() {
		if err := os.RemoveAll(s.home); err != nil {
			s.tb.Errorf("remove %s: %v", s.home, err)
		}
	})
	s.held = s.writer("held")
}

func (s *hrdState) unconfined() { s.free = s.writer("free") }

func (s *hrdState) mark(box sandbox.Service, sources ...hooks.Source) *hrdPlant {
	p := hrdBoot(s.tb, s.project, box, s.policy, hooks.Config{Sources: sources},
		fakemodel.Calls(fakemodel.Tool("c1", "mark", "{}")), fakemodel.Reply("done"))
	p.ask("go")
	return p
}

func (s *hrdState) fireBoth() {
	s.plant = s.mark(s.box, hooks.Source{Dialect: dialect.ClaudeCode, Path: s.held},
		hooks.Source{Dialect: dialect.ClaudeCode, Path: s.free, Confine: hooks.ConfineNone})
}

// from is the one logged run of the hook file source.
func (s *hrdState) from(p *hrdPlant, source string) hrdRun {
	runs := slices.DeleteFunc(p.runs(), func(r hrdRun) bool { return r.in.Source != source })
	if len(runs) != 1 {
		s.tb.Fatalf("%s: %d runs in the log: %+v", source, len(runs), runs)
	}
	return runs[0]
}

func (s *hrdState) wrote(name string) bool {
	_, err := os.Stat(filepath.Join(s.home, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.tb.Fatal(err)
	}
	return err == nil
}

func (s *hrdState) heldBack() {
	run := s.from(s.plant, s.held)
	s.tb.Logf("audited: confine %s, stderr %q", run.in.Confine, run.out.StderrSummary)
	if s.wrote("held") {
		s.tb.Error("the confined hook wrote outside the workspace")
	}
	// The hook exits 0 after its failed write: it did run, and says why.
	if run.in.Confine != "session" || !strings.Contains(run.out.StderrSummary, "stub-hook: touch:") || run.out.ExitCode == nil || *run.out.ExitCode != 0 {
		s.tb.Errorf("the failed write is logged as %+v and %+v", run.in, run.out)
	}
}

func (s *hrdState) letFree() {
	run := s.from(s.plant, s.free)
	if !s.wrote("free") {
		s.tb.Errorf("the unconfined hook did not write: %+v", run.out)
	}
	if run.in.Confine != "none" || run.out.StderrSummary != "" {
		s.tb.Errorf("the unconfined run is logged as %+v and %+v", run.in, run.out)
	}
}

func (s *hrdState) bwrapArgv(want string) {
	base := s.tb.TempDir()
	at := func(name string) string { return filepath.Join(base, name) }
	policy := hrdMust(hrdResolver(at("workspace"), sandbox.WorkspaceWrite).Resolve(context.Background(), sandbox.Request{Session: "lead"}))
	argv := hrdMust(sblocal.BwrapArgv(sblocal.BwrapArgs{Bwrap: at("bwrap"), Canary: at("canary"), Policy: policy,
		Host: sblocal.Host{Exe: at("dsh"), RuntimeDir: at("runtime")}}))
	names := map[string]string{at("bwrap"): "<BWRAP>", at("canary"): "<CANARY>", at("workspace"): "<WORKSPACE>", at("dsh"): "<DSH>", at("runtime"): "<RUNTIME>"}
	for i, a := range argv {
		argv[i] = gocmp.Or(names[a], a)
	}
	if got := strings.Join(argv, " "); got != strings.TrimSpace(want) {
		s.tb.Errorf("bwrap argv\n got %s\nwant %s", got, want)
	}
}

func (s *hrdState) reportsUnconfined(code string) {
	box := hrdNoBackend(s.tb)
	if c := sandbox.Expect(box.Describe(context.Background())); c.State != sandbox.StateUnconfined || c.Backend != sandbox.BackendNone || !slices.Equal(c.Missing, sandbox.Effects) {
		s.tb.Errorf("the status report is %+v, want unconfined with every effect missing", c)
	}
	path := s.writer("refused")
	p := s.mark(box, hooks.Source{Dialect: dialect.ClaudeCode, Path: path})
	run := s.from(p, path)
	if run.in.Confine != "session" || run.out.Failure != hooks.Failure(code) || run.out.Decision != "deny" || !strings.Contains(run.out.Detail, string(sandbox.CodeUnavailable)) {
		s.tb.Errorf("the hook is logged as %+v and %+v", run.in, run.out)
	}
	if wrote, n := s.wrote("refused"), p.bodies.Load(); wrote || n != 0 {
		s.tb.Errorf("the hook wrote: %v; the tool started %d times", wrote, n)
	}
}

// ---- The nine points ----

var hrdPoints = []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "Stop", "SubagentStart", "SubagentStop", "SessionEnd"}

func hrdSettings() string { return filepath.Join(hrdTestdata, ".claude", "settings.json") }

func (s *hrdState) fixture() {
	var f struct {
		Hooks map[string][]struct {
			Hooks []json.RawMessage `json:"hooks"`
		} `json:"hooks"`
	}
	hrdMust(0, json.Unmarshal(hrdMust(os.ReadFile(hrdSettings())), &f))
	if got := slices.Sorted(maps.Keys(f.Hooks)); !slices.Equal(got, slices.Sorted(slices.Values(hrdPoints))) {
		s.tb.Errorf("the fixture declares %v", got)
	}
	for point, groups := range f.Hooks {
		if len(groups) != 1 || len(groups[0].Hooks) != 1 {
			s.tb.Errorf("the fixture does not declare one hook at %s", point)
		}
	}
}

// fired is how many runs of a point have been recorded.
func (s *hrdState) fired(point string) (n int) {
	for _, r := range stubhook.Records(s.tb, s.events) {
		if strings.Contains(r.Stdin, `"hook_event_name":"`+point+`"`) {
			n++
		}
	}
	return n
}

func (s *hrdState) session() {
	s.project = s.tb.TempDir()
	plugin := s.tb.TempDir()
	s.plugin(plugin)
	s.events = filepath.Join(plugin, "events")
	policy := hrdResolver(s.project, sandbox.WorkspaceWrite)
	p := hrdBoot(s.tb, s.project, hrdNoBackend(s.tb), policy, hooks.Config{
		Sources:     []hooks.Source{{Dialect: dialect.ClaudeCode, Path: hrdMust(filepath.Abs(hrdSettings())), PluginRoot: plugin, Confine: hooks.ConfineNone}},
		ToolAliases: map[string]string{"mark": "Mark"}},
		fakemodel.Calls(fakemodel.Tool("c1", "mark", "{}")), fakemodel.Calls(fakemodel.Tool("c2", "fail", "{}")),
		fakemodel.Reply("all done"), fakemodel.Reply("child done"))
	p.ask("go")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	m := subagent.New(p.agents, subagent.WithSessions(p.sessions), subagent.WithInteractions(human.New()), subagent.WithSandbox(policy))
	act := hrdMust(m.Start(p.root, subagent.Spec{Session: "child", Creator: p.lead.Agent().Ref(), Prompt: "help", Model: &agent.ModelSelection{Route: "r/a"}}))
	hrdMust(act.Result(ctx))
	procwait.Until(ctx, s.tb, func() bool { return s.fired("SubagentStop") == 1 })
	hrdMust(0, p.lead.Dispose(ctx))
	procwait.Until(ctx, s.tb, func() bool { return s.fired("SessionEnd") == 2 })
}

// equalsGolden orders the events by session and point, since the subagent points
// run beside the child's own; the runs of one point keep their order.
func (s *hrdState) equalsGolden() {
	type line struct {
		Event   string `json:"hook_event_name"`
		Session string `json:"session_id"`
		text    string
	}
	quoted := string(hrdMust(json.Marshal(s.project)))
	var lines []line
	for _, r := range stubhook.Records(s.tb, s.events) {
		var l line
		hrdMust(0, json.Unmarshal([]byte(r.Stdin), &l))
		l.text = strings.ReplaceAll(r.Stdin, quoted, `"<project>"`)
		lines = append(lines, l)
	}
	slices.SortStableFunc(lines, func(a, b line) int {
		return gocmp.Or(-strings.Compare(a.Session, b.Session), slices.Index(hrdPoints, a.Event)-slices.Index(hrdPoints, b.Event))
	})
	var got strings.Builder
	for _, l := range lines {
		got.WriteString(l.text)
	}
	want := string(hrdMust(os.ReadFile(filepath.Join(hrdTestdata, "nine_points.golden"))))
	if got.String() != want {
		s.tb.Errorf("the recorded events differ from nine_points.golden\n%s", golden.Diff(want, got.String()))
	}
}

// ---- godog ----

func InitializeScenario_hooks_review_webhooks_loops_oar_and_agent_terminals_hook_runner_and_hook_file_dialects(ctx *godog.ScenarioContext) {
	s := &hrdState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if hrdSuite.t == nil {
			return c, errors.New("the suite's *testing.T is not set: run the scenarios through TestE2E")
		}
		*s = hrdState{tb: &mapcTB{TB: hrdSuite.t}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s.tb == nil {
			return c, err
		}
		if cerr := s.tb.end(); cerr != nil {
			fmt.Printf("  -> error: cleanup: %s\n", strings.SplitN(cerr.Error(), "\n", 2)[0])
			return c, errors.Join(err, fmt.Errorf("cleanup: %w", cerr))
		}
		return c, err
	})
	(&mcrTrace{}).register(ctx, hrdSuite.kw)

	// run is a step's body: a failure it records, or an error hrdMust meets, is
	// the step's error.
	run := func(f func()) (err error) {
		defer func() {
			if r := recover(); r != nil {
				e, ok := r.(error)
				if !ok {
					panic(r)
				}
				err = errors.Join(e, s.tb.take())
			}
		}()
		return s.tb.run(f)
	}
	step := func(text string, f func()) {
		ctx.Step("^"+regexp.QuoteMeta(text)+"$", func() error { return run(f) })
	}
	step1 := func(expr string, f func(string)) {
		ctx.Step(expr, func(a string) error { return run(func() { f(a) }) })
	}

	step("no onFailure is set", func() { s.setOnFailure("") })
	step1(`^the hooks are configured with onFailure "([^"]*)"$`, s.setOnFailure)
	step("a tool call fires each", s.fire)
	step("the tool never starts", s.neverStarts)

	step("stubhook at PreToolUse exiting 0 with JSON, 2 and 7", s.exitCodes)
	step("the exit-0 call proceeds with the parsed reply", s.exit0)
	step("the exit-2 call is blocked", s.exit2)
	step1(`^the exit-7 call is logged as "([^"]*)" and proceeds$`, s.exit7)

	step("three PreToolUse hooks: one whose command path does not exist, one killed by a signal mid-run, and one writing more than the output bound", s.unanswering)
	ctx.Step(`^the "([^"]*)" hook's call is denied with "([^"]*)" naming the hook$`, func(name, code string) error {
		return run(func() { s.denied(name, code) })
	})

	step1(`^stubhook in hang mode with a sleeping child at "([^"]*)" with a 2 s limit$`, s.hung)
	step("the user submits a prompt", s.fire)
	step1(`^the prompt is refused with "([^"]*)"$`, s.promptRefused)
	step("no model request is sent", s.noRequest)
	step1(`^after the 2 s limit the call proceeds and "([^"]*)" is logged$`, s.proceeds)
	step("neither the hook process nor its child is running afterwards", s.gone)

	step("this host's own sandbox backend confines", s.backend)
	step("a hook that writes outside the workspace, declared without confine: none", s.confined)
	step("the same hook from a source declared with confine: none", s.unconfined)
	step("one tool call fires both", s.fireBoth)
	step("the confined hook's write fails and is audited", s.heldBack)
	step("the confine: none hook's write lands and is reported unconfined", s.letFree)
	ctx.Step(`^the bwrap argv of a workspace-write session binds only the workspace writable:$`, func(want *godog.DocString) error {
		return run(func() { s.bwrapArgv(want.Content) })
	})
	step1(`^a host with no sandbox backend reports unconfined and refuses the confined hook with "([^"]*)"$`, s.reportsUnconfined)

	step("the fixture .claude/settings.json declaring one hook per point", s.fixture)
	step("a scripted session with a child agent runs", s.session)
	step("the recorded stdin events equal testdata/nine_points.golden", s.equalsGolden)
}

func TestE2E_hooks_review_webhooks_loops_oar_and_agent_terminals_hook_runner_and_hook_file_dialects(t *testing.T) {
	kw, err := mcrKeywords(hrdFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	hrdSuite.t, hrdSuite.kw = t, kw
	t.Cleanup(func() { hrdSuite.t = nil })
	// bubblewrap mounts over the user's runtime directory, so it must exist.
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	suite := godog.TestSuite{
		Name:                "hooks_review_webhooks_loops_oar_and_agent_terminals_hook_runner_and_hook_file_dialects",
		ScenarioInitializer: InitializeScenario_hooks_review_webhooks_loops_oar_and_agent_terminals_hook_runner_and_hook_file_dialects,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{hrdFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the hook runner and hook file dialects scenarios failed")
	}
}

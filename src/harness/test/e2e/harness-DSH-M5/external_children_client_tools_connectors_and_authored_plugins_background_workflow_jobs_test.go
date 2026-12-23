//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/engine"
	wtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/release/catalogs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// The e2e suite of Stage 5.8, background workflow jobs (DH-D-PTC-6, C196,
// DH-ADR-29, INV-M5-8, P-21, P-22). The repo-files scenario is in the
// _lanes_test.go file. The composed catalogue is read in process; two scenarios
// run the workflow tool's job form over a real tool pipeline, endpoint, engine,
// jobs registry and a SQLite store in the scenario's temp home, with the
// testdata/bwjscript program as the interpreter; one runs the built dsh.

var bwfjOuterT *testing.T

const bwfjFeature = "external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs.feature"

// bwfjOwner is the agent that owns the in-process runs and jobs.
var bwfjOwner = agent.Ref{Session: "s-bwj", Incarnation: 1}

type bwfjState struct {
	w        *m5World
	cleanups []func() error
	proof    bwfjProof

	jobForm, all []string

	// The in-process rig.
	svc     tools.Service
	reg     *local.Registry
	sess    session.Session
	handle  session.Handle
	close   func() error
	db      string
	closeDB func() error
	call    string
	keep    string
	gate    string
	out     wtools.Result
	reply   scriptwire.Reply
	events  []event.Event

	// The dsh host.
	model   *bwfjModel
	env     []string
	session string
	job     jobs.ID
	runID   string
}

func (s *bwfjState) later(f func()) {
	s.cleanups = append(s.cleanups, func() error { f(); return nil })
}

// check registers a cleanup whose error fails the scenario.
func (s *bwfjState) check(what string, f func() error) {
	s.cleanups = append(s.cleanups, func() error {
		if err := f(); err != nil {
			return fmt.Errorf("cleanup: %s: %w", what, err)
		}
		return nil
	})
}

// cleanup runs every cleanup, last registered first, and joins their errors.
func (s *bwfjState) cleanup() error {
	var errs []error
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		errs = append(errs, s.cleanups[i]())
	}
	s.cleanups = nil
	return errors.Join(errs...)
}

// Scenario "Only workflow declares the job form": the catalogue of the shipped
// presets with the optional script-hosting and delegation families mounted.

func (s *bwfjState) composedCatalogue() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var mount []catalog.Item
	for _, f := range [][]catalog.Item{builtin.Subagent(), builtin.Team(), builtin.Workflow(), builtin.Program()} {
		mount = append(mount, f...)
	}
	src, err := catalogs.Live(ctx, mount...)
	if err != nil {
		return err
	}
	for _, e := range src.Tools {
		s.all = append(s.all, e.Name)
		if e.Hosts == tools.HostsJob {
			s.jobForm = append(s.jobForm, e.Name)
		}
	}
	return nil
}

func (s *bwfjState) listJobForm() error {
	if len(s.all) == 0 {
		return errors.New("the composed catalogue declares no tool")
	}
	fmt.Printf("    | %d tools; job form: %v\n", len(s.all), s.jobForm)
	return nil
}

func (s *bwfjState) listIs(want string) error {
	if got := fmt.Sprint(s.jobForm); got != want {
		return fmt.Errorf("tools declaring the job form %s, want %s; catalogue %v", got, want, s.all)
	}
	return nil
}

// The in-process rig.

// bwfjAgent is the runs' owner as the jobs registry resolves it: live, its
// scope the rig's root.
type bwfjAgent struct{ ctx *cordis.Context }

func (bwfjAgent) Send(context.Context, agent.List, agent.InboxMessage) (agent.Receipt, error) {
	return agent.Receipt{}, errors.New("takes no input")
}
func (bwfjAgent) Ref() agent.Ref               { return bwfjOwner }
func (bwfjAgent) Session() session.ReadSession { return nil }
func (a bwfjAgent) Scope() *cordis.Context     { return a.ctx }
func (bwfjAgent) ScopeKey() scope.Key          { return scope.Key{} }
func (bwfjAgent) Status() agent.Status         { return agent.StatusIdle }
func (bwfjAgent) State() agent.State           { return agent.StateLive }
func (bwfjAgent) Close(context.Context) error  { return nil }
func (a bwfjAgent) Resolve(r agent.Ref) (agent.Agent, error) {
	if r != bwfjOwner {
		return nil, errors.New("no such agent")
	}
	return a, nil
}

type bwfjReadIn struct {
	Path string `json:"path" dsh:"required"`
}

type bwfjReadOut struct {
	Text string `json:"text"`
}

type bwfjTrusted struct{ sandbox.Service }

func (bwfjTrusted) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Trusted("background workflow jobs e2e"), nil
}

// openStore opens the SQLite store of the scenario's temp home and a session
// service over it.
func (s *bwfjState) openStore() (session.Service, error) {
	h, err := sqlite.Open(context.Background(), s.db)
	if err != nil {
		return nil, err
	}
	s.closeDB = sync.OnceValue(func() error { return h.Close(context.Background()) })
	closeDB := s.closeDB
	s.check("close the temp home store", closeDB)
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.later(root.Dispose)
	scope.NewTable(root)
	return session.NewService(root, h, session.Config{}), nil
}

// rig mounts the tool pipeline, the endpoint, the workflow tool over a real
// engine (interpreter: bwjscript) with a jobs registry holding the workflow
// kind, and read_file for the script; the run's log is a session in the
// scenario's temp home store whose turn asks for workflow call id.
func (s *bwfjState) rig(id string, in map[string]any) error {
	script := dshbin.Program(bwfjOuterT, "./test/e2e/harness-DSH-M5/testdata/bwjscript")
	s.db = s.w.home().DB()
	ss, err := s.openStore()
	if err != nil {
		return err
	}
	if s.handle, err = ss.Create(context.Background(), nil, session.CreateOptions{}); err != nil {
		return err
	}
	handle := s.handle
	s.close = sync.OnceValue(func() error { return handle.Close(context.Background()) })
	s.check("close the session", s.close)
	s.sess, _ = ss.Get(s.handle.ID())
	if err := bwfjAsk(s.sess, id, in); err != nil {
		return err
	}

	root := cordis.New()
	root.Loggers().ClearExporters()
	s.later(root.Dispose)
	use := func(c *cordis.Component, config any) error {
		f, err := root.Use(c, config)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			return fmt.Errorf("%s: %w", c.Name(), err)
		}
		return nil
	}
	if err := use(scope.Component, cordis.None{}); err != nil {
		return err
	}
	if err := use(cordis.Define(core.Name, func(ctx *cordis.Context, _ cordis.None) error {
		tab, err := scope.TableKey.Get(ctx)
		if err != nil {
			return err
		}
		tab.Declare(tools.Key.Name(), scope.Layered)
		_, err = tools.Key.Provide(ctx, core.New(ctx, tab))
		return err
	}, cordis.WithInject(scope.TableKey.Name())), cordis.None{}); err != nil {
		return err
	}
	if err := use(endpoint.Component, endpoint.Config{}); err != nil {
		return err
	}
	g, err := root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		s.svc, err = tools.Key.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		return err
	}
	runRoot, err := os.MkdirTemp("", "bwj-runs-")
	if err != nil {
		return err
	}
	s.check("remove the run root", func() error { return os.RemoveAll(runRoot) })
	eng, err := engine.New(engine.Config{Grace: 200 * time.Millisecond, SettleTimeout: 10 * time.Second},
		engine.Options{Supervisor: &engine.Processes{Sandbox: bwfjTrusted{}, Settle: 10 * time.Second, Drain: time.Second},
			RunRoot: runRoot, Interpreters: []engine.Interpreter{{Name: "bwj", Argv: []string{script}, Ext: ".txt"}}})
	if err != nil {
		return err
	}
	s.check("close the engine", func() error { return eng.Close(context.Background()) })
	s.reg = local.New(bwfjAgent{ctx: root})
	s.later(s.reg.Close)
	if _, err := s.reg.RegisterKind(root, wtools.JobKind); err != nil {
		return err
	}
	if _, err := s.reg.AttachController(root, "e2e"); err != nil {
		return err
	}
	d := wtools.Declare(wtools.Deps{Engine: eng, Resolver: &sandboxtest.Resolver{Default: sandbox.DangerFullAccess},
		Log: func(session.ID) (workflow.Log, bool) { return s.sess, true }, Jobs: s.reg}, wtools.Config{})
	read := tools.Define(tools.Spec[bwfjReadIn, bwfjReadOut]{Name: "read_file", Description: "Reads a file.",
		Run: func(_ context.Context, in bwfjReadIn, _ tools.Run) (bwfjReadOut, error) {
			return bwfjReadOut{Text: "contents of " + in.Path}, nil
		}})
	if _, err := s.svc.RegisterSet(root, []*tools.Declaration{d, read}); err != nil {
		return err
	}
	_, err = s.svc.AllowScriptCalls(root, d.Name())
	return err
}

// bwfjAsk appends the turn whose assistant message asks for workflow call id
// with args in, so the pipeline's tool/call answers it.
func bwfjAsk(sess session.Session, id string, in map[string]any) error {
	args, _ := json.Marshal(in)
	user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("go"))
	if err != nil {
		return err
	}
	asked, err := vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ToolUseBlock(id, wtools.ToolName, args))
	if err != nil {
		return err
	}
	for _, mk := range []func() (event.Draft, error){
		func() (event.Draft, error) { return event.TurnStartType.Draft(event.TurnStart{Turn: 1}) },
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}) },
		func() (event.Draft, error) {
			return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})
		},
		func() (event.Draft, error) {
			return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asked})
		},
	} {
		d, err := mk()
		if err == nil {
			_, err = sess.Append(context.Background(), d)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// startBackground runs workflow call id with script in the background on a
// fresh rig; the call's turn ends as soon as it returns.
func (s *bwfjState) startBackground(id, script string) error {
	s.call = id
	in := map[string]any{"meta": map[string]string{"name": "bwj", "description": "a background run"},
		"script": script, "interpreter": "bwj", "run_in_background": true}
	if err := s.rig(id, in); err != nil {
		return err
	}
	v, err := s.svc.Resolve(context.Background(), tools.Target{Agent: bwfjOwner})
	if err != nil {
		return err
	}
	defer v.Release()
	args, _ := json.Marshal(in)
	turn, endTurn := context.WithCancel(context.Background())
	res, err := s.svc.ExecuteBatch(turn, tools.Batch{View: v, Log: s.sess,
		Calls: []tools.CallRequest{{ID: id, Name: wtools.ToolName, Arguments: string(args)}}})
	endTurn()
	if err != nil {
		return err
	}
	r := res.Results[0]
	out, ok := r.Value.(wtools.Result)
	if r.IsError || !ok || out.JobID == "" || out.RunID == "" || out.Stop != "running" {
		return fmt.Errorf("the background call returned %+v", r)
	}
	s.out = out
	fmt.Printf("    | workflow call %s returned job %s (run %s)\n", id, out.JobID, out.RunID)
	return nil
}

func (s *bwfjState) jobHoldingToken() error {
	s.keep = filepath.Join(bwfjOuterT.TempDir(), "kept")
	if err := s.startBackground("wf-call-1", "keep "+s.keep+"\nhang\n"); err != nil {
		return err
	}
	if err := bwfjAwait(func() bool { _, err := os.Stat(s.keep); return err == nil }, 30*time.Second); err != nil {
		return fmt.Errorf("the job's script never kept its token: %w", err)
	}
	r, err := s.present()
	if err != nil {
		return err
	}
	if r.Outcome != scriptwire.OK {
		return fmt.Errorf("the running job's token T was refused: %+v", r)
	}
	v, err := s.reg.Get(jobs.ID(s.out.JobID), jobs.AgentCaller(bwfjOwner))
	if err != nil || v.Kind != wtools.JobKind || v.Status != jobs.StatusRunning || v.ToolCall.CallID != s.call {
		return fmt.Errorf("job %+v, %v; want a running workflow job of call %s", v, err, s.call)
	}
	return nil
}

// present calls read_file through the endpoint with the kept token T.
func (s *bwfjState) present() (scriptwire.Reply, error) {
	b, err := os.ReadFile(s.keep)
	if err != nil {
		return scriptwire.Reply{}, err
	}
	address, token, _ := strings.Cut(string(b), "\n")
	if address == "" || token == "" {
		return scriptwire.Reply{}, fmt.Errorf("the script had no script environment: %q", b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return scriptwire.Send(ctx, address, scriptwire.MethodCall,
		scriptwire.Request{Token: token, Name: "read_file", Args: json.RawMessage(`{"path":"late"}`)})
}

// stopJob kills the job and waits for it to settle: Kill only marks it stopping,
// and the engine revokes T afterwards on the run's own goroutine.
func (s *bwfjState) stopJob() error {
	id, caller := jobs.ID(s.out.JobID), jobs.AgentCaller(bwfjOwner)
	if _, err := s.reg.Kill(id, caller, "stopped from the jobs list"); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if v, err := s.reg.Wait(ctx, id, caller); err != nil {
		return fmt.Errorf("stopped job %s did not settle: %+v, %w", id, v, err)
	}
	return nil
}

func (s *bwfjState) presentT() (err error) {
	s.reply, err = s.present()
	return err
}

func (s *bwfjState) refused(code string) error {
	if s.reply.Outcome != scriptwire.TokenRejected || s.reply.Error == nil || s.reply.Error.Code != code {
		return fmt.Errorf("the call with T got %+v (error %+v), want %s", s.reply, s.reply.Error, code)
	}
	return nil
}

func (s *bwfjState) outcome(want string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	v, err := s.reg.Wait(ctx, jobs.ID(s.out.JobID), jobs.AgentCaller(bwfjOwner))
	if err != nil || string(v.Status) != want {
		return fmt.Errorf("job %s settled %+v, %v; want %s", s.out.JobID, v, err, want)
	}
	return nil
}

// reread closes the session and the store, reopens the temp home's store and
// reads every event the session stored.
func (s *bwfjState) reread() error {
	ctx := context.Background()
	if err := s.close(); err != nil {
		return err
	}
	if err := s.closeDB(); err != nil {
		return err
	}
	ss, err := s.openStore()
	if err != nil {
		return err
	}
	rd, done, err := ss.OpenRead(ctx, s.handle.ID())
	if err != nil {
		return err
	}
	defer done()
	s.events, err = rd.Read(ctx, 0, 0)
	return err
}

func (s *bwfjState) runSettled(stop string) error {
	if err := s.reread(); err != nil {
		return err
	}
	var runs workflow.Runs
	for _, ev := range s.events {
		runs, _ = workflow.ApplyRuns(runs, ev)
	}
	row, ok := runs.Run(s.out.RunID)
	if !ok || !row.Background || row.JobID != s.out.JobID || row.HostingCall != s.call ||
		row.State != workflow.StateSettled || string(row.Stop) != stop {
		return fmt.Errorf("workflow.runs row of run %s read back: %+v (found %v), want background under job %s, settled %s",
			s.out.RunID, row, ok, s.out.JobID, stop)
	}
	return nil
}

// Scenario P-21: the script makes its nested call only once the test releases
// it, after call C has returned.

func (s *bwfjState) runOfCall(c string) error {
	s.gate = filepath.Join(bwfjOuterT.TempDir(), "gate")
	return s.startBackground(c, "await "+s.gate+"\ncall read_file {\"path\":\"late.txt\"}\n")
}

func (s *bwfjState) nestedAfterReturn(c string) error {
	if s.call != c {
		return fmt.Errorf("the run was started by %s, not %s", s.call, c)
	}
	if err := os.WriteFile(s.gate, nil, 0o600); err != nil {
		return err
	}
	if err := s.outcome(string(jobs.StatusCompleted)); err != nil {
		return err
	}
	return s.reread()
}

func (s *bwfjState) nestedParent(callType, resultType, c string) error {
	n := map[string]int{}
	for _, ev := range s.events {
		var parent string
		switch ev.Type() {
		case callType:
			p, err := tools.NestedCallType.As(ev)
			if err != nil || p.Name != "read_file" {
				return fmt.Errorf("%s %+v, %v", callType, p, err)
			}
			parent = p.Parent
		case resultType:
			p, err := tools.NestedResultType.As(ev)
			if err != nil || p.IsError {
				return fmt.Errorf("%s %+v, %v", resultType, p, err)
			}
			parent = p.Parent
		default:
			continue
		}
		if parent == s.out.JobID || parent != c {
			return fmt.Errorf("%s carries parent %q, want %s (not job %s)", ev.Type(), parent, c, s.out.JobID)
		}
		n[ev.Type()]++
	}
	if n[callType] != 1 || n[resultType] != 1 {
		return fmt.Errorf("the store holds %d %s and %d %s events, want one each", n[callType], callType, n[resultType], resultType)
	}
	return nil
}

func (s *bwfjState) runStartJob(typ string) error {
	var starts []workflow.RunStart
	for _, ev := range s.events {
		if ev.Type() == typ {
			p, err := workflow.RunStartType.As(ev)
			if err != nil {
				return err
			}
			starts = append(starts, p)
		}
	}
	if len(starts) != 1 || !starts[0].Background || starts[0].JobID != s.out.JobID || starts[0].HostingCall != s.call {
		return fmt.Errorf("%s events %+v, want one background run with jobId %s and hosting call %s", typ, starts, s.out.JobID, s.call)
	}
	return nil
}

// Scenario "Host kill settles the job": dsh headless on the scenario's temp
// home and a fake route whose first reply calls workflow in the background
// and then testkit_sleep; the restarted host's first reply runs a foreground
// workflow whose script presents the job's old token through the built dsh.

var bwfjRunLine = regexp.MustCompile(`dsh headless: run (ses_[0-9a-f]+) on route`)

type bwfjModel struct {
	mu      sync.Mutex
	resumed bool
	n       int
	url     string
}

func newBWFJModel(interpreter, jobScript, lateScript string) *bwfjModel {
	m := &bwfjModel{}
	call := func(id string, args map[string]any) string {
		b, _ := json.Marshal(map[string]any{"id": id, "name": "workflow", "args": args})
		return "event: tool\ndata: " + string(b) + "\n\n"
	}
	background := call("wf-bg", map[string]any{"meta": map[string]string{"name": "held", "description": "a background run the host outlives"},
		"script": jobScript, "interpreter": interpreter, "run_in_background": true})
	late := call("wf-late", map[string]any{"meta": map[string]string{"name": "late", "description": "presents the job's old token"},
		"script": lateScript, "interpreter": interpreter})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		m.n++
		first, resumed := m.n == 1, m.resumed
		m.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		switch {
		case first && !resumed:
			fmt.Fprint(w, background)
			fmt.Fprint(w, "event: tool\ndata: {\"id\":\"sleep\",\"name\":\"testkit_sleep\",\"args\":{}}\n\n")
			fmt.Fprint(w, "event: finish\ndata: {\"reason\":\"tool_calls\"}\n\n")
		case first:
			fmt.Fprint(w, late)
			fmt.Fprint(w, "event: finish\ndata: {\"reason\":\"tool_calls\"}\n\n")
		default:
			fmt.Fprint(w, "event: text\ndata: {\"text\":\"ok\"}\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n")
		}
	}))
	bwfjOuterT.Cleanup(srv.Close)
	m.url = srv.URL
	return m
}

// bwfjScripts are the job's script, which keeps its pid, endpoint and token and
// sleeps, and the late script, which calls a tool through its own host's
// endpoint with the kept token and prints the reply and exit status.
func bwfjScripts(bin, root, keep string) (interpreter, job, late string) {
	if runtime.GOOS == "windows" {
		q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
		job = "Set-Content -LiteralPath " + q(keep+".tmp") + " -Value @(\"$PID\", $env:" + tools.EnvEndpoint + ", $env:" + tools.EnvToken + ")\n" +
			"Move-Item -LiteralPath " + q(keep+".tmp") + " -Destination " + q(keep) + "\n" +
			"Start-Sleep -Seconds 600\n"
		late = "$k = Get-Content -LiteralPath " + q(keep) + "\n" +
			"$env:DSH_HOME = " + q(root) + "\n" +
			"$env:" + tools.EnvToken + " = $k[2]\n" +
			"$out = & " + q(bin) + " tool call read --arg file_path=late.txt 2>&1 | Out-String\n" +
			"\"late call exit=$($LASTEXITCODE) $out\"\n"
		return "pwsh", job, late
	}
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	job = "printf '%s\\n%s\\n%s\\n' \"$$\" \"$" + tools.EnvEndpoint + "\" \"$" + tools.EnvToken + "\" > " + q(keep+".tmp") + "\n" +
		"mv " + q(keep+".tmp") + " " + q(keep) + "\n" +
		"exec sleep 600\n"
	late = "token=$(sed -n 3p " + q(keep) + ")\n" +
		"out=$(DSH_HOME=" + q(root) + " " + tools.EnvToken + "=\"$token\" " + q(bin) + " tool call read --arg file_path=late.txt 2>&1); st=$?\n" +
		"printf 'late call exit=%s %s\\n' \"$st\" \"$out\"\n"
	return "bash", job, late
}

func bwfjLayer(url string) string {
	return fmt.Sprintf(`- insert:
    - id: route
      name: llm.testkit-route
      config: {id: fake, url: %q}
    - id: catalogue
      name: llm.catalogue
      config:
        default: fake
        entries:
          - {id: fake, route: fake, model: scripted, wire: openai-chat, displayName: Fake, contextWindow: 200000}
    - id: sleep
      name: tools.testkit-sleep
    - id: subagents
      name: subagent.manager
    - id: workflow.engine
      name: workflow.engine
    - id: workflow.agent
      name: workflow.agent
    - id: workflow.tools
      name: workflow.tools
- id: cli.headless
  name: cli.headless
  merge:
    route: fake
- id: sandbox.policy
  merge:
    defaultMode: danger-full-access
- id: preset.standard
  name: agent.preset
  merge:
    children:
      tool.jobs: {}
`, url)
}

// spawn starts dsh headless args on the scenario's home as the world's host.
func (s *bwfjState) spawn(args ...string) {
	dir := bwfjOuterT.TempDir()
	s.w.host = s.w.shared.Spawn(bwfjOuterT, launcher.Program{Argv: append([]string{s.w.bin, "headless"}, args...), Dir: dir, Env: s.env})
}

func (s *bwfjState) runningJob() error {
	if s.w.bin == "" {
		return errors.New("dsh is not built: add the step \"the dsh binary is built with tags \\\"testhook\\\"\" first")
	}
	root := s.w.home().Root()
	s.keep = filepath.Join(bwfjOuterT.TempDir(), "kept")
	interpreter, jobScript, lateScript := bwfjScripts(s.w.bin, root, s.keep)
	if _, err := exec.LookPath(interpreter); err != nil {
		return fmt.Errorf("fail (preflight: %s): the workflow interpreter is not installed: %w", interpreter, err)
	}
	s.model = newBWFJModel(interpreter, jobScript, lateScript)
	temphome.Layer(bwfjOuterT, root, profile.Headless, bwfjLayer(s.model.url))
	s.env = []string{tools.EnvEndpoint + "=", tools.EnvToken + "=", "ANTHROPIC_API_KEY=", "OPENAI_API_KEY="}
	if runtime.GOOS != "windows" {
		// The endpoint's Unix socket path must stay under sun_path's bound.
		rt, err := os.MkdirTemp("", "dshbwj-")
		if err != nil {
			return err
		}
		s.check("remove the runtime dir", func() error { return os.RemoveAll(rt) })
		s.env = append(s.env, "XDG_RUNTIME_DIR="+rt)
	}
	// The job's script may outlive its killed host; it is stopped here.
	keep := s.keep
	s.later(func() {
		if b, err := os.ReadFile(keep); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(strings.SplitN(string(b), "\n", 2)[0])); err == nil {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
	})
	s.spawn("start the background workflow")
	err := bwfjAwait(func() bool {
		b, _ := os.ReadFile(s.keep)
		return strings.Contains(s.w.host.Stderr.String(), "testkit_sleep: running") && len(strings.Fields(string(b))) == 3
	}, 2*time.Minute)
	if err != nil {
		return fmt.Errorf("the background job never ran its script: %w\nstderr:\n%s", err, s.w.host.Stderr.String())
	}
	m := bwfjRunLine.FindStringSubmatch(s.w.host.Stderr.String())
	if m == nil {
		return fmt.Errorf("no run line on dsh's stderr:\n%s", s.w.host.Stderr.String())
	}
	s.session = m[1]
	fmt.Printf("    | session %s holds a running background job\n", s.session)
	return nil
}

func (s *bwfjState) restart() error {
	if s.session == "" {
		return errors.New("no killed session to restart")
	}
	recs, err := s.records()
	if err != nil {
		return err
	}
	for _, r := range bwfjOf[jobs.Registered](recs, jobs.RegisteredType.Name()) {
		if r.Kind == wtools.JobKind {
			s.job = r.JobID
		}
	}
	starts := bwfjOf[workflow.RunStart](recs, workflow.RunStartType.Name())
	if s.job == "" || len(starts) != 1 || !starts[0].Background || starts[0].JobID != string(s.job) {
		return fmt.Errorf("the killed host left job %q and run starts %+v, want one background run of the workflow job", s.job, starts)
	}
	if st := bwfjOf[jobs.Settled](recs, jobs.SettledType.Name()); len(st) != 0 {
		return fmt.Errorf("the killed host settled %+v, want the job open", st)
	}
	s.runID = string(starts[0].RunID)
	s.model.mu.Lock()
	s.model.resumed, s.model.n = true, 0
	s.model.mu.Unlock()
	s.spawn("--session", s.session, "again")
	if !s.w.host.Await(4 * time.Minute) {
		return fmt.Errorf("the restarted host did not finish:\n%s", s.w.host.Stderr.String())
	}
	if code := s.w.host.Process.ExitCode(); code != 0 {
		return fmt.Errorf("the restarted host exited %d:\n%s", code, s.w.host.Stderr.String())
	}
	return nil
}

// records is the session's stored events, read from the home's database.
func (s *bwfjState) records() ([]event.Record, error) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, s.w.home().DB())
	if err != nil {
		return nil, err
	}
	defer func() { _ = st.Close(ctx) }()
	rd, err := st.OpenRead(ctx, s.session)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rd.Close(ctx) }()
	return rd.Read(ctx, 0, 0, store.ReadOptions{})
}

func bwfjOf[T any](recs []event.Record, typ string) []T {
	var out []T
	for _, r := range recs {
		var v T
		if r.Type == typ && json.Unmarshal([]byte(r.Payload), &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

func (s *bwfjState) jobRecorded(want string) error {
	recs, err := s.records()
	if err != nil {
		return err
	}
	var settled []jobs.Settled
	for _, st := range bwfjOf[jobs.Settled](recs, jobs.SettledType.Name()) {
		if st.JobID == s.job {
			settled = append(settled, st)
		}
	}
	if len(settled) != 1 || string(settled[0].Status) != want || settled[0].Cause != jobs.CauseHostExit {
		return fmt.Errorf("job %s settled %+v, want once %s with cause %s", s.job, settled, want, jobs.CauseHostExit)
	}
	for _, e := range bwfjOf[workflow.RunEnd](recs, workflow.RunEndType.Name()) {
		if string(e.RunID) == s.runID && e.Stop == workflow.StopInterrupted {
			return nil
		}
	}
	return fmt.Errorf("run %s of job %s did not end interrupted", s.runID, s.job)
}

var bwfjLateExit = regexp.MustCompile(`late call exit=(\d+)`)

func (s *bwfjState) tokenRefused(code string) error {
	recs, err := s.records()
	if err != nil {
		return err
	}
	for _, r := range recs {
		if r.Type != "tool/result" {
			continue
		}
		if m := bwfjLateExit.FindStringSubmatch(r.Payload); m != nil {
			if m[1] == "0" || !strings.Contains(r.Payload, code) {
				return fmt.Errorf("the old token of job %s at the new host: %s, want a failed call refused %s", s.job, r.Payload, code)
			}
			return nil
		}
	}
	return fmt.Errorf("no tool/result of the late call; stderr:\n%s", s.w.host.Stderr.String())
}

// bwfjAwait polls done until it holds or within passes.
func bwfjAwait(done func() bool, within time.Duration) error {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(within)
	for !done() {
		select {
		case <-deadline:
			return fmt.Errorf("not within %s", within)
		case <-tick.C:
		}
	}
	return nil
}

func InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs(ctx *godog.ScenarioContext) {
	s := &bwfjState{w: newM5World(bwfjOuterT)}
	m5SharedSteps(ctx, s.w)
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		return c, s.cleanup()
	})

	p := &s.proof
	ctx.Step(`^Stage 5\.11's merged PR "([^"]*)" holds a "([^"]*)" block$`, p.lanesEnded)
	ctx.Step(`^Stage 17\.1's merged PR "([^"]*)", its head and its final evidence commit$`, p.proofPR)
	ctx.Step(`^the final evidence commit holds "([^"]*)" and "([^"]*)"$`, p.holds)
	ctx.Step(`^the P-1 lane records of that commit committed at the PR head$`, p.laneRecords)
	ctx.Step(`^persisted\.notes is read at that commit$`, p.readNotes)
	ctx.Step(`^the qualifying record the PR's proof blocks name for each lane is read$`, p.qualifyingRuns)
	ctx.Step(`^after "schedule/seen 0->1" the file holds main's five lines in order with the text they have at "([^"]*)", followed by "workflow/run-start 1->1"$`, p.notesHold)
	ctx.Step(`^each qualifying record names that commit with "([^"]*)", and each of its 14 gates passed or failed only by failures set aside under P-194$`, p.recordsQualify)
	ctx.Step(`^the "([^"]*)" block names every earlier record of that commit$`, p.earlierNamed)
	ctx.Step(`^the "([^"]*)" gate of both lanes has an ok line for each package:$`, p.packagesOK)
	ctx.Step(`^TestInventory passed in the "([^"]*)" gate of both lanes$`, p.inventoryPassed)

	ctx.Step(`^the composed tool catalogue$`, s.composedCatalogue)
	ctx.Step(`^the catalogue test lists tools declaring the job form$`, s.listJobForm)
	ctx.Step(`^the list is exactly "([^"]*)"$`, s.listIs)

	ctx.Step(`^a background workflow job holding token T$`, s.jobHoldingToken)
	ctx.Step(`^the job is stopped$`, s.stopJob)
	ctx.Step(`^a tool call presents T$`, s.presentT)
	ctx.Step(`^the call is refused "([^"]*)"$`, s.refused)
	ctx.Step(`^the job outcome is "([^"]*)"$`, s.outcome)
	ctx.Step(`^workflow\.runs read back from the temp home store holds the run settled "([^"]*)" under its job$`, s.runSettled)

	ctx.Step(`^a running background job in dsh headless$`, s.runningJob)
	ctx.Step(`^dsh is restarted on the same session$`, s.restart)
	ctx.Step(`^the job is recorded "([^"]*)"$`, s.jobRecorded)
	ctx.Step(`^its token is refused "([^"]*)"$`, s.tokenRefused)

	ctx.Step(`^a background workflow run started by workflow call "([^"]*)" and registered as job J$`, s.runOfCall)
	ctx.Step(`^its script makes a nested call after "([^"]*)" has returned$`, s.nestedAfterReturn)
	ctx.Step(`^the persisted "([^"]*)" and "([^"]*)" carry parent "([^"]*)", not J$`, s.nestedParent)
	ctx.Step(`^the run's "([^"]*)" carries jobId J$`, s.runStartJob)
}

func TestE2E_external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs(t *testing.T) {
	bwfjOuterT = t
	suite := godog.TestSuite{
		Name:                "external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs",
		ScenarioInitializer: InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_background_workflow_jobs,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{bwfjFeature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the background workflow jobs scenarios failed")
	}
}

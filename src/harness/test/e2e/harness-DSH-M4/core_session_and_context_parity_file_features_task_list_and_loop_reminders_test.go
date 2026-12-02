//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	sstore "github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/guard/repeat"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items/todo"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/changes"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/observe"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	fstools "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// fflOuterT is the test running the suite; each scenario wraps it in an fflTB.
var fflOuterT *testing.T

var fflBG = context.Background()

const fflRoute vocab.RouteID = "r/ffl"

// ---------------------------------------------------------------------------
// Scenario-scoped testing.TB: the testkit fake model takes a testing.TB and
// registers cleanups and end-of-test checks; this TB runs them when the
// scenario ends and turns a Fatal into the failing step's error.
// ---------------------------------------------------------------------------

type fflFatal struct{}

type fflTB struct {
	testing.TB

	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *fflTB) Helper() {}

func (t *fflTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *fflTB) TempDir() string {
	dir, err := os.MkdirTemp("", "ffl-e2e-*")
	if err != nil {
		t.Fatal(err)
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func (t *fflTB) Error(args ...any)            { t.record(fmt.Sprint(args...)) }
func (t *fflTB) Errorf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)) }
func (t *fflTB) Fail()                        { t.record("failed") }
func (t *fflTB) FailNow()                     { t.record("failed"); panic(fflFatal{}) }
func (t *fflTB) Fatal(args ...any)            { t.record(fmt.Sprint(args...)); panic(fflFatal{}) }
func (t *fflTB) Fatalf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)); panic(fflFatal{}) }
func (t *fflTB) Skip(args ...any)             { t.Fatal("skip is not allowed in a required scenario") }
func (t *fflTB) Skipf(f string, args ...any)  { t.Fatal("skip is not allowed in a required scenario") }
func (t *fflTB) SkipNow()                     { t.Fatal("skip is not allowed in a required scenario") }
func (t *fflTB) Skipped() bool                { return false }

func (t *fflTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.errs) > 0
}

func (t *fflTB) record(msg string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, msg)
}

func (t *fflTB) failure() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

// finish runs the cleanups last-registered first and returns every failure
// recorded during the scenario.
func (t *fflTB) finish() error {
	for {
		t.mu.Lock()
		n := len(t.cleanups)
		if n == 0 {
			t.mu.Unlock()
			break
		}
		f := t.cleanups[n-1]
		t.cleanups = t.cleanups[:n-1]
		t.mu.Unlock()
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(fflFatal); !ok {
						t.record(fmt.Sprint("cleanup panicked: ", r))
					}
				}
			}()
			f()
		}()
	}
	return t.failure()
}

func fflMust[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// ---------------------------------------------------------------------------
// Shared world helpers.
// ---------------------------------------------------------------------------

// fflToolRoot is a cordis root with the scope table loaded, and that table.
func fflToolRoot(tb *fflTB) (*cordis.Context, scope.Table) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	tb.Cleanup(root.Dispose)
	fflMust(0, fflMust(root.Use(scope.Component, cordis.None{})).Wait())
	var tab scope.Table
	g := fflMust(root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	}))
	fflMust(0, g.Wait())
	return root, tab
}

func fflRecords(st *sqlite.Store, id string) []sstore.Record {
	rd := fflMust(st.OpenRead(fflBG, id))
	defer rd.Close(fflBG)
	return fflMust(rd.Read(fflBG, 0, 0, sstore.ReadOptions{}))
}

func fflSameRecords(before, after []sstore.Record) error {
	if len(before) == 0 {
		return errors.New("no records were captured before the reopen")
	}
	if len(after) != len(before) {
		return fmt.Errorf("reopen changed the log: %d records, before %d", len(after), len(before))
	}
	for i := range before {
		if !before[i].Equal(after[i]) {
			return fmt.Errorf("record %d (%s) changed on reopen", i, before[i].Type)
		}
	}
	return nil
}

// appendStep appends the brackets and assistant message of one model step
// asking for calls, opening turn 1 with a user message on the first step.
func fflOpenStep(h session.Handle, step int, calls []htools.CallRequest) {
	if step == 1 {
		user := fflMust(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("go")))
		fflMust(h.Append(fflBG, fflMust(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))))
		fflMust(h.Append(fflBG, fflMust(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user}))))
	}
	var blocks []vocab.Block
	for _, c := range calls {
		blocks = append(blocks, vocab.ToolUseBlock(c.ID, c.Name, json.RawMessage(c.Arguments)))
	}
	asked := fflMust(vocab.RestoreMessage(fmt.Sprintf("a%d", step), vocab.RoleAssistant, nil, blocks...))
	fflMust(h.Append(fflBG, fflMust(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: step}))))
	fflMust(h.Append(fflBG, fflMust(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: asked}))))
}

// fflRunStep runs calls as one step of session id through the real tool
// pipeline and closes the step.
func fflRunStep(tsvc htools.Service, h session.Handle, id session.ID, step int, calls ...htools.CallRequest) []htools.Result {
	fflOpenStep(h, step, calls)
	v := fflMust(tsvc.Resolve(fflBG, htools.Target{Agent: agent.Ref{Session: id, Incarnation: 1}}))
	defer v.Release()
	res := fflMust(tsvc.ExecuteBatch(fflBG, htools.Batch{View: v, Log: h, Calls: calls}))
	fflMust(h.Append(fflBG, fflMust(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: step}))))
	return res.Results
}

// ---------------------------------------------------------------------------
// Scenario: Edit refused without a fresh read.
// ---------------------------------------------------------------------------

type fflDirs struct{ root string }

func (d fflDirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d fflDirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d fflDirs) Path() (string, error) { return d.root, nil }
func (d fflDirs) Root() (string, error) { return d.root, nil }

type fflObserve struct {
	ws   string
	tsvc htools.Service
	h    session.Handle
	id   session.ID
	step int
	last htools.Result
}

func (s *fflState) aWorkspaceWithPolicyOn(name, content string) error {
	return s.try(func() error {
		tb := s.tb
		root, tab := fflToolRoot(tb)
		o := &fflObserve{ws: tb.TempDir(), id: "s-ffl-observe"}
		o.tsvc = core.NewWith(root, tab, core.Config{Checkpoint: checkpoint.Default{}})
		provider := local.New()
		wd := fflDirs{o.ws}
		svc := ops.New(root, provider, &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: wd}, ops.Options{Workdir: wd})
		fflMust(fstools.Mount(root, o.tsvc, svc, nil, fstools.Config{}))
		layout := home.New(tb.TempDir())
		fflMust(0, home.Ensure(layout))
		st := fflMust(sqlite.OpenHome(fflBG, layout))
		tb.Cleanup(func() { _ = st.Close(fflBG) })
		reg := views.New()
		ss := session.NewService(root, st, session.Config{Folder: reg})
		obs := fflMust(observe.New(reg, ss, provider, observe.Config{Enabled: true}))
		fflMust(0, obs.Mount(root))
		o.h = fflMust(ss.Create(fflBG, nil, session.CreateOptions{Header: session.Header{ID: string(o.id)}}))
		tb.Cleanup(func() { _ = o.h.Close(fflBG) })
		s.obs = o
		return os.WriteFile(filepath.Join(o.ws, name), []byte(content+"\n"), 0o644)
	})
}

func (o *fflObserve) call(name string, args map[string]any) htools.Result {
	o.step++
	c := htools.CallRequest{ID: fmt.Sprintf("c%d", o.step), Name: name, Arguments: string(fflMust(json.Marshal(args)))}
	res := fflRunStep(o.tsvc, o.h, o.id, o.step, c)
	if len(res) != 1 {
		panic(fmt.Sprintf("%d results for one call", len(res)))
	}
	return res[0]
}

func (s *fflState) theModelEdits(name, from, to string) error {
	return s.try(func() error {
		o := s.obs
		o.last = o.call(fstools.EditName, map[string]any{"file_path": filepath.Join(o.ws, name), "old_string": from, "new_string": to})
		return nil
	})
}

func (s *fflState) theModelReads(name string) error {
	return s.try(func() error {
		o := s.obs
		res := o.call(fstools.ReadName, map[string]any{"file_path": filepath.Join(o.ws, name)})
		if res.IsError {
			return fmt.Errorf("read %s: %s", name, res.Text)
		}
		return nil
	})
}

func (s *fflState) anOutsideWriterChanges(name, content string) error {
	return os.WriteFile(filepath.Join(s.obs.ws, name), []byte(content+"\n"), 0o644)
}

func (s *fflState) theEditIsRefusedWith(marker string) error {
	res := s.obs.last
	if !res.IsError {
		return fmt.Errorf("the edit was not refused: %s", res.Text)
	}
	code := map[string]string{"not-observed": string(fs.CodeNotObserved), "changed-since-read": string(fs.CodeStaleVersion)}[marker]
	if code == "" {
		return fmt.Errorf("unknown refusal marker %q", marker)
	}
	if !strings.Contains(res.Text, code+": ") || !strings.Contains(res.Text, marker) {
		return fmt.Errorf("refusal %s %q, want code %s and %q", res.Code, res.Text, code, marker)
	}
	return nil
}

func (s *fflState) theEditSucceeds() error {
	if res := s.obs.last; res.IsError {
		return fmt.Errorf("edit refused: %s %s", res.Code, res.Text)
	}
	return nil
}

func (s *fflState) fileOnDiskIs(name, content string) error {
	b, err := os.ReadFile(filepath.Join(s.obs.ws, name))
	if err != nil {
		return err
	}
	if got := string(b); got != content+"\n" {
		return fmt.Errorf("%s on disk is %q, want %q", name, got, content+"\n")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Changed files recorded from real Git.
// ---------------------------------------------------------------------------

// fflSeam is a sandbox seam that starts the git helper unconfined, standing in
// for a probed backend.
type fflSeam struct{ sandbox.Service }

func (fflSeam) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Untrusted("ffl e2e: the probed backend's stand-in"), nil
}

type fflChanges struct {
	git    changes.Git
	dir    string
	layout home.Layout
	st     *sqlite.Store
	before []sstore.Record
	after  []sstore.Record
}

const fflChangesID = "s-ffl-changes"

func (c *fflChanges) gitIn(tb *fflTB, args ...string) {
	argv := append([]string{c.git.Path, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.autocrlf=false"}, args...)
	res, err := subprocess.Run(fflBG, subprocess.Spec{Argv: argv, Dir: c.dir, Env: subprocess.Env(os.Environ()),
		Launch: sandbox.Trusted("ffl e2e: the user's git")}, subprocess.RunOptions{Timeout: time.Minute})
	if err != nil || res.ExitCode != 0 {
		tb.Fatalf("git %v: %v %s", args, err, res.Stderr.Bytes)
	}
}

func (s *fflState) aGitRepoWithCommittedFile(name string) error {
	return s.try(func() error {
		g, err := changes.LookupGit()
		if err != nil {
			return fmt.Errorf("the scenario needs the lane's git binary: %w", err)
		}
		c := &fflChanges{git: g, dir: s.tb.TempDir(), layout: home.New(s.tb.TempDir())}
		c.gitIn(s.tb, "init", "-q")
		fflMust(0, os.WriteFile(filepath.Join(c.dir, name), []byte("one\n"), 0o644))
		c.gitIn(s.tb, "add", "-A")
		c.gitIn(s.tb, "commit", "-q", "-m", "base")
		s.chg = c
		return nil
	})
}

func (s *fflState) aTurnModifiesAndAdds(modified, added string) error {
	return s.try(func() error {
		c, tb := s.chg, s.tb
		root := cordis.New()
		tb.Cleanup(root.Dispose)
		fflMust(0, home.Ensure(c.layout))
		c.st = fflMust(sqlite.OpenHome(fflBG, c.layout))
		h := fflMust(session.NewService(root, c.st, session.Config{Folder: views.New()}).
			Create(fflBG, nil, session.CreateOptions{Header: session.Header{ID: fflChangesID}}))
		rec := &changes.Recorder{Git: c.git, Resolver: &sandboxtest.Resolver{}, Sandbox: fflSeam{}, Blobs: fflMust(blob.New(c.layout))}
		rec.Begin(fflBG, h.ID(), 1, c.dir)
		fflMust(0, os.WriteFile(filepath.Join(c.dir, modified), []byte("two\n"), 0o644))
		fflMust(0, os.WriteFile(filepath.Join(c.dir, added), []byte("new\n"), 0o644))
		fflMust(0, rec.End(fflBG, h, 1))
		fflMust(0, h.Close(fflBG))
		fflMust(0, c.st.Flush(fflBG))
		c.before = fflRecords(c.st, fflChangesID)
		c.after = c.before
		return nil
	})
}

func (s *fflState) theChangesStoreIsReopened() error {
	return s.try(func() error {
		c := s.chg
		fflMust(0, c.st.Close(fflBG))
		c.st = fflMust(sqlite.OpenHome(fflBG, c.layout))
		st := c.st
		s.tb.Cleanup(func() { _ = st.Close(fflBG) })
		c.after = fflRecords(c.st, fflChangesID)
		return nil
	})
}

func (s *fflState) theChangedFilesEventLists(p1, st1, p2, st2 string) error {
	var ps []changes.Payload
	for _, r := range s.chg.after {
		if r.Type == changes.ChangesType.Name() {
			var p changes.Payload
			if err := json.Unmarshal([]byte(r.Payload), &p); err != nil {
				return err
			}
			ps = append(ps, p)
		}
	}
	if len(ps) != 1 || ps[0].Turn != 1 || ps[0].Coverage != changes.CoverageGit {
		return fmt.Errorf("workspace/changes %+v, want one turn-1 event of git coverage", ps)
	}
	files := ps[0].Files
	if len(files) != 2 || files[0].Path != p1 || files[0].Status != st1 || files[1].Path != p2 || files[1].Status != st2 {
		return fmt.Errorf("changed files %+v, want exactly %s %s and %s %s", files, p1, st1, p2, st2)
	}
	return nil
}

func (s *fflState) theStoredSessionEventsAreUnchanged() error {
	return fflSameRecords(s.chg.before, s.chg.after)
}

// ---------------------------------------------------------------------------
// Scenario: Repeating agent reminded then stopped.
// ---------------------------------------------------------------------------

type fflTextIn struct {
	Text string `json:"text" dsh:"required"`
}

// fflAgent is the agent the driver runs for; only Ref and ScopeKey are read.
type fflAgent struct {
	agent.Agent
	ref agent.Ref
}

func (a fflAgent) Ref() agent.Ref               { return a.ref }
func (a fflAgent) ScopeKey() scope.Key          { return scope.Key{} }
func (a fflAgent) Scope() *cordis.Context       { return nil }
func (a fflAgent) Session() session.ReadSession { return nil }

type fflOneSession struct{ h *session.Handle }

func (o fflOneSession) Get(id session.ID) (session.Session, bool) {
	if *o.h == nil || (*o.h).ID() != id {
		return nil, false
	}
	return *o.h, true
}

type fflRepeat struct {
	tool     string
	calls    int
	remindAt int
	stopAt   int
	sess     session.Handle
	guard    *repeat.Guard
	evs      []event.Event
}

func (s *fflState) aModelThatRepeats(tool string, n int) error {
	s.rep = &fflRepeat{tool: tool, calls: n}
	return nil
}

func (s *fflState) theGuardRemindsAndStops(remindAt, stopAt int) error {
	s.rep.remindAt, s.rep.stopAt = remindAt, stopAt
	return nil
}

func (s *fflState) theAgentLoopRuns() error {
	return s.try(func() error {
		r, tb := s.rep, s.tb
		root := cordis.New()
		root.Loggers().ClearExporters()
		root.Loggers().AddExporter(&cordis.MemoryExporter{})
		tb.Cleanup(root.Dispose)
		for _, c := range []*cordis.Component{scope.Component, core.Component} {
			fflMust(0, fflMust(root.Use(c, cordis.None{})).Wait())
		}
		fflMust(0, fflMust(root.Use(prompt.Component, prompt.Defaults())).Wait())
		var tsvc htools.Service
		var ps *prompt.Service
		g := fflMust(root.Inject([]string{htools.Key.Name(), prompt.Key.Name()}, func(c *cordis.Context) (err error) {
			if tsvc, err = htools.Key.Get(c); err != nil {
				return err
			}
			ps, err = prompt.Key.Get(c)
			return err
		}))
		fflMust(0, g.Wait())
		fflMust(tsvc.Register(root, htools.Define(htools.Spec[fflTextIn, string]{
			Name: r.tool, Description: "Tool " + r.tool + ".",
			Run:     func(_ context.Context, in fflTextIn, _ htools.Run) (string, error) { return in.Text, nil },
			Overlap: func(fflTextIn) htools.Overlap { return htools.Free },
		})))
		off := 0
		r.guard = fflMust(repeat.New(views.New(), fflOneSession{&r.sess},
			repeat.Config{Thresholds: []int{r.remindAt}, RepeatEvery: &off, StopAt: r.stopAt}))
		fflMust(0, r.guard.Mount(root, tsvc))

		var turns []fakemodel.Turn
		for i := 1; i <= r.calls; i++ {
			turns = append(turns, fakemodel.Calls(fakemodel.Tool(fmt.Sprintf("c%d", i), r.tool, `{"text":"x"}`)))
		}
		const id session.ID = "s-ffl-repeat"
		r.sess = fflMust(session.NewService(root, memstore.New(), session.Config{}).Create(fflBG, nil,
			session.CreateOptions{Header: session.Header{ID: string(id)}}))
		sess := r.sess
		tb.Cleanup(func() { _ = sess.Close(fflBG) })
		rt := llm.New()
		tr := fakemodel.NewTransport(tb, turns...)
		fakemodel.Register(tb, rt, fflRoute, tr)
		inbox := fflMust(agent.OpenInbox(fflBG, r.sess))
		mod := fflMust(agent.OpenModel(fflBG, r.sess, agent.ModelOptions{Initial: agent.ModelSelection{Route: fflRoute}}))
		drv := fflMust(driver.Start(driver.Options{
			Context: root, Agent: fflAgent{ref: agent.Ref{Session: id, Incarnation: 1}},
			Session: r.sess, Inbox: inbox, Model: mod, Models: rt, Tools: tsvc, Prompt: ps,
		}))
		tb.Cleanup(func() {
			ctx, cancel := context.WithTimeout(fflBG, 10*time.Second)
			defer cancel()
			_ = drv.Close(ctx)
		})
		fflMust(inbox.Send(fflBG, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "loop"}))
		ctx, cancel := context.WithTimeout(fflBG, 10*time.Second)
		defer cancel()
		if err := drv.WaitIdle(ctx); err != nil {
			return fmt.Errorf("wait idle: %w", err)
		}
		r.evs = fflMust(r.sess.Read(fflBG, 0, 0))
		return nil
	})
}

func fflOfType(evs []event.Event, typ string) []event.Event {
	var out []event.Event
	for _, e := range evs {
		if e.Type() == typ {
			out = append(out, e)
		}
	}
	return out
}

func (s *fflState) onlyResultCarriesTheReminder(n int) error {
	results := fflOfType(s.rep.evs, "tool/result")
	if len(results) < n {
		return fmt.Errorf("%d tool results, want at least %d", len(results), n)
	}
	for i, e := range results {
		got := strings.Contains(e.Raw(), "same tool call as the previous")
		if got != (i+1 == n) {
			return fmt.Errorf("tool result %d carries the reminder: %v, want %v (%s)", i+1, got, i+1 == n, e.Raw())
		}
	}
	return nil
}

func (s *fflState) theTurnEndsLoopDetected(reason string, steps int) error {
	r := s.rep
	var ends []event.TurnEnd
	for _, e := range fflOfType(r.evs, "turn/end") {
		var te event.TurnEnd
		if err := json.Unmarshal([]byte(e.Raw()), &te); err != nil {
			return err
		}
		ends = append(ends, te)
	}
	want := fmt.Sprintf("%s: %s was called %d times", reason, r.tool, r.stopAt)
	if len(ends) != 1 || ends[0].Reason.Kind != event.ReasonBlocked || ends[0].Reason.By != repeat.By ||
		!strings.HasPrefix(ends[0].Reason.Detail, want) {
		return fmt.Errorf("turn/end %+v, want one blocked by %s with %q", ends, repeat.By, want)
	}
	if n := len(fflOfType(r.evs, "step/end")); n != steps {
		return fmt.Errorf("%d steps ran, want %d", n, steps)
	}
	if n := len(fflOfType(r.evs, "tool/result")); n != steps {
		return fmt.Errorf("%d tool results, want %d", n, steps)
	}
	if ch, err := r.guard.Chain(fflBG, r.sess.ID()); err != nil || ch.Count != r.stopAt || ch.Tool != r.tool {
		return fmt.Errorf("chain %+v (%v), want %s x%d", ch, err, r.tool, r.stopAt)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Task list fold survives reopen.
// ---------------------------------------------------------------------------

type fflTodo struct {
	root   *cordis.Context
	layout home.Layout
	tsvc   htools.Service
	reg    *views.Registry
	st     *sqlite.Store
	h      session.Handle
	step   int
	before []sstore.Record
	after  []sstore.Record
}

const fflTodoID session.ID = "s-ffl-todo"

var fflSerial = func() todo.Config { no := false; return todo.Config{AllowParallelInProgress: &no} }()

func (s *fflState) openTodoStore() session.Service {
	d := s.todo
	d.st = fflMust(sqlite.OpenHome(fflBG, d.layout))
	st := d.st
	s.tb.Cleanup(func() { _ = st.Close(fflBG) })
	d.reg = views.New()
	fflMust(views.Ensure(d.reg, todo.FoldView()))
	return session.NewService(d.root, d.st, session.Config{Folder: d.reg})
}

func (s *fflState) aTodoSession() error {
	return s.try(func() error {
		root, tab := fflToolRoot(s.tb)
		s.todo = &fflTodo{root: root, layout: home.New(s.tb.TempDir())}
		d := s.todo
		fflMust(0, home.Ensure(d.layout))
		d.tsvc = core.NewWith(root, tab, core.Config{Checkpoint: checkpoint.Default{}})
		ss := s.openTodoStore()
		fflMust(d.tsvc.Register(root, todo.Declare(ss, fflSerial)))
		d.h = fflMust(ss.Create(fflBG, nil, session.CreateOptions{Header: session.Header{ID: string(fflTodoID)}}))
		h := d.h
		s.tb.Cleanup(func() { _ = h.Close(fflBG) })
		return nil
	})
}

func (s *fflState) todoWrite(args string) error {
	return s.try(func() error {
		d := s.todo
		d.step++
		res := fflRunStep(d.tsvc, d.h, fflTodoID, d.step, htools.CallRequest{ID: fmt.Sprintf("c%d", d.step), Name: todo.ToolName, Arguments: args})
		if len(res) != 1 || res[0].IsError {
			return fmt.Errorf("todo_write refused: %+v", res)
		}
		return nil
	})
}

func (s *fflState) theModelAddsThreeTasks() error {
	return s.todoWrite(`{"todos":[{"content":"read","status":"pending"},{"content":"edit","status":"pending"},{"content":"test","status":"pending"}]}`)
}

func (s *fflState) theModelCompletesOneTask() error {
	return s.todoWrite(`{"todos":[{"content":"read","status":"completed"},{"content":"edit","status":"pending"},{"content":"test","status":"pending"}]}`)
}

func (s *fflState) theFoldedListHas(items, done int) error {
	l, err := todo.Read(fflBG, s.todo.reg, s.todo.h)
	if err != nil {
		return err
	}
	n := 0
	for _, it := range l.Todos {
		if it.Status == todo.Completed {
			n++
		}
	}
	if len(l.Todos) != items || n != done {
		return fmt.Errorf("folded list %+v: %d items with %d done, want %d with %d", l, len(l.Todos), n, items, done)
	}
	return nil
}

func (s *fflState) theTodoStoreIsReopened() error {
	return s.try(func() error {
		d := s.todo
		fflMust(d.h.Append(fflBG, fflMust(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}}))))
		fflMust(0, d.h.Close(fflBG))
		fflMust(0, d.st.Flush(fflBG))
		d.before = fflRecords(d.st, string(fflTodoID))
		fflMust(0, d.st.Close(fflBG))
		ss := s.openTodoStore()
		h, _, err := ss.Open(fflBG, nil, fflTodoID, session.OpenOptions{})
		if err != nil {
			return err
		}
		d.h = h
		s.tb.Cleanup(func() { _ = h.Close(fflBG) })
		d.after = fflRecords(d.st, string(fflTodoID))
		return nil
	})
}

func (s *fflState) theStoredTodoEventsAreUnchanged() error {
	d := s.todo
	if err := fflSameRecords(d.before, d.after); err != nil {
		return err
	}
	n := 0
	for _, r := range d.after {
		if r.Type == todo.WriteType.Name() {
			n++
		}
	}
	if n != 2 {
		return fmt.Errorf("%d todo/write events stored, want 2", n)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario state and registration.
// ---------------------------------------------------------------------------

type fflState struct {
	tb   *fflTB
	obs  *fflObserve
	chg  *fflChanges
	rep  *fflRepeat
	todo *fflTodo
}

// try runs f, turning a Fatal or a must panic into the step's error.
func (s *fflState) try(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(fflFatal); ok {
				err = s.tb.failure()
				return
			}
			err = fmt.Errorf("%v", r)
		}
	}()
	return f()
}

func InitializeScenario_core_session_and_context_parity_file_features_task_list_and_loop_reminders(ctx *godog.ScenarioContext) {
	s := &fflState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = fflState{tb: &fflTB{TB: fflOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		if err := s.tb.finish(); err != nil && stepErr == nil {
			return c, fmt.Errorf("scenario cleanup: %w", err)
		}
		return c, nil
	})

	ctx.Step(`^a temp workspace with "([^"]+)" holding "([^"]*)" and the read-before-edit policy on$`, s.aWorkspaceWithPolicyOn)
	ctx.Step(`^the model edits "([^"]+)" replacing "([^"]*)" with "([^"]*)"(?: without reading it)?$`, s.theModelEdits)
	ctx.Step(`^the model reads "([^"]+)"$`, s.theModelReads)
	ctx.Step(`^an outside writer changes "([^"]+)" to "([^"]*)"$`, s.anOutsideWriterChanges)
	ctx.Step(`^the edit is refused with "([^"]+)"$`, s.theEditIsRefusedWith)
	ctx.Step(`^the edit succeeds$`, s.theEditSucceeds)
	ctx.Step(`^"([^"]+)" on disk is "([^"]*)"$`, s.fileOnDiskIs)

	ctx.Step(`^a temp Git repository with a committed file "([^"]+)"$`, s.aGitRepoWithCommittedFile)
	ctx.Step(`^a turn modifies "([^"]+)" and adds "([^"]+)"$`, s.aTurnModifiesAndAdds)
	ctx.Step(`^the turn's changed-files event lists exactly "([^"]+)" as "([^"]+)" and "([^"]+)" as "([^"]+)"$`, s.theChangedFilesEventLists)
	ctx.Step(`^the changes store is closed and reopened$`, s.theChangesStoreIsReopened)
	ctx.Step(`^the stored session events are unchanged by the reopen$`, s.theStoredSessionEventsAreUnchanged)

	ctx.Step(`^a scripted model that repeats one identical "([^"]+)" tool call (\d+) times$`, s.aModelThatRepeats)
	ctx.Step(`^the repeat guard reminds at (\d+) and stops the turn at (\d+)$`, s.theGuardRemindsAndStops)
	ctx.Step(`^the agent loop runs$`, s.theAgentLoopRuns)
	ctx.Step(`^only tool result (\d+) carries the repeat reminder$`, s.onlyResultCarriesTheReminder)
	ctx.Step(`^the turn ends blocked by the repeat guard with reason "([^"]+)" after (\d+) steps$`, s.theTurnEndsLoopDetected)

	ctx.Step(`^a todo session on an embedded SQLite home$`, s.aTodoSession)
	ctx.Step(`^the model adds three tasks$`, s.theModelAddsThreeTasks)
	ctx.Step(`^the model completes one task$`, s.theModelCompletesOneTask)
	ctx.Step(`^the folded task list has (\d+) items with (\d+) done$`, s.theFoldedListHas)
	ctx.Step(`^the todo store is closed and reopened$`, s.theTodoStoreIsReopened)
	ctx.Step(`^the stored todo events are unchanged by the reopen$`, s.theStoredTodoEventsAreUnchanged)
}

func TestE2E_core_session_and_context_parity_file_features_task_list_and_loop_reminders(t *testing.T) {
	fflOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_session_and_context_parity_file_features_task_list_and_loop_reminders,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_session_and_context_parity_file_features_task_list_and_loop_reminders.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}

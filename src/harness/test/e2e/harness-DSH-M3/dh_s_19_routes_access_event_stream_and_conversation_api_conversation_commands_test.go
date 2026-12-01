//go:build e2e

package e2e

// Step definitions of
// dh_s_19_routes_access_event_stream_and_conversation_api_conversation_commands.feature:
// host.conversation's Create, Prompt, Continue and Fork (DH-T-API-5, -7, -25,
// -26) and its Problem mapper (M3-C-10). Proofs: a modernc.org/sqlite session
// store under a testkit/temphome home in t.TempDir(), closed and reopened
// in-test where a scenario proves persistence (TC-05s), with model output from
// embed.FS recordings served by testkit/model; the mapper rows are in-process.
// Nothing is skipped: a store or home that cannot be provisioned fails the
// scenario.

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

const (
	ccmRoute  vocab.RouteID = "r/a"
	ccmPreset               = "test-preset"
	ccmWait                 = 30 * time.Second
)

//go:embed testdata/conversation_commands_replies.json
var ccmRecordings embed.FS

// ccmOuterT is the test running the suite; scenario temp dirs come from it.
var ccmOuterT *testing.T

// ccmConfig offers the fake model's one route and model (H-5).
var ccmConfig = conversation.Config{Route: ccmRoute, Models: []string{fakemodel.ModelName}}

// ccmFatal is the panic a ccmTB.Fatalf raises; guard turns it into the step's error.
type ccmFatal struct{ msg string }

// ccmTB is a scenario-scoped testing.TB for the test kit: its cleanups run when
// the scenario ends and its errors fail the scenario, not the whole suite.
type ccmTB struct {
	testing.TB
	mu       sync.Mutex
	errs     []string
	cleanups []func()
}

func (t *ccmTB) Helper() {}

func (t *ccmTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *ccmTB) Errorf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, fmt.Sprintf(format, args...))
}

func (t *ccmTB) Error(args ...any) { t.Errorf("%s", fmt.Sprint(args...)) }

func (t *ccmTB) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(ccmFatal{fmt.Sprintf(format, args...)})
}

func (t *ccmTB) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }

func (t *ccmTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.errs) > 0
}

// finish runs the cleanups last first and reports every error recorded.
func (t *ccmTB) finish() error {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(ccmFatal); !ok {
						t.Errorf("cleanup panicked: %v", r)
					}
				}
			}()
			cs[i]()
		}()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) > 0 {
		return errors.New(strings.Join(t.errs, "; "))
	}
	return nil
}

// guard turns a ccmFatal panic into the step's error.
func ccmGuard(err *error) {
	if r := recover(); r != nil {
		f, ok := r.(ccmFatal)
		if !ok {
			panic(r)
		}
		*err = errors.New(f.msg)
	}
}

func ccmMust[T any](v T, err error) T {
	if err != nil {
		panic(ccmFatal{err.Error()})
	}
	return v
}

// ccmPrompt is a one-section prompter with the view's tools.
type ccmPrompt struct{}

func (ccmPrompt) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "e2e", Order: prompt.OrderHarness, Owner: "e2e-ccm", Text: "You are the e2e agent."}}}
	for _, d := range in.View.Tools() {
		a.Tools = append(a.Tools, d.Schema())
	}
	fp, err := vocab.Digest(a.Tools)
	a.Fingerprint = fp
	return a, err
}

func (ccmPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

// ccmRig is the commands over a driven registry on a SQLite store at path and
// the replay model serving its turns in order.
type ccmRig struct {
	tb    *ccmTB
	root  *cordis.Context
	reg   agent.Registry
	svc   session.Service
	st    *sqlite.Store
	tr    *fakemodel.Transport
	cmds  conversation.Commands
	close func()
}

// ccmReplies are the first n recorded answers, one turn each.
func ccmReplies(n int) []fakemodel.Turn {
	b := ccmMust(ccmRecordings.ReadFile("testdata/conversation_commands_replies.json"))
	var texts []string
	if err := json.Unmarshal(b, &texts); err != nil || len(texts) < n {
		panic(ccmFatal{fmt.Sprintf("recordings: %d texts, %v; want %d", len(texts), err, n)})
	}
	out := make([]fakemodel.Turn, n)
	for i := range n {
		out[i] = fakemodel.Reply(texts[i])
	}
	return out
}

func ccmOpen(tb *ccmTB, path string, turns ...fakemodel.Turn) *ccmRig {
	ctx := context.Background()
	st := ccmMust(sqlite.Open(ctx, path))
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	var once sync.Once
	closeAll := func() {
		once.Do(func() {
			root.Dispose()
			if err := st.Close(ctx); err != nil {
				tb.Errorf("close store: %v", err)
			}
		})
	}
	tb.Cleanup(closeAll)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		ccmMust(0, ccmMust(root.Use(c, cordis.None{})).Wait())
	}
	var tsvc tools.Service
	ccmMust(0, ccmMust(root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		tsvc, err = tools.Key.Get(c)
		return err
	})).Wait())
	folds := views.New()
	svc := session.NewService(root, st, session.Config{Folder: folds})
	reg := agent.NewRegistry(root)
	rt := llm.New()
	tr := fakemodel.NewTransport(tb, turns...)
	fakemodel.Register(tb, rt, ccmRoute, tr)
	scopes := scope.NewTable(root)
	var drvCtx *cordis.Context
	ccmMust(0, ccmMust(root.Apply("driver", func(c *cordis.Context) error { drvCtx = c; return nil })).Wait())
	f := ccmMust(driver.NewFactory(driver.FactoryOptions{
		Context: drvCtx, Sessions: svc, Scopes: scopes, Models: rt, Tools: tsvc, Prompt: ccmPrompt{},
	}))
	ccmMust(reg.SetFactory(root, f))
	cat := ccmMust(catalog.Build([]catalog.Item{{Name: "session.scope", Component: scope.Component}}))
	presets := ccmMust(agentpreset.New(root, agentpreset.Options{Catalogue: cat, Scopes: scopes, Version: "e2e"}))
	ccmMust(0, presets.Load(agentpreset.Config{Default: ccmPreset}, []agentpreset.Declaration{{ID: ccmPreset}, {ID: "other"}}))
	cmds := ccmMust(conversation.New(conversation.Options{Owner: root, Agents: reg, Sessions: svc, Store: st,
		Presets: presets, Views: folds, Config: ccmConfig}))
	return &ccmRig{tb: tb, root: root, reg: reg, svc: svc, st: st, tr: tr, cmds: cmds, close: closeAll}
}

func (r *ccmRig) create(ctx context.Context, ws string) session.ID {
	c := ccmMust(r.cmds.Create(ctx, conversation.CreateRequest{Workspace: ws, Preset: ccmPreset,
		Model: agent.ModelSelection{Route: ccmRoute, Model: fakemodel.ModelName}}))
	return c.Session
}

func (r *ccmRig) prompt(ctx context.Context, id session.ID, req, text string) conversation.Receipt {
	return ccmMust(r.cmds.Prompt(ctx, conversation.PromptRequest{Session: id, RequestID: req, Text: text, By: "owner"}))
}

// settle waits for the n-th model request and then for id's agent to go idle.
func (r *ccmRig) settle(ctx context.Context, id session.ID, n int) {
	ccmMust(0, r.tr.WaitRequests(ctx, n))
	a, ok := r.reg.Get(id)
	if !ok {
		r.tb.Fatalf("session %s is not live", id)
	}
	ccmMust(0, agent.WaitIdle(ctx, a))
}

func (r *ccmRig) events(ctx context.Context, id session.ID) []event.Event {
	rs, release, err := r.svc.OpenRead(ctx, id)
	ccmMust(0, err)
	defer release()
	return ccmMust(rs.Read(ctx, 0, 0))
}

func ccmUserMessages(evs []event.Event) int {
	n := 0
	for _, ev := range evs {
		if store.IsPrompt(ev.Type(), ev.Op().Kind) {
			n++
		}
	}
	return n
}

// ccmPromptTexts are the texts of the user messages spliced into evs, in order.
func ccmPromptTexts(evs []event.Event) []string {
	var out []string
	for _, ev := range evs {
		if ev.Type() != agent.SplicedType.Name() {
			continue
		}
		sp, err := agent.SplicedType.As(ev)
		if err != nil {
			continue
		}
		for _, m := range sp.Inserted {
			if m.Source == agent.SourceUser {
				out = append(out, m.Text)
			}
		}
	}
	return out
}

type ccmRow struct {
	code   vocab.Code
	status int
	key    string
}

type ccmState struct {
	tb     *ccmTB
	ctx    context.Context
	cancel context.CancelFunc
	path   string
	ws     string
	r      *ccmRig
	sid    session.ID

	receipts [2]conversation.Receipt
	first    conversation.Receipt
	again    conversation.Receipt
	before   int

	created [2]conversation.Created

	parent    []event.Event
	parentReq fakemodel.Body
	forked    conversation.Forked
	cont      conversation.Receipt
	contErr   error

	rows     []ccmRow
	mappings []conversation.Mapping
	problems [][2]string
}

func (s *ccmState) reset() {
	s.tb = &ccmTB{TB: ccmOuterT}
	s.ctx, s.cancel = context.WithTimeout(context.Background(), ccmWait)
	s.tb.Cleanup(s.cancel)
}

// home is a fresh store path under a testkit/temphome home.
func (s *ccmState) home() string {
	home := temphome.Dir(s.tb)
	ccmMust(0, os.MkdirAll(home, 0o700))
	return filepath.Join(home, "dsh.db")
}

// ---------------------------------------------------------------- DH-T-API-5

func (s *ccmState) givenSessionWithRecordings() (err error) {
	defer ccmGuard(&err)
	s.path = s.home()
	s.r = ccmOpen(s.tb, s.path, ccmReplies(1)...)
	s.sid = s.r.create(s.ctx, s.tb.TempDir())
	return nil
}

func (s *ccmState) whenTwoGoroutinesPrompt(req string) (err error) {
	defer ccmGuard(&err)
	var wg sync.WaitGroup
	var errs [2]error
	for i := range 2 {
		wg.Go(func() {
			s.receipts[i], errs[i] = s.r.cmds.Prompt(s.ctx, conversation.PromptRequest{Session: s.sid, RequestID: req, Text: "hello", By: "owner"})
		})
	}
	wg.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		return err
	}
	s.r.settle(s.ctx, s.sid, 1)
	return nil
}

func (s *ccmState) thenOneUserMessage() (err error) {
	defer ccmGuard(&err)
	if n := ccmUserMessages(s.r.events(s.ctx, s.sid)); n != 1 {
		return fmt.Errorf("user messages = %d, want 1", n)
	}
	return nil
}

func (s *ccmState) thenSameSeq() error {
	a, b := s.receipts[0], s.receipts[1]
	if a.Seq == 0 || a.Seq != b.Seq {
		return fmt.Errorf("receipts carry seq %d and %d, want one non-zero seq", a.Seq, b.Seq)
	}
	if a.Message != "r1" || b.Message != "r1" || a.Session != s.sid || b.Session != s.sid {
		return fmt.Errorf("receipts %+v and %+v, want message r1 on %s", a, b, s.sid)
	}
	return nil
}

func (s *ccmState) thenExactlyOneDuplicate() (err error) {
	defer ccmGuard(&err)
	if s.receipts[0].Duplicate == s.receipts[1].Duplicate {
		return fmt.Errorf("duplicates %v and %v, want exactly one true", s.receipts[0].Duplicate, s.receipts[1].Duplicate)
	}
	if again := s.r.prompt(s.ctx, s.sid, "r1", "hello"); !again.Duplicate || again.Seq != s.receipts[0].Seq {
		return fmt.Errorf("repeat after the claim = %+v, want the first receipt as a duplicate", again)
	}
	return nil
}

// ---------------------------------------------------------------- DH-T-API-7

func (s *ccmState) givenAcceptedPrompt(req string) (err error) {
	defer ccmGuard(&err)
	s.path = s.home()
	s.r = ccmOpen(s.tb, s.path, ccmReplies(1)...)
	s.sid = s.r.create(s.ctx, s.tb.TempDir())
	s.first = s.r.prompt(s.ctx, s.sid, req, "hello")
	if s.first.Duplicate || s.first.Seq == 0 {
		return fmt.Errorf("first prompt receipt = %+v, want a fresh admission", s.first)
	}
	s.r.settle(s.ctx, s.sid, 1)
	return nil
}

func (s *ccmState) whenReopenedAndRepeated(req string) (err error) {
	defer ccmGuard(&err)
	s.r.close()
	s.r = ccmOpen(s.tb, s.path)
	s.before = len(s.r.events(s.ctx, s.sid))
	s.again = s.r.prompt(s.ctx, s.sid, req, "hello")
	return nil
}

func (s *ccmState) thenFirstReceipt() error {
	if !s.again.Duplicate || s.again.Seq != s.first.Seq || s.again.Message != s.first.Message || s.again.Session != s.sid {
		return fmt.Errorf("after reopen = %+v, want the first receipt %+v as a duplicate", s.again, s.first)
	}
	return nil
}

func (s *ccmState) thenNoSecondMessage() (err error) {
	defer ccmGuard(&err)
	evs := s.r.events(s.ctx, s.sid)
	if n := ccmUserMessages(evs); n != 1 {
		return fmt.Errorf("user messages = %d, want 1", n)
	}
	for _, ev := range evs[s.before:] {
		if ev.Type() == agent.SplicedType.Name() {
			return fmt.Errorf("a splice was appended after the reopen at seq %d", ev.Seq())
		}
	}
	return nil
}

// ---------------------------------------------------------------- DH-T-API-25

func (s *ccmState) givenBlankUnderLease() (err error) {
	defer ccmGuard(&err)
	s.path = s.home()
	s.r = ccmOpen(s.tb, s.path)
	s.ws = s.tb.TempDir()
	s.sid = s.r.create(s.ctx, s.ws)
	cont := ccmMust(s.r.cmds.Continuation(s.ctx, s.sid))
	if !cont.Blank || !cont.Lease.Held || cont.Workspace != s.ws {
		return fmt.Errorf("fold of the new session = %+v, want blank and leased in %s", cont, s.ws)
	}
	return nil
}

func (s *ccmState) whenCreateTwice() (err error) {
	defer ccmGuard(&err)
	for i := range 2 {
		s.created[i] = ccmMust(s.r.cmds.Create(s.ctx, conversation.CreateRequest{Workspace: s.ws, Preset: ccmPreset}))
	}
	return nil
}

func (s *ccmState) thenBothBlank() error {
	for i, c := range s.created {
		if c.Session != s.sid || !c.Reused {
			return fmt.Errorf("create %d = %+v, want %s reused", i+1, c, s.sid)
		}
	}
	return nil
}

func (s *ccmState) thenOneSession() (err error) {
	defer ccmGuard(&err)
	page := ccmMust(s.r.st.List(s.ctx, store.Query{}))
	if len(page.Summaries) != 1 || string(page.Summaries[0].Header.ID) != string(s.sid) {
		return fmt.Errorf("store holds %+v, want the one session %s", page.Summaries, s.sid)
	}
	return nil
}

// ---------------------------------------------------------------- DH-T-API-26

func (s *ccmState) givenTwoCompletedTurns() (err error) {
	defer ccmGuard(&err)
	s.path = s.home()
	// Two completed turns, a third that fails with a continuable code, and the
	// answer the child's retry is served.
	replies := ccmReplies(3)
	failed := fakemodel.Turn{Events: []fakemodel.Event{fakemodel.Error(vocab.CodeServer, "the provider failed")}}
	s.r = ccmOpen(s.tb, s.path, replies[0], replies[1], failed, replies[2])
	s.sid = s.r.create(s.ctx, s.tb.TempDir())
	s.r.prompt(s.ctx, s.sid, "r1", "first")
	s.r.settle(s.ctx, s.sid, 1)
	s.r.prompt(s.ctx, s.sid, "r2", "second")
	s.r.settle(s.ctx, s.sid, 2)
	s.r.prompt(s.ctx, s.sid, "r3", "third")
	s.r.settle(s.ctx, s.sid, 3)
	s.parent = s.r.events(s.ctx, s.sid)
	completed, failures := 0, 0
	for _, ev := range s.parent {
		if ev.Type() != event.TurnEndType.Name() {
			continue
		}
		p := ccmMust(event.TurnEndType.As(ev))
		switch {
		case p.Reason.Failure != nil && p.Reason.Failure.Code == vocab.CodeServer:
			failures++
		case p.Reason.Kind == event.ReasonCompleted && p.Reason.Failure == nil:
			completed++
		}
	}
	if completed != 2 || failures != 1 {
		return fmt.Errorf("parent log holds %d completed and %d llm/server turn/end events, want 2 and 1", completed, failures)
	}
	if pc := ccmMust(s.r.cmds.Continuation(s.ctx, s.sid)); !pc.Offered() || pc.Failure != vocab.CodeServer {
		return fmt.Errorf("parent fold after the failed turn = %+v, want continue offered", pc)
	}
	s.parentReq = ccmRequestBody(s.r.tr.Requests()[2])
	return nil
}

// ccmRequestBody decodes the body the fake model's adapter posted.
func ccmRequestBody(r fakemodel.Request) fakemodel.Body {
	var b fakemodel.Body
	if err := json.Unmarshal(r.Body, &b); err != nil {
		panic(ccmFatal{fmt.Sprintf("model request body %q: %v", r.Body, err)})
	}
	return b
}

// whenForkAndContinue forks at the parent's last settled turn, the failed one:
// the scenario's "last completed" is the last turn/end, and it is the one the
// child must inherit for Continue to be offered. Fork's default boundary skips
// failed turns, so At is explicit.
func (s *ccmState) whenForkAndContinue() (err error) {
	defer ccmGuard(&err)
	var last event.Seq
	for _, ev := range s.parent {
		if ev.Type() == event.TurnEndType.Name() {
			last = ev.Seq()
		}
	}
	s.forked = ccmMust(s.r.cmds.Fork(s.ctx, conversation.ForkRequest{Session: s.sid, At: last}))
	if s.forked.Through != last || s.forked.Session == "" || s.forked.Session == s.sid {
		return fmt.Errorf("fork = %+v, want a new session through seq %d", s.forked, last)
	}
	s.cont, s.contErr = s.r.cmds.Continue(s.ctx, conversation.ContinueRequest{Session: s.forked.Session, RequestID: "c1", By: "owner"})
	if s.contErr != nil {
		return fmt.Errorf("continue on the child after the inherited llm/server failure: %w", s.contErr)
	}
	s.r.settle(s.ctx, s.forked.Session, 4)
	return nil
}

func (s *ccmState) thenChildStartsWithParent() (err error) {
	defer ccmGuard(&err)
	child := s.r.events(s.ctx, s.forked.Session)
	n := int(s.forked.Through) + 1
	if len(child) <= n {
		return fmt.Errorf("child holds %d events, want the %d inherited and its own title", len(child), n)
	}
	// Every persisted field of each inherited event, payload and cold bytes
	// included, is the parent's.
	for i := range n {
		if c, p := child[i].Record(), s.parent[i].Record(); !c.Equal(p) {
			return fmt.Errorf("child event %d differs from the parent's:\n child  %+v\n parent %+v", i, c, p)
		}
	}
	if got, want := ccmPromptTexts(child[:n]), []string{"first", "second", "third"}; !slices.Equal(got, want) {
		return fmt.Errorf("inherited user messages %q, want %q", got, want)
	}
	// The child's Continue left the parent as it was before the fork.
	after := s.r.events(s.ctx, s.sid)
	if len(after) != len(s.parent) {
		return fmt.Errorf("parent log grew from %d to %d events across the fork and the child's Continue", len(s.parent), len(after))
	}
	for i := range after {
		if !after[i].Record().Equal(s.parent[i].Record()) {
			return fmt.Errorf("parent event %d changed across the fork and the child's Continue", i)
		}
	}
	if child[n].Seq() != s.forked.Through+1 {
		return fmt.Errorf("child's first own event is at seq %d, want %d", child[n].Seq(), s.forked.Through+1)
	}
	last := s.parent[s.forked.Through]
	if last.Type() != event.TurnEndType.Name() {
		return fmt.Errorf("fork point is %s, want the last turn/end", last.Type())
	}
	if p := ccmMust(event.TurnEndType.As(last)); p.Reason.Failure == nil || p.Reason.Failure.Code != vocab.CodeServer {
		return fmt.Errorf("fork point ends with %+v, want the llm/server failure", p.Reason)
	}
	if s.forked.Title != "first (fork 1)" {
		return fmt.Errorf("fork title = %q, want %q", s.forked.Title, "first (fork 1)")
	}
	// Continue admitted one retry splice on the child, after its title.
	if s.cont.Duplicate || s.cont.Session != s.forked.Session || s.cont.Message != "c1" || s.cont.Seq <= s.forked.Through+1 {
		return fmt.Errorf("continue receipt = %+v, want a fresh c1 on %s after seq %d", s.cont, s.forked.Session, s.forked.Through+1)
	}
	retries := 0
	for _, ev := range child[n:] {
		if ev.Type() != agent.SplicedType.Name() {
			continue
		}
		sp := ccmMust(agent.SplicedType.As(ev))
		for _, m := range sp.Inserted {
			if m.Source != conversation.SourceRetry {
				return fmt.Errorf("child splice at seq %d inserts a %s message, want only the retry", ev.Seq(), m.Source)
			}
			if m.ID != "c1" || ev.Seq() != s.cont.Seq {
				return fmt.Errorf("retry %q spliced at seq %d, want c1 at %d", m.ID, ev.Seq(), s.cont.Seq)
			}
			retries++
		}
	}
	if retries != 1 {
		return fmt.Errorf("child holds %d retry messages, want 1", retries)
	}
	return nil
}

func (s *ccmState) thenFoldNamesParent() (err error) {
	defer ccmGuard(&err)
	cont := ccmMust(s.r.cmds.Continuation(s.ctx, s.forked.Session))
	pc := ccmMust(s.r.cmds.Continuation(s.ctx, s.sid))
	if cont.Preset != ccmPreset || cont.Preset != pc.Preset {
		return fmt.Errorf("child preset %q, parent %q; want %q", cont.Preset, pc.Preset, ccmPreset)
	}
	if cont.Model.Route != pc.Model.Route || cont.Model.Model != pc.Model.Model || cont.Model.Route != ccmRoute || cont.Model.Model != fakemodel.ModelName {
		return fmt.Errorf("child model %+v, parent %+v; want %s %s", cont.Model, pc.Model, ccmRoute, fakemodel.ModelName)
	}
	if cont.Blank || cont.Failure != "" || cont.LastRetry != "c1" || cont.RetrySeq != s.cont.Seq {
		return fmt.Errorf("child fold %+v, want a non-blank session whose retry c1 at seq %d cleared the failure", cont, s.cont.Seq)
	}
	// The parent still offers its own continue: the child's retry was not its.
	if !pc.Offered() || pc.Failure != vocab.CodeServer || pc.LastRetry != "" {
		return fmt.Errorf("parent fold %+v, want its llm/server failure still offered and no retry", pc)
	}
	return nil
}

func (s *ccmState) thenChildContinues() (err error) {
	defer ccmGuard(&err)
	reqs := s.r.tr.Requests()
	if len(reqs) != 4 {
		return fmt.Errorf("model served %d requests, want the parent's 3 and the child's retry", len(reqs))
	}
	retry := ccmRequestBody(reqs[3])
	if retry.Route != ccmRoute || retry.Model != fakemodel.ModelName {
		return fmt.Errorf("child's retry served on %s %s, want the parent's %s %s", retry.Route, retry.Model, ccmRoute, fakemodel.ModelName)
	}
	if s.parentReq.Route != retry.Route || s.parentReq.Model != retry.Model {
		return fmt.Errorf("parent's failed turn was on %s %s, the child's retry on %s %s", s.parentReq.Route, s.parentReq.Model, retry.Route, retry.Model)
	}
	// The retry carries the inherited history, not a fresh conversation.
	if retry.Messages < s.parentReq.Messages {
		return fmt.Errorf("child's retry sent %d messages, want at least the %d of the parent's failed turn", retry.Messages, s.parentReq.Messages)
	}
	var end *event.TurnEnd
	for _, ev := range s.r.events(s.ctx, s.forked.Session) {
		if ev.Seq() > s.cont.Seq && ev.Type() == event.TurnEndType.Name() {
			p := ccmMust(event.TurnEndType.As(ev))
			end = &p
		}
	}
	if end == nil || end.Reason.Kind != event.ReasonCompleted || end.Reason.Failure != nil {
		return fmt.Errorf("child's turn after the retry ended %+v, want completed", end)
	}
	if n := ccmUserMessages(s.r.events(s.ctx, s.sid)); n != 3 {
		return fmt.Errorf("parent user messages = %d after the child's retry, want 3", n)
	}
	return nil
}

// ---------------------------------------------------------------- M3-C-10

func (s *ccmState) givenSixCodes(tbl *godog.Table) error {
	s.rows = nil
	for i, row := range tbl.Rows {
		if i == 0 {
			continue
		}
		st, err := strconv.Atoi(row.Cells[1].Value)
		if err != nil {
			return err
		}
		s.rows = append(s.rows, ccmRow{code: vocab.Code(row.Cells[0].Value), status: st, key: row.Cells[2].Value})
	}
	if len(s.rows) != 6 || len(conversation.ContinuableCodes) != 6 {
		return fmt.Errorf("table holds %d codes, the impl %d; want the six", len(s.rows), len(conversation.ContinuableCodes))
	}
	for _, r := range s.rows {
		if !conversation.Continuable(r.code) {
			return fmt.Errorf("%s is not one of the impl's continuable codes %v", r.code, conversation.ContinuableCodes)
		}
	}
	return nil
}

func (s *ccmState) whenMapperRuns() error {
	s.mappings, s.problems = nil, nil
	for _, r := range s.rows {
		err := fmt.Errorf("command: %w", &vocab.Failure{Code: r.code, RetryAfter: 1500 * time.Millisecond})
		s.mappings = append(s.mappings, conversation.Map(err))
		en, zh := conversation.ProblemOf(err, "en"), conversation.ProblemOf(err, "zh")
		if en.Status != zh.Status || en.RetryAfter != zh.RetryAfter || en.Code != zh.Code {
			return fmt.Errorf("%s: en problem %+v and zh problem %+v differ beyond the detail", r.code, en, zh)
		}
		s.problems = append(s.problems, [2]string{en.Detail, zh.Detail})
	}
	return nil
}

func (s *ccmState) thenDocumented() error {
	keys := map[string]bool{}
	for i, r := range s.rows {
		m := s.mappings[i]
		if m.Status != r.status || m.Code != "" {
			return fmt.Errorf("%s: status %d code %q, want %d and a bare status", r.code, m.Status, m.Code, r.status)
		}
		if r.status == http.StatusTooManyRequests && r.code != vocab.CodeRateLimit {
			return fmt.Errorf("%s: only the rate limit answers 429", r.code)
		}
		if m.RetryAfter != 2 {
			return fmt.Errorf("%s: retry after %d, want 2 (1.5 s rounded up)", r.code, m.RetryAfter)
		}
		if m.Detail.Key != r.key || keys[m.Detail.Key] {
			return fmt.Errorf("%s: detail key %q, want the distinct %q", r.code, m.Detail.Key, r.key)
		}
		keys[m.Detail.Key] = true
		if m.Detail.En == "" || m.Detail.Zh == "" || m.Detail.En == m.Detail.Zh {
			return fmt.Errorf("%s: detail %+v lacks an en and a distinct zh text", r.code, m.Detail)
		}
		if s.problems[i][0] != m.Detail.En || s.problems[i][1] != m.Detail.Zh {
			return fmt.Errorf("%s: problems carry %q / %q, want %q / %q", r.code, s.problems[i][0], s.problems[i][1], m.Detail.En, m.Detail.Zh)
		}
	}
	return nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_conversation_commands(ctx *godog.ScenarioContext) {
	s := &ccmState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		s.reset()
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if ferr := s.tb.finish(); ferr != nil && err == nil {
			err = ferr
		}
		return c, err
	})

	ctx.Step(`^a session on a store in t\.TempDir\(\) and replay recordings from embed\.FS$`, s.givenSessionWithRecordings)
	ctx.Step(`^two goroutines call Prompt with the same request id "([^"]+)"$`, s.whenTwoGoroutinesPrompt)
	ctx.Step(`^the log holds one user message$`, s.thenOneUserMessage)
	ctx.Step(`^both receipts carry the same Seq$`, s.thenSameSeq)
	ctx.Step(`^exactly one receipt reads Duplicate: true$`, s.thenExactlyOneDuplicate)

	ctx.Step(`^a prompt accepted with request id "([^"]+)"$`, s.givenAcceptedPrompt)
	ctx.Step(`^the store is closed and reopened and Prompt\("([^"]+)"\) is repeated$`, s.whenReopenedAndRepeated)
	ctx.Step(`^the first receipt is returned$`, s.thenFirstReceipt)
	ctx.Step(`^no second message is appended$`, s.thenNoSecondMessage)

	ctx.Step(`^a workspace with one blank session holding the lease$`, s.givenBlankUnderLease)
	ctx.Step(`^Create runs twice for that workspace$`, s.whenCreateTwice)
	ctx.Step(`^both return the blank session's id$`, s.thenBothBlank)
	ctx.Step(`^the store holds one session$`, s.thenOneSession)

	ctx.Step(`^a session with two completed turns$`, s.givenTwoCompletedTurns)
	ctx.Step(`^Fork\(sid, at=last completed\) and then Continue\(child\) run$`, s.whenForkAndContinue)
	ctx.Step(`^the child's log starts with the parent's events up to that seq$`, s.thenChildStartsWithParent)
	ctx.Step(`^its continuation fold names the parent's preset and model$`, s.thenFoldNamesParent)
	ctx.Step(`^the child continues on the parent's model$`, s.thenChildContinues)

	ctx.Step(`^each of the six confirmed continuation failure codes as a fake command error$`, s.givenSixCodes)
	ctx.Step(`^the mapper runs$`, s.whenMapperRuns)
	ctx.Step(`^each yields its documented status and code with an en and a zh detail key$`, s.thenDocumented)
}

func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_conversation_commands(t *testing.T) {
	ccmOuterT = t
	t.Cleanup(func() { ccmOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_conversation_commands,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_conversation_commands.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}

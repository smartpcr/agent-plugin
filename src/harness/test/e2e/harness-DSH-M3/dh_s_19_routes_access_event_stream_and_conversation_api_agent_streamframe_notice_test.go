//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

const (
	sfnRoute   vocab.RouteID = "r/sfn"
	sfnBackoff               = time.Second
	sfnWait                  = 10 * time.Second
)

var sfnBG = context.Background()

// sfnOuterT is the test running the suite; scenario temp dirs come from it.
var sfnOuterT *testing.T

// sfnFatal is the panic a sfnTB.Fatalf raises; guard turns it into the step's error.
type sfnFatal struct{ msg string }

// sfnTB is a scenario-scoped testing.TB for the test kit: its cleanups run when
// the scenario ends and its errors fail the scenario, not the whole suite.
type sfnTB struct {
	testing.TB
	mu       sync.Mutex
	errs     []string
	cleanups []func()
}

func (t *sfnTB) Helper() {}

func (t *sfnTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *sfnTB) Errorf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs = append(t.errs, fmt.Sprintf(format, args...))
}

func (t *sfnTB) Error(args ...any) { t.Errorf("%s", fmt.Sprint(args...)) }

func (t *sfnTB) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(sfnFatal{fmt.Sprintf(format, args...)})
}

func (t *sfnTB) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }

func (t *sfnTB) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.errs) > 0
}

// finish runs the cleanups last first and reports every error recorded.
func (t *sfnTB) finish() error {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		func() {
			defer func() {
				if r := recover(); r != nil {
					if _, ok := r.(sfnFatal); !ok {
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

// sfnAgent is the agent the driver runs for, at the root scope.
type sfnAgent struct {
	agent.Agent
	ref agent.Ref
}

func (a sfnAgent) Ref() agent.Ref               { return a.ref }
func (a sfnAgent) ScopeKey() scope.Key          { return scope.Key{} }
func (a sfnAgent) Scope() *cordis.Context       { return nil }
func (a sfnAgent) Session() session.ReadSession { return nil }

// sfnPrompt is a one-section prompter with the view's tools by name.
type sfnPrompt struct{}

func (sfnPrompt) Assemble(ctx context.Context, in prompt.Input) (prompt.Assembly, error) {
	if err := ctx.Err(); err != nil {
		return prompt.Assembly{}, err
	}
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "e2e", Order: prompt.OrderHarness, Owner: "e2e-sfn", Text: "You are the e2e agent."}}}
	byName := map[string]vocab.ToolSchema{}
	var names []string
	for _, d := range in.View.Tools() {
		names = append(names, d.Name())
		byName[d.Name()] = d.Schema()
	}
	slices.Sort(names)
	for _, n := range names {
		a.Tools = append(a.Tools, byName[n])
	}
	fp, err := vocab.Digest(struct {
		Tools []vocab.ToolSchema `json:"tools"`
	}{a.Tools})
	if err != nil {
		return prompt.Assembly{}, err
	}
	a.Fingerprint = fp
	return a, nil
}

func (sfnPrompt) Render(a prompt.Assembly) (string, error) {
	texts := make([]string, len(a.Sections))
	for i, s := range a.Sections {
		texts[i] = s.Text
	}
	return strings.Join(texts, "\n\n"), nil
}

type sfnEchoIn struct {
	Text string `json:"text" dsh:"required"`
}

type sfnState struct {
	t       *sfnTB
	root    *cordis.Context
	svc     tools.Service
	id      session.ID
	scripts []fakemodel.Script
	clk     *clock.Manual

	layout home.Layout
	st     *sqlite.Store
	stOpen bool

	mu     sync.Mutex
	frames []agent.StreamFrame

	sess session.Handle
	drv  *driver.Driver
	evs  []event.Event
	recs []store.Record
}

// guard runs a step body, turning a test-kit Fatalf into the step's error.
func (s *sfnState) guard(f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if fe, ok := r.(sfnFatal); ok {
				err = errors.New(fe.msg)
				return
			}
			panic(r)
		}
	}()
	return f()
}

// boot composes a root with the scope table and the tool pipeline, with one
// "echo" tool so the step's view is not empty.
func (s *sfnState) boot() error {
	if s.root != nil {
		return nil
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	s.t.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		g, err := root.Use(c, cordis.None{})
		if err != nil {
			return err
		}
		if err := g.Wait(); err != nil {
			return err
		}
	}
	var svc tools.Service
	g, err := root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		svc, err = tools.Key.Get(c)
		return err
	})
	if err != nil {
		return err
	}
	if err := g.Wait(); err != nil {
		return err
	}
	if _, err := svc.Register(root, tools.Define(tools.Spec[sfnEchoIn, string]{
		Name: "echo", Description: "Echoes its text.",
		Run:     func(_ context.Context, in sfnEchoIn, _ tools.Run) (string, error) { return in.Text, nil },
		Overlap: func(sfnEchoIn) tools.Overlap { return tools.Free },
	})); err != nil {
		return err
	}
	s.root, s.svc = root, svc
	return nil
}

// sfnDeltas is a one-block text stream of parts; done ends it with a stop, else
// it is the prefix of a stream that then fails.
func sfnDeltas(done bool, parts ...string) []vocab.Chunk {
	cs := []vocab.Chunk{vocab.BlockStart{Index: 0, Kind: vocab.KindText}}
	for _, p := range parts {
		cs = append(cs, vocab.TextDelta{Index: 0, Text: p})
	}
	if done {
		cs = append(cs,
			vocab.BlockEnd{Index: 0, Block: vocab.TextBlock(strings.Join(parts, ""))},
			vocab.UsageChunk{Usage: vocab.Usage{Input: 1, Output: 1}},
			vocab.Finish{Reason: vocab.FinishStop})
	}
	return cs
}

// ---------------------------------------------------------------- Given

func (s *sfnState) retriedRecording() error {
	return s.guard(func() error {
		if err := s.boot(); err != nil {
			return err
		}
		server, err := vocab.NewFailure(vocab.CodeServer, "overloaded")
		if err != nil {
			return err
		}
		s.id = "s-sfn-order"
		s.clk = clock.NewManual(time.Unix(1_700_000_000, 0))
		s.scripts = []fakemodel.Script{
			fakemodel.Fails(server, sfnDeltas(false, "one ", "two ", "three")...),
			fakemodel.Chunks(sfnDeltas(true, "uno ", "dos ", "tres")...),
		}
		// Every failed attempt is retried after the backoff on the fake clock.
		_, err = agent.AttemptFailed.On(s.root, func(_ *cordis.Context, _ agent.AttemptFailure, _ func(agent.AttemptFailure) (agent.AttemptDecision, error)) (agent.AttemptDecision, error) {
			return agent.Retry{After: sfnBackoff, Reason: "transient"}, nil
		})
		return err
	})
}

func (s *sfnState) sqliteSession() error {
	return s.guard(func() error {
		if err := s.boot(); err != nil {
			return err
		}
		s.layout = temphome.New(s.t)
		st, err := sqlite.OpenHome(sfnBG, s.layout)
		if err != nil {
			return fmt.Errorf("open the SQLite store in the temp home: %w", err)
		}
		s.st, s.stOpen = st, true
		s.t.Cleanup(func() {
			if s.stOpen {
				_ = s.st.Close(sfnBG)
			}
		})
		s.id = "s-sfn-journal"
		s.scripts = []fakemodel.Script{fakemodel.Chunks(sfnDeltas(true, "alpha|", "bravo|", "charlie|")...)}
		return nil
	})
}

func (s *sfnState) observer() error {
	if s.root == nil {
		return errors.New("no root to observe")
	}
	_, err := agent.Streamed.On(s.root, func(_ *cordis.Context, f agent.StreamFrame) error {
		s.mu.Lock()
		s.frames = append(s.frames, f)
		s.mu.Unlock()
		return nil
	})
	return err
}

// ----------------------------------------------------------------- When

// start opens the session on the store, the scripted route and the driver.
func (s *sfnState) start() error {
	var st store.Store = memstore.New()
	if s.st != nil {
		st = s.st
	}
	sess, err := session.NewService(s.root, st, session.Config{}).Create(sfnBG, nil,
		session.CreateOptions{Header: session.Header{ID: string(s.id)}})
	if err != nil {
		return fmt.Errorf("create the session: %w", err)
	}
	s.sess = sess
	s.t.Cleanup(func() { _ = sess.Close(sfnBG) })
	rt := llm.New()
	fakemodel.RegisterScripted(s.t, rt, sfnRoute, fakemodel.NewScripted(s.t, s.scripts...))
	inbox, err := agent.OpenInbox(sfnBG, sess)
	if err != nil {
		return err
	}
	mod, err := agent.OpenModel(sfnBG, sess, agent.ModelOptions{Initial: agent.ModelSelection{Route: sfnRoute}})
	if err != nil {
		return err
	}
	opts := driver.Options{
		Context: s.root, Agent: sfnAgent{ref: agent.Ref{Session: s.id, Incarnation: 1}},
		Session: sess, Inbox: inbox, Model: mod, Models: rt, Tools: s.svc, Prompt: sfnPrompt{},
	}
	if s.clk != nil {
		opts.Now, opts.After = s.clk.Now, s.clk.After
	}
	drv, err := driver.Start(opts)
	if err != nil {
		return fmt.Errorf("start the driver: %w", err)
	}
	s.drv = drv
	s.t.Cleanup(func() { _ = s.closeDriver() })
	_, err = inbox.Send(sfnBG, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: "go"})
	return err
}

func (s *sfnState) idle() error {
	ctx, cancel := context.WithTimeout(sfnBG, sfnWait)
	defer cancel()
	if err := s.drv.WaitIdle(ctx); err != nil {
		return fmt.Errorf("wait idle: %w", err)
	}
	if err := s.drv.Err(); err != nil {
		return fmt.Errorf("the driver stopped: %w", err)
	}
	return nil
}

func (s *sfnState) closeDriver() error {
	if s.drv == nil {
		return nil
	}
	d := s.drv
	s.drv = nil
	ctx, cancel := context.WithTimeout(sfnBG, sfnWait)
	defer cancel()
	return d.Close(ctx)
}

func (s *sfnState) runOnFakeClock() error {
	return s.guard(func() error {
		if err := s.start(); err != nil {
			return err
		}
		if !s.clk.BlockUntil(1, sfnWait) {
			return errors.New("the driver never waited to retry")
		}
		s.clk.Advance(sfnBackoff)
		if err := s.idle(); err != nil {
			return err
		}
		evs, err := s.sess.Read(sfnBG, 0, 0)
		s.evs = evs
		return err
	})
}

// settleAndReadBack runs the turn, closes the driver, session and store, then
// reopens the store from the home and reads the session's records back.
func (s *sfnState) settleAndReadBack() error {
	return s.guard(func() error {
		if err := s.start(); err != nil {
			return err
		}
		if err := s.idle(); err != nil {
			return err
		}
		if err := s.closeDriver(); err != nil {
			return fmt.Errorf("close the driver: %w", err)
		}
		if err := s.sess.Close(sfnBG); err != nil {
			return fmt.Errorf("close the session: %w", err)
		}
		s.stOpen = false
		if err := s.st.Close(sfnBG); err != nil {
			return fmt.Errorf("close the store: %w", err)
		}
		st, err := sqlite.OpenHome(sfnBG, s.layout)
		if err != nil {
			return fmt.Errorf("reopen the SQLite store: %w", err)
		}
		s.st, s.stOpen = st, true
		rd, err := st.OpenRead(sfnBG, string(s.id))
		if err != nil {
			return fmt.Errorf("open the log for read: %w", err)
		}
		defer func() { _ = rd.Close(sfnBG) }()
		recs, err := rd.Read(sfnBG, 0, 0, store.ReadOptions{WithAux: true})
		if err != nil {
			return fmt.Errorf("read the log back: %w", err)
		}
		if len(recs) == 0 {
			return errors.New("the log read back empty")
		}
		s.recs = recs
		return nil
	})
}

// ----------------------------------------------------------------- Then

func (s *sfnState) allFrames() []agent.StreamFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]agent.StreamFrame(nil), s.frames...)
}

// byAttempt groups the frames by attempt, keeping arrival order.
func (s *sfnState) byAttempt() map[int][]agent.StreamFrame {
	out := map[int][]agent.StreamFrame{}
	for _, f := range s.allFrames() {
		out[f.Attempt] = append(out[f.Attempt], f)
	}
	return out
}

func (s *sfnState) startChunksEndPerAttempt() error {
	got := s.allFrames()
	if len(got) != 10 {
		return fmt.Errorf("%d frames, want 10: %+v", len(got), got)
	}
	want := []agent.FrameKind{agent.FrameStart, agent.FrameChunk, agent.FrameChunk, agent.FrameChunk, agent.FrameEnd}
	for i, f := range got {
		attempt := i/5 + 1
		if f.Attempt != attempt || f.Kind != want[i%5] {
			return fmt.Errorf("frame %d is %s of attempt %d, want %s of attempt %d", i, f.Kind, f.Attempt, want[i%5], attempt)
		}
		if f.Session != s.id || f.Turn != 1 || f.Step != 1 {
			return fmt.Errorf("frame %d is of %s turn %d step %d, want %s turn 1 step 1", i, f.Session, f.Turn, f.Step, s.id)
		}
		if f.Kind != agent.FrameChunk && (f.Text != "" || f.Reasoning != "") {
			return fmt.Errorf("frame %d (%s) carries text %+v", i, f.Kind, f)
		}
	}
	return nil
}

func (s *sfnState) seqZeroToFour() error {
	groups := s.byAttempt()
	for _, a := range []int{1, 2} {
		fs := groups[a]
		if len(fs) != 5 {
			return fmt.Errorf("attempt %d has %d frames, want 5", a, len(fs))
		}
		for i, f := range fs {
			if f.Seq != i {
				return fmt.Errorf("attempt %d frame %d has Seq %d, want %d", a, i, f.Seq, i)
			}
		}
	}
	return nil
}

func sfnChunkText(fs []agent.StreamFrame) string {
	var b strings.Builder
	for _, f := range fs {
		if f.Kind == agent.FrameChunk {
			b.WriteString(f.Text)
		}
	}
	return b.String()
}

func sfnMessageText(raw string) (string, error) {
	var p event.AssistantMessagePayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, bl := range p.Message.Blocks() {
		if bl.Kind == vocab.KindText && bl.Text != nil {
			b.WriteString(bl.Text.Text)
		}
	}
	return b.String(), nil
}

func (s *sfnState) settledIsAttempt2() error {
	groups := s.byAttempt()
	if a1 := sfnChunkText(groups[1]); a1 != "one two three" {
		return fmt.Errorf("attempt 1 chunks joined %q, want %q", a1, "one two three")
	}
	want := sfnChunkText(groups[2])
	if want != "uno dos tres" {
		return fmt.Errorf("attempt 2 chunks joined %q, want %q", want, "uno dos tres")
	}
	var msgs []event.Event
	for _, e := range s.evs {
		if e.Type() == "assistant/message" {
			msgs = append(msgs, e)
		}
	}
	if len(msgs) != 1 {
		return fmt.Errorf("%d assistant/message events, want 1", len(msgs))
	}
	got, err := sfnMessageText(msgs[0].Raw())
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("settled text %q, want attempt 2's chunks joined %q", got, want)
	}
	return nil
}

func (s *sfnState) observerSaw(n int) error {
	got := s.allFrames()
	if len(got) != n {
		return fmt.Errorf("the observer saw %d frames, want %d: %+v", len(got), n, got)
	}
	if got[0].Kind != agent.FrameStart || got[n-1].Kind != agent.FrameEnd {
		return fmt.Errorf("frames %+v do not open with Start and close with End", got)
	}
	return nil
}

func (s *sfnState) noFrameRecord() error {
	for _, rec := range s.recs {
		t := strings.ToLower(rec.Type)
		if strings.Contains(t, "stream") || strings.Contains(t, "frame") {
			return fmt.Errorf("record %d is a stream frame: %s %s", rec.Seq, rec.Type, rec.Payload)
		}
	}
	return nil
}

func (s *sfnState) assistantOnce() error {
	messages, carrying := 0, 0
	for _, rec := range s.recs {
		if rec.Type == "assistant/message" {
			messages++
			got, err := sfnMessageText(rec.Payload)
			if err != nil {
				return fmt.Errorf("decode the assistant message: %w", err)
			}
			if got != "alpha|bravo|charlie|" {
				return fmt.Errorf("assistant message text %q, want %q", got, "alpha|bravo|charlie|")
			}
		}
		if strings.Contains(rec.Payload+rec.Cold, "bravo|") {
			carrying++
		}
	}
	if messages != 1 {
		return fmt.Errorf("%d assistant/message records, want 1", messages)
	}
	if carrying != 1 {
		return fmt.Errorf("%d records carry the streamed text, want only the assistant message", carrying)
	}
	return nil
}

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_agent_streamframe_notice(ctx *godog.ScenarioContext) {
	var s *sfnState
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if sfnOuterT == nil {
			return c, errors.New("no outer *testing.T; run through TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_agent_streamframe_notice")
		}
		s = &sfnState{t: &sfnTB{TB: sfnOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if s == nil {
			return c, err
		}
		if ferr := s.t.finish(); ferr != nil && err == nil {
			return c, ferr
		}
		return c, err
	})

	ctx.Step(`^a replay recording with one retried attempt of three deltas each$`, func() error { return s.retriedRecording() })
	ctx.Step(`^a session run on a SQLite store in a temp home$`, func() error { return s.sqliteSession() })
	ctx.Step(`^an observer collecting agent\.StreamFrame notices$`, func() error { return s.observer() })
	ctx.Step(`^the turn runs to idle on the fake clock$`, func() error { return s.runOnFakeClock() })
	ctx.Step(`^the turn settles and the log is read back$`, func() error { return s.settleAndReadBack() })
	ctx.Step(`^the observer sees Start, Chunk x3, End for attempt 1 and for attempt 2$`, func() error { return s.startChunksEndPerAttempt() })
	ctx.Step(`^the frames of each attempt carry Seq 0 to 4$`, func() error { return s.seqZeroToFour() })
	ctx.Step(`^the settled message text equals attempt 2's chunks joined$`, func() error { return s.settledIsAttempt2() })
	ctx.Step(`^the observer saw the (\d+) frames of the attempt$`, func(n int) error { return s.observerSaw(n) })
	ctx.Step(`^no stream-frame record exists in the log$`, func() error { return s.noFrameRecord() })
	ctx.Step(`^the assistant message is present once$`, func() error { return s.assistantOnce() })
}

func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_agent_streamframe_notice(t *testing.T) {
	sfnOuterT = t
	t.Cleanup(func() { sfnOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_agent_streamframe_notice,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_agent_streamframe_notice.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}

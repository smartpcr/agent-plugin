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
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/local"
	subagenttools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	teamtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fixture"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// amdOuterT is the test running the suite; each scenario wraps it in an sllTB
// (the scenario-scoped testing.TB of this package).
var amdOuterT *testing.T

var amdBG = context.Background()

const amdRoute vocab.RouteID = "r/amd"

// amdGolden is the committed replay golden of the impl workstream.
var amdGolden = filepath.Join("..", "..", "..", "internal", "delegate", "subagent", "testdata", "replay", "children.golden")

func amdMust2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

// ---------------------------------------------------------------------------
// The in-process delegation world: a real agent registry and driver over a
// session service on a memory store, with the subagent manager, a reviewer
// delegation target, team.board and team.tools mounted from the binary's
// catalogue.
// ---------------------------------------------------------------------------

type amdEnv struct {
	root   *cordis.Context
	reg    agent.Registry
	sess   session.Service
	st     store.Store
	rt     subagent.Runtime
	models *llm.Runtime
}

func amdNewEnv(tb testing.TB) *amdEnv {
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	tb.Cleanup(root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		sllMust(0, sllMust(root.Use(c, cordis.None{})).Wait())
	}
	sllMust(0, sllMust(root.Use(prompt.Component, prompt.Defaults())).Wait())
	var tsvc tools.Service
	var ps *prompt.Service
	sllMust(0, sllMust(root.Inject([]string{tools.Key.Name(), prompt.Key.Name()}, func(c *cordis.Context) (err error) {
		if tsvc, err = tools.Key.Get(c); err != nil {
			return err
		}
		ps, err = prompt.Key.Get(c)
		return err
	})).Wait())
	// Interception lets llm.replay serve the routes.
	st := memstore.New()
	e := &amdEnv{root: root, reg: agent.NewRegistry(root), st: st, models: llm.New(llm.WithInterception(root))}
	e.sess = session.NewService(root, st, session.Config{})
	f := sllMust(driver.NewFactory(driver.FactoryOptions{Context: root, Scopes: scope.NewTable(root), Models: e.models, Tools: tsvc, Prompt: ps, Sessions: e.sess}))
	sllMust(e.reg.SetFactory(root, f))
	e.rt = subagent.New(e.reg, subagent.WithInteractions(human.New()),
		subagent.WithSandbox(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}),
		subagent.WithSessions(e.sess), subagent.WithConfig(subagent.Config{}))
	return e
}

// amdTree mounts the delegation tree on a fresh env after mount registers its
// model, and returns the env and a func that runs the lead to its result.
func amdTree(tb testing.TB, mount func(*amdEnv)) (*amdEnv, func() subagent.Result) {
	c := sllMust(builtin.Catalog())
	items := map[string]*cordis.Component{}
	for _, name := range []string{subagent.Name, subagenttools.TargetName, subagenttools.ControlName, team.Name, teamtools.Name} {
		items[name] = sllMust(c.Lookup(name)).Component
	}
	e := amdNewEnv(tb)
	mount(e)
	sllMust(agent.Agents.Provide(e.root, e.reg))
	sllMust(session.Key.Provide(e.root, e.sess))
	sllMust(human.Key.Provide(e.root, human.Registry(human.New())))
	sllMust(sandbox.ResolverKey.Provide(e.root, sandbox.Resolver(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite})))
	sllMust(views.Key.Provide(e.root, views.New()))
	sllMust(0, sllMust(e.root.Use(items[subagent.Name], subagent.Config{MaxDepth: 2})).Wait())
	sllMust(0, sllMust(e.root.Use(items[team.Name], team.Config{})).Wait())
	sllMust(0, sllMust(e.root.Use(items[subagenttools.TargetName], subagenttools.Config{Instance: "reviewer"})).Wait())
	sllMust(0, sllMust(e.root.Use(items[subagenttools.ControlName], subagenttools.Limits{})).Wait())
	sllMust(0, sllMust(e.root.Use(items[teamtools.Name], cordis.None{})).Wait())
	var rt subagent.Runtime
	var owner *cordis.Context
	sllMust(0, sllMust(e.root.Inject([]string{subagent.Key.Name()}, func(ctx *cordis.Context) (err error) {
		owner = ctx
		rt, err = subagent.Key.Get(ctx)
		return err
	})).Wait())
	return e, func() subagent.Result {
		a := sllMust(rt.Start(owner, subagent.Spec{Session: "lead", Prompt: "do it", Model: &agent.ModelSelection{Route: amdRoute}}))
		ctx, cancel := context.WithTimeout(amdBG, 30*time.Second)
		defer cancel()
		return sllMust(a.Result(ctx))
	}
}

func amdCalls(id, name, args string) fakemodel.Script {
	return fakemodel.Chunks(
		vocab.BlockStart{Index: 0, Kind: vocab.KindToolUse},
		vocab.ToolCallDelta{Index: 0, ID: id, Name: name},
		vocab.ToolCallDelta{Index: 0, ArgsDelta: args},
		vocab.BlockEnd{Index: 0, Block: vocab.ToolUseBlock(id, name, json.RawMessage(args))},
		vocab.UsageChunk{Usage: vocab.Usage{Input: 1, Output: 1}},
		vocab.Finish{Reason: vocab.FinishToolCalls})
}

// export writes session id's log in the export format llm.replay reads.
func (e *amdEnv) export(id session.ID, path string) {
	rd, done := amdMust2(e.sess.OpenRead(amdBG, id))
	defer done()
	lines := []string{fmt.Sprintf(`{"dsh_export":1,"inherited":%d}`, rd.Header().InheritedCount)}
	n := &fixture.Normalizer{}
	for _, ev := range sllMust(rd.Read(amdBG, 0, 0)) {
		lines = append(lines, string(n.Normalize(sllMust(json.Marshal(map[string]string{"type": ev.Type(), "data": ev.Raw()})))))
	}
	sllMust(0, os.MkdirAll(filepath.Dir(path), 0o700))
	sllMust(0, os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600))
}

// children maps lead's children by replay.ChildKey to their session ids.
func (e *amdEnv) children() map[string]session.ID {
	rd, done := amdMust2(e.sess.OpenRead(amdBG, "lead"))
	defer done()
	ids := map[string]session.ID{}
	seen := map[session.ID]bool{}
	for _, r := range sllMust(subagent.ReadLedger(amdBG, rd)).Runs {
		if !seen[r.Child] {
			seen[r.Child] = true
			ids[replay.ChildKey(len(seen))] = r.Child
		}
	}
	return ids
}

func amdUnnamed(name string, child session.ID) string {
	if name == string(child) {
		return "<id>"
	}
	return name
}

// stream renders lead's tree as the golden holds it: each session (the root,
// then each child by name and start order) and its own events by type, with
// the model's text and tool calls and the runs' ends, free of ids and times.
func (e *amdEnv) stream() string {
	rd, done := amdMust2(e.sess.OpenRead(amdBG, "lead"))
	l := sllMust(subagent.ReadLedger(amdBG, rd))
	done()
	type member struct {
		id   session.ID
		name string
	}
	tree := []member{{"lead", "lead"}}
	seen := map[session.ID]bool{}
	for _, r := range l.Runs {
		if !seen[r.Child] {
			seen[r.Child] = true
			tree = append(tree, member{r.Child, fmt.Sprintf("%s#%d", amdUnnamed(r.Name, r.Child), len(seen))})
		}
	}
	var b strings.Builder
	for _, m := range tree {
		rd, done := amdMust2(e.sess.OpenRead(amdBG, m.id))
		for _, ev := range sllMust(rd.Read(amdBG, session.Offset(rd.Header().InheritedCount), 0)) {
			fmt.Fprintf(&b, "%s %s", m.name, ev.Type())
			switch ev.Type() {
			case "assistant/message":
				var p struct{ Message *vocab.Message }
				sllMust(0, json.Unmarshal([]byte(ev.Raw()), &p))
				for _, bl := range p.Message.Blocks() {
					switch {
					case bl.Text != nil:
						fmt.Fprintf(&b, " text=%q", bl.Text.Text)
					case bl.ToolUse != nil:
						fmt.Fprintf(&b, " call=%s%s", bl.ToolUse.Name, bl.ToolUse.Args)
					}
				}
			case subagent.StartedType.Name():
				s := sllMust(subagent.StartedType.As(ev))
				fmt.Fprintf(&b, " name=%s kind=%s depth=%d", amdUnnamed(s.Name, s.Child), s.Kind, s.Depth)
			case subagent.SettledType.Name():
				s := sllMust(subagent.SettledType.As(ev))
				fmt.Fprintf(&b, " stop=%s output=%q", s.Stop, s.Output)
			}
			b.WriteString("\n")
		}
		done()
	}
	return b.String()
}

// amdRequests renders the canonical requests each session sent, in tree and
// attempt order, normalised: child ids and runs are tokens.
func amdRequests(ids map[string]session.ID, sent func(name string) []string) string {
	n := &fixture.Normalizer{Paths: map[string]string{}}
	names := []string{"lead"}
	for name, id := range ids {
		n.Paths[string(id)] = "child:" + name
		names = append(names, name)
	}
	slices.Sort(names[1:])
	run := regexp.MustCompile(`run_[0-9a-f]{16}`)
	var b strings.Builder
	for _, name := range names {
		for i, r := range sent(name) {
			fmt.Fprintf(&b, "%s %d %s\n", name, i, run.ReplaceAllString(string(n.Normalize([]byte(r))), "<run>"))
		}
	}
	return b.String()
}

// amdCountingRT is a real runtime that counts the children it is asked for.
type amdCountingRT struct {
	subagent.Runtime
	starts atomic.Int32
}

func (r *amdCountingRT) Start(owner *cordis.Context, s subagent.Spec) (subagent.Activation, error) {
	r.starts.Add(1)
	return r.Runtime.Start(owner, s)
}

// amdResendText is what the root's model asks to send after the restart, by
// the same call id as the original: the message id is derived from the call,
// so delivery must serve the persisted original, never this text.
const amdResendText = "RESENT AFTER RESTART -- must never reach the child"

// newAMDModels is newAMSModels whose post-restart resend carries
// amdResendText instead of the original payload.
func newAMDModels() *amsModels {
	m := &amsModels{kidBusy: make(chan struct{}), kidAnswer: make(chan struct{})}
	stop := make(chan struct{})
	send := func(text string) string {
		return amsTool("m1", "send_message", map[string]string{"agent": "kid", "message": text})
	}
	wait := func(r *http.Request, ch chan struct{}) {
		select {
		case <-ch:
		case <-r.Context().Done():
		case <-time.After(time.Minute):
		}
	}
	root := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.root++
		n := m.root
		m.mu.Unlock()
		switch n {
		case 1:
			amsSSE(w, amsTool("c1", "subagent", map[string]any{"description": "kid", "prompt": "work on the build", "name": "kid", "provider": "kid"}), amsCalls)
		case 2:
			wait(r, m.kidBusy)
			amsSSE(w, send(amsText), amsTool("c2", "testkit_sleep", map[string]any{}), amsCalls)
		case 3:
			amsSSE(w, send(amdResendText), amsCalls)
		default:
			wait(r, m.kidAnswer)
			amsSSE(w, amsAnswer("done"))
		}
	}))
	kid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.kid++
		n := m.kid
		m.mu.Unlock()
		if n == 1 {
			close(m.kidBusy)
			select {
			case <-r.Context().Done():
			case <-stop:
			}
			return
		}
		amsSSE(w, amsAnswer("kid saw it"))
		if n == 2 {
			close(m.kidAnswer)
		}
	}))
	m.rootURL, m.kidURL = root.URL, kid.URL
	m.close = func() { close(stop); root.Close(); kid.Close() }
	return m
}

// amdLog is session id's records of type typ in the dsh home dir's database.
func amdLog(ctx context.Context, dir, id, typ string) []string {
	st := sllMust(sqlite.Open(ctx, home.New(dir).DB()))
	defer func() { _ = st.Close(ctx) }()
	rd := sllMust(st.OpenRead(ctx, id))
	defer func() { _ = rd.Close(ctx) }()
	var out []string
	for _, r := range sllMust(rd.Read(ctx, 0, 0, store.ReadOptions{})) {
		if typ == "" || r.Type == typ {
			out = append(out, r.Payload)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Scenario state and steps.
// ---------------------------------------------------------------------------

type amdState struct {
	tb *sllTB

	// replay
	dir, sentDir       string
	recorded, replayed string
	recSent            string
	play               *amdEnv

	// restart
	ctx    context.Context
	bin    string
	home   string
	models *amsModels
	root   string
	kid    string
	// persisted is kid's inbox entry for the message before the restart.
	persisted agent.InboxMessage

	// unknown route
	target  *subagenttools.Target
	counted *amdCountingRT
	env     *amdEnv
	err     error
}

func (s *amdState) do(f func() error) error { return sllTry(s.tb, f) }

func (s *amdState) aRecordedRootWithChildren() error {
	return s.do(func() error {
		model := fakemodel.NewScripted(s.tb,
			amdCalls("c1", "subagent_reviewer", `{"description":"review","prompt":"review the diff","name":"rev","wait":true}`),
			fakemodel.Answer("looks good"),
			amdCalls("c2", "subagent_reviewer", `{"description":"review again","prompt":"review the fix","name":"rev","wait":true}`),
			fakemodel.Answer("fix is good"),
			amdCalls("c3", "subagent_reviewer", `{"description":"check","prompt":"check the tests","wait":true}`),
			fakemodel.Answer("tests pass"),
			fakemodel.Answer("done"))
		rec, lead := amdTree(s.tb, func(e *amdEnv) { fakemodel.RegisterScripted(s.tb, e.models, amdRoute, model) })
		if r := lead(); r.Stop != subagent.StopCompleted || r.Output != "done" {
			return fmt.Errorf("recording: lead settled %+v", r)
		}
		s.dir = s.tb.TempDir()
		rec.export("lead", filepath.Join(s.dir, replay.SessionFile))
		ids := rec.children()
		if len(ids) != 3 {
			return fmt.Errorf("the recording has %d children, want 3 (rev, rev again, one unnamed)", len(ids))
		}
		byName := map[session.ID]string{"lead": "lead"}
		for key, id := range ids {
			rec.export(id, filepath.Join(s.dir, replay.ChildrenDir, key+".jsonl"))
			byName[id] = key
		}
		s.recorded = rec.stream()
		s.recSent = amdRequests(ids, func(name string) (out []string) {
			for _, a := range model.Attempts() {
				if byName[session.ID(a.Request.Meta().Session)] == name {
					out = append(out, a.Request.Canonical())
				}
			}
			return out
		})
		return nil
	})
}

func (s *amdState) llmReplayReplaysKeylessly() error {
	return s.do(func() error {
		s.sentDir = s.tb.TempDir()
		var fiber *cordis.Fiber
		play, lead := amdTree(s.tb, func(e *amdEnv) {
			sllMust(0, sllMust(e.root.Apply("runtime", func(c *cordis.Context) error {
				_, err := llm.RuntimeKey.Provide(c, e.models)
				return err
			})).Wait())
			// No model is registered: the replay's stub route is all there is.
			fiber = sllMust(e.root.Use(replay.Component, replay.Config{Scenario: s.dir, Route: string(amdRoute), Requests: s.sentDir}))
			sllMust(0, fiber.Wait())
		})
		s.tb.Cleanup(fiber.Dispose)
		if r := lead(); r.Stop != subagent.StopCompleted || r.Output != "done" {
			return fmt.Errorf("replay: lead settled %+v", r)
		}
		s.play, s.replayed = play, play.stream()
		return nil
	})
}

func (s *amdState) replayedEqualsRecorded() error {
	if s.replayed != s.recorded {
		return fmt.Errorf("the replayed stream differs from the recorded one:\n--- recorded\n%s--- replayed\n%s", s.recorded, s.replayed)
	}
	return nil
}

func (s *amdState) replayedEqualsGolden(name string) error {
	if !strings.HasSuffix(filepath.ToSlash(amdGolden), name) {
		return fmt.Errorf("golden %q is not the committed %s", name, amdGolden)
	}
	want, err := os.ReadFile(amdGolden)
	if err != nil {
		return fmt.Errorf("the committed golden: %w", err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != s.replayed {
		return fmt.Errorf("the replayed stream differs from %s:\n--- golden\n%s--- replayed\n%s", amdGolden, want, s.replayed)
	}
	return nil
}

func (s *amdState) replayedSentTheRecordedRequests() error {
	return s.do(func() error {
		got := amdRequests(s.play.children(), func(name string) (out []string) {
			prefix := ""
			if name != "lead" {
				prefix = name + "-"
			}
			for i := 0; ; i++ {
				b, err := os.ReadFile(filepath.Join(s.sentDir, fmt.Sprintf("%s%03d.json", prefix, i)))
				if err != nil {
					return out
				}
				out = append(out, strings.TrimSuffix(string(b), "\n"))
			}
		})
		if got == "" || got != s.recSent {
			return fmt.Errorf("the replayed requests differ from the recorded ones:\n--- recorded\n%s--- replayed\n%s", s.recSent, got)
		}
		return nil
	})
}

func (s *amdState) twoDshProcessesOnOneHome() error {
	return s.do(func() error {
		s.bin = launcher.Build(s.tb, filepath.Join("..", "..", ".."), "./cmd/dsh", "testhook")
		ctx, cancel := context.WithTimeout(amdBG, 4*time.Minute)
		s.tb.Cleanup(cancel)
		s.ctx = ctx
		s.models = newAMDModels()
		s.tb.Cleanup(s.models.close)
		s.home = temphome.New(s.tb).Root()
		temphome.Layer(s.tb, s.home, profile.Headless, amsLayer(s.models))
		return nil
	})
}

func (s *amdState) start(args ...string) (*exec.Cmd, *testkit.Buffer, chan struct{}) {
	cmd := exec.CommandContext(s.ctx, s.bin, append([]string{"--home", s.home, "headless"}, args...)...)
	cmd.Env, cmd.Dir = os.Environ(), s.tb.TempDir()
	stderr := &testkit.Buffer{}
	cmd.Stdout, cmd.Stderr = &testkit.Buffer{}, stderr
	sllMust(0, cmd.Start())
	done := make(chan struct{})
	go func() { defer close(done); _ = cmd.Wait() }()
	s.tb.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	return cmd, stderr, done
}

func (s *amdState) admitted() int {
	n := 0
	for _, p := range amdLog(s.ctx, s.home, s.kid, "user/message") {
		if strings.Contains(p, amsText) {
			n++
		}
	}
	return n
}

func (s *amdState) started() []subagent.Started {
	var out []subagent.Started
	for _, p := range amdLog(s.ctx, s.home, s.root, subagent.StartedType.Name()) {
		var st subagent.Started
		sllMust(0, json.Unmarshal([]byte(p), &st))
		out = append(out, st)
	}
	return out
}

func (s *amdState) rootMessagesChildAndHostIsKilled() error {
	return s.do(func() error {
		cmd, stderr, done := s.start("delegate to kid")
		for !strings.Contains(stderr.String(), "testkit_sleep: running") {
			select {
			case <-done:
				return fmt.Errorf("the first dsh exited %d before its turn held:\n%s", cmd.ProcessState.ExitCode(), stderr)
			case <-s.ctx.Done():
				return fmt.Errorf("the first dsh never reached testkit_sleep:\n%s", stderr)
			case <-time.After(20 * time.Millisecond):
			}
		}
		// send_message ran while kid's turn was still busy: the message is
		// queued, not yet admitted, when the host dies.
		if err := cmd.Process.Kill(); err != nil {
			return err
		}
		<-done
		run := amsRunLine.FindStringSubmatch(stderr.String())
		if run == nil {
			return fmt.Errorf("no run line:\n%s", stderr)
		}
		s.root = run[1]
		for _, st := range s.started() {
			if st.Name == "kid" {
				s.kid = string(st.Child)
			}
		}
		if s.kid == "" {
			return fmt.Errorf("the root's log started no kid:\n%s", stderr)
		}
		return nil
	})
}

// messageID is the inbox id of the root's send_message call m1.
func (s *amdState) messageID() string {
	return subagenttools.MessageID(tools.Run{CallID: "m1", Agent: agent.Ref{Session: session.ID(s.root)}})
}

// queued are the messages inserted into kid's inbox under the id of the
// root's send_message call, as its log holds them.
func (s *amdState) queued() []agent.InboxMessage {
	var out []agent.InboxMessage
	for _, p := range amdLog(s.ctx, s.home, s.kid, agent.SplicedType.Name()) {
		var sp agent.Splice
		sllMust(0, json.Unmarshal([]byte(p), &sp))
		for _, in := range sp.Inserted {
			if in.ID == s.messageID() {
				out = append(out, in)
			}
		}
	}
	return out
}

func (s *amdState) originalIsPersistedNotTaken() error {
	return s.do(func() error {
		q := s.queued()
		if len(q) != 1 {
			return fmt.Errorf("kid's log holds %d inserts of message %s before the restart; want the one original", len(q), s.messageID())
		}
		if q[0].Source != subagent.SourceAgentMessage || q[0].By != s.root || !strings.Contains(q[0].Text, amsText) {
			return fmt.Errorf("the persisted message is %+v; want the root's %q", q[0], amsText)
		}
		if n := s.admitted(); n != 0 {
			return fmt.Errorf("kid took the message %d times before the restart; want 0", n)
		}
		s.persisted = q[0]
		return nil
	})
}

func (s *amdState) secondHostResumesRoot() error {
	return s.do(func() error {
		cmd, stderr, done := s.start("--session", s.root, "again")
		select {
		case <-done:
		case <-s.ctx.Done():
			return fmt.Errorf("the second dsh did not exit:\n%s", stderr)
		}
		if code := cmd.ProcessState.ExitCode(); code != 0 {
			return fmt.Errorf("the second dsh exited %d:\n%s", code, stderr)
		}
		return nil
	})
}

func (s *amdState) childReceivesExactlyOnce() error {
	return s.do(func() error {
		if n := s.admitted(); n != 1 {
			return fmt.Errorf("kid took the message %d times; want exactly once", n)
		}
		// Recovery may move the persisted entry between lists (roused from
		// next-step into next-turn), but every insert under the id must be the
		// message persisted before the restart, never one rebuilt from the resend.
		q := s.queued()
		if len(q) == 0 {
			return fmt.Errorf("kid's log lost message %s", s.messageID())
		}
		for _, in := range q {
			if !reflect.DeepEqual(in, s.persisted) {
				return fmt.Errorf("kid's log holds %+v under %s after the restart; want the persisted original %+v", in, s.messageID(), s.persisted)
			}
		}
		for _, p := range amdLog(s.ctx, s.home, s.kid, "") {
			if strings.Contains(p, amdResendText) {
				return fmt.Errorf("the resend's fresh payload reached kid's log: %s", p)
			}
		}
		if r, k := s.models.counts(); r != 4 || k != 2 {
			return fmt.Errorf("%d root and %d kid model requests; want 4 and 2", r, k)
		}
		return nil
	})
}

func (s *amdState) childResumedOnceByTheResend() error {
	return s.do(func() error {
		var resumes []string
		for _, st := range s.started() {
			if string(st.Child) == s.kid && st.Kind == subagent.KindResume {
				resumes = append(resumes, st.ToolCall)
			}
		}
		if strings.Join(resumes, ",") != "m1" {
			return fmt.Errorf("kid's resume runs were started by %v; want one, by m1", resumes)
		}
		return nil
	})
}

func (s *amdState) theSubagentToolForTarget(instance, route string) error {
	return s.do(func() error {
		entry := func(id, model string) llm.Entry {
			return llm.Entry{ID: vocab.RouteID(id), Route: "vendor", Model: model, Wire: llm.WireOpenAIChat, DisplayName: model, ContextWindow: 1000}
		}
		cat := sllMust(llm.NewCatalogue(vocab.RouteID(route), entry(route, "model-a"), entry("vendor/model-b", "model-b")))
		s.env = amdNewEnv(s.tb)
		s.counted = &amdCountingRT{Runtime: s.env.rt}
		s.target = subagenttools.NewTarget(s.counted, nil,
			subagenttools.Config{Instance: instance, Routes: []vocab.RouteID{vocab.RouteID(route)}},
			func() *llm.Catalogue { return cat }, local.Spawn())
		d, err := s.target.Declaration()
		if err != nil {
			return err
		}
		if want := "subagent_" + instance; d.Name() != want {
			return fmt.Errorf("the tool is %q, want %q", d.Name(), want)
		}
		return nil
	})
}

func (s *amdState) theLeadCallsItWithRoute(route string) error {
	return s.do(func() error {
		lead := tools.Run{CallID: "call-1", Agent: agent.Ref{Session: "lead", Incarnation: 1}}
		_, s.err = s.target.Delegate(amdBG, subagenttools.DelegateIn{
			Description: "review", Prompt: "review the diff", Name: "rev", Provider: route, Wait: true}, lead)
		return nil
	})
}

func (s *amdState) itReturns(reason string) error {
	if s.err == nil {
		return fmt.Errorf("the call succeeded, want %s", reason)
	}
	if reason != string(llm.ReasonUnknownRoute) || !errors.Is(s.err, llm.ErrUnknownRoute) || !herr.Has(s.err, llm.ReasonUnknownRoute) {
		return fmt.Errorf("the call returned %v, want %s", s.err, reason)
	}
	return nil
}

func (s *amdState) noChildIsCreated() error {
	return s.do(func() error {
		if n := s.counted.starts.Load(); n != 0 {
			return fmt.Errorf("the refused call asked the runtime for %d children", n)
		}
		if p := sllMust(s.env.st.List(amdBG, store.Query{})); len(p.Summaries) != 0 {
			return fmt.Errorf("the refused call left %d sessions in the store", len(p.Summaries))
		}
		return nil
	})
}

func InitializeScenario_delegation_schedules_and_workflows_agent_messaging_delegation_tools_and_team_board(ctx *godog.ScenarioContext) {
	s := &amdState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = amdState{tb: &sllTB{TB: amdOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		if err := s.tb.finish(); err != nil && stepErr == nil {
			return c, fmt.Errorf("scenario cleanup: %w", err)
		}
		return c, nil
	})

	ctx.Step(`^a recorded root lead whose reviewer children are exported with it$`, s.aRecordedRootWithChildren)
	ctx.Step(`^llm/replay replays the exported tree keylessly$`, s.llmReplayReplaysKeylessly)
	ctx.Step(`^the replayed event stream equals the recorded one$`, s.replayedEqualsRecorded)
	ctx.Step(`^the replayed event stream equals "([^"]+)"$`, s.replayedEqualsGolden)
	ctx.Step(`^each replayed session sent the requests it sent when recorded$`, s.replayedSentTheRecordedRequests)

	ctx.Step(`^two dsh processes run one after the other on one temporary home$`, s.twoDshProcessesOnOneHome)
	ctx.Step(`^the root messages its waiting child and the first host is killed before delivery$`, s.rootMessagesChildAndHostIsKilled)
	ctx.Step(`^the original message is persisted in the child's inbox but not yet taken$`, s.originalIsPersistedNotTaken)
	ctx.Step(`^the second host resumes the root, whose model resends call m1 with different text$`, s.secondHostResumesRoot)
	ctx.Step(`^the child receives the persisted original exactly once, never the resent text$`, s.childReceivesExactlyOnce)
	ctx.Step(`^the child was resumed once, by the resent send_message call$`, s.childResumedOnceByTheResend)

	ctx.Step(`^the subagent tool for target "([^"]+)" authorised for route "([^"]+)"$`, s.theSubagentToolForTarget)
	ctx.Step(`^the lead calls it with route "([^"]+)"$`, s.theLeadCallsItWithRoute)
	ctx.Step(`^it returns "([^"]+)"$`, s.itReturns)
	ctx.Step(`^no child is created$`, s.noChildIsCreated)
}

func TestE2E_delegation_schedules_and_workflows_agent_messaging_delegation_tools_and_team_board(t *testing.T) {
	amdOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_delegation_schedules_and_workflows_agent_messaging_delegation_tools_and_team_board,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"delegation_schedules_and_workflows_agent_messaging_delegation_tools_and_team_board.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}

package chat

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/answerer"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// The recording (TC-13a): a real driver on the testkit/model replay transport,
// the guarded tool pipeline and the scripted answerer, in the shape of agent's
// flow F2 rig. Turn 1 asks for call-1, which asks the one approval (the
// answerer allows it once), then answers; turn 2 says it reads both files
// while asking for call-2 and call-3, which need none, then answers.
// The session's log is folded by a real transcript service.

const (
	replaySession = "s-chat"
	replayRoute   = vocab.RouteID("r/chat")
	replayTool    = "read"
	replayChannel = human.Channel("ui")
)

var replayRef = agent.Ref{Session: replaySession, Incarnation: 1}

type replayIn struct {
	Text string `json:"text" dsh:"required"`
}

type replayAgent struct{ agent.Agent }

func (replayAgent) Ref() agent.Ref      { return replayRef }
func (replayAgent) ScopeKey() scope.Key { return scope.Key{} }

// replayPrompt is a one-section prompter, so each step logs a system prompt.
type replayPrompt struct{}

func (replayPrompt) Assemble(_ context.Context, in prompt.Input) (prompt.Assembly, error) {
	a := prompt.Assembly{Sections: []prompt.RenderedSection{{Name: "test", Order: prompt.OrderHarness, Owner: "chat-test", Text: "You are the chat test agent."}}}
	for _, d := range in.View.Tools() {
		a.Tools = append(a.Tools, d.Schema())
	}
	fp, err := vocab.Digest(a.Tools)
	a.Fingerprint = fp
	return a, err
}

func (replayPrompt) Render(a prompt.Assembly) (string, error) { return a.Sections[0].Text, nil }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// payload decodes ev's payload.
func payload[T any](ev event.Event) T {
	var v T
	if err := json.Unmarshal([]byte(ev.Raw()), &v); err != nil {
		panic(err)
	}
	return v
}

// standIns are the node kinds C80 and C81 will register, keyed as they key
// them: the system prompt, a tool call through its result, an approval
// through its decision. The planner reads only their kind, seq and turn.
func standIns() []transcript.NodeDef {
	none := func(transcript.State, ui.Req) transcript.Node { return transcript.Node{} }
	byField := func(start, update, field string) func(ev event.Event) (string, transcript.Role, bool, bool) {
		return func(ev event.Event) (string, transcript.Role, bool, bool) {
			id, _ := payload[map[string]any](ev)[field].(string)
			role := transcript.Start
			if ev.Type() == update {
				role = transcript.Update
			}
			return id, role, false, id != "" && (ev.Type() == start || ev.Type() == update)
		}
	}
	state := func(_ transcript.State, ev event.Event) transcript.State {
		return transcript.State(strconv.Quote(ev.Type()))
	}
	return []transcript.NodeDef{
		{Kind: KindSystem, Types: []string{"system/message"}, View: none, Fold: state,
			Match: func(ev event.Event) (string, transcript.Role, bool, bool) {
				return strconv.FormatUint(uint64(ev.Seq()), 10), transcript.Start, false, true
			}},
		{Kind: "tool", Types: []string{"tool/call", "tool/result"}, View: none, Fold: state, Match: byField("tool/call", "tool/result", "call_id")},
		{Kind: "approval", Types: []string{"approval/asked", "approval/decided"}, View: none, Fold: state, Match: byField("approval/asked", "approval/decided", "call")},
	}
}

// replayed is the recording's transcript service and its log's head.
type replayed struct {
	svc  *transcript.Service
	head event.Seq
}

// rows folds the recording up to before (exclusive) and returns its nodes.
func (r replayed) rows(t *testing.T, before event.Seq) []transcript.Row {
	t.Helper()
	rows, err := r.svc.Rows(context.Background(), replaySession, before)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// replay drives the recording and returns its transcript, not yet folded.
func replay(t *testing.T) replayed {
	t.Helper()
	bg := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	must(0, must(root.Use(scope.Component, cordis.None{})).Wait())
	var tab scope.Table
	must(0, must(root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	})).Wait())

	st := memstore.New()
	sessions := session.NewService(root, st, session.Config{Clock: func() int64 { return 1_700_000_000_000 }})
	reg := human.New()
	t.Cleanup(reg.Close)
	ans := answerer.Register(t, root, reg, replayChannel, answerer.AllowOnce())
	must(reg.Bind(root, replayRef, human.Binding{Channel: replayChannel}))
	grants := approval.NewGrants()
	for _, h := range must(grants.Bind(root, sessions)) {
		t.Cleanup(h.Dispose)
	}
	svc := core.NewWith(root, tab, core.Config{Approval: approval.New(approval.Config{Registry: reg, Grants: grants})})
	must(svc.Register(root, tools.Define(tools.Spec[replayIn, string]{
		Name: replayTool, Description: "Reads a file.",
		Run: func(_ context.Context, in replayIn, _ tools.Run) (string, error) { return "read " + in.Text, nil },
	})))
	must(svc.Decide(root, "chat.ask", func(_ context.Context, c tools.Call) tools.Decision {
		if c.ID() == "call-1" {
			return tools.Ask("reading needs a person", "")
		}
		return tools.Allow()
	}))

	sess := must(sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: replaySession}}))
	t.Cleanup(func() { _ = sess.Close(bg) })
	rt := llm.New()
	fakemodel.Register(t, rt, replayRoute, fakemodel.NewTransport(t,
		fakemodel.Calls(fakemodel.Tool("call-1", replayTool, `{"text":"a.go"}`)),
		fakemodel.Reply("a.go is read."),
		fakemodel.Calls(fakemodel.Text("Reading both files."),
			fakemodel.Tool("call-2", replayTool, `{"text":"b.go"}`),
			fakemodel.Tool("call-3", replayTool, `{"text":"c.go"}`)),
		fakemodel.Reply("Both are read."),
	))
	inbox := must(agent.OpenInbox(bg, sess))
	mod := must(agent.OpenModel(bg, sess, agent.ModelOptions{Initial: agent.ModelSelection{Route: replayRoute}}))
	drv := must(driver.Start(driver.Options{
		Context: root, Agent: replayAgent{}, Session: sess, Inbox: inbox, Model: mod, Models: rt, Tools: svc, Prompt: replayPrompt{},
	}))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(bg, 10*time.Second)
		defer cancel()
		if err := drv.Close(ctx); err != nil {
			t.Errorf("close the driver: %v", err)
		}
	})
	for _, text := range []string{"read a.go", "read b.go and c.go"} {
		must(inbox.Send(bg, agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: text}))
		ctx, cancel := context.WithTimeout(bg, 10*time.Second)
		err := drv.WaitIdle(ctx)
		cancel()
		if err != nil {
			t.Fatalf("wait idle: %v", err)
		}
	}
	if asked := ans.Asked(); len(asked) != 1 || asked[0].Kind != human.KindApproval {
		t.Fatalf("the answerer was asked %+v, want one approval", asked)
	}

	q := query.New(st)
	ts := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return q, true }})
	for _, d := range standIns() {
		must(ts.Define(d))
	}
	return replayed{svc: ts, head: must(q.Head(bg, replaySession))}
}

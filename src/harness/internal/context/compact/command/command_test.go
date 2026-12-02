package command_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/basic"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	hcmd "github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// idleAgent is the target agent: its loop is idle once WaitIdle returns.
type idleAgent struct {
	agent.Agent
	ref    agent.Ref
	waited *int
}

func (a idleAgent) Ref() agent.Ref                 { return a.ref }
func (a idleAgent) WaitIdle(context.Context) error { *a.waited++; return nil }
func (a idleAgent) CurrentModel(context.Context) (agent.ModelSelection, agent.SelectionSource, error) {
	return agent.ModelSelection{Route: "r/manual"}, agent.SourceDefault, nil
}

type summariser struct{ calls int }

func (s *summariser) Summarize(context.Context, string, session.Request) (basic.Reply, error) {
	s.calls++
	return basic.Reply{Text: "The user and the assistant exchanged two long messages."}, nil
}

func runes(m vocab.Message) int {
	n := 0
	for _, b := range m.Blocks() {
		if b.Text != nil {
			n += utf8.RuneCountInString(b.Text.Text)
		}
	}
	return n
}

// DH-T-CONTEXT-18 (25.5, C105): /compact runs through the shared HUMAN-6
// command path. It waits for the agent to be idle and compacts a surface
// under the threshold once; command/run and command/done bracket the
// compaction and the output names its id. Arguments and a surface with nothing
// left to reduce fail with the command's closed codes.
//
//dsh:test DH-T-CONTEXT-18
func TestCompactCommandRunsThroughTheRegistry(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := hcmd.NewRegistry(scope.NewTable(root))
	sess := must(session.NewService(root, memstore.New(), session.Config{}).Create(bg, nil, session.CreateOptions{}))
	t.Cleanup(func() { _ = sess.Close(bg) })
	msg := func(role vocab.Role, text string) vocab.Message {
		return must(vocab.NewMessage(role, vocab.TextBlock(text)))
	}
	must(sess.AppendGroup(bg, []event.Draft{
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(vocab.RoleUser, strings.Repeat("p", 3000))})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: msg(vocab.RoleAssistant, strings.Repeat("a", 3000))})),
	}))

	model := &summariser{}
	eng := must(basic.New(basic.Options{
		Config:      compact.Default(),
		Sessions:    func(agent.Ref) (session.Session, error) { return sess, nil },
		Window:      func(agent.ModelSelection) (int, int, error) { return 8000, 0, nil },
		Model:       model,
		Count:       runes,
		CountHeader: func(surface.RequestHeader) int { return 0 },
	}))
	waited := 0
	ref := agent.Ref{Session: sess.ID(), Incarnation: 1}
	cmd := must(command.New(command.Options{Engine: eng, Resolve: func(r agent.Ref) (agent.Agent, error) {
		return idleAgent{ref: r, waited: &waited}, nil
	}}))
	must(reg.Register(root, cmd))
	target := hcmd.Target{Agent: ref, Log: sess}
	by := human.Actor{Channel: "cli", Name: "alice"}

	res := must(reg.Execute(bg, target, by, "/compact"))
	if res.Outcome != hcmd.OutcomeOK || !strings.HasPrefix(res.Output, "compaction-") || model.calls != 1 || waited != 1 {
		t.Fatalf("/compact = %+v after %d summaries and %d idle waits; want one of each", res, model.calls, waited)
	}
	var types []string
	for _, ev := range must(sess.Read(bg, 0, 0)) {
		types = append(types, ev.Type())
	}
	want := []string{"user/message", "assistant/message", hcmd.RunType.Name(),
		compact.StartType.Name(), compact.RequestType.Name(), compact.AttemptType.Name(),
		compact.SummaryType.Name(), "user/message", compact.EndType.Name(), hcmd.DoneType.Name()}
	if !slices.Equal(types, want) {
		t.Fatalf("log %v, want %v", types, want)
	}

	res = must(reg.Execute(bg, target, by, "/compact keep=2"))
	if res.Outcome != hcmd.OutcomeFailed || !strings.Contains(res.Detail, string(command.CodeArguments)) {
		t.Fatalf("/compact keep=2 = %+v, want %s", res, command.CodeArguments)
	}
	res = must(reg.Execute(bg, target, by, "/compact"))
	if res.Outcome != hcmd.OutcomeFailed || !strings.Contains(res.Detail, string(command.CodeNothing)) || model.calls != 1 {
		t.Fatalf("/compact on a compacted surface = %+v, want %s and no summary", res, command.CodeNothing)
	}
}

// unflushed is a session whose flushes fail once a group was appended.
type unflushed struct {
	session.Session
	grouped bool
}

func (s *unflushed) AppendGroup(ctx context.Context, ds []event.Draft) ([]event.Receipt, error) {
	s.grouped = true
	return s.Session.AppendGroup(ctx, ds)
}

func (s *unflushed) Flush(ctx context.Context) (session.Offset, error) {
	if s.grouped {
		return s.Session.Durable(), errFsync
	}
	return s.Session.Flush(ctx)
}

var errFsync = errors.New("fsync: disk full")

// A /compact whose closing flush fails reports compact/persistence through
// the registry, keeping the flush's own error; the compaction stays stored.
func TestCompactCommandReportsAFailedFlush(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := hcmd.NewRegistry(scope.NewTable(root))
	inner := must(session.NewService(root, memstore.New(), session.Config{}).Create(bg, nil, session.CreateOptions{}))
	t.Cleanup(func() { _ = inner.Close(bg) })
	msg := func(role vocab.Role, text string) vocab.Message {
		return must(vocab.NewMessage(role, vocab.TextBlock(text)))
	}
	must(inner.AppendGroup(bg, []event.Draft{
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(vocab.RoleUser, strings.Repeat("p", 3000))})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: msg(vocab.RoleAssistant, strings.Repeat("a", 3000))})),
	}))
	sess := &unflushed{Session: inner}
	eng := must(basic.New(basic.Options{
		Config:      compact.Default(),
		Sessions:    func(agent.Ref) (session.Session, error) { return sess, nil },
		Window:      func(agent.ModelSelection) (int, int, error) { return 8000, 0, nil },
		Model:       &summariser{},
		Count:       runes,
		CountHeader: func(surface.RequestHeader) int { return 0 },
	}))
	waited := 0
	cmd := must(command.New(command.Options{Engine: eng, Resolve: func(r agent.Ref) (agent.Agent, error) {
		return idleAgent{ref: r, waited: &waited}, nil
	}}))
	must(reg.Register(root, cmd))
	target := hcmd.Target{Agent: agent.Ref{Session: inner.ID(), Incarnation: 1}, Log: inner}

	res := must(reg.Execute(bg, target, human.Actor{Channel: "cli", Name: "alice"}, "/compact"))
	if res.Outcome != hcmd.OutcomeFailed || !strings.Contains(res.Detail, string(compact.CodePersistence)) || !strings.Contains(res.Detail, errFsync.Error()) {
		t.Fatalf("/compact with a failed flush = %+v, want %s naming the flush error", res, compact.CodePersistence)
	}
	ends := 0
	for _, ev := range must(inner.Read(bg, 0, 0)) {
		if ev.Type() == compact.EndType.Name() {
			ends++
		}
	}
	if ends != 1 {
		t.Fatalf("%d compaction/end, want the one stored", ends)
	}
}

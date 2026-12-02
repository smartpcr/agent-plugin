package driver_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// frameLog collects every agent.StreamFrame sent through root.
type frameLog struct {
	mu     sync.Mutex
	frames []agent.StreamFrame
}

func observeFrames(t *testing.T, root *cordis.Context) *frameLog {
	t.Helper()
	l := &frameLog{}
	must(agent.Streamed.On(root, func(_ *cordis.Context, f agent.StreamFrame) error {
		l.mu.Lock()
		l.frames = append(l.frames, f)
		l.mu.Unlock()
		return nil
	}))
	return l
}

func (l *frameLog) all() []agent.StreamFrame {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]agent.StreamFrame(nil), l.frames...)
}

// scriptedModels serves route from the chunk-level scripted adapter instead of
// the rig's HTTP transport, still through the rig's request recorder.
func scriptedModels(t *testing.T, scripts ...fakemodel.Script) func(*driver.Options) {
	rt := llm.New()
	fakemodel.RegisterScripted(t, rt, route, fakemodel.NewScripted(t, scripts...))
	return func(o *driver.Options) { o.Models.(*recorder).Models = rt }
}

// deltas is a one-block text stream of parts; done ends it with a stop, else
// it is the prefix of a stream that then fails.
func deltas(done bool, parts ...string) []vocab.Chunk {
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

func messageText(m vocab.Message) string {
	var b strings.Builder
	for _, bl := range m.Blocks() {
		if bl.Kind == vocab.KindText && bl.Text != nil {
			b.WriteString(bl.Text.Text)
		}
	}
	return b.String()
}

// C65, scenario "Frames arrive in order per attempt": a retried attempt and its
// retry, three deltas each, give Start, Chunk x3, End for each attempt with Seq
// 0..4 in each, and the settled message is the retry's chunks joined.
func TestStreamFramesArriveInOrderPerAttempt(t *testing.T) {
	root, svc := setup(t)
	must(svc.Register(root, tool("echo")))
	frames := observeFrames(t, root)
	retrying(t, root, backoff)
	clk := clock.NewManual(time.Unix(1_700_000_000, 0))
	server := must(vocab.NewFailure(vocab.CodeServer, "overloaded"))
	r := newRig(t, rigOptions{root: root, svc: svc, clock: clk, options: scriptedModels(t,
		fakemodel.Fails(server, deltas(false, "one ", "two ", "three")...),
		fakemodel.Chunks(deltas(true, "uno ", "dos ", "tres")...),
	)})
	r.send(agent.ListNextTurn, "go")
	waitBackoff(t, clk)
	r.idle()

	got := frames.all()
	if len(got) != 10 {
		t.Fatalf("%d frames, want 10: %+v", len(got), got)
	}
	chunks := map[int][]string{}
	for i, f := range got {
		attempt, seq := i/5+1, i%5
		want := agent.FrameChunk
		switch seq {
		case 0:
			want = agent.FrameStart
		case 4:
			want = agent.FrameEnd
		}
		if f.Attempt != attempt || f.Seq != seq || f.Kind != want || f.Turn != 1 || f.Step != 1 || f.Session != r.sess.ID() {
			t.Fatalf("frame %d is %+v, want attempt %d seq %d %s of turn 1 step 1 in %s", i, f, attempt, seq, want, r.sess.ID())
		}
		if f.Kind == agent.FrameChunk {
			chunks[f.Attempt] = append(chunks[f.Attempt], f.Text)
		} else if f.Text != "" || f.Reasoning != "" {
			t.Fatalf("frame %d (%s) carries text %+v", i, f.Kind, f)
		}
	}
	if a := strings.Join(chunks[1], ""); a != "one two three" {
		t.Fatalf("attempt 1 chunks %q", a)
	}
	msgs := ofType(r.events(), "assistant/message")
	if len(msgs) != 1 {
		t.Fatalf("%d assistant/message, want 1", len(msgs))
	}
	settled := messageText(decode[event.AssistantMessagePayload](t, msgs[0]).Message)
	if want := strings.Join(chunks[2], ""); settled != want || want != "uno dos tres" {
		t.Fatalf("settled text %q, want attempt 2's chunks joined %q", settled, want)
	}
	checkClosed(t, r.sess)
}

// C65: a reasoning delta is its own Chunk carrying Reasoning (Text empty), in
// stream order with the text deltas around it.
func TestStreamFramesCarryReasoningApart(t *testing.T) {
	root, svc := setup(t)
	must(svc.Register(root, tool("echo")))
	frames := observeFrames(t, root)
	r := newRig(t, rigOptions{root: root, svc: svc, options: scriptedModels(t,
		fakemodel.Chunks(
			vocab.BlockStart{Index: 0, Kind: vocab.KindReasoning},
			vocab.ReasoningDelta{Index: 0, Text: "think "},
			vocab.ReasoningDelta{Index: 0, Text: "hard"},
			vocab.BlockEnd{Index: 0, Block: vocab.Block{Kind: vocab.KindReasoning, Reasoning: &vocab.Reasoning{Text: "think hard"}}},
			vocab.BlockStart{Index: 1, Kind: vocab.KindText},
			vocab.TextDelta{Index: 1, Text: "answer"},
			vocab.BlockEnd{Index: 1, Block: vocab.TextBlock("answer")},
			vocab.UsageChunk{Usage: vocab.Usage{Input: 1, Output: 1}},
			vocab.Finish{Reason: vocab.FinishStop},
		),
	)})
	r.send(agent.ListNextTurn, "go")
	r.idle()

	type frame struct {
		kind            agent.FrameKind
		seq             int
		text, reasoning string
	}
	want := []frame{
		{agent.FrameStart, 0, "", ""},
		{agent.FrameChunk, 1, "", "think "},
		{agent.FrameChunk, 2, "", "hard"},
		{agent.FrameChunk, 3, "answer", ""},
		{agent.FrameEnd, 4, "", ""},
	}
	got := frames.all()
	if len(got) != len(want) {
		t.Fatalf("%d frames, want %d: %+v", len(got), len(want), got)
	}
	for i, f := range got {
		if g := (frame{f.Kind, f.Seq, f.Text, f.Reasoning}); g != want[i] || f.Attempt != 1 {
			t.Fatalf("frame %d is %+v, want %+v of attempt 1", i, f, want[i])
		}
	}
	checkClosed(t, r.sess)
}

// C65: a tool-call delta is a Chunk once its call's id is known, carrying the
// id and name the block's first delta gave and only the argument text it adds,
// for the preparing row (ui-conversation.md sec. 6.2).
func TestStreamFramesCarryToolCallDeltas(t *testing.T) {
	root, svc := setup(t)
	must(svc.Register(root, tool("echo")))
	frames := observeFrames(t, root)
	bad := must(vocab.NewFailure(vocab.CodeInvalidRequest, "stop here"))
	r := newRig(t, rigOptions{root: root, svc: svc, options: scriptedModels(t,
		fakemodel.Fails(bad,
			vocab.BlockStart{Index: 0, Kind: vocab.KindToolUse},
			vocab.ToolCallDelta{Index: 0, ArgsDelta: `{"x`},
			vocab.ToolCallDelta{Index: 0, ID: "c1", Name: "echo", ArgsDelta: `":"a`},
			vocab.ToolCallDelta{Index: 0, ArgsDelta: `b"}`},
		),
	)})
	r.send(agent.ListNextTurn, "go")
	r.idle()

	var calls []string
	for _, f := range frames.all() {
		if f.Call != "" {
			if f.Kind != agent.FrameChunk || f.Tool != "echo" || f.Text != "" || f.Reasoning != "" {
				t.Fatalf("tool-call frame %+v, want a chunk of call c1 to echo", f)
			}
			calls = append(calls, f.Call+":"+f.Args)
		}
	}
	if got := strings.Join(calls, "|"); got != `c1:":"a|c1:b"}` {
		t.Fatalf("tool-call frames %q, want the deltas after the id arrived", got)
	}
}

// C65, scenario "Frames are never journaled": on the SQLite store of a temp
// home with an observer attached, the settled turn's log holds no stream-frame
// record and the assistant message once.
func TestStreamFramesAreNeverJournaled(t *testing.T) {
	st := must(sqlite.OpenHome(bg, temphome.New(t)))
	t.Cleanup(func() { _ = st.Close(bg) })
	root, svc := setup(t)
	must(svc.Register(root, tool("echo")))
	frames := observeFrames(t, root)
	r := newRig(t, rigOptions{root: root, svc: svc, store: st, options: scriptedModels(t,
		fakemodel.Chunks(deltas(true, "alpha|", "bravo|", "charlie|")...),
	)})
	r.send(agent.ListNextTurn, "go")
	r.idle()
	if n := len(frames.all()); n != 5 {
		t.Fatalf("the observer saw %d frames, want 5", n)
	}

	rd := must(st.OpenRead(bg, string(r.sess.ID())))
	defer func() { _ = rd.Close(bg) }()
	recs := must(rd.Read(bg, 0, 0, store.ReadOptions{WithAux: true}))
	messages, carrying := 0, 0
	for _, rec := range recs {
		if strings.Contains(rec.Type, "stream") || strings.Contains(rec.Type, "frame") {
			t.Fatalf("record %d is a stream frame: %s %s", rec.Seq, rec.Type, rec.Payload)
		}
		if rec.Type == "assistant/message" {
			messages++
		}
		if strings.Contains(rec.Payload+rec.Cold, "bravo|") {
			carrying++
		}
	}
	if messages != 1 {
		t.Fatalf("%d assistant/message records, want 1", messages)
	}
	if carrying != 1 {
		t.Fatalf("%d records carry the streamed text, want only the assistant message", carrying)
	}
	checkClosed(t, r.sess)
}

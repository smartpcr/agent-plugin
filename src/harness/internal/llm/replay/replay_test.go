package replay_test

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/replay"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// request is the next request of a one-message session on route.
func request(t *testing.T, route vocab.RouteID) session.Request {
	t.Helper()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	h := must(session.NewService(root, memstore.New(), session.Config{}).Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
	t.Cleanup(func() { _ = h.Close(bg) })
	user := must(vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("hello")))
	must(h.AppendGroup(bg, []event.Draft{
		must(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		must(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: route})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})),
	}))
	return must(h.NextRequest())
}

// reason is err's innermost herr reason.
func reason(err error) herr.Reason {
	r, _ := herr.ReasonOf(err)
	return r
}

// line is an export event line of type typ whose data is payload.
func line(typ string, payload any) string {
	return string(must(json.Marshal(map[string]any{"type": typ, "data": string(must(json.Marshal(payload)))})))
}

func text(id, s string) vocab.Message {
	return must(vocab.RestoreMessage(id, vocab.RoleAssistant, nil, vocab.TextBlock(s)))
}

// script is an export of the turns: a text reply answering digest, a tool call,
// and a failed attempt.
func script(digest string) string {
	tool := must(vocab.RestoreMessage("m2", vocab.RoleAssistant, nil, vocab.ToolUseBlock("c1", "write", json.RawMessage(`{}`))))
	failure := must(vocab.NewFailure(vocab.CodeInvalidRequest, "refused"))
	return strings.Join([]string{
		`{"dsh_export":1}`,
		line("user/message", map[string]any{}),
		line("assistant/message", map[string]any{"message": text("m1", "hi"), "request_digest": digest, "usage": vocab.Usage{Input: 3, Output: 1}}),
		line("assistant/message", map[string]any{"message": tool, "request_digest": "<digest:2>"}),
		line("assistant/attempt", map[string]any{"failure": failure, "request_digest": "<digest:3>"}),
	}, "\n") + "\n"
}

func TestLoadReadsTheScript(t *testing.T) {
	turns := must(replay.Load(strings.NewReader(script("sha256:x"))))
	if len(turns) != 3 || turns[0].Digest != "sha256:x" || turns[0].Message.Blocks()[0].Text.Text != "hi" || turns[0].Usage.Input != 3 ||
		turns[1].Message.Blocks()[0].ToolUse == nil || turns[2].Failure == nil {
		t.Fatalf("turns = %+v", turns)
	}
	for name, tc := range map[string]struct{ in, err string }{
		"empty":     {"", "the log is empty"},
		"header":    {`{"type":"x"}`, "not an export header"},
		"bad line":  {"{\"dsh_export\":1}\nnot json", "line 2"},
		"bad data":  {"{\"dsh_export\":1}\n" + `{"type":"assistant/message","data":"nope"}`, "line 2: assistant/message"},
		"no result": {"{\"dsh_export\":1}\n" + line("assistant/attempt", map[string]any{}), "neither a message nor a failure"},
	} {
		if _, err := replay.Load(strings.NewReader(tc.in)); err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: want %q, got %v", name, tc.err, err)
		}
	}
}

// A tree binds each child by the order the root's ledger first starts it, not
// by its name, which repeats (two "rev") or is the child's fresh id; a forked
// child's inherited events (its creator's replies) are not its script; a
// started child without an export fails.
func TestLoadScenarioBindsChildrenByStartOrder(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, lines ...string) {
		p := filepath.Join(dir, name)
		must(0, os.MkdirAll(filepath.Dir(p), 0o700))
		must(0, os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600))
	}
	reply := func(id, s string) string {
		return line("assistant/message", map[string]any{"message": text(id, s), "request_digest": "<digest:1>"})
	}
	started := func(child, name string) string {
		return line("subagent/started", map[string]any{"child": child, "name": name})
	}
	write(replay.SessionFile, `{"dsh_export":1,"inherited":0}`,
		started("<session:2>", "rev"), reply("m1", "lead"), started("<session:2>", "rev"),
		started("<session:3>", "rev"), started("<session:4>", "<session:4>"))
	write(filepath.Join(replay.ChildrenDir, "child-1.jsonl"), `{"dsh_export":1,"inherited":2}`,
		line("user/message", map[string]any{}), reply("m1", "lead"), reply("c1", "first"))
	write(filepath.Join(replay.ChildrenDir, "child-2.jsonl"), `{"dsh_export":1,"inherited":0}`, reply("c2", "second"))
	if _, err := replay.LoadScenario(dir); err == nil || !strings.Contains(err.Error(), "child child-3") {
		t.Fatalf("a started child with no export: %v", err)
	}
	write(filepath.Join(replay.ChildrenDir, "child-3.jsonl"), `{"dsh_export":1}`, reply("c3", "third"))
	s := must(replay.LoadScenario(dir))
	got := map[string]string{}
	for key, turns := range s.Children {
		for _, tn := range turns {
			got[key] += tn.Message.Blocks()[0].Text.Text
		}
	}
	if len(s.Root) != 1 || len(got) != 3 || got["child-1"] != "first" || got["child-2"] != "second" || got["child-3"] != "third" {
		t.Fatalf("root %d turns, children %v", len(s.Root), got)
	}
}

// A forked root starts an empty tree: the children its source started (its
// inherited subagent/started records) do not count, so its first new child is
// child-1, the key LoadScenario gives that child's export.
func TestSessionLineageSkipsAForkedRootsInheritedChildren(t *testing.T) {
	owner := cordis.New()
	t.Cleanup(owner.Dispose)
	svc := session.NewService(owner, memstore.New(), session.Config{})
	started := func(h session.Handle, child session.ID) {
		must(h.AppendGroup(bg, []event.Draft{must(subagent.StartedType.Draft(subagent.Started{
			Run: "r-" + string(child), Child: child, Name: "rev", Provider: subagent.ProviderLocal, Kind: subagent.KindSpawn, Depth: 1}))}))
	}
	child := func(id, creator session.ID) {
		h := must(svc.Create(bg, owner, session.CreateOptions{Header: session.Header{ID: string(id), Origin: "subagent", Creator: string(creator)}}))
		t.Cleanup(func() { _ = h.Close(bg) })
	}
	src := must(svc.Create(bg, owner, session.CreateOptions{Header: session.Header{ID: "src"}}))
	started(src, "old")
	child("old", "src")
	through := must(src.Read(bg, 0, 0))
	_ = src.Close(bg)
	fork, _ := must2(svc.Fork(bg, owner, session.ForkOptions{Source: "src", Through: through[len(through)-1].Seq(), Header: session.Header{ID: "forked"}}))
	t.Cleanup(func() { _ = fork.Close(bg) })
	started(fork, "new1")
	child("new1", "forked")
	started(fork, "new2")
	child("new2", "forked")

	lineage := replay.SessionLineage(svc)
	for id, want := range map[string]string{"old": "child-1", "new1": "child-1", "new2": "child-2"} {
		if got, err := lineage(bg, id); err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", id, got, err, want)
		}
	}
}

func must2[A, B any](a A, b B, err error) (A, B) {
	if err != nil {
		panic(err)
	}
	return a, b
}

func collect(seq iter.Seq2[vocab.Chunk, error]) (chunks []vocab.Chunk) {
	for c, err := range seq {
		if err != nil {
			panic(err)
		}
		chunks = append(chunks, c)
	}
	return chunks
}

func TestTurnStreamOpensFillsAndClosesEachBlock(t *testing.T) {
	turns := must(replay.Load(strings.NewReader(script("sha256:x"))))
	got := collect(turns[0].Stream())
	if len(got) != 5 || got[1].(vocab.TextDelta).Text != "hi" || got[3].(vocab.UsageChunk).Usage.Output != 1 || got[4].(vocab.Finish).Reason != vocab.FinishStop {
		t.Errorf("text turn: %#v", got)
	}
	got = collect(turns[1].Stream())
	if len(got) != 3 || got[2].(vocab.Finish).Reason != vocab.FinishToolCalls {
		t.Errorf("tool turn: %#v", got)
	}
	got = collect(turns[2].Stream())
	if f := got[len(got)-1].(vocab.Finish); len(got) != 1 || f.Reason != vocab.FinishError || f.Failure == nil {
		t.Errorf("failed turn: %#v", got)
	}
	// A consumer that stops early stops the stream.
	for _, turn := range turns {
		for range turn.Stream() {
			break
		}
	}
}

// TestPacedStreamSplitsEachBlockOverTime: a paced text block arrives as the
// asked number of pieces, one every interval, which together are the block's
// text; a context ending mid-stream ends it with the context's error.
func TestPacedStreamSplitsEachBlockOverTime(t *testing.T) {
	text := strings.Repeat("delta of the paced reply. ", 12)
	m := must(vocab.RestoreMessage("m1", vocab.RoleAssistant, nil, vocab.TextBlock(text)))
	turn := replay.Turn{Message: &m}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var pieces []string
		for c, err := range turn.Paced(bg, 12, 16*time.Millisecond) {
			if err != nil {
				t.Fatal(err)
			}
			if d, ok := c.(vocab.TextDelta); ok {
				pieces = append(pieces, d.Text)
			}
		}
		if len(pieces) != 12 || strings.Join(pieces, "") != text || pieces[0] != "delta of the paced reply. " {
			t.Errorf("pieces %q", pieces)
		}
		if took := time.Since(start); took != 12*16*time.Millisecond {
			t.Errorf("the paced block took %v, want 12 x 16ms", took)
		}

		ctx, cancel := context.WithCancel(bg)
		defer cancel()
		var got []vocab.Chunk
		var stop error
		for c, err := range turn.Paced(ctx, 12, 16*time.Millisecond) {
			if err != nil {
				stop = err
				break
			}
			if got = append(got, c); len(got) == 3 {
				cancel()
			}
		}
		if len(got) != 3 || !errors.Is(stop, context.Canceled) {
			t.Errorf("after the cancel: %d chunks, %v", len(got), stop)
		}
	})
}

func listen(p *replay.Player, req session.Request) (llm.StreamDecision, error) {
	return p.Listen(nil, llm.StreamRequest{Route: "replay", Request: req}, nil)
}

func TestPlayerServesInOrderAndChecksRealDigests(t *testing.T) {
	req := request(t, "replay")
	dir := t.TempDir()
	turns := must(replay.Load(strings.NewReader(script(req.Digest()))))
	p := replay.NewPlayer(turns, replay.ModeReplay, dir)
	for i := range 3 {
		d, err := listen(p, req)
		if s, ok := d.(llm.Serve); err != nil || !ok || s.ServedBy != replay.ServedBy {
			t.Fatalf("attempt %d: %#v, %v", i, d, err)
		}
	}
	if _, err := listen(p, req); reason(err) != replay.Unscripted {
		t.Errorf("a fourth attempt: %v, want %s", err, replay.Unscripted)
	}
	if err := p.Unconsumed(); err != nil {
		t.Error(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "002.json"))
	if err != nil || string(b) != req.Canonical()+"\n" {
		t.Errorf("request 002: %q, %v", b, err)
	}

	mismatch := replay.NewPlayer(must(replay.Load(strings.NewReader(script("sha256:other")))), replay.ModeReplay, "")
	if _, err := listen(mismatch, req); reason(err) != replay.RequestMismatch {
		t.Errorf("a different request: %v, want %s", err, replay.RequestMismatch)
	}
	if err := mismatch.Unconsumed(); reason(err) != replay.Unconsumed {
		t.Errorf("unplayed turns: %v, want %s", err, replay.Unconsumed)
	}
	refresh := replay.NewPlayer(must(replay.Load(strings.NewReader(script("sha256:other")))), replay.ModeRefresh, "")
	if _, err := listen(refresh, req); err != nil {
		t.Errorf("refresh checks no digest: %v", err)
	}
	unwritable := replay.NewPlayer(turns, replay.ModeReplay, filepath.Join(dir, "none"))
	if _, err := listen(unwritable, req); err == nil || !strings.Contains(err.Error(), "writing request 0") {
		t.Errorf("an unwritable requests directory: %v", err)
	}
}

// mount provides an intercepting runtime and mounts llm.replay with cfg.
func mount(t *testing.T, cfg replay.Config) (*llm.Runtime, *cordis.Fiber, error) {
	t.Helper()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	rt := llm.New(llm.WithInterception(root))
	must(0, must(root.Apply("runtime", func(c *cordis.Context) error {
		_, err := llm.RuntimeKey.Provide(c, rt)
		return err
	})).Wait())
	fiber := must(root.Use(replay.Component, cfg))
	return rt, fiber, fiber.Wait()
}

func TestComponentServesTheStubRoute(t *testing.T) {
	dir := t.TempDir()
	req := request(t, "replay")
	if err := os.WriteFile(filepath.Join(dir, replay.SessionFile), []byte(script(req.Digest())), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, fiber, err := mount(t, replay.Config{Scenario: dir, Route: "replay"})
	if err != nil {
		t.Fatal(err)
	}
	var recs []llm.Attempt
	var reply strings.Builder
	for c := range must(rt.Prepare(bg, "replay", "replay", vocab.Controls{})).Stream(bg, req, llm.AttemptSinkFunc(func(a llm.Attempt) error { recs = append(recs, a); return nil })) {
		if d, ok := c.(vocab.TextDelta); ok {
			reply.WriteString(d.Text)
		}
	}
	if reply.String() != "hi" || len(recs) != 1 || recs[0].ServedBy != replay.ServedBy {
		t.Errorf("reply %q, records %+v", reply.String(), recs)
	}
	fiber.Dispose()
}

func TestComponentRefusesABadConfig(t *testing.T) {
	dir := t.TempDir()
	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, replay.SessionFile), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		cfg replay.Config
		err string
	}{
		"no scenario": {replay.Config{}, "names no scenario"},
		"mode":        {replay.Config{Scenario: dir, Mode: "record"}, "not supported"},
		"no session":  {replay.Config{Scenario: dir}, replay.SessionFile},
		"bad session": {replay.Config{Scenario: bad}, "line 1"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := mount(t, tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("want %q, got %v", tc.err, err)
			}
		})
	}
}

func TestStubRouteRefusesEveryAttempt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, replay.SessionFile), []byte(`{"dsh_export":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt, _, err := mount(t, replay.Config{Scenario: dir, Route: "replay", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	// The script is empty, so the replay fails the attempt before the stub; the
	// stub itself, reached directly, refuses.
	var failed bool
	for c := range must(rt.Prepare(bg, "replay", "m", vocab.Controls{})).Stream(bg, request(t, "replay"), llm.AttemptSinkFunc(func(llm.Attempt) error { return nil })) {
		if f, ok := c.(vocab.Finish); ok && f.Reason == vocab.FinishError {
			failed = true
		}
	}
	if !failed {
		t.Error("an unscripted attempt did not fail")
	}
}

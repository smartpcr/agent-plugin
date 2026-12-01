package transcript_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

var bg = context.Background()

// base is the fixtures' first event time, 2024-01-02T03:04:05Z.
const base = int64(1704164645000)

func stamp(t testing.TB, d event.Draft, err error, seq store.Seq) store.Record {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	r, err := d.Stamp(seq, base+int64(seq)*1000)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func msg(t testing.TB, role vocab.Role, blocks ...vocab.Block) vocab.Message {
	t.Helper()
	m, err := vocab.NewMessage(role, blocks...)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// draftText is the text of the assistant message still streaming when the
// transcript is written: a draft that is never committed.
const draftText = "half-written answer that is still streaming"

// fixture is session "s": a completed turn with a tool round trip and a quote,
// then an open turn whose assistant message is still a draft; its subagent
// s.child; and s.hidden, which the callers do not see. It returns the draft
// too, so a test can prove it is absent.
func fixture(t *testing.T) (*memstore.Store, event.Draft) {
	t.Helper()
	s := memstore.New()
	return s, seed(t, s)
}

// seeder is a store that takes fixture rows as they are: memstore, sqlite.
type seeder interface {
	Seed(ctx context.Context, h store.Header, recs []store.Record) error
}

// seed writes fixture's sessions into s, each created at base.
func seed(t *testing.T, s seeder) event.Draft {
	t.Helper()
	created := time.UnixMilli(base).UTC()
	// Fixed message ids: the store's export files carry them, so the archive
	// golden is stable.
	n := 0
	m := func(role vocab.Role, blocks ...vocab.Block) vocab.Message {
		t.Helper()
		n++
		msg, err := vocab.RestoreMessage(fmt.Sprintf("msg_%02d", n), role, nil, blocks...)
		if err != nil {
			t.Fatal(err)
		}
		return msg
	}
	var recs []store.Record
	add := func(d event.Draft, err error) {
		recs = append(recs, stamp(t, d, err, store.Seq(len(recs))))
	}
	args := json.RawMessage(`{"path":"notes.md"}`)
	add(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	add(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m(vocab.RoleUser,
		vocab.TextBlock(transcript.Quote("ship it on Friday")+"\nRead notes.md and summarise it."))}))
	add(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m(vocab.RoleAssistant,
		vocab.ToolUseBlock("c1", "read_file", args))}))
	add(event.ToolCall.Draft(event.ToolCallPayload{CallID: "c1", Name: "read_file", Arguments: string(args)}))
	add(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{CallID: "c1", Message: m(vocab.RoleTool,
		vocab.ToolResultBlock("c1", false, vocab.Part{Text: &vocab.Text{Text: "# Notes\n```\ncode\n```"}}))}))
	add(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m(vocab.RoleAssistant,
		vocab.TextBlock("The notes hold one code block."))}))
	add(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}}))
	add(event.TurnStartType.Draft(event.TurnStart{Turn: 2}))
	add(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m(vocab.RoleUser,
		vocab.TextBlock("And the second file?"))}))
	first := func(d event.Draft, err error) []store.Record { return []store.Record{stamp(t, d, err, 0)} }
	if err := s.Seed(bg, store.Header{ID: "s", CreatedAt: created}, recs); err != nil {
		t.Fatal(err)
	}
	if err := s.Seed(bg, store.Header{ID: "s.child", CreatedAt: created, Origin: "subagent", Creator: "s"}, first(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m(vocab.RoleUser, vocab.TextBlock("child task"))}))); err != nil {
		t.Fatal(err)
	}
	if err := s.Seed(bg, store.Header{ID: "s.hidden", CreatedAt: created}, first(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m(vocab.RoleUser, vocab.TextBlock("secret"))}))); err != nil {
		t.Fatal(err)
	}
	draft, err := event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m(vocab.RoleAssistant,
		vocab.TextBlock(draftText))})
	if err != nil {
		t.Fatal(err)
	}
	return draft
}

func readers(t *testing.T, s *memstore.Store, ids ...string) []store.Reader {
	t.Helper()
	var out []store.Reader
	for _, id := range ids {
		r, err := s.OpenRead(bg, id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close(bg) })
		out = append(out, r)
	}
	return out
}

// except sees every session but the named ones.
func except(hidden ...string) transcript.Visible {
	return func(_ context.Context, id string) (bool, error) {
		for _, h := range hidden {
			if h == id {
				return false, nil
			}
		}
		return true, nil
	}
}

func write(t *testing.T, s *memstore.Store, scope transcript.Scope) string {
	t.Helper()
	var buf bytes.Buffer
	err := transcript.WriteTranscript(bg, &buf, readers(t, s, "s", "s.child", "s.hidden"),
		transcript.TranscriptOptions{Scope: scope, Visible: except("s.hidden"), Cut: transcript.StatCut(s), Scratch: scratch})
	if err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestWriteTranscriptBothScopes(t *testing.T) {
	s, draft := fixture(t)
	logText, surfText := write(t, s, transcript.Log), write(t, s, transcript.Surface)
	golden.Assert(t, "transcript/transcript", "<!-- scope log -->\n"+logText+"<!-- scope surface -->\n"+surfText)

	if !strings.Contains(stamp(t, draft, nil, 9).Payload, draftText) {
		t.Fatal("the fixture's draft does not hold the draft text")
	}
	for name, text := range map[string]string{"log": logText, "surface": surfText} {
		if strings.Contains(text, draftText) {
			t.Errorf("%s transcript holds the uncommitted draft", name)
		}
		if strings.Contains(text, "secret") || strings.Contains(text, "s.hidden") {
			t.Errorf("%s transcript holds a session the caller does not see", name)
		}
		if !strings.Contains(text, "**Open turn 2** (from seq 7)") {
			t.Errorf("%s transcript does not mark the open turn", name)
		}
		if !strings.Contains(text, "Cut: 9 committed events (seq 0 to 8).") {
			t.Errorf("%s transcript does not state its cut", name)
		}
		if !strings.Contains(text, "# Session s.child") {
			t.Errorf("%s transcript leaves out the visible descendant", name)
		}
	}
	if strings.Contains(surfText, "Tool call `read_file`") || strings.Contains(surfText, "## Turn") {
		t.Error("surface transcript holds log-only events")
	}
	quotes := 0
	for _, seg := range transcript.RecognizeQuotes(logText) {
		if seg.Quote {
			quotes++
			if seg.Text != "ship it on Friday" {
				t.Errorf("quote = %q", seg.Text)
			}
		}
	}
	if quotes != 1 {
		t.Errorf("log transcript has %d quotes, want 1 (fenced tool output is never one)", quotes)
	}
}

func TestWriteTranscriptRefuses(t *testing.T) {
	s, _ := fixture(t)
	for name, o := range map[string]transcript.TranscriptOptions{
		"no visibility":  {Cut: transcript.StatCut(s)},
		"hidden session": {Visible: except("s"), Cut: transcript.StatCut(s)},
	} {
		var buf bytes.Buffer
		err := transcript.WriteTranscript(bg, &buf, readers(t, s, "s"), o)
		if !errors.Is(err, transcript.ErrHidden) || buf.Len() != 0 {
			t.Errorf("%s: err %v, %d bytes written; want ErrHidden and nothing", name, err, buf.Len())
		}
	}
	err := transcript.WriteTranscript(bg, &bytes.Buffer{}, readers(t, s, "s"),
		transcript.TranscriptOptions{Scope: "raw", Visible: except(), Cut: transcript.StatCut(s)})
	if err == nil {
		t.Error("an unknown scope was accepted")
	}
	err = transcript.WriteTranscript(bg, &bytes.Buffer{}, readers(t, s, "s"),
		transcript.TranscriptOptions{Scope: transcript.Surface, Visible: except(), Cut: transcript.StatCut(s)})
	if err == nil {
		t.Error("a surface transcript without a scratch database was accepted")
	}
}

// TestWriteTranscriptPages crosses the read page so the cut and the open turn
// are judged over several reads.
func TestWriteTranscriptPages(t *testing.T) {
	var recs []store.Record
	for i := 0; i < 600; i++ {
		role, typ := vocab.RoleUser, event.UserMessage
		d, err := typ.Draft(event.Append(), event.UserMessagePayload{Message: msg(t, role, vocab.TextBlock("m"))})
		if i == 300 {
			d, err = event.TurnStartType.Draft(event.TurnStart{Turn: 9})
		}
		recs = append(recs, stamp(t, d, err, store.Seq(i)))
	}
	s := memstore.New()
	if err := s.Seed(bg, store.Header{ID: "long"}, recs); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := transcript.WriteTranscript(bg, &buf, readers(t, s, "long"), transcript.TranscriptOptions{Visible: except(), Cut: transcript.StatCut(s)}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "Cut: 600 committed events (seq 0 to 599).") || !strings.Contains(out, "**Open turn 9** (from seq 300)") {
		t.Fatalf("transcript tail = %q", out[max(0, len(out)-200):])
	}
	if n := strings.Count(out, "### user"); n != 599 {
		t.Fatalf("%d user messages, want 599", n)
	}
}

// growing is a reader of a session that a writer keeps appending to: before
// every read it commits another page of events holding "late".
type growing struct {
	store.Reader
	t     *testing.T
	w     store.Writer
	reads int
}

func (g *growing) Read(ctx context.Context, from store.Seq, limit int, o store.ReadOptions) ([]store.Record, error) {
	g.reads++
	next := g.next(ctx)
	var recs []store.Record
	for i := 0; i < 256; i++ {
		d, derr := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(g.t, vocab.RoleUser, vocab.TextBlock("late"))})
		recs = append(recs, stamp(g.t, d, derr, next+store.Seq(i)))
	}
	err := g.w.Append(ctx, store.Batch{First: next, Records: recs})
	if err == nil {
		err = g.w.Flush(ctx)
	}
	if err != nil {
		return nil, err
	}
	return g.Reader.Read(ctx, from, limit, o)
}

func (g *growing) next(ctx context.Context) store.Seq {
	recs, err := g.Reader.Read(ctx, 0, 0, store.ReadOptions{})
	if err != nil {
		g.t.Fatal(err)
	}
	return store.Seq(len(recs))
}

// The cut is pinned before the first read: a session appended to between
// every page (forever, here) exports exactly its events at the start, states
// that cut, never shows what came later, and ends. Without a cut source the
// export is refused; a session cut short during the export is ErrMoved.
func TestWriteTranscriptPinsItsCut(t *testing.T) {
	var recs []store.Record
	for i := 0; i < 600; i++ {
		d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(t, vocab.RoleUser, vocab.TextBlock("early"))})
		recs = append(recs, stamp(t, d, err, store.Seq(i)))
	}
	s := memstore.New()
	if err := s.Seed(bg, store.Header{ID: "live"}, recs); err != nil {
		t.Fatal(err)
	}
	w, err := s.OpenWrite(bg, "live", store.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close(bg)
	g := &growing{Reader: readers(t, s, "live")[0], t: t, w: w}
	for _, scope := range []transcript.Scope{transcript.Log, transcript.Surface} {
		var buf bytes.Buffer
		ctx, cancel := context.WithTimeout(bg, 30*time.Second)
		cut := store.Seq(len(recs))
		if scope == transcript.Surface {
			cut = g.next(bg)
		}
		err := transcript.WriteTranscript(ctx, &buf, []store.Reader{g}, transcript.TranscriptOptions{Scope: scope, Visible: except(), Cut: transcript.StatCut(s), Scratch: scratch})
		cancel()
		if err != nil {
			t.Fatalf("%s: %v", scope, err)
		}
		out := buf.String()
		if n := strings.Count(out, "late"); n != int(cut)-len(recs) {
			t.Fatalf("%s: %d events appended before the cut shown, want %d; one appended during the export is in it", scope, n, int(cut)-len(recs))
		}
		if want := fmt.Sprintf("Cut: %d committed events (seq 0 to %d).", cut, cut-1); !strings.Contains(out, want) {
			t.Fatalf("%s: tail %q, want %q", scope, out[max(0, len(out)-120):], want)
		}
		if g.reads < 2 {
			t.Fatalf("%s: %d reads; the export did not cross a page", scope, g.reads)
		}
	}
	if err := transcript.WriteTranscript(bg, &bytes.Buffer{}, readers(t, s, "live"), transcript.TranscriptOptions{Visible: except()}); err == nil {
		t.Fatal("an export without a cut source was accepted")
	}
	short := func(context.Context, string) (store.Seq, error) { return 1 << 20, nil }
	err = transcript.WriteTranscript(bg, &bytes.Buffer{}, readers(t, s, "live"), transcript.TranscriptOptions{Visible: except(), Cut: short})
	if !errors.Is(err, transcript.ErrMoved) {
		t.Fatalf("a session ending below its cut: %v, want ErrMoved", err)
	}
}

package recall_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/recall"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// DH-D-CONTEXT-10 on a temp home's SQLite store: S1 is compacted twice and S2
// once. history_read in S1
// renders S1's replaced events in log order, a page at a time; asking for an
// event of S2 is recall/not-in-session; history_search finds only S1's.
//
//dsh:test DH-T-CONTEXT-24
func TestRecallReadsOnlyTheCallersReplacedEvents(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	st, err := sqlite.OpenHome(ctx, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	svc := session.NewService(root, st, session.Config{})
	live := map[session.ID]session.Handle{}
	for _, id := range []session.ID{"s1", "s2"} {
		h, err := svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: string(id)}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close(context.Background()) })
		live[id] = h
	}
	s1 := talk(t, live["s1"], "plan the release", "ship on monday", "check the canary", "canary is green")
	compactSpan(t, live["s1"], "s1-c1", s1[:2])
	s1 = append(s1, talk(t, live["s1"], "roll forward", "done")...)
	compactSpan(t, live["s1"], "s1-c2", s1[2:5])
	s2 := talk(t, live["s2"], "the secret word is walrus", "noted")
	compactSpan(t, live["s2"], "s2-c1", s2)

	rc, err := recall.New(func(_ context.Context, caller agent.Ref) (recall.Log, error) {
		h, ok := live[caller.Session]
		if !ok {
			return nil, fmt.Errorf("no session %s", caller.Session)
		}
		return h, nil
	}, recall.Config{PageSize: 3})
	if err != nil {
		t.Fatal(err)
	}
	if ds := rc.Declarations(); len(ds) != 2 || ds[0].Name() != recall.ReadName || ds[1].Name() != recall.SearchName {
		t.Fatalf("declarations: %v", ds)
	}
	in1 := tools.Run{Agent: agent.Ref{Session: "s1"}}

	page1, err := rc.Read(ctx, recall.ReadIn{Page: 1}, in1)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		fmt.Sprintf("[s1:%d] (s1-c1) user: plan the release", s1[0]),
		fmt.Sprintf("[s1:%d] (s1-c1) assistant: ship on monday", s1[1]),
		fmt.Sprintf("[s1:%d] (s1-c2) user: check the canary", s1[2]),
		"[page 1 of 2; 5 replaced events] ask for page 2 for more",
	}
	if got := strings.Split(strings.TrimSuffix(page1, "\n"), "\n"); !prefixes(got, want) {
		t.Fatalf("page 1:\n%s\nwant lines starting:\n%s", page1, strings.Join(want, "\n"))
	}
	page2, err := rc.Read(ctx, recall.ReadIn{Page: 2}, in1)
	if err != nil || !strings.Contains(page2, "canary is green") || !strings.Contains(page2, "roll forward") ||
		strings.Contains(page2, "done") || !strings.Contains(page2, "[page 2 of 2; 5 replaced events]") {
		t.Fatalf("page 2: %q, %v", page2, err)
	}
	if got, err := rc.Read(ctx, recall.ReadIn{Event: fmt.Sprintf("s1:%d", s1[3])}, in1); err != nil || got != page2 {
		t.Fatalf("the page of s1:%d: %q, %v; want page 2", s1[3], got, err)
	}

	_, err = rc.Read(ctx, recall.ReadIn{Event: fmt.Sprintf("s2:%d", s2[0])}, in1)
	if reason(err) != recall.CodeNotInSession {
		t.Fatalf("an S2 event from S1: %v, want %s", err, recall.CodeNotInSession)
	}
	for in, code := range map[recall.ReadIn]herr.Reason{
		{Compaction: "s2-c1"}:                recall.CodeNotFound,
		{Event: fmt.Sprintf("s1:%d", s1[5])}: recall.CodeNotFound,
		{Page: 3}:                            recall.CodeNotFound,
		{Event: "s1"}:                        recall.CodeInvalidRef,
		{Page: -1}:                           recall.CodeInvalidRef,
	} {
		if _, err := rc.Read(ctx, in, in1); reason(err) != code {
			t.Errorf("%+v: %v, want %s", in, err, code)
		}
	}
	if got, err := rc.Read(ctx, recall.ReadIn{Compaction: "s1-c1"}, in1); err != nil || strings.Contains(got, "canary") || !strings.Contains(got, "[page 1 of 1; 2 replaced events]") {
		t.Fatalf("compaction s1-c1: %q, %v", got, err)
	}

	if got, err := rc.Search(ctx, recall.SearchIn{Query: "walrus"}, in1); err != nil || got != "(no matches)\n" {
		t.Fatalf("searching S1 for an S2 word: %q, %v", got, err)
	}
	got, err := rc.Search(ctx, recall.SearchIn{Query: "CANARY"}, in1)
	if err != nil || strings.Count(got, "[s1:") != 2 || !strings.Contains(got, "[page 1 of 1; 2 matches]") {
		t.Fatalf("searching S1: %q, %v", got, err)
	}
	if got, err := rc.Search(ctx, recall.SearchIn{Query: "walrus"}, tools.Run{Agent: agent.Ref{Session: "s2"}}); err != nil || !strings.Contains(got, "[s2:") {
		t.Fatalf("searching S2 from S2: %q, %v", got, err)
	}

	// Pages past the last, up to the largest int, are refused without
	// overflowing, by both tools.
	for _, page := range []int{3, math.MaxInt / 2, math.MaxInt} {
		if _, err := rc.Read(ctx, recall.ReadIn{Page: page}, in1); reason(err) != recall.CodeNotFound {
			t.Errorf("history_read page %d: %v, want %s", page, err, recall.CodeNotFound)
		}
		if _, err := rc.Search(ctx, recall.SearchIn{Query: "canary", Page: page}, in1); reason(err) != recall.CodeNotFound {
			t.Errorf("history_search page %d: %v, want %s", page, err, recall.CodeNotFound)
		}
	}

	// Search matches the whole event, not its rendering cut at MaxEventChars:
	// "release" lies past the fifth rune of "plan the release".
	short, err := recall.New(func(_ context.Context, caller agent.Ref) (recall.Log, error) { return live[caller.Session], nil }, recall.Config{MaxEventChars: 5})
	if err != nil {
		t.Fatal(err)
	}
	got, err = short.Search(ctx, recall.SearchIn{Query: "release"}, in1)
	if err != nil || strings.Count(got, "[s1:") != 1 || !strings.Contains(got, "user: plan  [cut]") {
		t.Fatalf("searching past the cut: %q, %v; want one cut match", got, err)
	}
}

func reason(err error) herr.Reason {
	r, _ := herr.ReasonOf(err)
	return r
}

func prefixes(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if !strings.HasPrefix(got[i], want[i]) {
			return false
		}
	}
	return true
}

// talk appends alternating user and assistant messages and returns their seqs.
func talk(t *testing.T, h session.Session, lines ...string) []event.Seq {
	t.Helper()
	var ds []event.Draft
	for i, s := range lines {
		role := vocab.RoleUser
		if i%2 == 1 {
			role = vocab.RoleAssistant
		}
		m, err := vocab.RestoreMessage(fmt.Sprintf("%s-%d-%d", h.ID(), h.Len(), i), role, nil, vocab.TextBlock(s))
		if err != nil {
			t.Fatal(err)
		}
		var d event.Draft
		if role == vocab.RoleUser {
			d, err = event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
		} else {
			d, err = event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})
		}
		if err != nil {
			t.Fatal(err)
		}
		ds = append(ds, d)
	}
	rs, err := h.AppendGroup(context.Background(), ds)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]event.Seq, len(rs))
	for i, r := range rs {
		out[i] = r.Seq
	}
	return out
}

// compactSpan appends a compaction's events as compact/basic does, replacing
// the surface nodes at seqs by one checkpoint, and returns the checkpoint's
// seq.
func compactSpan(t *testing.T, h session.Session, id string, seqs []event.Seq) event.Seq {
	t.Helper()
	ctx := context.Background()
	must := func(d event.Draft, err error) event.Draft {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if _, err := h.Append(ctx, must(compact.StartType.Draft(compact.Start{ID: id, Trigger: "manual"}))); err != nil {
		t.Fatal(err)
	}
	text := "summary " + id
	cp, err := vocab.RestoreMessage(id+"-checkpoint", vocab.RoleUser, &vocab.Source{Kind: compact.CheckpointKind, Producers: []string{"test"}, Data: []byte(fmt.Sprintf(`{"id":%q}`, id))},
		vocab.TextBlock(text+compact.Footer(id, len(seqs))))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := h.AppendGroup(ctx, []event.Draft{
		must(compact.SummaryType.Draft(compact.Summary{ID: id, Text: text, Shadowed: seqs, Route: "test"})),
		must(event.UserMessage.Draft(event.Replace(seqs[0], seqs[len(seqs)-1]), event.UserMessagePayload{Message: cp}, seqs...)),
		must(compact.EndType.Draft(compact.End{ID: id, Outcome: compact.OutcomeSummarized})),
	})
	if err != nil {
		t.Fatal(err)
	}
	return rs[1].Seq
}

// history_read renders replaced tool traffic: a user image, a tool call with
// its arguments and a tool result's text and image parts. A reader without a
// session reader, or with a negative bound, is refused.
//
//dsh:test DH-T-CONTEXT-24
func TestRecallRendersToolTrafficAndRefusesBadConfig(t *testing.T) {
	ctx := context.Background()
	if _, err := recall.New(nil, recall.Config{}); err == nil {
		t.Error("New without a session reader succeeded")
	}
	open := func(context.Context, agent.Ref) (recall.Log, error) { return nil, nil }
	for _, cfg := range []recall.Config{{PageSize: -1}, {MaxEventChars: -1}} {
		if _, err := recall.New(open, cfg); err == nil {
			t.Errorf("New(%+v) succeeded; want a negative bound refused", cfg)
		}
	}

	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	st, err := sqlite.OpenHome(ctx, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	h, err := session.NewService(root, st, session.Config{}).Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "s1"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	must := func(m vocab.Message, err error) vocab.Message {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	ds := []func() (event.Draft, error){
		func() (event.Draft, error) {
			return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: must(vocab.NewMessage(vocab.RoleUser,
				vocab.TextBlock("look"), vocab.ImageBlock("image/png", "att-1")))})
		},
		func() (event.Draft, error) {
			return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: must(vocab.NewMessage(vocab.RoleAssistant,
				vocab.ToolUseBlock("c1", "screenshot", json.RawMessage(`{"x":1}`))))})
		},
		func() (event.Draft, error) {
			return event.ToolResult.Draft(event.Append(), event.ToolResultPayload{CallID: "c1", Message: must(vocab.NewMessage(vocab.RoleTool,
				vocab.ToolResultBlock("c1", false, vocab.TextPart("captured"), vocab.ImagePart("image/png", "att-2"))))})
		},
	}
	var drafts []event.Draft
	for _, f := range ds {
		d, err := f()
		if err != nil {
			t.Fatal(err)
		}
		drafts = append(drafts, d)
	}
	rs, err := h.AppendGroup(ctx, drafts)
	if err != nil {
		t.Fatal(err)
	}
	seqs := []event.Seq{rs[0].Seq, rs[1].Seq, rs[2].Seq}
	compactSpan(t, h, "c1", seqs)

	rc, err := recall.New(func(context.Context, agent.Ref) (recall.Log, error) { return h, nil }, recall.Config{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := rc.Read(ctx, recall.ReadIn{}, tools.Run{Agent: agent.Ref{Session: "s1"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("[s1:%d] (c1) user: look\n[image att-1]", seqs[0]),
		fmt.Sprintf("[s1:%d] (c1) assistant: call screenshot {\"x\":1}", seqs[1]),
		fmt.Sprintf("[s1:%d] (c1) tool: captured\n[image att-2]", seqs[2]),
	} {
		if !strings.Contains(got, want) {
			t.Errorf("history_read:\n%s\nwant it to contain %q", got, want)
		}
	}
}

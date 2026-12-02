package imageoffload_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/imageoffload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
)

var bg = context.Background()

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func images(t *testing.T, sess session.Session) (refs, placeholders []string) {
	t.Helper()
	for _, n := range must(imageoffload.View(sess.History())) {
		for _, b := range n.Message.Blocks() {
			switch {
			case b.Image != nil:
				refs = append(refs, b.Image.Ref)
			case b.ToolResult != nil:
				for _, p := range b.ToolResult.Parts {
					if p.Image != nil {
						refs = append(refs, p.Image.Ref)
					}
					if p.Text != nil && strings.HasPrefix(p.Text.Text, "[image omitted") {
						placeholders = append(placeholders, p.Text.Text)
					}
				}
			case b.Text != nil && strings.HasPrefix(b.Text.Text, "[image omitted"):
				placeholders = append(placeholders, b.Text.Text)
			}
		}
	}
	return refs, placeholders
}

// DH-ADR-CONTEXT-6: a declared image budget offloads the oldest images before
// dispatch through one image/offload rewrite; the stored events are unchanged,
// a reopened session derives the same history from the log, and a later route
// with a larger budget does not restore what was offloaded.
//
//dsh:test DH-T-CONTEXT-17
func TestDeclaredBudgetOffloadsOldestImagesForGood(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	st := memstore.New()
	svc := session.NewService(root, st, session.Config{})
	sess := must(svc.Create(bg, nil, session.CreateOptions{}))

	user := func(text, ref string) event.Draft {
		m := must(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock(text), vocab.ImageBlock("image/png", ref)))
		return must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))
	}
	call := must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{
		Message: must(vocab.NewMessage(vocab.RoleAssistant, vocab.ToolUseBlock("c1", "screenshot", json.RawMessage(`{}`))))}))
	shot := must(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{CallID: "c1",
		Message: must(vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock("c1", false, vocab.TextPart("shot"), vocab.ImagePart("image/png", "att-2"))))}))
	must(sess.AppendGroup(bg, []event.Draft{user("one", "att-1"), call, shot, user("three", "att-3")}))
	before := must(sess.Read(bg, 0, 0))

	small := llm.Entry{Images: llm.ImageBudget{MaxImages: 1, MaxBytes: 1 << 20, MaxEdge: 2048}}
	occ := must(imageoffload.Session(bg, sess, imageoffload.Keep(small), imageoffload.ReasonBudget))
	if len(occ) != 2 {
		t.Fatalf("offloaded %v; want the two oldest", occ)
	}
	refs, holders := images(t, sess)
	if !reflect.DeepEqual(refs, []string{"att-3"}) || len(holders) != 2 || !strings.Contains(holders[0], "att-1") || !strings.Contains(holders[1], "att-2") {
		t.Fatalf("visible images %v, placeholders %q", refs, holders)
	}
	after := must(sess.Read(bg, 0, 0))
	if len(after) != len(before)+1 || after[len(after)-1].Type() != "image/offload" {
		t.Fatalf("log grew by %d; want one image/offload", len(after)-len(before))
	}
	for i, ev := range before {
		if after[i].Raw() != ev.Raw() {
			t.Fatalf("stored event %d changed", ev.Seq())
		}
	}

	if again := must(imageoffload.Session(bg, sess, 1, imageoffload.ReasonBudget)); len(again) != 0 {
		t.Fatalf("a second offload at the same budget named %v", again)
	}
	large := llm.Entry{Images: llm.ImageBudget{MaxImages: 20, MaxBytes: 1 << 20, MaxEdge: 2048}}
	if more := must(imageoffload.Session(bg, sess, imageoffload.Keep(large), imageoffload.ReasonBudget)); len(more) != 0 {
		t.Fatal("a larger budget offloaded more")
	}
	if refs, _ := images(t, sess); !reflect.DeepEqual(refs, []string{"att-3"}) {
		t.Fatalf("after a route change the visible images are %v; offloaded images must stay omitted", refs)
	}

	id := sess.ID()
	live := must(imageoffload.View(sess.History()))
	if err := sess.Close(bg); err != nil {
		t.Fatal(err)
	}
	re, _, err := svc.Open(bg, nil, id, session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = re.Close(bg) })
	if got := must(imageoffload.View(re.History())); !reflect.DeepEqual(got, live) {
		t.Fatal("the reopened history differs from the live one")
	}
}

// The rewrite is a pure function of the event and the history, bound to
// payload version 1: run twice on the same input it stages the same nodes.
//
//dsh:test DH-T-CONTEXT-17
func TestOffloadRewriteIsPureAndVersioned(t *testing.T) {
	m := must(vocab.NewMessage(vocab.RoleUser, vocab.ImageBlock("image/png", "a"), vocab.ImageBlock("image/jpeg", "b")))
	h := event.Nodes{{Seq: 3, Type: "user/message", Message: m}}
	payload := must(json.Marshal(imageoffload.Offload{Reason: imageoffload.ReasonRejected, Occurrences: []imageoffload.Occurrence{{Seq: 3, Index: 1}}}))
	rec := event.Record{Seq: 4, Type: "image/offload", Version: 1, Payload: string(payload)}
	if !event.Default().HasRewrite(rec) {
		t.Fatal("image/offload declares no version-1 rewrite")
	}
	var first, second event.Collected
	if err := event.Default().Rewrite(rec, h, &first); err != nil {
		t.Fatal(err)
	}
	if err := event.Default().Rewrite(rec, h, &second); err != nil {
		t.Fatal(err)
	}
	if len(first.Out) != 1 || !reflect.DeepEqual(first.Out, second.Out) {
		t.Fatalf("rewrite outputs differ or are not one node: %v vs %v", first.Out, second.Out)
	}
	blocks := first.Out[0].Message.Blocks()
	if blocks[0].Image == nil || blocks[1].Text == nil || blocks[1].Text.Text != imageoffload.Placeholder(vocab.Image{MediaType: "image/jpeg", Ref: "b"}) {
		t.Fatalf("rewritten blocks %+v; want only the second image omitted", blocks)
	}
	if blocks := h[0].Message.Blocks(); blocks[1].Image == nil {
		t.Fatal("the rewrite changed its input")
	}
}

// A pending batch counts tool-result image parts and keeps its newest images:
// the older ones, across messages, become placeholders; the input is unchanged.
func TestFitKeepsTheNewestPendingImages(t *testing.T) {
	result := must(vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock("c-1", false, vocab.TextPart("shot"), vocab.ImagePart("image/png", "att-1"))))
	user := must(vocab.NewMessage(vocab.RoleUser, vocab.ImageBlock("image/png", "att-2"), vocab.ImageBlock("image/png", "att-3"), vocab.TextBlock("look")))
	in := []vocab.Message{result, user}
	if n := imageoffload.Count(in); n != 3 {
		t.Fatalf("Count = %d, want 3", n)
	}

	out, n, err := imageoffload.Fit(in, 1)
	if err != nil || n != 2 {
		t.Fatalf("Fit = %d, %v; want 2 replaced", n, err)
	}
	if c := imageoffload.Count(out); c != 1 {
		t.Fatalf("%d images left, want 1", c)
	}
	if p := out[0].Blocks()[0].ToolResult.Parts[1]; p.Text == nil || p.Text.Text != imageoffload.Placeholder(vocab.Image{MediaType: "image/png", Ref: "att-1"}) {
		t.Fatalf("tool-result image not replaced: %+v", p)
	}
	if b := out[1].Blocks(); b[0].Text == nil || b[1].Image == nil || b[1].Image.Ref != "att-3" || out[1].ID() != user.ID() {
		t.Fatalf("user message = %+v, want att-2 replaced and att-3 kept under the same id", b)
	}
	if imageoffload.Count(in) != 3 {
		t.Fatal("Fit changed its input")
	}
	if same, n, _ := imageoffload.Fit(out, 1); n != 0 || len(same) != 2 {
		t.Fatalf("a fitted batch refits %d", n)
	}
}

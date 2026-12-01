package views_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

// projectionLog is the fixed log the projection goldens fold: a header, a turn
// whose prompt and tool result carry images, and a second turn whose prompt
// carries one more. Record i is stamped at the logical time 1000*(i+1) ms.
func projectionLog() []event.Draft {
	png := vocab.ImageBlock("image/png", "att_0001")
	return []event.Draft{
		must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: "vendor/model-a"})),
		must(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: bmsg("u1", vocab.RoleUser, vocab.TextBlock("What is on this screen?"), png)})),
		must(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: bmsg("a1", vocab.RoleAssistant, vocab.ToolUseBlock("c1", "screenshot", json.RawMessage(`{}`)))})),
		must(event.ToolCall.Draft(event.ToolCallPayload{CallID: "c1", Name: "screenshot", Arguments: `{}`})),
		must(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{CallID: "c1", Message: bmsg("r1", vocab.RoleTool,
			vocab.ToolResultBlock("c1", false, vocab.TextPart("captured"), vocab.ImagePart("image/jpeg", "att_0002")))})),
		must(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 1})),
		must(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 2})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: bmsg("a2", vocab.RoleAssistant, vocab.TextBlock("A terminal."))})),
		must(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 2})),
		must(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}})),
		must(event.TurnStartType.Draft(event.TurnStart{Turn: 2})),
		must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: bmsg("u2", vocab.RoleUser, vocab.TextBlock("And this one?"), vocab.ImageBlock("image/webp", "att_0003"))})),
	}
}

// writeCounter is the store fake: a memstore whose every write is counted.
type writeCounter struct {
	store.Store
	writes int
}

func (w *writeCounter) Create(ctx context.Context, h store.Header, o store.CreateOptions) (store.Writer, error) {
	w.writes++
	return w.Store.Create(ctx, h, o)
}

func (w *writeCounter) OpenWrite(ctx context.Context, id string, o store.OpenOptions) (store.Writer, error) {
	w.writes++
	return w.Store.OpenWrite(ctx, id, o)
}

func (w *writeCounter) Delete(ctx context.Context, id string, o store.DeleteOptions) error {
	w.writes++
	return w.Store.Delete(ctx, id, o)
}

func (w *writeCounter) Flush(ctx context.Context) error {
	w.writes++
	return w.Store.Flush(ctx)
}

// Scenario: Projection is pure and versioned. Given a fixed event list, version
// 1 runs twice and version 2 once; both version 1 outputs equal
// testdata/views/projection-v1.golden, version 2 equals its own golden, and no
// run wrote to the store fake.
//
//dsh:test DH-T-SESSION-15
func TestProjectionIsPureAndVersioned(t *testing.T) {
	mem := memstore.New()
	w := must(mem.Create(bg, store.Header{ID: "s"}, store.CreateOptions{}))
	var recs []store.Record
	for i, d := range projectionLog() {
		recs = append(recs, must(d.Stamp(event.Seq(i), int64(1000*(i+1)))))
	}
	if err := w.Append(bg, store.Batch{First: 0, Records: recs}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(bg); err != nil {
		t.Fatal(err)
	}
	fake := &writeCounter{Store: mem}
	r := must(fake.OpenRead(bg, "s"))
	defer r.Close(bg)
	read := func(ctx context.Context, from event.Offset, limit int) ([]event.Record, error) {
		return r.Read(ctx, from, limit, store.ReadOptions{WithAux: true})
	}
	through := event.Seq(len(recs) - 1)
	run := func(v int) string {
		t.Helper()
		p := must(views.MessageProjection(v))
		if id := p.ID(); id.Name != views.MessagesProjection || id.Version != v {
			t.Fatalf("projection version %d is named %s", v, id)
		}
		return goldenJSON(must(views.Project(bg, event.Default(), read, through, p)))
	}
	v1a, v1b, v2 := run(views.MessagesV1), run(views.MessagesV1), run(views.MessagesV2)
	if v1a != v1b {
		t.Fatalf("projection v1 is not pure: two runs differ\n%s\n%s", v1a, v1b)
	}
	golden.Assert(t, "views/projection-v1", v1a)
	golden.Assert(t, "views/projection-v1", v1b)
	golden.Assert(t, "views/projection-v2", v2)
	if v1a == v2 || strings.Count(v2, "elided from context") != 2 || !strings.Contains(v2, "att_0003") {
		t.Fatalf("projection v2 should elide the two images before the last prompt and keep att_0003:\n%s", v2)
	}
	if fake.writes != 0 {
		t.Fatalf("the projections wrote to the store %d times", fake.writes)
	}
	if _, err := views.MessageProjection(99); err == nil {
		t.Fatal("an unknown projection version was returned")
	}
}

// renamer is a projection that breaks the shape rule by changing a role.
type renamer struct{}

func (renamer) ID() surface.ProjectionID { return surface.ProjectionID{Name: "bad", Version: 1} }
func (renamer) Project(h surface.History) ([]vocab.Message, error) {
	in := must(h.Messages())
	in[0] = bmsg(in[0].ID(), vocab.RoleAssistant, vocab.TextBlock("x"))
	return in, nil
}

// The projection version is recorded on each loop request, in its canonical
// encoding and digest; a request rebuilt from the log with the same version has
// the same digest, and a projection that changes a role is refused.
func TestRequestRecordsProjectionVersion(t *testing.T) {
	root := cordis.New()
	defer root.Dispose()
	p2 := must(views.MessageProjection(views.MessagesV2))
	svc := session.NewService(root, memstore.New(), session.Config{Projection: p2})
	h := must(svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s"}}))
	defer h.Close(bg)
	must(h.AppendGroup(bg, projectionLog()))
	req := must(h.NextRequest())
	if req.Projection() != p2.ID() || !strings.Contains(req.Canonical(), `"projection":{"name":"messages","version":2}`) {
		t.Fatalf("request projection = %s, canonical %s", req.Projection(), req.Canonical())
	}
	read := func(ctx context.Context, from event.Offset, limit int) ([]event.Record, error) {
		evs, err := h.Read(ctx, from, limit)
		out := make([]event.Record, len(evs))
		for i, e := range evs {
			out[i] = e.Record()
		}
		return out, err
	}
	again := must(surface.RebuildWith(bg, event.Default(), read, "s", req.AsOf(), p2))
	if again.Digest() != req.Digest() {
		t.Fatalf("the rebuilt request's digest %s differs from %s", again.Digest(), req.Digest())
	}
	plain := must(surface.Rebuild(bg, event.Default(), read, "s", req.AsOf()))
	if plain.Digest() != req.Digest() || plain.Projection() != p2.ID() {
		t.Fatalf("Rebuild from the log alone = %s (%s), want %s", plain.Digest(), plain.Projection(), req.Digest())
	}
	if _, err := surface.RebuildWith(bg, event.Default(), read, "s", req.AsOf(), renamer{}); !errors.Is(err, event.ErrInvalidSurface) {
		t.Fatalf("a projection that changes a role = %v, want session/invalid-surface", err)
	}
}

// The projection a request was built with is in the log, not the process: the
// session reopened by a service configured without a projection rebuilds the
// old request with its original digest, and its own next request records the
// change, so both requests rebuild from their prefixes.
func TestProjectionSelectionSurvivesReopenWithOtherConfig(t *testing.T) {
	mem := memstore.New()
	read := func(ctx context.Context, from event.Offset, limit int) ([]event.Record, error) {
		r, err := mem.OpenRead(ctx, "s")
		if err != nil {
			return nil, err
		}
		defer r.Close(ctx)
		return r.Read(ctx, from, limit, store.ReadOptions{WithAux: true})
	}
	p2 := must(views.MessageProjection(views.MessagesV2))
	rootA := cordis.New()
	defer rootA.Dispose()
	a := session.NewService(rootA, mem, session.Config{Projection: p2})
	h := must(a.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s"}}))
	must(h.AppendGroup(bg, projectionLog()))
	first := must(h.NextRequest())
	if again := must(h.NextRequest()); again.Digest() != first.Digest() {
		t.Fatal("an unchanged selection appended to the log")
	}
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}

	rootB := cordis.New()
	defer rootB.Dispose()
	b := session.NewService(rootB, mem, session.Config{})
	h, _, err := b.Open(bg, nil, "s", session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close(bg)
	if re := must(surface.Rebuild(bg, event.Default(), read, "s", first.AsOf())); re.Digest() != first.Digest() || re.Projection() != p2.ID() {
		t.Fatalf("after reopening without a projection, the v2 request rebuilds as %s (%s), want %s", re.Digest(), re.Projection(), first.Digest())
	}
	second := must(h.NextRequest())

	if _, err := h.Flush(bg); err != nil {
		t.Fatal(err)
	}
	if !second.Projection().IsZero() || second.AsOf() <= first.AsOf() {
		t.Fatalf("the identity request = %s at %d", second.Projection(), second.AsOf())
	}
	if re := must(surface.Rebuild(bg, event.Default(), read, "s", second.AsOf())); re.Digest() != second.Digest() {
		t.Fatalf("the identity request rebuilds as %s, want %s", re.Digest(), second.Digest())
	}
	if _, err := surface.LookupProjection(surface.ProjectionID{Name: "nope", Version: 1}); !errors.Is(err, &event.Error{Code: surface.CodeUnknownProjection}) {
		t.Fatalf("an unregistered projection = %v", err)
	}
}

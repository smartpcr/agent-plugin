package builtin

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"io"
	"iter"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments/quarantine"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

// replyRoute is a route adapter whose every attempt answers "seen".
type replyRoute struct{ attempts atomic.Int32 }

func (r *replyRoute) Prepare(context.Context, vocab.RouteID, string, vocab.CallConfig) (llm.Call, error) {
	return r, nil
}

func (r *replyRoute) Attempt(context.Context, session.Request) iter.Seq2[vocab.Chunk, error] {
	r.attempts.Add(1)
	return func(yield func(vocab.Chunk, error) bool) {
		for _, c := range []vocab.Chunk{vocab.BlockStart{Index: 0, Kind: vocab.KindText}, vocab.TextDelta{Index: 0, Text: "seen"},
			vocab.BlockEnd{Index: 0, Block: vocab.TextBlock("seen")}, vocab.Finish{Reason: vocab.FinishStop}} {
			if !yield(c, nil) {
				return
			}
		}
	}
}

// liveAgent is the one agent of oneAgent: its session is the live handle.
type liveAgent struct {
	agent.Agent
	ref agent.Ref
	h   session.Handle
}

func (a liveAgent) Ref() agent.Ref               { return a.ref }
func (a liveAgent) Session() session.ReadSession { return a.h }

// oneAgent is an agent registry holding one live agent.
type oneAgent struct {
	agent.Registry
	a liveAgent
}

func (r oneAgent) Resolve(ref agent.Ref) (agent.Agent, error) {
	if ref != r.a.ref {
		return nil, agent.ErrNotFound
	}
	return r.a, nil
}

// DH-D-STORAGE-10 through storage.attachments' installed listeners: an
// attempt whose image cannot be read (attachment/read-failed) is refused with
// llm/attachment-unreadable before the provider is called; when the repair's
// reread succeeds, nothing is quarantined and the attempt is still retried,
// and the retry reaches the provider with the image. A second refusal in the
// same step gives up.
func TestAttachmentRepairRetriesAReadThatRecovers(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	l := temphome.New(t)
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	if _, err := home.Key.Provide(root, l); err != nil {
		t.Fatal(err)
	}
	route := &replyRoute{}
	rt := llm.New(llm.WithInterception(root))
	if _, err := rt.Register("a", llm.Route{ID: "r/a", Models: []llm.Model{{Name: "m1"}}, Adapter: route}); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(attachmentStore, AttachConfig{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	store, err := attachments.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	m := image.NewRGBA(image.Rect(0, 0, 2, 2))
	m.Set(1, 1, color.RGBA{B: 255, A: 255})
	var raw bytes.Buffer
	if err := png.Encode(&raw, m); err != nil {
		t.Fatal(err)
	}
	img, err := store.SaveImage(ctx, "flaky.png", &raw, attachments.DefaultImageLimits)
	if err != nil {
		t.Fatal(err)
	}
	object, ok := store.HostPath(attachments.FileRef{Ref: img.Ref})
	if !ok {
		t.Fatal("the image has no object")
	}

	st, err := sqlite.OpenHome(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	h, err := session.NewService(root, st, session.Config{}).Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "s1"}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.TextBlock("what is this?"), vocab.ImageBlock(img.MediaType, img.Ref.String()))
	if err != nil {
		t.Fatal(err)
	}
	drafts := []event.Draft{}
	for _, d := range []func() (event.Draft, error){
		func() (event.Draft, error) { return event.TurnStartType.Draft(event.TurnStart{Turn: 1}) },
		func() (event.Draft, error) { return event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}) },
		func() (event.Draft, error) {
			return event.RequestHeader.Draft(event.RequestHeaderPayload{Route: "r/a"})
		},
		func() (event.Draft, error) {
			return event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})
		},
	} {
		dr, err := d()
		if err != nil {
			t.Fatal(err)
		}
		drafts = append(drafts, dr)
	}
	if _, err := h.AppendGroup(ctx, drafts); err != nil {
		t.Fatal(err)
	}
	ref := agent.Ref{Session: h.ID(), Incarnation: 1}
	if _, err := agent.Agents.Provide(root, oneAgent{a: liveAgent{ref: ref, h: h}}); err != nil {
		t.Fatal(err)
	}

	attempt := func() llm.Attempt {
		t.Helper()
		req, err := h.NextRequest()
		if err != nil {
			t.Fatal(err)
		}
		p, err := rt.Prepare(ctx, "r/a", "", vocab.Controls{})
		if err != nil {
			t.Fatal(err)
		}
		var rec llm.Attempt
		for range p.Stream(ctx, req, llm.AttemptSinkFunc(func(a llm.Attempt) error { rec = a; return nil })) {
		}
		return rec
	}
	ask := func(rec llm.Attempt) agent.AttemptDecision {
		t.Helper()
		d, err := agent.AskAttemptFailed(root, scope.Key{}, agent.AttemptFailure{
			Ctx: ctx, Agent: ref, Turn: 1, Step: 1, Attempt: 1, Failure: rec.Finish.Failure})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	release := holdUnreadable(t, object)
	rec := attempt()
	release()
	if rec.Succeeded() || rec.Finish.Failure == nil || rec.Finish.Failure.Code != vocab.CodeAttachmentUnreadable {
		t.Fatalf("the attempt over the unreadable image settled %+v, want llm/attachment-unreadable", rec.Finish)
	}
	if !bytes.Contains([]byte(rec.Finish.Failure.Message), []byte("attachment/read-failed")) {
		t.Fatalf("the refusal is not a read failure: %s", rec.Finish.Failure.Message)
	}
	if n := route.attempts.Load(); n != 0 {
		t.Fatalf("the refused attempt reached the provider (%d attempts)", n)
	}
	if d := ask(rec); d != (agent.Retry{Reason: string(vocab.CodeAttachmentUnreadable)}) {
		t.Fatalf("the repair of an image read back decided %#v, want an immediate Retry", d)
	}
	if rec := attempt(); !rec.Succeeded() || route.attempts.Load() != 1 {
		t.Fatalf("the retried attempt settled %+v after %d provider attempts, want one success", rec.Finish, route.attempts.Load())
	}
	evs, err := h.Read(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Type() == "attachment/quarantined" {
			t.Fatalf("an image read back was quarantined: %+v", e)
		}
	}
	if d := ask(rec); d != (agent.GiveUp{}) {
		t.Fatalf("a second refusal in the step decided %#v, want GiveUp", d)
	}
}

// unclassifiedSource fails every read with an error the store did not
// classify, so quarantine.Sweep fails rather than quarantining.
type unclassifiedSource struct{}

func (unclassifiedSource) OpenRef(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("unclassified read failure")
}

// DH-D-STORAGE-10: a repair whose sweep fails passes the refusal on, so the
// attempt gives up with llm/attachment-unreadable and no extension error.
func TestAttachmentRepairPassesOnAFailedSweep(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	l := temphome.New(t)
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	store, err := attachments.New(blobs, attachments.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	if err := png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	img, err := store.SaveImage(ctx, "x.png", &raw, attachments.DefaultImageLimits)
	if err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.OpenHome(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	h, err := session.NewService(root, st, session.Config{}).Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "s1"}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	user, err := vocab.RestoreMessage("u1", vocab.RoleUser, nil, vocab.ImageBlock(img.MediaType, img.Ref.String()))
	if err != nil {
		t.Fatal(err)
	}
	d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: user})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.AppendGroup(ctx, []event.Draft{d}); err != nil {
		t.Fatal(err)
	}
	ref := agent.Ref{Session: h.ID(), Incarnation: 1}
	if _, err := agent.Agents.Provide(root, oneAgent{a: liveAgent{ref: ref, h: h}}); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.AttemptFailed.On(root, quarantineRepair(root, quarantine.New(unclassifiedSource{}))); err != nil {
		t.Fatal(err)
	}
	failure, err := vocab.NewFailure(vocab.CodeAttachmentUnreadable, "attachment/read-failed")
	if err != nil {
		t.Fatal(err)
	}
	dec, err := agent.AskAttemptFailed(root, scope.Key{}, agent.AttemptFailure{
		Ctx: ctx, Agent: ref, Turn: 1, Step: 1, Attempt: 1, Failure: failure})
	if err != nil {
		t.Fatalf("a failed sweep surfaced %v, want the refusal passed on", err)
	}
	if dec != (agent.GiveUp{}) {
		t.Fatalf("a failed sweep decided %#v, want GiveUp", dec)
	}
}

package quarantine_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments/quarantine"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// rig is a temp home with its SQLite session store and attachment store, and
// one live session whose history carries a stored image twice.
type rig struct {
	svc    session.Service
	store  *attachments.Store
	h      session.Handle
	img    attachments.ImageRef
	ref    string
	pngRaw []byte
}

func pngBytes(t *testing.T) []byte {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for x := range 8 {
		m.Set(x, x, color.RGBA{R: 200, A: 255})
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func newRig(t *testing.T, opts ...blob.Option) *rig {
	t.Helper()
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	l := temphome.New(t)
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.OpenHome(ctx, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	b, err := blob.New(l, opts...)
	if err != nil {
		t.Fatal(err)
	}
	store, err := attachments.New(b, attachments.Config{})
	if err != nil {
		t.Fatal(err)
	}
	raw := pngBytes(t)
	img, err := store.SaveImage(ctx, "diagram.png", bytes.NewReader(raw), attachments.DefaultImageLimits)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{svc: session.NewService(root, st, session.Config{}), store: store, img: img, ref: img.Ref.String(), pngRaw: raw}
	r.h, err = r.svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "s1"}})
	if err != nil {
		t.Fatal(err)
	}
	r.say(t, vocab.RoleUser, vocab.TextBlock("what is in this diagram?"), vocab.ImageBlock(img.MediaType, r.ref))
	r.say(t, vocab.RoleAssistant, vocab.TextBlock("a red diagonal"))
	r.say(t, vocab.RoleUser, vocab.TextBlock("and again:"), vocab.ImageBlock(img.MediaType, r.ref))
	return r
}

func (r *rig) say(t *testing.T, role vocab.Role, blocks ...vocab.Block) {
	t.Helper()
	m, err := vocab.RestoreMessage(fmt.Sprintf("m%d", r.h.Len()), role, nil, blocks...)
	if err != nil {
		t.Fatal(err)
	}
	var d event.Draft
	if role == vocab.RoleUser {
		d, err = event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
	} else {
		d, err = event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})
	}
	if err == nil {
		_, err = r.h.Append(context.Background(), d)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// deleteObject removes the image's object file from the blob directory.
func (r *rig) deleteObject(t *testing.T) {
	t.Helper()
	object, ok := r.store.HostPath(attachments.FileRef{Ref: r.img.Ref})
	if !ok {
		t.Fatal("the image has no object")
	}
	_ = os.Chmod(object, 0o600)
	if err := os.Remove(object); err != nil {
		t.Fatal(err)
	}
}

// count is the number of events of type typ in log.
func count(t *testing.T, log quarantine.Log, typ string) int {
	t.Helper()
	evs, err := log.Read(context.Background(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		if e.Type() == typ {
			n++
		}
	}
	return n
}

// history is log's model history as JSON, and whether an image carrying ref
// is still on it.
func history(t *testing.T, log quarantine.Log, ref string) (string, bool) {
	t.Helper()
	h := log.History()
	msgs := make([]vocab.Message, h.Len())
	carries := false
	for i := range msgs {
		m, err := h.At(i).Message()
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range m.Blocks() {
			if b.Image != nil && b.Image.Ref == ref {
				carries = true
			}
		}
		msgs[i] = m
	}
	b, err := json.Marshal(msgs)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), carries
}

// DH-D-STORAGE-10 on a temp home's SQLite store and blob directory: the image
// a session's history carries twice is deleted from disk; two readers resolve
// it at once and get the same placeholder, one attachment/quarantined is
// appended, history carries the placeholder in both places, and the history
// rebuilt from the log by a new handle is identical. A later reader is
// answered from the log without a second event. Recovery needs a verified
// read of the whole object.
//
//dsh:test DH-T-STORAGE-22
func TestDeletedImageIsQuarantinedOnce(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	q := quarantine.New(r.store)

	got, err := q.Resolve(ctx, r.h, r.ref)
	if err != nil || got.Quarantined || !bytes.Equal(got.Data, r.pngRaw) {
		t.Fatalf("readable image: %+v, %v; want its bytes", got, err)
	}
	r.deleteObject(t)

	var wg sync.WaitGroup
	var res [2]quarantine.Resolved
	var errs [2]error
	start := make(chan struct{})
	for i := range res {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res[i], errs[i] = q.Resolve(ctx, r.h, r.ref)
		}()
	}
	close(start)
	wg.Wait()
	for i := range res {
		if errs[i] != nil || !res[i].Quarantined || res[i].Data != nil {
			t.Fatalf("reader %d: %+v, %v; want a quarantine", i, res[i], errs[i])
		}
	}
	if res[0].Placeholder != res[1].Placeholder || res[0].Seq != res[1].Seq {
		t.Fatalf("readers differ: %+v vs %+v", res[0], res[1])
	}
	if n := count(t, r.h, quarantine.QuarantinedType.Name()); n != 1 {
		t.Fatalf("%d attachment/quarantined events; want 1", n)
	}
	ph := res[0].Placeholder
	want := quarantine.Placeholder(quarantine.Quarantined{Ref: r.ref, Class: quarantine.ClassNotFound, Name: "diagram.png"})
	if ph != want || !strings.Contains(ph, r.img.Ref.Digest[:12]) || strings.Contains(ph, r.img.Ref.Digest) {
		t.Fatalf("placeholder %q; want %q naming the image, an identifier prefix and the class", ph, want)
	}
	live, carries := history(t, r.h, r.ref)
	if carries || strings.Count(live, strings.ReplaceAll(ph, `"`, `\"`)) != 2 {
		t.Fatalf("history after the quarantine: %s; want both images replaced by %q", live, ph)
	}

	if err := r.h.Close(ctx); err != nil {
		t.Fatal(err)
	}
	h2, _, err := r.svc.Open(ctx, nil, "s1", session.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h2.Close(context.Background()) })
	if rebuilt, _ := history(t, h2, r.ref); rebuilt != live {
		t.Fatalf("history rebuilt from the log:\n%s\nlive:\n%s", rebuilt, live)
	}
	again, err := q.Resolve(ctx, h2, r.ref)
	if err != nil || !again.Quarantined || again.Placeholder != ph || again.Seq != res[0].Seq {
		t.Fatalf("a later reader: %+v, %v; want %+v", again, err, res[0])
	}
	if n := count(t, h2, quarantine.QuarantinedType.Name()); n != 1 {
		t.Fatalf("%d attachment/quarantined events after a later reader; want 1", n)
	}

	if _, err := q.Recover(ctx, h2, r.ref); err == nil {
		t.Fatal("recovered an object that is still missing")
	} else if r, _ := herr.ReasonOf(err); r != blob.ReasonNotFound {
		t.Fatalf("recover of a missing object: %v; want attachment/not-found", err)
	}
	if n := count(t, h2, quarantine.RecoveredType.Name()); n != 0 {
		t.Fatalf("%d attachment/recovered after a failed read; want 0", n)
	}
	object, _ := r.store.HostPath(attachments.FileRef{Ref: r.img.Ref})
	if err := os.WriteFile(object, r.pngRaw, 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Recover(ctx, h2, r.ref); err != nil {
		t.Fatalf("recover after the object is back: %v", err)
	}
	if _, err := q.Recover(ctx, h2, r.ref); !errors.Is(err, quarantine.ErrNotQuarantined) {
		t.Fatalf("second recover: %v; want ErrNotQuarantined", err)
	}
	if n := count(t, h2, quarantine.RecoveredType.Name()); n != 1 {
		t.Fatalf("%d attachment/recovered; want 1", n)
	}
	if after, _ := history(t, h2, r.ref); after != live {
		t.Fatalf("recovery changed history:\n%s", after)
	}
}

// flaky fails its first reads with attachment/read-failed, running before
// on each failing call, then reads from the store.
type flaky struct {
	store  *attachments.Store
	fails  int32
	calls  atomic.Int32
	before func()
}

func (f *flaky) OpenRef(ctx context.Context, ref string) (io.ReadCloser, error) {
	if f.calls.Add(1) <= f.fails {
		if f.before != nil {
			f.before()
		}
		return nil, herr.Newf(blob.ReasonReadFailed, "flaky: read %s", ref)
	}
	return f.store.OpenRef(ctx, ref)
}

// A read-failed object is quarantined only after one more failed read; a
// retry that succeeds returns the bytes; a cancelled read, before or during
// the retry, quarantines nothing; a reference not on history is refused.
//
//dsh:test DH-T-STORAGE-22
func TestQuarantineRetriesReadFailedAndHonoursCancellation(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	typ := quarantine.QuarantinedType.Name()

	once := &flaky{store: r.store, fails: 1}
	got, err := quarantine.New(once).Resolve(ctx, r.h, r.ref)
	if err != nil || got.Quarantined || !bytes.Equal(got.Data, r.pngRaw) || once.calls.Load() != 2 {
		t.Fatalf("one failed read: %+v, %v after %d reads; want the bytes after 2", got, err, once.calls.Load())
	}

	cctx, cancel := context.WithCancel(ctx)
	during := &flaky{store: r.store, fails: 2, before: cancel}
	if _, err := quarantine.New(during).Resolve(cctx, r.h, r.ref); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled during the retry: %v; want context.Canceled", err)
	}
	r.deleteObject(t)
	if _, err := quarantine.New(r.store).Resolve(cctx, r.h, r.ref); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled read of a missing object: %v; want context.Canceled", err)
	}
	if n := count(t, r.h, typ); n != 0 {
		t.Fatalf("%d quarantines after cancellation; want 0", n)
	}

	always := &flaky{store: r.store, fails: 1 << 20}
	got, err = quarantine.New(always).Resolve(ctx, r.h, r.ref)
	if err != nil || !got.Quarantined || always.calls.Load() != 2 {
		t.Fatalf("failing reads: %+v, %v after %d reads; want a quarantine after 2", got, err, always.calls.Load())
	}
	if !strings.Contains(got.Placeholder, quarantine.ClassReadFailed) || count(t, r.h, typ) != 1 {
		t.Fatalf("placeholder %q with %d events; want one read-failed quarantine", got.Placeholder, count(t, r.h, typ))
	}

	other := attachments.FileRef{Ref: blob.Ref{Kind: blob.KindFile, Digest: strings.Repeat("ab", 32)}}
	if _, err := quarantine.New(r.store).Quarantine(ctx, r.h, other.Ref.String(), quarantine.ClassNotFound); !errors.Is(err, quarantine.ErrNotOnHistory) {
		t.Fatalf("quarantine of a reference not on history: %v; want ErrNotOnHistory", err)
	}
}

// A metadata read of the object that fails once, as a disk or a permission
// check can, is attachment/read-failed, not absence: the real store's read is
// retried, returns the bytes, and nothing is quarantined. Before, every
// failed lstat was attachment/not-found and quarantined the image at once.
//
//dsh:test DH-T-STORAGE-22
func TestFailedMetadataReadIsRetriedNotQuarantined(t *testing.T) {
	ctx := context.Background()
	var armed atomic.Bool
	var fails atomic.Int32
	r := newRig(t, blob.WithLstat(func(p string) (fs.FileInfo, error) {
		if armed.Load() && fails.Add(1) == 1 {
			return nil, &fs.PathError{Op: "lstat", Path: p, Err: errors.New("injected I/O error")}
		}
		return os.Lstat(p)
	}))
	armed.Store(true)

	if _, err := r.store.OpenRef(ctx, r.ref); !herr.Has(err, blob.ReasonReadFailed) {
		t.Fatalf("OpenRef on a failed metadata read: %v; want attachment/read-failed", err)
	}
	m, err := vocab.RestoreMessage("req", vocab.RoleUser, nil, vocab.ImageBlock(r.img.MediaType, r.ref))
	if err != nil {
		t.Fatal(err)
	}
	fails.Store(0)
	if _, err := r.store.CopyRequestImages(ctx, t.TempDir(), []vocab.Message{m}); !herr.Has(err, blob.ReasonReadFailed) {
		t.Fatalf("CopyRequestImages on a failed metadata read: %v; want attachment/read-failed", err)
	}
	fails.Store(0)
	got, err := quarantine.New(r.store).Resolve(ctx, r.h, r.ref)
	if err != nil || got.Quarantined || !bytes.Equal(got.Data, r.pngRaw) || fails.Load() != 2 {
		t.Fatalf("one failed metadata read: %+v, %v after %d stats; want the bytes after 2", got, err, fails.Load())
	}
	if n := count(t, r.h, quarantine.QuarantinedType.Name()); n != 0 {
		t.Fatalf("%d attachment/quarantined after a transient metadata failure; want 0", n)
	}
}

// Sweep resolves every image of history, tool-result parts included: the
// unreadable screenshot of a tool result is quarantined in place, the readable
// image stays, and a second sweep finds nothing more to set aside.
//
//dsh:test DH-T-STORAGE-22
func TestSweepQuarantinesOnlyTheUnreadableImages(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 4))); err != nil {
		t.Fatal(err)
	}
	shot, err := r.store.SaveImage(ctx, "shot.png", bytes.NewReader(b.Bytes()), attachments.DefaultImageLimits)
	if err != nil {
		t.Fatal(err)
	}
	shotRef := shot.Ref.String()
	call, err := vocab.NewMessage(vocab.RoleAssistant, vocab.ToolUseBlock("c1", "screenshot", json.RawMessage(`{}`)))
	if err != nil {
		t.Fatal(err)
	}
	res, err := vocab.NewMessage(vocab.RoleTool, vocab.ToolResultBlock("c1", false, vocab.TextPart("shot"), vocab.ImagePart(shot.MediaType, shotRef)))
	if err != nil {
		t.Fatal(err)
	}
	d1, err := event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: call})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := event.ToolResult.Draft(event.Append(), event.ToolResultPayload{CallID: "c1", Message: res})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.AppendGroup(ctx, []event.Draft{d1, d2}); err != nil {
		t.Fatal(err)
	}
	object, ok := r.store.HostPath(attachments.FileRef{Ref: shot.Ref})
	if !ok {
		t.Fatal("the screenshot has no object")
	}
	_ = os.Chmod(object, 0o600)
	if err := os.Remove(object); err != nil {
		t.Fatal(err)
	}

	q := quarantine.New(r.store)
	if n, err := q.Sweep(ctx, r.h); err != nil || n != 1 {
		t.Fatalf("sweep: %d, %v; want 1 quarantined", n, err)
	}
	live, carries := history(t, r.h, r.ref)
	ph := quarantine.Placeholder(quarantine.Quarantined{Ref: shotRef, Class: quarantine.ClassNotFound, Name: "shot.png"})
	if !carries || strings.Contains(live, shotRef) || !strings.Contains(live, strings.ReplaceAll(ph, `"`, `\"`)) {
		t.Fatalf("history after the sweep: %s; want the readable image kept and the screenshot replaced by %q", live, ph)
	}
	if n, err := q.Sweep(ctx, r.h); err != nil || n != 0 {
		t.Fatalf("second sweep: %d, %v; want 0", n, err)
	}
	if n := count(t, r.h, quarantine.QuarantinedType.Name()); n != 1 {
		t.Fatalf("%d attachment/quarantined events; want 1", n)
	}
}

// Class maps only the store's three read failures to a class; a reference or
// class that is not valid, and a cancelled context, are refused before any
// read or append, and neither event type drafts an invalid payload.
//
//dsh:test DH-T-STORAGE-22
func TestClassAndRefusals(t *testing.T) {
	for _, tc := range []struct {
		err   error
		class string
		ok    bool
	}{
		{nil, "", false},
		{fmt.Errorf("wrapped: %w", context.Canceled), "", false},
		{context.DeadlineExceeded, "", false},
		{errors.New("disk on fire"), "", false},
		{herr.Newf(blob.ReasonNotFound, "gone"), quarantine.ClassNotFound, true},
		{herr.Newf(blob.ReasonCorrupt, "bad digest"), quarantine.ClassCorrupt, true},
		{fmt.Errorf("open: %w", herr.Newf(blob.ReasonReadFailed, "io")), quarantine.ClassReadFailed, true},
	} {
		if class, ok := quarantine.Class(tc.err); class != tc.class || ok != tc.ok {
			t.Errorf("Class(%v) = %q, %v; want %q, %v", tc.err, class, ok, tc.class, tc.ok)
		}
	}

	ctx := context.Background()
	r := newRig(t)
	q := quarantine.New(r.store)
	for _, tc := range []struct{ ref, class string }{{"not-a-ref", quarantine.ClassNotFound}, {r.ref, "melted"}} {
		if _, err := q.Quarantine(ctx, r.h, tc.ref, tc.class); err == nil || errors.Is(err, quarantine.ErrNotOnHistory) {
			t.Errorf("Quarantine(%q, %q): %v; want a validation error", tc.ref, tc.class, err)
		}
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := q.Quarantine(cctx, r.h, r.ref, quarantine.ClassNotFound); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled quarantine: %v; want context.Canceled", err)
	}
	if _, err := quarantine.QuarantinedType.Draft(quarantine.Quarantined{Ref: "not-a-ref", Class: quarantine.ClassCorrupt}); err == nil {
		t.Error("drafted attachment/quarantined with an invalid reference")
	}
	if _, err := quarantine.RecoveredType.Draft(quarantine.Recovered{Ref: r.ref, Class: "melted"}); err == nil {
		t.Error("drafted attachment/recovered with an unknown class")
	}
	if got := quarantine.Placeholder(quarantine.Quarantined{Ref: "opaque", Class: quarantine.ClassCorrupt}); !strings.Contains(got, "image (opaque), corrupt") {
		t.Errorf("placeholder of an unparsed reference without a name: %q", got)
	}
	if n := count(t, r.h, quarantine.QuarantinedType.Name()); n != 0 {
		t.Fatalf("%d attachment/quarantined events after refusals; want 0", n)
	}
}

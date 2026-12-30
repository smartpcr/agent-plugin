package upload

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// session.upload resumes an authorised upload when it loads: given an upload
// killed after its first batch and a second session with no upload, when the
// component loads over the same home with a secret store mounted, it resumes
// the first upload to completion with exactly the previewed records, leaves
// the second without an upload, and its unload stops it and withdraws the
// service.
func TestComponentResumesAnAuthorisedUploadAtLoad(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 40)
	idle, err := r.sessions.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-idle"}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idle.Close(bg) })

	first := r.service(t, NewRegistry(nil), Config{MaxBatchRecords: 10})
	stopped := make(chan struct{})
	first.afterDelivered = func(ctx context.Context, _ event.Seq) {
		close(stopped)
		<-ctx.Done()
	}
	p, err := first.Preview(bg, r.sess.ID(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	<-stopped
	first.Close()

	dir := filepath.Join(t.TempDir(), "secrets")
	keys := secret.NewStore(file.New(dir, file.Options{Keys: file.KeyFile(dir)}))
	if _, err := keys.Set(bg, secret.MustParse("secret://uploadtest/unused"), secret.NewValue("sk-unused-by-any-note-1"), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	for _, provide := range []func() error{
		func() error { _, err := home.Key.Provide(root, r.home); return err },
		func() error { _, err := session.Key.Provide(root, r.sessions); return err },
		func() error { _, err := session.StoreKey.Provide(root, r.db); return err },
		func() error { _, err := views.Key.Provide(root, r.folds); return err },
		func() error { _, err := sharing.ConfiguredKey.Provide(root, r.gate); return err },
		func() error { _, err := otlplog.Key.Provide(root, r.exporter); return err },
		func() error { _, err := kv.DBKey.Provide(root, kv.DB(r.db)); return err },
		func() error { _, err := secret.Key.Provide(root, keys); return err },
	} {
		if err := provide(); err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(Component, ComponentConfig{MaxBatchRecords: 10})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatalf("session.upload: %v", err)
	}
	svc, err := Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	procwait.Until(ctx, t, func() bool {
		st, err := svc.Status(bg, r.sess.ID())
		return err == nil && st.Phase == PhaseEnded
	})
	if st, err := svc.Status(bg, r.sess.ID()); err != nil || st.Reason != Completed || st.Next != 31 {
		t.Fatalf("resumed upload: %+v, %v", st, err)
	}
	if got := received(t, r.sink); len(got) != p.Count || Digest(got) != p.Digest {
		t.Fatalf("the sink got %d records (digest match %v), want exactly the %d previewed", len(got), Digest(got) == p.Digest, p.Count)
	}
	if st, err := svc.Status(bg, idle.ID()); err != nil || st.Phase != PhaseNone {
		t.Fatalf("the session with no upload: %+v, %v", st, err)
	}

	f.Dispose()
	if _, ok := Key.Lookup(root); ok {
		t.Fatal("the service outlives its unloaded component")
	}
	if it := Item(); it.Name != Name || it.Component != Component || !slices.Equal(it.Provides, []string{Key.Name()}) {
		t.Fatalf("catalogue item %+v", it)
	}
}

// askedApp is a launch app that says when its readiness was asked for.
type askedApp struct {
	*launch.Control
	once  sync.Once
	asked chan struct{}
}

func (a *askedApp) Ready() <-chan struct{} {
	a.once.Do(func() { close(a.asked) })
	return a.Control.Ready()
}

// listedStore is a session store that says when its sessions were listed.
type listedStore struct {
	store.Store
	once   sync.Once
	listed chan struct{}
}

func (s *listedStore) List(ctx context.Context, q store.Query) (store.Page, error) {
	s.once.Do(func() { close(s.listed) })
	return s.Store.List(ctx, q)
}

// Reading a stored session seals the fold registry, so session.upload reads
// none while the launch still loads components: given a home with a stored
// session, when the component has loaded and the launch is not ready, the
// sessions are not listed and a later component registers its fold; once the
// launch is ready they are listed.
func TestComponentResumesOnlyOnceTheLaunchIsReady(t *testing.T) {
	r := newRig(t)
	app := &askedApp{Control: launch.NewApp(), asked: make(chan struct{})}
	st := &listedStore{Store: r.db, listed: make(chan struct{})}
	folds := views.New()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	for _, provide := range []func() error{
		func() error { _, err := launch.AppKey.Provide(root, app); return err },
		func() error { _, err := home.Key.Provide(root, r.home); return err },
		func() error { _, err := session.Key.Provide(root, r.sessions); return err },
		func() error { _, err := session.StoreKey.Provide(root, st); return err },
		func() error { _, err := views.Key.Provide(root, folds); return err },
		func() error { _, err := sharing.ConfiguredKey.Provide(root, r.gate); return err },
		func() error { _, err := otlplog.Key.Provide(root, r.exporter); return err },
		func() error { _, err := kv.DBKey.Provide(root, kv.DB(r.db)); return err },
	} {
		if err := provide(); err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(Component, ComponentConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatalf("session.upload: %v", err)
	}
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	select {
	case <-app.asked:
	case <-ctx.Done():
		t.Fatal("session.upload does not wait for the launch to be ready")
	}
	select {
	case <-st.listed:
		t.Fatal("the stored sessions were listed before the launch was ready")
	default:
	}
	late := views.Definition[int]{Key: "late", Version: 1, Init: func(session.Header) int { return 0 },
		Apply: func(n int, _ event.Event) (int, bool) { return n, false }}
	if _, err := views.Register(folds, late); err != nil {
		t.Fatalf("a component loading after session.upload: %v", err)
	}
	app.MarkReady()
	select {
	case <-st.listed:
	case <-ctx.Done():
		t.Fatal("the stored sessions are not listed once the launch is ready")
	}
}

// Two services sharing one home's store and upload leases, as two dsh
// processes do: given an upload killed after its first window, when both
// resume at start, only the first to take the session's upload lease sends;
// the other skips it, and while it runs is refused a Cancel (upload/busy)
// instead of ending an upload it does not send. The sink gets each previewed
// record exactly once.
func TestOnlyOneServiceOnAHomeResumesAnUpload(t *testing.T) {
	r := newRig(t)
	r.appendNotes(t, 0, 40)
	killed := r.service(t, NewRegistry(nil), Config{MaxBatchRecords: 10})
	stopped := make(chan struct{})
	killed.afterDelivered = func(ctx context.Context, _ event.Seq) {
		close(stopped)
		<-ctx.Done()
	}
	p, err := killed.Preview(bg, r.sess.ID(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := killed.Authorise(bg, p); err != nil {
		t.Fatal(err)
	}
	<-stopped
	killed.Close()

	a := r.service(t, NewRegistry(nil), Config{MaxBatchRecords: 10})
	b := r.service(t, NewRegistry(nil), Config{MaxBatchRecords: 10})
	hold := make(chan struct{})
	var once sync.Once
	a.afterDelivered = func(ctx context.Context, _ event.Seq) {
		once.Do(func() {
			select {
			case <-hold:
			case <-ctx.Done():
			}
		})
	}
	na, err := ResumeAll(bg, a, r.db)
	if err != nil || na != 1 {
		t.Fatalf("the first service resumed %d, %v; want 1", na, err)
	}
	nb, err := ResumeAll(bg, b, r.db)
	if err != nil || nb != 0 {
		t.Fatalf("the second service resumed %d, %v while the first holds the upload; want 0", nb, err)
	}
	if err := b.Cancel(bg, r.sess.ID()); !herr.Has(err, ReasonBusy) {
		t.Fatalf("Cancel from the service not holding the upload: %v, want upload/busy", err)
	}
	close(hold)
	if st := waitEnded(t, a, r.sess.ID()); st.Phase != PhaseEnded || st.Reason != Completed || st.Next != 31 {
		t.Fatalf("the resumed upload: %+v", st)
	}
	got := received(t, r.sink)
	seen := map[event.Seq]int{}
	for _, rec := range got {
		if seen[rec.Seq]++; seen[rec.Seq] > 1 {
			t.Fatalf("record %d was sent %d times", rec.Seq, seen[rec.Seq])
		}
	}
	if len(got) != p.Count || Digest(got) != p.Digest {
		t.Fatalf("the sink got %d records (digest match %v), want exactly the %d previewed", len(got), Digest(got) == p.Digest, p.Count)
	}
	if n, err := ResumeAll(bg, b, r.db); err != nil || n != 0 {
		t.Fatalf("resuming the ended upload: %d, %v", n, err)
	}
}

// pagedStore lists two pages: an unknown session and the rig's, then fails.
type pagedStore struct {
	store.Store
	known session.ID
	calls []string
}

var errList = errors.New("list failed")

func (p *pagedStore) List(_ context.Context, q store.Query) (store.Page, error) {
	p.calls = append(p.calls, q.Cursor)
	if q.Cursor == "" {
		return store.Page{Summaries: []store.Summary{{Header: store.Header{ID: "s-gone"}}, {Header: store.Header{ID: string(p.known)}}}, Next: "2"}, nil
	}
	return store.Page{}, errList
}

// ResumeAll follows the cursor, skips a session it cannot read and one with no
// upload, and returns the listing's error with what it resumed so far.
func TestResumeAllPagesSkipsAndReportsTheListError(t *testing.T) {
	r := newRig(t)
	svc := r.service(t, NewRegistry(nil), Config{})
	st := &pagedStore{known: r.sess.ID()}
	n, err := ResumeAll(bg, svc, st)
	if n != 0 || !errors.Is(err, errList) || !slices.Equal(st.calls, []string{"", "2"}) {
		t.Fatalf("ResumeAll: %d, %v, cursors %q", n, err, st.calls)
	}
	if r.sink.Count() != 0 {
		t.Fatalf("%d requests for sessions with no authorised upload", r.sink.Count())
	}
}

// The uploader's diagnostics reach the fiber's logger at their level, with
// their attributes.
func TestUploaderDiagnosticsReachTheFiberLogger(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	l := slog.New(logHandler{root.Logger()}).With("a", 1).WithGroup("g")
	if !l.Enabled(bg, slog.LevelDebug) {
		t.Fatal("the handler drops a level")
	}
	l.Info("upload: window sent", "records", 2)
	l.Warn("upload: resume", "session", "s-up")
	none, _ := (secretMasker{ctx: root}).Snapshot()
	if got := none.MaskString("key " + fakeSecret); got != "key "+fakeSecret {
		t.Fatalf("with no secret store mounted the masker changed %q", got)
	}
}

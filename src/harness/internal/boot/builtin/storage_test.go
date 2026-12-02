package builtin

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/widen"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// mountSpill loads storage.spill on a fresh root, the launch's home provided
// when layout is not nil, and returns the root and the load's error.
func mountSpill(t *testing.T, layout *home.Layout) (*cordis.Context, error) {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	if layout != nil {
		if _, err := home.Key.Provide(root, *layout); err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(spillStore, SpillConfig{MaxSaveBytes: 1 << 10})
	if err == nil {
		err = f.Wait()
	}
	return root, err
}

// K16: storage.spill provides a local store over the launch's home spill/ under
// spill.Key, with its config applied, and refuses to load without a home.
func TestSpillItemProvidesTheHomeStore(t *testing.T) {
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	root, err := mountSpill(t, &l)
	if err != nil {
		t.Fatal(err)
	}
	s, ok := spill.Key.Lookup(root)
	if !ok {
		t.Fatalf("storage.spill provides no %s", spill.Key.Name())
	}
	_, ref, err := spill.Save(t.Context(), s, "s1", "out.txt", []byte("0123456789"), 2)
	if err != nil || ref == nil {
		t.Fatalf("Save = %+v, %v", ref, err)
	}
	host, ok := s.(interface{ HostPath(string) (string, bool) }).HostPath(ref.Path)
	if !ok || !strings.HasPrefix(host, l.Spill()) {
		t.Fatalf("the store saves %s at %q, want under %s", ref.Path, host, l.Spill())
	}
	if _, _, err := spill.Save(t.Context(), s, "s1", "big.txt", make([]byte, 2<<10), 1); err == nil {
		t.Fatal("a file over the configured MaxSaveBytes was saved")
	}

	if _, err := mountSpill(t, nil); err == nil || !strings.Contains(err.Error(), home.Key.Name()) {
		t.Fatalf("storage.spill without a home = %v, want an error naming %s", err, home.Key.Name())
	}
}

// K16 (E2E-G7-05): over a home whose spill/ is widened, home.Check succeeds and
// a loader booting a stub catalogue (the release session.scope, tools.registry
// and storage items, and a session-like probe on the tool registry) fails only
// storage.spill, with spill/not-private; storage.spill.policy stays pending as
// its unsatisfied dependant, while storage.attachments (unrelated) and the
// probe, which uses no spill item, are active.
func TestWidenedSpillFailsOnlyTheSpillItems(t *testing.T) {
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	widen.Dir(t, l.Spill())
	if err := home.Check(l); err != nil {
		t.Fatalf("home.Check refuses a home with a widened spill/: %v", err)
	}

	release, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	var items []catalog.Item
	for _, it := range release.Items() {
		if slices.Contains([]string{"session.scope", "tools.registry", SpillName, SpillPolicyName, AttachmentsName}, it.Name) {
			items = append(items, it)
		}
	}
	session := cordis.Define("x.session", func(ctx *cordis.Context, _ cordis.None) error {
		_, err := htools.Key.Get(ctx)
		return err
	}, cordis.WithInject(htools.Key.Name()))
	cat, err := catalog.Build(items, []catalog.Item{{Name: "x.session", Component: session}})
	if err != nil {
		t.Fatal(err)
	}

	root := testkit.Tree(t)
	if _, err := home.Key.Provide(root, l); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(loader.Component, loader.Options{Resolver: cat})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	ldr, err := loader.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	var tree []loader.EntryOptions
	for _, name := range []string{"session.scope", "tools.registry", SpillName, SpillPolicyName, AttachmentsName, "x.session"} {
		tree = append(tree, loader.EntryOptions{ID: strings.ReplaceAll(name, ".", "-"), Name: name})
	}
	if err := ldr.Apply(tree); err != nil {
		t.Fatal(err)
	}
	want := map[string]cordis.FiberState{
		"session-scope": cordis.Active, "tools-registry": cordis.Active, "x-session": cordis.Active,
		"storage-attachments": cordis.Active, "storage-spill": cordis.Failed, "storage-spill-policy": cordis.Pending,
	}
	fiber := func(id string) *cordis.Fiber {
		e := ldr.Find(id)
		if e == nil {
			t.Fatalf("no entry %s", id)
		}
		return ldr.Fiber(e)
	}
	wctx, cancel := context.WithTimeout(t.Context(), 30*time.Second+10*time.Millisecond) // the old deadline plus its poll sleep
	defer cancel()
	for id, st := range want {
		// A miss is reported below with the state the fiber did reach.
		_ = procwait.Poll(wctx, func() bool { return fiber(id).State() == st })
		if got := fiber(id).State(); got != st {
			t.Errorf("%s is %s (%v), want %s", id, got, fiber(id).Err(), st)
		}
	}
	if err := fiber("storage-spill").Err(); herr.Kind(err) != spill.ReasonNotPrivate {
		t.Errorf("storage.spill failed with %v, want %s", err, spill.ReasonNotPrivate)
	}
	if _, ok := spill.Key.Lookup(root); ok {
		t.Error("a spill store is provided over the widened spill/")
	}
	if _, ok := attachments.Key.Lookup(root); !ok {
		t.Error("storage.attachments provides no store")
	}
}

// DH-D-STORAGE-9: storage.retention runs a round, registered steps included,
// under the session store's duty lease: two instances of one home mount it,
// each registers a step on its collector, and exactly one round runs.
func TestRetentionItemRunsOneRoundPerHome(t *testing.T) {
	first := retentionFirst
	retentionFirst = 50 * time.Millisecond
	t.Cleanup(func() { retentionFirst = first })
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	var (
		mu  sync.Mutex
		ran [2]int
		// rounds receives one value per round run by either instance.
		rounds = make(chan struct{}, 4)
	)
	for i := range 2 {
		st, err := sqlite.Open(t.Context(), filepath.Join(l.Root(), "sessions.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close(context.Background()) })
		root := cordis.New()
		root.Loggers().ClearExporters()
		root.Loggers().AddExporter(&cordis.MemoryExporter{})
		t.Cleanup(root.Dispose)
		if _, err := home.Key.Provide(root, l); err != nil {
			t.Fatal(err)
		}
		session.StoreKey.Provide(root, store.Store(st))
		kv.DBKey.Provide(root, kv.DB(st))
		f, err := root.Use(retentionStore, RetentionConfig{})
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
		c, ok := retention.Key.Lookup(root)
		if !ok {
			t.Fatalf("storage.retention provides no %s", retention.Key.Name())
		}
		if err := c.Register("count", func(context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			ran[i]++
			select {
			case rounds <- struct{}{}:
			default:
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-rounds:
	case <-time.After(10*time.Second + 10*time.Millisecond): // the old deadline plus its poll sleep
		t.Fatal("no instance ran a retention round")
	}
	// Negative window: no second round runs in the next 500ms.
	select {
	case <-rounds:
	case <-time.After(500 * time.Millisecond):
	}
	mu.Lock()
	defer mu.Unlock()
	if ran[0]+ran[1] != 1 {
		t.Fatalf("rounds per instance = %v, want one round in all", ran)
	}
}

// DH-D-STORAGE-9: a durable draft names its uploads whether or not storage.db
// is mounted. storage.retention reads the drafts from the session store's own
// database: past the grace period it collects the unreferenced upload and
// keeps the one an earlier session's draft lists. With no database for the
// drafts at all it refuses to load instead of collecting without them.
func TestRetentionItemKeepsDraftedUploadsWithoutStorageDB(t *testing.T) {
	first := retentionFirst
	retentionFirst = 10 * time.Millisecond
	t.Cleanup(func() { retentionFirst = first })
	ctx := t.Context()
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(ctx, filepath.Join(l.Root(), "sessions.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close(context.Background()) })
	bs, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	as, err := attachments.New(bs, attachments.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for i, body := range []string{"drafted upload", "dropped upload"} {
		fr, err := as.SaveFile(ctx, "f.txt", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			drafts, err := composer.Open(ctx, st)
			if err == nil {
				_, err = drafts.Attach(ctx, access.Principal{Kind: "owner", ID: "me"}, "s1", composer.Attachment{Ref: fr.Ref.String(), Name: "f.txt"})
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		path, _ := bs.Path(fr.Ref)
		old := time.Now().Add(-48 * time.Hour)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	mount := func(s store.Store) (*cordis.Context, error) {
		root := cordis.New()
		root.Loggers().ClearExporters()
		root.Loggers().AddExporter(&cordis.MemoryExporter{})
		t.Cleanup(root.Dispose)
		if _, err := home.Key.Provide(root, l); err != nil {
			t.Fatal(err)
		}
		session.StoreKey.Provide(root, s)
		f, err := root.Use(retentionStore, RetentionConfig{})
		if err == nil {
			err = f.Wait()
		}
		return root, err
	}
	if _, err := mount(struct {
		store.Store
		retentionDuty
	}{st, st}); err == nil || !strings.Contains(err.Error(), "drafts") {
		t.Fatalf("storage.retention without a drafts database loaded (%v), want a refusal", err)
	}
	if _, err := mount(st); err != nil {
		t.Fatal(err)
	}
	gctx, cancel := context.WithTimeout(ctx, 10*time.Second+10*time.Millisecond) // the old deadline plus its poll sleep
	defer cancel()
	if err := procwait.Poll(gctx, func() bool { _, err := os.Stat(paths[1]); return os.IsNotExist(err) }); err != nil {
		t.Fatal("no retention round removed the unreferenced upload")
	}
	if _, err := os.Stat(paths[0]); err != nil {
		t.Fatalf("the drafted upload was collected without storage.db: %v", err)
	}
}

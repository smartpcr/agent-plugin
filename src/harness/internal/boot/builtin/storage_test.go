package builtin

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/widen"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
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
	deadline := time.Now().Add(30 * time.Second)
	for id, st := range want {
		for fiber(id).State() != st && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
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
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	total := func() int {
		mu.Lock()
		defer mu.Unlock()
		return ran[0] + ran[1]
	}
	for deadline := time.Now().Add(10 * time.Second); total() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no instance ran a retention round")
		}
	}
	time.Sleep(500 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if ran[0]+ran[1] != 1 {
		t.Fatalf("rounds per instance = %v, want one round in all", ran)
	}
}

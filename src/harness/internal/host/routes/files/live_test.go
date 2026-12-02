package files_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/files"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

type wire struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *wire) Flush() error { return nil }

func (w *wire) raw() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func eventually(t *testing.T, what string, w *wire, cond func(string) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond(w.raw()) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; the stream wrote:\n%s", what, w.raw())
		}
		<-tick.C
	}
}

// engine is a watch engine driven by hand; refuse makes every watch fail.
type engine struct {
	refuse  bool
	mu      sync.Mutex
	targets []string
	changed func(error)
}

type handle struct{}

func (handle) Mode() watch.Mode { return watch.Notify }
func (handle) Close() error     { return nil }

func (e *engine) Watch(_ context.Context, t watch.Target, changed func(error)) (watch.Watch, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.targets = append(e.targets, t.Path)
	if e.refuse {
		return nil, watch.ErrTooMany
	}
	e.changed = changed
	return handle{}, nil
}

func (e *engine) fire() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.changed(nil)
}

// openPreview opens a stream whose tab follows the preview of a.txt in s1.
func openPreview(t *testing.T, svc *wsfiles.Service, dir string) *wire {
	t.Helper()
	hub := stream.New()
	live := files.NewLive(files.Deps{
		Files: func() (*wsfiles.Service, bool) { return svc, true },
		Dir:   func(session.ID) (string, error) { return dir, nil },
	})
	fiber, err := testkit.Tree(t).Apply("files", func(c *cordis.Context) error { return hub.Register(c, live.Source()) })
	if err != nil {
		t.Fatal(err)
	}
	if err := fiber.Wait(); err != nil {
		t.Fatal(err)
	}
	tab := hub.NewTab(access.OwnerPrincipal())
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: tab.ID(), Kind: stream.KindShell, Principal: access.OwnerPrincipal(), Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	key := files.InterestKey("s1", "a.txt")
	if err := tab.Watch(files.Topic, key); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the preview's baseline", w, func(raw string) bool {
		return strings.Contains(raw, `id="`+files.PreviewRegion(key)+`"`) && strings.Contains(raw, "first")
	})
	return w
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An external edit reaches an open preview through the watch engine: polling
// is an hour apart, so only the watch's notice re-reads the file (DH-T-API-24).
func TestAWatchReplacesTheOpenPreview(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "first\n")
	e := &engine{}
	w := openPreview(t, wsfiles.New(local.New(), wsfiles.Config{Poll: time.Hour}).WithWatch(e), dir)
	e.mu.Lock()
	targets := append([]string(nil), e.targets...)
	e.mu.Unlock()
	if len(targets) != 1 || targets[0] != filepath.Join(dir, "a.txt") {
		t.Fatalf("watched %q, want the file in the session's directory", targets)
	}
	writeFile(t, filepath.Join(dir, "a.txt"), "second edit\n")
	e.fire()
	eventually(t, "the edit through the watch", w, func(raw string) bool { return strings.Contains(raw, "second edit") })
}

// Where no watch can be set up, the preview follows the file by polling Stat;
// a deleted file is drawn with its problem rather than left as it was.
func TestPollingReplacesTheOpenPreviewWhenWatchingFails(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "a.txt")
	writeFile(t, f, "first\n")
	w := openPreview(t, wsfiles.New(local.New(), wsfiles.Config{Poll: 5 * time.Millisecond}).WithWatch(&engine{refuse: true}), dir)
	writeFile(t, f, "second, longer edit\n")
	eventually(t, "the edit through polling", w, func(raw string) bool { return strings.Contains(raw, "second, longer edit") })
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the deletion through polling", w, func(raw string) bool { return strings.Contains(raw, `data-problem="`) })
}

// A file interest outside the session's directory is not watched: the region
// is marked stale at once.
func TestAPreviewOutsideTheDirectoryIsNotFollowed(t *testing.T) {
	hub := stream.New()
	live := files.NewLive(files.Deps{
		Files: func() (*wsfiles.Service, bool) { return wsfiles.New(local.New(), wsfiles.Config{}), true },
		Dir:   func(session.ID) (string, error) { return t.TempDir(), nil },
	})
	fiber, err := testkit.Tree(t).Apply("files", func(c *cordis.Context) error { return hub.Register(c, live.Source()) })
	if err != nil {
		t.Fatal(err)
	}
	if err := fiber.Wait(); err != nil {
		t.Fatal(err)
	}
	tab := hub.NewTab(access.OwnerPrincipal())
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: tab.ID(), Kind: stream.KindShell, Principal: access.OwnerPrincipal(), Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if err := tab.Watch(files.Topic, files.InterestKey("s1", "../x.txt")); err != nil && !errors.Is(err, stream.ErrInterestCap) {
		t.Fatal(err)
	}
	eventually(t, "the stale marker", w, func(raw string) bool { return strings.Contains(raw, `data-stale="true"`) })
}

// A preview keeps its lines apart: Line.Text carries no newline, so the
// region separates the lines itself and a blank line stays a line.
func TestAPreviewKeepsLineBoundaries(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "first\n")
	e := &engine{}
	w := openPreview(t, wsfiles.New(local.New(), wsfiles.Config{Poll: time.Hour}).WithWatch(e), dir)
	writeFile(t, filepath.Join(dir, "a.txt"), "one\n\nthree\n")
	e.fire()
	// An SSE event carries a multi-line payload as one data line per line.
	want := "<span data-line=\"1\">one</span>\n<span data-line=\"2\"></span>\n<span data-line=\"3\">three</span></pre>"
	eventually(t, "three separated lines, the second blank", w, func(raw string) bool {
		return strings.Contains(strings.ReplaceAll(raw, "\ndata: ", "\n"), want)
	})
}

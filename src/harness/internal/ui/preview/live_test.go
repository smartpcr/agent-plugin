package preview_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/preview"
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
	return strings.ReplaceAll(w.buf.String(), "\ndata: ", "\n")
}

func eventually(t *testing.T, what string, w *wire, cond func(string) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond(w.raw()) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; the stream wrote:\n%s", what, w.raw())
		}
		time.Sleep(time.Millisecond)
	}
}

// follow opens a stream whose tab follows the kind preview of p in s1 under
// dir, with files polled every few milliseconds.
func follow(t *testing.T, dir string, kind preview.Kind, p string) *wire {
	t.Helper()
	svc := wsfiles.New(local.New(), wsfiles.Config{Poll: 5 * time.Millisecond, MaxLines: 3})
	hub := stream.New()
	live := preview.NewLive(preview.Deps{
		Files: func() (*wsfiles.Service, bool) { return svc, true },
		Dir:   func(session.ID) (string, error) { return dir, nil },
	})
	fiber, err := testkit.Tree(t).Apply("preview", func(c *cordis.Context) error { return hub.Register(c, live.Source()) })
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
	if err := tab.Watch(preview.Topic, preview.InterestKey("s1", kind, p)); err != nil {
		t.Fatal(err)
	}
	return w
}

// edit writes body to p, padded with one more trailing newline each time,
// until cond holds of what the stream wrote: the watch takes its baseline
// after the subscription opens, so a single early write could be missed, and
// a growing size is a change the poll sees even within one mtime tick.
func edit(t *testing.T, what string, w *wire, p, body string, cond func(string) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for i := 0; !cond(w.raw()); i++ {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; the stream wrote:\n%s", what, w.raw())
		}
		if i%20 == 0 {
			if err := os.WriteFile(p, []byte(body+strings.Repeat("\n", i/20)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Millisecond)
	}
}

// Text, Markdown and image previews are drawn again in place when the file
// changes outside: the whole #pv section is replaced out of band.
func TestALightPreviewRedrawsWhenItsFileChanges(t *testing.T) {
	dir := fixtures(t)
	for _, c := range []struct {
		kind       preview.Kind
		file, body string
		want       []string
	}{
		{preview.KindText, "notes.txt", "edited outside\nand longer than before\n", []string{`<li value="1">edited outside</li>`}},
		{preview.KindMarkdown, "README.md", "# Edited heading, longer than before\n", []string{"<h1", "Edited heading"}},
		{preview.KindImage, "pixel.png", "\x89PNG\r\n\x1a\nand more bytes", []string{`<img class="pv-image" src="/api/files/s1/download?path=pixel.png&amp;v=`}},
	} {
		t.Run(string(c.kind), func(t *testing.T) {
			w := follow(t, dir, c.kind, c.file)
			edit(t, "the redrawn preview", w, filepath.Join(dir, c.file), c.body, func(raw string) bool {
				if !strings.Contains(raw, `id="pv" data-kind="`+string(c.kind)+`" hx-swap-oob="true"`) {
					return false
				}
				for _, s := range c.want {
					if !strings.Contains(raw, s) {
						return false
					}
				}
				return true
			})
		})
	}
}

// A sheet (as PDF and office) keeps what it shows and says the file changed,
// with a link that loads the preview again.
func TestAHeavyPreviewOffersReloadWhenItsFileChanges(t *testing.T) {
	dir := fixtures(t)
	w := follow(t, dir, preview.KindSheet, "table.csv")
	edit(t, "the changed notice", w, filepath.Join(dir, "table.csv"), "name,qty\nz,26\ny,25\nx,24\n", func(raw string) bool {
		return strings.Contains(raw, `id="pv-changed" role="status" hx-swap-oob="true">This file changed.`) &&
			strings.Contains(raw, `hx-get="/sessions/s1/preview?as=sheet&amp;path=table.csv" hx-target="#pv"`)
	})
	if strings.Contains(w.raw(), `id="pv" `) {
		t.Fatalf("a sheet was redrawn without asking:\n%s", w.raw())
	}
}

// A preview whose file goes away says so with the reason; one outside the
// session's directory is never watched and is marked stale at once.
func TestAPreviewThatCannotFollowSaysSo(t *testing.T) {
	dir := fixtures(t)
	w := follow(t, dir, preview.KindText, "notes.txt")
	f := filepath.Join(dir, "notes.txt")
	edit(t, "the first redraw", w, f, "edited\n", func(raw string) bool { return strings.Contains(raw, `id="pv"`) })
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the problem notice", w, func(raw string) bool {
		return strings.Contains(raw, `id="pv-changed"`) && strings.Contains(raw, `data-problem="`)
	})
	w = follow(t, dir, preview.KindText, "../outside.txt")
	eventually(t, "the stale notice", w, func(raw string) bool { return strings.Contains(raw, `data-stale="true"`) })
}

package preview_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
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

// redrawWait bounds every wait on the stream. Alone the package runs in seconds,
// but in a whole-module -race run on a loaded machine it took 60-85s, and a 5s
// bound failed tests whose redraw was only late.
const redrawWait = 30 * time.Second

func eventually(t *testing.T, what string, w *wire, cond func(string) bool) {
	t.Helper()
	deadline := time.Now().Add(redrawWait)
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
//
// Each write waits twice as long as the one before for the redraw (20ms up to
// 1s) before the next. The preview refuses a read during which the file
// changed, and on a loaded machine one read took as long as the 20ms between
// rewrites, so every retry straddled a write and the redraw never came
// ("kept changing while it was read"). The growing pause leaves the reader a
// quiet window.
func edit(t *testing.T, what string, w *wire, p, body string, cond func(string) bool) {
	t.Helper()
	deadline := time.Now().Add(redrawWait)
	quiet, next, pad := 20*time.Millisecond, time.Time{}, 0
	for !cond(w.raw()) {
		now := time.Now()
		if now.After(deadline) {
			t.Fatalf("timed out waiting for %s; the stream wrote:\n%s", what, w.raw())
		}
		if !now.Before(next) {
			if err := os.WriteFile(p, []byte(body+strings.Repeat("\n", pad)), 0o644); err != nil {
				t.Fatal(err)
			}
			pad++
			next, quiet = now.Add(quiet), min(2*quiet, time.Second)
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

// hubTabs is the hub's tab table as rq.Tab reaches it.
type hubTabs struct{ h stream.Hub }

func (x hubTabs) Tab(id string, p access.Principal) (web.Tab, bool) {
	t, ok := x.h.Tab(id, p)
	if !ok {
		return nil, false
	}
	return t, true
}

func (x hubTabs) NewTab(p access.Principal) web.Tab { return x.h.NewTab(p) }

// A tab shows one preview: opening B after A retires A's interest, so an edit
// of A no longer draws over B, B's own edits are drawn (the #pv region is not
// held by A's subscription), and going back to A follows A again.
func TestSwitchingPreviewsFollowsOnlyTheShownFile(t *testing.T) {
	dir := fixtures(t)
	d := deps(dir, nil)
	svc := wsfiles.New(local.New(), wsfiles.Config{Poll: 5 * time.Millisecond, MaxLines: 3})
	d.Files = func() (*wsfiles.Service, bool) { return svc, true }
	hub := stream.New()
	fiber, err := testkit.Tree(t).Apply("preview", func(c *cordis.Context) error { return hub.Register(c, preview.NewLive(d).Source()) })
	if err != nil {
		t.Fatal(err)
	}
	if err := fiber.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := serve(t, d, hubTabs{hub})
	tab := hub.NewTab(access.OwnerPrincipal())
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: tab.ID(), Kind: stream.KindShell, Principal: access.OwnerPrincipal(), Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	open := func(p string) {
		t.Helper()
		if resp, body := get(t, srv, show(p), web.HeaderTab, tab.ID()); resp.StatusCode != http.StatusOK {
			t.Fatalf("show %s = %d\n%s", p, resp.StatusCode, body)
		}
	}
	only := func(key string) {
		t.Helper()
		var got []string
		for _, in := range tab.Interests() {
			if in.Topic == preview.Topic {
				got = append(got, in.Key)
			}
		}
		if len(got) != 1 || got[0] != key {
			t.Fatalf("preview interests = %q, want only %q", got, key)
		}
	}
	text := `id="pv" data-kind="text" hx-swap-oob="true"`
	md := `id="pv" data-kind="markdown" hx-swap-oob="true"`
	notes, readme := filepath.Join(dir, "notes.txt"), filepath.Join(dir, "README.md")

	open("notes.txt")
	only(preview.InterestKey("s1", preview.KindText, "notes.txt"))
	edit(t, "the notes redraw", w, notes, "first edit of notes\n", func(raw string) bool { return strings.Contains(raw, "first edit of notes") })

	open("README.md")
	only(preview.InterestKey("s1", preview.KindMarkdown, "README.md"))
	edit(t, "the README redraw", w, readme, "# README edited after the switch\n", func(raw string) bool {
		return strings.Contains(raw, md) && strings.Contains(raw, "README edited after the switch")
	})
	for i := range 10 {
		if err := os.WriteFile(notes, []byte("stray edit of notes"+strings.Repeat("\n", i+2)), 0o644); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if strings.Contains(w.raw(), "stray edit of notes") {
		t.Fatalf("an edit of the file no longer shown was drawn over the preview:\n%s", w.raw())
	}

	open("notes.txt")
	only(preview.InterestKey("s1", preview.KindText, "notes.txt"))
	edit(t, "the notes redraw after switching back", w, notes, "notes followed again\n", func(raw string) bool {
		i := strings.LastIndex(raw, text)
		return i >= 0 && i > strings.LastIndex(raw, md) && strings.Contains(raw[i:], "notes followed again")
	})
}

// A text page opened past the top is followed from where it starts: its edits
// redraw that page, and once the file no longer reaches its line the redraw
// starts at the file's last line, or at the top of an emptied file, rather
// than drawing an empty page past the end.
func TestALaterTextPageRedrawsFromItsStart(t *testing.T) {
	dir := fixtures(t)
	d := deps(dir, nil)
	svc := wsfiles.New(local.New(), wsfiles.Config{Poll: 5 * time.Millisecond, MaxLines: 3})
	d.Files = func() (*wsfiles.Service, bool) { return svc, true }
	hub := stream.New()
	fiber, err := testkit.Tree(t).Apply("preview", func(c *cordis.Context) error { return hub.Register(c, preview.NewLive(d).Source()) })
	if err != nil {
		t.Fatal(err)
	}
	if err := fiber.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := serve(t, d, hubTabs{hub})
	tab := hub.NewTab(access.OwnerPrincipal())
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: tab.ID(), Kind: stream.KindShell, Principal: access.OwnerPrincipal(), Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	if resp, body := get(t, srv, show("notes.txt", "line", "4", "as", "text"), web.HeaderTab, tab.ID()); resp.StatusCode != http.StatusOK {
		t.Fatalf("show = %d\n%s", resp.StatusCode, body)
	}
	var keys []string
	for _, in := range tab.Interests() {
		if in.Topic == preview.Topic {
			keys = append(keys, in.Key)
		}
	}
	if want := preview.InterestKeyAt("s1", preview.KindText, "notes.txt", 4, 0); len(keys) != 1 || keys[0] != want {
		t.Fatalf("preview interests = %q, want only %q", keys, want)
	}
	notes := filepath.Join(dir, "notes.txt")
	edit(t, "the page from line 4 redrawn", w, notes, "1\n2\n3\nfour edited\n5\n", func(raw string) bool {
		return strings.Contains(raw, `<ol class="pv-lines" start="4"><li value="4">four edited</li>`)
	})
	// An emptied file has no last line. A writer that truncates before it
	// writes empties the file for a moment too, so a poll can draw this
	// page between any two edits.
	if err := os.WriteFile(notes, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	text := `id="pv" data-kind="text" hx-swap-oob="true"`
	eventually(t, "the redraw of the emptied file", w, func(raw string) bool {
		i := strings.LastIndex(raw, text)
		return i >= 0 && strings.Contains(raw[i:], `"></ol>`)
	})
	if raw := w.raw(); !strings.Contains(raw[strings.LastIndex(raw, text):], `<ol class="pv-lines" start="1"></ol>`) {
		t.Fatalf("an emptied file was not drawn from its top:\n%s", raw)
	}
	if err := os.WriteFile(notes, []byte("x\nlast of two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the redraw from the last line", w, func(raw string) bool {
		return strings.Contains(raw, `<ol class="pv-lines" start="2"><li value="2">last of two</li></ol>`)
	})
	if strings.Contains(w.raw(), `start="4"></ol>`) {
		t.Fatalf("a page past the end of the file was drawn empty:\n%s", w.raw())
	}
}

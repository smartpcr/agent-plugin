package side_test

import (
	"context"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/side"
)

// wire is a stream's browser end: what the hub wrote.
type wire struct {
	mu    sync.Mutex
	buf   strings.Builder
	wrote chan struct{} // closed by the next Write; nil until a waiter asks
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wrote != nil {
		close(w.wrote)
		w.wrote = nil
	}
	return w.buf.Write(p)
}

// next is a channel the hub's next write to w closes.
func (w *wire) next() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wrote == nil {
		w.wrote = make(chan struct{})
	}
	return w.wrote
}

func (w *wire) Flush() error { return nil }

// views are the view events written so far that carry want.
func (w *wire) views(want string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, block := range strings.Split(w.buf.String(), "\n\n") {
		if strings.HasPrefix(block, "event: "+stream.EventView+"\n") && strings.Contains(block, want) {
			out = append(out, block)
		}
	}
	return out
}

// panels are the #side redraws written so far.
func (w *wire) panels() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, block := range strings.Split(w.buf.String(), "\n\n") {
		if strings.HasPrefix(block, "event: "+stream.EventView+"\n") && strings.Contains(block, `id="side"`) {
			out = append(out, block)
		}
	}
	return out
}

type journal struct{ ch chan event.Record }

func (j journal) Events() <-chan event.Record { return j.ch }
func (j journal) Err() error                  { return nil }
func (j journal) Close()                      {}

// TestOtherPagesFollowTheSideState: a session stream whose page shows the side
// panel gets #side drawn again (out of band, for its own side and side2) when
// this process changes the person's tabs and when another process changes the
// layout; a check that finds nothing changed draws nothing, and a page without
// the panel is not given one (ui-sidebar-workspace.md §6.2, "side").
func TestOtherPagesFollowTheSideState(t *testing.T) {
	old := side.Poll
	side.Poll = 20 * time.Millisecond
	t.Cleanup(func() { side.Poll = old })
	root, _, open, _, path := mount(t)
	for _, a := range []string{"a.md", "b.md"} {
		if rec := open(a, ""); rec.Code != http.StatusSeeOther {
			t.Fatalf("open %s: %d", a, rec.Code)
		}
	}
	hub, ok := stream.Key.Lookup(root)
	if !ok {
		t.Fatal("no stream hub")
	}
	connect := func(env ui.Req) *wire {
		w := &wire{}
		c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(owner).ID(), Kind: stream.KindSession,
			Session: "s1", Journal: journal{make(chan event.Record)}, Principal: owner, Env: env, Writer: w})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return w
	}
	shown := connect(ui.Req{Lang: "en", Side: "t2"})
	bare := connect(ui.Req{Lang: "en"})
	stay(t, shown, 5*side.Poll, func() bool { return len(shown.panels()) > 0 }, "an unchanged state was drawn again")

	if rec := open("c.md", ""); rec.Code != http.StatusSeeOther {
		t.Fatalf("open c.md: %d", rec.Code)
	}
	waitUntil(t, shown, "the redraw for the new tab", func() bool {
		p := shown.panels()
		return len(p) == 1 && strings.Contains(p[0], `hx-swap-oob="true"`) && strings.Contains(p[0], `data-tab="t3"`) &&
			strings.Contains(p[0], `aria-current="page">b.md`)
	})

	other, err := side.Open(bg, openDB(t, path))
	if err != nil {
		t.Fatal(err)
	}
	if err := other.SetLayout(bg, owner, "s1", true, []side.Place{{ID: "t1"}, {ID: "t2"}, {ID: "t3", Pane: 1}}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, shown, "the redraw for another process's split", func() bool {
		p := shown.panels()
		return len(p) == 2 && strings.Contains(p[1], "side-split") && strings.Contains(p[1], `data-pane="1"`)
	})
	stay(t, shown, 5*side.Poll, func() bool { return len(shown.panels()) != 2 }, "an unchanged state was drawn again")
	if n := len(bare.panels()); n != 0 {
		t.Errorf("a page without the side panel was given one %d times", n)
	}
}

// waitUntil checks cond, a fact about what the hub wrote to w, at once and
// after each write to w, failing when it does not hold within 5 seconds.
func waitUntil(t *testing.T, w *wire, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		wrote := w.next()
		if cond() {
			return
		}
		select {
		case <-wrote:
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// stay fails when cond, a fact about what the hub wrote to w, turns true
// within d: it is checked at once and after each write to w.
func stay(t *testing.T, w *wire, d time.Duration, cond func() bool, what string) {
	t.Helper()
	end := time.After(d)
	for {
		wrote := w.next()
		if cond() {
			t.Fatal(what)
		}
		select {
		case <-wrote:
		case <-end:
			return
		}
	}
}

var screenView = ui.Register[string]("side_test/screen",
	template.Must(kit.Template("side_test-screen").Parse(`{{define "side_test/screen"}}<pre>{{.}}</pre>{{end}}`)))

// TestTheToggleAndAnAgentScreenFollow: an agent's terminal (a kind's marked
// tab with a Rev) that begins while a page shows no panel redraws that page's
// header toggle, marked and opening on it, without opening the panel; with
// the tab shown, new output (a new Rev) redraws its body alone, and the end
// of the terminal takes the mark away again (DH-ADR-UISIDE-7).
func TestTheToggleAndAnAgentScreenFollow(t *testing.T) {
	old := side.Poll
	side.Poll = 20 * time.Millisecond
	t.Cleanup(func() { side.Poll = old })
	root, _, _, _, _ := mount(t)
	sf, err := side.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	running, screen, rev := false, "first output", "1"
	set := func(r bool, sc, rv string) { mu.Lock(); running, screen, rev = r, sc, rv; mu.Unlock() }
	f, err := root.Apply("agents", func(c *cordis.Context) error {
		return sf.Kinds.Register(c, side.Kind{Name: "agent", Title: msg.SideKindFile, Claim: func(a string) bool { return strings.HasPrefix(a, "agent:") },
			Body: func(context.Context, ui.Req, session.ID, string) (ui.SafeHTML, error) {
				mu.Lock()
				defer mu.Unlock()
				return screenView.HTML(ui.Req{Lang: "en"}, screen)
			},
			Tabs: func(context.Context, access.Principal, session.ID) []side.Tab {
				mu.Lock()
				defer mu.Unlock()
				if !running {
					return nil
				}
				return []side.Tab{{ID: "agent:1", Addr: "agent:1", Mark: true, Rev: rev}}
			}})
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	hub, ok := stream.Key.Lookup(root)
	if !ok {
		t.Fatal("no stream hub")
	}
	connect := func(env ui.Req) *wire {
		w := &wire{}
		c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(owner).ID(), Kind: stream.KindSession,
			Session: "s1", Journal: journal{make(chan event.Record)}, Principal: owner, Env: env, Writer: w})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return w
	}
	bare := connect(ui.Req{Lang: "en"})
	stay(t, bare, 5*side.Poll, func() bool { return len(bare.views(`id="side-toggle"`)) > 0 }, "an unchanged toggle was drawn again")

	set(true, "first output", "1")
	waitUntil(t, bare, "the marked toggle", func() bool {
		v := bare.views(`id="side-toggle"`)
		return len(v) == 1 && strings.Contains(v[0], `data-mark="agent-terminal"`) && strings.Contains(v[0], `hx-swap-oob="true"`) &&
			strings.Contains(v[0], `href="/sessions/s1?side=agent%3A1"`)
	})
	if n := len(bare.panels()); n != 0 {
		t.Errorf("a page without the side panel was given one %d times", n)
	}

	shown := connect(ui.Req{Lang: "en", Side: "agent:1"})
	stay(t, shown, 5*side.Poll, func() bool { return len(shown.views(`id="side-live-agent-1"`)) > 0 }, "an unchanged screen was drawn again")
	set(true, "later output", "2")
	waitUntil(t, shown, "the screen's later output", func() bool {
		v := shown.views(`id="side-live-agent-1"`)
		return len(v) == 1 && strings.Contains(v[0], "later output") && strings.Contains(v[0], `hx-swap-oob="true"`)
	})
	if n := len(shown.panels()); n != 0 {
		t.Errorf("new output redrew the whole panel %d times", n)
	}

	set(false, "", "")
	waitUntil(t, bare, "the toggle without its mark", func() bool {
		v := bare.views(`id="side-toggle"`)
		return len(v) == 2 && !strings.Contains(v[1], "data-mark") && strings.Contains(v[1], `href="/sessions/s1?side=t1"`)
	})
}

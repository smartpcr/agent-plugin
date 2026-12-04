package side_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/side"
)

// wire is a stream's browser end: what the hub wrote.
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
	stay(t, 5*side.Poll, func() bool { return len(shown.panels()) > 0 }, "an unchanged state was drawn again")

	if rec := open("c.md", ""); rec.Code != http.StatusSeeOther {
		t.Fatalf("open c.md: %d", rec.Code)
	}
	waitUntil(t, "the redraw for the new tab", func() bool {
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
	waitUntil(t, "the redraw for another process's split", func() bool {
		p := shown.panels()
		return len(p) == 2 && strings.Contains(p[1], "side-split") && strings.Contains(p[1], `data-pane="1"`)
	})
	stay(t, 5*side.Poll, func() bool { return len(shown.panels()) != 2 }, "an unchanged state was drawn again")
	if n := len(bare.panels()); n != 0 {
		t.Errorf("a page without the side panel was given one %d times", n)
	}
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// stay fails when cond turns true within d.
func stay(t *testing.T, d time.Duration, cond func() bool, what string) {
	t.Helper()
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if cond() {
			t.Fatal(what)
		}
	}
}

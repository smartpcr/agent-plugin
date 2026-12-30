package shell_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// wire is an in-memory stream body.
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

// shellEvents are the data of the shell events written so far, in order.
func (w *wire) shellEvents() []string {
	w.mu.Lock()
	text := w.buf.String()
	w.mu.Unlock()
	var out []string
	for _, block := range strings.Split(text, "\n\n") {
		if !strings.HasPrefix(block, "event: "+stream.EventShell+"\n") {
			continue
		}
		var data []string
		for _, line := range strings.Split(block, "\n") {
			if d, ok := strings.CutPrefix(line, "data: "); ok {
				data = append(data, d)
			}
		}
		out = append(out, strings.Join(data, "\n"))
	}
	return out
}

// lastOf is the last shell event that fills the element id, "" when none has.
func lastOf(evs []string, id string) string {
	for i := len(evs) - 1; i >= 0; i-- {
		if strings.HasPrefix(evs[i], `<div id="`+id+`" hx-swap-oob="innerHTML"`) {
			return evs[i]
		}
	}
	return ""
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-tick.C
	}
}

// never fails t if cond holds at any check during d: a negative window that keeps
// its full length but ends early on a violation.
func never(t *testing.T, d time.Duration, cond func() bool, what string) {
	t.Helper()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(d); ; <-tick.C {
		if cond() {
			t.Fatal(what)
		}
		if time.Now().After(end) {
			return
		}
	}
}

// journal is a session journal that never delivers and stays open.
type journal struct{ ch chan event.Record }

func (j journal) Events() <-chan event.Record { return j.ch }
func (j journal) Err() error                  { return nil }
func (j journal) Close()                      {}

// A stream receives the shell's regions as shell events when it opens; a
// contribution loaded and then unloaded each change Epoch and are redrawn on the
// open stream, drawn for the stream's language and session, the keyed aside for
// the stream's side tab; a closed stream's listener stops writing (Stage 3.3).
//
//dsh:test DH-T-UICORE-8
func TestShellEventsFollowTheEpoch(t *testing.T) {
	root := testkit.Tree(t)
	s := shell.New()
	hub := stream.New()
	f, err := root.Apply("shell", func(ctx *cordis.Context) error {
		for _, r := range []shell.Region{{Name: shell.RegionNotices, Kind: shell.List}, {Name: shell.RegionNav, Kind: shell.List},
			{Name: shell.RegionHeader, Kind: shell.List}, {Name: shell.RegionAside, Kind: shell.Keyed}} {
			if err := s.Declare(ctx, r); err != nil {
				return err
			}
		}
		return hub.Register(ctx, shell.Source(s, nil))
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(access.OwnerPrincipal()).ID(),
		Kind: stream.KindSession, Session: "s1", Journal: journal{make(chan event.Record)},
		Principal: access.OwnerPrincipal(), Env: ui.Req{Lang: "zh", Side: "files"}, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	waitFor(t, "the baseline", func() bool {
		evs := w.shellEvents()
		return lastOf(evs, "shell-notices") != "" && lastOf(evs, "nav") != "" && lastOf(evs, "shell-header") != "" && lastOf(evs, "aside") != ""
	})
	if nav := lastOf(w.shellEvents(), "nav"); nav != `<div id="nav" hx-swap-oob="innerHTML" data-shell-epoch="4"></div>` {
		t.Fatalf("baseline #nav = %q", nav)
	}

	link := func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
		return mark(rq.Lang + "/" + sc.Session), nil
	}
	cf, err := root.Apply("contribution", func(ctx *cordis.Context) error {
		return s.Contribute(ctx, shell.Contribution{Region: shell.RegionNav, ID: "link", Render: link})
	})
	if err != nil || cf.Wait() != nil {
		t.Fatal(err, cf.Wait())
	}
	waitFor(t, "the contribution", func() bool { return strings.Contains(lastOf(w.shellEvents(), "nav"), "zh/s1") })
	if nav := lastOf(w.shellEvents(), "nav"); !strings.Contains(nav, `data-shell-epoch="5"`) {
		t.Errorf("#nav after the contribution = %q, want epoch 5", nav)
	}

	cf.Dispose()
	waitFor(t, "the removal", func() bool {
		nav := lastOf(w.shellEvents(), "nav")
		return strings.Contains(nav, `data-shell-epoch="6"`) && !strings.Contains(nav, "zh/s1")
	})

	side := func(_ context.Context, rq ui.Req, sc shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
		return mark(sc.Key + ":" + rq.Lang + "/" + sc.Session), nil
	}
	af, err := root.Apply("aside", func(ctx *cordis.Context) error {
		for _, key := range []string{"files", "other"} {
			if err := s.Contribute(ctx, shell.Contribution{Region: shell.RegionAside, ID: key, Key: key, Render: side}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || af.Wait() != nil {
		t.Fatal(err, af.Wait())
	}
	waitFor(t, "the aside", func() bool { return strings.Contains(lastOf(w.shellEvents(), "aside"), "files:zh/s1") })
	if aside := lastOf(w.shellEvents(), "aside"); strings.Contains(aside, "other") || !strings.Contains(aside, `data-shell-epoch="8"`) {
		t.Errorf("#aside = %q, want only the side tab files at epoch 8", aside)
	}

	c.Close()
	<-c.Done()
	before := len(w.shellEvents())
	gf, err := root.Apply("after close", func(ctx *cordis.Context) error {
		return s.Contribute(ctx, shell.Contribution{Region: shell.RegionNav, ID: "late", Render: link})
	})
	if err != nil || gf.Wait() != nil {
		t.Fatal(err, gf.Wait())
	}
	never(t, 50*time.Millisecond, func() bool { return len(w.shellEvents()) != before },
		"a closed stream got more shell events")
	if after := len(w.shellEvents()); after != before {
		t.Errorf("a closed stream got %d more shell events", after-before)
	}
}

package prefs_test

import (
	"context"
	"html/template"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

var widthView = ui.Register[string]("prefs.test.width",
	template.Must(ui.Template("prefs.test").Parse(`{{define "prefs.test.width"}}width={{.}}{{end}}`)))

// sseWire is an in-memory stream body.
type sseWire struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *sseWire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *sseWire) Flush() error { return nil }

// lastNav is the data of the last shell event that fills #nav, "" when none has.
func (w *sseWire) lastNav() string {
	w.mu.Lock()
	text := w.buf.String()
	w.mu.Unlock()
	last := ""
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
		if ev := strings.Join(data, "\n"); strings.HasPrefix(ev, `<div id="nav" hx-swap-oob="innerHTML"`) {
			last = ev
		}
	}
	return last
}

type idle struct{ ch chan event.Record }

func (j idle) Events() <-chan event.Record { return j.ch }
func (idle) Err() error                    { return nil }
func (idle) Close()                        {}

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

// A value set through a typed handle redraws an open stream's #nav through the
// shell source, drawn for the stream's principal: the owner's Set shows its new
// width; another principal's Set redraws the region but the owner's stream keeps
// the owner's value.
//
//dsh:test DH-T-UICORE-9
func TestASetRedrawsTheShellStream(t *testing.T) {
	root, sh, hub := testkit.Tree(t), shell.New(), stream.New()
	db := openDB(t, temphome.New(t).DB())
	if _, err := kv.DBKey.Provide(root, kv.DB(db)); err != nil {
		t.Fatal(err)
	}
	if _, err := shell.Key.Provide(root, sh); err != nil {
		t.Fatal(err)
	}
	apply := func(name string, body func(*cordis.Context) error, inject ...string) {
		t.Helper()
		f, err := root.Apply(name, body, inject...)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	apply("shell", func(c *cordis.Context) error {
		if err := sh.Declare(c, shell.Region{Name: shell.RegionNav, Kind: shell.List}); err != nil {
			return err
		}
		return hub.Register(c, shell.Source(sh, nil))
	})
	f, err := root.Use(prefs.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	var width prefs.Pref[int]
	apply("owner", func(c *cordis.Context) error {
		var err error
		if width, err = prefs.Declare(c, "pane.nav.width", 240); err != nil {
			return err
		}
		return sh.Contribute(c, shell.Contribution{Region: shell.RegionNav, ID: "width",
			Render: func(ctx context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
				who := access.Principal{Kind: rq.Principal.Kind, ID: rq.Principal.ID}
				return widthView.HTML(rq, strconv.Itoa(width.Get(ctx, who)))
			}})
	}, prefs.Key.Name())

	owner, guest := access.OwnerPrincipal(), access.Principal{Kind: "guest", ID: "g1"}
	w := &sseWire{}
	c, err := hub.Connect(bg, stream.Request{Tab: hub.NewTab(owner).ID(), Kind: stream.KindSession, Session: "s1",
		Journal: idle{make(chan event.Record)}, Principal: owner,
		Env: ui.Req{Lang: "en", Principal: ui.Principal{Kind: owner.Kind, ID: owner.ID}}, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	waitFor(t, "the baseline #nav", func() bool { return strings.Contains(w.lastNav(), "width=240") })

	if err := width.Set(bg, owner, 280); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the owner's redraw", func() bool { return strings.Contains(w.lastNav(), "width=280") })
	before := w.lastNav()
	if err := width.SetForm(bg, guest, url.Values{"value": {"500"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the redraw after the guest's Set", func() bool { return w.lastNav() != before })
	if nav := w.lastNav(); !strings.Contains(nav, "width=280") || strings.Contains(nav, "width=500") {
		t.Errorf("the owner's #nav after the guest's Set = %q, want width=280", nav)
	}
}

// Close stops a memory store's change reports as it does a database store's: a
// Set after Close still stores but tells OnChange nothing.
func TestCloseStopsMemoryReports(t *testing.T) {
	var mu sync.Mutex
	var told []string
	s := prefs.NewMemory(prefs.OnChange(func(name string) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, name)
	}))
	width := must(prefs.Define(s, "pane.nav.width", 240))(t)
	who := access.OwnerPrincipal()
	if err := width.Set(bg, who, 260); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := width.Set(bg, who, 280); err != nil {
		t.Fatal(err)
	}
	if err := width.SetForm(bg, who, url.Values{"value": {"300"}}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 1 || told[0] != "pane.nav.width" {
		t.Errorf("OnChange was told %q, want only the Set before Close", told)
	}
	if got := width.Get(bg, who); got != 300 {
		t.Errorf("width = %d after Close, want 300", got)
	}
}

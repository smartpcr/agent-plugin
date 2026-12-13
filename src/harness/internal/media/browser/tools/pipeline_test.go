package tools_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/fake"
	browsertools "github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
)

// memLog is an in-memory event log for a tool batch.
type memLog struct {
	mu  sync.Mutex
	evs []event.Event
}

func (l *memLog) Append(_ context.Context, d event.Draft) (event.Receipt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	seq := event.Seq(len(l.evs) + 1)
	rec, err := d.Stamp(seq, int64(seq))
	if err != nil {
		return event.Receipt{}, err
	}
	l.evs = append(l.evs, event.Of(rec))
	return event.Receipt{Seq: seq}, nil
}

func (l *memLog) Flush(context.Context) (event.Offset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return event.Seq(len(l.evs)), nil
}

// mount is the browser.tools component on a real tool service, with whichever
// of the browser service, attachment store and model catalogue are given; it
// returns a function that runs one call through the pipeline.
func mount(t *testing.T, seam browser.Service, store *attachments.Store, cat *llm.Catalogue) func(route vocab.RouteID, name string, args any) htools.Result {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	svc := core.NewWith(root, scope.NewTable(root), core.Config{})
	htools.Key.Provide(root, svc)
	if seam != nil {
		browser.Key.Provide(root, seam)
	}
	if store != nil {
		attachments.Key.Provide(root, store)
	}
	if cat != nil {
		llm.CatalogueKey.Provide(root, cat)
	}
	f, err := root.Use(browsertools.Component, cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if it := browsertools.Item(); it.Name != browsertools.Name || it.Component == nil {
		t.Fatalf("item %+v", it)
	}
	return func(route vocab.RouteID, name string, args any) htools.Result {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		v, err := svc.Resolve(t.Context(), htools.Target{Agent: agent.Ref{Session: "s1", Incarnation: 1}, Model: agent.ModelSelection{Route: route}})
		if err != nil {
			t.Fatal(err)
		}
		defer v.Release()
		out, err := svc.ExecuteBatch(t.Context(), htools.Batch{View: v, Log: &memLog{},
			Calls: []htools.CallRequest{{ID: "c1", Name: name, Arguments: string(raw)}}})
		if err != nil {
			t.Fatal(err)
		}
		return out.Results[0]
	}
}

func newStore(t *testing.T) *attachments.Store {
	t.Helper()
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	store, err := attachments.New(blobs, attachments.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return store
}

type step struct {
	name  string
	args  any
	isErr bool
	want  string
}

// Every tool, run through the tool pipeline, reports what it delivered, and
// each fails with the browser's error, or refuses an invalid action.
func TestToolsThroughThePipeline(t *testing.T) {
	seam, _ := browser.New(browser.Options{})
	release, _ := seam.Register(&fake.Provider{Start: "https://a.example/", Sites: map[string]fake.Site{
		"https://a.example/": {Title: "A", Refs: []string{"e1"}, Links: map[string]string{"e1": "https://b.example/"}},
		"https://b.example/": {Title: "B", Refs: []string{"e2"}},
	}})
	t.Cleanup(release)
	call := mount(t, seam, nil, nil)
	for i, s := range []step{
		{browser.ToolSnapshot, map[string]any{}, false, "Refs: e1"},
		{browser.ToolClick, map[string]any{"ref": "e1"}, false, "Clicked ref e1."},
		{browser.ToolNavigate, map[string]any{"url": "https://a.example/"}, false, "shows https://a.example/"},
		{browser.ToolNavigate, map[string]any{"url": "https://missing.example/"}, true, ""},
		{browser.ToolTabs, map[string]any{"action": "new"}, false, "2 tab(s)"},
		{browser.ToolTabs, map[string]any{"action": "list"}, false, "(active)"},
		{browser.ToolTabs, map[string]any{"action": "zap"}, true, "is not list, new, select or close"},
		{browser.ToolTabs, map[string]any{"action": "select", "tab": "nope"}, true, ""},
		{browser.ToolSnapshot, map[string]any{"tab": "nope"}, true, ""},
		{browser.ToolScreenshot, map[string]any{}, true, "does not accept image input"},
		{browser.ToolClick, map[string]any{"x": 3, "y": 4}, false, "point (3, 4)"},
		{browser.ToolClick, map[string]any{"tab": "nope", "ref": "e1"}, true, ""},
		{browser.ToolType, map[string]any{"text": "hé"}, false, "Typed 2 character(s)"},
		{browser.ToolType, map[string]any{"tab": "nope", "text": "x"}, true, ""},
		{browser.ToolPressKey, map[string]any{"key": "Enter"}, false, "Pressed Enter."},
		{browser.ToolPressKey, map[string]any{"tab": "nope", "key": "Enter"}, true, ""},
		{browser.ToolScroll, map[string]any{"dy": 5}, false, "Scrolled by (0, 5)."},
		{browser.ToolScroll, map[string]any{"tab": "nope", "dy": 5}, true, ""},
		{browser.ToolWaitFor, map[string]any{"text": "A"}, false, `condition on "A" held`},
		{browser.ToolWaitFor, map[string]any{"text": "A", "timeout_ms": 60000}, false, `condition on "A" held`},
		{browser.ToolWaitFor, map[string]any{"tab": "nope", "text": "A"}, true, ""},
	} {
		res := call("v/text", s.name, s.args)
		if res.IsError != s.isErr || !strings.Contains(res.Text, s.want) {
			t.Errorf("%d %s %v: error %v %q", i, s.name, s.args, res.IsError, res.Text)
		}
	}
}

// With no browser service every tool answers browser/unavailable; a
// screenshot needs an image model and a mounted attachment store, and fails
// with the browser's error.
func TestUnavailableAndScreenshotRefusals(t *testing.T) {
	none := mount(t, nil, nil, nil)
	args := map[string]map[string]any{browser.ToolNavigate: {"url": "https://a.example/"}, browser.ToolTabs: {"action": "list"},
		browser.ToolType: {"text": "x"}, browser.ToolPressKey: {"key": "k"}, browser.ToolWaitFor: {"text": "x"}}
	for _, name := range browser.ToolNames {
		in := args[name]
		if in == nil {
			in = map[string]any{}
		}
		if res := none("v/eyes", name, in); !res.IsError ||
			!strings.Contains(res.Text, "no browser.service component is loaded") {
			t.Errorf("%s with no service: %q", name, res.Text)
		}
	}
	cat, err := llm.NewCatalogue("v/eyes",
		llm.Entry{ID: "v/eyes", Route: "v", Model: "eyes", Wire: llm.WireOpenAIChat, DisplayName: "Eyes", ContextWindow: 1000,
			Images: llm.ImageBudget{MaxImages: 8, MaxBytes: 1 << 20, MaxEdge: 32}})
	if err != nil {
		t.Fatal(err)
	}
	seam, _ := browser.New(browser.Options{})
	release, _ := seam.Register(&fake.Provider{Start: "https://a.example/", Sites: map[string]fake.Site{"https://a.example/": {Title: "A"}}})
	t.Cleanup(release)
	noStore := mount(t, seam, nil, cat)
	for _, c := range []struct {
		call  func(vocab.RouteID, string, any) htools.Result
		route vocab.RouteID
		in    map[string]any
		want  string
	}{
		{noStore, "v/eyes", map[string]any{}, "no attachment store is mounted"},
		{noStore, "v/unknown", map[string]any{}, "does not accept image input"},
		{noStore, "", map[string]any{}, "does not accept image input"},
		{mount(t, seam, newStore(t), nil), "v/eyes", map[string]any{}, "does not accept image input"},
		{mount(t, seam, newStore(t), cat), "v/eyes", map[string]any{"tab": "nope"}, ""},
	} {
		if res := c.call(c.route, browser.ToolScreenshot, c.in); !res.IsError || !strings.Contains(res.Text, c.want) {
			t.Errorf("screenshot on %q %v: %v %q", c.route, c.in, res.IsError, res.Text)
		}
	}
	// A screenshot within a small edge budget is admitted and kept.
	ok := mount(t, seam, newStore(t), cat)("v/eyes", browser.ToolScreenshot, map[string]any{"full_page": true})
	if ok.IsError || len(ok.Parts) != 2 || ok.Parts[1].Image == nil || !strings.Contains(ok.Text, "Screenshot (32x") {
		t.Fatalf("screenshot: %v %q %+v", ok.IsError, ok.Text, ok.Parts)
	}
}

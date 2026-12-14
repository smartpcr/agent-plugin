package tools_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/fake"
	browsertools "github.com/smartpcr/agent-plugin/src/harness/internal/media/browser/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// view is a step view resolved for one model route.
type view struct{ route vocab.RouteID }

func (v view) Target() htools.Target {
	return htools.Target{Model: agent.ModelSelection{Route: v.route}}
}
func (view) Tools() []*htools.Declaration                               { return nil }
func (view) Lookup(string) (*htools.Declaration, bool)                  { return nil, false }
func (view) Release()                                                   {}
func (view) Append(context.Context, event.Draft) (event.Receipt, error) { return event.Receipt{}, nil }
func (view) Flush(context.Context) (event.Offset, error)                { return 0, nil }

func run(route vocab.RouteID) htools.Run {
	r := htools.Run{CallID: "c1", Agent: agent.Ref{Session: "s1", Incarnation: 1}}
	return r.WithDisclosure(view{route}, view{route})
}

// The catalogue is the nine names the seam declares, each exclusive and in the
// browser namespace the website subject is reserved to.
func TestCatalogueIsNineExclusiveTools(t *testing.T) {
	ds := browsertools.New(browsertools.Options{}).Declarations()
	if len(ds) != len(browser.ToolNames) {
		t.Fatalf("%d tools", len(ds))
	}
	for i, d := range ds {
		if err := d.Err(); err != nil {
			t.Fatal(err)
		}
		if d.Name() != browser.ToolNames[i] || !strings.HasPrefix(d.Name(), htools.BrowserToolPrefix) {
			t.Fatalf("tool %d is %s, want %s", i, d.Name(), browser.ToolNames[i])
		}
		if !d.Classify(json.RawMessage(`{}`)).IsExclusive() {
			t.Fatalf("%s is not exclusive", d.Name())
		}
	}
}

// earlier is a journal whose sessions all had a browser before.
type earlier struct{}

func (earlier) Record(context.Context, agent.Ref, browser.StateRecord) error { return nil }
func (earlier) Recorded(context.Context, agent.Ref) (bool, error)            { return true, nil }

// browser_snapshot says when the snapshot stopped at the node bound, and only
// then, so that the model does not take a missing element to be absent.
//
//dsh:test DH-T-MEDIA-12
func TestSnapshotMarksTruncation(t *testing.T) {
	for _, c := range []struct {
		max int
		cut bool
	}{{2, true}, {0, false}} {
		seam, _ := browser.New(browser.Options{Config: browser.Config{SnapshotMaxNodes: c.max}})
		release, _ := seam.Register(&fake.Provider{Start: "https://a.example/",
			Sites: map[string]fake.Site{"https://a.example/": {Title: "A", Refs: []string{"e1", "e2", "e3"}}}})
		set := browsertools.New(browsertools.Options{Service: func() (browser.Service, bool) { return seam, true }})
		res, err := set.Snapshot(t.Context(), browsertools.SnapshotIn{}, run("v/text"))
		release()
		if err != nil {
			t.Fatal(err)
		}
		out := res.Parts[len(res.Parts)-1].Text.Text
		if strings.Contains(out, browsertools.TruncatedNotice) != c.cut || strings.Contains(out, "e3") == c.cut {
			t.Fatalf("snapshotMaxNodes %d: %q", c.max, out)
		}
	}
}

// A screenshot is stored as an attachment and returned as an image part by
// reference; a model that takes no images gets a refusal instead. The first
// result of a browser that replaced an earlier one says so, once.
func TestScreenshotIsAnAttachment(t *testing.T) {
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
	cat, err := llm.NewCatalogue("v/eyes",
		llm.Entry{ID: "v/eyes", Route: "v", Model: "eyes", Wire: llm.WireOpenAIChat, DisplayName: "Eyes", ContextWindow: 1000,
			Images: llm.ImageBudget{MaxImages: 8, MaxBytes: 1 << 20, MaxEdge: 2048}},
		llm.Entry{ID: "v/text", Route: "v", Model: "text", Wire: llm.WireOpenAIChat, DisplayName: "Text", ContextWindow: 1000},
		llm.Entry{ID: "v/tiny", Route: "v", Model: "tiny", Wire: llm.WireOpenAIChat, DisplayName: "Tiny", ContextWindow: 1000,
			Images: llm.ImageBudget{MaxImages: 8, MaxBytes: 16, MaxEdge: 2048}})
	if err != nil {
		t.Fatal(err)
	}
	seam, _ := browser.New(browser.Options{Journal: earlier{}})
	release, _ := seam.Register(&fake.Provider{Sites: map[string]fake.Site{"https://a.example/": {Title: "A"}}, Start: "https://a.example/"})
	t.Cleanup(release)
	set := browsertools.New(browsertools.Options{
		Service:   func() (browser.Service, bool) { return seam, true },
		Store:     func() (*attachments.Store, bool) { return store, true },
		Catalogue: func() *llm.Catalogue { return cat },
	})
	c, err := set.Screenshot(t.Context(), browsertools.ScreenshotIn{}, run("v/eyes"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Parts) != 3 || c.Parts[0].Text == nil || c.Parts[0].Text.Text != browser.ResetNotice {
		t.Fatalf("the first result has no reset notice: %+v", c.Parts)
	}
	if c, err = set.Screenshot(t.Context(), browsertools.ScreenshotIn{}, run("v/eyes")); err != nil {
		t.Fatal(err)
	}
	if len(c.Parts) != 2 || c.Parts[1].Image == nil || c.Parts[1].Image.MediaType != "image/png" ||
		!strings.Contains(c.Parts[0].Text.Text, "64x40") {
		t.Fatalf("parts %+v", c.Parts)
	}
	if _, err := set.Screenshot(t.Context(), browsertools.ScreenshotIn{}, run("v/text")); err == nil ||
		!strings.Contains(err.Error(), "does not accept image input") {
		t.Fatalf("screenshot for a text model: %v", err)
	}
	// The byte budget is a hard bound, not only what admission aims for.
	if _, err := set.Screenshot(t.Context(), browsertools.ScreenshotIn{}, run("v/tiny")); err == nil ||
		!strings.Contains(err.Error(), "over this model's 16") {
		t.Fatalf("screenshot over the byte budget: %v", err)
	}
}

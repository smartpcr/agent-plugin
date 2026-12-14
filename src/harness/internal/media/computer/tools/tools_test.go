package tools_test

import (
	"context"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer/fake"
	computertools "github.com/smartpcr/agent-plugin/src/harness/internal/media/computer/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var run = htools.Run{CallID: "c1", Agent: agent.Ref{Session: "s1", Incarnation: 1}}

// handlers calls every tool's handler once with the same app and window.
func handlers(set *computertools.Set) map[string]func(context.Context) error {
	ok := func(_ any, err error) error { return err }
	return map[string]func(context.Context) error{
		computer.ToolListApps: func(c context.Context) error { return ok(set.ListApps(c, computertools.ListAppsIn{}, run)) },
		computer.ToolListWindows: func(c context.Context) error {
			return ok(set.ListWindows(c, computertools.AppIn{App: "1"}, run))
		},
		computer.ToolSnapshot: func(c context.Context) error {
			return ok(set.Snapshot(c, computertools.WindowIn{App: "1", Window: "w1"}, run))
		},
		computer.ToolScreenshot: func(c context.Context) error {
			return ok(set.Screenshot(c, computertools.WindowIn{App: "1", Window: "w1"}, run))
		},
		computer.ToolClick: func(c context.Context) error {
			return ok(set.Click(c, computertools.ClickIn{App: "1", Window: "w1", X: 1, Y: 1}, run))
		},
		computer.ToolType: func(c context.Context) error {
			return ok(set.Type(c, computertools.TypeIn{App: "1", Window: "w1", Text: "hi"}, run))
		},
		computer.ToolKey: func(c context.Context) error {
			return ok(set.Key(c, computertools.KeyIn{App: "1", Window: "w1", Keys: "Enter"}, run))
		},
		computer.ToolScroll: func(c context.Context) error {
			return ok(set.Scroll(c, computertools.ScrollIn{App: "1", Window: "w1", DY: 3}, run))
		},
	}
}

// Given the computer seam with no provider registered (or no service at all),
// when a computer tool is called, then it fails with computer/unavailable and
// the fixed sentence naming the missing provider and the x.computermcp entry.
//
//dsh:test DH-T-MEDIA-13
func TestNoProviderSaysWhatIsMissing(t *testing.T) {
	seam, err := computer.New(computer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	for name, svc := range map[string]func() (computer.Service, bool){
		"empty slot": func() (computer.Service, bool) { return seam, true },
		"no service": func() (computer.Service, bool) { return nil, false },
	} {
		h := handlers(computertools.New(computertools.Options{Service: svc}))
		if len(h) != len(computer.ToolNames) {
			t.Fatalf("%d handlers, want %d", len(h), len(computer.ToolNames))
		}
		for tool, call := range h {
			err := call(t.Context())
			msg := ""
			if err != nil {
				msg = err.Error()
			}
			if herr.Kind(err) != computer.ReasonUnavailable || !strings.Contains(msg, "no computer-use provider is installed") ||
				!strings.Contains(msg, "x.computermcp") || !strings.Contains(msg, "do not try to control the desktop by other means") {
				t.Errorf("%s, %s: %v", name, tool, err)
			}
		}
	}
}

// The eight declarations are valid, carry the catalogue's names in order and
// are exclusive; with a provider, input results report delivery, not effect.
func TestDeclarationsAndDelivery(t *testing.T) {
	seam, _ := computer.New(computer.Options{})
	p := &fake.Provider{Running: []computer.App{{ID: "1", Name: "TextEdit", Identity: "com.apple.TextEdit"}},
		Listed: map[computer.AppID][]computer.Window{"1": {{ID: "w1"}}}}
	release, err := seam.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	set := computertools.New(computertools.Options{Service: func() (computer.Service, bool) { return seam, true }})
	for i, d := range set.Declarations() {
		if d.Err() != nil || d.Name() != computer.ToolNames[i] || !d.Classify([]byte(`{"app":"1","window":"w1"}`)).IsExclusive() {
			t.Errorf("declaration %d %s: %v", i, d.Name(), d.Err())
		}
	}
	if out, err := set.ListApps(t.Context(), computertools.ListAppsIn{}, run); err != nil || !strings.Contains(out, "com.apple.TextEdit") {
		t.Fatalf("list apps %q %v", out, err)
	}
	if _, err := set.ListWindows(t.Context(), computertools.AppIn{App: "1"}, run); err != nil {
		t.Fatal(err)
	}
	out, err := set.Click(t.Context(), computertools.ClickIn{App: "1", Window: "w1", X: 2, Y: 3}, run)
	if err != nil || !strings.Contains(out, "Delivered") || !strings.Contains(out, "says nothing of its effect") {
		t.Fatalf("click %q %v", out, err)
	}
	if _, err := set.Screenshot(t.Context(), computertools.WindowIn{App: "1", Window: "w1"}, run); err == nil ||
		!strings.Contains(err.Error(), "does not accept image input") {
		t.Fatalf("a screenshot with no model catalogue: %v", err)
	}
}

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

// A screenshot is stored as an attachment, within the step's model's image
// budget, and returned as an image part by reference; a model that takes no
// images, or whose byte budget the admitted image exceeds, gets a refusal.
func TestScreenshotHonoursTheModelsImageBudget(t *testing.T) {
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
	seam, _ := computer.New(computer.Options{})
	p := &fake.Provider{Running: []computer.App{{ID: "1", Name: "TextEdit", Identity: "com.apple.TextEdit"}},
		Listed: map[computer.AppID][]computer.Window{"1": {{ID: "w1"}}}}
	release, err := seam.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	set := computertools.New(computertools.Options{
		Service:   func() (computer.Service, bool) { return seam, true },
		Store:     func() (*attachments.Store, bool) { return store, true },
		Catalogue: func() *llm.Catalogue { return cat },
	})
	at := func(route vocab.RouteID) htools.Run { return run.WithDisclosure(view{route}, view{route}) }
	if _, err := set.ListApps(t.Context(), computertools.ListAppsIn{}, run); err != nil {
		t.Fatal(err)
	}
	if _, err := set.ListWindows(t.Context(), computertools.AppIn{App: "1"}, run); err != nil {
		t.Fatal(err)
	}
	in := computertools.WindowIn{App: "1", Window: "w1"}
	c, err := set.Screenshot(t.Context(), in, at("v/eyes"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Parts) != 2 || c.Parts[1].Image == nil || c.Parts[1].Image.MediaType != "image/png" ||
		!strings.Contains(c.Parts[0].Text.Text, "64x40") {
		t.Fatalf("parts %+v", c.Parts)
	}
	if _, err := set.Screenshot(t.Context(), in, at("v/text")); herr.Kind(err) != herr.Reason(htools.CodeInvalidArguments) ||
		!strings.Contains(err.Error(), "does not accept image input") {
		t.Fatalf("screenshot for a text model: %v", err)
	}
	if _, err := set.Screenshot(t.Context(), in, at("v/tiny")); err == nil || !strings.Contains(err.Error(), "over this model's 16") {
		t.Fatalf("screenshot over the byte budget: %v", err)
	}
	if n := strings.Count(strings.Join(p.Calls(), "\n"), "screenshot"); n != 2 {
		t.Fatalf("the provider took %d screenshots; want 2 (the text model is refused first)", n)
	}
}

// A screenshot refused for a local reason (no image input, no attachment
// store) takes no desktop lease, so another session is not made busy.
func TestRefusedScreenshotLeavesTheDesktopFree(t *testing.T) {
	cat, err := llm.NewCatalogue("v/eyes",
		llm.Entry{ID: "v/eyes", Route: "v", Model: "eyes", Wire: llm.WireOpenAIChat, DisplayName: "Eyes", ContextWindow: 1000,
			Images: llm.ImageBudget{MaxImages: 8, MaxBytes: 1 << 20, MaxEdge: 2048}})
	if err != nil {
		t.Fatal(err)
	}
	in := computertools.WindowIn{App: "1", Window: "w1"}
	other := htools.Run{CallID: "c2", Agent: agent.Ref{Session: "s2", Incarnation: 1}}
	for name, c := range map[string]struct {
		cat  func() *llm.Catalogue
		run  htools.Run
		kind herr.Reason
	}{
		"no image input": {nil, run, herr.Reason(htools.CodeInvalidArguments)},
		"no store":       {func() *llm.Catalogue { return cat }, run.WithDisclosure(view{"v/eyes"}, view{"v/eyes"}), computer.ReasonUnsupported},
	} {
		seam, _ := computer.New(computer.Options{})
		release, err := seam.Register(&fake.Provider{Running: []computer.App{{ID: "1", Name: "TextEdit", Identity: "com.apple.TextEdit"}}})
		if err != nil {
			t.Fatal(err)
		}
		set := computertools.New(computertools.Options{Service: func() (computer.Service, bool) { return seam, true }, Catalogue: c.cat})
		if _, err := set.Screenshot(t.Context(), in, c.run); herr.Kind(err) != c.kind {
			t.Errorf("%s: screenshot %v, want %v", name, err, c.kind)
		}
		if h := seam.Status().LeaseHolder; h != "" {
			t.Errorf("%s: the refused screenshot left the lease with %s", name, h)
		}
		if _, err := set.ListApps(t.Context(), computertools.ListAppsIn{}, other); err != nil {
			t.Errorf("%s: another session after the refusal: %v", name, err)
		}
		release()
	}
}

// pointed is the fake provider recording the targets of clicks.
type pointed struct {
	*fake.Provider
	got []computer.Target
}

func (p *pointed) Click(ctx context.Context, w computer.WindowRef, t computer.Target) error {
	p.got = append(p.got, t)
	return p.Provider.Click(ctx, w, t)
}

// A point is scaled by the ratio of the image the provider produced to the
// image stored for the model: a 64x40 screenshot stored at 32x20 for a model
// whose longest edge is 32 doubles a click's point; a ref is passed unchanged.
//
//dsh:test DH-T-XCUA-3
func TestPointScaledToTheProvidersImage(t *testing.T) {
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
	cat, err := llm.NewCatalogue("v/small", llm.Entry{ID: "v/small", Route: "v", Model: "small", Wire: llm.WireOpenAIChat,
		DisplayName: "Small", ContextWindow: 1000, Images: llm.ImageBudget{MaxImages: 8, MaxBytes: 1 << 20, MaxEdge: 32}})
	if err != nil {
		t.Fatal(err)
	}
	seam, _ := computer.New(computer.Options{Config: computer.Config{PreGrantedApps: []string{"com.apple.TextEdit"}}})
	p := &pointed{Provider: &fake.Provider{Running: []computer.App{{ID: "1", Name: "TextEdit", Identity: "com.apple.TextEdit"}},
		Listed: map[computer.AppID][]computer.Window{"1": {{ID: "w1"}}}}}
	release, err := seam.Register(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	set := computertools.New(computertools.Options{
		Service:   func() (computer.Service, bool) { return seam, true },
		Store:     func() (*attachments.Store, bool) { return store, true },
		Catalogue: func() *llm.Catalogue { return cat },
	})
	r := run.WithDisclosure(view{"v/small"}, view{"v/small"})
	if _, err := set.ListApps(t.Context(), computertools.ListAppsIn{}, r); err != nil {
		t.Fatal(err)
	}
	if _, err := set.ListWindows(t.Context(), computertools.AppIn{App: "1"}, r); err != nil {
		t.Fatal(err)
	}
	if _, err := set.Click(t.Context(), computertools.ClickIn{App: "1", Window: "w1", X: 10, Y: 5}, r); err != nil {
		t.Fatal(err)
	}
	c, err := set.Screenshot(t.Context(), computertools.WindowIn{App: "1", Window: "w1"}, r)
	if err != nil || !strings.Contains(c.Parts[0].Text.Text, "32x20") {
		t.Fatalf("screenshot %+v, %v", c.Parts, err)
	}
	if _, err := set.Click(t.Context(), computertools.ClickIn{App: "1", Window: "w1", X: 10, Y: 5}, r); err != nil {
		t.Fatal(err)
	}
	if len(p.got) != 2 || p.got[0].X != 10 || p.got[0].Y != 5 || p.got[1].X != 20 || p.got[1].Y != 10 {
		t.Fatalf("click targets %+v; want (10,5) before the screenshot, (20,10) after", p.got)
	}
}

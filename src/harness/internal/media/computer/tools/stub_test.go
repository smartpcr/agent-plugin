package tools_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	computertools "github.com/smartpcr/agent-plugin/src/harness/internal/media/computer/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
)

var errBoom = errors.New("boom")

// stubDesktop answers every call with err, and lists apps.
type stubDesktop struct {
	apps []computer.App
	shot []byte
	err  error
}

func (d *stubDesktop) Apps(context.Context) ([]computer.App, error) { return d.apps, d.err }
func (d *stubDesktop) Windows(context.Context, computer.AppID) ([]computer.Window, error) {
	return []computer.Window{{ID: "w1", Title: "Doc", Width: 3, Height: 4}}, d.err
}
func (d *stubDesktop) Snapshot(context.Context, computer.WindowRef, computer.SnapshotOptions) (computer.Tree, error) {
	return computer.Tree{Text: "tree"}, d.err
}
func (d *stubDesktop) Screenshot(context.Context, computer.WindowRef) (computer.Image, error) {
	return computer.Image{MIME: "image/png", Data: d.shot}, d.err
}
func (d *stubDesktop) Click(context.Context, computer.WindowRef, computer.Target) error { return d.err }
func (d *stubDesktop) Type(context.Context, computer.WindowRef, computer.Target, string) error {
	return d.err
}
func (d *stubDesktop) Key(context.Context, computer.WindowRef, string) error { return d.err }
func (d *stubDesktop) Scroll(context.Context, computer.WindowRef, computer.Target, int, int) error {
	return d.err
}

// stubService hands out d, or fails For with forErr; its slot is always filled.
type stubService struct {
	d      *stubDesktop
	forErr error
}

func (s stubService) Register(computer.Provider) (func(), error) { return func() {}, nil }
func (s stubService) Status() computer.Status                    { return computer.Status{} }
func (s stubService) For(context.Context, agent.Ref) (computer.Desktop, error) {
	if s.forErr != nil {
		return nil, s.forErr
	}
	return s.d, nil
}

func over(s computer.Service) *computertools.Set {
	return computertools.New(computertools.Options{Service: func() (computer.Service, bool) { return s, true }})
}

// Results describe what the provider answered; a provider's error is returned
// as is, and an input cancelled mid-call says its delivery is unknown.
func TestHandlersOverAStubDesktop(t *testing.T) {
	d := &stubDesktop{apps: []computer.App{{ID: "1", Name: "Term", Identity: "t", Kind: computer.KindTerminal}}}
	set := over(stubService{d: d})
	ctx := t.Context()
	if out, err := set.ListApps(ctx, computertools.ListAppsIn{}, run); err != nil || !strings.Contains(out, "[terminal: refused unless") {
		t.Errorf("list apps %q %v", out, err)
	}
	if out, err := set.ListWindows(ctx, computertools.AppIn{App: "1"}, run); err != nil || out != "w1: \"Doc\" 3x4\n" {
		t.Errorf("list windows %q %v", out, err)
	}
	if out, err := set.Snapshot(ctx, computertools.WindowIn{App: "1", Window: "w1"}, run); err != nil || out != "tree" {
		t.Errorf("snapshot %q %v", out, err)
	}
	for what, out := range map[string]func() (string, error){
		"the text": func() (string, error) {
			return set.Type(ctx, computertools.TypeIn{App: "1", Window: "w1", Text: "x"}, run)
		},
		"the keys Enter": func() (string, error) {
			return set.Key(ctx, computertools.KeyIn{App: "1", Window: "w1", Keys: "Enter"}, run)
		},
		"the scroll": func() (string, error) {
			return set.Scroll(ctx, computertools.ScrollIn{App: "1", Window: "w1", DY: 1}, run)
		},
	} {
		if s, err := out(); err != nil || !strings.Contains(s, "Delivered "+what+" to window w1 of 1") {
			t.Errorf("%s: %q %v", what, s, err)
		}
	}
	d.err = errBoom
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for tool, call := range handlers(set) {
		if tool == computer.ToolScreenshot {
			continue
		}
		if err := call(ctx); !errors.Is(err, errBoom) || strings.Contains(err.Error(), "cancelled") {
			t.Errorf("%s: %v", tool, err)
		}
		input := tool == computer.ToolClick || tool == computer.ToolType || tool == computer.ToolKey || tool == computer.ToolScroll
		if err := call(cancelled); !errors.Is(err, errBoom) || input != strings.Contains(err.Error(), "may or may not have been delivered") {
			t.Errorf("%s cancelled: %v", tool, err)
		}
	}
	for _, o := range []computertools.Options{{}, {Service: func() (computer.Service, bool) { return nil, true }}} {
		if _, err := computertools.New(o).ListApps(ctx, computertools.ListAppsIn{}, run); err == nil || !strings.Contains(err.Error(), computer.NoProvider) {
			t.Errorf("no service: %v", err)
		}
	}
}

// A screenshot fails with the lease's, the provider's or admission's error, and
// is refused when the catalogue is gone.
func TestScreenshotFailures(t *testing.T) {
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
	cat, err := llm.NewCatalogue("v/eyes", llm.Entry{ID: "v/eyes", Route: "v", Model: "eyes", Wire: llm.WireOpenAIChat,
		DisplayName: "Eyes", ContextWindow: 1000, Images: llm.ImageBudget{MaxImages: 8, MaxBytes: 1 << 20, MaxEdge: 2048}})
	if err != nil {
		t.Fatal(err)
	}
	eyes := run.WithDisclosure(view{"v/eyes"}, view{"v/eyes"})
	for name, c := range map[string]struct {
		svc  stubService
		cat  *llm.Catalogue
		want string
	}{
		"lease":        {stubService{forErr: errBoom}, cat, "boom"},
		"provider":     {stubService{d: &stubDesktop{err: errBoom}}, cat, "boom"},
		"not an image": {stubService{d: &stubDesktop{shot: []byte("not an image")}}, cat, ""},
		"no catalogue": {stubService{d: &stubDesktop{}}, nil, "does not accept image input"},
	} {
		set := computertools.New(computertools.Options{
			Service:   func() (computer.Service, bool) { return c.svc, true },
			Store:     func() (*attachments.Store, bool) { return store, true },
			Catalogue: func() *llm.Catalogue { return c.cat },
		})
		if _, err := set.Screenshot(t.Context(), computertools.WindowIn{App: "1", Window: "w1"}, eyes); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// computer.tools registers the eight tools in the registry and its section.
func TestComponentRegistersTheTools(t *testing.T) {
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	item := computertools.Item()
	for _, u := range []struct {
		c   *cordis.Component
		cfg any
	}{{scope.Component, cordis.None{}}, {core.Component, cordis.None{}}, {prompt.Component, prompt.Config{}}, {item.Component, cordis.None{}}} {
		f, err := root.Use(u.c, u.cfg)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatalf("%s: %v", u.c.Name(), err)
		}
	}
	var reg htools.Service
	g, err := root.Inject([]string{htools.Key.Name()}, func(c *cordis.Context) (err error) {
		reg, err = htools.Key.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil || item.Name != computertools.Name {
		t.Fatalf("inject %v, item %q", err, item.Name)
	}
	names := map[string]bool{}
	for _, e := range reg.Catalogue() {
		names[e.Name] = true
	}
	for _, n := range computer.ToolNames {
		if !names[n] {
			t.Errorf("%s is not registered", n)
		}
	}
}

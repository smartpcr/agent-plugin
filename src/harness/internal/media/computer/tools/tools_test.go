package tools_test

import (
	"context"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer/fake"
	computertools "github.com/smartpcr/agent-plugin/src/harness/internal/media/computer/tools"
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
	if _, err := set.Screenshot(t.Context(), computertools.WindowIn{App: "1", Window: "w1"}, run); herr.Kind(err) != computer.ReasonUnsupported {
		t.Fatalf("a screenshot with no attachment store: %v", err)
	}
}

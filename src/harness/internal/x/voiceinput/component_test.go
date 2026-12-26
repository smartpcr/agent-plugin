package voiceinput_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/voiceinput"
)

// Mounted, the entry seats the control in a session's composer.controls (none
// for a composer of no session) and allows the page the microphone; both go with
// the entry.
func TestMountedEntrySeatsTheControlAndAllowsTheMicrophone(t *testing.T) {
	reg, err := core.New(core.Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	routes := web.New(web.Config{}, web.Options{Resolver: anySession{}, Origin: func() string { return "http://dsh.test" },
		Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true }})
	sh := shell.New(shell.WithRoutes(routes))
	root := testkit.Tree(t)
	deps, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, routes); err != nil {
			return err
		}
		if _, err := shell.Key.Provide(ctx, sh); err != nil {
			return err
		}
		if _, err := speech.Key.Provide(ctx, speech.Service(reg)); err != nil {
			return err
		}
		if _, err := composer.Key.Provide(ctx, composer.NewMemory()); err != nil {
			return err
		}
		return composer.DeclareControls(ctx, sh)
	})
	if err != nil || deps.Wait() != nil {
		t.Fatal(err, deps.Wait())
	}
	seen := func(session string) (control, microphone bool) {
		t.Helper()
		h := sh.RenderRegion(t.Context(), ui.Req{Lang: "en"}, composer.RegionControls, shell.Scope{Session: session}, ui.SafeHTML{})
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://dsh.test/", nil))
		return strings.Contains(h.String(), `data-owner="x.voice-input"`), strings.Contains(rec.Header().Get("Permissions-Policy"), "microphone=(self)")
	}
	f, err := root.Use(voiceinput.Component, voiceinput.Config{})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	if control, microphone := seen("s1"); !control || !microphone {
		t.Errorf("mounted: control %t, microphone %t, want both", control, microphone)
	}
	if control, _ := seen(""); control {
		t.Error("a composer of no session has the control")
	}
	// The island drawn bare holds nothing: the element comes with its attributes.
	if bare, err := voiceinput.Island().Fallback(t.Context(), ui.Req{Lang: "en"}, shell.Scope{Session: "s1"}); err != nil || !bare.IsZero() {
		t.Errorf("the bare island is %q (%v), want nothing", bare, err)
	}
	// A second entry is refused, and the first keeps the control and the microphone.
	if second, err := root.Use(voiceinput.Component, voiceinput.Config{}); err == nil && second.Wait() == nil {
		t.Error("a second entry mounted")
	}
	if control, microphone := seen("s1"); !control || !microphone {
		t.Errorf("after a refused second entry: control %t, microphone %t, want both", control, microphone)
	}
	f.Dispose()
	if control, microphone := seen("s1"); control || microphone {
		t.Errorf("removed: control %t, microphone %t, want neither", control, microphone)
	}
}

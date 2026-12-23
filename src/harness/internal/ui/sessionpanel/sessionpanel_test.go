package sessionpanel_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

// sessions resolves s1; any other session is unknown.
type sessions struct{}

func (sessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s1" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// serve answers sessionpanel.Route(d) as the owner.
func serve(t *testing.T, d sessionpanel.Deps) *httptest.Server {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: sessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{access.OwnerPrincipal()}, true }})
	f, err := r.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, sessionpanel.Routes(d)...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv
}

func get(t *testing.T, srv *httptest.Server, path, lang string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("HX-Request", "true")
	if lang != "" {
		req.Header.Set("Accept-Language", lang)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func local() sessionpanel.Deps {
	return sessionpanel.Deps{
		Folder: func(context.Context, session.ID) (string, error) { return "/home/ada/src/<dsh>", nil },
		World:  func() string { return "" },
		Mode:   func(context.Context, session.ID) (sandbox.Mode, error) { return sandbox.WorkspaceWrite, nil },
	}
}

// TestPanelGoldenHasNoOpenIn is TC-31 (DH-T-UISIDE-18): the session panel of a
// local session draws the Environment rows folder, world and mode, equals the
// committed golden, and carries no "open in" control or route: that is a
// section ui/openin contributes to the page's panel, for the owner only.
func TestPanelGoldenHasNoOpenIn(t *testing.T) {
	srv := serve(t, local())
	code, body := get(t, srv, "/sessions/s1/panel", "en")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	golden.Assert(t, "sidepanel", body)
	low := strings.ToLower(body)
	for _, banned := range []string{"open in", "open-in", "openin", "openpath", "/open"} {
		if strings.Contains(low, banned) {
			t.Errorf("the panel carries %q:\n%s", banned, body)
		}
	}
	for _, want := range []string{`data-row="folder"`, `data-row="world"`, `data-row="mode"`, "/home/ada/src/&lt;dsh&gt;", "This machine", "Workspace write", " popover "} {
		if !strings.Contains(body, want) {
			t.Errorf("the panel lacks %q:\n%s", want, body)
		}
	}
	if code, _ := get(t, srv, "/sessions/s1/panel/open-in", "en"); code != http.StatusNotFound {
		t.Errorf("an open-in address under the panel answers %d, want 404", code)
	}
}

// TestPanelFactsAndOmission: an SSH world is named, an unknown mode is shown as
// its value, a fact that fails is left out, and a section with no row is not
// drawn at all.
func TestPanelFactsAndOmission(t *testing.T) {
	ssh := sessionpanel.Deps{
		Folder: func(context.Context, session.ID) (string, error) { return "", errors.New("gone") },
		World:  func() string { return "build-box" },
		Mode:   func(context.Context, session.ID) (sandbox.Mode, error) { return "custom", nil },
	}
	p := ssh.Build(context.Background(), ui.Req{}, "s1")
	if len(p.Sections) != 1 || len(p.Sections[0].Rows) != 2 {
		t.Fatalf("sections %+v, want environment with world and mode", p.Sections)
	}
	_, body := get(t, serve(t, ssh), "/sessions/s1/panel", "zh")
	for _, want := range []string{"SSH 主机 build-box", ">custom<", "环境"} {
		if !strings.Contains(body, want) {
			t.Errorf("the panel lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `data-row="folder"`) {
		t.Errorf("a folder that cannot be read is drawn:\n%s", body)
	}

	empty := sessionpanel.Deps{Mode: func(context.Context, session.ID) (sandbox.Mode, error) { return "", errors.New("no resolver") }}
	if p := empty.Build(context.Background(), ui.Req{}, "s1"); len(p.Sections) != 0 {
		t.Errorf("an empty Environment section is kept: %+v", p.Sections)
	}
	_, body = get(t, serve(t, empty), "/sessions/s1/panel", "en")
	if strings.Contains(body, "<section") {
		t.Errorf("an empty section is drawn:\n%s", body)
	}
}

// TestPanelRefusesUnknownSession: the route is on the session, so an unknown
// one is not drawn.
func TestPanelRefusesUnknownSession(t *testing.T) {
	if code, _ := get(t, serve(t, local()), "/sessions/nope/panel", "en"); code == http.StatusOK {
		t.Errorf("an unknown session's panel answers 200")
	}
}

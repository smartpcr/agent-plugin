package scenario

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// panelPeer admits every request as the owner.
type panelPeer struct{}

func (panelPeer) ID() string                  { return "p1" }
func (panelPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (panelPeer) Context() context.Context    { return context.Background() }
func (panelPeer) FormToken() string           { return "form-p1" }

// panelSessions resolves one session id; any other is unknown.
type panelSessions struct{ id string }

func (r panelSessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != r.id {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

// ServeSessionPanel serves ui/sessionpanel's routes over the real host/web, as
// the owner, for the one local session sid in folder in workspace-write mode;
// every other session id is unknown. A scenario draws the panel this way
// without importing the host or ui packages (the scenarioimport rule,
// DH-D-UTIL-8). The returned stop closes the server and disposes the routes,
// in that order; it is nil when err is not.
func ServeSessionPanel(sid, folder string) (srv *httptest.Server, stop func(), err error) {
	var cleanups []func()
	release := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	}
	defer func() {
		if err != nil {
			release()
		}
	}()
	root := cordis.New()
	root.Loggers().ClearExporters()
	cleanups = append(cleanups, root.Dispose)
	deps := sessionpanel.Deps{
		Folder: func(context.Context, session.ID) (string, error) { return folder, nil },
		World:  func() string { return "" },
		Mode:   func(context.Context, session.ID) (sandbox.Mode, error) { return sandbox.WorkspaceWrite, nil },
	}
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: panelSessions{sid},
		Peer: func(*http.Request) (listen.Peer, bool) { return panelPeer{}, true }})
	f, err := root.Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, sessionpanel.Routes(deps)...)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	cleanups = append(cleanups, f.Dispose)
	if err := f.Wait(); err != nil {
		return nil, nil, err
	}
	srv = httptest.NewServer(routes)
	cleanups = append(cleanups, srv.Close)
	origin = srv.URL
	return srv, release, nil
}

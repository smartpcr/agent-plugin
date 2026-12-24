package preview

import (
	"errors"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/entries"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/side"
)

// Name is the component's catalogue name.
const Name = "ui.preview"

var errNoWorkdir = errors.New("ui/preview: no working-directory service")

// Component is ui.preview: it registers Routes on host.web, reading the file
// reader, the office service and the working directories of its tree on each
// request, so a build without office.service previews office documents as
// unavailable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	hub, err := stream.Key.Get(ctx)
	if err != nil {
		return err
	}
	d := Deps{
		Files:  func() (*wsfiles.Service, bool) { return wsfiles.Key.Lookup(ctx) },
		Office: func() (office.Service, bool) { return office.Key.Lookup(ctx) },
		Dir: func(id session.ID) (string, error) {
			dirs, ok := workdir.Key.Lookup(ctx)
			if !ok {
				return "", errNoWorkdir
			}
			a, err := dirs.Access(id)
			if err != nil {
				return "", err
			}
			return a.Path()
		},
		Beside: func(sid string) string {
			if sf, ok := side.Key.Lookup(ctx); ok && sf != nil {
				return side.OpenPath(sid)
			}
			return ""
		},
		OpenIn: func(who ui.Principal, sid string) string { return entries.OpenInSlot(routes, who, sid) },
		Log:    ctx.Logger().Errorf,
	}
	_, err = routes.Handle(ctx, Routes(d)...)
	if err != nil {
		return err
	}
	return hub.Register(ctx, NewLive(d).Source())
}, cordis.WithInject(web.Key.Name(), stream.Key.Name()))

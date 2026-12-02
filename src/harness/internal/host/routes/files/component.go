package files

import (
	"errors"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
)

// Name is the component's catalogue name.
const Name = "host.routes.files"

var errNoWorkdir = errors.New("routes/files: no working-directory service")

// Component is host.routes.files: it registers Routes on the host.web table,
// reading the file reader and the working directories of its tree per request.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	routes, err := web.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = routes.Handle(ctx, Routes(Deps{
		Files: func() (*wsfiles.Service, bool) { return wsfiles.Key.Lookup(ctx) },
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
		Log: ctx.Logger().Errorf,
	})...)
	return err
}, cordis.WithInject(web.Key.Name()))

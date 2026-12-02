package observe

import (
	"context"
	"io"
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
)

// Name is the component's catalogue name.
const Name = "fs.observe"

// Key is the host's handle on the component's Service.
var Key = cordis.NewServiceKey[*Service]("fs.observe")

// Component is fs.observe (C97, DH-D-FS-5): it registers the fs.observations
// fold in the process's fold registry, records every observation of every live
// session of the session service (session.Key), and provides the policy as the
// operation service's Precondition, enforcing only when Config.Enabled. Like
// session.workdir it reads the disk through whichever provider is mounted under
// fs.Key at each call, so a restarted provider is used without reloading it.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := views.Key.Get(ctx)
	if err != nil {
		return err
	}
	ss, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	s, err := New(reg, ss, liveSeam{ctx}, cfg)
	if err != nil {
		return err
	}
	if err := s.Mount(ctx); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
}, cordis.WithInject(views.Key.Name(), session.Key.Name()))

// Item is the fs.observe catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name(), ops.PreconditionKey.Name()}}
}

// liveSeam is the Reader over the provider mounted under fs.Key at each call.
type liveSeam struct{ ctx *cordis.Context }

func (l liveSeam) seam() (fs.FS, error) {
	seam, ok := fs.Key.Lookup(l.ctx)
	if !ok {
		return nil, herr.Newf(fs.CodeIO, "observe: no filesystem seam is mounted (%s)", fs.Key.Name())
	}
	return seam, nil
}

func (l liveSeam) Stat(ctx context.Context, r fs.Ref) (fs.Info, error) {
	seam, err := l.seam()
	if err != nil {
		return fs.Info{}, err
	}
	return seam.Stat(ctx, r)
}

func (l liveSeam) Open(ctx context.Context, r fs.Ref) (io.ReadCloser, fs.Info, error) {
	seam, err := l.seam()
	if err != nil {
		return nil, fs.Info{}, err
	}
	return seam.Open(ctx, r)
}

package changes

import (
	"reflect"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// Name is the component's catalogue name.
const Name = "fs.changes"

// Key is the host's handle on the component's Recorder.
var Key = cordis.NewServiceKey[*Recorder](Name)

// Config is the component's configuration; it has no settings yet.
type Config struct{}

// Component is fs.changes (C97, DH-D-FS-9): it records every turn of every live
// session of the session service as workspace/changes, git found on the host's
// PATH and each start confined as a helper by the policy resolver and the
// sandbox seam. Without git, or when a git step fails, a turn is recorded from
// a manifest. A git turn's hunks go to the blob store of the launch's home
// (home.Key); without a home they are not kept.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ Config) error {
	ss, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	dirs, err := workdir.Key.Get(ctx)
	if err != nil {
		return err
	}
	res, err := sandbox.ResolverKey.Get(ctx)
	if err != nil {
		return err
	}
	seam, err := sandbox.ServiceKey.Get(ctx)
	if err != nil {
		return err
	}
	r := &Recorder{Resolver: res, Sandbox: seam}
	r.Git, r.GitErr = LookupGit()
	if l, ok := home.Key.Lookup(ctx); ok {
		if r.Blobs, err = blob.New(l); err != nil {
			return err
		}
	}
	if err := r.Mount(ctx, ss, dirs, ctx.Logger().Warnf); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, r)
	return err
}, cordis.WithInject(session.Key.Name(), workdir.Key.Name(), sandbox.ResolverKey.Name(), sandbox.ServiceKey.Name()))

// Item is the fs.changes catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config](), Provides: []string{Key.Name()}}
}

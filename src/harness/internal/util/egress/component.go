package egress

import (
	"github.com/smartpcr/agent-plugin/src/go/cordis"
)

// Name is the component's catalogue name.
const Name = "util.egress"

// Key is the egress service's key.
var Key = cordis.NewServiceKey[*Service]("egress")

// LaunchKey is the launch lookup boot provides on the root: the trusted view of
// the launch snapshot, which Resolve reads the proxy names through.
var LaunchKey = cordis.NewServiceKey[Lookup]("egress.launch")

// Component is util.egress: it resolves the service from the launch lookup with
// the operating system's proxy setting layered under it (WithSystemProxy over
// c.SystemProxy) and the Config it is given, warns once per refused proxy value
// and per system-setting diagnostic, provides it under Key, and closes its idle
// connections when its fiber unloads. An unreadable certificate file fails the
// load.
var Component = cordis.Define(Name, func(ctx *cordis.Context, c Config) error {
	lookup, _ := LaunchKey.Lookup(ctx)
	read := c.SystemProxy
	if read == nil {
		read = ReadSystemProxy
	}
	lookup, sysDiags := WithSystemProxy(lookup, read)
	s, diags, err := Resolve(lookup, c)
	if err != nil {
		return err
	}
	for _, d := range append(sysDiags, diags...) {
		ctx.Logger().Warnf("%s", d)
	}
	if _, err := ctx.Effect("egress service", func() (cordis.Disposer, error) {
		return func() error { s.CloseIdleConnections(); return nil }, nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, s)
	return err
})

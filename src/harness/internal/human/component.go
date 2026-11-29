package human

import "github.com/smartpcr/agent-plugin/src/go/cordis"

// Name is the catalogue name of Component.
const Name = "human.interactions"

// Component is human.interactions (interaction-credentials.md §6.1): it provides
// a fresh Registry under Key, the one place a pending item lives, for a profile
// whose carrier does not own one. cli.headless and wire.sdk provide their own
// registry; the web profile mounts this one, so its "ui" answerer (ui.interaction)
// has a registry to register on. Unloading it closes the registry: every pending
// item settles unavailable.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	reg := New()
	if _, err := ctx.Effect("human.interactions", func() (cordis.Disposer, error) {
		return func() error { reg.Close(); return nil }, nil
	}); err != nil {
		return err
	}
	_, err := Key.Provide(ctx, reg)
	return err
})

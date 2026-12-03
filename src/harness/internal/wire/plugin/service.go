package plugin

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
)

// Service runs a host's plugins (plugin.host, extensions.md §6.4): it owns each
// plugin's supervisor, gate and contributions.
type Service interface {
	// Plugins is the descriptor of every plugin it runs or holds, sorted by id.
	Plugins() []Descriptor
	// Run starts e's plugin for as long as owner is loaded: the returned effect
	// owns the process and everything the plugin added, and disposing it (or
	// unloading owner) removes them exactly once.
	Run(owner *cordis.Context, e Entry) (*cordis.EffectHandle, error)
	// Restart asks the plugin id for a fresh start with a fresh restart budget.
	Restart(ctx context.Context, id ID) error
}

// Key is the service key of plugin.host.
var Key = cordis.NewServiceKey[Service]("plugin")

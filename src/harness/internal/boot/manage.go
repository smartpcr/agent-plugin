package boot

import (
	"context"
	"io"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/config"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/expr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
)

// PluginManager is the plugins.Manager (DH-D-BOOT-9) a second process uses to
// change o's profile: a config.Service over the launch's stack without a loader,
// so each change is one checked write of the profile layer that a running host
// of the profile picks up on its next reload, and the host of the plugins is the
// local home's (inspection, the approved copy and an ownership-aware purge). It
// mounts no tree and starts no process; its restart bumps the entry's
// generation, which the running host's reload turns into a fresh start.
func PluginManager(ctx context.Context, o Options, onOperation func(plugins.Operation)) (*plugins.Manager, error) {
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	s := &State{Options: o}
	if err := (Real{}).Facts(ctx, s); err != nil {
		return nil, err
	}
	def, data := o.Profile, s.Data
	cat := o.Catalog
	if cat == nil {
		var err error
		if cat, err = builtin.Catalog(); err != nil {
			return nil, err
		}
	}
	scope := launch.Scope(s.Data, s.Env, secret.SecretShaped)
	scope.Views = cat.Views()
	ev, err := expr.New(scope)
	if err != nil {
		return nil, err
	}
	svc, err := config.NewService(config.ServiceOptions{
		Stack: func(read config.ReadFile) ([]loader.Layer, []loader.Issue, error) {
			launcher, err := launcherOps(def, data)
			if err != nil {
				return nil, nil, err
			}
			return profile.Stack(def, profile.Sources{Home: data.Home, Launcher: launcher, Read: profile.ReadFile(read)})
		},
		Catalog:    cat,
		Evaluator:  ev,
		TreeChecks: []config.TreeCheck{agentpreset.CheckTree(cat, ev), permission.CheckTree()},
		Required:   def.Required,
		Read:       layerReader(o.Request.ReadFile),
	})
	if err != nil {
		return nil, err
	}
	return plugins.New(svc, plugins.Local{Home: data.Home}, plugins.Options{Required: def.Required, OnOperation: onOperation}), nil
}

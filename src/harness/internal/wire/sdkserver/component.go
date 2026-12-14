package sdkserver

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/stdio"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// Name is the catalogue name of Component.
const Name = "wire.sdk"

// Config is wire.sdk's configuration.
type Config struct {
	// PermissionPresets serves a client's permissionMode through the mounted
	// permission.presets. Off by default (operator decision
	// sdk-serve-permission-presets): a layer opts in.
	PermissionPresets bool `json:"permissionPresets,omitempty"`
	// ClientTools accepts the tools an SDK client declares in initialize and
	// registers them for its sessions, every call put to approval
	// (DH-D-SDK-7). Off by default and in every shipped profile: a layer opts in.
	ClientTools bool `json:"clientTools,omitempty"`
}

// Component is wire.sdk (C49): the SDK server over the streams wire.stdio owns,
// one connection for the life of the fiber. initialize waits for the tree's ready;
// routes are checked against llm.runtime's, which it injects: it loads only once
// the runtime is provided, so no connection is served with unchecked routes. When the client's transport ends
// cleanly the owner asks the App to stop with InputClosed (status 0); when the
// connection fails (a framing error, a forwarding failure) the App is asked to stop
// with status Failed, so a broken connection never exits 0. It provides the
// interaction registry (human.Key) and the approval service (approval.Key), so a
// tool call a policy puts to approval reaches the client as approval/request, and
// registers the approval-policy prompt section on prompt.Key as cli.headless does.
// Disposing the fiber ends the connection and waits for it to close.
//
// Config.PermissionPresets opts the carrier into serving permission presets
// (a session/create or session/resume permissionMode, through a mounted
// permission.presets); it is off by default, and then every permissionMode is
// refused permission/unavailable whatever is mounted.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	reg, err := agent.Agents.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	owner, err := stdio.Key.Get(ctx)
	if err != nil {
		return err
	}
	rt, err := llm.RuntimeKey.Get(ctx)
	if err != nil {
		return err
	}
	// The carrier owns the human plane, as cli.headless does for its profile: the
	// interaction registry the server answers on the sdk channel, and the approval
	// service over it that the tool pipeline asks (approval.Key). human.Key, the
	// approval service and Options.Interactions must all be this one registry, or
	// a tools.Ask decision never reaches the client as approval/request.
	interactions := human.New()
	grants := approval.NewGrants()
	approvals := approval.New(approval.Config{Registry: interactions, Grants: grants, Sessions: sessions})
	if _, err := approvals.Bind(ctx, sessions); err != nil {
		return err
	}
	if _, err := grants.Bind(ctx, sessions); err != nil {
		return err
	}
	// The approval-policy prompt section, as cli.headless registers it, so the
	// model on this carrier sees the same policy and standing grants.
	ps, err := prompt.Key.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := approvals.RegisterPromptSection(ctx, ps); err != nil {
		return err
	}
	if _, err := human.Key.Provide(ctx, interactions); err != nil {
		return err
	}
	if _, err := approval.Key.Provide(ctx, approvals); err != nil {
		return err
	}
	// The command registry, as cli.headless provides it, so permission.presets
	// (which registers /permission there) loads on this profile too.
	scopes, err := scope.TableKey.Get(ctx)
	if err != nil {
		return err
	}
	if _, err := command.Key.Provide(ctx, command.NewRegistry(scopes)); err != nil {
		return err
	}
	if _, err := ctx.Effect("wire.sdk.interactions", func() (cordis.Disposer, error) {
		return func() error { interactions.Close(); return nil }, nil
	}); err != nil {
		return err
	}
	o := Options{Owner: ctx, Agents: reg, Sessions: sessions, Routes: rt, Info: protocol.Implementation{Name: "dsh"}, Interactions: interactions}
	// The catalogue and the attachment store are optional and looked up on each
	// request, as agent.driver reads the catalogue: one mounted after this
	// carrier, or replaced while it runs, is the one the next request sees.
	o.Catalogue = func() *llm.Catalogue {
		if cat, ok := llm.CatalogueKey.Lookup(ctx); ok {
			return cat
		}
		return nil
	}
	o.Attachments = func() *attachments.Store {
		if st, ok := attachments.Key.Lookup(ctx); ok {
			return st
		}
		return nil
	}
	// permission.presets injects the approval service this carrier provides,
	// so it loads after the carrier and is looked up on each request.
	o.PermissionsFrom = func() Permissions {
		if !cfg.PermissionPresets {
			return nil
		}
		if p, ok := permission.Key.Lookup(ctx); ok && p != nil {
			return p
		}
		return nil
	}
	o.Presets = func() *agentpreset.Registry {
		if p, ok := agentpreset.Key.Lookup(ctx); ok {
			return p
		}
		return nil
	}
	// Client-declared tools are registered in the mounted tool service, looked
	// up on each initialize and session; off unless the layer opts in.
	o.ClientTools = cfg.ClientTools
	o.Tools = func() tools.Service {
		if svc, ok := tools.Key.Lookup(ctx); ok {
			return svc
		}
		return nil
	}
	app, hasApp := launch.AppKey.Lookup(ctx)
	if hasApp {
		o.Ready = app.Ready()
	}
	srv, err := New(o)
	if err != nil {
		return err
	}
	// The carrier activates a due schedule's session (H-1); jobs.schedule
	// looks this up at each delivery, whichever of the two loaded first.
	if _, err := schedule.ActivatorKey.Provide(ctx, srv); err != nil {
		return err
	}
	_, err = ctx.Effect("wire.sdk.serve", func() (cordis.Disposer, error) {
		serve, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			err := srv.Serve(serve, owner.Input(), owner.Output(), jsonrpc.Options{})
			if serve.Err() != nil {
				return
			}
			if err == nil {
				owner.InputClosed()
				return
			}
			ctx.Logger().Warnf("wire.sdk: the connection failed: %v", err)
			// An ending the owner already reported (the input's read error, a
			// failed or stalled write) came first and keeps its status: Stop joins it.
			if hasApp {
				app.Stop(launch.Completed, output.Failed)
				return
			}
			owner.InputClosed()
		}()
		return func() error { cancel(); <-done; return nil }, nil
	})
	return err
}, cordis.WithInject(agent.Agents.Name(), session.Key.Name(), stdio.Key.Name(), llm.RuntimeKey.Name(), prompt.Key.Name(), scope.TableKey.Name()))

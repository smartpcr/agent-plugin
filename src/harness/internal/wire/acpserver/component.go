package acpserver

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/stdio"
)

// Name is the catalogue name of Component.
const Name = "wire.acp"

// Component is wire.acp (C143): the ACP agent over the streams wire.stdio owns,
// one connection for the life of the fiber. Its sessions are agents of the
// registry, owned by the fiber. The launch's admission (launch.Data.Status) is
// the status initialize and session/status report, so an acceptance-candidate
// boot reads as one to its client. When the client disconnects the owner asks
// the App to stop with InputClosed; a failed connection stops it Failed. It
// provides the interaction registry (human.Key) and the approval service
// (approval.Key), and registers the approval-policy prompt section on prompt.Key
// as wire.sdk does.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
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
	// The carrier owns the human plane, as wire.sdk does for its profile: human.Key
	// and the approval service share this one registry. Known gap (DH-D-SDK-9,
	// docs/harness/areas/sdk-acp-typert.md §10 "approvals are not yet forwarded
	// over ACP"): the server does not yet answer approvals over
	// session/request_permission, so with no answerer bound every approval-gated
	// tool call settles unavailable (fail closed) instead of reaching the client.
	interactions := human.New()
	grants := approval.NewGrants()
	approvals := approval.New(approval.Config{Registry: interactions, Grants: grants, Sessions: sessions})
	if _, err := approvals.Bind(ctx, sessions); err != nil {
		return err
	}
	if _, err := grants.Bind(ctx, sessions); err != nil {
		return err
	}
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
	if _, err := ctx.Effect("wire.acp.interactions", func() (cordis.Disposer, error) {
		return func() error { interactions.Close(); return nil }, nil
	}); err != nil {
		return err
	}
	o := Options{Owner: ctx, Agents: reg, Sessions: sessions}
	if d, ok := launch.DataKey.Lookup(ctx); ok {
		o.Status = d.Status
	}
	if cat, ok := llm.CatalogueKey.Lookup(ctx); ok && cat != nil {
		o.Window = func(r vocab.RouteID) int64 {
			if e, err := cat.Lookup(r); err == nil {
				return int64(e.ContextWindow)
			}
			return 0
		}
	}
	if st, ok := session.StoreKey.Lookup(ctx); ok && st != nil {
		o.Query = query.New(st)
	}
	srv, err := New(o)
	if err != nil {
		return err
	}
	app, hasApp := launch.AppKey.Lookup(ctx)
	_, err = ctx.Effect("wire.acp.serve", func() (cordis.Disposer, error) {
		serve, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			if hasApp {
				select {
				case <-app.Ready():
				case <-serve.Done():
					return
				}
			}
			err := srv.Serve(serve, acpwire.Info{Name: "dsh"}, owner.Input(), owner.Output())
			if serve.Err() != nil {
				return
			}
			if err == nil {
				owner.InputClosed()
				return
			}
			ctx.Logger().Warnf("wire.acp: the connection failed: %v", err)
			if hasApp {
				app.Stop(launch.Completed, output.Failed)
				return
			}
			owner.InputClosed()
		}()
		return func() error { cancel(); <-done; return srv.Close(context.Background()) }, nil
	})
	return err
}, cordis.WithInject(agent.Agents.Name(), stdio.Key.Name(), agentpreset.Key.Name(), session.Key.Name(), prompt.Key.Name()))

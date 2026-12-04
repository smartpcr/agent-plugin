package sdkserver_test

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/permission"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/sdkserver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/stdio"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The component injects llm.runtime: with the runtime provided only after the
// component is used, it serves nothing until then, and it then checks routes
// against that runtime. The driver's own runtime has route r/a; the late one has
// none, so session/create on r/a is refused CodeNoRoute. An optional lookup at
// load would have served with no route check and let the session start.
func TestComponentWaitsForTheRuntimeAndChecksRoutesAgainstIt(t *testing.T) {
	r := newRig(t)
	root := r.o.Owner
	serverIn, clientIn := io.Pipe()
	clientOut, serverOut := io.Pipe()
	t.Cleanup(func() { clientIn.Close(); serverOut.Close() })
	owner := must(stdio.Attach(stdio.Config{App: launch.NewApp()}, serverIn, serverOut))
	must(0, must(root.Apply("services", func(c *cordis.Context) error {
		if _, err := agent.Agents.Provide(c, r.reg); err != nil {
			return err
		}
		if _, err := session.Key.Provide(c, r.svc); err != nil {
			return err
		}
		// wire.sdk injects tools.prompt, where it registers the approval section.
		ps, err := prompt.New(c, scope.NewTable(c), prompt.Config{})
		if err != nil {
			return err
		}
		if _, err := prompt.Key.Provide(c, ps); err != nil {
			return err
		}
		_, err = stdio.Key.Provide(c, owner)
		return err
	})).Wait())
	fiber := must(root.Use(sdkserver.Component, sdkserver.Config{}))
	if err := fiber.Wait(); err != nil || fiber.State() != cordis.Pending {
		t.Fatalf("wire.sdk without llm.runtime settled %v (err %v), want pending", fiber.State(), err)
	}

	must(0, must(root.Apply("runtime", func(c *cordis.Context) error {
		_, err := llm.RuntimeKey.Provide(c, llm.New())
		return err
	})).Wait())
	if err := fiber.Wait(); err != nil || fiber.State() != cordis.Active {
		t.Fatalf("wire.sdk with llm.runtime settled %v (err %v), want active", fiber.State(), err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn := jsonrpc.Serve(ctx, clientOut, clientIn, jsonrpc.Options{})
	defer conn.Close()
	var init protocol.InitializeResult
	if err := conn.Call(ctx, protocol.InitializeMethod, protocol.InitializeParams{ProtocolVersions: []int{protocol.Version}, ClientInfo: protocol.Implementation{Name: "test", Version: "0"}}, &init); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	var created protocol.SessionCreateResult
	err := conn.Call(ctx, "session/create", protocol.SessionCreateParams{Model: &protocol.ModelRoute{Provider: string(route), Model: fakemodel.ModelName}}, &created)
	var rpcErr *jsonrpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Reason != string(vocab.CodeNoRoute) {
		t.Fatalf("session/create on a route the injected runtime lacks = %+v, %v; want %s", created, err, vocab.CodeNoRoute)
	}
}

// wire.sdk serves permission presets only when a layer opts in: with
// permission.presets mounted and permissionPresets off (the default), a
// permissionMode is refused permission/unavailable; opted in, it is applied.
func TestComponentServesPermissionPresetsOnlyWhenOptedIn(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  sdkserver.Config
		want sandbox.Mode // "" wants the refusal
	}{
		{"default off", sdkserver.Config{}, ""},
		{"opted in", sdkserver.Config{PermissionPresets: true}, sandbox.ReadOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			k := newKnobs()
			serverIn, clientIn := io.Pipe()
			clientOut, serverOut := io.Pipe()
			t.Cleanup(func() { clientIn.Close(); serverOut.Close() })
			owner := must(stdio.Attach(stdio.Config{App: launch.NewApp()}, serverIn, serverOut))
			must(0, must(r.o.Owner.Apply("services", func(c *cordis.Context) error {
				if _, err := agent.Agents.Provide(c, r.reg); err != nil {
					return err
				}
				if _, err := session.Key.Provide(c, r.svc); err != nil {
					return err
				}
				ps, err := prompt.New(c, scope.NewTable(c), prompt.Config{})
				if err != nil {
					return err
				}
				if _, err := prompt.Key.Provide(c, ps); err != nil {
					return err
				}
				if _, err := llm.RuntimeKey.Provide(c, r.o.Routes.(*llm.Runtime)); err != nil {
					return err
				}
				presets, err := permission.New(permission.DefaultConfig(), permission.Deps{Sessions: r.svc, Sandbox: k, Approval: k})
				if err != nil {
					return err
				}
				if _, err := permission.Key.Provide(c, presets); err != nil {
					return err
				}
				_, err = stdio.Key.Provide(c, owner)
				return err
			})).Wait())
			fiber := must(r.o.Owner.Use(sdkserver.Component, tc.cfg))
			if err := fiber.Wait(); err != nil || fiber.State() != cordis.Active {
				t.Fatalf("wire.sdk settled %v (err %v), want active", fiber.State(), err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			conn := jsonrpc.Serve(ctx, clientOut, clientIn, jsonrpc.Options{})
			defer conn.Close()
			var init protocol.InitializeResult
			if err := conn.Call(ctx, protocol.InitializeMethod, protocol.InitializeParams{ProtocolVersions: []int{protocol.Version}, ClientInfo: protocol.Implementation{Name: "test", Version: "0"}}, &init); err != nil {
				t.Fatalf("initialize: %v", err)
			}
			var created protocol.SessionCreateResult
			err := conn.Call(ctx, "session/create", protocol.SessionCreateParams{Model: &protocol.ModelRoute{Provider: string(route), Model: fakemodel.ModelName}, PermissionMode: permission.PresetReadOnly}, &created)
			if tc.want == "" {
				var rpcErr *jsonrpc.Error
				if !errors.As(err, &rpcErr) || rpcErr.Reason != string(sdkserver.ReasonPermissionUnavailable) {
					t.Fatalf("permissionMode with presets not opted in = %+v, %v; want %s", created, err, sdkserver.ReasonPermissionUnavailable)
				}
				return
			}
			if err != nil {
				t.Fatalf("permissionMode with presets opted in: %v", err)
			}
			if m := k.modeOf(t, string(created.SessionID)); m != tc.want {
				t.Fatalf("opted-in preset created mode %s, want %s", m, tc.want)
			}
		})
	}
}

package acpserver_test

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpserver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/stdio"
)

// wire.acp serves ACP on the streams wire.stdio owns and reports the launch's
// admission, as boot provides it in launch.Data, to its client: an
// acceptance-candidate boot reads as one in initialize and in session/status.
func TestComponentReportsTheLaunchStatus(t *testing.T) {
	root, reg, _ := newRegistry(t)
	serverIn, clientIn := io.Pipe()
	clientOut, serverOut := io.Pipe()
	t.Cleanup(func() { clientIn.Close(); serverOut.Close() })
	owner := must(stdio.Attach(stdio.Config{App: launch.NewApp()}, serverIn, serverOut))
	must(0, must(root.Apply("services", func(c *cordis.Context) error {
		if _, err := agent.Agents.Provide(c, reg); err != nil {
			return err
		}
		if _, err := launch.DataKey.Provide(c, launch.Data{Status: profile.StatusCandidate}); err != nil {
			return err
		}
		// wire.acp injects tools.prompt, where it registers the approval section.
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
	fiber := must(root.Use(acpserver.Component, cordis.None{}))
	if err := fiber.Wait(); err != nil || fiber.State() != cordis.Active {
		t.Fatalf("wire.acp settled %v (err %v), want active", fiber.State(), err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := acpwire.Dial(clientOut, clientIn, nil)
	init := must(c.Initialize(ctx))
	if init.Label != profile.StatusCandidate {
		t.Fatalf("initialize status = %q; want %s", init.Label, profile.StatusCandidate)
	}
	id := must(c.NewSession(ctx, t.TempDir()))
	if st := must(c.SessionStatus(ctx, id)); !st.Open || st.Label != profile.StatusCandidate {
		t.Fatalf("session/status = %+v; want open, %s", st, profile.StatusCandidate)
	}
}

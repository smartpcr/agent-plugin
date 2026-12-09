package cliaccount

import (
	"context"
	"fmt"
	"io"
	"os"
	"reflect"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// ComponentName is the catalogue name of the CLI-account service.
const ComponentName = "connector.cli"

// HelperKind is the sandbox helper kind of an account command.
const HelperKind = "connector.cli"

// Key is the service a compiled-in registrant registers its vendor CLI with.
var Key = cordis.NewServiceKey[*Service]("connector.cli")

// stopGrace is the wait between the rungs of an account command's stop.
const stopGrace = time.Second

// Component is connector.cli (DH-D-CONNECT-9): it provides Key, whose account
// commands run through the host starter (HostRunner). Its configuration is the
// default Limits, which a registration may override.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, cfg Limits) error {
	if cfg.CommandTimeout < 0 || cfg.InteractiveTimeout < 0 || cfg.MaxStdoutBytes < 0 {
		return herr.Newf(ReasonBadRegistration, "%s: a limit is negative", ComponentName)
	}
	_, err := Key.Provide(ctx, New(cfg, HostRunner(ctx)))
	return err
})

// Item is connector.cli's catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: ComponentName, Component: Component, Config: reflect.TypeFor[Limits](),
		Provides: []string{Key.Name()}}
}

// HostRunner starts each command through world/subprocess, confined: the
// policy scope's resolver issues for a HelperKind helper with network and the
// command's write roots, prepared by scope's sandbox seam. A missing resolver
// or seam refuses the command with sandbox/unavailable; nothing falls back to
// an unconfined start. The command gets the host's environment as BuildEnv
// passes it, with nothing added (DH-ADR-CONNECT-10). When ctx ends its tree is
// stopped.
func HostRunner(scope *cordis.Context) Runner {
	return func(ctx context.Context, c Command, stdout io.Writer) error {
		r, ok := sandbox.ResolverKey.Lookup(scope)
		if !ok {
			return herr.New(sandbox.CodeUnavailable, "no sandbox policy resolver is mounted")
		}
		p, err := r.ForHelper(ctx, sandbox.HelperRequest{Kind: HelperKind, Network: true, WriteRoots: c.WriteRoots})
		if err != nil {
			return err
		}
		seam, ok := sandbox.ServiceKey.Lookup(scope)
		if !ok {
			return herr.New(sandbox.CodeUnavailable, "no sandbox seam is mounted, so a CLI account command cannot start")
		}
		plan, err := seam.Prepare(ctx, p, c.Argv)
		if err != nil {
			return err
		}
		proc, err := subprocess.Start(ctx, subprocess.Spec{
			Argv: c.Argv, Env: subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{}),
			Stdout: stdout, Grace: stopGrace, Drain: stopGrace, Launch: plan,
		})
		if err != nil {
			return err
		}
		werr := proc.Wait()
		_ = proc.Stop(context.WithoutCancel(ctx), nil)
		if werr != nil {
			return werr
		}
		if code := proc.ExitCode(); code != 0 {
			return fmt.Errorf("exit code %d", code)
		}
		return nil
	}
}

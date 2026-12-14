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
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	shtools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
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
// commands run through the host starter (HostRunner). While the prompt service
// is provided it adds the registered CLIs' paths as runtime context, and while
// the tool registry is provided it hints at the path after a shell command
// that called a registered CLI by its bare name and that the shell could not
// find. Its configuration is
// the default Limits, which a registration may override.
var Component = cordis.Define(ComponentName, func(ctx *cordis.Context, cfg Limits) error {
	if cfg.CommandTimeout < 0 || cfg.InteractiveTimeout < 0 || cfg.MaxStdoutBytes < 0 {
		return herr.Newf(ReasonBadRegistration, "%s: a limit is negative", ComponentName)
	}
	s := New(cfg, HostRunner(ctx))
	if _, err := Key.Provide(ctx, s); err != nil {
		return err
	}
	if _, err := ctx.Inject([]string{prompt.Key.Name()}, func(c *cordis.Context) error {
		ps, err := prompt.Key.Get(c)
		if err != nil {
			return err
		}
		_, err = ps.Context(c, prompt.RuntimeContext{Name: ComponentName, Order: prompt.OrderEnvironment,
			Func: func(prompt.Input) (string, bool, error) {
				var ds []shellexec.Dialect
				if r, ok := shellexec.Key.Lookup(ctx); ok {
					ds = r.Dialects()
				}
				text := s.RuntimeText(ds)
				return text, text != "", nil
			}})
		return err
	}); err != nil {
		return err
	}
	_, err := ctx.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) error {
		ts, err := tools.Key.Get(c)
		if err != nil {
			return err
		}
		_, err = ts.Shape(c, ComponentName, s.shape)
		return err
	})
	return err
})

// shape appends Hint to a bash or pwsh result whose shell could not find the
// command's program.
func (s *Service) shape(c tools.Call, o tools.Outcome) tools.PostDecision {
	var d shellexec.Dialect
	switch c.Name() {
	case shtools.BashName:
		d = shellexec.Bash
	case shtools.PwshName:
		d = shellexec.Pwsh
	default:
		return tools.Accept()
	}
	r, ok := o.Value.(shtools.Result)
	if !ok {
		return tools.Accept()
	}
	if h := s.Hint(d, r.Command, r.ExitCode, r.Stderr.Tail); h != "" {
		return tools.AppendNotice(h)
	}
	return tools.Accept()
}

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
		// Wait covers the direct child only; Stop confirms the whole tree is
		// gone, and a tree it cannot confirm keeps the CLI's next command out.
		if serr := proc.Stop(context.WithoutCancel(ctx), nil); serr != nil {
			return &Unconfirmed{Err: serr, Retry: func(ctx context.Context) error { return proc.Stop(ctx, nil) }}
		}
		if werr != nil {
			return werr
		}
		if code := proc.ExitCode(); code != 0 {
			return fmt.Errorf("exit code %d", code)
		}
		return nil
	}
}

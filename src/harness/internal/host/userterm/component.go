package userterm

import (
	"context"
	"errors"
	"os"
	"runtime"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal/shellpty"
)

// Name is the component's catalogue name.
const Name = "host.userterm"

// Type is the world terminal backend type of user terminals.
const Type = "user.shell"

// Config configures host.userterm; zero fields take the defaults.
type Config struct {
	// Shell is "bash" or "pwsh"; empty is pwsh on Windows and bash elsewhere.
	Shell string `json:"shell,omitempty"`
	// PerSession caps a session's open terminals (8).
	PerSession int `json:"perSession,omitempty"`
	// Reclaim is the idleness after which a terminal nobody holds is closed (2h).
	Reclaim time.Duration `json:"reclaim,omitempty"`
	// Sweep is how often the reclamation clock is read (1m).
	Sweep time.Duration `json:"sweep,omitempty"`
}

var errNoWorkdir = errors.New("userterm: no working-directory service")

// Component is host.userterm: it registers the user shell backend with the
// world terminal service, provides the Service under Key, reads the
// reclamation clock every Sweep and, when it unloads, closes every user
// terminal. The shell is the person's own: it runs unconfined, reported as
// such, because a sandbox mode switch must leave it running (api.md E-API-3).
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	terms, err := terminal.Key.Get(ctx)
	if err != nil {
		return err
	}
	shell := shellpty.Dialect(cfg.Shell)
	if shell == "" {
		shell = shellpty.Bash
		if runtime.GOOS == "windows" {
			shell = shellpty.Pwsh
		}
	}
	b, err := shellpty.New(shellpty.Config{
		Dialect: shell,
		Env:     subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{}),
		Launch:  sandbox.Untrusted("user terminal: the person's own shell in the browser, outside the agent sandbox"),
	})
	if err != nil {
		return err
	}
	if _, err := ctx.Effect(Name+" backend", func() (cordis.Disposer, error) {
		release, err := terms.Register(Type, b)
		if err != nil {
			return nil, err
		}
		return func() error { release(); return nil }, nil
	}); err != nil {
		return err
	}
	svc := New(terms, Options{Type: Type, PerSession: cfg.PerSession, Reclaim: cfg.Reclaim, Dir: func(id string) (string, error) {
		dirs, ok := workdir.Key.Lookup(ctx)
		if !ok {
			return "", errNoWorkdir
		}
		a, err := dirs.Access(session.ID(id))
		if err != nil {
			return "", err
		}
		return a.Path()
	}})
	sweep := cfg.Sweep
	if sweep <= 0 {
		sweep = time.Minute
	}
	if _, err := ctx.Effect(Name, func() (cordis.Disposer, error) {
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			t := time.NewTicker(sweep)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-t.C:
					if gone, err := svc.Reclaim(context.Background()); err != nil {
						ctx.Logger().Warnf("userterm: reclaiming %v: %v", gone, err)
					}
				}
			}
		}()
		return func() error {
			close(stop)
			<-done
			cctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			return svc.CloseAll(cctx)
		}, nil
	}); err != nil {
		return err
	}
	_, err = Key.Provide(ctx, svc)
	return err
}, cordis.WithInject(terminal.Key.Name()))

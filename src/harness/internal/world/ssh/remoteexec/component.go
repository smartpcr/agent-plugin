package remoteexec

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	shellenv "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/env"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// Name is the component's catalogue name.
const Name = "shellexec.ssh"

// DefaultTerminal is the terminal backend type shellexec.ssh registers.
const DefaultTerminal = "ssh.shell"

// Config configures shellexec.ssh; zero fields take the defaults.
type Config struct {
	// Bash is the remote bash; empty is /bin/bash.
	Bash string `json:"bash,omitempty"`
	// Terminal is the terminal backend type; empty is ssh.shell.
	Terminal string `json:"terminal,omitempty"`
}

// statTimeout bounds the remote stat that finds the configured bash.
const statTimeout = 30 * time.Second

// Component is shellexec.ssh (DH-S-28.2): beside fs.ssh, over its connection
// (remotefs.ConnectionKey), it provides the remote world's process, terminal
// and sandbox providers behind the local seams: Sandbox under
// sandbox.ServiceKey (in place of sandbox.local), a shellexec registry whose
// bash runs on the helper's host through Start under shellexec.Key, and, when
// the world terminal service is mounted, a Backend of type Config.Terminal
// whose sessions resolve their policy from the session's resolver.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	c, err := remotefs.ConnectionKey.Get(ctx)
	if err != nil {
		return err
	}
	if err := c.Connect(ctx.Lifetime()); err != nil {
		return err
	}
	hello, ok := c.Hello()
	if !ok || hello.OS == "" {
		return fmt.Errorf("%s: the helper on %s named no system", Name, c.Config().Host)
	}
	host := shellexec.Host{GOOS: hello.OS, Exists: func(p string) bool {
		sctx, cancel := context.WithTimeout(ctx.Lifetime(), statTimeout)
		defer cancel()
		r, err := c.Stat(sctx, ssh.StatParams{Path: p})
		return err == nil && r.Exists && r.Type != string(wfs.TypeDir)
	}}
	if cfg.Bash == "" {
		cfg.Bash = "/bin/bash"
	}
	// The child's environment is the helper's, plus the dialect's defaults and
	// the call's entries: nothing of this machine's crosses (BuildEnv in the
	// helper), and credential-shaped names are dropped here as locally.
	env := &shellenv.Builder{Host: func() []string { return nil }}
	exe, err := bash.New(bash.Config{Path: cfg.Bash}, host, shellexec.Options{Sandbox: Sandbox{}, Env: env, Start: Start(c), Host: host})
	if err != nil {
		return fmt.Errorf("%s: %w", Name, err)
	}
	reg := shellexec.NewRegistry()
	if _, err := reg.Register(exe); err != nil {
		return err
	}
	if terms, ok := terminal.Key.Lookup(ctx); ok && terms != nil {
		typ := cfg.Terminal
		if typ == "" {
			typ = DefaultTerminal
		}
		b, err := NewBackend(c, TermConfig{Argv: []string{exe.Program().Path, "-i"}, Policy: func(pctx context.Context, req terminal.StartRequest) (sandbox.Policy, error) {
			r, ok := sandbox.ResolverKey.Lookup(ctx)
			if !ok || r == nil {
				return sandbox.Policy{}, errNoResolver
			}
			return r.Resolve(pctx, sandbox.Request{Session: req.Session})
		}})
		if err != nil {
			return err
		}
		if _, err := ctx.Effect(Name+" terminal backend", func() (cordis.Disposer, error) {
			release, err := terms.Register(typ, b)
			if err != nil {
				return nil, err
			}
			return func() error { release(); return nil }, nil
		}); err != nil {
			return err
		}
	}
	if _, err := sandbox.ServiceKey.Provide(ctx, Sandbox{}); err != nil {
		return err
	}
	_, err = shellexec.Key.Provide(ctx, reg)
	return err
}, cordis.WithInject(remotefs.ConnectionKey.Name()))

var errNoResolver = errors.New("shellexec.ssh: no sandbox policy resolver for a remote terminal; it is refused rather than run unconfined")

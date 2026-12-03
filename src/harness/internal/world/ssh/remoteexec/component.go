package remoteexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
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
// bash runs on the helper's host through Start under shellexec.Key, its cut
// streams saved whole in the spill store, and, whenever a world terminal
// service is mounted, a Backend of type Config.Terminal whose sessions resolve
// their policy from the session's resolver.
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
	// Spill keeps each cut stream whole in this machine's spill store, so the
	// bytes the ring drops stay readable (spill_read) though the command ran
	// remotely; the store is the one spill.Key provides when the stream is cut.
	exe, err := bash.New(bash.Config{Path: cfg.Bash}, host, shellexec.Options{Sandbox: Sandbox{}, Env: env, Start: Start(c), Host: host, Spill: spills{ctx}})
	if err != nil {
		return fmt.Errorf("%s: %w", Name, err)
	}
	reg := shellexec.NewRegistry()
	if _, err := reg.Register(exe); err != nil {
		return err
	}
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
	// The backend follows the terminal service: registered when one is
	// provided, even after this component loaded, and registered again with
	// the provider that replaces it (the inner fiber reloads with it).
	if _, err := ctx.Inject([]string{terminal.Key.Name()}, func(tc *cordis.Context) error {
		terms, err := terminal.Key.Get(tc)
		if err != nil {
			return err
		}
		_, err = tc.Effect(Name+" terminal backend", func() (cordis.Disposer, error) {
			release, err := terms.Register(typ, b)
			if err != nil {
				return nil, err
			}
			return func() error { release(); return nil }, nil
		})
		return err
	}); err != nil {
		return err
	}
	if _, err := sandbox.ServiceKey.Provide(ctx, Sandbox{}); err != nil {
		return err
	}
	_, err = shellexec.Key.Provide(ctx, reg)
	return err
}, cordis.WithInject(remotefs.ConnectionKey.Name()))

var errNoSpill = errors.New("shellexec.ssh: no spill store is mounted (storage.spill); only the tail of the remote stream is kept")

// spills is the spill store spill.Key provides at the time a stream is cut.
type spills struct{ ctx *cordis.Context }

func (s spills) store() (spill.Store, error) {
	st, ok := spill.Key.Lookup(s.ctx)
	if !ok || st == nil {
		return nil, errNoSpill
	}
	return st, nil
}

func (s spills) Reserve(owner, name string) spill.Ref {
	if st, err := s.store(); err == nil {
		return st.Reserve(owner, name)
	}
	return spill.Ref{Owner: owner}
}

func (s spills) Create(ctx context.Context, ref spill.Ref, limit int64) (spill.Writer, error) {
	st, err := s.store()
	if err == nil && ref.ID == "" {
		err = errNoSpill
	}
	if err != nil {
		return nil, err
	}
	return st.Create(ctx, ref, limit)
}

func (s spills) Open(ctx context.Context, caller, id string) (io.ReadSeekCloser, error) {
	st, err := s.store()
	if err != nil {
		return nil, err
	}
	return st.Open(ctx, caller, id)
}

func (s spills) Stat(ctx context.Context, id string) (spill.Info, error) {
	st, err := s.store()
	if err != nil {
		return spill.Info{}, err
	}
	return st.Stat(ctx, id)
}

func (s spills) Delete(ctx context.Context, owner string) error {
	st, err := s.store()
	if err != nil {
		return err
	}
	return st.Delete(ctx, owner)
}

func (s spills) HostPath(id string) (string, bool) {
	st, err := s.store()
	if err != nil {
		return "", false
	}
	return st.HostPath(id)
}

var errNoResolver = errors.New("shellexec.ssh: no sandbox policy resolver for a remote terminal; it is refused rather than run unconfined")

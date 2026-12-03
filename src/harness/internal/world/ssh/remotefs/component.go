package remotefs

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/install"
)

// Name is the component's catalogue name.
const Name = "fs.ssh"

// Config selects the remote world of a profile layer.
type Config struct {
	// Host is the ssh alias, installed with `dsh ssh install`.
	Host string `json:"host"`
	// Program is the OpenSSH client; empty is "ssh" on PATH.
	Program string `json:"program,omitempty"`
	// Workspace is the remote directory the helper serves.
	Workspace string `json:"workspace"`
	// Locks, when set, is the remote mutation lock directory; empty is the
	// account's default, shared with every other helper and dsh there.
	Locks string `json:"locks,omitempty"`
}

// ConnectionKey is the ssh world's connection, provided by fs.ssh so the
// remote process, terminal and sandbox providers (shellexec.ssh) run over the same
// helper the filesystem does.
var ConnectionKey = cordis.NewServiceKey[*ssh.Connection]("world.ssh.connection")

// closeTimeout bounds the connection's close when the component leaves.
const closeTimeout = 30 * time.Second

// Component is fs.ssh (DH-S-28.2): in place of fs.local, it provides the
// filesystem seam under fs.Key from the helper installed on Config.Host,
// pinned to the home's install receipt (install.Receipts.Open), so a session
// on the ssh world reads the remote tree only. The instances of this home the
// host lost are logged, then acknowledged. The connection is closed when the
// component leaves. The connection is provided under ConnectionKey too.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	if cfg.Host == "" {
		return fmt.Errorf("%s: no host: set config.host to an alias installed with `dsh ssh install`", Name)
	}
	db, err := kv.DBKey.Get(ctx)
	if err != nil {
		return err
	}
	rs, err := install.OpenReceipts(ctx.Lifetime(), db)
	if err != nil {
		return err
	}
	log := ctx.Logger()
	c, _, err := rs.Open(ctx.Lifetime(), ssh.Config{Host: cfg.Host, Program: cfg.Program, Workspace: cfg.Workspace, Locks: cfg.Locks, OnLost: func(world string, lost []ssh.CleanupReceipt, problems []string) {
		for _, r := range lost {
			log.Warnf("ssh %s: lost helper instance %s (pid %d) ended %s at %s: %d running stopped, clean %t, %d older receipts evicted",
				world, r.Instance, r.Pid, r.Why, r.Ended.Format(time.RFC3339), r.Stopped, r.Clean, r.Evicted)
		}
		if len(problems) > 0 {
			log.Warnf("ssh %s: cleanup receipts: %s", world, strings.Join(problems, "; "))
		}
	}}, nil)
	if err != nil {
		return err
	}
	if _, err := ctx.Effect("ssh connection "+cfg.Host, func() (cordis.Disposer, error) {
		return func() error {
			cctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
			defer cancel()
			return c.Close(cctx)
		}, nil
	}); err != nil {
		_ = c.Close(context.Background())
		return err
	}
	if _, err := ConnectionKey.Provide(ctx, c); err != nil {
		return err
	}
	_, err = wfs.Key.Provide(ctx, New(c))
	return err
}, cordis.WithInject(kv.DBKey.Name()))

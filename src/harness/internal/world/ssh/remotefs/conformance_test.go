package remotefs_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakessh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/fstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
)

// The remote provider passes the conformance suite every fs.FS provider must
// (DH-T-FS-8; the suite half of DH-E-FS-5 over the fake ssh): each subtest gets
// a helper whose workspace is the parent of the subtest's directories, so the
// suite's in-workspace and outside paths are both the helper's to serve.
func TestRemotePassesConformance(t *testing.T) {
	fstest.Run(t, func(t *testing.T) fstest.Subject {
		ws := filepath.Dir(t.TempDir())
		c, err := ssh.Open(ssh.Config{Host: "scratch", HelperPath: "/opt/dsh/bin/dsh", Workspace: ws, Program: fake, Env: fakessh.Options{Locks: t.TempDir()}.Env(), Lease: 5 * time.Second}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = c.Close(ctx)
		})
		return fstest.Subject{FS: remotefs.New(c), Symlink: symlink}
	})
}

// symlink makes link a symbolic link to target; where the process may not make
// one (Windows without the privilege), a link to an absolute directory is a
// junction (linkDir) and any other link is fstest.ErrLinkUnsupported.
func symlink(target, link string) error {
	if err := os.Symlink(target, link); err == nil {
		return nil
	}
	if st, err := os.Stat(target); err != nil || !st.IsDir() || !filepath.IsAbs(target) {
		return fmt.Errorf("%w: %s -> %s", fstest.ErrLinkUnsupported, link, target)
	}
	return linkDir(target, link)
}

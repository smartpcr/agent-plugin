//go:build windows

package tools_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/pwsh"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
)

// TestRestrictedTokenShellCallsTools (DH-D-SANDBOX-7, M4-C-19): the pwsh tool
// under the production restricted token (sandbox.local loaded with the home
// database, as the host loads it), workspace-write over a scratch with the
// network allowed, which is all a token can run, runs the real `dsh tool call`
// and reaches the real tool endpoint: its directory is granted through the
// journal for the identifier the start's token carries. The Windows half of
// DH-E-SANDBOX-5.
func TestRestrictedTokenShellCallsTools(t *testing.T) {
	dsh := dshbin.Path(t)
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.OpenHome(bg, l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	journal, err := winacl.Open(bg, db, winacl.System{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = journal.Cleanup(context.Background()) })

	root := cordis.New()
	t.Cleanup(root.Dispose)
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := home.Key.Provide(ctx, l); err != nil {
			return err
		}
		_, err := kv.DBKey.Provide(ctx, kv.DB(db))
		return err
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if f, err = root.Use(local.Component, local.Config{}); err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	var sb sandbox.Service
	g, err := root.Inject([]string{sandbox.ServiceKey.Name()}, func(c *cordis.Context) error {
		var err error
		sb, err = sandbox.ServiceKey.Get(c)
		return err
	})
	if err == nil {
		err = g.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	if st := sb.Describe(bg); len(st) != 1 || !st[0].Available {
		t.Fatalf("the restricted token is required on the Windows lane: %+v", st)
	}

	h := shellexec.LocalHost(os.Environ())
	p, err := pwsh.Find("", false, h)
	if err != nil {
		t.Fatalf("pwsh is required on the Windows lane: %v", err)
	}
	sp, err := spilllocal.New(l, spilllocal.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	e, err := pwsh.New(pwsh.Config{Path: p.Path, Timeout: 60 * time.Second}, h, shellexec.Options{Sandbox: sb, Env: builder(), Spill: sp})
	if err != nil {
		t.Fatal(err)
	}
	reg := shellexec.NewRegistry()
	if _, err := reg.Register(e); err != nil {
		t.Fatal(err)
	}
	scratch, err := winacl.System{}.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(file, []byte("restricted endpoint contents"), 0o600); err != nil {
		t.Fatal(err)
	}

	var dir string
	r := newRigAt(t, l, reg, sandbox.WorkspaceWrite, func(root *cordis.Context, svc htools.Service, deps shelltools.Deps) error {
		deps.Resolver = &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Scratch: scratch, Network: true}
		if _, err := shelltools.Mount(root, svc, deps, shelltools.OneShotConfig{}); err != nil {
			return err
		}
		read := htools.Define(htools.Spec[fileIn, fileOut]{Name: "read_file", Description: "Reads a file.",
			Run: func(_ context.Context, in fileIn, _ htools.Run) (fileOut, error) {
				b, err := os.ReadFile(in.Path)
				return fileOut{Text: string(b)}, err
			}})
		if _, err := svc.RegisterSet(root, []*htools.Declaration{read}); err != nil {
			return err
		}
		ep, err := endpoint.New(svc, endpoint.Config{})
		if err != nil {
			return err
		}
		t.Cleanup(func() { _ = ep.Close() })
		dir = ep.Dir()
		if _, err := svc.SetScriptHost(root, endpoint.Name, ep); err != nil {
			return err
		}
		_, err = svc.AllowScriptCalls(root, shelltools.PwshName)
		return err
	})

	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	cmd := "& " + q(dsh) + " tool call read_file --arg " + q("path="+file) + "; exit $LASTEXITCODE"
	got, _ := r.run(shelltools.PwshName, map[string]any{"command": cmd})
	out, ok := got.Value.(shelltools.Result)
	if got.IsError || !ok {
		t.Fatalf("confined call: %+v", got)
	}
	if out.ExitCode != 0 || !strings.Contains(out.Stdout.Tail, "restricted endpoint contents") {
		t.Fatalf("confined call: exit %d, stdout %q, stderr %q; want the tool's result", out.ExitCode, out.Stdout.Tail, out.Stderr.Tail)
	}
	if c := out.Confinement; c.Backend != string(sandbox.BackendRestrictedToken) {
		t.Errorf("Confinement = %+v; want the restricted token", c)
	}
	ep, err := winacl.System{}.Canonical(dir)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := journal.Rows(bg)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rows, func(g winacl.Grant) bool {
		return g.Path == ep && g.Owner == winacl.OwnerEndpoint && g.Rights == winacl.Connect && g.State == winacl.Applied
	}) {
		t.Errorf("journal = %+v; want the endpoint's applied connect grant", rows)
	}
}

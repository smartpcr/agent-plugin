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
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

type confinedIn struct{}

type confinedOut struct {
	Exit                    int
	Stdout, Stderr, Backend string
}

// TestRestrictedTokenCallsTools (DH-D-SANDBOX-7, M4-C-19): a tool that hosts
// scripts starts the real `dsh tool call` under the production restricted token
// (sandbox.local loaded with the home database, as the host loads it),
// workspace-write over a scratch with the network allowed, which is all a token
// can run, and it reaches the real tool endpoint: its directory is granted
// through the journal for the identifier the start's token carries. The
// Windows half of DH-E-SANDBOX-5. A .NET shell (pwsh) cannot start under the
// token (winacl.RestrictedToken), so the program is started directly.
func TestRestrictedTokenCallsTools(t *testing.T) {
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

	scratch, err := winacl.System{}.Canonical(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(file, []byte("restricted endpoint contents"), 0o600); err != nil {
		t.Fatal(err)
	}

	// confined hosts scripts as the shell tools do: it mints the call's script
	// environment, admits the endpoint's directory into the policy and starts
	// the real `dsh tool call` under the production sandbox.
	resolver := &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Scratch: scratch, Network: true}
	confined := htools.Define(htools.Spec[confinedIn, confinedOut]{Name: "confined", Description: "Calls a tool from a confined program.",
		HostsScripts: htools.HostsCall,
		Run: func(ctx context.Context, _ confinedIn, run htools.Run) (confinedOut, error) {
			env, err := run.ScriptEnv()
			if err != nil {
				return confinedOut{}, err
			}
			p, err := resolver.Resolve(ctx, sandbox.Request{})
			if err == nil {
				p, err = p.WithEndpoint(run.ScriptDir())
			}
			if err != nil {
				return confinedOut{}, err
			}
			argv := []string{dsh, "tool", "call", "read_file", "--arg", "path=" + file}
			launch, err := sb.Prepare(ctx, p, argv)
			if err != nil {
				return confinedOut{}, err
			}
			res, err := subprocess.Run(ctx, subprocess.Spec{Argv: argv, Launch: launch,
				Env: append(subprocess.Env{"SystemRoot=" + os.Getenv("SystemRoot")}, env...)}, subprocess.RunOptions{Timeout: time.Minute})
			if err != nil {
				return confinedOut{}, err
			}
			return confinedOut{Exit: res.ExitCode, Stdout: string(res.Stdout.Bytes), Stderr: string(res.Stderr.Bytes), Backend: string(res.Confinement.Backend)}, nil
		}})

	var dir string
	r := newRigAt(t, l, shellexec.NewRegistry(), sandbox.WorkspaceWrite, func(root *cordis.Context, svc htools.Service, _ shelltools.Deps) error {
		read := htools.Define(htools.Spec[fileIn, fileOut]{Name: "read_file", Description: "Reads a file.",
			Run: func(_ context.Context, in fileIn, _ htools.Run) (fileOut, error) {
				b, err := os.ReadFile(in.Path)
				return fileOut{Text: string(b)}, err
			}})
		if _, err := svc.RegisterSet(root, []*htools.Declaration{read, confined}); err != nil {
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
		_, err = svc.AllowScriptCalls(root, "confined")
		return err
	})

	got, _ := r.run("confined", map[string]any{})
	out, ok := got.Value.(confinedOut)
	if got.IsError || !ok {
		t.Fatalf("confined call: %+v", got)
	}
	if out.Exit != 0 || !strings.Contains(out.Stdout, "restricted endpoint contents") {
		t.Fatalf("confined call: exit %d, stdout %q, stderr %q; want the tool's result", out.Exit, out.Stdout, out.Stderr)
	}
	if out.Backend != string(sandbox.BackendRestrictedToken) {
		t.Errorf("backend = %q; want the restricted token", out.Backend)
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

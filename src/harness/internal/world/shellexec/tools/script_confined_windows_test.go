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
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

type confinedIn struct{}

type confinedOut struct {
	Exit                    int
	Stdout, Stderr, Backend string
}

// restrictedSandbox is the production sandbox.local over a fresh home, loaded
// with the home database as the host loads it; the Windows chain is the
// restricted token. It returns the home, the grant journal and the service.
// The start-up probe and each start get a minute, as the operator may set: a
// stage is this test binary started again, which on a loaded Windows host can
// pass the 5 s defaults (sandbox/launch-failed "wait for the stage").
func restrictedSandbox(t *testing.T) (home.Layout, *winacl.Journal, sandbox.Service) {
	t.Helper()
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
	if f, err = root.Use(local.Component, local.Config{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}); err == nil {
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
	return l, journal, sb
}

// TestRestrictedTokenCallsTools (DH-D-SANDBOX-7, M4-C-19): a tool that hosts
// scripts starts the real `dsh tool call` under the production restricted token
// (sandbox.local loaded with the home database, as the host loads it),
// workspace-write over a scratch with the network allowed, which is all a token
// can run, and it reaches the real tool endpoint: its directory is granted
// through the journal for the identifier the start's token carries. The
// Windows half of DH-E-SANDBOX-5, without a shell between them.
func TestRestrictedTokenCallsTools(t *testing.T) {
	dsh := dshbin.Path(t)
	l, journal, sb := restrictedSandbox(t)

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

// TestRestrictedTokenShellCannotStartDotNet pins a known limitation
// (DH-E-SANDBOX-4, operator decision dotnet-shells-under-token): the production
// pwsh tool (pwsh.New, shelltools.Mount) under the production restricted token
// does not start. .NET cannot initialise bcrypt.dll under a token whose
// restricting SIDs omit Everyone (\Device\CNG grants write only to Everyone and
// app containers), and Everyone stays out because it would let the start write
// any Low-labelled object that grants Everyone write. The start is still
// confined (restricted-token backend, endpoint granted) and fails rather than
// running unconfined. If pwsh ever starts here, the gap has closed: turn this
// back into the positive DH-E-SANDBOX-4 test (the tool call returns the file).
func TestRestrictedTokenShellCannotStartDotNet(t *testing.T) {
	dsh := dshbin.Path(t)
	l, journal, sb := restrictedSandbox(t)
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
	if c := out.Confinement; c.Backend != string(sandbox.BackendRestrictedToken) {
		t.Errorf("Confinement = %+v; want the restricted token", c)
	}
	if out.ExitCode == 0 || strings.Contains(out.Stdout.Tail, "restricted endpoint contents") {
		t.Fatalf("pwsh ran under the restricted token (exit %d, stdout %q): the known gap has closed; restore the positive DH-E-SANDBOX-4 test", out.ExitCode, out.Stdout.Tail)
	}
	// 0xE0434352 is the CLR's unhandled-exception code: .NET failed to start.
	if uint32(out.ExitCode) != 0xE0434352 && !strings.Contains(out.Stderr.Tail, "BCrypt") {
		t.Errorf("pwsh under the restricted token: exit %d (%#x), stderr %q; want the known .NET start failure", out.ExitCode, uint32(out.ExitCode), out.Stderr.Tail)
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

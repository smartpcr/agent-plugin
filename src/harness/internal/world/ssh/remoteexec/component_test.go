package remoteexec_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/remote"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remoteexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// remoteBash is a bash the fake ssh's helper (this machine) can run. On
// Windows it is Git for Windows' bash: the default install's, else the one
// beside the git on PATH (<root>\cmd\git.exe -> <root>\bin\bash.exe), for a
// Git for Windows installed elsewhere.
func remoteBash(t *testing.T) string {
	b := "/bin/bash"
	if runtime.GOOS == "windows" {
		b = `C:\Program Files\Git\bin\bash.exe`
		if _, err := os.Stat(b); err != nil {
			if g, gerr := exec.LookPath("git"); gerr == nil {
				b = filepath.Join(filepath.Dir(filepath.Dir(g)), "bin", "bash.exe")
			}
		}
	}
	if _, err := os.Stat(b); err != nil {
		t.Skipf("no bash for the helper here: %v", err)
	}
	return b
}

// shellexec.ssh, mounted over the ssh world's connection beside a terminal
// service and a policy resolver, puts the remote world behind the local seams:
// the sandbox seam is the remote one, the shellexec registry's bash runs its
// command on the helper's host through its plan, and the terminal service opens
// a remote shell whose policy the session's resolver gives.
func TestTheComponentComposesTheRemoteWorld(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	bash := remoteBash(t)
	ws := t.TempDir()
	c := open(t, ws)

	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	terms := terminal.New(nil, terminal.Options{})
	for _, err := range []error{
		provide(remotefs.ConnectionKey, root, c),
		provide(terminal.Key, root, terms),
		provide[sandbox.Resolver](sandbox.ResolverKey, root, &sandboxtest.Resolver{Default: sandbox.DangerFullAccess}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(remoteexec.Component, remoteexec.Config{Bash: bash})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}

	seam, err := sandbox.ServiceKey.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := seam.(remoteexec.Sandbox); !ok {
		t.Fatalf("the sandbox seam is %T, want the remote one", seam)
	}
	reg, err := shellexec.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := reg.Get(shellexec.Bash)
	if err != nil {
		t.Fatal(err)
	}
	pol, err := remote.Unbounded()
	if err != nil {
		t.Fatal(err)
	}
	x, err := exe.Start(ctx, shellexec.Request{Command: "echo remote $((1+2)) in $(basename \"$PWD\")", Dir: ws, Policy: pol})
	if err != nil {
		t.Fatal(err)
	}
	o, err := x.Wait(ctx)
	if want := "remote 3 in "; err != nil || o.Kind != shellexec.Exited || o.ExitCode != 0 || !strings.HasPrefix(string(o.Stdout.Tail), want) || o.Confinement.State != sandbox.StateUnconfined {
		t.Fatalf("a remote bash command: %+v (%v), stdout %q; want exit 0 printing %q, unconfined", o, err, o.Stdout.Tail, want)
	}
	if _, err := exe.Start(ctx, shellexec.Request{Command: "true", Dir: "relative", Policy: pol}); err == nil {
		t.Fatal("a relative remote directory was accepted")
	}

	info, err := terms.Open(ctx, remoteexec.DefaultTerminal, terminal.StartRequest{Owner: "o", Session: session.ID("s"), Size: proc.Size{Cols: 80, Rows: 24}})
	if err != nil {
		t.Fatalf("a remote terminal through the service: %v", err)
	}
	if err := terms.Close(ctx, "o", info.ID); err != nil {
		t.Fatal(err)
	}
}

// mount loads shellexec.ssh over a fresh connection to ws beside a policy
// resolver and nothing else.
func mount(t *testing.T, ws string) *cordis.Context {
	t.Helper()
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	if err := provide(remotefs.ConnectionKey, root, open(t, ws)); err != nil {
		t.Fatal(err)
	}
	if err := provide[sandbox.Resolver](sandbox.ResolverKey, root, &sandboxtest.Resolver{Default: sandbox.DangerFullAccess}); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(remoteexec.Component, remoteexec.Config{Bash: remoteBash(t)})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// eventually polls ok until it holds or 30s pass.
func eventually(t *testing.T, what string, ok func() error) {
	t.Helper()
	var err error
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if err = ok(); err == nil {
			return
		}
	}
	t.Fatalf("%s: %v", what, err)
}

// The remote terminal backend follows the terminal service: a service
// provided after shellexec.ssh loaded gets ssh.shell, and when it is replaced
// the backend leaves the old one and is registered with its successor.
func TestTheRemoteTerminalFollowsTheTerminalService(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	root := mount(t, t.TempDir())
	opens := func(terms *terminal.Service) func() error {
		return func() error {
			info, err := terms.Open(ctx, remoteexec.DefaultTerminal, terminal.StartRequest{Owner: "o", Session: session.ID("s"), Size: proc.Size{Cols: 80, Rows: 24}})
			if err != nil {
				return err
			}
			return terms.Close(ctx, "o", info.ID)
		}
	}
	first := terminal.New(nil, terminal.Options{})
	h, err := terminal.Key.Provide(root, first)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "a terminal service provided after the component loaded", opens(first))
	h.Dispose()
	second := terminal.New(nil, terminal.Options{})
	if err := provide(terminal.Key, root, second); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the terminal service that replaced the first", opens(second))
	eventually(t, "the replaced terminal service", func() error {
		if err := opens(first)(); !herr.Has(err, terminal.ReasonUnknownType) {
			return fmt.Errorf("opening %s on it: %v, want %s", remoteexec.DefaultTerminal, err, terminal.ReasonUnknownType)
		}
		return nil
	})
}

// A remote stream longer than the executor's ring is saved whole in the spill
// store spill.Key provides when it is cut, even one provided after the
// component loaded: its first bytes, which the tail no longer holds, are read
// back by the session that ran it. With no store the result says why only the
// tail is kept.
func TestACutRemoteStreamIsSavedWhole(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	ws := t.TempDir()
	root := mount(t, ws)
	reg, err := shellexec.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := reg.Get(shellexec.Bash)
	if err != nil {
		t.Fatal(err)
	}
	pol, err := remote.Unbounded()
	if err != nil {
		t.Fatal(err)
	}
	const marker, fill = "early-marker\n", 200_000
	run := func() subprocess.Collected {
		x, err := exe.Start(ctx, shellexec.Request{Command: fmt.Sprintf("printf 'early-marker\\n'; head -c %d /dev/zero | tr '\\0' a", fill), Dir: ws, Policy: pol, Owner: "s1"})
		if err != nil {
			t.Fatal(err)
		}
		o, err := x.Wait(ctx)
		if err != nil || o.Kind != shellexec.Exited || o.ExitCode != 0 || !o.Stdout.Truncated || strings.Contains(string(o.Stdout.Tail), "early") {
			t.Fatalf("the remote command: %+v (%v); want exit 0 with its first bytes cut from the tail", o, err)
		}
		return o.Stdout
	}
	if out := run(); out.Spill != nil || out.SpillErr == nil || !strings.Contains(out.SpillErr.Error(), "no spill store") {
		t.Fatalf("with no spill store: spill %+v, error %v; want none, and why", out.Spill, out.SpillErr)
	}
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	sp, err := spilllocal.New(l, spilllocal.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	if err := provide(spill.Key, root, spill.Store(sp)); err != nil {
		t.Fatal(err)
	}
	out := run()
	if out.Spill == nil || out.SpillErr != nil || out.Spill.Bytes != int64(len(marker)+fill) {
		t.Fatalf("spill %+v, error %v; want the whole %d-byte stream saved", out.Spill, out.SpillErr, len(marker)+fill)
	}
	r, err := sp.Open(ctx, "s1", out.Spill.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	whole, err := io.ReadAll(r)
	if err != nil || len(whole) != len(marker)+fill || !strings.HasPrefix(string(whole), marker) {
		t.Fatalf("the saved stream is %d bytes starting %.20q (%v); want %d starting %q", len(whole), whole, err, len(marker)+fill, marker)
	}
	if _, err := sp.Open(ctx, "s2", out.Spill.Path); !herr.Has(err, spill.ReasonNotOwner) {
		t.Fatalf("another session opening it: %v, want %s", err, spill.ReasonNotOwner)
	}
}

func provide[T any](k cordis.ServiceKey[T], root *cordis.Context, v T) error {
	_, err := k.Provide(root, v)
	return err
}

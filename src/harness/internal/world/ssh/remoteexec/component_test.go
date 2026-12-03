package remoteexec_test

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/remote"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remoteexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/remotefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// remoteBash is a bash the fake ssh's helper (this machine) can run.
func remoteBash(t *testing.T) string {
	b := "/bin/bash"
	if runtime.GOOS == "windows" {
		b = `C:\Program Files\Git\bin\bash.exe`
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

func provide[T any](k cordis.ServiceKey[T], root *cordis.Context, v T) error {
	_, err := k.Provide(root, v)
	return err
}

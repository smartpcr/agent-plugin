//go:build linux

package tools_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	spilllocal "github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/endpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
)

// TestConfinedShellCallsToolsWithTheNetworkDenied (DH-D-SANDBOX-7, M4-C-19):
// the bash tool under real bubblewrap, read-only with the network denied, runs
// the real `dsh tool call` and reaches the real tool endpoint, whose directory
// lies below the runtime directory the start otherwise hides; a TCP connection
// the host can make fails inside; and the result's typed denial report names
// network-denied. The Linux half of DH-E-SANDBOX-5; the scenario itself also
// needs the Windows and macOS backends.
func TestConfinedShellCallsToolsWithTheNetworkDenied(t *testing.T) {
	dsh := dshbin.Path(t)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	// The limits are not under test: the stage is this test binary started again,
	// which can take longer than the product's 5 s on a loaded host.
	sb, err := local.New(bg, local.Config{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}, []local.Backend{local.Bwrap()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Close() })
	if st := sb.Describe(bg); len(st) != 1 || !st[0].Available {
		t.Skipf("bubblewrap cannot confine here: %+v", st)
	}
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	sp, err := spilllocal.New(l, spilllocal.DefaultConfig)
	if err != nil {
		t.Fatal(err)
	}
	h := shellexec.LocalHost(os.Environ())
	if _, err := bash.Find("", h); err != nil {
		t.Fatalf("bash is required on the Linux lane: %v", err)
	}
	e, err := bash.New(bash.Config{Timeout: 60 * time.Second}, h, shellexec.Options{Sandbox: sb, Env: builder(), Spill: sp})
	if err != nil {
		t.Fatal(err)
	}
	reg := shellexec.NewRegistry()
	if _, err := reg.Register(e); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(file, []byte("confined endpoint contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tl.Close() })
	_, port, _ := net.SplitHostPort(tl.Addr().String())

	var dir string
	r := newRigAt(t, l, reg, sandbox.ReadOnly, func(root *cordis.Context, svc htools.Service, deps shelltools.Deps) error {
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
		_, err = svc.AllowScriptCalls(root, shelltools.BashName)
		return err
	})
	if !strings.HasPrefix(dir, os.Getenv("XDG_RUNTIME_DIR")+string(filepath.Separator)) {
		t.Fatalf("endpoint directory %s is not below the runtime directory the start hides", dir)
	}

	cmd := "'" + dsh + "' tool call read_file --arg 'path=" + file + "' && " +
		"if (exec 3<>/dev/tcp/127.0.0.1/" + port + ") 2>/dev/null; then echo tcp-reached; else echo tcp-denied; fi"
	got, _ := r.run(shelltools.BashName, map[string]any{"command": cmd})
	out, ok := got.Value.(shelltools.Result)
	if got.IsError || !ok {
		t.Fatalf("confined call: %+v", got)
	}
	if out.ExitCode != 0 || !strings.Contains(out.Stdout.Tail, "confined endpoint contents") || !strings.Contains(out.Stdout.Tail, "tcp-denied") {
		t.Fatalf("confined call: exit %d, stdout %q, stderr %q; want the tool's result and tcp-denied", out.ExitCode, out.Stdout.Tail, out.Stderr.Tail)
	}
	c := out.Confinement
	if c.Backend != string(sandbox.BackendBwrap) || !slices.Contains(c.Denied, "network-denied") {
		t.Errorf("Confinement = %+v; want bwrap reporting network-denied", c)
	}
}

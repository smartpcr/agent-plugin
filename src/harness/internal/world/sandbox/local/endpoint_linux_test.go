//go:build linux

package local_test

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// TestBwrapAdmitsOnlyTheToolEndpoint (DH-D-SANDBOX-7): under real bubblewrap
// and network denied, a command reaches the tool endpoint's socket in its
// directory below the runtime directory, which the start otherwise hides, while
// a TCP connection the host itself can make fails; the start's typed denial
// report names the network. Without the endpoint in the policy the socket is
// out of reach. Under Landlock, which hides nothing, both are reached and the
// network is reported missing.
//
//dsh:test DH-T-SANDBOX-13
func TestBwrapAdmitsOnlyTheToolEndpoint(t *testing.T) {
	runtime := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runtime)
	env := []string{reexecEnv + "=1"}
	if dir := os.Getenv(subprocesstest.CoverDirEnv); dir != "" {
		env = append(env, subprocesstest.CoverDirEnv+"="+dir)
	}
	local.SetProbeEnv(t, env...)
	s := newService(t, local.Bwrap())
	if st := s.Describe(context.Background()); len(st) != 1 || !st[0].Available {
		t.Skipf("bubblewrap cannot confine here: %+v", st)
	}

	ep := filepath.Join(runtime, "dsh-endpoint")
	if err := os.Mkdir(ep, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(ep, "t.sock")
	ul, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ul.Close() })
	go accept(ul)
	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tl.Close() })
	go accept(tl)
	if c, err := net.Dial("tcp", tl.Addr().String()); err != nil {
		t.Fatalf("the host cannot reach its own listener: %v", err)
	} else {
		_ = c.Close()
	}

	plain := sandboxtest.Policy(sandbox.ReadOnly)
	admitted, err := plain.WithEndpoint(ep)
	if err != nil {
		t.Fatal(err)
	}
	exe := command(t)[0]
	argv := []string{exe, dialRole, sock, tl.Addr().String()}
	for _, row := range []struct {
		name   string
		policy sandbox.Policy
		code   int
	}{
		{"endpoint admitted", admitted, 0},
		{"endpoint not admitted", plain, 10},
	} {
		l, err := s.Prepare(context.Background(), row.policy, argv)
		if err != nil {
			t.Fatalf("%s: Prepare: %v", row.name, err)
		}
		p, err := start(t, l, argv)
		if err != nil {
			t.Fatalf("%s: Start: %v", row.name, err)
		}
		_ = p.Wait()
		if p.ExitCode() != row.code {
			t.Errorf("%s: exit %d, want %d (0: socket reached and TCP denied, 10: socket unreachable, 11: TCP reached)", row.name, p.ExitCode(), row.code)
		}
		c := p.Confinement()
		if c.Backend != sandbox.BackendBwrap || !slices.Contains(c.Denied, sandbox.EffectNetwork) || slices.Contains(c.Missing, sandbox.EffectNetwork) {
			t.Errorf("%s: Confinement = %+v; want bwrap with the network denied", row.name, c)
		}
	}

	// Landlock does not govern connecting to a socket: the endpoint stays
	// reachable, and so does TCP, which the start reports Missing, not Denied.
	if abi, err := launch.LandlockABI(); err != nil || abi < 1 {
		return
	}
	ll := newService(t, local.Landlock(runningKernel{}))
	l, err := ll.Prepare(context.Background(), admitted, argv)
	if err != nil {
		t.Fatalf("landlock: Prepare: %v", err)
	}
	p, err := start(t, l, argv)
	if err != nil {
		t.Fatalf("landlock: Start: %v", err)
	}
	_ = p.Wait()
	c := p.Confinement()
	if p.ExitCode() != 11 || c.Backend != sandbox.BackendLandlock || !slices.Contains(c.Missing, sandbox.EffectNetwork) || slices.Contains(c.Denied, sandbox.EffectNetwork) {
		t.Errorf("landlock: exit %d, Confinement %+v; want the socket and TCP reached (11), network missing", p.ExitCode(), c)
	}
}

func accept(l net.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			return
		}
		_ = c.Close()
	}
}

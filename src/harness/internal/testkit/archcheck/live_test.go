package main

import (
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// The live boot's bounds: Ready within readyBound, boot.Run's return within
// stopBound of the stop (boot's own shutdown bound reports 124 first).
const (
	readyBound = 120 * time.Second
	stopBound  = 60 * time.Second
)

// ProbeName is the catalogue item a live boot inserts to keep the route table
// and the listener. The family is host (DH-ADR-BOOT-13 admits no archcheck
// family); the third segment names the probe.
const ProbeName = "host.archcheck.probe"

// boots counts bootLive calls, so TestRouteSurface can show the non-web
// profiles were not started.
var boots atomic.Int32

// live is what the probe kept of a booted tree.
type live struct {
	routes   *web.Routes
	listener listen.Listener
}

// bootLive starts the real catalogue (builtin.Sets plus extra, nothing
// replaced) as `dsh web --bind 127.0.0.1 --port 0 --no-open` on a temphome
// home, with overlays as --layer files and the probe inserted by one more, and
// returns once boot has marked it ready. It runs outside any synctest bubble
// and never from a parallel test: it sets the process's XDG_RUNTIME_DIR and
// temp directory, under which tools.endpoint makes its socket directory. The
// test's cleanup stops the tree and fails unless boot.Run returns output.OK.
func bootLive(t *testing.T, extra []catalog.Item, overlays []string) (*boot.State, *launch.Control, *live) {
	t.Helper()
	boots.Add(1)
	rt, tmp := shortDir(t), shortDir(t)
	home := temphome.Dir(shortTB{t, shortDir(t)})
	t.Setenv("XDG_RUNTIME_DIR", rt)
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, tmp)
	}

	got := &live{}
	probe := catalog.Item{Name: ProbeName, Component: cordis.Define(ProbeName, func(ctx *cordis.Context, _ cordis.None) error {
		routes, err := web.Key.Get(ctx)
		if err != nil {
			return err
		}
		ln, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		got.routes, got.listener = routes, ln
		return nil
	}, cordis.WithInject(web.Key.Name(), listen.Key.Name()))}
	cat, err := catalog.Build(append(builtin.Sets(), append([]catalog.Item{probe}, extra...))...)
	if err != nil {
		t.Fatalf("bootLive: catalogue: %v", err)
	}
	probeLayer := filepath.Join(t.TempDir(), "probe.yml")
	if err := os.WriteFile(probeLayer, []byte(insertLayer(ProbeName)), 0o600); err != nil {
		t.Fatal(err)
	}
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		t.Fatalf("bootLive: %v", err)
	}
	app, stderr, st := launch.NewApp(), &testkit.Buffer{}, &liveSteps{}
	opts := boot.Options{
		Request: launch.Request{Args: []string{"dsh", "web"}, Cwd: home, Home: home, Profile: def.Name,
			Words:    []string{"--bind", "127.0.0.1", "--port", "0", "--no-open"},
			Overlays: append(append([]string(nil), overlays...), probeLayer),
			// Read after the t.Setenv calls: the launch and the process agree.
			Environ: os.Environ()},
		Profile:     def,
		Catalog:     cat,
		App:         app,
		Stderr:      stderr,
		Steps:       st,
		UserManager: noUserManager{},
		SystemProxy: egress.NoSystemProxy,
	}
	done := make(chan int, 1)
	go func() { done <- boot.Run(context.WithoutCancel(t.Context()), opts) }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		app.Stop(launch.Completed, output.OK)
		select {
		case status := <-done:
			if status != output.OK {
				t.Errorf("bootLive: boot.Run returned %d after the stop (want %d): %s", status, output.OK, stderr.String())
			}
		case <-time.After(stopBound):
			t.Errorf("bootLive: boot.Run did not return within %s of the stop: %s", stopBound, stderr.String())
		}
	}
	t.Cleanup(stop)
	select {
	case <-app.Ready():
	case status := <-done:
		stopped = true
		t.Fatalf("bootLive: the launch ended before ready with status %d: %s", status, stderr.String())
	case <-time.After(readyBound):
		t.Fatalf("bootLive: not ready within %s: %s", readyBound, stderr.String())
	}
	if got.routes == nil || got.listener == nil || st.state == nil {
		t.Fatalf("bootLive: ready, but the probe kept no route table or listener: %s", stderr.String())
	}
	// A socket that failed to bind is only logged; refuse such a tree here.
	if socks, _ := filepath.Glob(filepath.Join(rt, "dsh-*", "t.sock")); len(socks) != 1 {
		t.Fatalf("bootLive: %s holds %d tools.endpoint sockets, want 1: %s", rt, len(socks), stderr.String())
	}
	if socks, _ := filepath.Glob(filepath.Join(st.state.Data.Home, "run", "*.sock")); len(socks) == 0 {
		t.Fatalf("bootLive: the home's run directory holds no host.launch control socket: %s", stderr.String())
	}
	return st.state, app, got
}

// shortDir is a fresh directory directly under the process's temp directory,
// removed when the test ends. t.TempDir() nests the test's name, and a Unix
// socket path under it outgrows the 108-byte sun_path (Windows refuses such a
// bind with "invalid argument").
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ac")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Windows releases a stopped tree's handles shortly after it returns.
		for i := 0; ; i++ {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			if i == 20 {
				t.Errorf("removing %s: %v", dir, err)
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}

// shortTB hands temphome a short TempDir.
type shortTB struct {
	testing.TB
	dir string
}

func (s shortTB) TempDir() string { return s.dir }

// insertLayer is a --layer file inserting each named item at the top level.
func insertLayer(names ...string) string {
	var b strings.Builder
	b.WriteString("- insert:\n")
	for _, n := range names {
		fmt.Fprintf(&b, "    - id: %s\n      name: %s\n", strings.ReplaceAll(n, ".", "-"), n)
	}
	return b.String()
}

// liveSteps are boot's real steps; the process-wide crash output is left alone
// (a test process boots several trees) and the state is kept from Tree.
type liveSteps struct {
	boot.Real
	state *boot.State
}

func (st *liveSteps) Guards(_ context.Context, s *boot.State) error {
	s.Ring = diag.NewRing(diag.RingSize)
	return nil
}

func (st *liveSteps) Tree(ctx context.Context, s *boot.State) error {
	st.state = s
	return st.Real.Tree(ctx, s)
}

// noUserManager refuses every scope request (boot.Options.UserManager), as
// testkit/compose's does: a test tree never asks the user service manager.
type noUserManager struct{}

func (noUserManager) DelegateScope(context.Context, string, int) error {
	return fmt.Errorf("archcheck: the live boot asks no user service manager for a scope")
}

// The live boot is bounded, lists routes, listens on loopback only, and keeps
// its sockets in the test's directories.
func TestLiveWebBoot(t *testing.T) {
	before, hadBefore := os.LookupEnv("XDG_RUNTIME_DIR")
	var rt string
	t.Run("boot", func(t *testing.T) {
		state, _, got := bootLive(t, nil, nil)
		rt = os.Getenv("XDG_RUNTIME_DIR")
		if len(got.routes.List()) == 0 {
			t.Error("(*web.Routes).List() is empty")
		}
		if m := got.listener.Mode(); m != listen.Local {
			t.Errorf("listener mode = %v, want listen.Local", m)
		}
		u, err := url.Parse(got.listener.Origin())
		if err != nil {
			t.Fatalf("origin %q: %v", got.listener.Origin(), err)
		}
		ap, err := netip.ParseAddrPort(u.Host)
		if err != nil || ap.Addr() != netip.MustParseAddr("127.0.0.1") || ap.Port() == 0 {
			t.Errorf("bound address %q (%v), want 127.0.0.1 with a non-zero port", u.Host, err)
		}
		dirs, _ := filepath.Glob(filepath.Join(rt, "dsh-*"))
		if len(dirs) != 1 {
			t.Fatalf("%s holds %d dsh-* directories, want 1", rt, len(dirs))
		}
		if _, err := os.Stat(filepath.Join(dirs[0], "t.sock")); err != nil {
			t.Errorf("tools.endpoint socket: %v", err)
		}
		if fi, err := os.Stat(dirs[0]); err == nil && runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
			t.Errorf("%s has mode %v, want 0700", dirs[0], fi.Mode().Perm())
		}
		if socks, _ := filepath.Glob(filepath.Join(state.Data.Home, "run", "*.sock")); len(socks) != 1 {
			t.Errorf("the home's run directory holds %v, want one host.launch control socket", socks)
		}
	})
	if dirs, _ := filepath.Glob(filepath.Join(rt, "dsh-*")); len(dirs) != 0 {
		t.Errorf("after cleanup %s still holds %v", rt, dirs)
	}
	if after, has := os.LookupEnv("XDG_RUNTIME_DIR"); after != before || has != hadBefore {
		t.Errorf("XDG_RUNTIME_DIR after the test = %q, want %q", after, before)
	}
}

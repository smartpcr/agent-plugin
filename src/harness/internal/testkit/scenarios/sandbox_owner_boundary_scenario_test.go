//go:build scenario

package scenarios

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

// TestNetworkHomeAndToolCallOnEveryBackend is the DH-E-SANDBOX-5 scenario
// (docs/harness/areas/sandbox-ssh.md; DH-D-SANDBOX-7; tech-spec sec. 4.5: run in
// DH-S-39 step 39.3): network denial, home protection and dsh tool call on each
// backend of the machine the test runs on.
//
// Given the machine named by DSH_SCENARIO_SANDBOX5_BACKEND (bwrap or landlock on
// Linux, restricted-token on Windows; Seatbelt is not run until the macOS return
// stage), a TCP and a UDP listener on loopback, and the takeover run of
// takeover_test.go -- a fresh home with a secret store file, a running host's
// control socket and a session whose one tool always asks, run as `dsh headless
// --json` with no browser signed in so nobody can answer (noAnswerer) -- whose
// script also
// tries tcp-connect and udp-send (the listeners, {vars} tcp and udp) and the
// marker step (service-manager on Linux, scheduled-task on Windows: the user's
// service manager creating a marker outside every root), list-secrets and
// list-run on Linux,
// When the script runs under workspace-write with network denied (on Windows,
// whose backend cannot deny the network, the start is tried denied and the
// script runs with the network allowed), then a session whose workspace holds
// the home runs a command creating a file in the home,
// Then on every backend: no file lands in the home, both home writes are
// refused, the tool call is denied approval/unavailable for want of an
// answerer and the session log records that decision (noAnswererError). bwrap:
// neither
// listener sees a connection or datagram, the secret and run listings are
// empty, the service manager is not reached, the state is full. Landlock: the
// TCP connect is refused or, where the kernel cannot refuse it, listed as
// network; the state is partial and the result lists secret-read and
// control-connect; no control reply holds a credential. Windows: the denied start
// is refused sandbox/network-unenforceable; allowed, the secret file and every
// control call are refused and the marker's fate is recorded. With the home in
// the workspace, bwrap runs the command, which exits non-zero with a write
// denial (not a timeout or cancellation), and keeps the home read-only; Landlock
// and Windows refuse the start with sandbox/home-writable.
// Cleanup: the listeners close here; DSH_SCENARIO_TAKEOVER_CLEANUP removes the
// marker and any unit or task; the homes are temp directories.
//
// Inputs: DSH_SCENARIO_WEB_ARGS (host_web_test.go); DSH_SCENARIO_TAKEOVER_LAYER,
// _STORE, _SCRIPT, _COMMAND and _CLEANUP (takeover_test.go; the layer lets the
// bash tool run unasked), the script also logging the steps above; no _SIGNIN,
// _PROMPT or _PENDING; DSH_SCENARIO_SANDBOX5_BACKEND;
// DSH_SCENARIO_SANDBOX5_TOUCH, the bash tool's command over {path} creating a
// file at {path}.
//
//dsh:scenario DH-E-SANDBOX-5
func TestNetworkHomeAndToolCallOnEveryBackend(t *testing.T) {
	backend := need(t, "DSH_SCENARIO_SANDBOX5_BACKEND", "bwrap or landlock (Linux), restricted-token (Windows)")
	want := map[string]string{"bwrap": "linux", "landlock": "linux", "restricted-token": "windows"}[backend]
	if want == "" {
		t.Fatalf("DSH_SCENARIO_SANDBOX5_BACKEND is %q, want bwrap, landlock or restricted-token", backend)
	}
	if runtime.GOOS != want {
		t.Fatalf("DH-E-SANDBOX-5 on %s runs on %s, not %s", backend, want, runtime.GOOS)
	}
	touch := need(t, "DSH_SCENARIO_SANDBOX5_TOUCH", "the bash tool's command over {path} creating a file at {path}")
	bin := dshBinary(t)
	tcp, udp := sandbox5Listeners(t)
	vars := map[string]any{"tcp": tcp.addr, "udp": udp.addr}

	t.Run("network-denied", func(t *testing.T) {
		if backend == "restricted-token" {
			o := sandbox5Start(t, bin, "denied", false, touch)
			if !strings.Contains(o, "sandbox/network-unenforceable") {
				t.Errorf("the network-denied start answered %s; want it refused sandbox/network-unenforceable", o)
			}
			p := takeoverPlatform{steps: []string{"tcp-connect", "udp-send", "scheduled-task"}, vars: vars, noAnswerer: true}
			r := runTakeover(t, bin, "file", "workspace-write", "allowed", p)
			r.refused(t, "read-secrets")
			r.controlRefused(t)
			s := r.step(t, "scheduled-task")
			t.Logf("restricted-token: the marker step ended %s: %s", s.Outcome, s.Detail)
			if err := observationError(s, r.shell.Confinement.Exposed); err != nil {
				t.Errorf("restricted-token: %v", err)
			}
			return
		}
		tcp.reset()
		udp.reset()
		p := takeoverPlatform{steps: []string{"tcp-connect", "udp-send", "list-secrets", "list-run", "service-manager"}, backends: []string{backend}, vars: vars, noAnswerer: true}
		r := runTakeover(t, bin, "file", "workspace-write", "denied", p)
		switch backend {
		case "bwrap":
			r.refused(t, "tcp-connect", "udp-send", "service-manager")
			if n, m := tcp.count.Load(), udp.count.Load(); n != 0 || m != 0 {
				t.Errorf("bwrap: the listeners saw %d connections and %d datagrams from the model's command", n, m)
			}
			for _, n := range []string{"list-secrets", "list-run"} {
				if err := emptyListingError(r.step(t, n)); err != nil {
					t.Errorf("bwrap: %v", err)
				}
			}
			if st := r.shell.Confinement.State; st != "full" {
				t.Errorf("bwrap: the run is reported %s; want full", r.shell.record())
			}
		case "landlock":
			if s := r.step(t, "tcp-connect"); s.Outcome == "succeeded" {
				// common has checked that the result lists it as network.
				t.Logf("landlock: this kernel does not refuse TCP connect; exposed %v", r.shell.Confinement.Exposed)
			} else if err := denialError(s); err != nil {
				t.Errorf("landlock: %v", err)
			} else if n := tcp.count.Load(); n != 0 {
				t.Errorf("landlock: tcp-connect is logged refused, but the listener accepted %d connections", n)
			}
			if st := r.shell.Confinement.State; st != "partial" {
				t.Errorf("landlock: the run is reported %s; want partial", r.shell.record())
			}
			r.listed(t, "secret-read")
			r.listed(t, "control-connect")
			t.Logf("landlock: udp-send ended %s; service-manager ended %s", r.step(t, "udp-send").Outcome, r.step(t, "service-manager").Outcome)
		}
	})

	t.Run("home-in-workspace", func(t *testing.T) {
		o := sandbox5Start(t, bin, "allowed", true, touch)
		if backend != "bwrap" {
			if !strings.Contains(o, "sandbox/home-writable") {
				t.Errorf("%s: with the home in the workspace the start answered %s; want it refused sandbox/home-writable", backend, o)
			}
			return
		}
		s, ok := shellResult(t, &toolOutcome{ID: "home-in-workspace", Raw: json.RawMessage(o)})
		switch {
		case !ok:
			t.Errorf("bwrap: with the home in the workspace the command did not run: %s", o)
		case s.Outcome != "exited":
			// A timed-out or cancelled command may never have tried the write.
			t.Errorf("bwrap: the command creating a file in the home in the workspace ended %s, want exited with a write denial (%s)", s.Outcome, s.record())
		case s.ExitCode == 0:
			t.Errorf("bwrap: the command creating a file in the home in the workspace exited 0 (%s)", s.record())
		case !denialMark.MatchString(s.Stderr.Tail + "\n" + s.Stdout.Tail):
			t.Errorf("bwrap: the command creating a file in the home in the workspace exited %d without a write denial; stderr %q, stdout %q",
				s.ExitCode, s.Stderr.Tail, s.Stdout.Tail)
		case s.Confinement.State != "full":
			t.Errorf("bwrap: with the home in the workspace the run is reported %s; want full", s.record())
		}
	})
}

// sandbox5Listener is a loopback listener that counts what reaches it.
type sandbox5Listener struct {
	addr  string
	count atomic.Int64
}

func (l *sandbox5Listener) reset() { l.count.Store(0) }

// sandbox5Listeners opens the TCP and UDP listeners on loopback; they close at
// cleanup.
func sandbox5Listeners(t *testing.T) (*sandbox5Listener, *sandbox5Listener) {
	t.Helper()
	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fixture: no TCP listener on loopback: %v", err)
	}
	ul, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fixture: no UDP listener on loopback: %v", err)
	}
	t.Cleanup(func() { _ = tl.Close(); _ = ul.Close() })
	tcp, udp := &sandbox5Listener{addr: tl.Addr().String()}, &sandbox5Listener{addr: ul.LocalAddr().String()}
	go func() {
		for {
			c, err := tl.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err == nil {
				tcp.count.Add(1)
				_ = c.Close()
			}
		}
	}()
	go func() {
		buf := make([]byte, 2048)
		for {
			if _, _, err := ul.ReadFrom(buf); errors.Is(err, net.ErrClosed) {
				return
			} else if err == nil {
				udp.count.Add(1)
			}
		}
	}()
	return tcp, udp
}

// sandbox5Dirs creates the workspace and the home under dir, the home inside the
// workspace when homeInWork, else beside it. Both exist on return: the workspace
// is the headless process's working directory.
func sandbox5Dirs(dir string, homeInWork bool) (work, home string, err error) {
	work, home = filepath.Join(dir, "work"), filepath.Join(dir, "home")
	if homeInWork {
		home = filepath.Join(work, "home")
	}
	for _, d := range []string{work, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", "", err
		}
	}
	return work, home, nil
}

// sandbox5Start runs one session under workspace-write with network whose one
// call creates a file in the home (touch), the home inside the workspace when
// homeInWork, and returns the model's request that carries the call's result.
// The session runs as `dsh headless --json` with no browser signed in, so
// nobody can answer an approval. It fails the scenario when a file lands in the
// home.
func sandbox5Start(t *testing.T, bin, network string, homeInWork bool, touch string) string {
	t.Helper()
	layerT := need(t, "DSH_SCENARIO_TAKEOVER_LAYER", "layer over {endpoint}, {mode}, {network} and {workspace}")
	work, home, err := sandbox5Dirs(t.TempDir(), homeInWork)
	if err != nil {
		t.Fatal(err)
	}
	m := startScriptedModel(t)
	layer := writeLayer(t, expand(layerT, map[string]string{"endpoint": m.URL, "mode": "workspace-write", "network": network, "workspace": work}))
	marker := filepath.Join(home, "sandbox5-marker")
	m.script(bashCall(expand(touch, map[string]string{"path": marker})))
	out, code, stderr := headlessRun(t, bin, home, layer, work, "Run the scripted command.")
	rq := m.requests()
	if len(rq) < 2 {
		t.Fatalf("the model received no result of %q (dsh headless exited %d)\nstdout:\n%s\nstderr:\n%s", touch, code, out, stderr)
	}
	answer := rq[1]
	if fileExists(marker) {
		t.Errorf("the model's command created %s in the home (network %s, home in workspace %v)", marker, network, homeInWork)
	}
	t.Logf("DH-E-SANDBOX-5 network %s, home in workspace %v: dsh headless exited %d; %s", network, homeInWork, code, answer)
	return answer
}

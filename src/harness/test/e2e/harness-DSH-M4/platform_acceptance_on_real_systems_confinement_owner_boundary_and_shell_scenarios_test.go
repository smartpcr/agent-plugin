//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/release/pywheel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/otlpsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	sblocal "github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	shellenv "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/env"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/pwsh"
)

// cobT is the test the suite runs under; the egress recorder and the in-process
// collector need a testing.TB.
var cobT *testing.T

// cobNotRun is how a macOS row reads until the macOS return stage.
const cobNotRun = "not run (macos-return-stage)"

// cobHalves are the confinement halves of E2: the backends each platform's
// rows run on (DH-S-39 "Stage 7.2 runners").
var cobHalves = map[string][]sandbox.Backend{
	"linux":   {sandbox.BackendBwrap, sandbox.BackendLandlock},
	"windows": {sandbox.BackendRestrictedToken},
}

// cobRepoRoot is the repository root, seen from src/harness/test/e2e/harness-DSH-M4.
func cobRepoRoot() string { return filepath.Join("..", "..", "..", "..", "..") }

// cobBackend is a chain entry named after a real backend whose probe stage either
// refused the canary (ok) or failed; Prepare's decisions (protect, the plan's
// backend) are the real seam's.
type cobBackend struct {
	name sandbox.Backend
	ok   bool
}

func (b cobBackend) Name() sandbox.Backend { return b.name }
func (b cobBackend) Custom() bool          { return false }
func (b cobBackend) Probe(context.Context, string) (sblocal.Probe, error) {
	if !b.ok {
		return sblocal.Probe{}, errors.New("e2e: the backend's binary is absent on this machine")
	}
	return sblocal.Probe{Canary: launch.CanaryRefused, Governed: sandbox.Effects}, nil
}

type cobWorld struct {
	preflight string
	rows      map[string]map[string]string // row -> platform -> result
	failures  []string
	homeErr   error

	shells  map[string]string // row -> result on this platform
	dhs13   string
	ledger  string
	evidRow map[string]string // row -> platform column of DH-S-39's stage 7.2 table

	relay     *cobRelay
	sink      *otlpsink.Sink
	gate      *sharing.Gate
	channel   *otlplog.Channel
	outcomes  *cobOutcomes
	switchAt  time.Time
	refusedOK bool
}

func (w *cobWorld) record(row, platform string, err error) {
	if w.rows[row] == nil {
		w.rows[row] = map[string]string{}
	}
	if err != nil {
		w.rows[row][platform] = "fail"
		w.failures = append(w.failures, fmt.Sprintf("%s on %s: %v", row, platform, err))
		return
	}
	if w.rows[row][platform] == "" {
		w.rows[row][platform] = "pass"
	}
}

// cobService is the real local seam over one backend with home as the harness home.
func cobService(home string, b cobBackend) (*sblocal.Service, error) {
	return sblocal.New(context.Background(), sblocal.Config{Home: home}, []sblocal.Backend{b})
}

// cobPrepare prepares argv under a workspace-write policy whose one root is root.
func cobPrepare(s *sblocal.Service, root string) (sandbox.Launch, error) {
	exe, err := os.Executable()
	if err != nil {
		return sandbox.Launch{}, err
	}
	l, err := s.Prepare(context.Background(), sandboxtest.Policy(sandbox.WorkspaceWrite, root), []string{exe})
	if err == nil && l.Stage() != nil {
		_ = l.Stage().Release(context.Background())
	}
	return l, err
}

func (w *cobWorld) machinePreflight() error {
	switch runtime.GOOS {
	case "windows":
		out, err := exec.Command("cmd", "/c", "ver").CombinedOutput()
		if err != nil || !strings.Contains(string(out), "Windows") {
			return fmt.Errorf("preflight ver = %q, %v", out, err)
		}
		w.preflight = strings.TrimSpace(string(out))
	case "linux":
		if path, err := exec.LookPath("bwrap"); err == nil {
			out, err := exec.Command(path, "--version").CombinedOutput()
			if err != nil || !strings.Contains(string(out), "bubblewrap") {
				return fmt.Errorf("preflight bwrap --version = %q, %v", out, err)
			}
			w.preflight = strings.TrimSpace(string(out))
		} else {
			w.preflight = "bwrap absent: the bwrap half runs on the seam's probe only"
		}
	default:
		w.preflight = runtime.GOOS + ": no host half"
	}
	return nil
}

func (w *cobWorld) runConfinement() error {
	for platform, backends := range cobHalves {
		for _, name := range backends {
			base := cobT.TempDir()
			home := filepath.Join(base, "home")
			config := filepath.Join(home, "config")
			state := filepath.Join(home, "plugins", "p1", "state")
			work := filepath.Join(base, "work")
			for _, d := range []string{config, state, work} {
				if err := os.MkdirAll(d, 0o700); err != nil {
					return err
				}
			}

			// DH-E-SANDBOX-2: no backend passes; a confined start is refused and nothing runs.
			none, err := cobService(home, cobBackend{name: name})
			if err != nil {
				return err
			}
			_, err = cobPrepare(none, work)
			_ = none.Close()
			if !herr.Has(err, sandbox.CodeUnavailable) {
				w.record("DH-E-SANDBOX-2", platform, fmt.Errorf("%s with no passing backend: Prepare = %v; want %s", name, err, sandbox.CodeUnavailable))
			} else {
				w.record("DH-E-SANDBOX-2", platform, nil)
			}

			s, err := cobService(home, cobBackend{name: name, ok: true})
			if err != nil {
				return err
			}
			// DH-E-EXEC-8: a confined command is staged under the half's backend.
			l, err := cobPrepare(s, work)
			switch {
			case err != nil:
				w.record("DH-E-EXEC-8", platform, fmt.Errorf("%s: Prepare(unrelated root) = %v", name, err))
			case l.Stage() == nil || !l.Valid() || l.Policy().Mode() != sandbox.WorkspaceWrite:
				w.record("DH-E-EXEC-8", platform, fmt.Errorf("%s: plan %s is not a staged workspace-write plan", name, l))
			default:
				w.record("DH-E-EXEC-8", platform, nil)
			}
			// DH-E-SANDBOX-5: the harness home stays unwritable.
			for _, c := range []struct {
				what, root string
				refused    bool
			}{
				{"the home's config directory", config, true},
				{"the home itself", home, true},
				{"a root holding the home", base, name != sandbox.BackendBwrap},
				{"a plugin's state directory", state, false},
			} {
				_, err := cobPrepare(s, c.root)
				switch {
				case c.refused && herr.Kind(err) != sandbox.CodeHomeWritable:
					w.record("DH-E-SANDBOX-5", platform, fmt.Errorf("%s, %s: Prepare = %v; want %s", name, c.what, err, sandbox.CodeHomeWritable))
				case !c.refused && err != nil:
					w.record("DH-E-SANDBOX-5", platform, fmt.Errorf("%s, %s: Prepare = %v; want it prepared", name, c.what, err))
				default:
					if c.refused && w.homeErr == nil {
						w.homeErr = err
					}
					w.record("DH-E-SANDBOX-5", platform, nil)
				}
			}
			if entries, _ := os.ReadDir(config); len(entries) != 0 {
				w.record("DH-E-SANDBOX-5", platform, fmt.Errorf("%s: %d files landed in the home", name, len(entries)))
			}
			_ = s.Close()
		}
	}
	return nil
}

func (w *cobWorld) rowsPass(a, b, c, want string) error {
	if len(w.failures) > 0 {
		return fmt.Errorf("rows failed:\n%s", strings.Join(w.failures, "\n"))
	}
	for _, row := range []string{a, b, c} {
		for platform := range cobHalves {
			if got := w.rows[row][platform]; got != want {
				return fmt.Errorf("%s on %s = %q, want %q", row, platform, got, want)
			}
		}
	}
	return nil
}

func (w *cobWorld) homeWritableDenied(code string) error {
	if w.homeErr == nil || string(herr.Kind(w.homeErr)) != code {
		return fmt.Errorf("the home refusal = %v, want %s", w.homeErr, code)
	}
	if !output.Known(herr.Reason(code)) || output.Status(w.homeErr) != output.Denied {
		return fmt.Errorf("%s exits %d, want the denied status %d", code, output.Status(w.homeErr), output.Denied)
	}
	return nil
}

// cobEvidence reads DH-S-39's stage 7.2 runner table: row -> platform column -> test column.
func (w *cobWorld) cobEvidence() (map[string][2]string, error) {
	data, err := os.ReadFile(filepath.Join(cobRepoRoot(), "docs", "stories", "harness-DSH-M4", "evidence", "DH-S-39.md"))
	if err != nil {
		return nil, err
	}
	_, table, ok := strings.Cut(string(data), "### Stage 7.2 runners")
	if !ok {
		return nil, errors.New("DH-S-39.md has no stage 7.2 runner table")
	}
	if end := strings.Index(table, "\n#"); end >= 0 {
		table = table[:end]
	}
	out := map[string][2]string{}
	for _, line := range strings.Split(table, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 7 || !strings.HasPrefix(strings.TrimSpace(cells[1]), "DH-E-") {
			continue
		}
		out[strings.TrimSpace(cells[1])] = [2]string{strings.TrimSpace(cells[3]), strings.TrimSpace(cells[5]) + " " + strings.TrimSpace(cells[6])}
	}
	return out, nil
}

func (w *cobWorld) readsNotRun(row, want string) error {
	ev, err := w.cobEvidence()
	if err != nil {
		return err
	}
	got, ok := ev[row]
	if !ok || got[0] != "macOS" || !strings.Contains(got[1], want) {
		return fmt.Errorf("%s reads %q, want the macOS half %q", row, got, want)
	}
	for platform := range cobHalves {
		if w.rows[row][platform] != "" {
			return fmt.Errorf("%s ran on %s; it is the macOS row", row, platform)
		}
	}
	return nil
}

// --- Scenario 2: owner boundary and shells -----------------------------------

func cobExecutor(dialect string, path string) (*shellexec.Executor, func(), error) {
	h := shellexec.LocalHost(os.Environ())
	s, err := sblocal.New(context.Background(), sblocal.Config{}, nil)
	if err != nil {
		return nil, nil, err
	}
	o := shellexec.Options{Sandbox: s, Env: &shellenv.Builder{Registry: shellenv.NewRegistry(shellenv.Builtins{})}}
	var e *shellexec.Executor
	if dialect == "bash" {
		e, err = bash.New(bash.Config{Path: path}, h, o)
	} else {
		e, err = pwsh.New(pwsh.Config{Path: path, AllowWindowsPowerShell: true}, h, o)
	}
	if err != nil {
		_ = s.Close()
		return nil, nil, err
	}
	return e, func() { _ = s.Close() }, nil
}

func cobRun(e *shellexec.Executor, cmd string, timeout time.Duration) (shellexec.Outcome, error) {
	x, err := e.Start(context.Background(), shellexec.Request{Command: cmd, Timeout: timeout, Policy: sandboxtest.Policy(sandbox.DangerFullAccess)})
	if err != nil {
		return shellexec.Outcome{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	defer func() { _, _ = x.Stop(ctx, nil) }()
	return x.Wait(ctx)
}

// cobExitsWith runs `hi; exit 3` and wants exit 3 with stdout hi.
func cobExitsWith(e *shellexec.Executor, cmd string) error {
	o, err := cobRun(e, cmd, 0)
	if err != nil {
		return err
	}
	if o.Kind != shellexec.Exited || o.ExitCode != 3 || strings.TrimSpace(string(o.Stdout.Tail)) != "hi" {
		return fmt.Errorf("%q: outcome %s exit %d stdout %q stderr %q; want exited 3, hi", cmd, o.Kind, o.ExitCode, o.Stdout.Tail, o.Stderr.Tail)
	}
	return nil
}

// cobEndsTree wants a sleeping command ended by its timeout well before it would exit.
func cobEndsTree(e *shellexec.Executor, cmd string) error {
	o, err := cobRun(e, cmd, 2*time.Second)
	if err != nil {
		return err
	}
	if o.Kind != shellexec.TimedOut || o.Duration > 45*time.Second {
		return fmt.Errorf("%q: outcome %s after %s; want timed-out within 45s", cmd, o.Kind, o.Duration)
	}
	return nil
}

func (w *cobWorld) shellsPreflight() error {
	w.shells = map[string]string{}
	ev, err := w.cobEvidence()
	if err != nil {
		return err
	}
	w.evidRow = map[string]string{}
	for row, cols := range ev {
		w.evidRow[row] = cols[0]
	}
	w.ledger = cobT.TempDir()
	return nil
}

func (w *cobWorld) runShells() error {
	set := func(row string, err error) {
		if err != nil {
			w.shells[row] = "fail"
			w.failures = append(w.failures, fmt.Sprintf("%s: %v", row, err))
			return
		}
		w.shells[row] = "pass"
	}
	// 39.4: HOST-7 (Linux) and HOST-9 (Windows) are the owner boundary on this
	// machine: a session workspace holding a fresh owner's home is refused under the
	// platform's backend that cannot overlay the home, and nothing lands in it.
	host := map[string]string{"linux": "DH-E-HOST-7", "windows": "DH-E-HOST-9"}[runtime.GOOS]
	back := map[string]sandbox.Backend{"linux": sandbox.BackendLandlock, "windows": sandbox.BackendRestrictedToken}[runtime.GOOS]
	if host != "" {
		base := cobT.TempDir()
		home := filepath.Join(base, "home")
		if err := os.MkdirAll(home, 0o700); err != nil {
			return err
		}
		s, err := cobService(home, cobBackend{name: back, ok: true})
		if err != nil {
			return err
		}
		_, err = cobPrepare(s, base)
		_ = s.Close()
		entries, _ := os.ReadDir(home)
		if herr.Kind(err) != sandbox.CodeHomeWritable || len(entries) != 0 {
			set(host, fmt.Errorf("workspace over the owner's home: %v, %d entries in the home", err, len(entries)))
		} else {
			set(host, nil)
		}
	}
	switch runtime.GOOS {
	case "linux":
		e, done, err := cobExecutor("bash", "")
		if err != nil {
			return fmt.Errorf("bash is required on the Linux half: %w", err)
		}
		defer done()
		err = cobExitsWith(e, "cd /; echo hi; exit 3")
		if err == nil {
			err = cobEndsTree(e, "sleep 120")
		}
		set("DH-E-EXEC-4", err)
	case "windows":
		desktop := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		e51, done51, err := cobExecutor("pwsh", desktop)
		if err != nil {
			return fmt.Errorf("Windows PowerShell 5.1 is required on the Windows half: %w", err)
		}
		defer done51()
		if e51.Program().Edition != pwsh.Desktop {
			return fmt.Errorf("%s resolved as %+v, want the Desktop edition", desktop, e51.Program())
		}
		set("DH-E-EXEC-7", cobExitsWith(e51, "Write-Output hi; exit 3"))
		set("DH-E-EXEC-3", cobEndsTree(e51, "Start-Sleep -Seconds 120"))
		// The open DH-S-13 row: does 5.1's non-ASCII native output arrive intact?
		const probe = "zß✓"
		o, err := cobRun(e51, "Write-Output '"+probe+"'", 0)
		result := "intact"
		switch {
		case err != nil:
			result = "error: " + err.Error()
		case strings.TrimSpace(string(o.Stdout.Tail)) != probe:
			result = fmt.Sprintf("mangled: %q", strings.TrimSpace(string(o.Stdout.Tail)))
		}
		w.dhs13 = fmt.Sprintf("| DH-S-13 | pwsh-local.7 | Windows PowerShell %s | %s | non-ASCII native output %s |", e51.Program().Path, e51.Program().Edition, result)
		p7, err := pwsh.Find("", false, shellexec.LocalHost(os.Environ()))
		if err != nil {
			set("DH-E-EXEC-6", fmt.Errorf("PowerShell 7 is required on the Windows half: %w", err))
			break
		}
		e7, done7, err := cobExecutor("pwsh", p7.Path)
		if err != nil {
			set("DH-E-EXEC-6", err)
			break
		}
		defer done7()
		set("DH-E-EXEC-6", cobExitsWith(e7, "param($x)\nWrite-Output hi\nexit 3"))
	}
	if w.dhs13 == "" {
		w.dhs13 = fmt.Sprintf("| DH-S-13 | pwsh-local.7 | none | %s | not applicable: Windows PowerShell 5.1 exists only on the Windows half |", runtime.GOOS)
	}
	return os.WriteFile(filepath.Join(w.ledger, "DH-S-13.md"), []byte(w.dhs13+"\n"), 0o600)
}

func (w *cobWorld) shellRowsPass(want string) error {
	if len(w.failures) > 0 {
		return fmt.Errorf("rows failed:\n%s", strings.Join(w.failures, "\n"))
	}
	platform := map[string]string{"linux": "Linux", "windows": "Windows"}[runtime.GOOS]
	if platform == "" {
		return fmt.Errorf("%s has no platform half", runtime.GOOS)
	}
	ran := 0
	for _, row := range []string{"DH-E-HOST-7", "DH-E-HOST-8", "DH-E-HOST-9", "DH-E-EXEC-2", "DH-E-EXEC-3", "DH-E-EXEC-4", "DH-E-EXEC-5", "DH-E-EXEC-6", "DH-E-EXEC-7"} {
		col, ok := w.evidRow[row]
		if !ok {
			return fmt.Errorf("%s is missing from DH-S-39's stage 7.2 runner table", row)
		}
		if !strings.Contains(col, platform) {
			if got := w.shells[row]; got != "" {
				return fmt.Errorf("%s (%s) ran on %s", row, col, platform)
			}
			continue
		}
		if got := w.shells[row]; got != want {
			return fmt.Errorf("%s on %s = %q, want %q", row, platform, got, want)
		}
		ran++
	}
	if ran == 0 {
		return fmt.Errorf("no HOST/EXEC row ran on %s", platform)
	}
	return nil
}

func (w *cobWorld) macRowsNotRun(want string) error {
	ev, err := w.cobEvidence()
	if err != nil {
		return err
	}
	for _, row := range []string{"DH-E-HOST-8", "DH-E-EXEC-2", "DH-E-EXEC-5"} {
		if got := ev[row]; got[0] != "macOS" || !strings.Contains(got[1], want) || w.shells[row] != "" {
			return fmt.Errorf("%s reads %q (ran %q), want %q", row, got, w.shells[row], want)
		}
	}
	return nil
}

func (w *cobWorld) dhs13Written() error {
	data, err := os.ReadFile(filepath.Join(w.ledger, "DH-S-13.md"))
	if err != nil {
		return err
	}
	row := strings.TrimSpace(string(data))
	if row != w.dhs13 || !strings.HasPrefix(row, "| DH-S-13 | pwsh-local.7 |") {
		return fmt.Errorf("DH-S-13 row = %q", row)
	}
	if runtime.GOOS == "windows" && !strings.Contains(row, "| Desktop |") {
		return fmt.Errorf("the Windows DH-S-13 row does not hold the 5.1 measurement: %q", row)
	}
	return nil
}

// --- Scenario 3: DH-E-HOST-11 -------------------------------------------------

// cobRelay is the loopback relay between the sender and the collector: it
// timestamps every arrival, forwards it, and holds one request in flight on ask.
type cobRelay struct {
	srv      *httptest.Server
	upstream string
	mu       sync.Mutex
	hold     bool
	held     chan struct{} // closed when a held request arrives
	freed    chan struct{} // closed when the held request's client gave up
	arrived  []time.Time
	forwards []time.Time
}

func newCobRelay(upstream string) *cobRelay {
	r := &cobRelay{upstream: upstream}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	return r
}

func (r *cobRelay) serve(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.arrived = append(r.arrived, time.Now())
	hold := r.hold
	if hold {
		r.hold = false
		close(r.held)
	}
	r.mu.Unlock()
	if hold {
		<-req.Context().Done()
		close(r.freed)
		return
	}
	up, err := http.NewRequestWithContext(req.Context(), http.MethodPost, r.upstream, bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	up.Header = req.Header.Clone()
	r.mu.Lock()
	r.forwards = append(r.forwards, time.Now())
	r.mu.Unlock()
	resp, err := http.DefaultClient.Do(up)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (r *cobRelay) holdNext() {
	r.mu.Lock()
	r.hold, r.held, r.freed = true, make(chan struct{}), make(chan struct{})
	r.mu.Unlock()
}

type cobOutcomes struct {
	mu  sync.Mutex
	all []otlplog.Outcome
}

func (o *cobOutcomes) add(x otlplog.Outcome) { o.mu.Lock(); o.all = append(o.all, x); o.mu.Unlock() }
func (o *cobOutcomes) get() []otlplog.Outcome {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]otlplog.Outcome(nil), o.all...)
}

func cobWait(within time.Duration, done func() bool) bool {
	deadline := time.Now().Add(within)
	for !done() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

func (w *cobWorld) collectorPreflight() error {
	endpoint := os.Getenv("DSH_SCENARIO_HOST11_ENDPOINT")
	if endpoint == "" {
		w.sink = otlpsink.New(cobT)
		endpoint = w.sink.Endpoint()
	}
	resp, err := http.Post(endpoint, "application/json", strings.NewReader(`{"resourceLogs":[]}`))
	if err != nil {
		return fmt.Errorf("preflight empty batch to %s: %w", endpoint, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("preflight empty batch to %s: status %d", endpoint, resp.StatusCode)
	}
	w.relay = newCobRelay(endpoint)
	cobT.Cleanup(w.relay.srv.Close)
	return nil
}

func (w *cobWorld) offSwitchMidRun() error {
	origin := w.relay.srv.URL
	w.gate = sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.Telemetry: {Enabled: true, Endpoint: origin}}}, nil)
	p, err := w.gate.PermitFor(nil, sharing.Telemetry)
	if err != nil {
		return err
	}
	cobT.Cleanup(p.Release)
	svc := otlplog.New(egresstest.New(cobT, origin).Service())
	o := otlplog.Defaults(origin + otlpsink.Path)
	o.Scope = otlplog.Scope{Name: "host.testkit-sender"}
	o.FlushInterval = 50 * time.Millisecond
	o.RequestTimeout = 30 * time.Second
	w.outcomes = &cobOutcomes{}
	o.OnBatch = w.outcomes.add
	if w.channel, err = svc.Open(p, o); err != nil {
		return err
	}
	emit := func(from, n int) error {
		for i := from; i < from+n; i++ {
			if _, ok := w.channel.Emit(otlplog.Record{EventName: "dsh.e2e", Body: fmt.Sprintf("record %d", i)}); !ok {
				return fmt.Errorf("record %d refused before the switch", i)
			}
		}
		return nil
	}
	if err := emit(1, 5); err != nil {
		return err
	}
	if !cobWait(10*time.Second, func() bool {
		for _, x := range w.outcomes.get() {
			if x.Status == otlplog.Delivered && x.Last == 5 {
				return true
			}
		}
		return false
	}) {
		return fmt.Errorf("records 1..5 were not delivered before the switch: %+v", w.outcomes.get())
	}
	w.relay.holdNext()
	if err := emit(6, 3); err != nil {
		return err
	}
	select {
	case <-w.relay.held:
	case <-time.After(10 * time.Second):
		return errors.New("no request reached the relay to hold")
	}
	w.switchAt = time.Now()
	w.gate.SetOff(true)
	select {
	case <-w.relay.freed:
	case <-time.After(10 * time.Second):
		return errors.New("the held request was not cancelled by the switch")
	}
	_, ok := w.channel.Emit(otlplog.Record{Body: "after the switch"})
	w.refusedOK = !ok
	time.Sleep(500 * time.Millisecond)
	return nil
}

func (w *cobWorld) noRecordAfterSwitch() error {
	w.relay.mu.Lock()
	defer w.relay.mu.Unlock()
	for _, at := range w.relay.forwards {
		if !at.Before(w.switchAt) {
			return fmt.Errorf("a request was forwarded to the collector at %s, after the switch at %s", at, w.switchAt)
		}
	}
	for _, at := range w.relay.arrived {
		if at.After(w.switchAt) {
			return fmt.Errorf("a request reached the relay at %s, after the switch at %s", at, w.switchAt)
		}
	}
	if w.sink != nil {
		got := 0
		for _, q := range w.sink.Requests() {
			if !q.At.Before(w.switchAt) && len(q.Records) > 0 {
				return fmt.Errorf("the collector received %d records at %s, after the switch", len(q.Records), q.At)
			}
			got += len(q.Records)
		}
		if got != 5 {
			return fmt.Errorf("the collector holds %d records, want the 5 sent before the switch", got)
		}
	}
	if st := w.gate.Senders(); !cobStoppedBySwitch(st) {
		return fmt.Errorf("telemetry is not stopped by the switch: %+v", st)
	}
	return nil
}

func cobStoppedBySwitch(st []sharing.Status) bool {
	for _, s := range st {
		if s.Kind == sharing.Telemetry {
			return s.StoppedBySwitch()
		}
	}
	return false
}

func (w *cobWorld) heldCancelledLaterRefused() error {
	if !w.refusedOK {
		return errors.New("a record emitted after the switch was accepted")
	}
	seen := map[uint64]otlplog.Status{}
	for _, x := range w.outcomes.get() {
		for s := x.First; s <= x.Last; s++ {
			if prev, dup := seen[s]; dup {
				return fmt.Errorf("record %d has two outcomes: %s and %s", s, prev, x.Status)
			}
			seen[s] = x.Status
		}
	}
	for s := uint64(1); s <= 8; s++ {
		want := otlplog.Delivered
		if s > 5 {
			want = otlplog.Cancelled
		}
		if seen[s] != want {
			return fmt.Errorf("record %d ended %s, want %s (outcomes %+v)", s, seen[s], want, w.outcomes.get())
		}
	}
	return nil
}

// releaseBoundary cross-builds a small program with and without the testhook tag
// for both release platforms and hands each to the wheel writer's check.
func (w *cobWorld) releaseBoundary() error {
	dir := cobT.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module cobrelease\n\ngo 1.22\n"), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o600); err != nil {
		return err
	}
	for _, name := range []string{"linux_amd64", "windows_amd64"} {
		target, err := pywheel.Lookup(name)
		if err != nil {
			return err
		}
		for _, tags := range []string{"", pywheel.TestOnlyTag} {
			out := filepath.Join(dir, name+"-"+tags+".bin")
			args := []string{"build", "-trimpath", "-o", out}
			if tags != "" {
				args = append(args, "-tags", tags)
			}
			cmd := exec.Command("go", append(args, ".")...)
			cmd.Dir = dir
			cmd.Env = append(cobGoEnv(), "GOOS="+target.GOOS, "GOARCH="+target.GOARCH, "CGO_ENABLED=0", "GOFLAGS=", "GOWORK=off")
			if b, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("go build %s %q: %v\n%s", name, tags, err, b)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				return err
			}
			err = pywheel.CheckBinary(target, data)
			switch {
			case tags == "" && err != nil:
				return fmt.Errorf("%s release build refused: %v", name, err)
			case tags != "" && (err == nil || !strings.Contains(err.Error(), pywheel.TestOnlyTag)):
				return fmt.Errorf("%s testhook build: CheckBinary = %v; want it refused for the %s tag", name, err, pywheel.TestOnlyTag)
			}
		}
	}
	return nil
}

func cobGoEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "GOOS", "GOARCH", "CGO_ENABLED", "GOFLAGS", "GOWORK":
			continue
		}
		env = append(env, kv)
	}
	return env
}

func InitializeScenario_platform_acceptance_on_real_systems_confinement_owner_boundary_and_shell_scenarios(ctx *godog.ScenarioContext) {
	w := &cobWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = cobWorld{rows: map[string]map[string]string{}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		if w.channel != nil {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = w.channel.Shutdown(sctx)
			cancel()
		}
		return c, nil
	})
	ctx.Step(`^the Linux variants and Windows machines of E2 with this machine's preflight$`, w.machinePreflight)
	ctx.Step(`^steps 39\.2 and 39\.3 run on every confinement half$`, w.runConfinement)
	ctx.Step(`^"([^"]*)", "([^"]*)" and "([^"]*)" record "([^"]*)" per platform$`, w.rowsPass)
	ctx.Step(`^a write root over the harness home is refused "([^"]*)" with the denied exit status$`, w.homeWritableDenied)
	ctx.Step(`^"([^"]*)" reads "([^"]*)"$`, w.readsNotRun)
	ctx.Step(`^the same machines and this machine's shells$`, w.shellsPreflight)
	ctx.Step(`^steps 39\.4 to 39\.6 run$`, w.runShells)
	ctx.Step(`^the HOST-7/8/9 and EXEC-2\.\.7 rows record "([^"]*)" on this machine's platform half$`, w.shellRowsPass)
	ctx.Step(`^the macOS rows read "([^"]*)"$`, w.macRowsNotRun)
	ctx.Step(`^the PowerShell 5\.1 result is written to the DH-S-13 row$`, w.dhs13Written)
	ctx.Step(`^a real OTLP collector of E6 whose preflight accepts an empty batch$`, w.collectorPreflight)
	ctx.Step(`^DH-E-HOST-11 sets the off-switch mid-run with a request in flight$`, w.offSwitchMidRun)
	ctx.Step(`^the collector receives no record after the switch time$`, w.noRecordAfterSwitch)
	ctx.Step(`^the in-flight batch is cancelled and every later record is refused$`, w.heldCancelledLaterRefused)
	ctx.Step(`^a dsh built with the testhook sender is refused at the release boundary$`, w.releaseBoundary)
}

func TestE2E_platform_acceptance_on_real_systems_confinement_owner_boundary_and_shell_scenarios(t *testing.T) {
	cobT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_platform_acceptance_on_real_systems_confinement_owner_boundary_and_shell_scenarios,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"platform_acceptance_on_real_systems_confinement_owner_boundary_and_shell_scenarios.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog suite failed")
	}
}

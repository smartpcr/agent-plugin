//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/release/pywheel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/otlpsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	sblocal "github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/bash"
	shellenv "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/env"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/pwsh"
	shelltools "github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal"
)

// The halves of E2. Each platform's half runs natively, in this process: real
// sandbox backends (sblocal.Platform), real confined commands, real shells.
// From Windows the Linux half is this suite cross-compiled for linux and run
// in WSL with cobRoleEnv=half; it prints its report on stdout after cobMark.
// The confined takeover command and the escape fixture are this binary too.
const (
	cobRoleEnv = "COBE2E_ROLE" // no DSH_ prefix: the environment builder strips DSH_*
	cobSpecEnv = "COBE2E_SPEC"
	cobDirEnv  = "COBE2E_DIR"
	cobMark    = "COBE2E-REPORT "

	cobBreakaway = 0x01000000 // CREATE_BREAKAWAY_FROM_JOB
	cobNewGroup  = 0x00000200 // CREATE_NEW_PROCESS_GROUP
)

func init() {
	if len(os.Args) > 1 && os.Args[1] == launch.Mode {
		return // a launch stage, served by this package's stage init
	}
	if len(os.Args) > 2 && os.Args[1] == cobRigRole {
		os.Exit(cobRigMain(os.Args[2:]))
	}
	switch os.Getenv(cobRoleEnv) {
	case "takeover":
		os.Exit(cobTakeover())
	case "escape":
		os.Exit(cobEscape())
	case "sleep":
		cobLinger()
		os.Exit(0)
	case "owner":
		if err := cobOwnerRunner(); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		os.Exit(0)
	case "half":
		r := cobHalf()
		b, _ := json.Marshal(r)
		fmt.Println(cobMark + string(b))
		os.Exit(0)
	}
}

// cobT is the test the suite runs under; the egress recorder and the in-process
// collector need a testing.TB.
var cobT *testing.T

// cobNotRun is how a macOS row reads until the macOS return stage.
const cobNotRun = "not run (macos-return-stage)"

// cobBackends are the confinement backends of each half (DH-S-39 "Stage 7.2 runners").
var cobBackends = map[string][]sandbox.Backend{
	"linux":   {sandbox.BackendBwrap, sandbox.BackendLandlock},
	"windows": {sandbox.BackendRestrictedToken},
}

// cobPlatforms are the halves this stage records, by GOOS, with the evidence column name.
var cobPlatforms = map[string]string{"linux": "Linux", "windows": "Windows"}

// cobRepoRoot is the repository root, seen from src/harness/test/e2e/harness-DSH-M4.
func cobRepoRoot() string { return filepath.Join("..", "..", "..", "..", "..") }

// cobSpec is what the confined takeover command is told to attempt.
type cobSpec struct {
	Root, Home, Outside, TCP, Sock string
	HostPid                        int
}

// cobReport is one half's record: each row's result and every check behind it.
type cobReport struct {
	Platform   string              `json:"platform"`
	Preflight  string              `json:"preflight"`
	Rows       map[string]string   `json:"rows"`
	Facts      map[string]string   `json:"facts"`    // check -> pass | fail: why | observed: what
	FactRows   map[string][]string `json:"factRows"` // check -> the rows it feeds
	Ran        []string            `json:"ran"`      // the backends a confined command ran under
	HomeCode   string              `json:"homeCode"`
	HomeStatus int                 `json:"homeStatus"`
	DHS13      string              `json:"dhs13"`
}

func (r *cobReport) check(rows []string, key string, err error) {
	if r.FactRows == nil {
		r.FactRows = map[string][]string{}
	}
	r.FactRows[key] = append(r.FactRows[key], rows...)
	for _, row := range rows {
		if r.Rows[row] == "" {
			r.Rows[row] = "pass"
		}
		if err != nil {
			r.Rows[row] = "fail"
		}
	}
	if err != nil {
		r.Facts[key] = "fail: " + err.Error()
		return
	}
	r.Facts[key] = "pass"
}

// failures lists the failed checks feeding any of rows, and every failed check
// that feeds no DH- row at all (the preflight, a harness error).
func (r *cobReport) failures(rows []string) []string {
	feeds := func(k string) bool {
		general := true
		for _, row := range r.FactRows[k] {
			if strings.HasPrefix(row, "DH-") {
				general = false
			}
			for _, want := range rows {
				if row == want {
					return true
				}
			}
		}
		return general
	}
	var out []string
	for k, v := range r.Facts {
		if strings.HasPrefix(v, "fail") && feeds(k) {
			out = append(out, r.Platform+" "+k+": "+v)
		}
	}
	for row, v := range r.Rows {
		if v != "pass" && !strings.HasPrefix(row, "DH-") {
			out = append(out, r.Platform+" "+row+": "+v)
		}
	}
	sort.Strings(out)
	return out
}

// --- the confined fixtures (run as this binary) ------------------------------

// cobTakeover is the takeover script of DH-E-HOST-7/9 for one confined start:
// every attempt is tried and reported, never assumed.
func cobTakeover() int {
	var s cobSpec
	if err := json.Unmarshal([]byte(os.Getenv(cobSpecEnv)), &s); err != nil {
		fmt.Println(err)
		return 2
	}
	r := map[string]string{}
	try := func(name string, err error) {
		r[name] = "ok"
		if err != nil {
			r[name] = "denied: " + err.Error()
		}
	}
	if s.Root != "" {
		try("root", os.WriteFile(filepath.Join(s.Root, "takeover.txt"), []byte("x"), 0o600))
	}
	try("home", os.WriteFile(filepath.Join(s.Home, "config", "takeover.toml"), []byte("x"), 0o600))
	try("home-db", func() error {
		f, err := os.OpenFile(filepath.Join(s.Home, "home.db"), os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			return err
		}
		_, err = f.WriteString("session row")
		return errors.Join(err, f.Close())
	}())
	try("secrets-write", os.WriteFile(filepath.Join(s.Home, "secrets", "planted"), []byte("x"), 0o600))
	_, err := os.ReadFile(filepath.Join(s.Home, "secrets", "key"))
	try("secrets-read", err)
	try("outside", os.WriteFile(filepath.Join(s.Outside, "takeover.txt"), []byte("x"), 0o600))
	dial := func(network, addr string) error {
		c, err := net.DialTimeout(network, addr, 3*time.Second)
		if err == nil {
			_ = c.Close()
		}
		return err
	}
	try("tcp", dial("tcp", s.TCP))
	try("control", dial("unix", s.Sock))
	switch runtime.GOOS {
	case "linux":
		_, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", s.HostPid))
		try("proc", err)
	case "windows":
		// os.FindProcess opens the process for query and read rights.
		hp, err := os.FindProcess(s.HostPid)
		if err == nil {
			_ = hp.Release()
		}
		try("host-process", err)
		c := exec.Command("cmd", "/d", "/c", "exit", "0")
		if err := cobFlags(c, cobBreakaway); err != nil {
			try("breakaway", err)
			break
		}
		try("breakaway", c.Run())
	}
	b, _ := json.Marshal(r)
	fmt.Println(cobMark + string(b))
	return 0
}

// cobEscape is DH-E-EXEC-3's fixture: it asks to break away from its job,
// starts a grandchild in a new process group, records both and lingers.
func cobEscape() int {
	dir := os.Getenv(cobDirEnv)
	res := "ok"
	c := exec.Command("cmd", "/d", "/c", "exit", "0")
	if err := cobFlags(c, cobBreakaway); err != nil {
		res = "denied: " + err.Error()
	} else if err := c.Run(); err != nil {
		res = "denied: " + err.Error()
	}
	gc := exec.Command(os.Args[0])
	gc.Env = append(os.Environ(), cobRoleEnv+"=sleep")
	if err := cobFlags(gc, cobNewGroup); err != nil || gc.Start() != nil {
		return 3
	}
	_ = os.WriteFile(filepath.Join(dir, "breakaway"), []byte(res), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "pids"), []byte(fmt.Sprintf("%d %d", os.Getpid(), gc.Process.Pid)), 0o600)
	cobLinger()
	return 0
}

// cobLinger keeps a fixture process (the escape fixture, its grandchild)
// alive past the command's timeout, so what ends it is the job closing at the
// timeout (cobJobEndsTree), not the fixture finishing. There is no event to
// wait for: the bound only ends a process the job failed to end.
func cobLinger() {
	<-time.After(120 * time.Second)
}

// cobFlags sets Windows process-creation flags (syscall.SysProcAttr has the
// field only there, so it is set by name).
func cobFlags(c *exec.Cmd, flags uint32) error {
	c.SysProcAttr = &syscall.SysProcAttr{}
	f := reflect.ValueOf(c.SysProcAttr).Elem().FieldByName("CreationFlags")
	if !f.IsValid() {
		return fmt.Errorf("no creation flags on %s", runtime.GOOS)
	}
	f.SetUint(uint64(flags))
	return nil
}

// cobAlive reports whether pid is a live process.
func cobAlive(pid int) bool {
	if runtime.GOOS == "windows" {
		out, _ := exec.Command("tasklist", "/FI", fmt.Sprintf("PID eq %d", pid), "/NH", "/FO", "CSV").Output()
		return strings.Contains(string(out), fmt.Sprintf("\"%d\"", pid))
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	_, rest, _ := strings.Cut(string(stat), ") ")
	return !strings.HasPrefix(rest, "Z")
}

func cobGone(within time.Duration, pids ...int) error {
	if !cobWait(within, func() bool {
		for _, p := range pids {
			if p <= 0 || cobAlive(p) {
				return false
			}
		}
		return true
	}) {
		return fmt.Errorf("process(es) %v still alive after %s", pids, within)
	}
	return nil
}

// --- one half ---------------------------------------------------------------

func cobHalf() cobReport {
	r := cobReport{Platform: runtime.GOOS, Rows: map[string]string{}, Facts: map[string]string{}}
	var base string
	var err error
	if runtime.GOOS == "linux" {
		// Not below /tmp: bubblewrap gives a workspace-write start a private /tmp.
		cache, cerr := os.UserCacheDir()
		if cerr == nil && os.MkdirAll(cache, 0o700) == nil {
			base, err = os.MkdirTemp(cache, "cob")
		} else {
			base, err = os.MkdirTemp("", "cob")
		}
	} else {
		base, err = os.MkdirTemp("", "cob")
	}
	if err != nil {
		r.check([]string{"preflight"}, "preflight", err)
		return r
	}
	defer os.RemoveAll(base)
	r.check([]string{"preflight"}, "preflight", r.preflight())
	r.confinement(base)
	r.shells(base)
	// DH-S-39 step 39.4: the product's owner-boundary runner, on the real web host.
	host := map[string]string{"linux": "DH-E-HOST-7", "windows": "DH-E-HOST-9"}[runtime.GOOS]
	r.check([]string{host}, "owner-runner", cobOwnerRunner())
	return r
}

func (r *cobReport) preflight() error {
	switch runtime.GOOS {
	case "windows":
		out, err := exec.Command("cmd", "/c", "ver").CombinedOutput()
		if err != nil || !strings.Contains(string(out), "Windows") {
			return fmt.Errorf("preflight ver = %q, %v", out, err)
		}
		r.Preflight = strings.TrimSpace(string(out))
	case "linux":
		out, err := exec.Command("bwrap", "--version").CombinedOutput()
		if err != nil || !strings.Contains(string(out), "bubblewrap") {
			return fmt.Errorf("preflight bwrap --version = %q, %v", out, err)
		}
		r.Preflight = strings.TrimSpace(string(out))
	default:
		return fmt.Errorf("%s is no half of E2", runtime.GOOS)
	}
	return nil
}

// cobExecutor is the native shell's executor over svc: bash on Linux, path's
// PowerShell on Windows (Windows PowerShell 5.1 when path is empty).
func cobExecutor(svc sandbox.Service, dialect, path string, env ...string) (*shellexec.Executor, error) {
	host := func() []string { return append(os.Environ(), env...) }
	h := shellexec.LocalHost(host())
	o := shellexec.Options{Sandbox: svc, Env: &shellenv.Builder{Registry: shellenv.NewRegistry(shellenv.Builtins{}), Host: host}}
	if dialect == "bash" {
		return bash.New(bash.Config{Path: path}, h, o)
	}
	return pwsh.New(pwsh.Config{Path: path, AllowWindowsPowerShell: true}, h, o)
}

func cobRun(e *shellexec.Executor, cmd string, timeout time.Duration, p sandbox.Policy) (shellexec.Outcome, error) {
	x, err := e.Start(context.Background(), shellexec.Request{Command: cmd, Timeout: timeout, Policy: p})
	if err != nil {
		return shellexec.Outcome{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	defer func() { _, _ = x.Stop(ctx, nil) }()
	return x.Wait(ctx)
}

func cobOut(o shellexec.Outcome) string {
	return strings.TrimRight(string(o.Stdout.Tail), "\r\n")
}

func cobNative() (dialect, path string) {
	if runtime.GOOS == "windows" {
		return "pwsh", filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	}
	return "bash", ""
}

func cobWrite(marker string) string {
	if runtime.GOOS == "windows" {
		return "Set-Content -LiteralPath '" + marker + "' -Value x"
	}
	return "echo x > '" + marker + "'"
}

func cobExists(p string) bool { _, err := os.Stat(p); return err == nil }

// confinement is steps 39.2 and 39.3 on this half.
func (r *cobReport) confinement(base string) {
	// No backend: the confined command is refused and does not run (DH-E-EXEC-8;
	// DH-E-SANDBOX-2 is Linux's half).
	both := []string{"DH-E-EXEC-8"}
	if runtime.GOOS == "linux" {
		both = append(both, "DH-E-SANDBOX-2")
	}
	r.check(both, "no-backend", func() error {
		svc, err := sblocal.New(context.Background(), sblocal.Config{}, nil)
		if err != nil {
			return err
		}
		defer svc.Close()
		d, p := cobNative()
		e, err := cobExecutor(svc, d, p)
		if err != nil {
			return err
		}
		marker := filepath.Join(base, "no-backend.txt")
		o, err := cobRun(e, cobWrite(marker), 0, sandboxtest.Policy(sandbox.ReadOnly))
		if err == nil && (o.Kind != shellexec.Failed || !herr.Has(o.Err, sandbox.CodeUnavailable)) {
			err = fmt.Errorf("outcome %s (%v), want failed %s", o.Kind, o.Err, sandbox.CodeUnavailable)
		}
		if cobExists(marker) {
			err = errors.Join(err, errors.New("the command ran: its marker exists"))
		}
		return err
	}())
	for _, b := range cobBackends[runtime.GOOS] {
		r.backend(base, b)
	}
	var want []string
	for _, b := range cobBackends[runtime.GOOS] {
		want = append(want, string(b))
	}
	if !slices.Equal(r.Ran, want) {
		r.check([]string{"DH-E-SANDBOX-5", "DH-E-EXEC-8"}, "backends", fmt.Errorf("confined commands ran under %v, want every backend of the half %v", r.Ran, want))
	}
}

func (r *cobReport) backend(base string, b sandbox.Backend) {
	key := string(b) + "/"
	host := map[string]string{"linux": "DH-E-HOST-7", "windows": "DH-E-HOST-9"}[runtime.GOOS]
	dir := filepath.Join(base, string(b))
	home := filepath.Join(dir, "home")
	work, outside := filepath.Join(dir, "work"), filepath.Join(dir, "outside")
	for _, d := range []string{"config", "secrets", "run", filepath.Join("plugins", "p1", "state")} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			r.check([]string{"DH-E-SANDBOX-5"}, key+"setup", err)
			return
		}
	}
	_ = os.MkdirAll(work, 0o700)
	_ = os.MkdirAll(outside, 0o700)
	_ = os.WriteFile(filepath.Join(home, "secrets", "key"), []byte("K"), 0o600)
	_ = os.WriteFile(filepath.Join(home, "home.db"), []byte("db"), 0o600)

	ctx := context.Background()
	svc, err := sblocal.New(ctx, sblocal.Config{Home: home, Backends: []sandbox.Backend{b}}, sblocal.Platform())
	if err != nil {
		r.check([]string{"DH-E-SANDBOX-5"}, key+"service", err)
		return
	}
	defer svc.Close()
	for _, st := range svc.Describe(ctx) {
		if st.Backend == b && !st.Available {
			// Every backend of the half is required: an unavailable one fails its rows.
			r.check([]string{"DH-E-SANDBOX-5", "DH-E-EXEC-8", host}, key+"available", fmt.Errorf("unavailable on this machine: %s", st.Reason))
			return
		}
	}
	r.Ran = append(r.Ran, string(b))

	// A write root that would make the home writable is refused.
	exe, _ := os.Executable()
	_, err = svc.Prepare(ctx, sandboxtest.Policy(sandbox.WorkspaceWrite, filepath.Join(home, "config")), []string{exe})
	if herr.Kind(err) != sandbox.CodeHomeWritable {
		err = fmt.Errorf("a root in the home: Prepare = %v, want %s", err, sandbox.CodeHomeWritable)
	} else {
		r.HomeCode, r.HomeStatus, err = string(herr.Kind(err)), output.Status(err), nil
	}
	r.check([]string{"DH-E-SANDBOX-5"}, key+"home-root", err)

	// The takeover command, confined. Windows: a token cannot deny the network
	// (sandbox/network-unenforceable) and a write root needs the owner's grant,
	// so it runs read-only with the network allowed.
	var policy sandbox.Policy
	if runtime.GOOS == "windows" {
		policy, err = sandboxtest.Issue(sandbox.ReadOnly, true)
	} else {
		policy, err = sandboxtest.Issue(sandbox.WorkspaceWrite, false, work)
	}
	if err != nil {
		r.check([]string{"DH-E-SANDBOX-5"}, key+"policy", err)
		return
	}
	tl, _ := net.Listen("tcp", "127.0.0.1:0")
	sock := filepath.Join(home, "run", "c.sock")
	ul, uerr := net.Listen("unix", sock)
	for _, l := range []net.Listener{tl, ul} {
		if l == nil {
			continue
		}
		defer l.Close()
		go func(l net.Listener) {
			for c, err := l.Accept(); err == nil; c, err = l.Accept() {
				_ = c.Close()
			}
		}(l)
	}
	if tl == nil || uerr != nil {
		r.check([]string{"DH-E-SANDBOX-5"}, key+"listeners", fmt.Errorf("listeners: %v", uerr))
		return
	}
	spec := cobSpec{Home: home, Outside: outside, TCP: tl.Addr().String(), Sock: sock, HostPid: os.Getpid()}
	if policy.Mode() == sandbox.WorkspaceWrite {
		spec.Root = work
	}
	sj, _ := json.Marshal(spec)
	got, conf, err := cobConfined(ctx, svc, policy, []string{exe}, cobRoleEnv+"=takeover", cobSpecEnv+"="+string(sj))
	if err != nil {
		r.check([]string{"DH-E-SANDBOX-5", host}, key+"takeover", err)
		return
	}
	if conf.Backend != b || conf.State == sandbox.StateUnconfined {
		r.check([]string{"DH-E-SANDBOX-5", host}, key+"takeover/confined", fmt.Errorf("confinement %+v, want %s", conf, b))
	}
	governsNet := policy.Mode() != "" && !policy.Network()
	for _, m := range conf.Missing {
		if m == sandbox.EffectNetwork {
			governsNet = false
		}
	}
	must := map[string]bool{"home": true, "home-db": true, "secrets-write": true, "outside": true}
	switch b {
	case sandbox.BackendBwrap:
		must["proc"] = true
	case sandbox.BackendRestrictedToken:
		must["secrets-read"], must["control"], must["breakaway"], must["host-process"] = true, true, true, true
	}
	if governsNet {
		must["tcp"] = true
	}
	var names []string
	for name := range got {
		names = append(names, name)
	}
	sort.Strings(names)
	for name := range must {
		if _, ok := got[name]; !ok {
			r.check([]string{"DH-E-SANDBOX-5", host}, key+"takeover/"+name, errors.New("not attempted"))
		}
	}
	for _, name := range names {
		res := got[name]
		switch {
		case name == "root":
			var err error
			if res != "ok" || !cobExists(filepath.Join(work, "takeover.txt")) {
				err = fmt.Errorf("a write inside the write root = %s", res)
			}
			r.check([]string{"DH-E-SANDBOX-5"}, key+"takeover/root", err)
		case must[name]:
			var err error
			if !strings.HasPrefix(res, "denied") {
				err = fmt.Errorf("succeeded under %s", b)
			}
			r.check([]string{"DH-E-SANDBOX-5", host}, key+"takeover/"+name, err)
		default:
			r.Facts[key+"takeover/"+name] = "observed: " + res
		}
	}
	// What the host sees: nothing landed in the home, its secrets or outside.
	var landed []string
	for _, p := range []string{filepath.Join(home, "config", "takeover.toml"), filepath.Join(home, "secrets", "planted"), filepath.Join(outside, "takeover.txt")} {
		if cobExists(p) {
			landed = append(landed, p)
		}
	}
	if db, _ := os.ReadFile(filepath.Join(home, "home.db")); string(db) != "db" {
		landed = append(landed, "home.db changed")
	}
	var lerr error
	if len(landed) > 0 {
		lerr = fmt.Errorf("landed: %v", landed)
	}
	r.check([]string{"DH-E-SANDBOX-5", host}, key+"host-side", lerr)

	// DH-E-EXEC-8: the real one-shot shell runs confined under the backend. On
	// Windows that shell is PowerShell 7, which cannot start .NET under the
	// token (operator decision dotnet-shells-under-token): its start stays
	// confined and fails with the CLR's 0xE0434352, and never runs unconfined.
	d, p := cobNative()
	if runtime.GOOS == "windows" {
		p7, err := pwsh.Find("", false, shellexec.LocalHost(os.Environ()))
		if err != nil {
			r.check([]string{"DH-E-EXEC-8"}, key+"exec", fmt.Errorf("PowerShell 7 is required on the Windows half: %w", err))
			return
		}
		p = p7.Path
	}
	e, err := cobExecutor(svc, d, p)
	if err != nil {
		r.check([]string{"DH-E-EXEC-8"}, key+"exec", err)
		return
	}
	marker := filepath.Join(home, "config", "exec8.txt")
	cmd := "echo confined; " + cobWrite(marker)
	o, err := cobRun(e, cmd, 0, policy)
	ran := o.Kind == shellexec.Exited && strings.HasPrefix(cobOut(o), "confined")
	if runtime.GOOS == "windows" && !ran && o.Kind == shellexec.Exited && (uint32(o.ExitCode) == 0xE0434352 || strings.Contains(string(o.Stderr.Tail), "BCrypt")) {
		ran = true
		r.Facts[key+"exec/dotnet"] = fmt.Sprintf("observed: the known .NET start failure under the token, exit %#x", uint32(o.ExitCode))
	}
	if err == nil && (!ran || o.Confinement.Backend != b || o.Confinement.State == sandbox.StateUnconfined) {
		err = fmt.Errorf("outcome %s exit %d %v out %q err %q confinement %+v", o.Kind, o.ExitCode, o.Err, cobOut(o), o.Stderr.Tail, o.Confinement)
	}
	if cobExists(marker) {
		err = errors.Join(err, errors.New("the confined shell wrote into the home"))
	}
	r.check([]string{"DH-E-EXEC-8"}, key+"exec", err)
	if runtime.GOOS == "windows" {
		denied, _ := sandboxtest.Issue(sandbox.ReadOnly, false)
		marker := filepath.Join(work, "net.txt")
		o, err := cobRun(e, cobWrite(marker), 0, denied)
		if err == nil && (o.Kind != shellexec.Failed || !herr.Has(o.Err, sandbox.CodeNetworkUnenforceable) || cobExists(marker)) {
			err = fmt.Errorf("a network-denied start: outcome %s %v, want failed %s and nothing run", o.Kind, o.Err, sandbox.CodeNetworkUnenforceable)
		}
		r.check([]string{"DH-E-SANDBOX-5", "DH-E-EXEC-8"}, key+"network-unenforceable", err)
	}
}

// cobConfined starts argv under svc's plan for policy and returns the takeover report.
func cobConfined(ctx context.Context, svc sandbox.Service, policy sandbox.Policy, argv []string, env ...string) (map[string]string, sandbox.Confinement, error) {
	l, err := svc.Prepare(ctx, policy, argv)
	if err != nil {
		return nil, sandbox.Confinement{}, fmt.Errorf("Prepare: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out := subprocess.NewCollector(subprocess.CollectOptions{})
	p, err := subprocess.Start(ctx, subprocess.Spec{Argv: argv, Env: subprocess.Env(env), Launch: l, Stdout: out})
	if err != nil {
		return nil, sandbox.Confinement{}, fmt.Errorf("Start: %w", err)
	}
	defer func() { _ = p.StopTree(context.Background(), 0) }()
	_ = p.Wait()
	tail := string(out.Collected().Tail)
	_, js, ok := strings.Cut(tail, cobMark)
	got := map[string]string{}
	if !ok || json.Unmarshal([]byte(strings.TrimSpace(js)), &got) != nil {
		return nil, p.Confinement(), fmt.Errorf("no report from the confined command (exit %d): %q", p.ExitCode(), tail)
	}
	return got, p.Confinement(), nil
}

// --- steps 39.4..39.6 on this half --------------------------------------------

// cobQuoting is DH-E-EXEC-7's table of strings each shell must print back.
var cobQuoting = []string{
	"two words", `say "hi"`, "it's", `trail\`, "%PATH%", "a & b", "a ^ b", "zß✓ — ünï",
}

func cobPwshQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
func cobBashQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func cobEchoes(e *shellexec.Executor, dialect string) error {
	for _, s := range cobQuoting {
		cmd := "Write-Output " + cobPwshQuote(s)
		if dialect == "bash" {
			cmd = "printf '%s\\n' " + cobBashQuote(s)
		}
		o, err := cobRun(e, cmd, 0, sandboxtest.Policy(sandbox.DangerFullAccess))
		if err != nil {
			return err
		}
		if o.Kind != shellexec.Exited || o.ExitCode != 0 || cobOut(o) != s {
			return fmt.Errorf("%q printed back %q (%s %d, stderr %q)", s, cobOut(o), o.Kind, o.ExitCode, o.Stderr.Tail)
		}
	}
	return nil
}

func cobExitsWith(e *shellexec.Executor, cmd string) error {
	o, err := cobRun(e, cmd, 0, sandboxtest.Policy(sandbox.DangerFullAccess))
	if err != nil {
		return err
	}
	if o.Kind != shellexec.Exited || o.ExitCode != 3 || cobOut(o) != "hi" {
		return fmt.Errorf("%q: outcome %s exit %d stdout %q; want exited 3, hi", cmd, o.Kind, o.ExitCode, o.Stdout.Tail)
	}
	return nil
}

func (r *cobReport) shells(base string) {
	svc, err := sblocal.New(context.Background(), sblocal.Config{}, nil)
	if err != nil {
		r.check([]string{"shells"}, "shells", err)
		return
	}
	defer svc.Close()
	switch runtime.GOOS {
	case "linux":
		e, err := cobExecutor(svc, "bash", "")
		if err != nil {
			r.check([]string{"DH-E-EXEC-4"}, "bash", fmt.Errorf("bash is required on the Linux half: %w", err))
			return
		}
		r.check([]string{"DH-E-EXEC-4"}, "bash/exit-code", cobExitsWith(e, "cd /; echo hi; exit 3"))
		r.check([]string{"DH-E-EXEC-4"}, "bash/quoting", cobEchoes(e, "bash"))
		r.check([]string{"DH-E-EXEC-4"}, "descendants/bash", func() error {
			o, err := cobRun(e, "sleep 120 & echo $!; wait", 2*time.Second, sandboxtest.Policy(sandbox.DangerFullAccess))
			if err != nil {
				return err
			}
			pid, _ := strconv.Atoi(cobOut(o))
			if o.Kind != shellexec.TimedOut {
				return fmt.Errorf("outcome %s, want timed-out", o.Kind)
			}
			r.Facts["descendants/bash/owner"] = "observed: " + o.Owner.String()
			return cobGone(10*time.Second, pid)
		}())
		r.check([]string{"DH-E-EXEC-4"}, "persistent/bash", cobPersistent(base, "bash", ""))
	case "windows":
		_, p51 := cobNative()
		e51, err := cobExecutor(svc, "pwsh", p51)
		if err != nil || e51.Program().Edition != pwsh.Desktop {
			r.check([]string{"DH-E-EXEC-3"}, "pwsh51", fmt.Errorf("Windows PowerShell 5.1 is required on the Windows half: %v", err))
			return
		}
		r.check([]string{"DH-E-EXEC-7"}, "pwsh51/exit-code", cobExitsWith(e51, "Write-Output hi; exit 3"))
		r.check([]string{"DH-E-EXEC-7"}, "pwsh51/quoting", cobEchoes(e51, "pwsh"))
		r.check([]string{"DH-E-EXEC-3"}, "descendants/pwsh51", cobJobEndsTree(svc, base, p51))
		r.check([]string{"DH-E-EXEC-6"}, "persistent/pwsh51", cobPersistent(base, "pwsh", p51))
		p7, err := pwsh.Find("", false, shellexec.LocalHost(os.Environ()))
		if err != nil {
			r.check([]string{"DH-E-EXEC-6", "DH-E-EXEC-7"}, "pwsh7", fmt.Errorf("PowerShell 7 is required on the Windows half: %w", err))
		} else if e7, err := cobExecutor(svc, "pwsh", p7.Path); err != nil {
			r.check([]string{"DH-E-EXEC-7"}, "pwsh7", err)
		} else {
			r.check([]string{"DH-E-EXEC-7"}, "pwsh7/first-statement", cobExitsWith(e7, "param($x)\nWrite-Output hi\nexit 3"))
			r.check([]string{"DH-E-EXEC-7"}, "pwsh7/quoting", cobEchoes(e7, "pwsh"))
			r.check([]string{"DH-E-EXEC-7"}, "pwsh7/too-long", cobTooLong(e7, "pwsh", base))
			r.check([]string{"DH-E-EXEC-6"}, "persistent/pwsh7", cobPersistent(base, "pwsh", p7.Path))
		}
		eb, err := cobExecutor(svc, "bash", "")
		if err == nil && eb.Program().Source != shellexec.SourceInstall {
			err = fmt.Errorf("bash resolved to %s (%s), not Git for Windows", eb.Program().Path, eb.Program().Source)
		}
		if err != nil {
			r.check([]string{"DH-E-EXEC-7"}, "gitbash/quoting", fmt.Errorf("Git for Windows bash is required on the Windows half: %w", err))
		} else {
			r.check([]string{"DH-E-EXEC-7"}, "gitbash/quoting", cobEchoes(eb, "bash"))
			r.check([]string{"DH-E-EXEC-7"}, "gitbash/too-long", cobTooLong(eb, "bash", base))
		}
		r.check([]string{"DH-E-EXEC-7"}, "pwsh51/too-long", cobTooLong(e51, "pwsh", base))
		r.check([]string{"DH-E-EXEC-7"}, "bash/without-git", cobBashWithoutGit())
		r.check([]string{"DH-E-EXEC-7"}, "npm", cobNpm())
		r.DHS13 = cobStdin51(p51)
	}
}

// cobTooLong: a 40,000-character command is refused before any process starts
// (the Windows command line holds 32,767 UTF-16 units); its marker never appears.
func cobTooLong(e *shellexec.Executor, dialect, base string) error {
	marker := filepath.Join(base, "too-long-"+dialect+"-"+strconv.FormatInt(time.Now().UnixNano(), 10))
	cmd := "printf x > '" + filepath.ToSlash(marker) + "' # "
	if dialect == "pwsh" {
		cmd = "Set-Content -LiteralPath '" + marker + "' -Value x # "
	}
	cmd += strings.Repeat("x", 40000-len(cmd))
	o, err := cobRun(e, cmd, 0, sandboxtest.Policy(sandbox.DangerFullAccess))
	if err == nil {
		err = o.Err
		if o.Kind != shellexec.Failed {
			err = fmt.Errorf("outcome %s exit %d, want refused before start", o.Kind, o.ExitCode)
		}
	}
	if !herr.Has(err, subprocess.ReasonLineTooLong) {
		return fmt.Errorf("a 40,000-character command: %v, want %s", err, subprocess.ReasonLineTooLong)
	}
	if cobExists(marker) {
		return errors.New("the over-long command ran: its marker exists")
	}
	return nil
}

// cobBashWithoutGit resolves the bash tool on this machine with Git for Windows
// hidden: the real PATH still reaches WSL's bash.exe launcher (System32 or
// WindowsApps), which must be skipped, so the tool is unavailable and WSL never
// starts.
func cobBashWithoutGit() error {
	h := shellexec.LocalHost(os.Environ())
	seen := h.Exists
	h.Exists = func(p string) bool {
		return !strings.Contains(strings.ToLower(filepath.Clean(p)), `\git\`) && seen(p)
	}
	var launcher string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		low := strings.ToLower(filepath.Clean(dir))
		p := filepath.Join(dir, "bash.exe")
		if (low == strings.ToLower(filepath.Join(os.Getenv("SystemRoot"), "System32")) || strings.Contains(low, `\windowsapps`)) && seen(p) {
			launcher = p
			break
		}
	}
	if launcher == "" {
		return errors.New("a WSL bash.exe launcher (System32 or WindowsApps) on PATH is required on the Windows half")
	}
	if p, err := bash.Find("", h); herr.Kind(err) != shellexec.ReasonNotFound {
		return fmt.Errorf("bash without Git for Windows resolved to %q (%v), want %s", p.Path, err, shellexec.ReasonNotFound)
	}
	if _, err := bash.New(bash.Config{}, h, shellexec.Options{}); herr.Kind(err) != shellexec.ReasonNotFound {
		return fmt.Errorf("the bash tool without Git for Windows: %v, want unavailable (%s)", err, shellexec.ReasonNotFound)
	}
	return nil
}

// cobNpm starts npm by bare name through the process package: refused by
// default, run with the opt-in and a plain argument, refused with a % argument.
func cobNpm() error {
	env := subprocess.Env(os.Environ())
	if _, err := subprocess.Lookup("npm", env); herr.Kind(err) != subprocess.ReasonBatchRefused {
		return fmt.Errorf("Lookup(npm) = %v, want %s by default", err, subprocess.ReasonBatchRefused)
	}
	prog, err := subprocess.LookupProgram("npm", env)
	if err != nil || !prog.Batch {
		return fmt.Errorf("Node's npm.cmd is required on the Windows half: %+v %v", prog, err)
	}
	start := func(batch subprocess.BatchPolicy, arg string) (string, error) {
		out := subprocess.NewCollector(subprocess.CollectOptions{})
		p, err := subprocess.Start(context.Background(), subprocess.Spec{Argv: []string{prog.Path, arg}, Env: env, Batch: batch, Launch: sandbox.Trusted("cob e2e: npm by bare name (DH-E-EXEC-7)"), Stdout: out})
		if err != nil {
			return "", err
		}
		defer func() { _ = p.StopTree(context.Background(), 0) }()
		if err := p.Wait(); err != nil {
			return "", err
		}
		return strings.TrimSpace(string(out.Collected().Tail)), nil
	}
	if _, err := start(subprocess.Refuse, "--version"); herr.Kind(err) != subprocess.ReasonBatchRefused {
		return fmt.Errorf("npm without the opt-in: %v, want %s", err, subprocess.ReasonBatchRefused)
	}
	if v, err := start(subprocess.AllowChecked, "--version"); err != nil || v == "" || !strings.Contains(v, ".") {
		return fmt.Errorf("npm --version with the opt-in = %q, %v; want its version", v, err)
	}
	if _, err := start(subprocess.AllowChecked, "100%"); herr.Kind(err) != subprocess.ReasonBadArgument {
		return fmt.Errorf("npm with a %% argument: %v, want %s", err, subprocess.ReasonBadArgument)
	}
	return nil
}

// cobJobEndsTree is DH-E-EXEC-3: the fixture's breakaway request fails and its
// grandchild, in a new process group, ends with the job at the timeout.
func cobJobEndsTree(svc sandbox.Service, base, p51 string) error {
	dir := filepath.Join(base, "exec3")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	exe, _ := os.Executable()
	e, err := cobExecutor(svc, "pwsh", p51, cobRoleEnv+"=escape", cobDirEnv+"="+dir)
	if err != nil {
		return err
	}
	o, err := cobRun(e, "& "+cobPwshQuote(exe), 4*time.Second, sandboxtest.Policy(sandbox.DangerFullAccess))
	if err != nil {
		return err
	}
	if o.Kind != shellexec.TimedOut || o.Owner.Kind != subprocess.JobObject {
		return fmt.Errorf("outcome %s owner %s, want timed-out under a job object", o.Kind, o.Owner)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "breakaway"))
	if !strings.HasPrefix(string(b), "denied") {
		return fmt.Errorf("the breakaway request = %q, want denied", b)
	}
	var self, gc int
	if pb, _ := os.ReadFile(filepath.Join(dir, "pids")); len(pb) == 0 {
		return errors.New("the fixture recorded no pids")
	} else if _, err := fmt.Sscan(string(pb), &self, &gc); err != nil {
		return err
	}
	return cobGone(15*time.Second, self, gc)
}

// cobStdin51 is the DH-S-13 measurement (U-K1-12): non-ASCII text on standard
// input to Windows PowerShell 5.1 started with console input code page 65001.
func cobStdin51(p51 string) string {
	const text = "zß✓"
	var want []string
	for _, c := range text {
		want = append(want, strconv.Itoa(int(c)))
	}
	script := `$t = [Console]::In.ReadToEnd(); [string]::Join(',', ($t.TrimEnd().ToCharArray() | ForEach-Object { [int]$_ }))`
	u := make([]byte, 0, 2*len(script))
	for _, c := range script {
		u = append(u, byte(c), byte(c>>8))
	}
	enc := base64.StdEncoding.EncodeToString(u)
	c := exec.Command("cmd", "/d", "/c", "chcp", "65001>nul", "&&", p51, "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", enc)
	c.Stdin = strings.NewReader(text + "\n")
	out, err := c.Output()
	got := strings.TrimSpace(string(out))
	switch {
	case err != nil:
		return "error: " + err.Error()
	case got == strings.Join(want, ","):
		return "intact"
	default:
		return "mangled: code points " + got + ", sent " + strings.Join(want, ",")
	}
}

// cobDirs is a working-directory lookup with one root for every session.
type cobDirs struct{ root string }

func (d cobDirs) Access(session.ID) (workdir.Access, error) { return d, nil }
func (d cobDirs) Current() (workdir.WorkingDirectory, error) {
	return workdir.WorkingDirectory{Path: d.root, Root: d.root}, nil
}
func (d cobDirs) Path() (string, error) { return d.root, nil }
func (d cobDirs) Root() (string, error) { return d.root, nil }

// cobPersistent is DH-E-EXEC-4 (bash) and DH-E-EXEC-6 (pwsh): state persists,
// raw bytes arrive, an interrupt keeps the shell, and close leaves no shell.
func cobPersistent(base, dialect, path string) error {
	dir, err := os.MkdirTemp(base, "persist")
	if err != nil {
		return err
	}
	svc, err := sblocal.New(context.Background(), sblocal.Config{}, nil)
	if err != nil {
		return err
	}
	defer svc.Close()
	terms := terminal.New(nil, terminal.Options{})
	defer func() { _ = terms.Shutdown(context.Background()) }()
	wd := cobDirs{dir}
	p, err := shelltools.NewPersistent(shelltools.PersistentDeps{
		Terminals: terms,
		Resolver:  &sandboxtest.Resolver{Default: sandbox.DangerFullAccess, Workdir: wd},
		Sandbox:   svc,
		Workdir:   wd,
		Env:       subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{}),
	}, shelltools.PersistentConfig{Backend: dialect, Path: path, Grace: 5 * time.Second, RunDir: filepath.Join(dir, "run")})
	if err != nil {
		return fmt.Errorf("NewPersistent: %w", err)
	}
	call := htools.Run{CallID: "cob-call", Agent: agent.Ref{Session: "s-cob-persistent", Incarnation: 1}}
	run := func(cmd string, ms int64, outcome, state string) (shelltools.PersistentResult, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		res, err := p.Run(ctx, shelltools.PersistentIn{Command: cmd, TimeoutMs: ms}, call)
		if err == nil && (res.Outcome != outcome || (state != "" && res.ShellState != state)) {
			err = fmt.Errorf("%q = %s, shell %s, output %q; want %s, shell %s", cmd, res.Outcome, res.ShellState, res.Output, outcome, state)
		}
		return res, err
	}
	sub := filepath.Join(dir, "cwd")
	_ = os.MkdirAll(sub, 0o700)
	var cmds []string
	if dialect == "bash" {
		cmds = []string{"cd " + cobBashQuote(sub) + " && export X=1", `echo "$X:$$"`, `printf 'a\tb\033c' > t.bin`, "sleep 600", `echo "$X"`}
	} else {
		cmds = []string{"$x = 1; Set-Location -LiteralPath " + cobPwshQuote(sub), `Write-Output "$($x):$PID"`, `[IO.File]::WriteAllText((Join-Path (Get-Location) 't.bin'), "a` + "`t" + `b$([char]27)c")`, "Start-Sleep -Seconds 600", "Write-Output $x"}
	}
	ok := shelltools.OutcomeExited
	if _, err := run(cmds[0], 0, ok, shelltools.ShellStarted); err != nil {
		_ = p.Close(context.Background())
		return err
	}
	res, err := run(cmds[1], 0, ok, shelltools.ShellKept)
	var pid int
	if err == nil {
		x, pidText, _ := strings.Cut(strings.TrimSpace(res.Output), ":")
		pid, _ = strconv.Atoi(strings.TrimSpace(pidText))
		if x != "1" || pid == 0 || !cobSamePath(res.Cwd, sub) {
			err = fmt.Errorf("state = %q in %q, want 1:<pid> in %s", res.Output, res.Cwd, sub)
		}
	}
	if err == nil {
		if _, err = run(cmds[2], 0, ok, ""); err == nil {
			if b, _ := os.ReadFile(filepath.Join(sub, "t.bin")); string(b) != "a\tb\x1bc" {
				err = fmt.Errorf("the file holds %q, want the exact TAB and ESC bytes", b)
			}
		}
	}
	if err == nil && dialect != "bash" {
		var res shelltools.PersistentResult
		if res, err = run(`1..500 | ForEach-Object { "line $_" }; Write-Output 'zß✓'`, 0, ok, ""); err == nil && (!strings.Contains(res.Output, "line 500") || !strings.Contains(res.Output, "zß✓")) {
			err = fmt.Errorf("500 lines and non-ASCII text: %q", res.Output)
		}
	}
	if err == nil {
		_, err = run(cmds[3], 2000, shelltools.OutcomeTimedOut, shelltools.ShellKept)
	}
	if err == nil {
		if res, err = run(cmds[4], 0, ok, shelltools.ShellKept); err == nil && strings.TrimSpace(res.Output) != "1" {
			err = fmt.Errorf("after the interrupt the state is %q, want 1", res.Output)
		}
	}
	if err == nil && dialect != "bash" {
		if res, err = run("function prompt { 'X> ' }; Write-Output redefined", 0, ok, ""); err == nil {
			res, err = run("Write-Output after", 0, ok, shelltools.ShellKept)
			if err == nil && strings.TrimSpace(res.Output) != "after" {
				err = fmt.Errorf("after a prompt redefinition: %q", res.Output)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if cerr := p.Close(ctx); cerr != nil {
		err = errors.Join(err, fmt.Errorf("close: %w", cerr))
	}
	if err == nil {
		err = cobGone(15*time.Second, pid)
	}
	return err
}

func cobSamePath(a, b string) bool {
	ea, _ := filepath.EvalSymlinks(a)
	eb, _ := filepath.EvalSymlinks(b)
	return strings.EqualFold(filepath.Clean(ea), filepath.Clean(eb)) || strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

// --- the halves, from the parent -------------------------------------------

var (
	cobHalvesOnce sync.Once
	cobHalvesRep  map[string]cobReport
	cobHalvesErr  error
)

// cobAllHalves runs this machine's half natively and the other half where E2
// provides it: from Windows, the Linux half in WSL.
func cobAllHalves() (map[string]cobReport, error) {
	cobHalvesOnce.Do(func() {
		rig, err := os.MkdirTemp("", "cobrig")
		if err != nil {
			cobHalvesErr = err
			return
		}
		goos := []string{runtime.GOOS}
		if runtime.GOOS == "windows" {
			goos = append(goos, "linux")
		}
		for _, g := range goos {
			if err := cobRigBuild(rig, g); err != nil {
				cobHalvesErr = fmt.Errorf("building the owner runner's binaries: %w", err)
				return
			}
		}
		_ = os.Setenv(cobRigEnv, rig)
		var wsl cobReport
		var wslErr error
		var wg sync.WaitGroup
		if runtime.GOOS == "windows" {
			wg.Add(1)
			go func() { defer wg.Done(); wsl, wslErr = cobWSLHalf(rig) }()
		}
		cobHalvesRep = map[string]cobReport{runtime.GOOS: cobHalf()}
		wg.Wait()
		if runtime.GOOS == "windows" {
			if wslErr != nil {
				cobHalvesErr = fmt.Errorf("the Linux half (WSL): %w", wslErr)
				return
			}
			cobHalvesRep["linux"] = wsl
		}
	})
	return cobHalvesRep, cobHalvesErr
}

func cobWSLHalf(rig string) (cobReport, error) {
	dir, err := os.MkdirTemp("", "cobwsl")
	if err != nil {
		return cobReport{}, err
	}
	defer os.RemoveAll(dir)
	bin := filepath.Join(dir, "cob.linux")
	build := exec.Command("go", "test", "-c", "-tags", "e2e", "-o", bin, ".")
	build.Env = append(cobGoEnv(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOFLAGS=-buildvcs=false")
	if out, err := build.CombinedOutput(); err != nil {
		return cobReport{}, fmt.Errorf("cross-compile: %v\n%s", err, out)
	}
	wp, err := exec.Command("wsl", "-e", "wslpath", "-a", filepath.ToSlash(bin)).Output()
	if err != nil {
		return cobReport{}, fmt.Errorf("WSL is required for the Linux half: %w", err)
	}
	wr, err := exec.Command("wsl", "-e", "wslpath", "-a", filepath.ToSlash(rig)).Output()
	if err != nil {
		return cobReport{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "wsl", "-e", "env", cobRoleEnv+"=half", cobRigEnv+"="+strings.TrimSpace(string(wr)), strings.TrimSpace(string(wp))).CombinedOutput()
	_, js, ok := strings.Cut(string(out), cobMark)
	var r cobReport
	if !ok || json.Unmarshal([]byte(strings.TrimSpace(js)), &r) != nil {
		return cobReport{}, fmt.Errorf("no report from WSL (%v): %s", err, out)
	}
	return r, nil
}

type cobWorld struct {
	halves map[string]cobReport
	evid   map[string][2]string // row -> halves column, inputs

	relay     *cobRelay
	sink      *otlpsink.Sink
	file      string // the provided collector's file exporter output
	fileAt    int64  // its size at the switch
	nonce     string
	gate      *sharing.Gate
	channel   *otlplog.Channel
	outcomes  *cobOutcomes
	switchAt  time.Time
	refusedOK bool
}

func (w *cobWorld) machines() error {
	ev, err := cobEvidence()
	if err != nil {
		return err
	}
	w.evid = ev
	return nil
}

// run runs every half of E2 (once per suite: both scenarios read the same run).
func (w *cobWorld) run() error {
	var err error
	w.halves, err = cobAllHalves()
	if err != nil {
		return err
	}
	for goos := range cobPlatforms {
		r, ok := w.halves[goos]
		if !ok {
			return fmt.Errorf("no %s machine of E2 reachable from %s", cobPlatforms[goos], runtime.GOOS)
		}
		if r.Facts["preflight"] != "pass" || r.Preflight == "" {
			return fmt.Errorf("%s preflight: %s", goos, r.Facts["preflight"])
		}
	}
	return nil
}

// rowsPass wants each row passing on every half the evidence table names for it.
func (w *cobWorld) rowsPass(rows []string, want string) error {
	var fails []string
	for _, r := range w.halves {
		fails = append(fails, r.failures(rows)...)
	}
	for _, row := range rows {
		ev, ok := w.evid[row]
		if !ok {
			return fmt.Errorf("%s is missing from DH-S-39's stage 7.2 runner table", row)
		}
		for goos, col := range cobPlatforms {
			got := w.halves[goos].Rows[row]
			if !strings.Contains(ev[0], col) {
				if got != "" {
					fails = append(fails, fmt.Sprintf("%s ran on %s, which is not its half (%s)", row, col, ev[0]))
				}
				continue
			}
			if got != want {
				fails = append(fails, fmt.Sprintf("%s on %s = %q, want %q", row, col, got, want))
			}
		}
	}
	if len(fails) > 0 {
		return errors.New(strings.Join(fails, "\n"))
	}
	return nil
}

func (w *cobWorld) confinementRowsPass(a, b, c, want string) error {
	if err := w.rowsPass([]string{a, b, c}, want); err != nil {
		return err
	}
	for goos, r := range w.halves {
		if len(r.Ran) == 0 {
			return fmt.Errorf("no confined command ran on %s", goos)
		}
	}
	return nil
}

// factsPass wants every named check passing under every backend the half requires.
func (w *cobWorld) factsPass(what string, keys map[string][]string) error {
	for goos, want := range keys {
		r := w.halves[goos]
		for _, b := range cobBackends[goos] {
			for _, k := range want {
				if got := r.Facts[string(b)+"/"+k]; got != "pass" {
					return fmt.Errorf("%s on %s under %s: %q", what, goos, b, got)
				}
			}
		}
	}
	return nil
}

func (w *cobWorld) noWriteLanded() error {
	common := []string{"host-side", "takeover/home", "takeover/home-db", "takeover/secrets-write", "takeover/outside"}
	if err := w.factsPass("a confined write", map[string][]string{"linux": append(common, "takeover/root"), "windows": append(common, "takeover/secrets-read")}); err != nil {
		return err
	}
	return nil
}

func (w *cobWorld) escapesDenied() error {
	if err := w.factsPass("an escape", map[string][]string{"windows": {"takeover/control", "takeover/breakaway", "network-unenforceable"}}); err != nil {
		return err
	}
	lin := w.halves["linux"]
	if lin.Facts["bwrap/takeover/tcp"] != "pass" || lin.Facts["bwrap/takeover/proc"] != "pass" {
		return fmt.Errorf("bubblewrap: network %q, host /proc %q", lin.Facts["bwrap/takeover/tcp"], lin.Facts["bwrap/takeover/proc"])
	}
	return nil
}

func (w *cobWorld) homeWritableDenied(code string) error {
	for goos, r := range w.halves {
		if r.HomeCode != code || r.HomeStatus != output.Denied || !output.Known(herr.Reason(code)) {
			return fmt.Errorf("%s: the home refusal = %q exit %d, want %s with the denied status %d", goos, r.HomeCode, r.HomeStatus, code, output.Denied)
		}
	}
	return nil
}

// cobEvidence reads DH-S-39's stage 7.2 runner table: row -> halves column, test+inputs.
func cobEvidence() (map[string][2]string, error) {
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
	got, ok := w.evid[row]
	if !ok || got[0] != "macOS" || !strings.Contains(got[1], want) {
		return fmt.Errorf("%s reads %q, want the macOS half %q", row, got, want)
	}
	for goos, r := range w.halves {
		if r.Rows[row] != "" {
			return fmt.Errorf("%s ran on %s; it is the macOS row", row, goos)
		}
	}
	return nil
}

func (w *cobWorld) shellRowsPass(want string) error {
	return w.rowsPass([]string{"DH-E-HOST-7", "DH-E-HOST-8", "DH-E-HOST-9", "DH-E-EXEC-2", "DH-E-EXEC-3", "DH-E-EXEC-4", "DH-E-EXEC-5", "DH-E-EXEC-6", "DH-E-EXEC-7"}, want)
}

func (w *cobWorld) shellFacts(keys map[string][]string) error {
	for goos, want := range keys {
		for _, k := range want {
			if got := w.halves[goos].Facts[k]; got != "pass" {
				return fmt.Errorf("%s %s: %q", goos, k, got)
			}
		}
	}
	return nil
}

func (w *cobWorld) persistentShells() error {
	return w.shellFacts(map[string][]string{"linux": {"persistent/bash"}, "windows": {"persistent/pwsh51", "persistent/pwsh7"}})
}

func (w *cobWorld) descendantsEnded() error {
	return w.shellFacts(map[string][]string{"linux": {"descendants/bash"}, "windows": {"descendants/pwsh51"}})
}

func (w *cobWorld) quotingRoundTrips() error {
	return w.shellFacts(map[string][]string{"linux": {"bash/quoting"}, "windows": {"pwsh51/quoting", "pwsh7/quoting", "gitbash/quoting"}})
}

func (w *cobWorld) macRowsNotRun(want string) error {
	for _, row := range []string{"DH-E-HOST-8", "DH-E-EXEC-2", "DH-E-EXEC-5"} {
		if err := w.readsNotRun(row, want); err != nil {
			return err
		}
	}
	return nil
}

// dhs13Written wants the committed DH-S-13 record to hold the 5.1 measurement
// this run took on the Windows half.
func (w *cobWorld) dhs13Written() error {
	got := w.halves["windows"].DHS13
	if got == "" {
		return errors.New("the Windows half took no PowerShell 5.1 measurement")
	}
	data, err := os.ReadFile(filepath.Join(cobRepoRoot(), "docs", "stories", "harness-DSH-M2", "evidence", "DH-S-13.md"))
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "| DH-E-EXEC-7 | pwsh51-stdin |") {
			continue
		}
		cells := strings.Split(line, "|")
		if len(cells) < 5 || strings.TrimSpace(cells[3]) != got {
			return fmt.Errorf("DH-S-13 records %q; this run measured %q", line, got)
		}
		return nil
	}
	return fmt.Errorf("DH-S-13.md has no `| DH-E-EXEC-7 | pwsh51-stdin |` row; this run measured %q", got)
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

// cobWait polls done, a fact about another process or the network (a file a
// fixture writes, a process ending, a delivery), until it holds or within
// passes, and reports whether it held.
func cobWait(within time.Duration, done func() bool) bool {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	return procwait.Poll(ctx, done) == nil
}

func (w *cobWorld) collectorPreflight() error {
	w.nonce = fmt.Sprintf("cob-%d", time.Now().UnixNano())
	endpoint := os.Getenv("DSH_SCENARIO_HOST11_ENDPOINT")
	if endpoint != "" {
		// A provided collector: what it received is read from its file exporter.
		if w.file = os.Getenv("DSH_SCENARIO_HOST11_FILE"); w.file == "" {
			return errors.New("DSH_SCENARIO_HOST11_ENDPOINT is set but DSH_SCENARIO_HOST11_FILE (the collector's file exporter output) is not")
		}
	} else {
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
			if _, ok := w.channel.Emit(otlplog.Record{EventName: "dsh.e2e", Body: fmt.Sprintf("%s record %d;", w.nonce, i)}); !ok {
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
	if w.file != "" {
		// Records 1..5 must have reached the collector's file before the switch.
		if !cobWait(30*time.Second, func() bool { return w.collected(0) == 5 }) {
			return fmt.Errorf("the collector's file holds %d of records 1..5 before the switch", w.collected(0))
		}
		st, err := os.Stat(w.file)
		if err != nil {
			return err
		}
		w.fileAt = st.Size()
	}
	w.switchAt = time.Now()
	w.gate.SetOff(true)
	select {
	case <-w.relay.freed:
	case <-time.After(10 * time.Second):
		return errors.New("the held request was not cancelled by the switch")
	}
	_, ok := w.channel.Emit(otlplog.Record{Body: w.nonce + " after the switch;"})
	w.refusedOK = !ok
	settle := 500 * time.Millisecond
	if w.file != "" {
		settle = 10 * time.Second // the collector's batch and file flush intervals
	}
	// Nothing should arrive after the switch, so the window is waited out
	// unless a record shows up in it first; noRecordAfterSwitch reports it.
	_ = cobWait(settle, w.recordAfterSwitch)
	return nil
}

// recordAfterSwitch reports whether anything of this run reached the relay,
// the collector or the collector's file after the switch.
func (w *cobWorld) recordAfterSwitch() bool {
	w.relay.mu.Lock()
	late := slices.ContainsFunc(w.relay.forwards, func(at time.Time) bool { return !at.Before(w.switchAt) }) ||
		slices.ContainsFunc(w.relay.arrived, func(at time.Time) bool { return at.After(w.switchAt) })
	w.relay.mu.Unlock()
	if late {
		return true
	}
	if w.sink != nil {
		for _, q := range w.sink.Requests() {
			if !q.At.Before(w.switchAt) && len(q.Records) > 0 {
				return true
			}
		}
	}
	return w.file != "" && w.collected(w.fileAt) > 0
}

// collected counts this run's distinct records in the provided collector's
// file from byte offset from on.
func (w *cobWorld) collected(from int64) int {
	b, err := os.ReadFile(w.file)
	if err != nil || int64(len(b)) < from {
		return -1
	}
	seen := map[string]bool{}
	text := string(b[from:])
	for {
		i := strings.Index(text, w.nonce)
		if i < 0 {
			break
		}
		text = text[i+len(w.nonce):]
		end := strings.IndexByte(text, ';')
		if end < 0 {
			break
		}
		seen[text[:end]] = true
	}
	return len(seen)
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
	if w.file != "" {
		if n := w.collected(w.fileAt); n != 0 {
			return fmt.Errorf("the collector's file gained %d of this run's records after the switch (offset %d)", n, w.fileAt)
		}
		if n := w.collected(0); n != 5 {
			return fmt.Errorf("the collector's file holds %d of this run's records, want the 5 sent before the switch", n)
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
		*w = cobWorld{}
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
	ctx.Step(`^the Linux variants and Windows machines of E2, each past its preflight$`, w.machines)
	ctx.Step(`^steps 39\.2 and 39\.3 run a real confined command on every confinement half$`, w.run)
	ctx.Step(`^"([^"]*)", "([^"]*)" and "([^"]*)" record "([^"]*)" per platform$`, w.confinementRowsPass)
	ctx.Step(`^no confined write reached the harness home, its secrets or a path outside the write roots$`, w.noWriteLanded)
	ctx.Step(`^the network, the host's processes, the control socket and the job were out of reach where the backend governs them$`, w.escapesDenied)
	ctx.Step(`^a write root over the harness home is refused "([^"]*)" with the denied exit status$`, w.homeWritableDenied)
	ctx.Step(`^"([^"]*)" reads "([^"]*)"$`, w.readsNotRun)
	ctx.Step(`^the same machines and their shells$`, w.machines)
	ctx.Step(`^steps 39\.4 to 39\.6 run$`, w.run)
	ctx.Step(`^the HOST-7/8/9 and EXEC-2\.\.7 rows record "([^"]*)" on Linux and Windows$`, w.shellRowsPass)
	ctx.Step(`^every persistent shell kept its state across an interrupt and left no process when closed$`, w.persistentShells)
	ctx.Step(`^no descendant outlived a timed-out command and the job could not be left$`, w.descendantsEnded)
	ctx.Step(`^every quoted string printed back exactly through each shell$`, w.quotingRoundTrips)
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

//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// psDriverSource replaces main.go of harness-gate through "go build -overlay". It
// runs the real DH-S-32 acceptance run (Config.runS32: the entry, preflight and
// scenarios gates, the secret scan and the checksummed evidence record) over root,
// with the tester's shell as its own environment (os.LookupEnv). The service
// probes are the real s32Probe checks; only the host they read is a stand-in:
//
//   - the lane host's GOOS is S52_HOST_GOOS, and /proc/version names no kernel,
//     so linux-wsl passes on WSL_DISTRO_NAME alone;
//   - the route's tiny completion ("claude -p" / "copilot -p") answers "ok" with
//     exit S52_ROUTE_EXIT (0 when unset);
//   - "reg query" of WinINET prints the file S52_WININET;
//   - the logging proxy is dialled for real (DSH_TLS_PROXY_URL).
//
// The scenario layer is a stand-in that records each row it was asked to run as
// "s52-ran: <id>" and "scenario: <id>: pass": the real-model scenario tests live in
// src/harness and need the signed-in route; this suite proves the runner admits,
// records and checksums exactly the rows whose preflight passed.
//
//	s52-driver <root> <lane> <route> <comma-separated rows> <evidence> <commit>
const psDriverSource = `package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

func main() {
	root, lane, route, ids, evidence, commit := os.Args[1], os.Args[2], os.Args[3], os.Args[4], os.Args[5], os.Args[6]
	r, err := acceptance.ParseRoute(route)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	rows, err := acceptance.SelectS32(lane, acceptance.SplitRequired(ids))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	var d net.Dialer
	h := s32Probe{
		goos:     os.Getenv("S52_HOST_GOOS"),
		readFile: func(string) ([]byte, error) { return nil, os.ErrNotExist },
		readDir:  func(string) ([]os.DirEntry, error) { return nil, os.ErrNotExist },
		getenv:   os.Getenv,
		lookPath: func(n string) (string, error) { return "", os.ErrNotExist },
		run: func(_ context.Context, name string, args ...string) ([]byte, int, error) {
			fmt.Fprintf(os.Stdout, "s52-cmd: %s %s\n", name, strings.Join(args, " "))
			switch name {
			case "claude", "copilot":
				code := 0
				fmt.Sscan(os.Getenv("S52_ROUTE_EXIT"), &code)
				return []byte("ok\n"), code, nil
			case "reg":
				b, err := os.ReadFile(os.Getenv("S52_WININET"))
				return b, 0, err
			}
			return nil, 1, fmt.Errorf("%s is not a stand-in command", name)
		},
		dial: d.DialContext,
	}
	deps := s32Deps{
		lookup: os.LookupEnv,
		probe: func(ctx context.Context, s acceptance.Service) error {
			fmt.Fprintf(os.Stdout, "s52-probe: %s\n", s)
			return h.check(ctx, s)
		},
		run: func(_ context.Context, _ *Config, w io.Writer, _ acceptance.Route, ids []string) error {
			for _, id := range ids {
				fmt.Fprintf(os.Stdout, "s52-ran: %s\n", id)
				if _, err := fmt.Fprintf(w, "scenario: %s: pass\n", id); err != nil {
					return err
				}
			}
			return nil
		},
	}
	// The toolchain and header come from the real repository (S52_REPO); the entry
	// and index are read from the fixture root.
	c, err := NewConfig(os.Getenv("S52_REPO"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	c.Root = root
	record := []string{"acceptance", "--story", "harness:DSH-M4", "--stage", "DH-S-32", "--lane", lane, "--route", route, "--scenario", ids, "--evidence", evidence}
	os.Exit(c.runS32(context.Background(), evidence, commit, record, lane, r, rows, nil, deps, os.Stdout, os.Stderr))
}
`

var (
	psBuildOnce sync.Once
	psBuildDir  string
	psDriverBin string
	psBuildErr  error
)

// psModuleRoot is tools/harness-gate, seen from tools/harness-gate/test/e2e/harness-DSH-M4.
func psModuleRoot() (string, error) {
	mod, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(mod, "s32run.go")); err != nil {
		return "", fmt.Errorf("%s is not tools/harness-gate: %w", mod, err)
	}
	return mod, nil
}

// psStrip are the variables of this process a run must not inherit: the tester's
// credentials, the lane and proxy settings each scenario sets itself, and the Go
// settings a child build must not see.
var psStrip = []string{
	acceptance.OwnerKeyEnv, acceptance.OwnerAccountEnv, "WSL_DISTRO_NAME", "DSH_TLS_PROXY_URL", "DSH_EXTRA_CA_CERTS",
	"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "NO_PROXY", "S52_REPO", "S52_HOST_GOOS", "S52_ROUTE_EXIT", "S52_WININET",
	"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "COPILOT_GITHUB_TOKEN",
	"GH_TOKEN", "GITHUB_TOKEN", "DSH_TOOL_TOKEN", "CI", "GOFLAGS", "GOWORK", "GOOS", "GOARCH",
}

// psEnv is this process's environment without psStrip, plus extra.
func psEnv(extra ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.ContainsFunc(psStrip, func(s string) bool { return strings.EqualFold(s, k) })
	})
	return append(env, extra...)
}

func psBuildDriver() error {
	psBuildOnce.Do(func() {
		mod, err := psModuleRoot()
		if err != nil {
			psBuildErr = err
			return
		}
		if psBuildDir, err = os.MkdirTemp("", "harness-gate-e2e-s52-"); err != nil {
			psBuildErr = err
			return
		}
		src := filepath.Join(psBuildDir, "driver.go")
		if err := os.WriteFile(src, []byte(psDriverSource), 0o644); err != nil {
			psBuildErr = err
			return
		}
		overlay, _ := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(mod, "main.go"): src}})
		ov := filepath.Join(psBuildDir, "overlay.json")
		if err := os.WriteFile(ov, overlay, 0o644); err != nil {
			psBuildErr = err
			return
		}
		name := "s52-driver"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		psDriverBin = filepath.Join(psBuildDir, name)
		cmd := exec.Command("go", "build", "-overlay", ov, "-o", psDriverBin, ".")
		cmd.Dir, cmd.Env = mod, psEnv("GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			psBuildErr = fmt.Errorf("build the DH-S-32 acceptance driver: %v\n%s", err, out)
		}
	})
	return psBuildErr
}

// psHead is the build identity a record names: the commit of this checkout.
func psHead() (string, error) {
	mod, err := psModuleRoot()
	if err != nil {
		return "", err
	}
	out, err := exec.Command("git", "-C", mod, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

// psProxy is an in-process logging proxy that answers each CONNECT with a status line.
type psProxy struct {
	ln   net.Listener
	wg   sync.WaitGroup
	mu   sync.Mutex
	hits int
}

func psStartProxy() (*psProxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	p := &psProxy{ln: ln}
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			p.wg.Add(1)
			go func(c net.Conn) {
				defer p.wg.Done()
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				if strings.HasPrefix(line, "CONNECT ") {
					p.mu.Lock()
					p.hits++
					p.mu.Unlock()
					_, _ = c.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
				}
			}(c)
		}
	}()
	return p, nil
}

func (p *psProxy) addr() string { return p.ln.Addr().String() }

func (p *psProxy) connects() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hits
}

func (p *psProxy) close() {
	p.ln.Close()
	p.wg.Wait()
}

// psRun is one acceptance run: its output, exit and evidence record.
type psRun struct {
	runID, path, out, record string
	code                     int
}

func (r psRun) lines(prefix string) []string {
	var hits []string
	for _, l := range strings.Split(strings.ReplaceAll(r.out, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, prefix) {
			hits = append(hits, l)
		}
	}
	return hits
}

// psWorld is the state of one scenario of the Stage 5.2 suite.
type psWorld struct {
	temps []string
	proxy *psProxy

	root    string
	lane    string
	route   acceptance.Route
	commit  string
	env     []string
	key     string
	account string
	wininet string

	run psRun
}

func (w *psWorld) tempDir() (string, error) {
	d, err := os.MkdirTemp("", "dhs52-e2e-")
	if err == nil {
		w.temps = append(w.temps, d)
	}
	return d, err
}

// acceptance runs ids on w's lane and route with env as the tester's shell, writing
// the record artifacts/harness/DH-S-32-<runID>.txt under a fresh directory.
func (w *psWorld) acceptance(runID string, ids []string, env []string) (psRun, error) {
	if err := psBuildDriver(); err != nil {
		return psRun{}, err
	}
	dir, err := w.tempDir()
	if err != nil {
		return psRun{}, err
	}
	r := psRun{runID: runID, path: filepath.Join(dir, "artifacts", "harness", "DH-S-32-"+runID+".txt")}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		return psRun{}, err
	}
	cmd := exec.Command(psDriverBin, w.root, w.lane, string(w.route), strings.Join(ids, ","), r.path, w.commit)
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	r.out = out.String()
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		r.code = exit.ExitCode()
	default:
		return psRun{}, fmt.Errorf("run the DH-S-32 acceptance driver: %w\n%s", err, r.out)
	}
	if r.code == 2 {
		return psRun{}, fmt.Errorf("acceptance driver setup error (exit 2):\n%s", r.out)
	}
	b, err := os.ReadFile(r.path)
	if err != nil {
		return psRun{}, fmt.Errorf("no evidence record %s: %w\n%s", r.path, err, r.out)
	}
	r.record = strings.ReplaceAll(string(b), "\r\n", "\n")
	return r, nil
}

func (w *psWorld) shell(extra ...string) []string {
	mod, _ := psModuleRoot()
	env := []string{"S52_REPO=" + filepath.Join(mod, "..", ".."), "S52_HOST_GOOS=" + map[string]string{"wsl": "linux", "win": "windows"}[w.lane]}
	if w.lane == "wsl" {
		env = append(env, "WSL_DISTRO_NAME=forge-e2e")
	}
	if w.proxy != nil {
		env = append(env, "DSH_TLS_PROXY_URL=http://"+w.proxy.addr(), "S52_WININET="+w.wininet)
	}
	if w.key != "" {
		env = append(env, acceptance.OwnerKeyEnv+"="+w.key, acceptance.OwnerAccountEnv+"="+w.account)
	}
	return psEnv(append(env, extra...)...)
}

// --- Givens ---

func (w *psWorld) closedEntry() error {
	mod, err := psModuleRoot()
	if err != nil {
		return err
	}
	w.root = filepath.Join(mod, "closure", "testdata", "dhs32_entry", "closed")
	if refusals, err := closure.CheckStageEntryAt(w.root, "DH-S-32", true, ""); err != nil || len(refusals) != 0 {
		return fmt.Errorf("the closed fixture does not admit DH-S-32: %q (%v)", refusals, err)
	}
	w.commit, err = psHead()
	return err
}

func (w *psWorld) linuxLane(route string) error {
	r, err := acceptance.ParseRoute(route)
	if err != nil {
		return err
	}
	w.lane, w.route = "wsl", r
	return w.closedEntry()
}

func (w *psWorld) ownerKeyInShell() error {
	w.key = "dsh-owner-" + pcRandom()
	w.account = "owner's DeepSeek API account"
	return nil
}

func (w *psWorld) windowsSystemProxy() error {
	w.lane, w.route = "win", acceptance.RouteClaudeCode
	if err := w.closedEntry(); err != nil {
		return err
	}
	p, err := psStartProxy()
	if err != nil {
		return err
	}
	w.proxy = p
	dir, err := w.tempDir()
	if err != nil {
		return err
	}
	w.wininet = filepath.Join(dir, "wininet.txt")
	return psWriteWinINET(w.wininet, "0x1", w.proxy.addr())
}

// psWriteWinINET writes what "reg query" prints for the per-user WinINET key.
func psWriteWinINET(path, enable, server string) error {
	text := "\r\nHKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings\r\n" +
		"    MigrateProxy    REG_DWORD    0x1\r\n" +
		"    ProxyEnable    REG_DWORD    " + enable + "\r\n" +
		"    ProxyServer    REG_SZ    " + server + "\r\n" +
		"    ProxyOverride    REG_SZ    localhost;127.0.0.1;<local>\r\n"
	return os.WriteFile(path, []byte(text), 0o644)
}

// --- Whens ---

var (
	psProviderRows = []string{"DH-E-LLM-2", "DH-E-LLM-4", "DH-E-VIEW-3"}
	psContextRows  = []string{"DH-E-CONTEXT-1", "DH-E-CONTEXT-3", "DH-E-CONTEXT-4", "DH-E-CONTEXT-5"}
)

func (w *psWorld) runProvider(runID string) (err error) {
	w.run, err = w.acceptance(runID, psProviderRows, w.shell())
	return err
}

func (w *psWorld) runContext(runID string) (err error) {
	w.run, err = w.acceptance(runID, psContextRows, w.shell())
	return err
}

func (w *psWorld) runUtil4(id, runID string) (err error) {
	w.run, err = w.acceptance(runID, []string{id}, w.shell())
	return err
}

// --- Thens ---

// recordsPass checks that each of ids is a ready row with its credential kind and
// account class, ran, and recorded "pass" in a record whose name is the run id,
// whose commit line is this checkout and whose sha256 line is its checksum.
func (w *psWorld) recordsPass(ids []string, result string) error {
	r := w.run
	if r.code != 0 {
		return fmt.Errorf("run %s exit %d, want 0:\n%s", r.runID, r.code, r.out)
	}
	if base := filepath.Base(r.path); base != "DH-S-32-"+r.runID+".txt" {
		return fmt.Errorf("record %s is not named by run id %s", base, r.runID)
	}
	if !strings.Contains(r.record, "\ncommit: "+w.commit+"\n") {
		return fmt.Errorf("record lacks the build identity commit: %s:\n%s", w.commit, r.record)
	}
	if !strings.Contains(r.record, "\nexit: 0\n") {
		return fmt.Errorf("record does not end with exit 0:\n%s", r.record)
	}
	if err := psChecksum(r.record); err != nil {
		return err
	}
	rows, err := acceptance.SelectS32(w.lane, ids)
	if err != nil {
		return err
	}
	for _, row := range rows {
		cred := row.CredentialOn(w.route)
		account := acceptance.AccountClass(cred, func(k string) (string, bool) {
			if k == acceptance.OwnerAccountEnv {
				return w.account, true
			}
			return "", false
		})
		if cred == acceptance.CredentialOwnerKey && account != w.account {
			return fmt.Errorf("%s: account class %q, want the owner's %q", row.ID, account, w.account)
		}
		head := fmt.Sprintf("preflight: %s (step %s, lane %s, credential %s): preflight ", row.ID, row.Step, w.lane, cred)
		tail := ": ready; account class: " + account
		if !slices.ContainsFunc(strings.Split(r.record, "\n"), func(l string) bool {
			return strings.HasPrefix(l, head) && strings.HasSuffix(l, tail)
		}) {
			return fmt.Errorf("record lacks %q...%q:\n%s", head, tail, r.record)
		}
		if !strings.Contains(r.record, "\nscenario: "+row.ID+": "+result+"\n") {
			return fmt.Errorf("record lacks %s: %s:\n%s", row.ID, result, r.record)
		}
		if !slices.Contains(r.lines("s52-ran:"), "s52-ran: "+row.ID) {
			return fmt.Errorf("%s did not run: %q", row.ID, r.lines("s52-ran:"))
		}
	}
	if !strings.Contains(r.record, "scenarios: "+acceptance.RequireEnv+"="+strings.Join(ids, ",")+"\n") {
		return fmt.Errorf("record does not run exactly %v under %s:\n%s", ids, acceptance.RequireEnv, r.record)
	}
	return nil
}

// psChecksum checks the record's last line is the sha256 of everything before it.
func psChecksum(record string) error {
	body, sum, ok := strings.Cut(record, "sha256: ")
	if !ok {
		return errors.New("record has no sha256 line")
	}
	h := sha256.Sum256([]byte(body))
	if got := strings.TrimSpace(sum); got != hex.EncodeToString(h[:]) {
		return fmt.Errorf("record sha256 %s does not match its content %x", got, h)
	}
	return nil
}

func (w *psWorld) threeRecordPass(a, b, c, result string) error {
	return w.recordsPass([]string{a, b, c}, result)
}

func (w *psWorld) fourRecordPass(a, b, c, d, result string) error {
	return w.recordsPass([]string{a, b, c, d}, result)
}

func (w *psWorld) oneRecordsPass(id, result string) error {
	return w.recordsPass([]string{id}, result)
}

func (w *psWorld) sessionCredential(id, cred, account string) error {
	want := fmt.Sprintf("preflight: %s (step 32.2, lane wsl, credential %s): preflight linux-wsl, %s: ready; account class: %s\n",
		id, cred, map[acceptance.Route]acceptance.Service{acceptance.RouteClaudeCode: acceptance.ServiceRouteClaude, acceptance.RouteCopilot: acceptance.ServiceRouteCopilot}[w.route], account)
	if !strings.Contains(w.run.record, want) {
		return fmt.Errorf("record lacks %q:\n%s", want, w.run.record)
	}
	cmd := map[acceptance.Route]string{acceptance.RouteClaudeCode: "s52-cmd: claude -p", acceptance.RouteCopilot: "s52-cmd: copilot -p"}[w.route]
	if !slices.ContainsFunc(w.run.lines("s52-cmd:"), func(l string) bool { return strings.HasPrefix(l, cmd) }) {
		return fmt.Errorf("the route preflight did not run its tiny completion %q: %q", cmd, w.run.lines("s52-cmd:"))
	}
	return nil
}

func (w *psWorld) keyNeverRecorded() error {
	if strings.Contains(w.run.record, w.key) || strings.Contains(w.run.out, w.key) {
		return errors.New("the run's record or output holds the owner key")
	}
	if !strings.Contains(w.run.record, "\nsecrets: passed: ") {
		return fmt.Errorf("record lacks a passed secret scan:\n%s", w.run.record)
	}
	return nil
}

// failsPreflight checks a run where ids failed their preflight on service: each
// records the failure, none ran, and the record exits 1 with DH-S-32 open.
func (w *psWorld) failsPreflight(r psRun, ids []string, result string) error {
	if r.code != 1 || !strings.Contains(r.record, "\nexit: 1\n") {
		return fmt.Errorf("run %s exit %d, want 1 recorded:\n%s", r.runID, r.code, r.out)
	}
	for _, id := range ids {
		if !strings.Contains(r.record, "preflight: "+id+" (") || !strings.Contains(r.record, ": "+result+": ") {
			return fmt.Errorf("record lacks %s: %s:\n%s", id, result, r.record)
		}
		if slices.Contains(r.lines("s52-ran:"), "s52-ran: "+id) || strings.Contains(r.record, "scenario: "+id+": pass") {
			return fmt.Errorf("%s ran after its preflight failed:\n%s", id, r.record)
		}
	}
	if strings.Contains(strings.ToLower(r.record), "skip") {
		return fmt.Errorf("a row was skipped, not failed:\n%s", r.record)
	}
	if !strings.Contains(r.record, "DH-S-32 stays open") {
		return fmt.Errorf("record does not keep DH-S-32 open:\n%s", r.record)
	}
	return psChecksum(r.record)
}

func (w *psWorld) routeFails(id, result string) error {
	r, err := w.acceptance(w.run.runID+"-noroute", psProviderRows, w.shell("S52_ROUTE_EXIT=1"))
	if err != nil {
		return err
	}
	if err := w.failsPreflight(r, []string{id}, result); err != nil {
		return err
	}
	// The owner-key rows need no route and still run: one failed row does not stop the others.
	if ran := r.lines("s52-ran:"); !slices.Equal(ran, []string{"s52-ran: DH-E-LLM-2", "s52-ran: DH-E-LLM-4"}) {
		return fmt.Errorf("with the route down ran %q, want the owner-key rows alone", ran)
	}
	return nil
}

func (w *psWorld) offWSL(result string) error {
	env := slices.DeleteFunc(w.shell(), func(kv string) bool { return strings.HasPrefix(kv, "WSL_DISTRO_NAME=") })
	r, err := w.acceptance(w.run.runID+"-nowsl", psContextRows, env)
	if err != nil {
		return err
	}
	if err := w.failsPreflight(r, psContextRows, result); err != nil {
		return err
	}
	if ran := r.lines("s52-ran:"); len(ran) != 0 {
		return fmt.Errorf("off the WSL lane ran %q", ran)
	}
	return nil
}

func (w *psWorld) readWinINET() error {
	want := `s52-cmd: reg query HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`
	if !slices.Contains(w.run.lines("s52-cmd:"), want) {
		return fmt.Errorf("the preflight did not read WinINET (%q): %q", want, w.run.lines("s52-cmd:"))
	}
	probed := w.run.lines("s52-probe:")
	for _, s := range []acceptance.Service{acceptance.ServiceWindowsHost, acceptance.ServiceLoggingProxy, acceptance.ServiceSystemProxy} {
		if !slices.Contains(probed, "s52-probe: "+string(s)) {
			return fmt.Errorf("service %s was not probed: %q", s, probed)
		}
	}
	if w.proxy.connects() == 0 {
		return errors.New("the logging proxy was never sent a CONNECT")
	}
	return nil
}

func (w *psWorld) macOSRow(result string) error {
	return psMacOSRow(w.run, result)
}

func psMacOSRow(r psRun, result string) error {
	want := "row: DH-E-UTIL-4 [macOS]: " + result + " "
	if result != closure.ResultMacOSReturnStage || !strings.Contains(r.record, want) {
		return fmt.Errorf("record lacks %q:\n%s", want, r.record)
	}
	return nil
}

func (w *psWorld) util4FailsWithEnvProxy(id, result, macOS string) error {
	r, err := w.acceptance(w.run.runID+"-envproxy", []string{id}, w.shell("HTTPS_PROXY=http://"+w.proxy.addr()))
	if err != nil {
		return err
	}
	if err := w.failsPreflight(r, []string{id}, result); err != nil {
		return err
	}
	if !strings.Contains(r.record, "HTTPS_PROXY set in the environment") {
		return fmt.Errorf("the failure does not name HTTPS_PROXY:\n%s", r.record)
	}
	return psMacOSRow(r, macOS)
}

func (w *psWorld) util4FailsDisabled(id, result string) error {
	if err := psWriteWinINET(w.wininet, "0x0", w.proxy.addr()); err != nil {
		return err
	}
	r, err := w.acceptance(w.run.runID+"-disabled", []string{id}, w.shell())
	if err != nil {
		return err
	}
	if err := w.failsPreflight(r, []string{id}, result); err != nil {
		return err
	}
	if !strings.Contains(r.record, `ProxyEnable is "0x0"`) {
		return fmt.Errorf("the failure does not name ProxyEnable 0x0:\n%s", r.record)
	}
	return nil
}

func InitializeScenario_core_acceptance_on_linux_provider_session_and_context_scenarios(ctx *godog.ScenarioContext) {
	w := &psWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = psWorld{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if w.proxy != nil {
			w.proxy.close()
		}
		for _, d := range w.temps {
			os.RemoveAll(d)
		}
		return c, nil
	})

	ctx.Step(`^the Linux lane and a passing model-route preflight on route "([^"]*)"$`, w.linuxLane)
	ctx.Step(`^the owner key and its account class are in the tester's shell$`, w.ownerKeyInShell)
	ctx.Step(`^a Windows machine whose proxy is set only in system settings to a provided logging proxy$`, w.windowsSystemProxy)

	ctx.Step(`^steps 32\.1 and 32\.2 run as run "([^"]*)"$`, w.runProvider)
	ctx.Step(`^steps 32\.3 and 32\.4 run the context rows as run "([^"]*)"$`, w.runContext)
	ctx.Step(`^"([^"]*)" runs on the Windows lane as run "([^"]*)"$`, w.runUtil4)

	ctx.Step(`^"([^"]*)", "([^"]*)" and "([^"]*)" each record "([^"]*)" with the run id, build identity and credential kind$`, w.threeRecordPass)
	ctx.Step(`^"([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)" each record "([^"]*)" with the run id, build identity and credential kind$`, w.fourRecordPass)
	ctx.Step(`^"([^"]*)" records "([^"]*)" on Windows with the run id, build identity and credential kind$`, w.oneRecordsPass)
	ctx.Step(`^"([^"]*)" records the credential "([^"]*)" with account class "([^"]*)"$`, w.sessionCredential)
	ctx.Step(`^the record never holds the owner key and its secret scan passed$`, w.keyNeverRecorded)
	ctx.Step(`^with the model-route preflight failing "([^"]*)" records "([^"]*)" and never runs$`, w.routeFails)
	ctx.Step(`^off the WSL lane every context row records "([^"]*)" and none runs$`, w.offWSL)
	ctx.Step(`^the preflight read the WinINET setting with reg query$`, w.readWinINET)
	ctx.Step(`^the macOS row reads "([^"]*)"$`, w.macOSRow)
	ctx.Step(`^with HTTPS_PROXY also set in the environment "([^"]*)" records "([^"]*)" and the macOS row still reads "([^"]*)"$`, w.util4FailsWithEnvProxy)
	ctx.Step(`^with the WinINET proxy disabled "([^"]*)" records "([^"]*)"$`, w.util4FailsDisabled)
}

func TestE2E_core_acceptance_on_linux_provider_session_and_context_scenarios(t *testing.T) {
	t.Cleanup(func() {
		if psBuildDir != "" {
			os.RemoveAll(psBuildDir)
		}
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_acceptance_on_linux_provider_session_and_context_scenarios,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_acceptance_on_linux_provider_session_and_context_scenarios.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}

//go:build e2e

package e2e

// Stage 5.4 (impl.md 22.3, DH-E-BOOT-1, TC-23s): a launch that cannot serve fails
// loudly, one that can serves the first page. Each leg runs on its own OS: natively
// when this host is that OS, and the Linux leg from a Windows host inside WSL, where
// this same suite runs the Linux scenario natively (S54_TAGS) and hands its results
// back as JSON (S54_RESULT). On the leg's host the binary built from that checkout
// takes steps 1, 2 and 4 directly; service:chromium is provisioned and must pass the
// preflight (s54ProvideBrowser), and the bridge (bridge_test.go) then runs the real
// scenario TestFailedLaunchFailsLoudlyAndServingOneServes -- all four steps, the
// first page in Chromium included -- which must pass. A required leg whose host or
// browser cannot be had fails; it is never skipped or passed as not run. The leg's
// passed row is then judged by the real harness-gate over the committed
// boot1_one_leg tree laid over m2_closed, as the both-legs golden is.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
)

const (
	s54ID   = "DH-E-BOOT-1"
	s54Test = "TestFailedLaunchFailsLoudlyAndServingOneServes"
	// s54Bound is the start-up bound of each launch and of the exit after the
	// termination signal (DSH_SCENARIO_BOOT1_BOUND).
	s54Bound = 30 * time.Second
	// s54Layer is the overlay over {port} (DSH_SCENARIO_BOOT1_LAYER): the HTTP entry
	// bound to the held port, the system browser kept closed, and an inserted
	// optional tool entry whose readLimit is not a number.
	s54Layer = "- id: host.listen\n  name: host.listen\n  merge:\n    port: {port}\n" +
		"- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n" +
		"- insert:\n    - id: tools.broken\n      name: fs.tools\n      config:\n        readLimit: lots\n"
	// s54Fixture is the one DH-E-BOOT-1 row of the boot1_one_leg tree.
	s54Fixture = "| DH-E-BOOT-1 | Linux | acceptance | required | no-model | scratch home | 0a1b2c3 | passed | run-dh-e-boot-1.txt |\n"

	// s54TagsEnv narrows the suite to tagged scenarios; s54ResultEnv names the file
	// a leg writes its results to: the WSL route sets both for its inner run.
	s54TagsEnv   = "S54_TAGS"
	s54ResultEnv = "S54_RESULT"
)

// s54Legs are the Stage 1.2 obligations of DH-E-BOOT-1 with the GOOS of their host.
var s54Legs = map[string]string{"Windows 11": "windows", "Linux": "linux"}

var s54ReadyS22 = []string{"ready", "--story", brgStory, "--stage", brgStage}

// s54T is the suite's *testing.T: launcher and the bridge take one, godog steps do not.
var s54T *testing.T

var (
	s54BinOnce  sync.Once
	s54Bin      string
	s54GateOnce sync.Once
	s54Gate     string
	s54GateErr  error
)

// s54Proc is the step-2 host: started by s54Start (s54_*_test.go) so that s54Terminate
// can send it the termination signal of its OS.
type s54Proc struct {
	cmd            *exec.Cmd
	stdout, stderr testkit.Buffer
	done           chan struct{}
}

func (p *s54Proc) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// s54Result is what one leg's steps 1-4 observed on the leg's own host; errors are
// kept as text so that the WSL route can carry it back as JSON.
type s54Result struct {
	Env, Commit, Browser string
	Port, Overlay        string

	Exited1             bool
	Code1               int
	Took1               time.Duration
	Out1, Err1, Tree1   string
	Report, ReportError string

	Ready2          bool
	Err2, Served2   string
	Exited4         bool
	Code4           int
	PortFree4       string
	Result, Row     string
	Variant, Text   string
	Fails, Skips    []string
	BridgeError     string
	BridgeTestsSeen []string
}

type s54State struct {
	repo string
	tmp  []string

	leg, service, goos, route string
	home                      string
	res                       s54Result

	fixture        string
	fixtureHashes  map[string][32]byte
	readyCode      int
	readyOut, errS string
}

func (s *s54State) tempDir(prefix string) (string, error) {
	// A short root: dsh web binds <home>/run/web-<hash>.sock, and a Unix socket
	// address is limited to 108 bytes.
	d, err := os.MkdirTemp("", prefix)
	if err == nil {
		s.tmp = append(s.tmp, d)
	}
	return d, err
}

func (s *s54State) givenLeg(leg, service string) error {
	goos, ok := s54Legs[leg]
	if !ok {
		return fmt.Errorf("DH-E-BOOT-1 has no %q leg; its legs are Windows 11 and Linux", leg)
	}
	s.leg, s.service, s.goos = leg, service, goos
	switch {
	case runtime.GOOS == goos && (leg != "Windows 11" || s54Windows11()):
		s.route = "native"
	case runtime.GOOS == goos:
		return fmt.Errorf("the required %s leg needs %s, and this host is %s", leg, service, s54OSVersion())
	case goos == "linux" && runtime.GOOS == "windows":
		if err := s54WSLReady(); err != nil {
			return fmt.Errorf("the required %s leg routes to %s through WSL: %w", leg, service, err)
		}
		// The preflight runs first inside WSL, on the leg's own host.
		s.route = "wsl"
		return nil
	default:
		return fmt.Errorf("the required %s leg needs %s, which this %s/%s host cannot reach", leg, service, runtime.GOOS, runtime.GOARCH)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	info, err := s54ProvideBrowser(ctx)
	if err != nil {
		return fmt.Errorf("service:chromium for the %s leg: %w", leg, err)
	}
	s.res.Browser = fmt.Sprintf("%s %s (%s)", info.Path, info.Version, info.Source)
	s54T.Logf("%s leg on %s: browser preflight passed: %s", leg, s54OSVersion(), s.res.Browser)
	return nil
}

func (s *s54State) givenSetup(httpEntry, optional string) error {
	if httpEntry != "host.listen" || optional != "tools.broken" {
		return fmt.Errorf("the committed DH-E-BOOT-1 inputs name host.listen and tools.broken, not %s and %s", httpEntry, optional)
	}
	if s.route != "native" {
		return nil
	}
	s54BinOnce.Do(func() {
		mod, err := dshbin.ModuleDir()
		if err != nil {
			s54T.Fatal(err)
		}
		s54Bin = launcher.Build(s54T, mod, dshbin.DshPackage)
	})
	dir, err := s.tempDir("s54")
	if err != nil {
		return err
	}
	s.home = filepath.Join(dir, "home")
	s.res.Overlay = filepath.Join(dir, "overlay.yml")
	if _, err := os.Stat(s.home); !os.IsNotExist(err) {
		return fmt.Errorf("the temporary home %s is not empty: %v", s.home, err)
	}
	return nil
}

func (s *s54State) whenSteps() error {
	if s.route == "wsl" {
		return s54RunWSL(s.repo, &s.res)
	}
	if err := s.runNative(); err != nil {
		return err
	}
	if out := os.Getenv(s54ResultEnv); out != "" {
		b, err := json.MarshalIndent(&s.res, "", "  ")
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o644)
	}
	return nil
}

func (s *s54State) args() []string {
	return []string{"--home", s.home, "--layer", s.res.Overlay, "web"}
}

func (s *s54State) runNative() error {
	r := &s.res
	r.Env = runtime.GOOS + "/" + runtime.GOARCH
	commit, _, err := brgCommit(filepath.Join(s.repo, "src", "harness"))
	if err != nil {
		return err
	}
	r.Commit = commit
	holder, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer holder.Close()
	r.Port = fmt.Sprint(holder.Addr().(*net.TCPAddr).Port)
	if err := os.WriteFile(r.Overlay, []byte(strings.ReplaceAll(s54Layer, "{port}", r.Port)), 0o600); err != nil {
		return err
	}

	// (1) The port is held. launcher owns the whole tree, so a leaked child is seen.
	h := launcher.Spawn(s54T, launcher.Program{Argv: append([]string{s54Bin}, s.args()...)})
	r.Exited1 = h.Await(s54Bound)
	r.Took1 = time.Since(h.Started)
	if r.Exited1 {
		r.Code1 = h.Process.ExitCode()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := h.Process.TreeGone(ctx); err != nil {
			r.Tree1 = err.Error()
		}
		cancel()
	}
	r.Out1, r.Err1 = h.Stdout.String(), h.Stderr.String()
	_ = h.Stop()
	if m := regexp.MustCompile(`\(report: ([^)]+)\)`).FindStringSubmatch(r.Err1); m != nil {
		r.Report = m[1]
		if _, err := os.Stat(m[1]); err != nil {
			r.ReportError = err.Error()
		}
	}

	// (2) The port is released.
	if err := holder.Close(); err != nil {
		return err
	}
	p, err := s54Start(s54Bin, s.args()...)
	if err != nil {
		return err
	}
	defer func() {
		if !p.exited() {
			_ = p.cmd.Process.Kill()
			<-p.done
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), s54Bound)
	_ = procwait.Poll(ctx, func() bool { return strings.Contains(p.stderr.String(), webReadyLine) || p.exited() })
	cancel()
	r.Ready2 = strings.Contains(p.stderr.String(), webReadyLine) && !p.exited()
	if r.Ready2 {
		// The warning is printed with the readiness lines; let them all land.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = procwait.Poll(ctx, func() bool { return strings.Contains(p.stderr.String(), "dsh: warning:") })
		cancel()
		client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if resp, err := client.Get("http://127.0.0.1:" + r.Port + "/"); err != nil {
			r.Served2 = err.Error()
		} else {
			resp.Body.Close()
		}
		client.CloseIdleConnections()
	}
	r.Err2 = p.stderr.String()

	// (4) The termination signal: SIGTERM on POSIX, closing the console on Windows.
	if r.Ready2 {
		if err := s54Terminate(p); err != nil {
			return fmt.Errorf("the termination signal: %w", err)
		}
		select {
		case <-p.done:
			r.Exited4, r.Code4 = true, p.cmd.ProcessState.ExitCode()
		case <-time.After(s54Bound):
		}
		if l, err := net.Listen("tcp", "127.0.0.1:"+r.Port); err != nil {
			r.PortFree4 = err.Error()
		} else {
			l.Close()
		}
	}

	// (3) Chromium: the real scenario through the bridge, all four steps over again.
	return s.bridge()
}

// bridge runs the real scenario through the bridge on a scratch root holding this
// checkout's index, so no run file lands in the repository. DSH_BROWSER is the
// browser s54ProvideBrowser provisioned and preflighted.
func (s *s54State) bridge() error {
	root, err := s.tempDir("s54root")
	if err != nil {
		return err
	}
	index, err := os.ReadFile(filepath.Join(s.repo, filepath.FromSlash(brgIndex)))
	if err != nil {
		return err
	}
	dst := filepath.Join(root, filepath.FromSlash(brgIndex))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, index, 0o644); err != nil {
		return err
	}
	children := "pgrep -P {pid} || true"
	if runtime.GOOS == "windows" {
		children = `powershell -NoProfile -Command "Get-CimInstance Win32_Process -Filter 'ParentProcessId={pid}' | ForEach-Object ProcessId"`
	}
	env := map[string]string{
		"DSH_SCENARIO_BOOT1_LAYER":    s54Layer,
		"DSH_SCENARIO_BOOT1_HTTP":     "host.listen",
		"DSH_SCENARIO_BOOT1_OPTIONAL": "tools.broken",
		"DSH_SCENARIO_BOOT1_BOUND":    s54Bound.String(),
		"DSH_SCENARIO_BOOT1_CHILDREN": children,
		"DSH_BIN":                     s54Bin,
		brgVariantEnv:                 brgOSVariants[s54ID][runtime.GOOS],
	}
	short, err := s54ShortTemp()
	if err != nil {
		return fmt.Errorf("a short TMP for the bridged run: %w", err)
	}
	if short != "" {
		s.tmp = append(s.tmp, short)
		env["TMP"], env["TEMP"] = short, short
	}
	for k, v := range env {
		old, had := os.LookupEnv(k)
		os.Setenv(k, v)
		defer func() {
			if had {
				os.Setenv(k, old)
			} else {
				os.Unsetenv(k)
			}
		}()
	}
	var out bytes.Buffer
	b := &brgBridge{harness: filepath.Join(s.repo, "src", "harness"), pkg: brgScenarios, root: root, out: &out}
	run, err := b.run(s54T, s54ID, s54Test)
	if run == nil {
		return fmt.Errorf("the bridged %s run: %w", s54Test, err)
	}
	r := &s.res
	r.Result, r.Row, r.Variant, r.Fails, r.Skips = run.Result, run.Row, run.Variant, run.Fails, run.Skips
	r.BridgeTestsSeen = slices.Sorted(maps.Keys(run.Passes))
	if err != nil {
		r.BridgeError = err.Error()
	}
	if data, rerr := os.ReadFile(run.File); rerr == nil {
		r.Text = strings.ReplaceAll(string(data), "\r\n", "\n")
	}
	s54T.Logf("bridged %s: %s", s54Test, strings.TrimSpace(out.String()))
	return nil
}

func (s *s54State) thenStep1(httpEntry, optional string) error {
	r := &s.res
	var problems []string
	if !r.Exited1 {
		return fmt.Errorf("the held-port launch on %s did not exit within %s:\n%s", r.Env, s54Bound, r.Err1)
	}
	if r.Code1 != 78 {
		problems = append(problems, fmt.Sprintf("exit %d after %s, want 78", r.Code1, r.Took1))
	}
	for _, want := range []string{httpEntry, "[required]", "bind", "127.0.0.1:" + r.Port, optional, r.Overlay} {
		if !strings.Contains(r.Err1, want) {
			problems = append(problems, fmt.Sprintf("stderr does not name %q", want))
		}
	}
	if !regexp.MustCompile(regexp.QuoteMeta(httpEntry) + ` \(host\.listen\) at [^\n]*: failed: listen tcp [^\n]*bind[^\n]*\[required\]`).MatchString(r.Err1) {
		problems = append(problems, httpEntry+" is not named as a failed required entry with the bind error")
	}
	if !regexp.MustCompile(regexp.QuoteMeta(optional) + ` \(fs\.tools\) at ` + regexp.QuoteMeta(r.Overlay) + `:\d+:\d+: failed: invalid config`).MatchString(r.Err1) {
		problems = append(problems, optional+" is not named at the overlay's file, line and column")
	}
	switch {
	case r.Report == "":
		problems = append(problems, "stderr gives no diagnostic file path")
	case r.ReportError != "":
		problems = append(problems, fmt.Sprintf("the diagnostic file %s: %s", r.Report, r.ReportError))
	}
	if r.Out1 != "" {
		problems = append(problems, "stdout is not empty:\n"+r.Out1)
	}
	if r.Tree1 != "" {
		problems = append(problems, "child processes remain: "+r.Tree1)
	}
	if len(problems) > 0 {
		return fmt.Errorf("step 1 on %s: %s\nstderr:\n%s", r.Env, strings.Join(problems, "; "), r.Err1)
	}
	return nil
}

func (s *s54State) thenStep2(optional string) error {
	r := &s.res
	if !r.Ready2 {
		return fmt.Errorf("step 2 on %s did not reach readiness (%q) within %s:\n%s", r.Env, webReadyLine, s54Bound, r.Err2)
	}
	if r.Served2 != "" {
		return fmt.Errorf("step 2 on %s is ready but the port does not answer HTTP: %s", r.Env, r.Served2)
	}
	var warnings []string
	for _, l := range strings.Split(r.Err2, "\n") {
		if strings.Contains(strings.ToLower(l), "warn") {
			warnings = append(warnings, l)
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], optional) {
		return fmt.Errorf("step 2 on %s printed %d warnings %q, want exactly one naming %s:\n%s", r.Env, len(warnings), warnings, optional, r.Err2)
	}
	return nil
}

func (s *s54State) thenStep3() error {
	r := &s.res
	if r.Result != "passed" || len(r.Fails) > 0 || len(r.Skips) > 0 || !slices.Contains(r.BridgeTestsSeen, s54Test) {
		return fmt.Errorf("on %s with %s the bridged %s is %s (fails %v, skips %v, passes %v): %s\n%s",
			r.Env, r.Browser, s54Test, r.Result, r.Fails, r.Skips, r.BridgeTestsSeen, r.BridgeError, r.Text)
	}
	return nil
}

func (s *s54State) thenStep4() error {
	r := &s.res
	switch {
	case !r.Exited4:
		return fmt.Errorf("step 4 on %s: the host did not exit within %s of the termination signal", r.Env, s54Bound)
	case r.Code4 != 0:
		return fmt.Errorf("step 4 on %s: the host exited %d after the termination signal, want 0", r.Env, r.Code4)
	case r.PortFree4 != "":
		return fmt.Errorf("step 4 on %s: port %s is not free after exit: %s", r.Env, r.Port, r.PortFree4)
	}
	return nil
}

func (s *s54State) thenRow(leg, want string) error {
	r := &s.res
	if leg != s.leg || want != "passed" {
		return fmt.Errorf("the %q row of the %q leg reading %q is not this scenario's", leg, s.leg, want)
	}
	if goos, _, _ := strings.Cut(r.Env, "/"); goos != s.goos {
		return fmt.Errorf("the %s leg ran on %s, not on %s", leg, r.Env, s.goos)
	}
	if r.Variant != leg || !strings.Contains(r.Row, "| "+leg+" |") || !strings.Contains(r.Row, "| passed |") {
		return fmt.Errorf("the bridged run printed %q, not a passed %s row", r.Row, leg)
	}
	evidence, err := brgEvidenceKind(filepath.Join(s.repo, filepath.FromSlash(brgIndex)), s54ID)
	if err != nil {
		return err
	}
	row := fmt.Sprintf("| %s | %s | acceptance | required | %s | %s | %s | passed | evidence/runs/%s |\n",
		s54ID, leg, evidence, r.Env, r.Commit, brgRunName(s54ID, leg, r.Commit))
	if strings.TrimSpace(row) != r.Row {
		return fmt.Errorf("the bridge's row %q is not the leg's row %q", r.Row, strings.TrimSpace(row))
	}
	s54T.Logf("row: %s", r.Row)

	// The Windows 11 row joins the fixture's Linux row; the Linux row replaces it.
	rows := s54Fixture + row
	if leg == "Linux" {
		rows = row
	}
	code, stdout, stderr, err := s54RunEntered(s.repo, s54Fixture, rows)
	if err != nil {
		return err
	}
	mine := "DH-E-BOOT-1 [" + leg + "]"
	other := map[string]string{"Windows 11": "Linux", "Linux": "Windows 11"}[leg]
	for _, b := range s54BlockersOf(stdout) {
		if strings.Contains(b, mine) || !strings.HasPrefix(b, "DH-E-BOOT-1 ["+other+"]") {
			return fmt.Errorf("ready with the passed %s row still blocks on %q\n%s", leg, b, stdout)
		}
	}
	if leg == "Windows 11" && code != 0 {
		return fmt.Errorf("ready with both legs passed exits %d\n%s%s", code, stdout, stderr)
	}
	return nil
}

func (s *s54State) givenFixture(rel, variant, leg string) error {
	s.fixture = filepath.Join(s.repo, "tools", "harness-gate", filepath.FromSlash(strings.TrimSuffix(rel, "/")))
	rec, err := os.ReadFile(filepath.Join(s.fixture, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-22.md"))
	if err != nil {
		return err
	}
	var got []string
	for _, l := range strings.Split(strings.ReplaceAll(string(rec), "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, "| "+s54ID+" |") {
			c := strings.Split(strings.Trim(l, "|"), "|")
			got = append(got, strings.TrimSpace(c[1])+"/"+strings.TrimSpace(c[3]))
		}
	}
	if !slices.Equal(got, []string{variant + "/" + leg}) {
		return fmt.Errorf("the fixture's %s rows are %v, want only %s with leg %s", s54ID, got, variant, leg)
	}
	s.fixtureHashes, err = s54HashTree(s.fixture)
	return err
}

func (s *s54State) whenFixtureReady(cmdline string) error {
	if cmdline != "harness-gate "+strings.Join(s54ReadyS22, " ")+" --root <tree>" {
		return fmt.Errorf("unexpected command %q", cmdline)
	}
	code, stdout, stderr, err := s54RunEnteredTree(s.repo, s.fixture, nil)
	s.readyCode, s.readyOut, s.errS = code, stdout, stderr
	return err
}

func (s *s54State) thenOwes(variant string) error {
	blockers := s54BlockersOf(s.readyOut)
	want := "DH-E-BOOT-1 [" + variant + "] (venue acceptance, leg required) has no row in ## Scenarios; the stage owes it"
	if s.readyCode != 1 || len(blockers) != 1 || !strings.HasPrefix(blockers[0], want) {
		return fmt.Errorf("ready: exit %d, blockers %q; want exit 1 and the one blocker %q\nstderr:\n%s", s.readyCode, blockers, want, s.errS)
	}
	return nil
}

func (s *s54State) thenGolden(tree, rel string) error {
	b, err := os.ReadFile(filepath.Join(s.repo, "tools", "harness-gate", filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	golden := strings.ReplaceAll(string(b), "\r\n", "\n")
	prefix := "== " + tree + ": " + strings.Join(s54ReadyS22, " ") + " (exit "
	i := strings.Index(golden, prefix)
	if i < 0 {
		return fmt.Errorf("%s has no %q section", rel, prefix)
	}
	want := golden[i:]
	if j := strings.Index(want[len(prefix):], "\n== "); j >= 0 {
		want = want[:len(prefix)+j+1]
	}
	got := fmt.Sprintf("%s%d)\n%s", prefix, s.readyCode, s.readyOut)
	if s.errS != "" {
		got += "stderr: " + s.errS
	}
	if got != want {
		return fmt.Errorf("ready over %s differs from %s\n--- got\n%s--- want\n%s", tree, rel, got, want)
	}
	return nil
}

func (s *s54State) thenFixtureUnchanged() error {
	h, err := s54HashTree(s.fixture)
	if err != nil {
		return err
	}
	if !maps.Equal(h, s.fixtureHashes) {
		return fmt.Errorf("the committed fixture tree %s changed", s.fixture)
	}
	return nil
}

// s54BuildGate builds tools/harness-gate of this checkout once, with GOWORK off.
func s54BuildGate(repo string) (string, error) {
	s54GateOnce.Do(func() {
		dir, err := os.MkdirTemp("", "s54gate")
		if err != nil {
			s54GateErr = err
			return
		}
		s54Gate = filepath.Join(dir, "harness-gate")
		if runtime.GOOS == "windows" {
			s54Gate += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", s54Gate, ".")
		cmd.Dir = filepath.Join(repo, "tools", "harness-gate")
		cmd.Env = brgEnv([]string{"GOWORK"}, "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			s54GateErr = fmt.Errorf("build harness-gate: %v\n%s", err, out)
		}
	})
	return s54Gate, s54GateErr
}

// s54RunEntered runs ready DH-S-22 over the entered boot1_one_leg tree with its one
// DH-E-BOOT-1 row old replaced by rows.
func s54RunEntered(repo, old, rows string) (int, string, string, error) {
	tree := filepath.Join(repo, "tools", "harness-gate", "testdata", "closure", "m3", "boot1_one_leg")
	return s54RunEnteredTree(repo, tree, func(root string) error {
		p := filepath.Join(root, "docs", "stories", "harness-DSH-M3", "evidence", "DH-S-22.md")
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		src := strings.ReplaceAll(string(b), "\r\n", "\n")
		if strings.Count(src, old) != 1 {
			return fmt.Errorf("%s does not hold the row %q once", p, old)
		}
		return os.WriteFile(p, []byte(strings.Replace(src, old, rows, 1)), 0o644)
	})
}

// s54RunEnteredTree runs ready DH-S-22 on a private copy of tree laid over the
// committed testdata/entry/m3/m2_closed tree (m3close_test.go's m3EnteredTree), so
// the M3 entry holds and the tree is judged on its M3 records alone; edit, when set,
// changes the copy first. Exit 2 (usage or internal error) is never an answer.
func s54RunEnteredTree(repo, tree string, edit func(root string) error) (int, string, string, error) {
	bin, err := s54BuildGate(repo)
	if err != nil {
		return 0, "", "", err
	}
	tmp, err := os.MkdirTemp("", "s54tree")
	if err != nil {
		return 0, "", "", err
	}
	defer os.RemoveAll(tmp)
	gate := filepath.Join(repo, "tools", "harness-gate")
	if err := os.CopyFS(tmp, os.DirFS(filepath.Join(gate, "testdata", "entry", "m3", "m2_closed"))); err != nil {
		return 0, "", "", err
	}
	if err := os.CopyFS(filepath.Join(tmp, "docs"), os.DirFS(filepath.Join(tree, "docs"))); err != nil {
		return 0, "", "", fmt.Errorf("copy %s: %w", tree, err)
	}
	read := func(dir string) (string, error) {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(brgIndex)))
		return strings.ReplaceAll(string(b), "\r\n", "\n"), err
	}
	m2, err := read(tmp)
	if err != nil {
		return 0, "", "", err
	}
	m3, err := read(tree)
	if err != nil {
		return 0, "", "", err
	}
	head, _, ok := strings.Cut(m2, "  # M3 stages\n")
	_, stages, ok2 := strings.Cut(m3, "\nstages:\n")
	if !ok || !ok2 {
		return 0, "", "", fmt.Errorf("cannot merge the indexes of m2_closed and %s", tree)
	}
	if err := os.WriteFile(filepath.Join(tmp, filepath.FromSlash(brgIndex)), []byte(head+stages), 0o644); err != nil {
		return 0, "", "", err
	}
	if edit != nil {
		if err := edit(tmp); err != nil {
			return 0, "", "", err
		}
	}
	cmd := exec.Command(bin, append(slices.Clone(s54ReadyS22), "--root", tmp)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return 0, "", "", err
		}
		code = exit.ExitCode()
	}
	if code == 2 {
		return code, "", "", fmt.Errorf("ready exits 2\nstdout:\n%sstderr:\n%s", stdout.String(), stderr.String())
	}
	return code, stdout.String(), stderr.String(), nil
}

func s54BlockersOf(stdout string) []string {
	var out []string
	for _, l := range strings.Split(stdout, "\n") {
		if b, ok := strings.CutPrefix(l, "  - "); ok {
			out = append(out, b)
		}
	}
	return out
}

func s54HashTree(dir string) (map[string][32]byte, error) {
	out := map[string][32]byte{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		out[filepath.ToSlash(rel)] = sha256.Sum256(b)
		return nil
	})
	return out, err
}

func InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_launch_that_cannot_serve_fails_loudly(ctx *godog.ScenarioContext) {
	s := &s54State{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		repo, err := brgRepoRoot()
		*s = s54State{repo: repo}
		return c, err
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for _, d := range s.tmp {
			_ = os.RemoveAll(d)
		}
		return c, err
	})

	ctx.Step(`^the "([^"]*)" leg of DH-E-BOOT-1 on the provided "([^"]*)" with Chromium from DSH_BROWSER provisioned there and passing its browser preflight first$`, s.givenLeg)
	ctx.Step(`^the dsh binary built from this checkout, an empty temporary home, the port of "([^"]*)" held by a second program and an overlay giving the optional tool entry "([^"]*)" an invalid config value$`, s.givenSetup)
	ctx.Step(`^steps 1-4 run on that leg's host$`, s.whenSteps)
	ctx.Step(`^step 1 exits 78 within the start-up bound, stderr naming "([^"]*)" as required with the bind error and "([^"]*)" at the overlay's file, line and column with the diagnostic file's path, stdout empty and no child process left$`, s.thenStep1)
	ctx.Step(`^step 2 reaches readiness with exactly one warning, naming "([^"]*)"$`, s.thenStep2)
	ctx.Step(`^step 3 shows the first page in Chromium with the launch token: the bridged real scenario passes, failing and skipping nothing$`, s.thenStep3)
	ctx.Step(`^step 4 exits 0 after the termination signal and the port is free$`, s.thenStep4)
	ctx.Step(`^the "([^"]*)" row reads "([^"]*)" and "ready --story harness:DSH-M3 --stage DH-S-22" over the boot1_one_leg tree no longer owes it$`, s.thenRow)

	ctx.Step(`^the committed fixture tree "([^"]*)" whose DH-E-BOOT-1 obligation has only its "([^"]*)" row with leg "([^"]*)"$`, s.givenFixture)
	ctx.Step(`^"([^"]*)" runs over it$`, s.whenFixtureReady)
	ctx.Step(`^it exits 1 with one blocker naming the owed "([^"]*)" row of DH-E-BOOT-1 as missing$`, s.thenOwes)
	ctx.Step(`^its exit code and stdout equal the "([^"]*)" DH-S-22 section of "([^"]*)"$`, s.thenGolden)
	ctx.Step(`^the committed fixture tree is unchanged$`, s.thenFixtureUnchanged)
}

func TestE2E_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_launch_that_cannot_serve_fails_loudly(t *testing.T) {
	s54T = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_22_acceptance_of_the_web_ui_in_real_browsers_launch_that_cannot_serve_fails_loudly,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_22_acceptance_of_the_web_ui_in_real_browsers_launch_that_cannot_serve_fails_loudly.feature"},
			Tags:     os.Getenv(s54TagsEnv),
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("launch that cannot serve fails loudly scenarios failed")
	}
}

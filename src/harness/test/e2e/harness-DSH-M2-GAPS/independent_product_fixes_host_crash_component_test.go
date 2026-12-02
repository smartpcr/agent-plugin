//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
)

const hccCrashtestPkg = "github.com/smartpcr/agent-plugin/src/harness/internal/host/diag/crashtest"

// hccT is the suite's *testing.T, for the test kits that take a testing.TB.
var hccT *testing.T

// hccBin is the testhook dsh, built once per test binary into hccBinDir.
var (
	hccBinOnce sync.Once
	hccBinPath string
	hccBinErr  error
	hccBinDir  string
)

func hccTesthookDsh() (string, error) {
	hccBinOnce.Do(func() {
		dir, err := dshbin.ModuleDir()
		if err != nil {
			hccBinErr = err
			return
		}
		tool, err := exec.LookPath("go")
		if err != nil {
			hccBinErr = fmt.Errorf("the go tool is required: %w", err)
			return
		}
		hccBinDir, err = os.MkdirTemp("", "hcc-dsh-")
		if err != nil {
			hccBinErr = err
			return
		}
		out := filepath.Join(hccBinDir, "dsh")
		if os.PathSeparator == '\\' {
			out += ".exe"
		}
		cmd := exec.Command(tool, "build", "-tags", "testhook", "-o", out, "./cmd/dsh")
		cmd.Dir = dir
		if b, err := cmd.CombinedOutput(); err != nil {
			hccBinErr = fmt.Errorf("go build -tags testhook ./cmd/dsh: %v\n%s", err, b)
			return
		}
		hccBinPath = out
	})
	return hccBinPath, hccBinErr
}

// hccApp is a fake launch.App: its Stop is the fake fatal stop, counted.
type hccApp struct {
	calls   atomic.Int32
	stopped chan struct{}
	again   chan struct{} // closed by a second, unexpected Stop
	once    sync.Once
	reason  atomic.Value
	status  atomic.Int32
}

func (a *hccApp) Ready() <-chan struct{}    { return nil }
func (a *hccApp) Stopping() <-chan struct{} { return a.stopped }
func (a *hccApp) Stop(r launch.Reason, status int) {
	if a.calls.Add(1) == 2 {
		close(a.again)
	}
	a.reason.Store(r)
	a.status.Store(int32(status))
	a.once.Do(func() { close(a.stopped) })
}

type hccState struct {
	// diag.Go
	reportsDir string
	stderr     *bytes.Buffer
	path       *diag.Path
	app        *hccApp
	root       *cordis.Context
	report     string

	// dsh
	bin     string
	failure string // the crash leg configured in testhookHome
	home    string
	before  []string
	codes   []int
	outs    []string // standard error of each run, captured apart from stdout
	stdouts []string

	// in-process decode
	configJSON string
	decode     hccDecodeResult
	firstTwo   []string
	newReport  string

	// release
	modDir string
	deps   []string
	golden []byte
}

func (s *hccState) cleanup() {
	if s.root != nil {
		s.root.Dispose()
	}
}

func (s *hccState) diagGoWithTempPath() error {
	s.reportsDir = filepath.Join(hccT.TempDir(), "reports")
	if err := os.MkdirAll(s.reportsDir, 0o700); err != nil {
		return err
	}
	s.stderr = &bytes.Buffer{}
	s.path = diag.New(diag.Config{Reports: s.reportsDir, Stderr: s.stderr})
	s.app = &hccApp{stopped: make(chan struct{}), again: make(chan struct{})}
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	s.root = root
	if _, err := diag.Key.Provide(root, s.path); err != nil {
		return err
	}
	if _, err := launch.AppKey.Provide(root, launch.App(s.app)); err != nil {
		return err
	}
	return nil
}

func (s *hccState) goroutinePanics(kind string) error {
	var fn func()
	switch kind {
	case "string":
		fn = func() { panic("hcc-boom") }
	case "runtime.Error":
		fn = func() {
			var p *int
			_ = *p
		}
	default:
		return fmt.Errorf("unknown panic kind %q", kind)
	}
	diag.Go(s.root, "hcc", fn)
	select {
	case <-s.app.stopped:
	case <-time.After(30 * time.Second):
		return errors.New("diag.Go did not call the fatal stop within 30s")
	}
	// Hold a 100 ms window for a second, unexpected stop before counting.
	window := time.NewTimer(100 * time.Millisecond)
	defer window.Stop()
	select {
	case <-s.app.again:
	case <-window.C:
	}
	return nil
}

func (s *hccState) oneReportWithSourceAndStack() error {
	names, err := diag.Reports(s.reportsDir)
	if err != nil {
		return err
	}
	if len(names) != 1 {
		return fmt.Errorf("reports = %q, want exactly one", names)
	}
	if ok, _ := filepath.Match("report-*.txt", names[0]); !ok {
		return fmt.Errorf("report name %q does not match report-*.txt", names[0])
	}
	s.report = filepath.Join(s.reportsDir, names[0])
	if said, got := s.path.Said(); !said || got != s.report {
		return fmt.Errorf("Said = %v, %q; want true, %s", said, got, s.report)
	}
	text, err := os.ReadFile(s.report)
	if err != nil {
		return err
	}
	for _, want := range []string{"source:  hcc", "goroutine ", "independent_product_fixes_host_crash_component_test.go"} {
		if !bytes.Contains(text, []byte(want)) {
			return fmt.Errorf("report lacks %q:\n%s", want, text)
		}
	}
	return nil
}

func (s *hccState) reportNamesValue(value string) error {
	text, err := os.ReadFile(s.report)
	if err != nil {
		return err
	}
	if !bytes.Contains(text, []byte("panic: "+value)) {
		return fmt.Errorf("report lacks %q:\n%s", "panic: "+value, text)
	}
	return nil
}

func (s *hccState) stderrNamesReport() error {
	if want := "(report: " + s.report + ")"; !strings.Contains(s.stderr.String(), want) {
		return fmt.Errorf("stderr %q does not name %s", s.stderr.String(), s.report)
	}
	return nil
}

func (s *hccState) fakeStopOnce() error {
	if n := s.app.calls.Load(); n != 1 {
		return fmt.Errorf("fatal stop called %d times, want 1", n)
	}
	if r, _ := s.app.reason.Load().(launch.Reason); r != launch.Fatal {
		return fmt.Errorf("stop reason %q, want %q", r, launch.Fatal)
	}
	if st := int(s.app.status.Load()); st != output.Fatal {
		return fmt.Errorf("stop status %d, want %d", st, output.Fatal)
	}
	return nil
}

func (s *hccState) testhookHome(failure string) error {
	bin, err := hccTesthookDsh()
	if err != nil {
		return err
	}
	s.bin = bin
	s.failure = failure
	s.home = temphome.New(hccT).Root()
	temphome.Layer(hccT, s.home, profile.Headless,
		`- insert: [{id: crash, name: diag.crashtest, config: {failure: "`+failure+`"}}]`+"\n")
	s.before, err = s.reports()
	return err
}

func (s *hccState) reports() ([]string, error) {
	return diag.Reports(home.New(s.home).Reports())
}

func (s *hccState) runOnce() error {
	cmd := exec.Command(s.bin, "--home", s.home, "headless", "crash")
	var stdout, out bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &out
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(2 * time.Minute):
		_ = cmd.Process.Kill()
		<-done
		return fmt.Errorf("dsh did not exit within 2m\nstdout:\n%s\nstderr:\n%s", stdout.String(), out.String())
	}
	code := 0
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		code = exit.ExitCode()
	default:
		return fmt.Errorf("dsh: %v\nstdout:\n%s\nstderr:\n%s", err, stdout.String(), out.String())
	}
	s.codes = append(s.codes, code)
	s.outs = append(s.outs, out.String())
	s.stdouts = append(s.stdouts, stdout.String())
	return nil
}

func (s *hccState) runs() error { return s.runOnce() }

func (s *hccState) runsN(n int) error {
	for i := range n {
		if err := s.runOnce(); err != nil {
			return fmt.Errorf("run %d: %w", i+1, err)
		}
		if i == 1 {
			got, err := s.reports()
			if err != nil {
				return err
			}
			s.firstTwo = got
		}
	}
	return nil
}

func (s *hccState) exitsNonZero() error {
	if len(s.codes) != 1 || s.codes[0] == 0 {
		return fmt.Errorf("exit codes %v, want one non-zero\n%s", s.codes, strings.Join(s.outs, "\n"))
	}
	return nil
}

func (s *hccState) everyRunNonZero() error {
	for i, c := range s.codes {
		if c == 0 {
			return fmt.Errorf("run %d exited 0\n%s", i+1, s.outs[i])
		}
	}
	return nil
}

func (s *hccState) oneNewReport() error {
	after, err := s.reports()
	if err != nil {
		return err
	}
	if len(after) != len(s.before)+1 {
		return fmt.Errorf("reports %v -> %v, want one new\n%s", s.before, after, strings.Join(s.outs, "\n"))
	}
	for _, n := range after {
		if !slices.Contains(s.before, n) {
			s.newReport = filepath.Join(home.New(s.home).Reports(), n)
		}
	}
	if ok, _ := filepath.Match("report-*.txt", filepath.Base(s.newReport)); !ok {
		return fmt.Errorf("new report %q does not match report-*.txt", s.newReport)
	}
	return nil
}

// newReportOwnerOnly is the ACL check on Windows (home.CheckPrivate) and, off
// Windows, the exact mode 0600 as well.
func (s *hccState) newReportOwnerOnly() error {
	if err := home.CheckPrivate(s.newReport); err != nil {
		return fmt.Errorf("report %s not owner-only: %w", s.newReport, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(s.newReport)
		if err != nil {
			return err
		}
		if got := info.Mode().Perm(); got != 0o600 {
			return fmt.Errorf("report %s mode %04o, want 0600", s.newReport, got)
		}
	}
	return nil
}

func (s *hccState) stderrPrintsNewReport() error {
	want := "(report: " + s.newReport + ")"
	if !strings.Contains(s.outs[0], want) {
		return fmt.Errorf("stderr does not name %s:\n%s", s.newReport, s.outs[0])
	}
	if strings.Contains(s.stdouts[0], want) {
		return fmt.Errorf("the report path went to stdout, not only stderr:\n%s", s.stdouts[0])
	}
	return nil
}

func (s *hccState) newReportHoldsSource(source string) error {
	text, err := os.ReadFile(s.newReport)
	if err != nil {
		return err
	}
	wants := []string{"source:  " + source, "== goroutines", "goroutine "}
	// Per-leg markers, so a panic or fault leg that fell back to the load
	// path (or never reached diag.Go) cannot pass.
	switch s.failure {
	case "load":
	case "panic":
		wants = append(wants, "diag.Go")
	case "fault":
		wants = append(wants, "diag.Go", "runtime error:")
	default:
		return fmt.Errorf("unknown crash leg %q", s.failure)
	}
	for _, want := range wants {
		if !bytes.Contains(text, []byte(want)) {
			return fmt.Errorf("%s report lacks %q:\n%s", s.failure, want, text)
		}
	}
	return nil
}

func (s *hccState) holdsMaxReports() error {
	got, err := s.reports()
	if err != nil {
		return err
	}
	if len(got) != diag.MaxReports {
		return fmt.Errorf("%d reports, want %d: %v", len(got), diag.MaxReports, got)
	}
	return nil
}

func (s *hccState) twoOldestGone() error {
	if len(s.firstTwo) != 2 {
		return fmt.Errorf("after two runs reports = %v, want two", s.firstTwo)
	}
	got, err := s.reports()
	if err != nil {
		return err
	}
	for _, old := range s.firstTwo {
		if slices.Contains(got, old) {
			return fmt.Errorf("oldest report %s kept: %v", old, got)
		}
	}
	return nil
}

func (s *hccState) releaseCmdDsh() error {
	dir, err := dshbin.ModuleDir()
	if err != nil {
		return err
	}
	s.modDir = dir
	return nil
}

func (s *hccState) goListAndGolden() error {
	tool, err := exec.LookPath("go")
	if err != nil {
		return fmt.Errorf("the go tool is required: %w", err)
	}
	cmd := exec.Command(tool, "list", "-tags=", "-deps", "./cmd/dsh")
	cmd.Dir = s.modDir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("go list: %v\n%s", err, stderr.String())
	}
	s.deps = strings.Fields(string(out))
	s.golden, err = os.ReadFile(filepath.Join(s.modDir, "internal", "boot", "catalog", "testdata", "catalog.golden"))
	return err
}

func (s *hccState) crashtestNotDep() error {
	if !slices.Contains(s.deps, "github.com/smartpcr/agent-plugin/src/harness/internal/host/diag") {
		return fmt.Errorf("go list output does not look like dsh's deps: %v", s.deps)
	}
	if slices.Contains(s.deps, hccCrashtestPkg) {
		return fmt.Errorf("release dsh depends on %s", hccCrashtestPkg)
	}
	return nil
}

func (s *hccState) goldenNoRow() error {
	if len(s.golden) == 0 {
		return errors.New("catalog.golden is empty")
	}
	if bytes.Contains(s.golden, []byte("diag.crashtest")) {
		return errors.New("the release catalogue golden lists diag.crashtest")
	}
	return nil
}

// hccDecodeResult is what testdata/hccdecode prints: crashtest.Config decoded
// and validated in its process (crashtest compiles only under testhook).
type hccDecodeResult struct {
	Decoded     bool   `json:"decoded"`
	ConfigError bool   `json:"configError"`
	Error       string `json:"error"`
	Issues      []struct {
		Path    string `json:"path"`
		Message string `json:"message"`
	} `json:"issues"`
	Failures []string `json:"failures"`
}

var (
	hccDecodeOnce sync.Once
	hccDecodePath string
	hccDecodeErr  error
)

func hccDecoder() (string, error) {
	hccDecodeOnce.Do(func() {
		if _, err := hccTesthookDsh(); err != nil { // makes hccBinDir
			hccDecodeErr = err
			return
		}
		dir, err := dshbin.ModuleDir()
		if err != nil {
			hccDecodeErr = err
			return
		}
		out := filepath.Join(hccBinDir, "hccdecode")
		if runtime.GOOS == "windows" {
			out += ".exe"
		}
		cmd := exec.Command("go", "build", "-tags", "testhook", "-o", out, "./test/e2e/harness-DSH-M2-GAPS/testdata/hccdecode")
		cmd.Dir = dir
		if b, err := cmd.CombinedOutput(); err != nil {
			hccDecodeErr = fmt.Errorf("go build -tags testhook hccdecode: %v\n%s", err, b)
			return
		}
		hccDecodePath = out
	})
	return hccDecodePath, hccDecodeErr
}

func (s *hccState) crashConfig(failure string) error {
	s.configJSON = `{"failure":"` + failure + `"}`
	return nil
}

func (s *hccState) itemDecodes() error {
	bin, err := hccDecoder()
	if err != nil {
		return err
	}
	out, err := exec.Command(bin, s.configJSON).Output()
	if err != nil {
		return fmt.Errorf("hccdecode %s: %v", s.configJSON, err)
	}
	s.decode = hccDecodeResult{}
	return json.Unmarshal(out, &s.decode)
}

func (s *hccState) decodeFailsNamingAllowed() error {
	d := s.decode
	if d.Decoded {
		return errors.New("crashtest.Config with failure explode decoded")
	}
	if !d.ConfigError {
		return fmt.Errorf("decode error %q is not a *cordis.ConfigError", d.Error)
	}
	if len(d.Issues) != 1 || d.Issues[0].Path != "failure" {
		return fmt.Errorf("issues %+v, want one on failure", d.Issues)
	}
	if !slices.Equal(d.Failures, []string{"load", "panic", "fault"}) {
		return fmt.Errorf("allowed failures %v, want load, panic, fault", d.Failures)
	}
	if want := `failure "explode" is not one of ` + strings.Join(d.Failures, ", "); !strings.Contains(d.Issues[0].Message, want) {
		return fmt.Errorf("issue %q does not name the allowed values (%q)", d.Issues[0].Message, want)
	}
	return nil
}

func (s *hccState) bootRefusesNamingAllowed() error {
	if want := `failure "explode" is not one of load, panic, fault`; !strings.Contains(s.outs[0], want) {
		return fmt.Errorf("stderr lacks %q:\nstderr:\n%s\nstdout:\n%s", want, s.outs[0], s.stdouts[0])
	}
	return nil
}

func (s *hccState) noReport() error {
	got, err := s.reports()
	if err != nil {
		return err
	}
	if len(got) != 0 {
		return fmt.Errorf("a refused config wrote reports %v", got)
	}
	return nil
}

func InitializeScenario_independent_product_fixes_host_crash_component(ctx *godog.ScenarioContext) {
	s := &hccState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = hccState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.cleanup()
		return c, nil
	})

	ctx.Step(`^diag\.Go with a temp diag\.Path and a fake fatal stop$`, s.diagGoWithTempPath)
	ctx.Step(`^the goroutine panics with a "([^"]*)"$`, s.goroutinePanics)
	ctx.Step(`^one report file under reports holds the source and the goroutine stack$`, s.oneReportWithSourceAndStack)
	ctx.Step(`^the report names the panic value "([^"]*)"$`, s.reportNamesValue)
	ctx.Step(`^stderr names that report$`, s.stderrNamesReport)
	ctx.Step(`^the fake stop was called once$`, s.fakeStopOnce)

	ctx.Step(`^a testhook dsh and a temp home whose headless profile inserts diag\.crashtest with failure "([^"]*)"$`, s.testhookHome)
	ctx.Step(`^the testhook dsh runs headless on that home$`, s.runs)
	ctx.Step(`^the testhook dsh runs headless on that home (\d+) times$`, s.runsN)
	ctx.Step(`^it exits non-zero$`, s.exitsNonZero)
	ctx.Step(`^exactly one new report file was written$`, s.oneNewReport)
	ctx.Step(`^the new report is owner-only$`, s.newReportOwnerOnly)
	ctx.Step(`^stderr prints the new report's path$`, s.stderrPrintsNewReport)
	ctx.Step(`^the new report holds the source "([^"]*)" and the goroutine stacks$`, s.newReportHoldsSource)
	ctx.Step(`^every run exited non-zero$`, s.everyRunNonZero)
	ctx.Step(`^reports holds exactly diag\.MaxReports report files$`, s.holdsMaxReports)
	ctx.Step(`^the two oldest reports are gone$`, s.twoOldestGone)

	ctx.Step(`^cmd/dsh with no build tags$`, s.releaseCmdDsh)
	ctx.Step(`^go list -deps runs and catalog\.golden is read$`, s.goListAndGolden)
	ctx.Step(`^internal/host/diag/crashtest is not a dependency$`, s.crashtestNotDep)
	ctx.Step(`^catalog\.golden has no diag\.crashtest row$`, s.goldenNoRow)

	ctx.Step(`^crashtest\.Config with failure "([^"]*)"$`, s.crashConfig)
	ctx.Step(`^the item decodes it$`, s.itemDecodes)
	ctx.Step(`^decoding fails with a config error naming the allowed values$`, s.decodeFailsNamingAllowed)
	ctx.Step(`^boot refuses the entry on stderr naming the allowed values$`, s.bootRefusesNamingAllowed)
	ctx.Step(`^no report file was written$`, s.noReport)
}

func TestE2E_independent_product_fixes_host_crash_component(t *testing.T) {
	hccT = t
	t.Cleanup(func() {
		if hccBinDir != "" {
			_ = os.RemoveAll(hccBinDir)
		}
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_independent_product_fixes_host_crash_component,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"independent_product_fixes_host_crash_component.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}

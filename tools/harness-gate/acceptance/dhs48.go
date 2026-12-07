package acceptance

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// DH-S-48 is the release candidate acceptance (implementation-plan Stage 10.1;
// e2e-scenarios.md Phase 16, pre-test bootstrap). Before any scenario runs, each
// machine of the lane passes its preflight and installs the candidate of the 46.4
// release; a failed preflight records "fail (preflight: <service>)", never a skip.
// Safari and macOS have no machine until the macOS return stage: their rows are
// pre-filled NotRunMacOS and never probed (D-2, M4-C-3).
const S48Stage = "DH-S-48"

// ServiceFirefox is the pinned Firefox of E5 the browser scenarios run beside
// Chromium; FirefoxEnv names it, and "$DSH_FIREFOX" --version must print
// "Mozilla Firefox <version>".
const (
	ServiceFirefox Service = "firefox"
	FirefoxEnv             = "DSH_FIREFOX"
	firefoxBanner          = "Mozilla Firefox "
)

// The macOS-only rows of the DH-S-48 preflight table, pre-filled NotRunMacOS.
const (
	ServiceSafari Service = "safari"
	ServiceMacOS  Service = "macos-host"
)

// S48Preflight is one row of the DH-S-48 preflight table: the service, the lanes
// that probe it, and the machine it stands for. A MacOS row is never probed.
type S48Preflight struct {
	Service Service
	Lanes   []string
	Machine string
	MacOS   bool
}

// S48Preflights are the DH-S-48 preflights, in the order they run and are recorded.
var S48Preflights = []S48Preflight{
	{ServiceLinuxWSL, []string{laneWSL}, "WSL2 Ubuntu (E2)", false},
	{ServiceWindowsHost, []string{laneWindows}, "provided Windows host (E1)", false},
	{ServiceChromium, []string{laneWSL, laneWindows}, "Chrome for Testing pinned by " + BrowserEnv + " (E5)", false},
	{ServiceFirefox, []string{laneWSL, laneWindows}, "Firefox pinned by " + FirefoxEnv + " (E5)", false},
	{ServiceCleanVM, []string{laneWindows}, "clean Windows VM, no Go and no zone database, reached by " + CleanVMWinEnv + " (E7)", false},
	{ServiceSafari, nil, "Safari on macOS", true},
	{ServiceMacOS, nil, "clean macOS host", true},
}

// S48PreflightTable is the DH-S-48 preflight table the evidence record carries.
func S48PreflightTable() string {
	var b strings.Builder
	b.WriteString("service | lanes | machine | preflight\n")
	for _, p := range S48Preflights {
		lanes, pre := strings.Join(p.Lanes, ", "), "probed"
		if p.MacOS {
			lanes, pre = "-", NotRunMacOS
		}
		fmt.Fprintf(&b, "%s | %s | %s | %s\n", p.Service, lanes, p.Machine, pre)
	}
	return b.String()
}

// S48Result is what one row's preflight recorded on a lane.
type S48Result struct {
	Preflight S48Preflight
	Lane      string
	Err       error
}

// Result is the row's recorded result: "pass", NotRunMacOS for a macOS row,
// else "fail (preflight: <service>)".
func (r S48Result) Result() string {
	switch {
	case r.Preflight.MacOS:
		return NotRunMacOS
	case r.Err != nil:
		return "fail (preflight: " + string(r.Preflight.Service) + ")"
	}
	return "pass"
}

func (r S48Result) String() string {
	s := fmt.Sprintf("%s | %s | %s", r.Preflight.Service, r.Lane, r.Result())
	if r.Err != nil {
		s += ": " + r.Err.Error()
	}
	return s
}

// RunS48Preflights runs, in order, each preflight of lane through probe and
// returns every row of the table: the lane's rows probed, the macOS rows
// NotRunMacOS. Every row is checked even after one fails, so the record names all.
func RunS48Preflights(ctx context.Context, lane string, probe ServiceProbe) ([]S48Result, error) {
	if lane != laneWSL && lane != laneWindows {
		return nil, fmt.Errorf("lane %q: want %s or %s", lane, laneWSL, laneWindows)
	}
	var out []S48Result
	for _, p := range S48Preflights {
		r := S48Result{Preflight: p, Lane: lane}
		switch {
		case p.MacOS:
			r.Lane = "-"
		case !slices.Contains(p.Lanes, lane):
			continue
		case probe == nil:
			r.Err = fmt.Errorf("no %s preflight is configured, so it cannot be checked", p.Service)
		default:
			r.Err = probe(ctx, p.Service)
		}
		out = append(out, r)
	}
	return out, nil
}

// S48Probe is the DH-S-48 ServiceProbe: Firefox, the clean Windows VM and the
// release candidate are checked here; the hosts go to Base, as DH-S-32 checks
// them, and so does Chromium once BrowserEnv pins it.
type S48Probe struct{ S39Probe }

// Check is the preflight of service s.
func (p S48Probe) Check(ctx context.Context, s Service) error {
	switch s {
	case ServiceLibreOffice:
		return p.S39Probe.Check(ctx, s)
	case ServiceReleaseCandidate, ServiceReferenceRunner:
		_, err := p.describe(ctx, s)
		return err
	case ServiceFirefox:
		ctx, cancel := context.WithTimeout(ctx, s39ProbeTimeout)
		defer cancel()
		return p.firefox(ctx)
	case ServiceCleanVM:
		ctx, cancel := context.WithTimeout(ctx, s39ProbeTimeout)
		defer cancel()
		return p.cleanWindowsVM(ctx)
	case ServiceReleaseCandidate:
		ctx, cancel := context.WithTimeout(ctx, s39ProbeTimeout)
		defer cancel()
		return p.releaseCandidate(ctx)
	case ServiceChromium:
		if err := p.pinnedChromium(); err != nil {
			return err
		}
	}
	if p.Base == nil {
		return fmt.Errorf("no %s preflight is configured, so it cannot be checked", s)
	}
	return p.Base(ctx, s)
}

// pinnedChromium refuses a run with BrowserEnv unset: Base's Chromium preflight
// falls back to a Chrome on PATH, and DH-S-48 runs only the pinned Chrome for
// Testing.
func (p S48Probe) pinnedChromium() error {
	if strings.TrimSpace(p.Getenv(BrowserEnv)) == "" {
		return fmt.Errorf("%s is not set: DH-S-48 runs the pinned Chrome for Testing, never a Chrome found on PATH", BrowserEnv)
	}
	return nil
}

// firefox runs the pinned Firefox: FirefoxEnv must be set (a Firefox found on
// PATH is never substituted) and "--version" must print its banner.
func (p S48Probe) firefox(ctx context.Context) error {
	ff := strings.TrimSpace(p.Getenv(FirefoxEnv))
	if ff == "" {
		return fmt.Errorf("%s is not set: DH-S-48 runs the pinned Firefox, never one found on PATH", FirefoxEnv)
	}
	return p.program(ctx, ff, nil, "firefox --version", func(out string) bool { return strings.HasPrefix(out, firefoxBanner) }, "--version")
}

// cleanWindowsVM checks the clean Windows VM of impl.md DH-S-48 (the JOBS-6 and
// UTIL-3 "Windows no-tzdata" machine): reached over SSH by CleanVMWinEnv, it must
// be Windows with no go executable on its PATH (goOnVM) and no ZONEINFO set, so
// dsh can only use the zone data it embeds.
func (p S48Probe) cleanWindowsVM(ctx context.Context) error {
	alias := strings.TrimSpace(p.Getenv(CleanVMWinEnv))
	if alias == "" {
		return fmt.Errorf("%s is not set: E7 names the clean Windows VM's OpenSSH host alias", CleanVMWinEnv)
	}
	ssh, err := p.LookPath("ssh")
	if err != nil {
		return fmt.Errorf("ssh is not on PATH, so the clean VM %s cannot be reached", alias)
	}
	remote := func(command ...string) ([]byte, int, error) {
		return p.Run(ctx, ssh, append([]string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", alias}, command...)...)
	}
	if err := goOnVM(alias, true, remote); err != nil {
		return err
	}
	// cmd's "set NAME" exits 0 listing the variable, 1 when it is not defined.
	_, code, err := remote("cmd", "/c", "set", "ZONEINFO")
	switch {
	case err != nil:
		return fmt.Errorf("clean VM %s: %v", alias, err)
	case code == 0:
		return fmt.Errorf("clean VM %s has ZONEINFO set: it has a zone database, so it is not clean", alias)
	case code != 1:
		return fmt.Errorf("clean VM %s: `set ZONEINFO` exited %d, so whether a zone database is set is unknown", alias, code)
	}
	return nil
}

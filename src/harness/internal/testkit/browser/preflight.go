package browser

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	cdpbrowser "github.com/chromedp/cdproto/browser"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/chromedp"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// EnvBrowser names the browser binary: on the lane machines, the pinned Chrome for
// Testing; on the hosted runners, the preinstalled Chrome (architecture.md, provided
// service `service:chromium`).
const EnvBrowser = "DSH_BROWSER"

// MinMajor is the lowest Chromium major version the preflight accepts: the pinned
// major of the Chrome for Testing the lanes use with chromedp v0.24.0
// (DH-ADR-PLAYWRIGHT-1). The operator pinned 150 (open question
// chrome-min-major); raise it only with a new pin.
const MinMajor = 150

// StartTimeout bounds the headless start of the preflight.
const StartTimeout = 10 * time.Second

// versionTimeout bounds the `--version` run of the preflight.
const versionTimeout = 5 * time.Second

// versionHeadStart is how long the headless start waits for the version, so that a
// browser below the floor is not started. A loaded machine can take seconds to run
// `--version`; the start then goes ahead beside the read and keeps the rest of the
// start timeout.
const versionHeadStart = time.Second

// The preflight's failure codes (M3-C-15).
const (
	// ReasonUnavailable: no browser binary, or it cannot run.
	ReasonUnavailable herr.Reason = "browser/unavailable"
	// ReasonTooOld: the browser's major version is below MinMajor.
	ReasonTooOld herr.Reason = "browser/too-old"
	// ReasonStartTimeout: the browser did not answer the DevTools pipe in time.
	ReasonStartTimeout herr.Reason = "browser/start-timeout"
)

// Info is what a passed preflight found.
type Info struct {
	// Path is the browser binary.
	Path string
	// Source says where Path came from: EnvBrowser or "runner".
	Source string
	// Version is the browser's version, such as "158.0.8127.37".
	Version string
	// Major is the first part of Version.
	Major int
	// Product is the browser's own name and version over the DevTools protocol,
	// such as "Chrome/158.0.8127.37".
	Product string
}

// Probe is the preflight with its seams; the zero Probe is the real one.
type Probe struct {
	// Getenv reads EnvBrowser; nil is os.Getenv.
	Getenv func(string) string
	// Lookup finds the runner's preinstalled Chrome when EnvBrowser is unset;
	// nil is RunnerChrome.
	Lookup func() (string, error)
	// MinMajor is the version floor; zero is MinMajor.
	MinMajor int
	// StartTimeout bounds the headless start; zero is StartTimeout.
	StartTimeout time.Duration

	// run runs the version reads; nil is subprocess.Run.
	run runFunc
}

// Preflight is Probe{}.Preflight.
func Preflight(ctx context.Context) (Info, error) { return Probe{}.Preflight(ctx) }

// Require is Probe{}.Require.
func Require(t testing.TB) Info {
	t.Helper()
	return Probe{}.Require(t)
}

// Require runs the preflight and fails t with its error: a missing, too old or
// hanging browser fails the run and never skips it (M3-C-15).
func (p Probe) Require(t testing.TB) Info {
	t.Helper()
	info, err := p.Preflight(context.Background())
	if err != nil {
		t.Fatal("browser.Require: " + err.Error())
	}
	return info
}

// Preflight resolves the browser binary from EnvBrowser, else the runner's
// preinstalled Chrome; checks its major version is at least the floor; and starts
// it headless over the DevTools pipe on a throwaway profile within the start
// timeout. Its error carries ReasonUnavailable, ReasonTooOld or ReasonStartTimeout.
// The start timeout counts from the call: the version read and the headless start
// share one deadline, so a failed start returns soon after it (M3-C-15). A start
// that failed while the version could not be read says so, and why.
func (p Probe) Preflight(ctx context.Context) (Info, error) {
	timeout := cmp.Or(p.StartTimeout, StartTimeout)
	deadline := time.Now().Add(timeout)
	info, err := p.resolve()
	if err != nil {
		return Info{}, err
	}
	run := p.run
	if run == nil {
		run = subprocess.Run
	}
	floor := cmp.Or(p.MinMajor, MinMajor)
	read, stop := versionBeside(ctx, info.Path, deadline, run)
	defer stop()
	head := time.NewTimer(versionHeadStart)
	defer head.Stop()
	select {
	case <-read.first:
	case <-read.done:
	case <-head.C:
	}
	if v := read.known(); v != "" {
		if info, err = info.atFloor(v, floor); err != nil {
			return info, err
		}
	}

	type headless struct {
		product string
		err     error
	}
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	started := make(chan headless, 1)
	go func() {
		product, err := startHeadless(sctx, info.Path, deadline, timeout)
		started <- headless{product, err}
	}()
	var h headless
	select {
	case h = <-started:
	case <-read.done:
		if v := read.known(); v != "" {
			if old, err := info.atFloor(v, floor); err != nil {
				cancel()
				<-started
				return old, err
			}
		}
		h = <-started
	}
	if h.err != nil {
		<-read.done
		v := read.known()
		if v == "" {
			return info, fmt.Errorf("%w (its version was not read: %v)", h.err, read.err)
		}
		if info, err = info.atFloor(v, floor); err != nil {
			return info, err
		}
		return info, h.err
	}
	info.Product = h.product
	v := read.known()
	if v == "" {
		if _, v, _ = strings.Cut(h.product, "/"); v == "" {
			return info, herr.Newf(ReasonUnavailable, "%s: product %q names no version", info.Path, h.product)
		}
	}
	return info.atFloor(v, floor)
}

// atFloor is i with the version v, and an error when v has no major version or one
// below floor.
func (i Info) atFloor(v string, floor int) (Info, error) {
	i.Version = v
	var err error
	if i.Major, err = majorOf(v); err != nil {
		return i, herr.Newf(ReasonUnavailable, "%s: %v", i.Path, err)
	}
	if i.Major < floor {
		return i, herr.Newf(ReasonTooOld, "%s is version %s; the floor is major %d", i.Path, v, floor)
	}
	return i, nil
}

// resolve finds the binary: EnvBrowser when set (a path, or a name on PATH),
// else Lookup.
func (p Probe) resolve() (Info, error) {
	getenv := p.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	if v := getenv(EnvBrowser); v != "" {
		path, err := findProgram(v)
		if err != nil {
			return Info{}, herr.Newf(ReasonUnavailable, "%s=%q: %v", EnvBrowser, v, err)
		}
		return Info{Path: path, Source: EnvBrowser}, nil
	}
	lookup := p.Lookup
	if lookup == nil {
		lookup = RunnerChrome
	}
	path, err := lookup()
	if err != nil || path == "" {
		if err == nil {
			err = errors.New("no binary")
		}
		return Info{}, herr.Newf(ReasonUnavailable, "%s is unset and the runner has no Chrome: %v", EnvBrowser, err)
	}
	return Info{Path: path, Source: "runner"}, nil
}

// findProgram resolves v, a path or a program name on PATH, to a file.
func findProgram(v string) (string, error) {
	if !strings.ContainsAny(v, `/\`) {
		return subprocess.Lookup(v, subprocess.Env(os.Environ()))
	}
	abs, err := filepath.Abs(v)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if st.IsDir() {
		return "", fmt.Errorf("%s is a directory", abs)
	}
	return abs, nil
}

// runnerNames are the names the hosted runners' Chrome goes by on PATH.
var runnerNames = []string{"google-chrome-stable", "google-chrome", "chromium", "chromium-browser", "chrome"}

// runnerPaths are the fixed places of an installed Chrome off PATH, per system.
func runnerPaths() []string {
	switch runtime.GOOS {
	case "windows":
		var out []string
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if d := os.Getenv(env); d != "" {
				out = append(out, filepath.Join(d, "Google", "Chrome", "Application", "chrome.exe"))
			}
		}
		return out
	case "darwin":
		return []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	default:
		return []string{"/usr/bin/google-chrome", "/opt/google/chrome/chrome"}
	}
}

// RunnerChrome finds the hosted runner's preinstalled Chrome: a runnerNames entry
// on PATH, else an installed Chrome at its fixed place.
func RunnerChrome() (string, error) {
	env := subprocess.Env(os.Environ())
	for _, n := range runnerNames {
		if p, err := subprocess.Lookup(n, env); err == nil {
			return p, nil
		}
	}
	for _, p := range runnerPaths() {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf("none of %s on PATH or at %s", strings.Join(runnerNames, ", "), strings.Join(runnerPaths(), ", "))
}

// versionPattern finds a dotted version in `--version` output or a file name.
var versionPattern = regexp.MustCompile(`\b(\d+)(?:\.\d+){1,3}\b`)

// siblingVersion matches the version directory (an installed Chrome) or the
// version manifest (Chrome for Testing) beside chrome.exe.
var siblingVersion = regexp.MustCompile(`^(\d+\.\d+\.\d+\.\d+)(?:\.manifest)?$`)

// runFunc is the signature of subprocess.Run.
type runFunc func(context.Context, subprocess.Spec, subprocess.RunOptions) (subprocess.Result, error)

// readVersion reads the browser's version without starting it, or "" when it
// cannot: on Windows from the version beside the binary (chrome.exe prints no
// `--version`), else from `<path> --version`, bounded by the lesser of
// versionTimeout and the time left before deadline. run is subprocess.Run; a test
// passes a simulated one to see the bound the child gets without racing it.
func readVersion(ctx context.Context, path string, deadline time.Time, run runFunc) string {
	if runtime.GOOS == "windows" {
		if v := besideVersion(filepath.Dir(path)); v != "" {
			return v
		}
	}
	// A zero Timeout would leave the child unbounded, so no time left runs none.
	timeout := min(versionTimeout, time.Until(deadline))
	if timeout <= 0 {
		return ""
	}
	res, err := run(ctx, subprocess.Spec{
		Argv:   []string{path, "--version"},
		Env:    subprocess.Env(os.Environ()),
		Launch: sandbox.Trusted("testkit/browser: the version of the test browser, a provided service"),
	}, subprocess.RunOptions{Timeout: timeout, MaxOutput: 4 << 10})
	if err != nil || res.ExitCode != 0 {
		return ""
	}
	return versionPattern.FindString(string(res.Stdout.Bytes))
}

// versionRead is the read of a browser's version beside its headless start.
type versionRead struct {
	first chan struct{} // closed when the first read has ended without a version
	done  chan struct{} // closed when the last read has ended
	// version and err are set before done is closed: the version, or "" and why no
	// read gave one.
	version string
	err     error
}

// known is the version once the read is done, or "".
func (r *versionRead) known() string {
	select {
	case <-r.done:
		return r.version
	default:
		return ""
	}
}

// versionBeside reads path's version beside its headless start, and once more when
// the first read says nothing: on a loaded machine a read can run out of its time,
// and a browser that then fails to start is still told too old. stop ends the read,
// starts no other and waits for it.
func versionBeside(ctx context.Context, path string, deadline time.Time, run runFunc) (read *versionRead, stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	read = &versionRead{first: make(chan struct{}), done: make(chan struct{})}
	var errs []error
	noted := func(ctx context.Context, spec subprocess.Spec, opts subprocess.RunOptions) (subprocess.Result, error) {
		res, err := run(ctx, spec, opts)
		switch {
		case err != nil:
			errs = append(errs, err)
		case res.ExitCode != 0:
			errs = append(errs, fmt.Errorf("--version exited %d", res.ExitCode))
		default:
			errs = append(errs, fmt.Errorf("--version printed %q", res.Stdout.Bytes))
		}
		return res, err
	}
	go func() {
		defer close(read.done)
		read.version = readVersion(ctx, path, deadline, noted)
		if read.version == "" && ctx.Err() == nil {
			close(read.first)
			read.version = readVersion(ctx, path, deadline, noted)
		}
		if read.version == "" {
			read.err = cmp.Or(errors.Join(errs...), errors.New("no time was left"))
		}
	}()
	return read, func() { cancel(); <-read.done }
}

// besideVersion is the highest version named by an entry of dir, or "".
func besideVersion(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var found []string
	for _, e := range entries {
		if m := siblingVersion.FindStringSubmatch(e.Name()); m != nil {
			found = append(found, m[1])
		}
	}
	if len(found) == 0 {
		return ""
	}
	return slices.MaxFunc(found, compareVersions)
}

// compareVersions orders dotted versions part by part, numerically.
func compareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(pa), len(pb)) {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x - y
		}
	}
	return len(pa) - len(pb)
}

// majorOf is the first part of a dotted version.
func majorOf(v string) (int, error) {
	m := versionPattern.FindStringSubmatch(v)
	if m == nil {
		return 0, fmt.Errorf("no version in %q", v)
	}
	return strconv.Atoi(m[1])
}

// startHeadless starts path headless over the DevTools pipe on a throwaway
// profile, asks it for its product before deadline, and closes it; timeout is
// the start timeout deadline was made from, named in a start-timeout error.
func startHeadless(ctx context.Context, path string, deadline time.Time, timeout time.Duration) (string, error) {
	profile, err := os.MkdirTemp("", "dsh-preflight-")
	if err != nil {
		return "", herr.Wrap(ReasonUnavailable, err, "the preflight profile")
	}
	defer os.RemoveAll(profile)
	parent := ctx
	ctx, cancel := context.WithDeadline(parent, deadline)
	defer cancel()
	actx, acancel := chromedp.NewExecAllocator(ctx, allocatorOptions(path, profile)...)
	defer acancel()
	bctx, bcancel := chromedp.NewContext(actx)
	defer bcancel()
	v, err := chromedp.CallBrowser(bctx, cdpbrowser.GetVersion, cdp.Empty{})
	if err != nil {
		// The caller's cancellation or deadline is not a slow start.
		if perr := parent.Err(); perr != nil {
			return "", herr.Wrap(ReasonUnavailable, perr, fmt.Sprintf("the headless start of %s was cancelled by the caller", path))
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", herr.Wrap(ReasonStartTimeout, err, fmt.Sprintf("%s did not start headless within %s", path, timeout))
		}
		return "", herr.Wrap(ReasonUnavailable, err, fmt.Sprintf("%s did not start headless", path))
	}
	_ = chromedp.Cancel(bctx)
	return v.Product, nil
}

// allocatorOptions are chromedp's defaults (headless, the DevTools pipe) with
// the binary and a fresh profile. With DSH_BROWSER_LOOPBACK_ONLY set, the
// browser's proxy is a closed loopback port: Chromium never proxies loopback,
// so the page still reaches the host, but the browser's own calls home (which
// --disable-background-networking does not stop) cannot leave the machine; a
// page request off loopback still reaches the request log, failed.
func allocatorOptions(path, profile string, flags ...Flag) []chromedp.ExecAllocatorOption {
	opts := append(slices.Clone(chromedp.DefaultExecAllocatorOptions[:]),
		chromedp.ExecPath(path),
		chromedp.UserDataDir(profile),
	)
	for _, f := range flags {
		opts = append(opts, chromedp.Flag(f.Name, f.Value))
	}
	if os.Getenv("DSH_BROWSER_LOOPBACK_ONLY") != "" {
		opts = append(opts, chromedp.ProxyServer("http://127.0.0.1:9"))
	}
	return opts
}

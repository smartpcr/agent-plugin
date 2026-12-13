//go:build e2e

package e2e

// The live web boot scenarios of Stage 1.3: bootLive of
// internal/testkit/archcheck (an internal _test.go helper this package cannot
// import) reimplemented step by step on the suite's process.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/diag"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/archcheck/fixtureroutes"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// The live boot's bounds, as archcheck's live_test.go sets them.
const (
	m5arReadyBound = 120 * time.Second
	m5arStopBound  = 60 * time.Second
)

// m5arProbeName is the item that keeps the route table and the listener.
const m5arProbeName = "host.archcheck.probe"

// m5arBootEnv are the variables the live boot sets and restores.
var m5arBootEnv = []string{"XDG_RUNTIME_DIR", "TMPDIR", "TMP", "TEMP"}

type m5arSavedEnv struct {
	value string
	set   bool
}

type m5arLiveState struct {
	rt, tmp, homeParent string
	saved               map[string]m5arSavedEnv
	xdgBefore           m5arSavedEnv

	app    *launch.Control
	done   chan int
	stderr *testkit.Buffer
	steps  *m5arBootSteps

	state    *boot.State
	routes   *web.Routes
	listener listen.Listener
	readyIn  time.Duration

	booted, stopped bool
	status          int
	stopIn          time.Duration

	// The fixture scenario's records, archcheck files and result.
	fixture                []m5arRoute
	exit                   int
	stdout, stderrArchheck string
}

// m5arShortTB hands temphome.Dir a short directory of the suite's T.
type m5arShortTB struct {
	testing.TB
	dir string
}

func (s m5arShortTB) TempDir() string { return s.dir }

// m5arBootSteps are boot's real steps; the process-wide crash output is left
// alone and the state is kept from Tree.
type m5arBootSteps struct {
	boot.Real
	state *boot.State
}

func (st *m5arBootSteps) Guards(_ context.Context, s *boot.State) error {
	s.Ring = diag.NewRing(diag.RingSize)
	return nil
}

func (st *m5arBootSteps) Tree(ctx context.Context, s *boot.State) error {
	st.state = s
	return st.Real.Tree(ctx, s)
}

type m5arNoUserManager struct{}

func (m5arNoUserManager) DelegateScope(context.Context, string, int) error {
	return errors.New("e2e: the live boot asks no user service manager for a scope")
}

func m5arInsertLayer(names ...string) string {
	var b strings.Builder
	b.WriteString("- insert:\n")
	for _, n := range names {
		fmt.Fprintf(&b, "    - id: %s\n      name: %s\n", strings.ReplaceAll(n, ".", "-"), n)
	}
	return b.String()
}

// boot starts the real catalogue plus extra as `dsh web --bind 127.0.0.1
// --port 0 --no-open` on a temphome home under short directories, with
// overlays and the probe's layer, and returns once the app is ready.
func (l *m5arLiveState) boot(extra []catalog.Item, overlays []string) error {
	if l.booted {
		return errors.New("a live boot is already running in this scenario")
	}
	l.booted = true
	var err error
	for _, d := range []*string{&l.rt, &l.tmp, &l.homeParent} {
		if *d, err = os.MkdirTemp("", "th"); err != nil {
			return err
		}
	}
	home := temphome.Dir(m5arShortTB{m5arOuterT, l.homeParent})
	l.saved = map[string]m5arSavedEnv{}
	for _, k := range m5arBootEnv {
		v, ok := os.LookupEnv(k)
		l.saved[k] = m5arSavedEnv{v, ok}
	}
	l.xdgBefore = l.saved["XDG_RUNTIME_DIR"]
	if err := os.Setenv("XDG_RUNTIME_DIR", l.rt); err != nil {
		return err
	}
	for _, k := range []string{"TMPDIR", "TMP", "TEMP"} {
		if err := os.Setenv(k, l.tmp); err != nil {
			return err
		}
	}

	var routes *web.Routes
	var ln listen.Listener
	probe := catalog.Item{Name: m5arProbeName, Component: cordis.Define(m5arProbeName, func(ctx *cordis.Context, _ cordis.None) error {
		r, err := web.Key.Get(ctx)
		if err != nil {
			return err
		}
		n, err := listen.Key.Get(ctx)
		if err != nil {
			return err
		}
		routes, ln = r, n
		return nil
	}, cordis.WithInject(web.Key.Name(), listen.Key.Name()))}
	cat, err := catalog.Build(append(builtin.Sets(), append([]catalog.Item{probe}, extra...))...)
	if err != nil {
		return fmt.Errorf("catalogue: %w", err)
	}
	probeLayer := filepath.Join(l.homeParent, "probe.yml")
	if err := os.WriteFile(probeLayer, []byte(m5arInsertLayer(m5arProbeName)), 0o600); err != nil {
		return err
	}
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		return err
	}
	l.app, l.stderr, l.steps = launch.NewApp(), &testkit.Buffer{}, &m5arBootSteps{}
	opts := boot.Options{
		Request: launch.Request{Args: []string{"dsh", "web"}, Cwd: home, Home: home, Profile: def.Name,
			Words:    []string{"--bind", "127.0.0.1", "--port", "0", "--no-open"},
			Overlays: append(slices.Clone(overlays), probeLayer),
			Environ:  os.Environ()},
		Profile:     def,
		Catalog:     cat,
		App:         l.app,
		Stderr:      l.stderr,
		Steps:       l.steps,
		UserManager: m5arNoUserManager{},
		SystemProxy: egress.NoSystemProxy,
	}
	l.done = make(chan int, 1)
	start := time.Now()
	go func() { l.done <- boot.Run(context.Background(), opts) }()
	select {
	case <-l.app.Ready():
		l.readyIn = time.Since(start)
	case status := <-l.done:
		l.stopped, l.status = true, status
		return fmt.Errorf("the launch ended before ready with status %d: %s", status, l.stderr.String())
	case <-time.After(m5arReadyBound):
		return fmt.Errorf("not ready within %s: %s", m5arReadyBound, l.stderr.String())
	}
	l.state, l.routes, l.listener = l.steps.state, routes, ln
	if l.routes == nil || l.listener == nil || l.state == nil {
		return fmt.Errorf("ready, but the probe kept no route table or listener: %s", l.stderr.String())
	}
	fmt.Printf("    | web ready in %.3fs on %s\n", l.readyIn.Seconds(), l.listener.Origin())
	return nil
}

// stop stops the tree once and requires boot.Run to return output.OK within
// the stop bound.
func (l *m5arLiveState) stop() error {
	if !l.booted || l.stopped {
		return nil
	}
	l.stopped = true
	start := time.Now()
	l.app.Stop(launch.Completed, output.OK)
	select {
	case l.status = <-l.done:
		l.stopIn = time.Since(start)
	case <-time.After(m5arStopBound):
		l.status, l.stopIn = -1, time.Since(start)
		return fmt.Errorf("boot.Run did not return within %s of the stop: %s", m5arStopBound, l.stderr.String())
	}
	if l.status != output.OK {
		return fmt.Errorf("boot.Run returned %d after the stop (want %d): %s", l.status, output.OK, l.stderr.String())
	}
	return nil
}

func (l *m5arLiveState) restoreEnv() error {
	var errs []error
	for k, v := range l.saved {
		if v.set {
			errs = append(errs, os.Setenv(k, v.value))
		} else {
			errs = append(errs, os.Unsetenv(k))
		}
	}
	l.saved = nil
	return errors.Join(errs...)
}

// cleanup stops the tree, restores the environment and removes the short
// directories (retrying on a ticker while Windows releases the stopped tree's
// handles).
func (l *m5arLiveState) cleanup() error {
	errs := []error{l.stop(), l.restoreEnv()}
	retry := time.NewTicker(50 * time.Millisecond)
	defer retry.Stop()
	for _, d := range []string{l.rt, l.tmp, l.homeParent} {
		if d == "" {
			continue
		}
		var err error
		for range 40 {
			if err = os.RemoveAll(d); err == nil {
				break
			}
			<-retry.C
		}
		errs = append(errs, err)
	}
	l.rt, l.tmp, l.homeParent = "", "", ""
	return errors.Join(errs...)
}

// m5arCollect records every listed route under the catalogue name of the
// loader entry whose fiber registered it, as archcheck's collect does.
func m5arCollect(state *boot.State, routes *web.Routes) ([]m5arRoute, error) {
	var out []m5arRoute
	for _, info := range routes.List() {
		if info.Owner == nil {
			return nil, fmt.Errorf("route %s %s %s has no owner", info.Name, info.Method, info.Pattern)
		}
		if state.Service == nil || state.Service.EntryOf(info.Owner) == nil {
			return nil, fmt.Errorf("route %s %s %s: its owner has no loader entry", info.Name, info.Method, info.Pattern)
		}
		_, owner := inventory.Owner(state.Service, info.Owner)
		if owner == "" {
			return nil, fmt.Errorf("route %s %s %s: its owner's loader entry has no name", info.Name, info.Method, info.Pattern)
		}
		out = append(out, m5arRoute{Component: owner, Method: info.Method, Pattern: info.Pattern, Name: info.Name})
	}
	return out, nil
}

func m5arEntryNames(tree []loader.EntryOptions) []string {
	var out []string
	m5arWalk(tree, "", func(_ string, e loader.EntryOptions) {
		if e.Name != "" && !slices.Contains(out, e.Name) {
			out = append(out, e.Name)
		}
	})
	slices.Sort(out)
	return out
}

// ---- Scenario: Run-time routes keep helper-built and variable patterns ----

func (s *m5arState) liveBootWithFixture(name string) error {
	if name != fixtureroutes.Name {
		return fmt.Errorf("the fixture item is %s, not %s", fixtureroutes.Name, name)
	}
	layer := filepath.Join(m5arOuterT.TempDir(), "fixture.yml")
	if err := os.WriteFile(layer, []byte(m5arInsertLayer(name)), 0o600); err != nil {
		return err
	}
	return s.live.boot([]catalog.Item{fixtureroutes.Item}, []string{layer})
}

func (s *m5arState) routesCollectedAndMerged(name, pkg string) error {
	routes, err := m5arCollect(s.live.state, s.live.routes)
	if err != nil {
		return err
	}
	components := map[string]string{name: m5arPkg(pkg)}
	for _, r := range routes {
		if r.Component == name {
			s.live.fixture = append(s.live.fixture, r)
		} else if _, ok := components[r.Component]; !ok {
			components[r.Component] = archtest.HarnessModule + "/internal/host/" + r.Component
		}
	}
	dir := m5arOuterT.TempDir()
	write := func(file string, v any) (string, error) {
		data, err := json.Marshal(v)
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, file), os.WriteFile(filepath.Join(dir, file), data, 0o600)
	}
	sf, err := write("surface.json", map[string]any{"Components": components, "Registrars": []any{}})
	if err != nil {
		return err
	}
	rf, err := write("routes.json", []m5arRecord{{Profile: "web", HostWeb: true, Routes: routes, Components: m5arEntryNames(s.live.state.Composed)}})
	if err != nil {
		return err
	}
	graph, err := m5arArchcheckData("graph-linked.json")
	if err != nil {
		return err
	}
	bin, err := m5arArchcheck("")
	if err != nil {
		return err
	}
	s.live.stdout, s.live.stderrArchheck, s.live.exit, err = m5arRun(dir, bin, "-surface="+sf, "-routes="+rf, "-graph="+graph)
	return err
}

func (s *m5arState) fixtureRoutesListed(name string) error {
	var want []m5arRoute
	for _, r := range fixtureroutes.Routes() {
		want = append(want, m5arRoute{Component: name, Method: r.Method, Pattern: r.Pattern, Name: r.Name})
	}
	got := slices.Clone(s.live.fixture)
	byPattern := func(a, b m5arRoute) int { return strings.Compare(a.Pattern, b.Pattern) }
	slices.SortFunc(got, byPattern)
	slices.SortFunc(want, byPattern)
	if len(want) != 1+len(fixtureroutes.Loop) || !slices.Equal(got, want) {
		return fmt.Errorf("fixture routes = %+v, want %+v", got, want)
	}
	return nil
}

func (s *m5arState) fixtureRoutesGetPackage(pkg string) error {
	if len(s.live.fixture) == 0 {
		return errors.New("no fixture route was collected")
	}
	for _, r := range s.live.fixture {
		want := fmt.Sprintf("%s registers %s %s:", m5arPkg(pkg), r.Method, r.Pattern)
		if !strings.Contains(s.live.stdout, want) {
			return fmt.Errorf("archcheck's merged surface gives %s %s no package %s:\n%s%s", r.Method, r.Pattern, pkg, s.live.stdout, s.live.stderrArchheck)
		}
	}
	return nil
}

func (s *m5arState) rule5ReportsFixtureRoutes() error {
	rule, err := m5arSurfaceRule("M5 rule 5:")
	if err != nil {
		return err
	}
	var lines []string
	for _, l := range strings.Split(strings.TrimSpace(s.live.stdout), "\n") {
		if strings.HasPrefix(l, "M5 rule ") {
			lines = append(lines, l)
		}
	}
	var want []string
	for _, r := range s.live.fixture {
		want = append(want, fmt.Sprintf("%s: %s registers %s %s: x/forge registers no write route", rule.Name, archtest.ForgePackage, r.Method, r.Pattern))
	}
	slices.Sort(lines)
	slices.Sort(want)
	if s.live.exit != 1 || !slices.Equal(lines, want) {
		return fmt.Errorf("archcheck exit %d with violations\n%s\nwant exit 1 with exactly\n%s\nstderr: %s", s.live.exit, strings.Join(lines, "\n"), strings.Join(want, "\n"), s.live.stderrArchheck)
	}
	return nil
}

// ---- Scenario: Live web boot is bounded ----

func (s *m5arState) liveBootNoExtra() error { return s.live.boot(nil, nil) }

func (s *m5arState) readyWithin(secs int) error {
	if s.live.state == nil || s.live.readyIn > time.Duration(secs)*time.Second {
		return fmt.Errorf("ready in %s, want within %ds", s.live.readyIn, secs)
	}
	return nil
}

func (s *m5arState) routesListNonEmpty() error {
	if n := len(s.live.routes.List()); n == 0 {
		return errors.New("(*web.Routes).List() is empty")
	}
	return nil
}

func (s *m5arState) listenerIsLocal() error {
	if m := s.live.listener.Mode(); m != listen.Local {
		return fmt.Errorf("listener mode = %v, want listen.Local", m)
	}
	return nil
}

// bootStoppedAndCleanedUp stops the tree and restores the environment; the
// short directories stay until the scenario ends so later steps can look in.
func (s *m5arState) bootStoppedAndCleanedUp() error {
	return errors.Join(s.live.stop(), s.live.restoreEnv())
}

func (s *m5arState) bootRunReturnedOK(secs int) error {
	if !s.live.stopped || s.live.status != output.OK || s.live.stopIn > time.Duration(secs)*time.Second {
		return fmt.Errorf("boot.Run returned %d %s after the stop, want %d within %ds", s.live.status, s.live.stopIn, output.OK, secs)
	}
	return nil
}

// ---- Scenario: Live web boot keeps its sockets in test directories ----

func (s *m5arState) liveBootNoExtraEnv(rt, tmp string) error {
	if err := s.live.boot(nil, nil); err != nil {
		return err
	}
	if got := os.Getenv("XDG_RUNTIME_DIR"); got != s.live.rt {
		return fmt.Errorf("XDG_RUNTIME_DIR = %q, want the %q directory %s", got, rt, s.live.rt)
	}
	for _, k := range []string{"TMPDIR", "TMP", "TEMP"} {
		if got := os.Getenv(k); got != s.live.tmp {
			return fmt.Errorf("%s = %q, want the %q directory %s", k, got, tmp, s.live.tmp)
		}
	}
	return nil
}

func (s *m5arState) m5arDshDirs() ([]string, error) {
	if s.live.rt == "" {
		return nil, errors.New("no runtime directory")
	}
	return filepath.Glob(filepath.Join(s.live.rt, "dsh-*"))
}

func (s *m5arState) rtHoldsOneDirWith(_, _, sock string) error {
	dirs, err := s.m5arDshDirs()
	if err != nil {
		return err
	}
	if len(dirs) != 1 {
		return fmt.Errorf("%s holds %d dsh-* directories, want 1: %v", s.live.rt, len(dirs), dirs)
	}
	if fi, err := os.Stat(filepath.Join(dirs[0], sock)); err != nil || fi.IsDir() {
		return fmt.Errorf("tools.endpoint socket %s: %v", filepath.Join(dirs[0], sock), err)
	}
	return nil
}

func (s *m5arState) dirModeIs0700() error {
	dirs, err := s.m5arDshDirs()
	if err != nil || len(dirs) != 1 {
		return fmt.Errorf("dsh-* directories %v: %v", dirs, err)
	}
	fi, err := os.Stat(dirs[0])
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		// Native Windows honours only the owner-write bit of os.Chmod.
		if fi.Mode().Perm()&0o200 == 0 {
			return fmt.Errorf("%s has mode %v, want owner-write", dirs[0], fi.Mode().Perm())
		}
		fmt.Printf("    | windows: exact mode check confined to POSIX and WSL lanes; %s is %v\n", filepath.Base(dirs[0]), fi.Mode().Perm())
		return nil
	}
	if fi.Mode().Perm() != 0o700 {
		return fmt.Errorf("%s has mode %v, want 0700", dirs[0], fi.Mode().Perm())
	}
	return nil
}

func (s *m5arState) runDirHoldsControlSocket(dir string) error {
	socks, err := filepath.Glob(filepath.Join(s.live.state.Data.Home, dir, "*.sock"))
	if err != nil || len(socks) != 1 {
		return fmt.Errorf("the home's %s directory holds %v (%v), want one host.launch control socket", dir, socks, err)
	}
	return nil
}

func (s *m5arState) boundAddressLoopback() error {
	u, err := url.Parse(s.live.listener.Origin())
	if err != nil {
		return fmt.Errorf("origin %q: %w", s.live.listener.Origin(), err)
	}
	ap, err := netip.ParseAddrPort(u.Host)
	if err != nil || ap.Addr() != netip.MustParseAddr("127.0.0.1") || ap.Port() == 0 {
		return fmt.Errorf("bound address %q (%v), want 127.0.0.1 with a non-zero port", u.Host, err)
	}
	return nil
}

func (s *m5arState) rtHoldsNoDir(_, _ string) error {
	dirs, err := s.m5arDshDirs()
	if err != nil {
		return err
	}
	if _, err := os.Stat(s.live.rt); err != nil {
		return fmt.Errorf("the runtime directory itself is gone, so the check would prove nothing: %w", err)
	}
	if len(dirs) != 0 {
		return fmt.Errorf("after cleanup %s still holds %v", s.live.rt, dirs)
	}
	return nil
}

func (s *m5arState) xdgRestored() error {
	after, has := os.LookupEnv("XDG_RUNTIME_DIR")
	if after != s.live.xdgBefore.value || has != s.live.xdgBefore.set {
		return fmt.Errorf("XDG_RUNTIME_DIR after the boot = %q (set %v), want %q (set %v)", after, has, s.live.xdgBefore.value, s.live.xdgBefore.set)
	}
	return nil
}

func m5arLiveSteps(ctx *godog.ScenarioContext, s *m5arState) {
	ctx.Step(`^a live web boot with the probe and the test-only item "([^"]*)" inserted by an overlay layer file$`, s.liveBootWithFixture)
	ctx.Step(`^the routes are collected and merged by the built archcheck with a surface whose Components map "([^"]*)" to "([^"]*)"$`, s.routesCollectedAndMerged)
	ctx.Step(`^every fixture route is listed with its exact method and pattern under component "([^"]*)"$`, s.fixtureRoutesListed)
	ctx.Step(`^every fixture route gets the package "([^"]*)"$`, s.fixtureRoutesGetPackage)
	ctx.Step(`^rule 5 reports every fixture route as a write route$`, s.rule5ReportsFixtureRoutes)

	ctx.Step(`^a live web boot with no extra item on a temporary home$`, s.liveBootNoExtra)
	ctx.Step(`^App\.Ready\(\) closed within (\d+) s$`, s.readyWithin)
	ctx.Step(`^\(\*web\.Routes\)\.List\(\) is non-empty$`, s.routesListNonEmpty)
	ctx.Step(`^the listener under listen\.Key reports Mode\(\) == listen\.Local$`, s.listenerIsLocal)
	ctx.Step(`^the boot is stopped and cleaned up$`, s.bootStoppedAndCleanedUp)
	ctx.Step(`^boot\.Run returned output\.OK within (\d+) s$`, s.bootRunReturnedOK)

	ctx.Step(`^a live web boot with no extra item, XDG_RUNTIME_DIR set to "([^"]*)" and TMPDIR, TMP and TEMP set to "([^"]*)"$`, s.liveBootNoExtraEnv)
	ctx.Step(`^"([^"]*)" holds exactly one "([^"]*)" directory containing "([^"]*)"$`, s.rtHoldsOneDirWith)
	ctx.Step(`^that directory's permission bits are exactly 0700 on POSIX and WSL lanes$`, s.dirModeIs0700)
	ctx.Step(`^the home's "([^"]*)" directory holds host\.launch's control socket$`, s.runDirHoldsControlSocket)
	ctx.Step(`^the bound address parsed from the listener is 127\.0\.0\.1 with a non-zero port$`, s.boundAddressLoopback)
	ctx.Step(`^"([^"]*)" holds no "([^"]*)" directory$`, s.rtHoldsNoDir)
	ctx.Step(`^XDG_RUNTIME_DIR is back to its value before the boot$`, s.xdgRestored)
}

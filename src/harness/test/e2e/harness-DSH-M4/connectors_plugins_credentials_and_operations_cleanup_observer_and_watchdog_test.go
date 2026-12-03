//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/watchdog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
)

// cowWallBound bounds every wait on real goroutines; the watchdog's own deadline is
// measured on the fake clock only.
const cowWallBound = 10 * time.Second

const cowGoModule = "github.com/smartpcr/agent-plugin/src/go"

// cowNodes are the three nodes of each tree, in the order they are applied; cordis
// disposes them in reverse.
var cowNodes = []string{"alpha", "beta", "gamma"}

// cowStuckNode is the node whose cleanup blocks in the watchdog scenario.
const cowStuckNode = "beta"

func cowLabel(node string) string { return node + " listener" }

// cowRecorder is a cleanup observer that keeps every event it is given.
type cowRecorder struct {
	mu     sync.Mutex
	events []cordis.CleanupEvent
}

func (r *cowRecorder) observe(e cordis.CleanupEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *cowRecorder) snapshot() []cordis.CleanupEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

func (r *cowRecorder) has(fiber *cordis.Fiber, label string, done bool) bool {
	return slices.ContainsFunc(r.snapshot(), func(e cordis.CleanupEvent) bool {
		return e.Fiber == fiber && e.Label == label && e.Done == done
	})
}

// cowSink collects the watchdog's reports.
type cowSink struct {
	mu       sync.Mutex
	stuck    []watchdog.Report
	returned []watchdog.Report
	got      chan struct{}
}

func (s *cowSink) onStuck(r watchdog.Report) {
	s.mu.Lock()
	s.stuck = append(s.stuck, r)
	s.mu.Unlock()
	s.got <- struct{}{}
}

func (s *cowSink) onReturned(r watchdog.Report) {
	s.mu.Lock()
	s.returned = append(s.returned, r)
	s.mu.Unlock()
	s.got <- struct{}{}
}

func (s *cowSink) reports() (stuck, returned []watchdog.Report) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.stuck), slices.Clone(s.returned)
}

func cowWithin(what string, fn func()) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
		return nil
	case <-time.After(cowWallBound):
		return fmt.Errorf("%s did not finish within %s", what, cowWallBound)
	}
}

func cowEventually(what string, ok func() bool) error {
	deadline := time.Now().Add(cowWallBound)
	for !ok() {
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

type cowWorld struct {
	recorder *cowRecorder
	root     *cordis.Context
	nodes    map[string]*cordis.Fiber

	// watchdog scenario
	clk      *clock.Manual
	dog      *watchdog.Watchdog
	sink     *cowSink
	release  chan struct{}
	released bool
	disposed map[string]chan struct{}

	// toolchain scenario
	repo      string
	tempDir   string
	harness   cowModFile
	gateOut   string
	pinnedDir string
	files     map[string][]byte
}

// cowModFile is the part of `go mod edit -json` the scenario reads.
type cowModFile struct {
	Module  struct{ Path string }
	Require []struct {
		Path    string
		Version string
	}
	Replace []json.RawMessage
}

func (w *cowWorld) applyNodes(blocking string) error {
	w.nodes = map[string]*cordis.Fiber{}
	for _, name := range cowNodes {
		f, err := w.root.Apply(name, func(ctx *cordis.Context) error {
			_, err := ctx.Effect(cowLabel(name), func() (cordis.Disposer, error) {
				return func() error {
					if name == blocking {
						<-w.release
					}
					return nil
				}, nil
			})
			return err
		})
		if err != nil {
			return fmt.Errorf("apply %s: %w", name, err)
		}
		if err := f.Wait(); err != nil {
			return fmt.Errorf("node %s did not become active: %w", name, err)
		}
		w.nodes[name] = f
	}
	return nil
}

// ---------------------------------------------------------------- scenario 1

func (w *cowWorld) aCordisTreeOfThreeNodesWithAnObserver() error {
	w.recorder = &cowRecorder{}
	w.root = cordis.New(cordis.WithExporters(), cordis.WithCleanupObserver(w.recorder.observe))
	return w.applyNodes("")
}

// theTreeIsDisposed disposes the whole tree. With a watchdog it disposes each node on
// its own goroutine, as independent entries unload, so a blocked cleanup holds only
// its own node; the root is disposed once the blocked cleanup is released.
func (w *cowWorld) theTreeIsDisposed() error {
	if w.dog == nil {
		return cowWithin("the tree's disposal", w.root.Dispose)
	}
	w.disposed = map[string]chan struct{}{}
	for _, name := range cowNodes {
		done := make(chan struct{})
		w.disposed[name] = done
		go func(f *cordis.Fiber) {
			defer close(done)
			f.Dispose()
		}(w.nodes[name])
	}
	return cowEventually("the blocked cleanup to be in flight", func() bool {
		return slices.ContainsFunc(w.dog.Stuck(), func(r watchdog.Report) bool { return r.Label == cowLabel(cowStuckNode) })
	})
}

func (w *cowWorld) theObserverReceivesStartAndEndForEachNodeInDisposeOrder() error {
	if state := w.root.Fiber().State(); state != cordis.Disposed {
		return fmt.Errorf("root state after disposal = %s, want disposed", state)
	}
	events := w.recorder.snapshot()
	byFiber := map[*cordis.Fiber]string{}
	for name, f := range w.nodes {
		byFiber[f] = name
	}
	var got []string
	index := map[string]int{}
	for i, e := range events {
		name, ok := byFiber[e.Fiber]
		if !ok {
			continue
		}
		kind := "start"
		if e.Done {
			kind = "end"
		}
		line := kind + " " + name + "/" + e.Label
		got = append(got, line)
		index[line] = i
	}
	var want []string
	for i := len(cowNodes) - 1; i >= 0; i-- {
		name := cowNodes[i]
		want = append(want, "start "+name+"/"+cowLabel(name), "end "+name+"/"+cowLabel(name))
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("node cleanup events:\n  got  %q\n  want %q", got, want)
	}

	rootFiber := w.root.Fiber()
	ids := map[uint64]string{}
	for _, name := range cowNodes {
		start := events[index["start "+name+"/"+cowLabel(name)]]
		end := events[index["end "+name+"/"+cowLabel(name)]]
		if start.ID == 0 || start.ID != end.ID {
			return fmt.Errorf("%s: start ID %d does not pair with end ID %d", name, start.ID, end.ID)
		}
		if other, dup := ids[start.ID]; dup {
			return fmt.Errorf("%s and %s share cleanup ID %d", name, other, start.ID)
		}
		ids[start.ID] = name
		if start.Err != nil || end.Err != nil {
			return fmt.Errorf("%s: a clean cleanup reported error start=%v end=%v", name, start.Err, end.Err)
		}

		// The node's cleanup runs inside the root's anchor cleanup for that node: the
		// anchor's start precedes it and its end follows, with one ID.
		s, e := index["start "+name+"/"+cowLabel(name)], index["end "+name+"/"+cowLabel(name)]
		var anchor *cordis.CleanupEvent
		for i := s - 1; i >= 0; i-- {
			if ev := events[i]; ev.Fiber == rootFiber && ev.Label == watchdog.AnchorLabel && !ev.Done {
				anchor = &events[i]
				break
			}
		}
		if anchor == nil {
			return fmt.Errorf("%s: no start of the root's anchor cleanup before the node's cleanup", name)
		}
		closed := slices.IndexFunc(events, func(ev cordis.CleanupEvent) bool { return ev.Done && ev.ID == anchor.ID })
		if closed <= e {
			return fmt.Errorf("%s: the root's anchor cleanup (ID %d) ended at %d, not after the node's cleanup at %d", name, anchor.ID, closed, e)
		}
	}
	return nil
}

// ---------------------------------------------------------------- scenario 2

func (w *cowWorld) aNodeWhoseCleanupBlocksAndAFakeClockDeadlineOf5S() error {
	w.clk = clock.NewManual(time.Unix(0, 0))
	w.sink = &cowSink{got: make(chan struct{}, 64)}
	w.dog = watchdog.New(watchdog.Options{Clock: w.clk, Limit: 5 * time.Second,
		Stuck: w.sink.onStuck, Returned: w.sink.onReturned})
	w.recorder = &cowRecorder{}
	w.release = make(chan struct{})
	w.root = cordis.New(cordis.WithExporters(),
		cordis.WithCleanupObserver(w.dog.ObserveCleanup),
		cordis.WithCleanupObserver(w.recorder.observe))
	return w.applyNodes(cowStuckNode)
}

func (w *cowWorld) noReportWithin(d time.Duration, when string) error {
	select {
	case <-w.sink.got:
		stuck, returned := w.sink.reports()
		return fmt.Errorf("report %s: stuck=%v returned=%v", when, stuck, returned)
	case <-time.After(d):
		return nil
	}
}

func (w *cowWorld) awaitReport(what string) error {
	select {
	case <-w.sink.got:
		return nil
	case <-time.After(cowWallBound):
		return fmt.Errorf("no watchdog report: %s", what)
	}
}

func (w *cowWorld) theWatchdogReportsThatNodesNameAfter5SAndDisposalOfOtherNodesContinues() error {
	stuckFiber := w.nodes[cowStuckNode]

	// The other nodes dispose while the blocked cleanup holds its node.
	for _, name := range cowNodes {
		if name == cowStuckNode {
			continue
		}
		if err := cowWithin("dispose "+name, func() { <-w.disposed[name] }); err != nil {
			return err
		}
		if state := w.nodes[name].State(); state != cordis.Disposed {
			return fmt.Errorf("node %s state = %s, want disposed while %s blocks", name, state, cowStuckNode)
		}
		if !w.recorder.has(w.nodes[name], cowLabel(name), true) {
			return fmt.Errorf("node %s's cleanup did not end while %s blocks", name, cowStuckNode)
		}
	}
	if w.recorder.has(stuckFiber, cowLabel(cowStuckNode), true) {
		return errors.New("the blocked cleanup reported its end")
	}
	if !w.clk.BlockUntil(1, cowWallBound) {
		return errors.New("the watchdog armed no timer for the blocked cleanup")
	}

	if err := w.noReportWithin(50*time.Millisecond, "before any time passed"); err != nil {
		return err
	}
	w.clk.Advance(4999 * time.Millisecond)
	if err := w.noReportWithin(50*time.Millisecond, "at 4.999 s, before the 5 s deadline"); err != nil {
		return err
	}
	w.clk.Advance(time.Millisecond)
	if err := w.awaitReport("at the 5 s deadline"); err != nil {
		return err
	}
	stuck, _ := w.sink.reports()
	want := fmt.Sprintf("cleanup %q of %s has not returned for 5s", cowLabel(cowStuckNode), cowStuckNode)
	if len(stuck) != 1 || stuck[0].String() != want || stuck[0].Component != cowStuckNode || stuck[0].Running != 5*time.Second {
		return fmt.Errorf("stuck reports %+v, want only %q", stuck, want)
	}
	if listed := w.dog.Stuck(); len(listed) != 1 || listed[0].Component != cowStuckNode {
		return fmt.Errorf("Stuck() = %+v, want only %s", listed, cowStuckNode)
	}
	// The watchdog only reads: the stuck node is still unloading, and its dispose has
	// not returned.
	if state := stuckFiber.State(); state != cordis.Unloading {
		return fmt.Errorf("stuck node state = %s, want unloading", state)
	}
	select {
	case <-w.disposed[cowStuckNode]:
		return errors.New("the stuck node's dispose returned while its cleanup blocks")
	default:
	}

	// Releasing the cleanup ends the node's disposal and is reported once.
	w.unblock()
	if err := w.awaitReport("the stuck cleanup's return"); err != nil {
		return err
	}
	if err := cowWithin("dispose "+cowStuckNode+" after release", func() { <-w.disposed[cowStuckNode] }); err != nil {
		return err
	}
	_, returned := w.sink.reports()
	wantReturned := fmt.Sprintf("cleanup %q of %s returned after 5s", cowLabel(cowStuckNode), cowStuckNode)
	if len(returned) != 1 || returned[0].String() != wantReturned {
		return fmt.Errorf("returned reports %+v, want only %q", returned, wantReturned)
	}
	if listed := w.dog.Stuck(); len(listed) != 0 {
		return fmt.Errorf("Stuck() after release = %+v", listed)
	}
	return cowWithin("root dispose", w.root.Dispose)
}

func (w *cowWorld) unblock() {
	if w.release != nil && !w.released {
		w.released = true
		close(w.release)
	}
}

// ---------------------------------------------------------------- scenario 3

func cowRepoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "src", "harness", "go.mod")); err == nil {
				return dir, nil
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.work found above the test directory")
		}
		dir = parent
	}
}

// cowGo runs the go toolchain in dir as a release build does: GOWORK=off, with the
// caller's GOFLAGS dropped.
func cowGo(dir string, args ...string) (string, error) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		return "", fmt.Errorf("the go toolchain is required: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, gobin, args...)
	cmd.Dir = dir
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		key = strings.ToUpper(key)
		return key == "GOWORK" || key == "GOFLAGS"
	}), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("GOWORK=off go %s (in %s): %w\n%s", strings.Join(args, " "), dir, err, out)
	}
	return string(out), nil
}

// cowDeclares reports whether the Go package in dir declares func fn and type typ.
func cowDeclares(dir, fn, typ string) (bool, error) {
	pkgs, err := parser.ParseDir(token.NewFileSet(), dir, func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, parser.SkipObjectResolution)
	if err != nil {
		return false, err
	}
	var hasFn, hasType bool
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					if d.Recv == nil && d.Name.Name == fn {
						hasFn = true
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						if ts, ok := spec.(*ast.TypeSpec); ok && ts.Name.Name == typ {
							hasType = true
						}
					}
				}
			}
		}
	}
	return hasFn && hasType, nil
}

func (w *cowWorld) theRepositoryAfter381() error {
	root, err := cowRepoRoot()
	if err != nil {
		return err
	}
	w.repo = root
	ok, err := cowDeclares(filepath.Join(root, "src", "go", "cordis"), "WithCleanupObserver", "CleanupEvent")
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("src/go/cordis does not declare WithCleanupObserver and CleanupEvent: 38.1 is not in this checkout")
	}
	return nil
}

// cowToolchain11Tests are the tests tagged DH-T-TOOLCHAIN-11 in
// tools/harness-gate/modcheck that check the committed checkout (not fixtures).
var cowToolchain11Tests = []string{
	"TestToolchain11CommittedFilesPass",
	"TestToolchain11RejectsReplace",
	"TestCordisModuleIsStandardLibraryOnly",
	"TestReasonsCommittedFilesPass",
	"TestPinsResolveToCommittedModules",
	"TestReleaseBuildIgnoresWorkspace",
}

// cowModuleFiles are the files DH-T-TOOLCHAIN-11 judges. The scenario reads them in
// this process, not only through the child go commands, so a change to any of them
// invalidates a cached result of this test.
var cowModuleFiles = []string{
	"go.work", "src/go/go.mod", "src/sdk/go.mod", "src/harness/go.mod", "src/harness/go.sum",
	"tools/harness-gate/go.mod", "tools/harness-gate/go.sum",
}

func (w *cowWorld) dhTToolchain11Runs() error {
	w.files = map[string][]byte{}
	for _, rel := range cowModuleFiles {
		data, err := os.ReadFile(filepath.Join(w.repo, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		w.files[rel] = data
	}
	gate := filepath.Join(w.repo, "tools", "harness-gate")
	run := "^(" + strings.Join(cowToolchain11Tests, "|") + ")$"
	out, err := cowGo(gate, "test", "./modcheck", "-run", run, "-v")
	w.gateOut = out
	if err != nil {
		return fmt.Errorf("DH-T-TOOLCHAIN-11 failed: %w", err)
	}

	harness := filepath.Join(w.repo, "src", "harness")
	js, err := cowGo(harness, "mod", "edit", "-json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(js), &w.harness); err != nil {
		return fmt.Errorf("parse go mod edit -json: %w", err)
	}
	listed, err := cowGo(harness, "list", "-m", "-json", cowGoModule)
	if err != nil {
		return err
	}
	var mod struct{ Path, Version, Dir string }
	if err := json.Unmarshal([]byte(listed), &mod); err != nil {
		return fmt.Errorf("parse go list -m -json: %w", err)
	}
	w.pinnedDir = mod.Dir
	return nil
}

func (w *cowWorld) srcHarnessGoModRequiresTheNewSrcGoTagAndHasNoReplace() error {
	for _, name := range cowToolchain11Tests {
		if !strings.Contains(w.gateOut, "--- PASS: "+name) {
			return fmt.Errorf("DH-T-TOOLCHAIN-11 test %s did not pass:\n%s", name, w.gateOut)
		}
	}
	if len(w.harness.Replace) != 0 {
		return fmt.Errorf("src/harness/go.mod carries %d replace directive(s)", len(w.harness.Replace))
	}
	i := slices.IndexFunc(w.harness.Require, func(r struct{ Path, Version string }) bool { return r.Path == cowGoModule })
	if i < 0 {
		return fmt.Errorf("src/harness/go.mod does not require %s", cowGoModule)
	}
	version := w.harness.Require[i].Version
	if version == "" || strings.HasPrefix(version, "v0.0.0-00010101000000") {
		return fmt.Errorf("src/harness/go.mod pins %s at placeholder %q", cowGoModule, version)
	}
	// Every product pin is recorded in go.sum at the version go.mod requires, so a
	// GOWORK=off build resolves it.
	sum := strings.ReplaceAll(string(w.files["src/harness/go.sum"]), "\r\n", "\n")
	for _, r := range w.harness.Require {
		if !strings.HasPrefix(r.Path, "github.com/smartpcr/agent-plugin/") {
			continue
		}
		for _, key := range []string{r.Path + " " + r.Version + " h1:", r.Path + " " + r.Version + "/go.mod h1:"} {
			if !strings.Contains(sum, "\n"+key) && !strings.HasPrefix(sum, key) {
				return fmt.Errorf("src/harness/go.sum has no line %q for the pin of go.mod", key)
			}
		}
	}
	if w.pinnedDir == "" {
		return fmt.Errorf("GOWORK=off resolves %s@%s to no directory", cowGoModule, version)
	}
	if filepath.Clean(w.pinnedDir) == filepath.Join(w.repo, "src", "go") {
		return fmt.Errorf("GOWORK=off resolves %s to the checkout, not the pinned %s", cowGoModule, version)
	}
	// The pinned revision is the new one: it carries 38.1's cleanup observer.
	ok, err := cowDeclares(filepath.Join(w.pinnedDir, "cordis"), "WithCleanupObserver", "CleanupEvent")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s@%s (%s) predates 38.1: cordis declares no WithCleanupObserver", cowGoModule, version, w.pinnedDir)
	}
	return nil
}

// ---------------------------------------------------------------- registration

func InitializeScenario_connectors_plugins_credentials_and_operations_cleanup_observer_and_watchdog(ctx *godog.ScenarioContext) {
	w := &cowWorld{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		w.unblock()
		if w.root != nil {
			_ = cowWithin("root dispose", w.root.Dispose)
		}
		if w.dog != nil {
			w.dog.Close()
		}
		return c, err
	})

	ctx.Step(`^a cordis tree of three nodes with an observer$`, w.aCordisTreeOfThreeNodesWithAnObserver)
	ctx.Step(`^the tree is disposed$`, w.theTreeIsDisposed)
	ctx.Step(`^the observer receives start and end for each node in dispose order$`, w.theObserverReceivesStartAndEndForEachNodeInDisposeOrder)

	ctx.Step(`^a node whose cleanup blocks and a fake clock deadline of 5 s$`, w.aNodeWhoseCleanupBlocksAndAFakeClockDeadlineOf5S)
	ctx.Step(`^the watchdog reports that node's name after 5 s and disposal of other nodes continues$`, w.theWatchdogReportsThatNodesNameAfter5SAndDisposalOfOtherNodesContinues)

	ctx.Step(`^the repository after 38\.1$`, w.theRepositoryAfter381)
	ctx.Step(`^DH-T-TOOLCHAIN-11 runs$`, w.dhTToolchain11Runs)
	ctx.Step(`^src/harness/go\.mod requires the new src/go tag and has no replace$`, w.srcHarnessGoModRequiresTheNewSrcGoTagAndHasNoReplace)
}

func TestE2E_connectors_plugins_credentials_and_operations_cleanup_observer_and_watchdog(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_cleanup_observer_and_watchdog,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_cleanup_observer_and_watchdog.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}

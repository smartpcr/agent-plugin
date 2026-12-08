//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/build"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/go/loader"
)

// fsmTimeout bounds every lifecycle call and every wait for an asynchronous effect
// (a notification, a watched file's reload).
const fsmTimeout = 10 * time.Second

// fsmRepoRoot is the repository root, seen from src/go/test/e2e/harness-DSH-M5.
var fsmRepoRoot = filepath.Join("..", "..", "..", "..", "..")

const fsmSrcGoModule = "github.com/smartpcr/agent-plugin/src/go"

func fsmWithin(what string, fn func()) error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
		return nil
	case <-time.After(fsmTimeout):
		return fmt.Errorf("%s did not return within %s", what, fsmTimeout)
	}
}

// fsmSignal is a broadcast: notify wakes every goroutine blocked on a channel that
// changed returned before the notify. The zero value is ready to use.
type fsmSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

func (s *fsmSignal) changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{})
	}
	return s.ch
}

func (s *fsmSignal) notify() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch != nil {
		close(s.ch)
		s.ch = nil
	}
}

// fsmAwait re-checks condition each time signal is notified, until it holds; on
// timeout the error carries the last reason condition gave. The channel is taken
// before each check, so a notify that lands between the check and the wait is not
// lost.
func fsmAwait(what string, signal *fsmSignal, condition func() (bool, string)) error {
	deadline := time.NewTimer(fsmTimeout)
	defer deadline.Stop()
	for {
		changed := signal.changed()
		ok, reason := condition()
		if ok {
			return nil
		}
		select {
		case <-changed:
		case <-deadline.C:
			if ok, reason = condition(); ok {
				return nil
			}
			return fmt.Errorf("%s: not within %s: %s", what, fsmTimeout, reason)
		}
	}
}

func fsmWait(what string, fiber *cordis.Fiber) error {
	var err error
	if timeout := fsmWithin(what, func() { err = fiber.Wait() }); timeout != nil {
		return timeout
	}
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

func fsmCompact(raw []byte) (string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", fmt.Errorf("decode %s: %w", raw, err)
	}
	out, err := json.Marshal(v)
	return string(out), err
}

func fsmSameJSON(got []byte, want string) (bool, string, error) {
	g, err := fsmCompact(got)
	if err != nil {
		return false, "", err
	}
	w, err := fsmCompact([]byte(want))
	if err != nil {
		return false, "", err
	}
	return g == w, g, nil
}

// fsmRun runs a program in dir and returns its combined output and exit error.
func fsmRun(dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func fsmGit(root string, args ...string) (string, error) {
	out, err := fsmRun(root, nil, "git", args...)
	if err != nil {
		return out, fmt.Errorf("git %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return out, nil
}

// statusSeen is one status notification a subscriber received.
type statusSeen struct {
	fiber     string
	old, next cordis.FiberState
}

// fsmRecorder is a thread-safe list of what a subscriber was told; signal is notified
// after every addition.
type fsmRecorder[T any] struct {
	mu     sync.Mutex
	seen   []T
	signal fsmSignal
}

func (r *fsmRecorder[T]) add(v T) {
	r.mu.Lock()
	r.seen = append(r.seen, v)
	r.mu.Unlock()
	r.signal.notify()
}

func (r *fsmRecorder[T]) snapshot() []T {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

type fsmWorld struct {
	root *cordis.Context
	logs *cordis.MemoryExporter
	dir  string
	// removers end unowned subscriptions at cleanup
	removers []func()

	// subscriptions
	fibers         map[string]*cordis.Fiber
	effectsBefore  int
	aStatuses      fsmRecorder[statusSeen]
	sentinel       fsmRecorder[statusSeen]
	aSeenAtDispose int
	sentinelMark   int

	// accessors
	created     fsmRecorder[*cordis.Fiber]
	createdMark int
	children    []*cordis.Fiber

	// loader
	settled   fsmSignal // notified by every lifecycle event, told once its fibers settle
	svc       *loader.Service
	set       *loader.LayerSet
	layerPath string
	mountPath string
	flushErr  error
	xFiber    *cordis.Fiber
	xConfig   string
	lifeMark  int
	tree      []loader.EntryOptions
	issues    []loader.Issue
	applyErr  error

	// repository
	baseRev     string
	preexisting map[string][]string // import path -> pre-existing top-level tests
	excluded    []string            // pre-existing test files not built on this platform
	testJSON    string
	testErr     error
	diffPaths   []string
	pinOutput   string
	pinErr      error
}

func (w *fsmWorld) close() error {
	for _, remove := range w.removers {
		remove()
	}
	w.removers = nil
	var err error
	if w.root != nil {
		root := w.root
		w.root = nil
		err = fsmWithin("root dispose", root.Dispose)
	}
	if w.dir != "" {
		if rmErr := os.RemoveAll(w.dir); rmErr != nil && err == nil {
			err = rmErr
		}
		w.dir = ""
	}
	return err
}

func (w *fsmWorld) quietRoot() {
	if w.root == nil {
		w.root, w.logs = testkit.Quiet()
		w.fibers = map[string]*cordis.Fiber{}
	}
}

func fsmNoBody(*cordis.Context) error { return nil }

// ----------------------------------------------- Subscription ends with its fiber

func (w *fsmWorld) rootWithChild(name string) error {
	w.quietRoot()
	fiber, err := w.root.Apply(name, fsmNoBody)
	if err != nil {
		return err
	}
	w.fibers[name] = fiber
	return fsmWait("start "+name, fiber)
}

func (w *fsmWorld) recordRootEffects() error {
	w.effectsBefore = len(w.root.Fiber().Effects())
	return nil
}

func (w *fsmWorld) childRegistersOnStatus(name string) error {
	fiber, err := w.root.Apply(name, func(ctx *cordis.Context) error {
		_, err := ctx.OnStatus(func(f *cordis.Fiber, old, next cordis.FiberState) {
			w.aStatuses.add(statusSeen{f.Name(), old, next})
		})
		return err
	})
	if err != nil {
		return err
	}
	w.fibers[name] = fiber
	if err := fsmWait("start "+name, fiber); err != nil {
		return err
	}
	// An unowned listener registered after A's subscription: notifications are
	// delivered one at a time in order, so once it has seen a change, A's callback
	// (earlier in the listener list) has already been offered the same change.
	w.removers = append(w.removers, w.root.Internal().OnStatus(func(f *cordis.Fiber, old, next cordis.FiberState) {
		w.sentinel.add(statusSeen{f.Name(), old, next})
	}))
	return nil
}

func (w *fsmWorld) sibling(name string) (*cordis.Fiber, error) {
	fiber := w.fibers[name]
	if fiber == nil {
		return nil, fmt.Errorf("no fiber %q", name)
	}
	return fiber, nil
}

// subscriberSawStatusOf proves the subscription works before A is disposed: restarting
// B produces status changes of B that A's callback receives.
func (w *fsmWorld) subscriberSawStatusOf(name, of string) error {
	b, err := w.sibling(of)
	if err != nil {
		return err
	}
	if err := w.restart(b); err != nil {
		return err
	}
	return fsmAwait(fmt.Sprintf("the status callback of %q sees %q", name, of), &w.aStatuses.signal, func() (bool, string) {
		seen := w.aStatuses.snapshot()
		return slices.ContainsFunc(seen, func(s statusSeen) bool { return s.fiber == of }), fmt.Sprintf("seen %v", seen)
	})
}

func (w *fsmWorld) restart(fiber *cordis.Fiber) error {
	var err error
	if timeout := fsmWithin("restart "+fiber.Name(), func() { err = fiber.Restart() }); timeout != nil {
		return timeout
	}
	if err != nil {
		return fmt.Errorf("restart %s: %w", fiber.Name(), err)
	}
	return fsmWait("restarted "+fiber.Name(), fiber)
}

func (w *fsmWorld) disposeFiber(name string) error {
	fiber, err := w.sibling(name)
	if err != nil {
		return err
	}
	if err := fsmWithin("dispose "+name, fiber.Dispose); err != nil {
		return err
	}
	if fiber.State() != cordis.Disposed {
		return fmt.Errorf("%s is %s after Dispose", name, fiber.State())
	}
	w.aSeenAtDispose = len(w.aStatuses.snapshot())
	w.sentinelMark = len(w.sentinel.snapshot())
	return nil
}

func (w *fsmWorld) siblingChangesStatus(name string) error {
	b, err := w.sibling(name)
	if err != nil {
		return err
	}
	if err := w.restart(b); err != nil {
		return err
	}
	return fsmAwait("the sentinel sees "+name+" change after the dispose", &w.sentinel.signal, func() (bool, string) {
		after := w.sentinel.snapshot()[w.sentinelMark:]
		return slices.ContainsFunc(after, func(s statusSeen) bool { return s.fiber == name && s.next == cordis.Active }),
			fmt.Sprintf("seen after the dispose: %v", after)
	})
}

func (w *fsmWorld) callbackNotInvoked(name string) error {
	seen := w.aStatuses.snapshot()
	if len(seen) != w.aSeenAtDispose {
		return fmt.Errorf("the status callback of %q ran after it was disposed: %v", name, seen[w.aSeenAtDispose:])
	}
	return nil
}

func (w *fsmWorld) rootEffectsRestored(name string) error {
	if got := len(w.root.Fiber().Effects()); got != w.effectsBefore {
		return fmt.Errorf("the root has %d effects after %q was disposed, %d before it started", got, name, w.effectsBefore)
	}
	return nil
}

// ------------------------------------------------- Accessors return isolated copies

func (w *fsmWorld) rootWithOnFiber() error {
	w.quietRoot()
	_, err := w.root.OnFiber(func(f *cordis.Fiber) { w.created.add(f) })
	return err
}

func (w *fsmWorld) parentWithChildren(parent, x, y, service string) error {
	kids := make(chan *cordis.Fiber, 2)
	fiber, err := w.root.Apply(parent, func(ctx *cordis.Context) error {
		if _, err := ctx.Provide(service, 1); err != nil {
			return err
		}
		for _, name := range []string{x, y} {
			child, err := ctx.Apply(name, fsmNoBody)
			if err != nil {
				return err
			}
			kids <- child
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := fsmWait("start "+parent, fiber); err != nil {
		return err
	}
	w.fibers[parent] = fiber
	for _, name := range []string{x, y} {
		select {
		case child := <-kids:
			if err := fsmWait("start "+name, child); err != nil {
				return err
			}
			w.fibers[name] = child
		case <-time.After(fsmTimeout):
			return fmt.Errorf("child %s was not created", name)
		}
	}
	if err := fsmAwait("the OnFiber subscriber sees the three fibers", &w.created.signal, func() (bool, string) {
		n := len(w.created.snapshot())
		return n >= 3, fmt.Sprintf("%d seen", n)
	}); err != nil {
		return err
	}
	w.createdMark = len(w.created.snapshot())
	return nil
}

func (w *fsmWorld) childrenMutated(parent string) error {
	fiber, err := w.sibling(parent)
	if err != nil {
		return err
	}
	w.children = fiber.Children()
	if len(w.children) != 2 {
		return fmt.Errorf("Children() of %s = %v, want two children", parent, w.children)
	}
	w.children[0], w.children[1] = w.children[1], nil
	w.children = append(w.children, w.children[0])
	return nil
}

func (w *fsmWorld) providesMutated(parent string) error {
	fiber, err := w.sibling(parent)
	if err != nil {
		return err
	}
	names := fiber.Provides()
	if len(names) == 0 {
		return fmt.Errorf("Provides() of %s is empty", parent)
	}
	names[0] = "mutated-by-the-test"
	_ = append(names, "appended-by-the-test")
	return nil
}

func (w *fsmWorld) childrenStill(parent, x, y string) error {
	fiber, err := w.sibling(parent)
	if err != nil {
		return err
	}
	want := []*cordis.Fiber{w.fibers[x], w.fibers[y]}
	if got := fiber.Children(); !slices.Equal(got, want) {
		return fmt.Errorf("second Children() of %s = %v, want %v", parent, got, want)
	}
	return nil
}

func (w *fsmWorld) providesStill(parent, service string) error {
	fiber, err := w.sibling(parent)
	if err != nil {
		return err
	}
	if got := fiber.Provides(); !slices.Equal(got, []string{service}) {
		return fmt.Errorf("second Provides() of %s = %q, want [%q]", parent, got, service)
	}
	return nil
}

// noSubscriberNotified creates a marker fiber after the reads: notifications are
// delivered in order, so anything the reads raised would reach the subscriber before
// the marker's creation.
func (w *fsmWorld) noSubscriberNotified() error {
	marker, err := w.root.Apply("marker", fsmNoBody)
	if err != nil {
		return err
	}
	if err := fsmWait("start marker", marker); err != nil {
		return err
	}
	if err := fsmAwait("the subscriber sees the marker", &w.created.signal, func() (bool, string) {
		seen := w.created.snapshot()
		return slices.Contains(seen, marker), fmt.Sprintf("%d seen", len(seen))
	}); err != nil {
		return err
	}
	after := w.created.snapshot()[w.createdMark:]
	if len(after) != 1 || after[0] != marker {
		return fmt.Errorf("the OnFiber subscriber was notified by the reads: %v before the marker", after)
	}
	return nil
}

// ------------------------------------------------------------------- loader setup

func (w *fsmWorld) tempDir() error {
	if w.dir != "" {
		return nil
	}
	dir, err := os.MkdirTemp("", "dsh-m5-fsm-*")
	w.dir = dir
	return err
}

// startLoader starts the loader with the "Values" component (a map of ints) and a
// layer set over one layer file.
func (w *fsmWorld) startLoader(layer loader.Layer, watch bool) error {
	w.quietRoot()
	component := cordis.Define("Values", func(*cordis.Context, map[string]int) error { return nil })
	fiber, err := w.root.Use(loader.Component, loader.Options{Resolver: loader.Components{"Values": component}})
	if err != nil {
		return err
	}
	if err := fsmWait("loader start", fiber); err != nil {
		return err
	}
	if w.svc, err = loader.Key.Get(w.root); err != nil {
		return err
	}
	w.removers = append(w.removers, w.svc.OnLifecycle(func(loader.LifecycleEvent) { w.settled.notify() }))
	setFiber, err := w.root.Use(loader.LayerSetComponent, loader.LayerSetOptions{
		Layers:       []loader.Layer{layer},
		Watch:        watch,
		PollInterval: 20 * time.Millisecond,
	})
	if err != nil {
		return err
	}
	if err := fsmWait("layer set start", setFiber); err != nil {
		return err
	}
	set, ok := setFiber.Instance().(*loader.LayerSet)
	if !ok {
		return fmt.Errorf("layer set instance is %T", setFiber.Instance())
	}
	w.set = set
	return nil
}

func (w *fsmWorld) entryConfig(id string) (json.RawMessage, error) {
	entry := w.svc.Find(id)
	if entry == nil {
		return nil, fmt.Errorf("no entry %q in the running tree", id)
	}
	return w.svc.Options(entry).Config, nil
}

// ------------------------------------------------- Edits to different fields survive

func fsmSvcLayer(config string) string {
	return fmt.Sprintf("// the user layer\n[\n  { \"insert\": [ { \"id\": \"svc\", \"name\": \"Values\", \"config\": %s } ] }\n]\n", config)
}

func (w *fsmWorld) writableLayer(id, config string) error {
	if id != "svc" {
		return fmt.Errorf("the fixture layer holds entry svc, not %q", id)
	}
	if err := w.tempDir(); err != nil {
		return err
	}
	w.layerPath = filepath.Join(w.dir, "user.jsonc")
	if err := os.WriteFile(w.layerPath, []byte(fsmSvcLayer(config)), 0o644); err != nil {
		return err
	}
	// no watch: the file edit is seen only by the merge the runtime edit's write runs
	if err := w.startLoader(loader.Layer{Label: "user", Path: w.layerPath, Writable: true}, false); err != nil {
		return err
	}
	raw, err := w.entryConfig(id)
	if err != nil {
		return err
	}
	if ok, got, err := fsmSameJSON(raw, config); err != nil || !ok {
		return fmt.Errorf("entry %s started with config %s, want %s (%v)", id, got, config, err)
	}
	return nil
}

func (w *fsmWorld) setField(raw json.RawMessage, field string, value int) (map[string]int, error) {
	var values map[string]int
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	values[field] = value
	return values, nil
}

func (w *fsmWorld) fileEdit(field, id string, value int) error {
	raw, err := w.entryConfig(id)
	if err != nil {
		return err
	}
	values, err := w.setField(raw, field, value)
	if err != nil {
		return err
	}
	config, err := json.Marshal(values)
	if err != nil {
		return err
	}
	return os.WriteFile(w.layerPath, []byte(fsmSvcLayer(string(config))), 0o644)
}

func (w *fsmWorld) runtimeEditAndMerge(field, id string, value int) error {
	entry := w.svc.Find(id)
	if entry == nil {
		return fmt.Errorf("no entry %q", id)
	}
	values, err := w.setField(w.svc.Options(entry).Config, field, value)
	if err != nil {
		return err
	}
	var updateErr error
	if err := fsmWithin("runtime update", func() { updateErr = w.svc.Fiber(entry).Update(values, false) }); err != nil {
		return err
	}
	if updateErr != nil {
		return fmt.Errorf("runtime update: %w", updateErr)
	}
	// the write finds the file changed since it was read and merges three ways
	if err := fsmWithin("flush", func() { w.flushErr = w.set.Flush() }); err != nil {
		return err
	}
	if w.flushErr != nil {
		return fmt.Errorf("the merged write-back failed: %w", w.flushErr)
	}
	return nil
}

func (w *fsmWorld) runningConfig(id, want string) error {
	return fsmAwait("running config of "+id, &w.settled, func() (bool, string) {
		raw, err := w.entryConfig(id)
		if err != nil {
			return false, err.Error()
		}
		ok, got, err := fsmSameJSON(raw, want)
		if err != nil {
			return false, err.Error()
		}
		return ok, "running config is " + got
	})
}

func (w *fsmWorld) fileComposes(id, want string) error {
	data, err := os.ReadFile(w.layerPath)
	if err != nil {
		return err
	}
	doc, err := loader.ParseLayer(nil, w.layerPath, data)
	if err != nil {
		return err
	}
	tree, _, issues := loader.Compose([]loader.Layer{{Label: "user", Ops: doc.Ops}})
	if len(doc.Issues)+len(issues) != 0 {
		return fmt.Errorf("the layer file has issues: %v %v", doc.Issues, issues)
	}
	for _, entry := range tree {
		if entry.ID == id {
			ok, got, err := fsmSameJSON(entry.Config, want)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("the layer file composes %s with %s, want %s:\n%s", id, got, want, data)
			}
			return nil
		}
	}
	return fmt.Errorf("the layer file has no entry %q:\n%s", id, data)
}

func (w *fsmWorld) conflicts() []string {
	return slices.DeleteFunc(testkit.Texts(w.logs, cordis.LevelError), func(text string) bool {
		return !strings.Contains(text, "was changed both in")
	})
}

func (w *fsmWorld) noConflict() error {
	if found := w.conflicts(); len(found) != 0 {
		return fmt.Errorf("conflict records were emitted: %q", found)
	}
	return nil
}

func (w *fsmWorld) oneConflict(field, id string) error {
	found := w.conflicts()
	if len(found) != 1 {
		return fmt.Errorf("%d conflict records, want 1: %q", len(found), found)
	}
	if !strings.Contains(found[0], fmt.Sprintf("%q", field)) || !strings.Contains(found[0], fmt.Sprintf("%q", id)) {
		return fmt.Errorf("the conflict record %q does not name field %q of entry %q", found[0], field, id)
	}
	return nil
}

// -------------------------------------------- Mounted group reloads only the changed child

// The mounted file is written in YAML's JSON-compatible flow style: the src/go loader
// ships the JSON codecs only (CodecFor falls back to JSON for ".yml"), and the text is
// YAML as well.
func fsmChildren(x, y, yConfig string) string {
	return fmt.Sprintf("[\n  { \"id\": %q, \"name\": \"Values\", \"config\": { \"v\": 1 } },\n  { \"id\": %q, \"name\": \"Values\", \"config\": %s }\n]\n", x, y, yConfig)
}

func (w *fsmWorld) watchedLayerWithMount(group, file string) error {
	if err := w.tempDir(); err != nil {
		return err
	}
	w.layerPath = filepath.Join(w.dir, "layer.jsonc")
	w.mountPath = filepath.Join(w.dir, file)
	text := fmt.Sprintf("[\n  { \"insert\": [ { \"id\": %q, \"group\": true, \"mount\": %q } ] }\n]\n", group, file)
	return os.WriteFile(w.layerPath, []byte(text), 0o644)
}

func (w *fsmWorld) mountedHolds(file, x, y string) error {
	if filepath.Base(w.mountPath) != file {
		return fmt.Errorf("the group mounts %s, not %s", filepath.Base(w.mountPath), file)
	}
	if err := os.WriteFile(w.mountPath, []byte(fsmChildren(x, y, `{ "v": 1 }`)), 0o644); err != nil {
		return err
	}
	return w.startLoader(loader.Layer{Label: "layer", Path: w.layerPath}, true)
}

func fsmChildID(group, id string) string { return group + loader.Separator + id }

// loaderDiagnosis is what the loader reported: the running entries, the layer file's
// decoding issues and the error and warning log text (the quiet root keeps it out of
// the test output), so a wait that times out names the cause.
func (w *fsmWorld) loaderDiagnosis() string {
	var layerIssues any
	if data, err := os.ReadFile(w.layerPath); err != nil {
		layerIssues = err
	} else if doc, err := loader.ParseLayer(nil, w.layerPath, data); err != nil {
		layerIssues = err
	} else {
		layerIssues = doc.Issues
	}
	return fmt.Sprintf("entries: %v; layer issues: %v; errors: %q; warnings: %q",
		w.svc.Entries(), layerIssues,
		testkit.Texts(w.logs, cordis.LevelError), testkit.Texts(w.logs, cordis.LevelWarn))
}

func (w *fsmWorld) childrenLoaded(x, y, group string) error {
	// the group itself first: a layer the loader rejects is not a mount without children
	if err := fsmAwait("load group "+group, &w.settled, func() (bool, string) {
		entry := w.svc.Find(group)
		if entry == nil {
			return false, fmt.Sprintf("no group entry %q; %s", group, w.loaderDiagnosis())
		}
		if !w.svc.Options(entry).Group {
			return false, fmt.Sprintf("entry %q is not a group; %s", group, w.loaderDiagnosis())
		}
		fiber := w.svc.Fiber(entry)
		if fiber == nil || fiber.State() != cordis.Active {
			return false, fmt.Sprintf("group %s has fiber %v; %s", group, fiber, w.loaderDiagnosis())
		}
		return true, ""
	}); err != nil {
		return err
	}
	for _, id := range []string{x, y} {
		tree := fsmChildID(group, id)
		if err := fsmAwait("load "+tree, &w.settled, func() (bool, string) {
			entry := w.svc.Find(tree)
			if entry == nil {
				return false, fmt.Sprintf("no entry %q; %s", tree, w.loaderDiagnosis())
			}
			if entry.ParentID() != group {
				return false, fmt.Sprintf("%s has parent %q", tree, entry.ParentID())
			}
			fiber := w.svc.Fiber(entry)
			if fiber == nil || fiber.State() != cordis.Active {
				return false, fmt.Sprintf("%s has fiber %v; %s", tree, fiber, w.loaderDiagnosis())
			}
			return true, ""
		}); err != nil {
			return err
		}
	}
	entry := w.svc.Find(fsmChildID(group, x))
	w.xFiber = w.svc.Fiber(entry)
	config, err := fsmCompact(w.svc.Options(entry).Config)
	if err != nil {
		return err
	}
	w.xConfig = config
	w.lifeMark = len(w.svc.Lifecycle())
	return nil
}

func (w *fsmWorld) childBytesChange(y, file string) error {
	data, err := os.ReadFile(w.mountPath)
	if err != nil {
		return err
	}
	changed := strings.Replace(string(data), fmt.Sprintf("{ \"id\": %q, \"name\": \"Values\", \"config\": { \"v\": 1 } }", y),
		fmt.Sprintf("{ \"id\": %q, \"name\": \"Values\", \"config\": { \"v\": 2 } }", y), 1)
	if changed == string(data) {
		return fmt.Errorf("the fixture edit did not change entry %s of %s", y, file)
	}
	return os.WriteFile(w.mountPath, []byte(changed), 0o644)
}

func (w *fsmWorld) mountedGroup() string {
	for _, entry := range w.svc.Entries() {
		if entry.ParentID() == "" && w.svc.Options(entry).Group {
			return entry.ID()
		}
	}
	return ""
}

func (w *fsmWorld) childReloaded(y string) error {
	id := fsmChildID(w.mountedGroup(), y)
	return fsmAwait("reload "+id, &w.settled, func() (bool, string) {
		entry := w.svc.Find(id)
		if entry == nil {
			return false, "no entry " + id
		}
		ok, got, err := fsmSameJSON(w.svc.Options(entry).Config, `{"v":2}`)
		if err != nil || !ok {
			return false, fmt.Sprintf("config of %s is %s (%v)", id, got, err)
		}
		fiber := w.svc.Fiber(entry)
		if fiber == nil || fiber.State() != cordis.Active {
			return false, fmt.Sprintf("%s has fiber %v", id, fiber)
		}
		// Config() is the raw config the loader handed in (JSON text); the value the
		// running instance holds is the effective one, resolved by the schema
		running, held := fiber.EffectiveConfig()
		if values, isMap := running.(map[string]int); !held || !isMap || values["v"] != 2 {
			return false, fmt.Sprintf("the fiber of %s runs with %v", id, running)
		}
		events := w.svc.Lifecycle()[w.lifeMark:]
		if !slices.ContainsFunc(events, func(e loader.LifecycleEvent) bool { return e.ID == id }) {
			return false, fmt.Sprintf("no lifecycle event of %s: %v", id, events)
		}
		return true, ""
	})
}

func (w *fsmWorld) childKept(x string) error {
	id := fsmChildID(w.mountedGroup(), x)
	entry := w.svc.Find(id)
	if entry == nil {
		return fmt.Errorf("no entry %s after the reload", id)
	}
	if fiber := w.svc.Fiber(entry); fiber != w.xFiber {
		return fmt.Errorf("%s has a new fiber %p, was %p", id, fiber, w.xFiber)
	}
	if state := w.xFiber.State(); state != cordis.Active {
		return fmt.Errorf("the fiber of %s is %s", id, state)
	}
	config, err := fsmCompact(w.svc.Options(entry).Config)
	if err != nil {
		return err
	}
	if config != w.xConfig {
		return fmt.Errorf("config of %s changed from %s to %s", id, w.xConfig, config)
	}
	for _, event := range w.svc.Lifecycle()[w.lifeMark:] {
		if event.ID == id {
			return fmt.Errorf("%s was reloaded: %s event", id, event.Kind)
		}
	}
	return nil
}

// ------------------------------------------------------- source is not a mount key

func (w *fsmWorld) sourceLayer(group, source string) error {
	file := strings.TrimSpace(strings.TrimPrefix(source, "source:"))
	// YAML flow style, which the JSON codec (CodecFor's choice for ".yml") also reads
	text := fmt.Sprintf(`[ { "insert": [ { "id": %q, "group": true, "source": %q } ] } ]`, group, file)
	doc, err := loader.ParseLayer(loader.CodecFor("layer.yml"), "layer.yml", []byte(text))
	if err != nil {
		return err
	}
	if len(doc.Issues) != 0 {
		return fmt.Errorf("the insert operation itself has issues: %v", doc.Issues)
	}
	var issues []loader.Issue
	w.tree, _, issues = loader.Compose([]loader.Layer{{Label: "layer", Ops: doc.Ops}})
	if len(issues) != 0 {
		return fmt.Errorf("composition issues: %v", issues)
	}
	return nil
}

func (w *fsmWorld) decodedAndChecked() error {
	w.quietRoot()
	fiber, err := w.root.Use(loader.Component, loader.Options{Resolver: loader.Components{}})
	if err != nil {
		return err
	}
	if err := fsmWait("loader start", fiber); err != nil {
		return err
	}
	if w.svc, err = loader.Key.Get(w.root); err != nil {
		return err
	}
	w.issues = w.svc.Validate(w.tree)
	w.applyErr = w.svc.Apply(w.tree)
	return nil
}

func (w *fsmWorld) oneUnknownKey(message, key string) error {
	want := "[0].insert[0]." + key
	if len(w.issues) != 1 {
		return fmt.Errorf("%d issues, want one %q issue at %s: %v", len(w.issues), message, want, w.issues)
	}
	if issue := w.issues[0]; issue.Message != message || issue.Path != want {
		return fmt.Errorf("issue %q at %q, want %q at %q", issue.Message, issue.Path, message, want)
	}
	return nil
}

func (w *fsmWorld) groupHasNoChildren(group string) error {
	for _, entry := range w.tree {
		if entry.ID == group && len(entry.Children) != 0 {
			return fmt.Errorf("the decoded group %s has children %v", group, entry.Children)
		}
	}
	for _, entry := range w.svc.Entries() {
		if entry.ParentID() == group {
			return fmt.Errorf("the loader runs %s under %s (apply: %v)", entry.ID(), group, w.applyErr)
		}
	}
	return nil
}

// -------------------------------------------------------- Existing src/go suite

var fsmTestFunc = regexp.MustCompile(`(?m)^func (Test[A-Z_0-9]\w*|Test)\(\w+ \*testing\.T\)`)

func (w *fsmWorld) mergeBase() (string, string, error) {
	root, err := filepath.Abs(fsmRepoRoot)
	if err != nil {
		return "", "", err
	}
	if _, err := os.Stat(filepath.Join(root, "src", "harness", "go.mod")); err != nil {
		return "", "", fmt.Errorf("%s is not the repository root: %w", root, err)
	}
	if _, err := fsmGit(root, "rev-parse", "--verify", "--quiet", "origin/main^{commit}"); err != nil {
		return "", "", fmt.Errorf("origin/main is not fetched in this checkout (git fetch origin main): %w", err)
	}
	base, err := fsmGit(root, "merge-base", "origin/main", "HEAD")
	if err != nil {
		return "", "", err
	}
	return root, strings.TrimSpace(base), nil
}

// preexistingTests lists the top-level tests of src/go (outside its test/e2e module)
// at the merge base with origin/main, keeping those whose file still exists and is
// built on this platform.
func (w *fsmWorld) preexistingTests() error {
	root, base, err := w.mergeBase()
	if err != nil {
		return err
	}
	w.baseRev = base
	list, err := fsmGit(root, "ls-tree", "-r", "--name-only", base, "--", "src/go")
	if err != nil {
		return err
	}
	w.preexisting = map[string][]string{}
	var deleted []string
	total := 0
	scanner := bufio.NewScanner(strings.NewReader(list))
	for scanner.Scan() {
		file := strings.TrimSpace(scanner.Text())
		if !strings.HasSuffix(file, "_test.go") || strings.HasPrefix(file, "src/go/test/") || strings.Contains(file, "/testdata/") {
			continue
		}
		local := filepath.Join(root, filepath.FromSlash(file))
		if _, err := os.Stat(local); err != nil {
			deleted = append(deleted, file)
			continue
		}
		dir := path.Dir(file)
		if match, err := build.Default.MatchFile(filepath.Dir(local), path.Base(file)); err != nil {
			return err
		} else if !match {
			w.excluded = append(w.excluded, file)
			continue
		}
		text, err := fsmGit(root, "show", base+":"+file)
		if err != nil {
			return err
		}
		pkg := fsmSrcGoModule + strings.TrimPrefix(dir, "src/go")
		for _, m := range fsmTestFunc.FindAllStringSubmatch(text, -1) {
			w.preexisting[pkg] = append(w.preexisting[pkg], m[1])
			total++
		}
	}
	if len(deleted) != 0 {
		return fmt.Errorf("pre-existing src/go test files were deleted: %v", deleted)
	}
	if total == 0 {
		return fmt.Errorf("no pre-existing src/go test at %s", base)
	}
	return nil
}

func (w *fsmWorld) runSrcGoSuite(command string) error {
	if command != "go -C src/go test ./..." {
		return fmt.Errorf("unexpected command %q", command)
	}
	root, err := filepath.Abs(fsmRepoRoot)
	if err != nil {
		return err
	}
	// -json only adds the per-test results; GOWORK=off as the gate builds src/go
	cmd := exec.Command("go", "-C", filepath.Join(root, "src", "go"), "test", "-json", "./...")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	w.testErr = cmd.Run()
	w.testJSON = stdout.String()
	if w.testErr != nil {
		w.testErr = fmt.Errorf("%w\n%s", w.testErr, stderr.String())
	}
	return nil
}

func (w *fsmWorld) preexistingPass() error {
	results := map[string]string{}
	var failed []string
	scanner := bufio.NewScanner(strings.NewReader(w.testJSON))
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		var event struct{ Action, Package, Test string }
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			continue
		}
		switch event.Action {
		case "pass", "fail", "skip":
		default:
			continue
		}
		if event.Action == "fail" {
			failed = append(failed, strings.TrimSpace(event.Package+" "+event.Test))
		}
		if event.Test != "" && !strings.Contains(event.Test, "/") {
			results[event.Package+" "+event.Test] = event.Action
		}
	}
	if w.testErr != nil || len(failed) != 0 {
		return fmt.Errorf("go test ./... in src/go failed: %v\nfailed: %v", w.testErr, failed)
	}
	var missing []string
	for pkg, tests := range w.preexisting {
		for _, test := range tests {
			if got := results[pkg+" "+test]; got != "pass" {
				missing = append(missing, fmt.Sprintf("%s %s (%s)", pkg, test, fsmOr(got, "not run")))
			}
		}
	}
	sort.Strings(missing)
	if len(missing) != 0 {
		return fmt.Errorf("pre-existing src/go tests (as of %s) that did not pass: %v", w.baseRev, missing)
	}
	return nil
}

func fsmOr(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// ----------------------------------------------- The src/go PR leaves the pin alone

func (w *fsmWorld) headWithOriginMain() error {
	_, base, err := w.mergeBase()
	w.baseRev = base
	return err
}

func (w *fsmWorld) runDiff(command string) error {
	if command != "git diff --name-only origin/main...HEAD" {
		return fmt.Errorf("unexpected command %q", command)
	}
	root, err := filepath.Abs(fsmRepoRoot)
	if err != nil {
		return err
	}
	out, err := fsmGit(root, "diff", "--name-only", "origin/main...HEAD")
	if err != nil {
		return err
	}
	w.diffPaths = strings.Fields(out)
	// The Given is Stage 2.1's PR head; without its src/go product change in the
	// diff, "no path under src/harness/" would pass vacuously.
	for _, p := range w.diffPaths {
		if strings.HasPrefix(p, "src/go/") && !strings.HasPrefix(p, "src/go/test/") {
			return nil
		}
	}
	return fmt.Errorf("HEAD does not carry the Stage 2.1 src/go change (no src/go path outside src/go/test/ in origin/main...HEAD: %v); run on Stage 2.1's PR head", w.diffPaths)
}

func (w *fsmWorld) runPinTest(command string) error {
	const want = "GOWORK=off go -C tools/harness-gate test -count=1 -run TestPinsResolveToCommittedModules ./modcheck"
	if command != want {
		return fmt.Errorf("unexpected command %q", command)
	}
	root, err := filepath.Abs(fsmRepoRoot)
	if err != nil {
		return err
	}
	// -v so the run shows the test passed and whether it compared against the base
	w.pinOutput, w.pinErr = fsmRun(root, []string{"GOWORK=off"}, "go", "-C", filepath.Join(root, "tools", "harness-gate"),
		"test", "-count=1", "-v", "-run", "^TestPinsResolveToCommittedModules$", "./modcheck")
	return nil
}

func (w *fsmWorld) noPathUnder(prefix string) error {
	var under []string
	for _, p := range w.diffPaths {
		if strings.HasPrefix(p, prefix) {
			under = append(under, p)
		}
	}
	if len(under) != 0 {
		return fmt.Errorf("the branch changes %s: %v", prefix, under)
	}
	return nil
}

func (w *fsmWorld) stillPins(file, module, version string) error {
	root, err := filepath.Abs(fsmRepoRoot)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
	if err != nil {
		return err
	}
	pin := regexp.MustCompile(`(?m)^\s*(?:require\s+)?` + regexp.QuoteMeta(module) + `\s+(\S+)`)
	matches := pin.FindAllStringSubmatch(string(data), -1)
	if len(matches) != 1 {
		return fmt.Errorf("%s requires %s %d times, want once", file, module, len(matches))
	}
	if got := matches[0][1]; got != version {
		return fmt.Errorf("%s pins %s at %s, want %s", file, module, got, version)
	}
	return nil
}

func (w *fsmWorld) pinTestPasses() error {
	if w.pinErr != nil {
		return fmt.Errorf("TestPinsResolveToCommittedModules failed: %w\n%s", w.pinErr, w.pinOutput)
	}
	if !strings.Contains(w.pinOutput, "--- PASS: TestPinsResolveToCommittedModules") {
		return fmt.Errorf("TestPinsResolveToCommittedModules did not run:\n%s", w.pinOutput)
	}
	if strings.Contains(w.pinOutput, "does not resolve in this checkout") {
		return fmt.Errorf("the pins were not checked against the base branch:\n%s", w.pinOutput)
	}
	return nil
}

func InitializeScenario_later_framework_pieces_and_small_tools_fiber_subscriptions_accessors_and_loader_merge(ctx *godog.ScenarioContext) {
	w := &fsmWorld{}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if closeErr := w.close(); closeErr != nil && err == nil {
			return c, closeErr
		}
		return c, nil
	})

	ctx.Step(`^a root fiber with a child "([^"]+)"$`, w.rootWithChild)
	ctx.Step(`^the effect count of the root is recorded$`, w.recordRootEffects)
	ctx.Step(`^child "([^"]+)" of the root that registers ctx\.OnStatus$`, w.childRegistersOnStatus)
	ctx.Step(`^the status callback of "([^"]+)" has seen a status change of "([^"]+)"$`, w.subscriberSawStatusOf)
	ctx.Step(`^"([^"]+)" is disposed$`, w.disposeFiber)
	ctx.Step(`^the sibling "([^"]+)" then changes status$`, w.siblingChangesStatus)
	ctx.Step(`^the status callback of "([^"]+)" is not invoked after "[^"]+" was disposed$`, w.callbackNotInvoked)
	ctx.Step(`^the effect count of the root is back to its value before "([^"]+)" started$`, w.rootEffectsRestored)

	ctx.Step(`^a root with an OnFiber subscriber$`, w.rootWithOnFiber)
	ctx.Step(`^a fiber "([^"]+)" with two children "([^"]+)" and "([^"]+)" that provides the service "([^"]+)"$`, w.parentWithChildren)
	ctx.Step(`^Children\(\) of "([^"]+)" is called and the returned slice is mutated$`, w.childrenMutated)
	ctx.Step(`^Provides\(\) of "([^"]+)" is called and the returned slice is mutated$`, w.providesMutated)
	ctx.Step(`^a second Children\(\) of "([^"]+)" still returns "([^"]+)" and "([^"]+)" in creation order$`, w.childrenStill)
	ctx.Step(`^a second Provides\(\) of "([^"]+)" still returns only "([^"]+)"$`, w.providesStill)
	ctx.Step(`^no OnFiber subscriber was notified by the reads$`, w.noSubscriberNotified)

	ctx.Step(`^a writable layer file in a temporary directory whose entry "([^"]+)" has config (\{.*\})$`, w.writableLayer)
	ctx.Step(`^the file is edited on disk to set "([^"]+)" of entry "([^"]+)" to (\d+)$`, w.fileEdit)
	ctx.Step(`^the runtime sets "([^"]+)" of entry "([^"]+)" to (\d+) and the three-way merge runs$`, w.runtimeEditAndMerge)
	ctx.Step(`^the running config of entry "([^"]+)" is (\{.*\})$`, w.runningConfig)
	ctx.Step(`^the layer file composes entry "([^"]+)" with config (\{.*\})$`, w.fileComposes)
	ctx.Step(`^no conflict record is emitted$`, w.noConflict)
	ctx.Step(`^exactly one conflict record is emitted, for field "([^"]+)" of entry "([^"]+)"$`, w.oneConflict)

	ctx.Step(`^a watched layer file in a temporary directory with a group entry "([^"]+)" mounting "([^"]+)"$`, w.watchedLayerWithMount)
	ctx.Step(`^"([^"]+)" holds entries "([^"]+)" and "([^"]+)"$`, w.mountedHolds)
	ctx.Step(`^the loader has loaded "([^"]+)" and "([^"]+)" as children of "([^"]+)"$`, w.childrenLoaded)
	ctx.Step(`^only the bytes of entry "([^"]+)" change in "([^"]+)" on disk$`, w.childBytesChange)
	ctx.Step(`^the loader reloads "([^"]+)" with its new config$`, w.childReloaded)
	ctx.Step(`^"([^"]+)" keeps its fiber identity and is not reloaded$`, w.childKept)

	ctx.Step(`^a layer decoded from memory whose group entry "([^"]+)" has "([^"]+)" and no "mount"$`, w.sourceLayer)
	ctx.Step(`^the entry is decoded and checked by the loader$`, w.decodedAndChecked)
	ctx.Step(`^the loader reports exactly one "([^"]+)" issue, at the "([^"]+)" path of that entry$`, w.oneUnknownKey)
	ctx.Step(`^the group "([^"]+)" has no children$`, w.groupHasNoChildren)

	ctx.Step(`^the Stage 2\.1 change in this checkout and the src/go tests that existed on origin/main$`, w.preexistingTests)
	ctx.Step(`^"(go -C src/go test \./\.\.\.)" runs$`, w.runSrcGoSuite)
	ctx.Step(`^every pre-existing src/go test passes$`, w.preexistingPass)

	ctx.Step(`^this branch's head with origin/main fetched$`, w.headWithOriginMain)
	ctx.Step(`^"(git diff [^"]+)" runs$`, w.runDiff)
	ctx.Step(`^"(GOWORK=off go -C tools/harness-gate [^"]+)" runs$`, w.runPinTest)
	ctx.Step(`^no listed path is under "([^"]+)"$`, w.noPathUnder)
	ctx.Step(`^"([^"]+)" still pins "([^"]+)" at "([^"]+)"$`, w.stillPins)
	ctx.Step(`^TestPinsResolveToCommittedModules passes against origin/main$`, w.pinTestPasses)
}

func TestE2E_later_framework_pieces_and_small_tools_fiber_subscriptions_accessors_and_loader_merge(t *testing.T) {
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_later_framework_pieces_and_small_tools_fiber_subscriptions_accessors_and_loader_merge,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"later_framework_pieces_and_small_tools_fiber_subscriptions_accessors_and_loader_merge.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}

//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/checkpoint"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/manifest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// The e2e suite of Stage 2.5 (49.15, DH-D-EXT-9, C173): the real plugin.host
// Manager runs the real stub plugin process (service:stub-plugin, built from
// wire/plugin/kit) in slow-consumer, record-forging and skill-provider modes;
// records land in a temp home's modernc SQLite store (service:sqlite-embedded).
// Every service is started in-process by its scenario and torn down when the
// scenario ends; nothing is skipped.

const pfoFeature = "later_framework_pieces_and_small_tools_plugin_fiber_owned_events.feature"

// pfoWait bounds every wait on the running host or the stub.
const pfoWait = 30 * time.Second

// pfoHeld is the service the plugin's fiber provides, so a dependent of it can
// hold up that fiber's unload.
const pfoHeld = "e2e.pfo-plugin-fiber"

// ---- One scenario's testing.TB ---------------------------------------------

// pfoFatal is the panic a fatal pfoTB call unwinds the step with.
type pfoFatal struct{}

// pfoTB is one scenario's testing.TB for the test kit: its cleanups run when
// the scenario ends, a failure fails the running step (a fatal one stops it),
// and a skip is refused, since a required scenario never skips.
type pfoTB struct {
	testing.TB
	mu       sync.Mutex
	errs     []string
	failed   bool
	cleanups []func()
}

func (t *pfoTB) Helper() {}

func (t *pfoTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

func (t *pfoTB) TempDir() string {
	d, err := os.MkdirTemp("", "pfo-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// A just-stopped plugin process can hold a file open briefly on Windows.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if procwait.Poll(ctx, func() bool { err = os.RemoveAll(d); return err == nil }) != nil {
			t.Errorf("removing %s: %v", d, err)
		}
	})
	return d
}

func (t *pfoTB) record(s string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.errs, t.failed = append(t.errs, s), true
}

func (t *pfoTB) Error(a ...any)            { t.record(strings.TrimSuffix(fmt.Sprintln(a...), "\n")) }
func (t *pfoTB) Errorf(f string, a ...any) { t.record(fmt.Sprintf(f, a...)) }
func (t *pfoTB) Fail()                     { t.record("failed") }
func (t *pfoTB) FailNow()                  { t.Fail(); panic(pfoFatal{}) }
func (t *pfoTB) Fatal(a ...any)            { t.Error(a...); panic(pfoFatal{}) }
func (t *pfoTB) Fatalf(f string, a ...any) { t.Errorf(f, a...); panic(pfoFatal{}) }
func (t *pfoTB) Skip(a ...any)             { t.Fatal(append([]any{"a required scenario never skips:"}, a...)...) }
func (t *pfoTB) Skipf(f string, a ...any)  { t.Fatalf("a required scenario never skips: "+f, a...) }
func (t *pfoTB) SkipNow()                  { t.Fatal("a required scenario never skips") }
func (t *pfoTB) Skipped() bool             { return false }
func (t *pfoTB) Setenv(k, _ string) {
	t.Fatalf("Setenv %s: a scenario changes no process environment", k)
}
func (t *pfoTB) Chdir(string)                { t.Fatal("Chdir: a scenario keeps the working directory") }
func (t *pfoTB) Logf(f string, a ...any)     { fmt.Printf("    | "+f+"\n", a...) }
func (t *pfoTB) Log(a ...any)                { fmt.Print("    | " + fmt.Sprintln(a...)) }
func (t *pfoTB) Failed() bool                { t.mu.Lock(); defer t.mu.Unlock(); return t.failed }
func (t *pfoTB) Context() context.Context    { return context.Background() }
func (t *pfoTB) Deadline() (time.Time, bool) { return time.Time{}, false }

// take returns and clears the failures recorded so far.
func (t *pfoTB) take() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	err := errors.New(strings.Join(t.errs, "\n"))
	t.errs = nil
	return err
}

// run runs one step's body: a failure it records is the step's error.
func (t *pfoTB) run(f func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(pfoFatal); !ok {
				panic(r)
			}
		}
		err = t.take()
	}()
	f()
	return nil
}

// end runs the cleanups, last registered first, and returns every failure they
// record. A cleanup that fails or panics does not stop the ones before it.
func (t *pfoTB) end() error {
	errs := []error{t.take()}
	for {
		t.mu.Lock()
		n := len(t.cleanups)
		if n == 0 {
			t.mu.Unlock()
			break
		}
		f := t.cleanups[n-1]
		t.cleanups = t.cleanups[:n-1]
		t.mu.Unlock()
		errs = append(errs, t.cleanup(f))
	}
	return errors.Join(errs...)
}

func (t *pfoTB) cleanup(f func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(pfoFatal); !ok {
				t.record(fmt.Sprintf("cleanup panicked: %v", r))
			}
		}
		err = t.take()
	}()
	f()
	return nil
}

// ---- Fakes and readers -----------------------------------------------------

// pfoTrusted plans every start trusted: the stand-in for the sandbox backend.
type pfoTrusted struct{}

func (pfoTrusted) Describe(context.Context) []sandbox.Status { return nil }
func (pfoTrusted) Reprobe(context.Context) []sandbox.Status  { return nil }
func (pfoTrusted) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Trusted("stage 2.5 e2e: the stub plugin, built by the test"), nil
}

// pfoRecorder collects plugin.StateChanged on a tree.
type pfoRecorder struct {
	mu  sync.Mutex
	got []plugin.Descriptor
}

// await waits until a descriptor in state st was recorded.
func (r *pfoRecorder) await(st plugin.State) error {
	var states []string
	err := pfoPoll(func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		states = states[:0]
		seen := false
		for _, d := range r.got {
			states = append(states, string(d.Status.State))
			seen = seen || d.Status.State == st
		}
		return seen
	})
	if err != nil {
		return fmt.Errorf("no plugin reached %s within %s; recorded %v", st, pfoWait, states)
	}
	return nil
}

// pfoPoll polls fact, a fact about the stub's process or the running host,
// until it holds or pfoWait passes.
func pfoPoll(fact func() bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), pfoWait)
	defer cancel()
	return procwait.Poll(ctx, fact)
}

// pfoLine is one events/notify or events/gap the stub noted, in arrival order.
type pfoLine struct {
	gap      bool
	seq      int64
	from, to int64
	session  string
}

func pfoFeedLines(ls []map[string]any) []pfoLine {
	var out []pfoLine
	for _, l := range ls {
		if l["method"] != plugin.MethodEventsNotify && l["method"] != plugin.MethodEventsGap {
			continue
		}
		var p struct {
			Session       string
			Seq, From, To int64
		}
		b, _ := json.Marshal(l["params"])
		_ = json.Unmarshal(b, &p)
		out = append(out, pfoLine{gap: l["method"] == plugin.MethodEventsGap, seq: p.Seq, from: p.From, to: p.To, session: p.Session})
	}
	return out
}

func pfoNotified(ls []map[string]any, seq int64) bool {
	return slices.ContainsFunc(pfoFeedLines(ls), func(l pfoLine) bool { return !l.gap && l.seq == seq })
}

func pfoCount(ls []map[string]any, key, value string) int {
	n := 0
	for _, l := range ls {
		if l[key] == value {
			n++
		}
	}
	return n
}

// pfoRead reads the stub's JSON-lines file as it is now.
func pfoRead(file string) []map[string]any {
	var ls []map[string]any
	b, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var l map[string]any
		if json.Unmarshal([]byte(line), &l) == nil {
			ls = append(ls, l)
		}
	}
	return ls
}

// pfoAwait reads the stub's file until ok holds, failing after pfoWait.
func pfoAwait(file, what string, ok func([]map[string]any) bool) ([]map[string]any, error) {
	var ls []map[string]any
	if pfoPoll(func() bool { ls = pfoRead(file); return ok(ls) }) != nil {
		return ls, fmt.Errorf("the stub did not note %s within %s; it noted %v", what, pfoWait, ls)
	}
	return ls, nil
}

func pfoLabels(f *cordis.Fiber) []string {
	var ls []string
	for _, h := range f.Effects() {
		ls = append(ls, h.String())
	}
	slices.Sort(ls)
	return ls
}

func pfoSecond[T any](_ T, err error) error { return err }

// ---- Scenario state --------------------------------------------------------

type pfoState struct {
	tb *pfoTB

	root     *cordis.Context
	rec      *pfoRecorder
	m        *host.Manager
	sessions session.Service
	sql      *sqlite.Store
	reg      *skill.Service
	s        session.Handle

	file, release string
	seqs          []int64

	// Stalled plugin.
	marked chan struct{}
	lines  []pfoLine

	// Host-set owner.
	stored []store.Record

	// Skills vanish.
	before   []string
	pf       *cordis.Fiber
	fiber    *cordis.Fiber
	dep      *cordis.Fiber
	entered  chan struct{}
	free     func()
	probe    chan struct{}
	probeH   *cordis.EffectHandle
	disposed chan struct{}
	late     []int64
}

func newPFOState() *pfoState { return &pfoState{tb: &pfoTB{}} }

// newRoot is a cordis tree with session.scope, the tool service and the
// sandbox services plugin.host starts a plugin through, and a recorder of its
// plugin.StateChanged.
func (s *pfoState) newRoot() {
	tb := s.tb
	if s.root != nil {
		tb.Fatal("the scenario already has its plugin host")
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	tb.Cleanup(root.Dispose)
	s.root = root
	wait := func(f *cordis.Fiber, err error) {
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			tb.Fatal(err)
		}
	}
	wait(root.Use(scope.Component, cordis.None{}))
	var tab scope.Table
	wait(root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		tab, err = scope.TableKey.Get(c)
		return err
	}))
	svc := core.NewWith(root, tab, core.Config{Grace: time.Second, Checkpoint: checkpoint.Default{}})
	for _, err := range []error{
		pfoSecond(tools.Key.Provide(root, svc)),
		pfoSecond(sandbox.ResolverKey.Provide(root, sandbox.Resolver(&sandboxtest.Resolver{}))),
		pfoSecond(sandbox.ServiceKey.Provide(root, sandbox.Service(pfoTrusted{}))),
	} {
		if err != nil {
			tb.Fatal(err)
		}
	}
	s.rec = &pfoRecorder{}
	if _, err := plugin.StateChanged.On(root, func(_ *cordis.Context, d plugin.Descriptor) error {
		s.rec.mu.Lock()
		defer s.rec.mu.Unlock()
		s.rec.got = append(s.rec.got, d)
		return nil
	}); err != nil {
		tb.Fatal(err)
	}
	s.m = host.NewManager(tb.TempDir(), false, "0.0.0-e2e")
}

// withSessions provides the session service over st and plugin.Service.
func (s *pfoState) withSessions(st store.Store) {
	s.sessions = session.NewService(s.root, st, session.Config{})
	for _, err := range []error{pfoSecond(session.Key.Provide(s.root, s.sessions)), pfoSecond(plugin.Key.Provide(s.root, plugin.Service(s.m)))} {
		if err != nil {
			s.tb.Fatal(err)
		}
	}
}

// source lays the stub out as a plugin source directory whose grant record
// grants what its manifest requests.
func (s *pfoState) source(o stubplugin.Options) plugin.Entry {
	tb := s.tb
	caps := []plugin.Capability{{Name: plugin.CapToolsOffer}}
	if o.Skill != "" {
		caps = append(caps, plugin.Capability{Name: plugin.CapSkillsProvide})
	}
	if len(o.Subscribe) > 0 {
		caps = append(caps, plugin.Capability{Name: plugin.CapEventsRead, Parameters: &plugin.Parameters{Types: o.Subscribe}})
	}
	if o.Record != "" {
		caps = append(caps, plugin.Capability{Name: plugin.CapRecordsWrite})
	}
	src := tb.TempDir()
	bin := stubplugin.Build(tb)
	name := "stub-plugin" + filepath.Ext(bin)
	b, err := os.ReadFile(bin)
	if err == nil {
		err = os.WriteFile(filepath.Join(src, name), b, 0o755)
	}
	if err != nil {
		tb.Fatal(err)
	}
	m := plugin.Manifest{Format: plugin.ManifestFormat, Name: plugin.ID(o.Name), Version: o.Version, Protocol: plugin.ProtocolPlugin,
		ProtocolVersions: []int{1}, Run: plugin.Run{Command: "./" + name, Args: o.Flags()}, Capabilities: caps}
	raw, err := json.Marshal(m)
	if err == nil {
		err = os.WriteFile(filepath.Join(src, plugin.ManifestFile), raw, 0o644)
	}
	if err != nil {
		tb.Fatal(err)
	}
	digest, err := manifest.Digest(src)
	if err != nil {
		tb.Fatal(err)
	}
	return plugin.Entry{Dir: src, Digest: digest, Version: o.Version, Grants: caps}
}

// run starts the stub on the root and waits until it runs and has subscribed.
func (s *pfoState) run(o stubplugin.Options) {
	h, err := s.m.Run(s.root, s.source(o))
	if err != nil {
		s.tb.Fatal(err)
	}
	s.tb.Cleanup(h.Dispose)
	s.awaitSubscribed()
}

func (s *pfoState) awaitSubscribed() {
	if err := s.rec.await(plugin.StateRunning); err != nil {
		s.tb.Fatal(err)
	}
	if _, err := pfoAwait(s.file, "its subscription", func(ls []map[string]any) bool {
		return pfoCount(ls, "request", plugin.MethodSubscribe) == 1
	}); err != nil {
		s.tb.Fatal(err)
	}
}

func (s *pfoState) eventsFile() {
	dir := s.tb.TempDir()
	s.file, s.release = filepath.Join(dir, "events.jsonl"), filepath.Join(dir, "release")
}

// liveSession creates the scenario's session, closed when the scenario ends.
func (s *pfoState) liveSession() {
	h, err := s.sessions.Create(context.Background(), nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		s.tb.Fatal(err)
	}
	s.s = h
	s.tb.Cleanup(func() {
		if err := h.Close(context.Background()); err != nil {
			s.tb.Errorf("closing the session: %v", err)
		}
	})
}

// commit appends n records of typ to the session, noting each seq.
func (s *pfoState) commit(typ string, n int, data json.RawMessage) error {
	for range n {
		ev, err := s.s.AppendPluginRecord(context.Background(), typ, data)
		if err != nil {
			return err
		}
		s.seqs = append(s.seqs, int64(ev.Seq))
	}
	return nil
}

// ---- Shared setup steps ----------------------------------------------------

func (s *pfoState) hostOverMemory() error {
	return s.tb.run(func() {
		s.newRoot()
		s.withSessions(memstore.New())
	})
}

func (s *pfoState) hostOverSQLite() error {
	return s.tb.run(func() {
		s.newRoot()
		st, err := sqlite.OpenHome(context.Background(), temphome.New(s.tb))
		if err != nil {
			s.tb.Fatalf("open the temp home's SQLite store: %v", err)
		}
		s.sql = st
		s.tb.Cleanup(func() { _ = st.Close(context.Background()) })
		s.withSessions(st)
	})
}

func (s *pfoState) hostWithSkills() error {
	return s.tb.run(func() {
		s.newRoot()
		s.reg = skill.New(skill.Default(), nil)
		if err := pfoSecond(skill.Key.Provide(s.root, skill.Registry(s.reg))); err != nil {
			s.tb.Fatal(err)
		}
		s.withSessions(memstore.New())
	})
}

// ---- Stalled plugin gets a gap, session continues --------------------------

func (s *pfoState) slowStub(name, typ string) error {
	return s.tb.run(func() {
		s.eventsFile()
		s.run(stubplugin.Options{Name: name, Version: "1.0.0", Subscribe: []string{typ}, EventsFile: s.file, SlowUntil: s.release})
	})
}

// stalledSession commits the first event, which the stub holds unread, and
// adds a marker listener: a type the stub did not subscribe to, dispatched
// after every event committed before it.
func (s *pfoState) stalledSession(typ string) error {
	return s.tb.run(func() {
		s.liveSession()
		s.marked = make(chan struct{}, 1)
		ph, err := session.Committed.On(s.root, func(_ *cordis.Context, a session.CommittedArgs) error {
			if a.Event.Type() == "plugin:writer/mark" {
				select {
				case s.marked <- struct{}{}:
				default:
				}
			}
			return nil
		})
		if err != nil {
			s.tb.Fatal(err)
		}
		s.tb.Cleanup(ph.Dispose)
		if err := s.commit(typ, 1, pfoPad); err != nil {
			s.tb.Fatal(err)
		}
		if _, err := pfoAwait(s.file, "that it stalled on an events/notify", func(ls []map[string]any) bool {
			return slices.ContainsFunc(ls, func(l map[string]any) bool { return l["stalled"] == plugin.MethodEventsNotify })
		}); err != nil {
			s.tb.Fatal(err)
		}
	})
}

// pfoPad makes each frame a few KiB, so the pipe and the stub's read buffer
// hold only a few dozen and the rest must wait in, or fall out of, the queue.
var pfoPad = json.RawMessage(`{"pad":"` + strings.Repeat("x", 4<<10) + `"}`)

func (s *pfoState) burst(typ string) error {
	return s.tb.run(func() {
		done, exited := make(chan error, 1), make(chan struct{})
		// Whatever ends the scenario, the stub reads again and the committer
		// returns before the session and the plugin are torn down.
		s.tb.Cleanup(func() {
			if err := os.WriteFile(s.release, nil, 0o600); err != nil {
				s.tb.Errorf("releasing the stub: %v", err)
			}
			select {
			case <-exited:
			case <-time.After(pfoWait):
				s.tb.Error("the committer did not end after the stub was released")
			}
		})
		go func() {
			defer close(exited)
			err := s.commit(typ, 2*host.EventQueue-1, pfoPad)
			if err == nil {
				_, err = s.s.AppendPluginRecord(context.Background(), "plugin:writer/mark", json.RawMessage(`{}`))
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				s.tb.Fatal(err)
			}
		case <-time.After(pfoWait):
			s.tb.Fatalf("the session blocked behind the stalled plugin: %d commits did not return within %s", 2*host.EventQueue-1, pfoWait)
		}
	})
}

func (s *pfoState) burstReturned() error {
	return s.tb.run(func() {
		if n := len(s.seqs); n != 2*host.EventQueue {
			s.tb.Fatalf("%d events committed, want twice the queue bound %d", n, 2*host.EventQueue)
		}
		select {
		case <-s.marked:
		case <-time.After(pfoWait):
			s.tb.Fatal("the burst was not dispatched while the stub stalled")
		}
		ls := pfoRead(s.file)
		if n := len(pfoFeedLines(ls)); n != 0 {
			s.tb.Fatalf("the stalled stub noted %d events before it read again", n)
		}
	})
}

func (s *pfoState) readsAgain() error {
	return s.tb.run(func() {
		if err := os.WriteFile(s.release, nil, 0o600); err != nil {
			s.tb.Fatal(err)
		}
		if _, err := pfoAwait(s.file, "an events/gap", func(ls []map[string]any) bool {
			return pfoCount(ls, "method", plugin.MethodEventsGap) > 0
		}); err != nil {
			s.tb.Fatal(err)
		}
	})
}

func (s *pfoState) moreEvents(n int, typ string) error {
	return s.tb.run(func() {
		if err := s.commit(typ, n, pfoPad); err != nil {
			s.tb.Fatal(err)
		}
		last := s.seqs[len(s.seqs)-1]
		ls, err := pfoAwait(s.file, fmt.Sprintf("event %d", last), func(ls []map[string]any) bool { return pfoNotified(ls, last) })
		if err != nil {
			s.tb.Fatal(err)
		}
		s.lines = pfoFeedLines(ls)
	})
}

func (s *pfoState) gaps() []pfoLine {
	var gs []pfoLine
	for _, l := range s.lines {
		if l.gap {
			gs = append(gs, l)
		}
	}
	return gs
}

func (s *pfoState) oneGap() error {
	return s.tb.run(func() {
		gs := s.gaps()
		if len(gs) != 1 {
			s.tb.Fatalf("%d events/gap, want one: %+v", len(gs), gs)
		}
		g := gs[0]
		if g.session != string(s.s.ID()) {
			s.tb.Fatalf("the gap names session %q, want %q", g.session, s.s.ID())
		}
		if g.from > g.to || g.from < s.seqs[0] {
			s.tb.Fatalf("the gap %d..%d is not a range of the committed events %d..", g.from, g.to, s.seqs[0])
		}
	})
}

func (s *pfoState) eachOnceInOrder() error {
	return s.tb.run(func() {
		got := map[int64]int{}
		prev := int64(-1)
		for _, l := range s.lines {
			if l.session != string(s.s.ID()) {
				s.tb.Fatalf("a line of session %q, want %q", l.session, s.s.ID())
			}
			if l.gap {
				if l.from <= prev {
					s.tb.Fatalf("gap %d..%d after seq %d: out of order", l.from, l.to, prev)
				}
				prev = l.to
				for q := l.from; q <= l.to; q++ {
					got[q]++
				}
				continue
			}
			if l.seq <= prev {
				s.tb.Fatalf("event %d after %d: out of order", l.seq, prev)
			}
			prev = l.seq
			got[l.seq]++
		}
		for _, q := range s.seqs {
			if got[q] != 1 {
				s.tb.Fatalf("seq %d was told %d times, want once (delivered or in the gap)", q, got[q])
			}
		}
		if len(got) != len(s.seqs) {
			s.tb.Fatalf("%d seqs told, %d committed", len(got), len(s.seqs))
		}
	})
}

func (s *pfoState) gapBeforeLater() error {
	return s.tb.run(func() {
		gs := s.gaps()
		if len(gs) != 1 {
			s.tb.Fatalf("%d gaps", len(gs))
		}
		after := s.seqs[2*host.EventQueue:]
		if gs[0].to >= after[0] {
			s.tb.Fatalf("gap %d..%d reaches the events %v committed after the stall", gs[0].from, gs[0].to, after)
		}
		gi := slices.IndexFunc(s.lines, func(l pfoLine) bool { return l.gap })
		for _, q := range after {
			i := slices.IndexFunc(s.lines, func(l pfoLine) bool { return !l.gap && l.seq == q })
			if i < 0 || i < gi {
				s.tb.Fatalf("event %d, committed after the stall, at line %d, the gap at %d", q, i, gi)
			}
		}
	})
}

// ---- Plugin records carry the host-set owner -------------------------------

func (s *pfoState) forgingStub(name, typ, rec, owner string) error {
	return s.tb.run(func() {
		s.eventsFile()
		s.run(stubplugin.Options{Name: name, Version: "1.0.0", Subscribe: []string{typ}, EventsFile: s.file, Record: rec, RecordOwner: owner})
	})
}

func (s *pfoState) sessionCommits(typ string) error {
	return s.tb.run(func() {
		s.liveSession()
		if err := s.commit(typ, 1, json.RawMessage(`{"n":1}`)); err != nil {
			s.tb.Fatal(err)
		}
	})
}

func (s *pfoState) forgedAccepted(owner string) error {
	return s.tb.run(func() {
		ls, err := pfoAwait(s.file, "its host/appendRecord in the session", func(ls []map[string]any) bool {
			return slices.ContainsFunc(ls, func(l map[string]any) bool {
				p, _ := l["params"].(map[string]any)
				return l["request"] == plugin.MethodAppendRecord && p["session"] == string(s.s.ID()) && l["outcome"] != nil
			})
		})
		if err != nil {
			s.tb.Fatal(err)
		}
		i := slices.IndexFunc(ls, func(l map[string]any) bool {
			p, _ := l["params"].(map[string]any)
			return l["request"] == plugin.MethodAppendRecord && p["session"] == string(s.s.ID())
		})
		sent := ls[i]
		if p, _ := sent["params"].(map[string]any); sent["outcome"] != "ok" || p["owner"] != owner {
			s.tb.Fatalf("the forged record request: %v; want outcome ok with owner %q", sent, owner)
		}
	})
}

func (s *pfoState) readBack() error {
	return s.tb.run(func() {
		ctx := context.Background()
		if err := s.sql.Flush(ctx); err != nil {
			s.tb.Fatal(err)
		}
		r, err := s.sql.OpenRead(ctx, string(s.s.ID()))
		if err != nil {
			s.tb.Fatal(err)
		}
		defer r.Close(ctx)
		if s.stored, err = r.Read(ctx, 0, 0, store.ReadOptions{}); err != nil {
			s.tb.Fatal(err)
		}
	})
}

func (s *pfoState) storedTypes() []string {
	var ts []string
	for _, r := range s.stored {
		ts = append(ts, r.Type)
	}
	return ts
}

func (s *pfoState) storedOne(typ string) error {
	return s.tb.run(func() {
		ts := s.storedTypes()
		n := 0
		for _, t := range ts {
			if t == typ {
				n++
			}
		}
		if n != 1 {
			s.tb.Fatalf("%d stored records of type %q, want one; stored types %v", n, typ, ts)
		}
	})
}

func (s *pfoState) ownerSegment(rec, want, forged string) error {
	return s.tb.run(func() {
		ts := s.storedTypes()
		n := 0
		for _, t := range ts {
			rest, ok := strings.CutPrefix(t, "plugin:")
			if !ok {
				continue
			}
			owner, name, _ := strings.Cut(rest, "/")
			if owner == forged {
				s.tb.Fatalf("a stored record %q carries the forged owner %q; stored types %v", t, forged, ts)
			}
			if name == rec {
				n++
				if owner != want {
					s.tb.Fatalf("stored record %q has owner segment %q, want %q", t, owner, want)
				}
			}
		}
		if n == 0 {
			s.tb.Fatalf("no stored plugin record of %q; stored types %v", rec, ts)
		}
	})
}

// ---- Skills vanish with the plugin -----------------------------------------

func (s *pfoState) hasSkill(name string) bool {
	cat, err := s.reg.Snapshot(context.Background(), skill.View{})
	if err != nil {
		s.tb.Fatal(err)
	}
	_, ok := cat.Lookup(name)
	return ok
}

// fiberStub runs the stub under a fiber of its own, which also provides
// pfoHeld, so a dependent of it can hold up its unload.
func (s *pfoState) fiberStub(name, sk, typ string) error {
	return s.tb.run(func() {
		s.eventsFile()
		e := s.source(stubplugin.Options{Name: name, Version: "1.0.0", Skill: sk, Subscribe: []string{typ}, EventsFile: s.file})
		s.before = pfoLabels(s.root.Fiber())
		var mu sync.Mutex
		f, err := s.root.Use(cordis.Define(pfoHeld, func(ctx *cordis.Context, _ cordis.None) error {
			mu.Lock()
			s.pf = ctx.Fiber()
			mu.Unlock()
			if _, err := ctx.Provide(pfoHeld, struct{}{}); err != nil {
				return err
			}
			_, err := s.m.Run(ctx, e)
			return err
		}), cordis.None{})
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			s.tb.Fatal(err)
		}
		mu.Lock()
		pf := s.pf
		mu.Unlock()
		if pf == nil {
			s.tb.Fatal("the plugin's fiber did not run")
		}
		s.fiber = f
		s.awaitSubscribed()
	})
}

func (s *pfoState) dependentHolds() error {
	return s.tb.run(func() {
		s.entered = make(chan struct{})
		unblock := make(chan struct{})
		s.free = sync.OnceFunc(func() { close(unblock) })
		s.tb.Cleanup(s.free)
		entered := s.entered
		dep, err := s.root.Inject([]string{pfoHeld}, func(ctx *cordis.Context) error {
			_, err := ctx.Effect("e2e.pfo-dependent", func() (cordis.Disposer, error) {
				return func() error {
					close(entered)
					<-unblock
					return nil
				}, nil
			})
			return err
		})
		if err == nil {
			err = dep.Wait()
		}
		if err != nil {
			s.tb.Fatal(err)
		}
		s.dep = dep
	})
}

func (s *pfoState) skillListed(name string) error {
	return s.tb.run(func() {
		if !s.hasSkill(name) {
			s.tb.Fatalf("the running plugin's skill %q is not in the skill list", name)
		}
	})
}

func (s *pfoState) fiberHoldsShare() error {
	return s.tb.run(func() {
		running := pfoLabels(s.pf)
		for _, l := range []string{"Effect <ctx.OnFiber()>", `Effect <ctx.On("session.committed")>`, "Effect <skill.provider:plugin:stub>"} {
			if !slices.Contains(running, l) {
				s.tb.Fatalf("plugin fiber effects %v, want %s among them", running, l)
			}
		}
		want := slices.Sorted(slices.Values(append(slices.Clone(s.before), "Effect <ctx.Use()>", "Effect <ctx.Use()>")))
		if got := pfoLabels(s.root.Fiber()); !slices.Equal(got, want) {
			s.tb.Fatalf("the plugin left effects on the root: %v, want %v", got, want)
		}
	})
}

// probeCommit commits one event and waits until it was dispatched.
func (s *pfoState) probeCommit(typ string) int64 {
	if err := s.commit(typ, 1, json.RawMessage(`{}`)); err != nil {
		s.tb.Fatal(err)
	}
	select {
	case <-s.probe:
	case <-time.After(pfoWait):
		s.tb.Fatal("the committed event was not dispatched")
	}
	return s.seqs[len(s.seqs)-1]
}

func (s *pfoState) reachesStub(typ string) error {
	return s.tb.run(func() {
		s.liveSession()
		s.probe = make(chan struct{}, 8)
		ph, err := session.Committed.On(s.root, func(_ *cordis.Context, a session.CommittedArgs) error {
			if a.Event.Type() == typ {
				s.probe <- struct{}{}
			}
			return nil
		})
		if err != nil {
			s.tb.Fatal(err)
		}
		s.probeH = ph
		s.tb.Cleanup(ph.Dispose)
		seq := s.probeCommit(typ)
		if _, err := pfoAwait(s.file, fmt.Sprintf("event %d", seq), func(ls []map[string]any) bool { return pfoNotified(ls, seq) }); err != nil {
			s.tb.Fatal(err)
		}
	})
}

func (s *pfoState) stopFiber() error {
	return s.tb.run(func() {
		s.disposed = make(chan struct{})
		f, disposed := s.fiber, s.disposed
		go func() {
			defer close(disposed)
			f.Dispose()
		}()
		select {
		case <-s.entered:
		case <-time.After(pfoWait):
			s.tb.Fatal("the dependent did not start unloading")
		}
	})
}

func (s *pfoState) stillUnloading(what string) {
	select {
	case <-s.disposed:
		s.tb.Fatalf("the plugin's fiber finished unloading while its dependent was still unloading (%s)", what)
	default:
	}
}

func (s *pfoState) skillGoneEarly(name string) error {
	return s.tb.run(func() {
		if pfoPoll(func() bool { return !s.hasSkill(name) }) != nil {
			s.tb.Fatalf("the skill %q stayed in the skill list while the plugin's fiber waited for its dependent", name)
		}
		s.stillUnloading("skill list")
	})
}

func (s *pfoState) shareReleasedEarly() error {
	return s.tb.run(func() {
		// Only the fiber's service and the plugin itself, whose disposer stops
		// the process, wait for the dependent; the watch, the listener and the
		// skill provider are released.
		want := []string{`Effect <ctx.Provide("` + pfoHeld + `")>`, "Effect <plugin.stub>"}
		var got []string
		if pfoPoll(func() bool { got = pfoLabels(s.pf); return slices.Equal(got, want) }) != nil {
			s.tb.Fatalf("plugin fiber effects %v while its dependent unloads, want %v", got, want)
		}
		s.stillUnloading("fiber effects")
	})
}

func (s *pfoState) lateCommit() error {
	return s.tb.run(func() {
		s.late = append(s.late, s.probeCommit("plugin:writer/note"))
		s.stillUnloading("late commit")
	})
}

func (s *pfoState) dependentFinishes() error {
	return s.tb.run(func() {
		s.free()
		select {
		case <-s.disposed:
		case <-time.After(pfoWait):
			s.tb.Fatal("the plugin's fiber did not unload after its dependent did")
		}
	})
}

func (s *pfoState) fiberEmpty() error {
	return s.tb.run(func() {
		if left := pfoLabels(s.pf); len(left) != 0 {
			s.tb.Fatalf("the plugin's fiber keeps %v", left)
		}
	})
}

func (s *pfoState) skillGone(name string) error {
	return s.tb.run(func() {
		if s.hasSkill(name) {
			s.tb.Fatalf("the skill %q stayed in the skill list after its plugin's fiber went", name)
		}
	})
}

func (s *pfoState) noLateDelivery() error {
	return s.tb.run(func() {
		if ds := s.m.Plugins(); len(ds) != 0 {
			s.tb.Fatalf("plugins after the fiber went: %+v", ds)
		}
		// The stub's stop is confirmed, so no line can reach its file now.
		ls := pfoRead(s.file)
		for _, q := range s.late {
			if pfoNotified(ls, q) {
				s.tb.Fatalf("event %d, committed after the plugin's share ended, reached it", q)
			}
		}
		s.late = append(s.late, s.probeCommit("plugin:writer/note"))
		if after := pfoRead(s.file); len(after) != len(ls) {
			s.tb.Fatalf("delivered after the plugin's fiber went: %v", after[len(ls):])
		}
	})
}

func (s *pfoState) rootClean() error {
	return s.tb.run(func() {
		if ds := s.m.Plugins(); len(ds) != 0 {
			s.tb.Fatalf("plugins after the fiber went: %+v", ds)
		}
		s.probeH.Dispose()
		s.dep.Dispose()
		if after := pfoLabels(s.root.Fiber()); !slices.Equal(after, s.before) {
			s.tb.Fatalf("root effects %v after the plugin's fiber went, were %v", after, s.before)
		}
	})
}

// ---- Step trace ------------------------------------------------------------

type pfoTraced struct {
	id, text string
	done     bool
}

// pfoTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type pfoTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []pfoTraced
	start   time.Time
	failed  bool
}

// pfoKW is each scenario's step keywords in feature order, read from the
// feature file: godog's pickle steps carry no keyword.
var pfoKW map[string][]string

func pfoKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(pfoFeature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, nil
}

func (tr *pfoTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = pfoTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(pfoKW[tr.name]) {
			kw = pfoKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, pfoTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%.3fs)\n", st.Text, d)
		case err != nil:
			tr.failed = true
			fmt.Printf("  -> error: %s (%.3fs)\n", strings.SplitN(err.Error(), "\n", 2)[0], d)
			if _, rest, ok := strings.Cut(err.Error(), "\n"); ok {
				fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
			}
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%.3fs)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%.3fs)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			return c, err
		}
		if tr.failed {
			return c, errors.New("trace check: a step did not end -> done.")
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := pfoKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

func InitializeScenario_later_framework_pieces_and_small_tools_plugin_fiber_owned_events(ctx *godog.ScenarioContext) {
	s := newPFOState()
	// The scenario's services are torn down, last started first, once it ends;
	// any teardown failure fails the scenario.
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if end := s.tb.end(); end != nil {
			fmt.Printf("  teardown: %s\n", strings.ReplaceAll(end.Error(), "\n", "\n    | "))
			return c, errors.Join(err, fmt.Errorf("teardown: %w", end))
		}
		return c, err
	})
	(&pfoTrace{}).register(ctx)

	ctx.Step(`^a plugin host with a session service over an in-memory store$`, s.hostOverMemory)
	ctx.Step(`^a plugin host with a session service over a temp home's SQLite store$`, s.hostOverSQLite)
	ctx.Step(`^a plugin host with a skill registry and a session service over an in-memory store$`, s.hostWithSkills)

	ctx.Step(`^the stub plugin "([^"]+)" in slow-consumer mode is running, subscribed to committed "([^"]+)" events$`, s.slowStub)
	ctx.Step(`^a live session whose first committed "([^"]+)" event the stub holds unread$`, s.stalledSession)
	ctx.Step(`^the rest of twice the event queue bound of "([^"]+)" events are committed while the stub stalls$`, s.burst)
	ctx.Step(`^every commit returned and the burst was dispatched while the stub stalled$`, s.burstReturned)
	ctx.Step(`^the stub reads again and receives an events/gap$`, s.readsAgain)
	ctx.Step(`^(\d+) more "([^"]+)" events are committed and the stub receives the last of them$`, s.moreEvents)
	ctx.Step(`^the stub received exactly one events/gap, naming the skipped range of the session$`, s.oneGap)
	ctx.Step(`^every committed event was either delivered or inside the gap, each once and in commit order$`, s.eachOnceInOrder)
	ctx.Step(`^the gap ends before the events committed after the stall$`, s.gapBeforeLater)

	ctx.Step(`^the stub plugin "([^"]+)" is running, subscribed to committed "([^"]+)" events and answering each with record "([^"]+)" whose owner field names plugin "([^"]+)"$`, s.forgingStub)
	ctx.Step(`^a live session commits a "([^"]+)" event$`, s.sessionCommits)
	ctx.Step(`^the stub's host/appendRecord naming owner "([^"]+)" was accepted$`, s.forgedAccepted)
	ctx.Step(`^the temp home's store is flushed and the session's records are read back from it$`, s.readBack)
	ctx.Step(`^the stored records include one of type "([^"]+)"$`, s.storedOne)
	ctx.Step(`^every stored plugin record of "([^"]+)" carries the owner segment "([^"]+)" and none carries "([^"]+)"$`, s.ownerSegment)

	ctx.Step(`^the stub plugin "([^"]+)" providing skill "([^"]+)", subscribed to committed "([^"]+)" events, is running under its own fiber$`, s.fiberStub)
	ctx.Step(`^a dependent of the plugin's fiber holds up that fiber's unload$`, s.dependentHolds)
	ctx.Step(`^the skill list contains "([^"]+)"$`, s.skillListed)
	ctx.Step(`^the plugin's fiber holds its fiber watch, its committed-event subscription and its skill provider, and the root holds none of them$`, s.fiberHoldsShare)
	ctx.Step(`^a live session commits a "([^"]+)" event that reaches the stub$`, s.reachesStub)
	ctx.Step(`^the plugin is stopped by disposing its fiber$`, s.stopFiber)
	ctx.Step(`^the skill list no longer contains "([^"]+)" while the dependent still unloads$`, s.skillGoneEarly)
	ctx.Step(`^the plugin's fiber keeps no subscription, fiber watch or skill provider while the dependent still unloads$`, s.shareReleasedEarly)
	ctx.Step(`^an event committed now is dispatched to the session's listeners$`, s.lateCommit)
	ctx.Step(`^the dependent finishes unloading$`, s.dependentFinishes)
	ctx.Step(`^the plugin's fiber has unloaded and keeps no effect$`, s.fiberEmpty)
	ctx.Step(`^the skill list no longer contains "([^"]+)"$`, s.skillGone)
	ctx.Step(`^no event committed after the stop reached the stub$`, s.noLateDelivery)
	ctx.Step(`^no plugin is running and the root keeps no effect of the plugin$`, s.rootClean)
}

func TestE2E_later_framework_pieces_and_small_tools_plugin_fiber_owned_events(t *testing.T) {
	var err error
	if pfoKW, err = pfoKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "later_framework_pieces_and_small_tools_plugin_fiber_owned_events",
		ScenarioInitializer: InitializeScenario_later_framework_pieces_and_small_tools_plugin_fiber_owned_events,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{pfoFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads; godog's own pretty report
			// would repeat each Scenario header out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the plugin fiber owned events scenarios failed")
	}
}

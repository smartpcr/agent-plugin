//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

const shiWait = 5 * time.Second

// shiEvent is one parsed SSE event of an in-memory writer.
type shiEvent struct{ name, id, data string }

// shiWire is an in-memory stream writer.
type shiWire struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *shiWire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *shiWire) Flush() error { return nil }

// events are the written events, without the live tail a session stream writes
// as its baseline at connect.
func (w *shiWire) events() []shiEvent {
	w.mu.Lock()
	text := w.buf.String()
	w.mu.Unlock()
	var out []shiEvent
	for _, block := range strings.Split(text, "\n\n") {
		if block == "" {
			continue
		}
		var ev shiEvent
		var data []string
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "id: "):
				ev.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "data: "):
				data = append(data, strings.TrimPrefix(line, "data: "))
			}
		}
		ev.data = strings.Join(data, "\n")
		if ev.name != stream.EventLive {
			out = append(out, ev)
		}
	}
	return out
}

func (w *shiWire) sessionIDs() []string {
	var ids []string
	for _, ev := range w.events() {
		if ev.name == stream.EventSession {
			ids = append(ids, ev.id)
		}
	}
	return ids
}

// shiFollower is a fake journal: its records are queued before the stream opens
// and the channel stays open, so the stream ends only when it is closed.
type shiFollower struct {
	ch     chan event.Record
	closed atomic.Bool
}

func shiNewFollower(from, to int) *shiFollower {
	f := &shiFollower{ch: make(chan event.Record, to-from+1)}
	for s := from; s <= to; s++ {
		f.ch <- event.Record{Seq: event.Seq(s), Type: "message.user"}
	}
	return f
}

func (f *shiFollower) Events() <-chan event.Record { return f.ch }
func (f *shiFollower) Err() error                  { return nil }
func (f *shiFollower) Close()                      { f.closed.Store(true) }

// shiRenderer calls hook for every event it draws and draws the empty fragment.
type shiRenderer struct {
	mu    sync.Mutex
	drawn []string
	hook  func(ev stream.Event)
}

func (r *shiRenderer) Events(_ ui.Req, evs []stream.Event) ui.SafeHTML {
	for _, ev := range evs {
		if r.hook != nil {
			r.hook(ev)
		}
		r.mu.Lock()
		r.drawn = append(r.drawn, ev.ID)
		r.mu.Unlock()
	}
	return ui.SafeHTML{}
}

func (r *shiRenderer) Live(ui.Req, session.ID, stream.LiveTail) ui.SafeHTML { return ui.SafeHTML{} }

func (r *shiRenderer) drew(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.drawn, id)
}

func shiEventually(what string, cond func() bool) error {
	deadline := time.Now().Add(shiWait)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond() {
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %v waiting for %s", shiWait, what)
		}
		<-tick.C
	}
	return nil
}

// shiHold holds a window of d, checking seen on a 1 ms tick, and returns when
// the window passes or, earlier, once seen holds; the caller then judges.
func shiHold(d time.Duration, seen func() bool) {
	window := time.NewTimer(d)
	defer window.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !seen() {
		select {
		case <-window.C:
			return
		case <-tick.C:
		}
	}
}

func shiDone(c *stream.Connection) bool {
	select {
	case <-c.Done():
		return true
	default:
		return false
	}
}

func shiModuleRoot() (string, error) {
	return filepath.Abs(filepath.Join("..", "..", ".."))
}

// shiGoList is `go list -deps -json patterns` in dir: the ephemeral package
// loader of service:go-toolchain.
func shiGoList(dir string, env []string, patterns ...string) ([]archtest.Package, error) {
	tool, err := exec.LookPath("go")
	if err != nil {
		return nil, fmt.Errorf("the go tool is required: %w", err)
	}
	cmd := exec.Command(tool, append([]string{"list", "-deps", "-json"}, patterns...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -deps %v in %s: %v\n%s", patterns, dir, err, stderr.String())
	}
	return archtest.Parse(bytes.NewReader(out))
}

func shiRule6() (archtest.Rule, error) {
	for _, r := range archtest.Rules {
		if strings.HasPrefix(r.Name, "rule 6:") {
			return r, nil
		}
	}
	return archtest.Rule{}, errors.New("archtest.Rules has no rule 6")
}

// shiFixture is the seeded rule 6 violation: a module with the harness module
// path where internal/host/stream imports internal/ui/shell beside internal/ui.
var shiFixture = map[string]string{
	"go.mod":            "module " + archtest.HarnessModule + "\n\ngo 1.24\n",
	"internal/ui/ui.go": "package ui\n\ntype SafeHTML struct{ s string }\n",
	"internal/ui/shell/shell.go": "package shell\n\nimport \"" + archtest.UIPackage + "\"\n\n" +
		"func Page() ui.SafeHTML { return ui.SafeHTML{} }\n",
	"internal/host/stream/stream.go": "package stream\n\nimport (\n\t\"" + archtest.UIPackage + "\"\n\t\"" +
		archtest.UIPackage + "/shell\"\n)\n\nfunc Draw() ui.SafeHTML { return shell.Page() }\n",
}

// shiOuterT is the test running the suite; fixture temp dirs come from it.
var shiOuterT *testing.T

type shiState struct {
	clk   *clock.Manual
	hub   stream.Hub
	rt    *cordis.Context
	forks []interface{ Dispose() }
	conns []*stream.Connection

	// events and renderer failure
	sub      atomic.Value
	journal  *shiFollower
	rend     *shiRenderer
	first    atomic.Int32
	last     atomic.Int32
	wire     *shiWire
	conn     *stream.Connection
	logs     atomic.Int32
	failSeq  event.Seq
	replaced string

	// park
	sessions []*stream.Connection
	wires    []*shiWire
	att      *stream.Connection
	fifth    *stream.Connection

	// tabs
	tab      *stream.Tab
	watchErr error

	// archtest
	root      string
	pkgs      []archtest.Package
	violation []string
}

func (s *shiState) reset() {
	*s = shiState{}
}

func (s *shiState) close() {
	for _, c := range s.conns {
		c.Close()
	}
	for i := len(s.forks) - 1; i >= 0; i-- {
		s.forks[i].Dispose()
	}
}

func (s *shiState) newHub() error {
	s.clk = clock.NewManual(time.Unix(1_700_000_000, 0))
	s.hub = stream.New(stream.Options{Now: s.clk.Now, Log: func(string, ...any) { s.logs.Add(1) }})
	return nil
}

func (s *shiState) register(src stream.Source) error {
	if s.rt == nil {
		s.rt = cordis.New()
		s.rt.Loggers().ClearExporters()
		s.rt.Loggers().AddExporter(&cordis.MemoryExporter{})
	}
	f, err := s.rt.Apply("source "+src.Topic, func(c *cordis.Context) error { return s.hub.Register(c, src) })
	if err != nil {
		return err
	}
	s.forks = append(s.forks, f)
	return f.Wait()
}

func (s *shiState) connect(rq stream.Request) (*stream.Connection, error) {
	c, err := s.hub.Connect(context.Background(), rq)
	if err != nil {
		return nil, err
	}
	s.conns = append(s.conns, c)
	return c, nil
}

func (s *shiState) hubWithMainSource(region string) error {
	if err := s.newHub(); err != nil {
		return err
	}
	s.replaced = region
	return s.register(stream.Source{Topic: "session.main", Access: access.Owner(), Open: func(sub stream.Subscription) error {
		s.sub.Store(sub)
		return nil
	}})
}

func (s *shiState) follower(sid string, from, to int) error {
	if sid != "s1" {
		return fmt.Errorf("the scenarios stream session s1, not %q", sid)
	}
	s.journal = shiNewFollower(from, to)
	return nil
}

func (s *shiState) rendererReplacesTwice(region string, seq int) error {
	s.rend = &shiRenderer{hook: func(ev stream.Event) {
		if ev.Record.Seq != event.Seq(seq) {
			return
		}
		sub, _ := s.sub.Load().(stream.Subscription)
		if sub == nil {
			return
		}
		sub.Replace(region, func() (ui.SafeHTML, error) { s.first.Add(1); return ui.SafeHTML{}, nil })
		sub.Replace(region, func() (ui.SafeHTML, error) { s.last.Add(1); return ui.SafeHTML{}, nil })
	}}
	s.hub.SetRenderer(s.rend)
	return nil
}

func (s *shiState) rendererFails(seq int) error {
	s.failSeq = event.Seq(seq)
	s.rend = &shiRenderer{hook: func(ev stream.Event) {
		if ev.Record.Seq == s.failSeq {
			panic(fmt.Sprintf("seq %d cannot be drawn", seq))
		}
	}}
	s.hub.SetRenderer(s.rend)
	return nil
}

func (s *shiState) writeSessionStream() error {
	s.wire = &shiWire{}
	c, err := s.connect(stream.Request{Tab: s.hub.NewTab(access.OwnerPrincipal()).ID(), Kind: stream.KindSession,
		Principal: access.OwnerPrincipal(), Session: "s1", Journal: s.journal, Writer: s.wire})
	if err != nil {
		return err
	}
	s.conn = c
	want := event.Seq(cap(s.journal.ch))
	return shiEventually(fmt.Sprintf("the cursor to reach seq %d", want), func() bool { return c.Cursor() == want })
}

func (s *shiState) idsInOrder(list string) error {
	want := strings.Split(list, ",")
	// The follower stays open: give a duplicate a 20 ms window to show before
	// judging, ending it early once the ids differ.
	shiHold(20*time.Millisecond, func() bool { return !slices.Equal(s.wire.sessionIDs(), want) })
	if got := s.wire.sessionIDs(); !slices.Equal(got, want) {
		return fmt.Errorf("session ids = %q, want %q once each in order", got, want)
	}
	return nil
}

func (s *shiState) regionOnceBetween(region, after, before string) error {
	evs := s.wire.events()
	var at []int
	ia, ib := -1, -1
	for i, ev := range evs {
		switch {
		case ev.name == stream.EventView:
			at = append(at, i)
		case ev.id == after:
			ia = i
		case ev.id == before:
			ib = i
		}
	}
	if len(at) != 1 {
		return fmt.Errorf("region %s was written %d times, want once: %q", region, len(at), evs)
	}
	if ia < 0 || ib < 0 || at[0] < ia || at[0] > ib {
		return fmt.Errorf("region %s at %d, %s at %d, %s at %d; want it between them", region, at[0], after, ia, before, ib)
	}
	return nil
}

func (s *shiState) onlyLastReplacement(region string) error {
	if f, l := s.first.Load(), s.last.Load(); f != 0 || l != 1 {
		return fmt.Errorf("region %s renders: first %d, last %d; want 0 and 1", region, f, l)
	}
	return nil
}

func (s *shiState) openStream(peer string, kind stream.Kind) (*stream.Connection, *shiWire, error) {
	w := &shiWire{}
	c, err := s.connect(stream.Request{Tab: s.hub.NewTab(access.OwnerPrincipal()).ID(), Peer: peer, Kind: kind,
		Principal: access.OwnerPrincipal(), Writer: w})
	if err != nil {
		return nil, nil, err
	}
	// The streams' ages differ, so the longest-open one is well defined.
	s.clk.Advance(time.Second)
	return c, w, nil
}

func (s *shiState) peerHasStreams(peer string, n int) error {
	for range n {
		c, w, err := s.openStream(peer, stream.KindSession)
		if err != nil {
			return err
		}
		s.sessions, s.wires = append(s.sessions, c), append(s.wires, w)
	}
	c, _, err := s.openStream(peer, stream.KindAttention)
	if err != nil {
		return err
	}
	s.att = c
	for i, c := range s.sessions {
		if shiDone(c) {
			return fmt.Errorf("session stream %d closed before the fifth connected: %v", i+1, c.Err())
		}
	}
	return nil
}

func (s *shiState) fifthConnects(peer string) error {
	c, _, err := s.openStream(peer, stream.KindSession)
	if err != nil {
		return err
	}
	s.fifth = c
	return nil
}

func (s *shiState) oldestParked(name string) error {
	oldest := s.sessions[0]
	select {
	case <-oldest.Done():
	case <-time.After(shiWait):
		return errors.New("the longest-open session stream did not close")
	}
	if !errors.Is(oldest.Err(), stream.ErrParked) {
		return fmt.Errorf("the longest-open stream's error = %v, want ErrParked", oldest.Err())
	}
	evs := s.wires[0].events()
	if len(evs) == 0 || evs[len(evs)-1].name != name {
		return fmt.Errorf("the longest-open stream wrote %q, want %q last", evs, name)
	}
	for i, ev := range evs {
		if ev.name == name && i != len(evs)-1 {
			return fmt.Errorf("%q was written before the end: %q", name, evs)
		}
	}
	return nil
}

func (s *shiState) tabParked() error {
	if !s.sessions[0].Tab().Parked() {
		return errors.New("the parked stream's tab is not marked parked")
	}
	return nil
}

func (s *shiState) attentionOpen() error {
	// Hold a 20 ms window for the attention stream to close.
	window := time.NewTimer(20 * time.Millisecond)
	defer window.Stop()
	select {
	case <-s.att.Done():
	case <-window.C:
	}
	if shiDone(s.att) {
		return fmt.Errorf("the attention stream closed: %v", s.att.Err())
	}
	return nil
}

func (s *shiState) sessionsRemainOpen(n int, _ string) error {
	open := 0
	for _, c := range append(slices.Clone(s.sessions[1:]), s.fifth) {
		if !shiDone(c) {
			open++
		}
	}
	if open != n {
		return fmt.Errorf("open session streams = %d, want %d", open, n)
	}
	return nil
}

func (s *shiState) placeholderFor(id string, seq int) error {
	for _, ev := range s.wire.events() {
		if ev.id != id {
			continue
		}
		want := `class="dsh-unavailable" data-seq="` + strconv.Itoa(seq) + `"`
		if !strings.Contains(ev.data, want) {
			return fmt.Errorf("event %s = %q, want the placeholder %s", id, ev.data, want)
		}
		if s.logs.Load() != 1 {
			return fmt.Errorf("the failure was logged %d times, want once", s.logs.Load())
		}
		return nil
	}
	return fmt.Errorf("no event %s was written", id)
}

func (s *shiState) drawnByRenderer(id string) error {
	if !s.rend.drew(id) {
		return fmt.Errorf("the renderer did not draw %s", id)
	}
	for _, ev := range s.wire.events() {
		if ev.id == id && strings.Contains(ev.data, "dsh-unavailable") {
			return fmt.Errorf("event %s is the placeholder: %q", id, ev.data)
		}
	}
	return nil
}

func (s *shiState) cursorIs(n int) error {
	if got := s.conn.Cursor(); got != event.Seq(n) {
		return fmt.Errorf("cursor = %d, want %d", got, n)
	}
	return nil
}

func (s *shiState) tabWatching(n int) error {
	s.tab = s.hub.NewTab(access.OwnerPrincipal())
	for i := range n {
		if err := s.tab.Watch("session.row", "k"+strconv.Itoa(i)); err != nil {
			return fmt.Errorf("watch %d: %w", i+1, err)
		}
	}
	return nil
}

func (s *shiState) watchNext(int) error {
	s.watchErr = s.tab.Watch("session.row", "one-more")
	return nil
}

func (s *shiState) watchRefused() error {
	if !errors.Is(s.watchErr, stream.ErrInterestCap) {
		return fmt.Errorf("the 129th watch = %v, want ErrInterestCap", s.watchErr)
	}
	return nil
}

func (s *shiState) tabHolds(n int) error {
	if got := len(s.tab.Interests()); got != n {
		return fmt.Errorf("the tab holds %d interests, want %d", got, n)
	}
	return nil
}

func (s *shiState) streamOpensAndCloses() error {
	w := &shiWire{}
	c, err := s.connect(stream.Request{Tab: s.tab.ID(), Kind: stream.KindSession, Principal: access.OwnerPrincipal(),
		Session: "s1", Journal: shiNewFollower(1, 0), Writer: w})
	if err != nil {
		return err
	}
	c.Close()
	if evs := w.events(); len(evs) != 0 {
		return fmt.Errorf("a known tab's stream wrote %q", evs)
	}
	if s.tab.LastStreamClosed().IsZero() {
		return errors.New("the tab reports a stream still open")
	}
	return nil
}

func (s *shiState) advance(d string) error {
	dur, err := time.ParseDuration(d)
	if err != nil {
		return err
	}
	s.clk.Advance(dur)
	return nil
}

func (s *shiState) tabKnown() error {
	if _, ok := s.hub.Tab(s.tab.ID(), access.OwnerPrincipal()); !ok {
		return errors.New("the tab was dropped within its grace")
	}
	return nil
}

func (s *shiState) tabDropped() error {
	if _, ok := s.hub.Tab(s.tab.ID(), access.OwnerPrincipal()); ok {
		return errors.New("the tab outlived its grace")
	}
	return nil
}

func (s *shiState) nextStreamFirst(name string) error {
	w := &shiWire{}
	if _, err := s.connect(stream.Request{Tab: s.tab.ID(), Kind: stream.KindSession, Principal: access.OwnerPrincipal(),
		Session: "s1", Journal: shiNewFollower(1, 1), Writer: w}); err != nil {
		return err
	}
	if err := shiEventually("two events", func() bool { return len(w.events()) >= 2 }); err != nil {
		return err
	}
	evs := w.events()
	if evs[0].name != name || evs[1].id != "s1:1" {
		return fmt.Errorf("events = %q, want %q first, then s1:1", evs, name)
	}
	return nil
}

func (s *shiState) moduleTree() error {
	root, err := shiModuleRoot()
	if err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(root, "internal", "host", "stream")); err != nil {
		return fmt.Errorf("the harness module at %s has no internal/host/stream: %v", root, err)
	}
	s.root = root
	return nil
}

func (s *shiState) rule6OverTree() error {
	pkgs, err := shiGoList(s.root, nil, "./internal/host/stream", "./internal/ui/...")
	if err != nil {
		return err
	}
	s.pkgs = pkgs
	r, err := shiRule6()
	if err != nil {
		return err
	}
	s.violation = r.Check(pkgs)
	return nil
}

func (s *shiState) streamPkg() (archtest.Package, error) {
	i := slices.IndexFunc(s.pkgs, func(p archtest.Package) bool { return p.ImportPath == archtest.StreamPackage })
	if i < 0 {
		return archtest.Package{}, fmt.Errorf("go list did not load %s", archtest.StreamPackage)
	}
	return s.pkgs[i], nil
}

func (s *shiState) streamImportsUI() error {
	p, err := s.streamPkg()
	if err != nil {
		return err
	}
	if !slices.Contains(p.Imports, archtest.UIPackage) {
		return fmt.Errorf("%s imports %q, not %s; rule 6 guards nothing", archtest.StreamPackage, p.Imports, archtest.UIPackage)
	}
	return nil
}

func (s *shiState) noFeatureDep() error {
	if _, err := s.streamPkg(); err != nil {
		return err
	}
	byPath := map[string]archtest.Package{}
	for _, p := range s.pkgs {
		byPath[p.ImportPath] = p
	}
	seen := map[string]bool{archtest.StreamPackage: true}
	queue := []string{archtest.StreamPackage}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, imp := range byPath[cur].Imports {
			if strings.HasPrefix(imp, archtest.UIPackage+"/") {
				return fmt.Errorf("%s depends on the feature package %s through %s", archtest.StreamPackage, imp, cur)
			}
			if !seen[imp] {
				seen[imp] = true
				queue = append(queue, imp)
			}
		}
	}
	if !seen[archtest.UIPackage] {
		return fmt.Errorf("%s does not reach %s", archtest.StreamPackage, archtest.UIPackage)
	}
	return nil
}

func (s *shiState) noViolation() error {
	if len(s.violation) != 0 {
		return fmt.Errorf("rule 6 over the tree: %q", s.violation)
	}
	return nil
}

func (s *shiState) rule6OverFixture() error {
	var dir string
	if shiOuterT != nil {
		dir = shiOuterT.TempDir()
	} else {
		var err error
		if dir, err = os.MkdirTemp("", "dsh-rule6-"); err != nil {
			return err
		}
		defer os.RemoveAll(dir)
	}
	for name, body := range shiFixture {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			return err
		}
	}
	pkgs, err := shiGoList(dir, []string{"GOWORK=off"}, "./...")
	if err != nil {
		return err
	}
	var got []string
	for _, r := range archtest.Rules {
		if r.Module == archtest.HarnessModule {
			got = append(got, r.Check(pkgs)...)
		}
	}
	s.violation = got
	return nil
}

func (s *shiState) onlyShellEdge() error {
	shell := archtest.UIPackage + "/shell"
	want := []string{archtest.StreamPackage + " depends on " + shell + " through " + archtest.StreamPackage + " -> " + shell}
	if !slices.Equal(s.violation, want) {
		return fmt.Errorf("violations over the seeded fixture:\n got  %q\n want %q", s.violation, want)
	}
	return nil
}

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_stream_hub_tabs_and_interests(ctx *godog.ScenarioContext) {
	s := &shiState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		s.reset()
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.close()
		return c, nil
	})

	ctx.Step(`^a stream hub on a fake clock with a source that owns region "([^"]*)"$`, s.hubWithMainSource)
	ctx.Step(`^a stream hub on a fake clock$`, s.newHub)
	ctx.Step(`^a fake follower of session "([^"]*)" yielding seq (\d+) to (\d+)$`, s.follower)
	ctx.Step(`^a renderer that replaces region "([^"]*)" twice while it draws seq (\d+)$`, s.rendererReplacesTwice)
	ctx.Step(`^a renderer that fails while it draws seq (\d+)$`, s.rendererFails)
	ctx.Step(`^the hub writes the session stream to an in-memory writer$`, s.writeSessionStream)
	ctx.Step(`^the writer receives the session ids "([^"]*)" once each in order$`, s.idsInOrder)
	ctx.Step(`^region "([^"]*)" is written once, after "([^"]*)" and before "([^"]*)"$`, s.regionOnceBetween)
	ctx.Step(`^only the last replacement of region "([^"]*)" was rendered$`, s.onlyLastReplacement)

	ctx.Step(`^plain-HTTP peer "([^"]*)" has (\d+) open session streams and an attention stream$`, s.peerHasStreams)
	ctx.Step(`^a fifth session stream of peer "([^"]*)" connects$`, s.fifthConnects)
	ctx.Step(`^the longest-open session stream receives a "([^"]*)" event last and closes as parked$`, s.oldestParked)
	ctx.Step(`^its tab is marked parked$`, s.tabParked)
	ctx.Step(`^the attention stream stays open$`, s.attentionOpen)
	ctx.Step(`^(\d+) session streams of peer "([^"]*)" remain open$`, s.sessionsRemainOpen)

	ctx.Step(`^event "([^"]*)" is the hub's fallback placeholder for seq (\d+)$`, s.placeholderFor)
	ctx.Step(`^event "([^"]*)" is drawn by the renderer$`, s.drawnByRenderer)
	ctx.Step(`^the stream's cursor is (\d+)$`, s.cursorIs)

	ctx.Step(`^a tab watching (\d+) interests$`, s.tabWatching)
	ctx.Step(`^a (\d+)th interest is watched$`, s.watchNext)
	ctx.Step(`^the watch is refused with the interest cap$`, s.watchRefused)
	ctx.Step(`^the tab still holds (\d+) interests$`, s.tabHolds)
	ctx.Step(`^a stream of the tab opens and closes$`, s.streamOpensAndCloses)
	ctx.Step(`^the clock advances (\S+)$`, s.advance)
	ctx.Step(`^the tab is still known$`, s.tabKnown)
	ctx.Step(`^the tab has been dropped$`, s.tabDropped)
	ctx.Step(`^the tab's next stream is written "([^"]*)" first$`, s.nextStreamFirst)

	ctx.Step(`^the harness module tree$`, s.moduleTree)
	ctx.Step(`^archtest rule 6 runs over the tree$`, s.rule6OverTree)
	ctx.Step(`^internal/host/stream imports internal/ui$`, s.streamImportsUI)
	ctx.Step(`^internal/host/stream depends on no internal/ui feature package$`, s.noFeatureDep)
	ctx.Step(`^rule 6 reports no violation$`, s.noViolation)
	ctx.Step(`^archtest rule 6 runs over a seeded fixture where internal/host/stream imports internal/ui/shell$`, s.rule6OverFixture)
	ctx.Step(`^rule 6 reports exactly the internal/ui/shell edge$`, s.onlyShellEdge)
}

func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_stream_hub_tabs_and_interests(t *testing.T) {
	shiOuterT = t
	t.Cleanup(func() { shiOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_stream_hub_tabs_and_interests,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_stream_hub_tabs_and_interests.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the stream hub tabs and interests scenarios failed")
	}
}

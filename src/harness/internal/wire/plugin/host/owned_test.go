package host_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
)

// withSessions provides a session service over st, and plugin.Service m, in
// root's scope.
func withSessions(t *testing.T, root *cordis.Context, st store.Store, m *host.Manager, more ...error) session.Service {
	t.Helper()
	sessions := session.NewService(root, st, session.Config{})
	for _, err := range append(more, second(session.Key.Provide(root, sessions)), second(plugin.Key.Provide(root, plugin.Service(m)))) {
		if err != nil {
			t.Fatal(err)
		}
	}
	return sessions
}

// feedLine is one events/notify or events/gap the stub noted, in arrival order.
type feedLine struct {
	gap      bool
	seq      int64
	from, to int64
	session  string
}

func feedLines(ls []map[string]any) []feedLine {
	var out []feedLine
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
		out = append(out, feedLine{gap: l["method"] == plugin.MethodEventsGap, seq: p.Seq, from: p.From, to: p.To, session: p.Session})
	}
	return out
}

// awaitGap waits until the stub has noted an events/gap line in file. The stub
// reaches the gap only after reading every event queued while it stalled, a
// few KiB each, which takes as long as the host's load makes it, so unlike
// awaitLines the wait has no deadline of its own: it ends with the test, or
// shortly before go test's -timeout would end the binary (gapMargin), naming
// what it saw. Each look reads only what the stub appended since the last one;
// a record without its newline yet is kept for the next look, while a read
// error or a complete line that is not JSON fails the test at once.
func awaitGap(t *testing.T, file string) {
	t.Helper()
	ctx := t.Context()
	if end, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, end.Add(-gapMargin(time.Until(end))))
		defer cancel()
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	var (
		off      int64
		part     []byte
		lines    int
		notified int
	)
	for {
		b, err := readFrom(file, off)
		if err != nil {
			t.Fatalf("%s: read after %d lines: %v", file, lines, err)
		}
		off += int64(len(b))
		part = append(part, b...)
		for i := bytes.IndexByte(part, '\n'); i >= 0; i = bytes.IndexByte(part, '\n') {
			lines++
			var l map[string]any
			if err := json.Unmarshal(part[:i], &l); err != nil {
				t.Fatalf("%s: line %d is not a JSON record (%v): %.200q", file, lines, err, part[:i])
			}
			switch l["method"] {
			case plugin.MethodEventsGap:
				return
			case plugin.MethodEventsNotify:
				notified++
			}
			part = part[i+1:]
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s: no %s line after %d %s lines", file, plugin.MethodEventsGap, notified, plugin.MethodEventsNotify)
		case <-tick.C:
		}
	}
}

// gapMargin is how long before go test's deadline awaitGap gives up, so its
// own report, not the binary's timeout panic, ends the test: a minute, or a
// tenth of what is left when that is shorter, never more than is left.
func gapMargin(left time.Duration) time.Duration {
	return max(min(time.Minute, left/10), 0)
}

// readFrom returns file's bytes from off on. A file the stub has not created
// yet reads as empty; any other failure is returned.
func readFrom(file string, off int64) ([]byte, error) {
	f, err := os.Open(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// Stage 2.5 "Stalled plugin gets a gap, session continues": a stub that stops
// reading at its first event, once it has said so, is committed the rest of
// twice the queue bound of events; every commit returns while it is stalled,
// and once it reads again it gets one events/gap naming the skipped range,
// then the later events in order.
//
//dsh:test DH-T-EXT-10
func TestStalledPluginGetsAGapSessionContinues(t *testing.T) {
	root, _, rec := scoped(t, nil)
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	sessions := withSessions(t, root, memstore.New(), m)
	dir := t.TempDir()
	file, release := filepath.Join(dir, "events.jsonl"), filepath.Join(dir, "release")
	o := stubplugin.Options{Name: "stub", Version: "1.0.0", Subscribe: []string{"plugin:writer/note"}, EventsFile: file, SlowUntil: release}
	h, err := m.Run(root, source(t, o, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	// Teardown runs last first: the stub is released and the committer ends
	// (cleanup registered below) before the session closes and the plugin goes.
	t.Cleanup(h.Dispose)
	rec.await(t, plugin.StateRunning, 30*time.Second)
	awaitLines(t, file, func(ls []map[string]any) bool { return count(ls, "request", plugin.MethodSubscribe) == 1 })

	ctx := context.Background()
	s, err := sessions.Create(ctx, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(ctx); err != nil {
			t.Errorf("closing the session: %v", err)
		}
	})
	// The marker, a type the stub did not subscribe to, is dispatched after
	// every event committed before it: seeing it, the feed was offered them.
	const marker = "plugin:writer/mark"
	marked := make(chan struct{}, 1)
	ph, err := session.Committed.On(root, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == marker {
			select {
			case marked <- struct{}{}:
			default:
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ph.Dispose)
	// Frames of a few KiB, so the pipe and the stub's read buffer hold only a
	// few dozen and the rest must wait in, or fall out of, the feed's queue.
	pad := json.RawMessage(`{"pad":"` + strings.Repeat("x", 4<<10) + `"}`)
	var seqs []int64
	commit := func(n int) error {
		for range n {
			ev, err := s.AppendPluginRecord(ctx, "plugin:writer/note", pad)
			if err != nil {
				return err
			}
			seqs = append(seqs, int64(ev.Seq))
		}
		return nil
	}
	// The first event stalls the stub: it stops reading once it holds it.
	if err := commit(1); err != nil {
		t.Fatal(err)
	}
	awaitLines(t, file, func(ls []map[string]any) bool {
		return slices.ContainsFunc(ls, func(l map[string]any) bool { return l["stalled"] == plugin.MethodEventsNotify })
	})
	done, exited := make(chan error, 1), make(chan struct{})
	// Whatever ends the test, the stub reads again and the committer returns,
	// before the session and the plugin are torn down.
	t.Cleanup(func() {
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Errorf("releasing the stub: %v", err)
		}
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			t.Error("the committer did not end after the stub was released")
		}
	})
	go func() {
		defer close(exited)
		err := commit(2*host.EventQueue - 1)
		if err == nil {
			_, err = s.AppendPluginRecord(ctx, marker, json.RawMessage(`{}`))
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the session blocked behind a stalled plugin")
	}
	select {
	case <-marked:
	case <-time.After(30 * time.Second):
		t.Fatal("the burst was not dispatched while the stub stalled")
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The gap is told once the queue has drained; events committed after it
	// follow it.
	awaitGap(t, file)
	if err := commit(3); err != nil {
		t.Fatal(err)
	}
	last := seqs[len(seqs)-1]
	lines := feedLines(awaitLines(t, file, func(ls []map[string]any) bool {
		return slices.ContainsFunc(feedLines(ls), func(l feedLine) bool { return !l.gap && l.seq == last })
	}))

	var gaps []feedLine
	got := map[int64]bool{}
	prev := int64(-1)
	for _, l := range lines {
		if l.session != string(s.ID()) {
			t.Fatalf("a line of session %q, want %q", l.session, s.ID())
		}
		if l.gap {
			gaps = append(gaps, l)
			if l.from > l.to || l.from <= prev {
				t.Fatalf("gap %d..%d after seq %d", l.from, l.to, prev)
			}
			prev = l.to
			for q := l.from; q <= l.to; q++ {
				got[q] = true
			}
			continue
		}
		if l.seq <= prev {
			t.Fatalf("event %d after %d: out of order", l.seq, prev)
		}
		prev = l.seq
		got[l.seq] = true
	}
	if len(gaps) != 1 {
		t.Fatalf("%d gaps, want one: %+v", len(gaps), gaps)
	}
	for _, q := range seqs {
		if !got[q] {
			t.Fatalf("seq %d neither delivered nor in the gap %d..%d", q, gaps[0].from, gaps[0].to)
		}
	}
	if len(got) != len(seqs) {
		t.Fatalf("%d seqs told, %d committed", len(got), len(seqs))
	}
	if gaps[0].to >= seqs[2*host.EventQueue] {
		t.Fatalf("gap %d..%d reaches the events committed after the stall", gaps[0].from, gaps[0].to)
	}
}

// Stage 2.5 "Plugin records carry the host-set owner": a stub whose
// host/appendRecord names another plugin as the owner has its record stored
// in a temp home's SQLite store under its own id.
//
//dsh:test DH-T-EXT-10
func TestPluginRecordsCarryTheHostSetOwner(t *testing.T) {
	root, _, rec := scoped(t, nil)
	ctx := context.Background()
	st, err := sqlite.OpenHome(ctx, temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	sessions := withSessions(t, root, st, m)
	file := filepath.Join(t.TempDir(), "events.jsonl")
	o := stubplugin.Options{Name: "stub", Version: "1.0.0", Subscribe: []string{"plugin:writer/note"}, EventsFile: file,
		Record: "seen", RecordOwner: "other"}
	h, err := m.Run(root, source(t, o, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Dispose()
	rec.await(t, plugin.StateRunning, 30*time.Second)
	awaitLines(t, file, func(ls []map[string]any) bool { return count(ls, "request", plugin.MethodSubscribe) == 1 })

	s, err := sessions.Create(ctx, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
	if _, err := s.AppendPluginRecord(ctx, "plugin:writer/note", json.RawMessage(`{"n":1}`)); err != nil {
		t.Fatal(err)
	}
	lines := awaitLines(t, file, func(ls []map[string]any) bool { return count(ls, "request", plugin.MethodAppendRecord) >= 1 })
	sent := lines[slices.IndexFunc(lines, func(l map[string]any) bool { return l["request"] == plugin.MethodAppendRecord })]
	if p, _ := sent["params"].(map[string]any); sent["outcome"] != "ok" || p["owner"] != "other" {
		t.Fatalf("the forged record: %v", sent)
	}

	if err := st.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	r, err := st.OpenRead(ctx, string(s.ID()))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close(ctx)
	recs, err := r.Read(ctx, 0, 0, store.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, rc := range recs {
		types = append(types, rc.Type)
	}
	if !slices.Contains(types, "plugin:stub/seen") || slices.ContainsFunc(types, func(s string) bool { return strings.HasPrefix(s, "plugin:other/") }) {
		t.Fatalf("stored types %v, want plugin:stub/seen and no plugin:other/", types)
	}
}

// Stage 2.5 "Skills vanish with the plugin": a stub run under its own fiber,
// providing a skill and subscribed to committed events, holds a ctx.OnFiber
// watch, its listener and its provider on that fiber, none on the root. Once
// that fiber leaves its parent, while a dependent of the fiber is still
// unloading and so before the fiber's effects unwind, its skill is gone from
// the catalogue, no committed event reaches it and its host/appendRecord is
// refused; once the fiber is disposed no subscription of it is left and no
// event reaches it.
//
//dsh:test DH-T-EXT-10
func TestSkillsVanishWithThePluginFiber(t *testing.T) {
	root, _, rec := scoped(t, nil)
	reg := skill.New(skill.Default(), nil)
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	// shared closes once the plugin's share has ended: the signal the watch
	// gives, with no wait on the wall clock.
	shared := make(chan struct{})
	endShare := sync.OnceFunc(func() { close(shared) })
	host.SetShareEnded(m, func(id plugin.ID) {
		if id == "stub" {
			endShare()
		}
	})
	sessions := withSessions(t, root, memstore.New(), m, second(skill.Key.Provide(root, skill.Registry(reg))))
	dir := t.TempDir()
	file, release := filepath.Join(dir, "events.jsonl"), filepath.Join(dir, "release")
	// The stub holds its first event unread until release exists, then asks to
	// append a record for it: that request is made after the share has ended.
	e := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", Skill: "deploy", Subscribe: []string{"plugin:writer/note"}, EventsFile: file,
		Record: "seen", SlowUntil: release}, nil, nil)
	labels := func(f *cordis.Fiber) []string {
		var ls []string
		for _, h := range f.Effects() {
			ls = append(ls, h.String())
		}
		slices.Sort(ls)
		return ls
	}
	deploy := func() bool {
		t.Helper()
		cat, err := reg.Snapshot(context.Background(), skill.View{})
		if err != nil {
			t.Fatal(err)
		}
		_, ok := cat.Lookup("deploy")
		return ok
	}
	before := labels(root.Fiber())

	// The plugin's fiber also provides a service, so a dependent of it can
	// hold up its unload.
	const held = "test.plugin-fiber"
	var pf *cordis.Fiber
	f, err := root.Use(cordis.Define("test.plugin-fiber", func(ctx *cordis.Context, _ cordis.None) error {
		pf = ctx.Fiber()
		if _, err := ctx.Provide(held, struct{}{}); err != nil {
			return err
		}
		_, err := m.Run(ctx, e)
		return err
	}), cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	// The dependent's cleanup blocks until unblock is closed, and the plugin's
	// fiber waits for it before releasing its own effects.
	entered, unblock := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(unblock) })
	t.Cleanup(free)
	dep, err := root.Inject([]string{held}, func(ctx *cordis.Context) error {
		_, err := ctx.Effect("test.dependent", func() (cordis.Disposer, error) {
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
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	rec.await(t, plugin.StateRunning, 30*time.Second)
	awaitLines(t, file, func(ls []map[string]any) bool { return count(ls, "request", plugin.MethodSubscribe) == 1 })
	if !deploy() {
		t.Fatal("the running plugin's skill is not in the catalogue")
	}
	// The root holds only the test's own Use of the plugin's component and of
	// its dependent.
	if want := slices.Sorted(slices.Values(append(slices.Clone(before), "Effect <ctx.Use()>", "Effect <ctx.Use()>"))); !slices.Equal(labels(root.Fiber()), want) {
		t.Fatalf("the plugin left effects on the root: %v, want %v", labels(root.Fiber()), want)
	}
	running := labels(pf)
	for _, l := range []string{"Effect <ctx.OnFiber()>", `Effect <ctx.On("session.committed")>`, "Effect <skill.provider:plugin:stub>"} {
		// the plugin's fiber watch, its committed listener and its skill provider
		if !slices.Contains(running, l) {
			t.Fatalf("plugin fiber effects %v, want %s among them", running, l)
		}
	}

	ctx := context.Background()
	s, err := sessions.Create(ctx, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
	// A probe listener shows each record was dispatched.
	probe := make(chan struct{}, 8)
	ph, err := session.Committed.On(root, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() == "plugin:writer/note" {
			probe <- struct{}{}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ph.Dispose()
	commit := func() int64 {
		t.Helper()
		ev, err := s.AppendPluginRecord(ctx, "plugin:writer/note", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-probe:
		case <-time.After(10 * time.Second):
			t.Fatal("the record was not dispatched")
		}
		return int64(ev.Seq)
	}
	notified := func(ls []map[string]any, seq int64) bool {
		return slices.ContainsFunc(feedLines(ls), func(l feedLine) bool { return !l.gap && l.seq == seq })
	}
	// The first event reaches the stub, which holds it; the session is now one
	// it was sent an event from.
	commit()
	awaitLines(t, file, func(ls []map[string]any) bool {
		return slices.ContainsFunc(ls, func(l map[string]any) bool { return l["stalled"] == plugin.MethodEventsNotify })
	})
	if !deploy() {
		t.Fatal("the skill left the catalogue while the plugin's fiber was still a child of its parent")
	}

	disposed := make(chan struct{})
	go func() {
		defer close(disposed)
		f.Dispose()
	}()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("the dependent did not start unloading")
	}
	// The fiber has left its parent and waits for its dependent: the watch
	// ends the plugin's share now, before the fiber's effects unwind.
	select {
	case <-shared:
	case <-time.After(30 * time.Second):
		t.Fatal("the plugin's share did not end while its fiber waited for its dependent")
	}
	if deploy() {
		t.Fatal("the skill stayed in the catalogue while the plugin's fiber waited for its dependent")
	}
	// Only the test's service and the plugin itself, whose disposer stops the
	// process, wait for the fiber's effects to unwind; the watch, the listener,
	// the tools and the skill provider are released.
	if kept, want := labels(pf), []string{`Effect <ctx.Provide("` + held + `")>`, "Effect <plugin.stub>"}; !slices.Equal(kept, want) {
		t.Fatalf("plugin fiber effects %v while its dependent unloads, want %v; were %v", kept, want, running)
	}
	late := commit()
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Released, the stub asks for its record in the session it was sent an
	// event from, then in another; both are refused.
	ls := awaitLines(t, file, func(ls []map[string]any) bool { return count(ls, "request", plugin.MethodAppendRecord) >= 2 })
	for _, l := range ls {
		if l["request"] == plugin.MethodAppendRecord && l["outcome"] == "ok" {
			t.Fatalf("a record was appended after the plugin's share ended: %v", l)
		}
	}
	if !slices.ContainsFunc(ls, func(l map[string]any) bool {
		p, _ := l["params"].(map[string]any)
		return l["request"] == plugin.MethodAppendRecord && p["session"] == string(s.ID())
	}) {
		t.Fatalf("no record was asked for in session %s: %v", s.ID(), ls)
	}
	if notified(ls, late) {
		t.Fatalf("event %d, committed after the plugin's share ended, reached it", late)
	}
	select {
	case <-disposed:
		t.Fatal("the plugin's fiber finished unloading while its dependent was still unloading")
	default:
	}

	free()
	select {
	case <-disposed:
	case <-time.After(30 * time.Second):
		t.Fatal("the plugin's fiber did not unload after its dependent did")
	}
	if deploy() {
		t.Fatal("the skill stayed in the catalogue after its plugin's fiber went")
	}
	if left := labels(pf); len(left) != 0 {
		t.Fatalf("the plugin's fiber keeps %v", left)
	}
	if ds := m.Plugins(); len(ds) != 0 {
		t.Fatalf("plugins after the fiber went: %+v", ds)
	}
	// The stub's stop is confirmed (no plugin is left), so no line can reach
	// its file after this.
	ls = awaitLines(t, file, func([]map[string]any) bool { return true })
	if notified(ls, late) {
		t.Fatalf("event %d, committed after the plugin's share ended, reached it", late)
	}
	commit()
	if after := awaitLines(t, file, func([]map[string]any) bool { return true }); len(after) != len(ls) {
		t.Fatalf("delivered after the plugin's fiber went: %v", after[len(ls):])
	}
	ph.Dispose()
	dep.Dispose()
	if after := labels(root.Fiber()); !slices.Equal(after, before) {
		t.Fatalf("root effects %v after the plugin's fiber went, were %v", after, before)
	}
}

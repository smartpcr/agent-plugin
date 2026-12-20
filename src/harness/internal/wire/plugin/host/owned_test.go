package host_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// Stage 2.5 "Stalled plugin gets a gap, session continues": a stub that stops
// reading at its first event is committed twice the queue bound of events;
// every commit returns while it is stalled, and once it reads again it gets
// one events/gap naming the skipped range, then the later events in order.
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
	defer h.Dispose()
	rec.await(t, plugin.StateRunning, 30*time.Second)
	awaitLines(t, file, func(ls []map[string]any) bool { return count(ls, "request", plugin.MethodSubscribe) == 1 })

	ctx := context.Background()
	s, err := sessions.Create(ctx, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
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
	done := make(chan error, 1)
	go func() { done <- commit(2 * host.EventQueue) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the session blocked behind a stalled plugin")
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The gap is told once the queue has drained; events committed after it
	// follow it.
	awaitLines(t, file, func(ls []map[string]any) bool { return count(ls, "method", plugin.MethodEventsGap) > 0 })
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
// watch in the tree while it runs; once that fiber is disposed its skill is
// gone from the catalogue, no subscription of it is left and no event reaches it.
//
//dsh:test DH-T-EXT-10
func TestSkillsVanishWithThePluginFiber(t *testing.T) {
	root, _, rec := scoped(t, nil)
	reg := skill.New(skill.Default(), nil)
	m := host.NewManager(t.TempDir(), false, "0.0.0-test")
	sessions := withSessions(t, root, memstore.New(), m, second(skill.Key.Provide(root, skill.Registry(reg))))
	file := filepath.Join(t.TempDir(), "events.jsonl")
	e := source(t, stubplugin.Options{Name: "stub", Version: "1.0.0", Skill: "deploy", Subscribe: []string{"plugin:writer/note"}, EventsFile: file}, nil, nil)
	labels := func(f *cordis.Fiber) []string {
		var ls []string
		for _, h := range f.Effects() {
			ls = append(ls, h.String())
		}
		slices.Sort(ls)
		return ls
	}
	before := labels(root.Fiber())

	var pf *cordis.Fiber
	f, err := root.Use(cordis.Define("test.plugin-fiber", func(ctx *cordis.Context, _ cordis.None) error {
		pf = ctx.Fiber()
		_, err := m.Run(ctx, e)
		return err
	}), cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	rec.await(t, plugin.StateRunning, 30*time.Second)
	awaitLines(t, file, func(ls []map[string]any) bool { return count(ls, "request", plugin.MethodSubscribe) == 1 })
	ctx := context.Background()
	cat, err := reg.Snapshot(ctx, skill.View{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cat.Lookup("deploy"); !ok {
		t.Fatal("the running plugin's skill is not in the catalogue")
	}
	if !slices.Contains(labels(root.Fiber()), "Effect <ctx.OnFiber()>") {
		t.Fatalf("no OnFiber watch in the tree: %v", labels(root.Fiber()))
	}
	if len(labels(pf)) < 3 { // the plugin, its committed listener and its skill provider
		t.Fatalf("plugin fiber effects: %v", labels(pf))
	}

	f.Dispose()
	cat, err = reg.Snapshot(ctx, skill.View{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cat.Lookup("deploy"); ok {
		t.Fatal("the skill stayed in the catalogue after its plugin's fiber went")
	}
	if after := labels(root.Fiber()); !slices.Equal(after, before) {
		t.Fatalf("root effects %v after the plugin's fiber went, were %v", after, before)
	}
	if left := labels(pf); len(left) != 0 {
		t.Fatalf("the plugin's fiber keeps %v", left)
	}
	if ds := m.Plugins(); len(ds) != 0 {
		t.Fatalf("plugins after the fiber went: %+v", ds)
	}
	s, err := sessions.Create(ctx, nil, session.CreateOptions{Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(ctx)
	n := len(awaitLines(t, file, func([]map[string]any) bool { return true }))
	if _, err := s.AppendPluginRecord(ctx, "plugin:writer/note", json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if ls := awaitLines(t, file, func([]map[string]any) bool { return true }); len(ls) != n {
		t.Fatalf("delivered after the plugin's fiber went: %v", ls[n:])
	}
}

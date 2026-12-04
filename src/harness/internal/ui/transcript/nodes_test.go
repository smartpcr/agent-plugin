package transcript

import (
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/usertext"
)

// echo is a second, non-exclusive definition of the turn events: it starts and
// updates a node of its own at the same seqs as the built-in turn node.
func echo() NodeDef {
	d := builtins(mask.Masker{})[0]
	d.Kind = "echo"
	return d
}

func ids(h string) []string {
	var out []string
	for _, part := range strings.Split(h, `<article id="`)[1:] {
		out = append(out, part[:strings.IndexByte(part, '"')])
	}
	return out
}

// Two definitions matching one event keep two nodes with their own ids, and
// a later update replaces its own node on the page and on the stream alike.
func TestTwoDefinitionsKeepTheirNodes(t *testing.T) {
	got := agree(t, (*recorded).turns, echo())
	seen := map[string]bool{}
	for _, id := range ids(got) {
		if seen[id] {
			t.Errorf("duplicate id %q in %s", id, got)
		}
		seen[id] = true
	}
	for _, want := range []string{
		`<article id="t-echo_3a1" class="t-node" data-kind="echo" data-seq="0" data-turn="1"><div class="t-turn" data-turn="1" data-reason="completed">`,
		`<article id="t-turn_3a1" class="t-node" data-kind="turn" data-seq="0" data-turn="1"><div class="t-turn" data-turn="1" data-reason="completed">`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, got)
		}
	}
	if domID("a:b") == domID("a_3ab") {
		t.Error("domID is not injective")
	}
}

// Nodes sharing a start seq come in node key order and a History window never
// splits them, so the next "before" cursor skips none (both backends).
func TestEqualSeqWindows(t *testing.T) {
	for _, onDB := range []bool{false, true} {
		r := record(t)
		r.turns(t)
		s := r.svc(nil, echo())
		if onDB {
			s = r.svc(r.st, echo())
		}
		h := ok(s.History(bg, ui.Req{}, "s1", Window{Mode: Before, Seq: 5, Limit: 1})).String()
		if got := strings.Join(ids(h), " "); got != "t-echo_3a2 t-turn_3a2" {
			t.Errorf("db=%v: window %q:\n%s", onDB, got, h)
		}
		if !strings.Contains(h, "before=4") {
			t.Errorf("db=%v: earlier cursor not at the window's seq:\n%s", onDB, h)
		}
		page := ok(s.Page(bg, ui.Req{}, "s1")).Main.String()
		if got := strings.Join(ids(page), " "); got != "t-echo_3a1 t-turn_3a1 t-user_3a1 t-assistant_3a2 t-echo_3a2 t-turn_3a2 t-user_3a5" {
			t.Errorf("db=%v: page order %q", onDB, got)
		}
	}
}

// A kind registered after a session was folded draws that session's earlier
// nodes too, and removing it removes them.
func TestRegistrationAfterPage(t *testing.T) {
	r := record(t)
	r.turns(t)
	s := r.svc(r.st)
	if h := ok(s.Page(bg, ui.Req{}, "s1")).Main.String(); strings.Contains(h, "t-echo") {
		t.Fatalf("echo before it is defined: %s", h)
	}
	remove := ok(s.Define(echo()))
	if h := ok(s.Page(bg, ui.Req{}, "s1")).Main.String(); !strings.Contains(h, `id="t-echo_3a1"`) || !strings.Contains(h, `id="t-echo_3a2"`) {
		t.Errorf("echo not folded over the history: %s", h)
	}
	remove()
	if h := ok(s.Page(bg, ui.Req{}, "s1")).Main.String(); strings.Contains(h, "t-echo") {
		t.Errorf("echo drawn after removal: %s", h)
	}
}

// A definition whose fold fails leaves failed rows with the cause reported;
// after reopening with a corrected version the rows are folded again.
func TestCorrectedDefinitionAfterReopen(t *testing.T) {
	layout := temphome.New(t)
	st := ok(sqlite.OpenHome(bg, layout))
	r := &recorded{st: st, q: query.New(st)}
	cr := cordis.New()
	cr.Loggers().ClearExporters()
	t.Cleanup(cr.Dispose)
	r.h = ok(session.NewService(cr, st, session.Config{}).Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}}))
	r.turns(t)
	if err := r.h.Close(bg); err != nil {
		t.Fatal(err)
	}
	faulty := echo()
	faulty.Version = 1
	faulty.Fold = func(State, event.Event) State { panic("boom") }
	h := ok(r.svc(st, faulty).Page(bg, ui.Req{}, "s1")).Main.String()
	if !strings.Contains(h, `id="t-echo_3a1" class="t-node t-failed"`) || strings.Contains(h, "boom") {
		t.Fatalf("faulty fold drawn as %s", h)
	}
	if len(r.warns) == 0 || !strings.Contains(strings.Join(r.warns, "\n"), "echo fold of turn/start at seq 0: boom") {
		t.Errorf("warnings %q", r.warns)
	}
	if _, rs := rows(t, dbBackend{st}, "s1"); !strings.Contains(string(rs[0].Body), `"cause"`) {
		t.Errorf("failed state keeps no cause: %s", rs[0].Body)
	}
	if err := st.Close(bg); err != nil {
		t.Fatal(err)
	}

	st = ok(sqlite.OpenHome(bg, layout))
	t.Cleanup(func() { _ = st.Close(bg) })
	r = &recorded{st: st, q: query.New(st)}
	fixed := echo()
	fixed.Version = 2
	h = ok(r.svc(st, fixed).Page(bg, ui.Req{}, "s1")).Main.String()
	if strings.Contains(h, "t-failed") || !strings.Contains(h, `id="t-echo_3a1" class="t-node" data-kind="echo" data-seq="0" data-turn="1"><div class="t-turn" data-turn="1" data-reason="completed">`) {
		t.Errorf("corrected definition not refolded: %s", h)
	}
}

// life starts its one node on a user message reading "start ..." and updates
// it on any other; its state is the folded texts.
func life() NodeDef {
	isStart := func(ev event.Event) bool {
		p, err := event.UserMessage.As(ev)
		return err == nil && strings.HasPrefix(text(p.Message), "start")
	}
	return NodeDef{
		Kind:  "life",
		Types: []string{event.UserMessage.Name()},
		Match: func(ev event.Event) (string, Role, bool, bool) {
			if isStart(ev) {
				return "x", Start, false, true
			}
			return "x", Update, false, true
		},
		Fold: func(prev State, ev event.Event) State {
			var texts []string
			if prev != nil {
				texts = decode[[]string](prev)
			} else if !isStart(ev) {
				panic("an update folded before the start")
			}
			p, _ := event.UserMessage.As(ev)
			return encode(append(texts, text(p.Message)))
		},
		View: func(s State, env ui.Req) Node {
			return Node{Shell: viewOf(userView.HTML(env, Drawn{viewOf(usertext.HTML(env, strings.Join(decode[[]string](s), "|"), mask.Masker{}))}))}
		},
	}
}

// An update before the start and a second start are not folded, on the page
// and on the stream alike.
func TestStartAndUpdateLifecycle(t *testing.T) {
	var rec *recorded
	got := agree(t, func(r *recorded, t *testing.T) {
		rec = r
		for i, s := range []string{"update first", "start a", "start b", "update c"} {
			r.user(t, "u"+string(rune('0'+i)), s)
		}
	}, life())
	if !strings.Contains(got, `<article id="t-life_3ax" class="t-node" data-kind="life" data-seq="1" data-turn="0"><div class="t-user">start a|update c</div>`) {
		t.Errorf("life node: %s", got)
	}
	warns := strings.Join(rec.warns, "\n")
	for _, want := range []string{"life:x is updated before its start; not folded (seq 0 of s1)", "life:x starts again; not folded (seq 2 of s1)"} {
		if !strings.Contains(warns, want) {
			t.Errorf("no warning %q in:\n%s", want, warns)
		}
	}
}

// Body is served as of the requesting page's cut, before any page drew the
// node and after the projection moved past that cut.
func TestBodyAsOfCut(t *testing.T) {
	probe := builtins(mask.Masker{})[0]
	probe.Kind = "probe"
	probe.Body = func(s State, _ BodyQuery, env ui.Req) (ui.SafeHTML, error) {
		return turnView.HTML(env, decode[turnData](s))
	}
	r := record(t)
	r.append(t)(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	s := r.svc(r.st, probe)
	if h, err := s.Body(bg, ui.Req{}, "s1", "probe:1", "", 0, 1); err != nil || h.String() != `<div class="t-turn" data-turn="1"></div>` {
		t.Fatalf("first access: %q, %v", h, err)
	}
	older := ok(s.Page(bg, ui.Req{}, "s1"))
	r.append(t)(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonCompleted}}))
	newer := ok(s.Page(bg, ui.Req{}, "s1"))
	if h, err := s.Body(bg, ui.Req{}, "s1", "probe:1", "", 0, older.Cursor); err != nil || strings.Contains(h.String(), "data-reason") {
		t.Errorf("older page's body: %q, %v", h, err)
	}
	if h, err := s.Body(bg, ui.Req{}, "s1", "probe:1", "", 0, newer.Cursor); err != nil || !strings.Contains(h.String(), `data-reason="completed"`) {
		t.Errorf("newer page's body: %q, %v", h, err)
	}
	if _, err := s.Body(bg, ui.Req{}, "s1", "probe:1", "", 0, 0); err == nil {
		t.Error("a body before the node's start")
	}
}

// A rebuild landing between a read's fold and the read itself (another writer
// of the projection, folding with other definitions, resets it) is not served:
// the read sees the cut name other definitions and folds and reads again, so
// the page is whole and its cursor the head, on both backends.
func TestRebuildBetweenFoldAndRead(t *testing.T) {
	for _, onDB := range []bool{false, true} {
		r := record(t)
		r.turns(t)
		var s *Service
		var b backend
		if onDB {
			s, b = r.svc(r.st), dbBackend{r.st}
		} else {
			s = r.svc(nil)
			b = s.mem
		}
		want := ok(s.Page(bg, ui.Req{}, "s1"))
		resets := 0
		s.beforeRead = func(sid string) {
			if resets > 0 {
				return
			}
			resets++
			at, _ := rows(t, b, sid)
			if err := b.reset(bg, sid, at, `"other"@0`); err != nil {
				t.Fatal(err)
			}
		}
		for name, read := range map[string]func() string{
			"page":    func() string { return ok(s.Page(bg, ui.Req{}, "s1")).Main.String() },
			"history": func() string { return ok(s.History(bg, ui.Req{}, "s1", Window{Mode: At, Limit: 10})).String() },
		} {
			resets = 0
			got := read()
			if resets != 1 {
				t.Fatalf("db=%v %s: hook ran %d times", onDB, name, resets)
			}
			if n := len(ids(got)); n != 5 {
				t.Errorf("db=%v %s: %d nodes after a concurrent rebuild:\n%s", onDB, name, n, got)
			}
			if name == "page" && got != want.Main.String() {
				t.Errorf("db=%v: page after a concurrent rebuild\n%s\nwant\n%s", onDB, got, want.Main)
			}
		}
		resets = 0
		if at, rs := rows(t, b, "s1"); at.Next != want.Cursor || len(rs) != 5 {
			t.Errorf("db=%v: projection left at %+v with %d rows", onDB, at, len(rs))
		}
	}
}

// A kind registered while a page is between its fold and its read neither
// empties that page nor is lost: the concurrent page waits for the session
// and draws the new kind over the whole history.
func TestRegistrationDuringRead(t *testing.T) {
	r := record(t)
	r.turns(t)
	s := r.svc(r.st)
	other := make(chan string, 1)
	released := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-released:
		case <-time.After(5 * time.Second):
			t.Error("goroutine not released: the concurrent page did not return")
		}
	})
	s.beforeRead = func(string) {
		s.beforeRead = nil
		ok(s.Define(echo()))
		started := make(chan struct{})
		go func() {
			defer close(released)
			close(started)
			p, err := s.Page(bg, ui.Req{}, "s1")
			if err != nil {
				other <- err.Error()
				return
			}
			other <- p.Main.String()
		}()
		<-started
		// The concurrent page waits for the session this page holds: it cannot
		// return within the window.
		select {
		case h := <-other:
			t.Errorf("the concurrent page returned while the session was held:\n%s", h)
			other <- h
		case <-time.After(20 * time.Millisecond):
		}
	}
	first := ok(s.Page(bg, ui.Req{}, "s1"))
	if first.Cursor != 6 || len(ids(first.Main.String())) != 5 {
		t.Errorf("page during a registration: cursor %d\n%s", first.Cursor, first.Main)
	}
	if h := <-other; len(ids(h)) != 7 || !strings.Contains(h, `id="t-echo_3a1"`) {
		t.Errorf("concurrent page after the registration:\n%s", h)
	}
}

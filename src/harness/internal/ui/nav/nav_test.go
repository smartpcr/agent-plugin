package nav_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// The row status keeps its precedence: a pending interaction outranks a running
// turn, which outranks unread records (TC-13a).
func TestStatusPrecedence(t *testing.T) {
	for _, c := range []struct {
		f    nav.Facts
		want nav.Status
	}{
		{nav.Facts{Pending: true, Running: true, Unread: true}, nav.Pending},
		{nav.Facts{Running: true, Unread: true}, nav.Running},
		{nav.Facts{Unread: true}, nav.Unread},
		{nav.Facts{Pending: true, Unread: true}, nav.Pending},
		{nav.Facts{Pending: true}, nav.Pending},
		{nav.Facts{}, nav.Idle},
	} {
		if got := nav.StatusOf(c.f); got != c.want {
			t.Errorf("StatusOf(%+v) = %q, want %q", c.f, got, c.want)
		}
	}
}

// list is a fake session list whose facts a test changes.
type list struct {
	mu      sync.Mutex
	listing query.Listing
	running map[session.ID]bool
	pending []session.ID
}

// ListByProject returns a listing the caller owns, as query.Service's does (it
// builds each one afresh): its groups and sessions are copies, so a test that
// changes l.listing under l.mu does not race Watch reading the last listing.
func (l *list) ListByProject(context.Context, query.ListOptions) (query.Listing, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.listing
	out.Groups = make([]query.Group, len(l.listing.Groups))
	for i, g := range l.listing.Groups {
		g.Sessions = slices.Clone(g.Sessions)
		out.Groups[i] = g
	}
	return out, nil
}

func (l *list) isRunning(sid session.ID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running[sid]
}

func (l *list) pendingAll() []session.ID {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]session.ID(nil), l.pending...)
}

// reads are in-memory reading records: the last seq read per principal and session.
type reads struct {
	mu   sync.Mutex
	seq  map[string]event.Seq
	subs []func()
}

func newReads() *reads { return &reads{seq: map[string]event.Seq{}} }

func (r *reads) Unread(who string, sid session.ID, head event.Seq) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.seq[who+"\n"+string(sid)]
	return head > 0 && (!ok || head-1 > s)
}

func (r *reads) Opened(_ context.Context, who string, sid session.ID, seq event.Seq) error {
	r.mu.Lock()
	r.seq[who+"\n"+string(sid)] = seq
	subs := append([]func(){}, r.subs...)
	r.mu.Unlock()
	for _, fn := range subs {
		fn()
	}
	return nil
}

func (r *reads) Subscribe(fn func()) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.subs = append(r.subs, fn)
	return func() {}
}

func (r *reads) get(who string, sid session.ID) (event.Seq, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.seq[who+"\n"+string(sid)]
	return s, ok
}

func entry(id, ws, preview string, events event.Seq) query.Entry {
	return query.Entry{ID: session.ID(id), Workspace: ws, Events: events, Summary: views.ListSummary{Preview: preview}}
}

const owner = "owner:"

// fixture is two workspaces with a pending, a running and an unread session in
// each, the unread ones never opened and the others read to their last record.
func fixture() (*list, *reads) {
	l := &list{
		listing: query.Listing{Groups: []query.Group{
			{Workspace: workspace.Workspace{ID: "w1", Path: "/src/alpha", Title: "alpha"}, Sessions: []query.Entry{
				entry("a1", "w1", "fix the <build>", 4), entry("a2", "w1", "write docs", 6), entry("a3", "w1", "", 2)}},
			{Workspace: workspace.Workspace{ID: "w2", Path: "/src/beta"}, Sessions: []query.Entry{
				entry("b1", "w2", "review & merge", 3), entry("b2", "w2", "整理日志", 8), entry("b3", "w2", "ship it", 5)}},
		}},
		running: map[session.ID]bool{"a1": true, "a2": true, "b2": true},
		pending: []session.ID{"a1", "b1"},
	}
	r := newReads()
	for sid, head := range map[session.ID]event.Seq{"a1": 4, "a2": 6, "b1": 3, "b2": 8} {
		_ = r.Opened(context.Background(), owner, sid, head-1)
	}
	return l, r
}

func newNav(l *list, r *reads, interval time.Duration) *nav.Nav {
	return nav.New(deps(l, r, interval))
}

func markedNav(l *list, r *reads, marks func(context.Context, ui.Req, session.ID) ui.SafeHTML) *nav.Nav {
	d := deps(l, r, 0)
	d.Marks = marks
	return nav.New(d)
}

func deps(l *list, r *reads, interval time.Duration) nav.Deps {
	var n int
	var mu sync.Mutex
	return nav.Deps{
		Sessions: func() (nav.Lister, bool) { return l, true },
		Access:   func() (access.Service, bool) { return access.NewService(nil), true },
		Running:  l.isRunning, Pending: l.pendingAll, Reads: r,
		RequestID: func() string { mu.Lock(); defer mu.Unlock(); n++; return fmt.Sprintf("req-%d", n) },
		Interval:  interval,
	}
}

var ownerReq = ui.Principal{Kind: access.KindOwner}

// A row names its session menu (data-menu) only while "session" has context-menu
// contributions, so with none a right-click keeps the browser's menu.
func TestARowNamesItsMenuOnlyWhenOneIsContributed(t *testing.T) {
	l, r := fixture()
	for _, has := range []bool{false, true} {
		n := nav.New(nav.Deps{
			Sessions: func() (nav.Lister, bool) { return l, true },
			Access:   func() (access.Service, bool) { return access.NewService(nil), true },
			Reads:    r,
			Menus:    func(kind string) bool { return has && kind == "session" },
		})
		h, err := n.Render(context.Background(), ui.Req{Lang: "en", Principal: ownerReq}, shell.Scope{}, ui.SafeHTML{})
		if err != nil {
			t.Fatal(err)
		}
		got := string(h.HTML())
		if want := `<a href="/sessions/a1" data-menu="/sessions/a1/menus/session">`; strings.Contains(got, want) != has {
			t.Errorf("with session menus %v, the row %q present: %v\n%s", has, want, !has, got)
		}
		if !has && strings.Contains(got, "data-menu") {
			t.Errorf("with no session menus a row names a menu:\n%s", got)
		}
		if strings.Contains(got, "<k-context") != has {
			t.Errorf("with session menus %v, the k-context host present: %v\n%s", has, !has, got)
		}
	}
}

// Whether rows offer "Open in" is asked once for the whole list, for the person
// it is drawn for, and each row then loads its own session's items.
func TestOpenInIsAskedOncePerDraw(t *testing.T) {
	l, r := fixture()
	for _, offered := range []bool{false, true} {
		var asked []ui.Principal
		n := nav.New(nav.Deps{
			Sessions: func() (nav.Lister, bool) { return l, true },
			Access:   func() (access.Service, bool) { return access.NewService(nil), true },
			Reads:    r,
			OpenIn:   func(who ui.Principal) bool { asked = append(asked, who); return offered },
		})
		h, err := n.Render(context.Background(), ui.Req{Lang: "en", Principal: ownerReq}, shell.Scope{}, ui.SafeHTML{})
		if err != nil {
			t.Fatal(err)
		}
		if len(asked) != 1 || asked[0] != ownerReq {
			t.Errorf("offered %v: asked for %+v, want the owner once", offered, asked)
		}
		for _, sid := range []string{"a1", "a2", "a3", "b1", "b2", "b3"} {
			if want := `hx-get="/sessions/` + sid + `/open-in"`; strings.Contains(string(h.HTML()), want) != offered {
				t.Errorf("offered %v: the row of %s has %s: %v", offered, sid, want, !offered)
			}
		}
	}
}

// A title that fails to read is logged once per distinct failure, not every
// poll, and its row falls back to the preview; a good read draws the title and
// forgets the failure, so the next one is logged again.
func TestAFailedTitleIsLoggedAndFallsBack(t *testing.T) {
	l, r := fixture()
	var mu sync.Mutex
	var logs []string
	var titleErr error
	n := nav.New(nav.Deps{
		Sessions: func() (nav.Lister, bool) { return l, true },
		Access:   func() (access.Service, bool) { return access.NewService(nil), true },
		Running:  l.isRunning, Pending: l.pendingAll, Reads: r,
		Title: func(_ context.Context, sid session.ID, _ event.Seq) (string, error) {
			if sid != "a2" {
				return "", nil
			}
			mu.Lock()
			defer mu.Unlock()
			if titleErr != nil {
				return "", titleErr
			}
			return "renamed docs", nil
		},
		Log: func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			logs = append(logs, fmt.Sprintf(format, args...))
		},
	})
	draw := func() string {
		t.Helper()
		h, err := n.Render(context.Background(), ui.Req{Lang: "en", Principal: ownerReq}, shell.Scope{}, ui.SafeHTML{})
		if err != nil {
			t.Fatal(err)
		}
		return string(h.HTML())
	}
	logged := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(logs) }
	titleErr = errors.New("disk I/O error")
	for i := 0; i < 3; i++ {
		if got := draw(); !strings.Contains(got, ">write docs</a>") {
			t.Fatalf("a failed title does not fall back to the preview:\n%s", got)
		}
	}
	if got := logged(); len(got) != 1 || !strings.Contains(got[0], "a2") || !strings.Contains(got[0], "disk I/O error") {
		t.Fatalf("three failed reads logged %q, want one naming a2 and the error", got)
	}
	mu.Lock()
	titleErr = nil
	mu.Unlock()
	if got := draw(); !strings.Contains(got, ">renamed docs</a>") {
		t.Fatalf("a good read does not draw the title:\n%s", got)
	}
	mu.Lock()
	titleErr = errors.New("disk I/O error")
	mu.Unlock()
	draw()
	if got := logged(); len(got) != 2 {
		t.Fatalf("a failure after a good read logged %q, want it logged again", got)
	}
}

// #nav-list draws two workspaces with a pending, a running and an unread session
// in each, in English and Chinese, as the committed golden (TC-08g).
func TestListGolden(t *testing.T) {
	// With the mark region declared and nothing contributed to it, the list is
	// the same bytes as with none (P-42 (1)).
	for _, declared := range []bool{false, true} {
		t.Run(fmt.Sprintf("marks=%v", declared), func(t *testing.T) { listGolden(t, declared) })
	}
}

func listGolden(t *testing.T, declared bool) {
	l, r := fixture()
	n := newNav(l, r, 0)
	if declared {
		root := cordis.New()
		t.Cleanup(root.Dispose)
		marks, err := nav.DeclareMarks(root, shell.New())
		if err != nil {
			t.Fatal(err)
		}
		n = markedNav(l, r, marks)
	}
	var b strings.Builder
	for _, lang := range ui.Langs {
		h, err := n.Render(context.Background(), ui.Req{Lang: lang, Principal: ownerReq, FormToken: "form-p1"}, shell.Scope{Session: "a2"}, ui.SafeHTML{})
		if err != nil {
			t.Fatal(err)
		}
		// The column draws inside the shell, which carries #notices.
		if err := kit.Lint(string(h.HTML()) + `<div id="notices"></div>`); err != nil {
			t.Errorf("%s: %v", lang, err)
		}
		fmt.Fprintf(&b, "-- %s --\n%s\n", lang, h.HTML())
	}
	golden.Assert(t, "list", []byte(b.String()))
}

// A principal other than the owner sees no workspace and no session.
func TestListKeepsWhatAccessAllows(t *testing.T) {
	l, r := fixture()
	h, err := newNav(l, r, 0).Render(context.Background(), ui.Req{Lang: "en", Principal: ui.Principal{Kind: "guest", ID: "g"}}, shell.Scope{}, ui.SafeHTML{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(h.HTML()); strings.Contains(got, "nav-row") || strings.Contains(got, "nav-group") {
		t.Errorf("a guest sees %s", got)
	}
}

// wire is an in-memory stream body.
type wire struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *wire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *wire) Flush() error { return nil }

func (w *wire) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

type journal struct{ ch chan event.Record }

func (j journal) Events() <-chan event.Record { return j.ch }
func (j journal) Err() error                  { return nil }
func (j journal) Close()                      {}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-tick.C
	}
}

// never fails t if cond holds at any check during d: a negative window that keeps
// its full length but ends early on a violation.
func never(t *testing.T, d time.Duration, cond func() bool, what string) {
	t.Helper()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(d); ; <-tick.C {
		if cond() {
			t.Fatal(what)
		}
		if time.Now().After(end) {
			return
		}
	}
}

// A session stream records its session read through the last record; a status
// change redraws only that row and a new session the whole list, as view events
// on the open stream.
func TestListFollowsTheStream(t *testing.T) {
	l, r := fixture()
	n := newNav(l, r, 5*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); n.Watch(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	root := testkit.Tree(t)
	hub := stream.New()
	f, err := root.Apply("nav", func(c *cordis.Context) error { return hub.Register(c, n.Source()) })
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	w := &wire{}
	j := journal{make(chan event.Record)}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(access.OwnerPrincipal()).ID(),
		Kind: stream.KindSession, Session: "b3", Journal: j,
		Principal: access.OwnerPrincipal(), Env: ui.Req{Lang: "en"}, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	// Opening the stream delivers no record, so it reads none.
	never(t, 50*time.Millisecond, func() bool { _, ok := r.get(owner, "b3"); return ok },
		"b3 read before a record was delivered")
	if s, ok := r.get(owner, "b3"); ok {
		t.Fatalf("b3 read at %d before a record was delivered", s)
	}
	j.ch <- event.Record{Seq: 4}
	waitFor(t, "b3 read", func() bool { s, ok := r.get(owner, "b3"); return ok && s == 4 })

	// A record the stream has not delivered leaves the current session Unread.
	l.mu.Lock()
	l.listing.Groups[1].Sessions[2].Events = 6
	l.mu.Unlock()
	unread := `<li class="k-row nav-row" id="sess-b3" data-status="unread" hx-swap-oob="true">`
	waitFor(t, "b3 unread", func() bool { return strings.Contains(w.String(), unread) })
	if s, _ := r.get(owner, "b3"); s != 4 {
		t.Fatalf("b3 read at %d, past the record delivered", s)
	}

	l.mu.Lock()
	l.running["b1"] = true
	l.pending = []session.ID{"a1"}
	l.mu.Unlock()
	row := `<li class="k-row nav-row" id="sess-b1" data-status="running" hx-swap-oob="true">`
	waitFor(t, "b1's row", func() bool { return strings.Contains(w.String(), row) })
	if got := w.String(); strings.Contains(got, `id="nav-list" hx-swap-oob`) || strings.Contains(got, `id="sess-a1" data-status`) {
		t.Fatalf("a status change redrew more than its row:\n%s", got)
	}
	if !strings.Contains(w.String(), "event: "+stream.EventView+"\n") {
		t.Fatalf("no view event:\n%s", w.String())
	}

	l.mu.Lock()
	g := &l.listing.Groups[0]
	g.Sessions = append([]query.Entry{entry("a4", "w1", "", 0)}, g.Sessions...)
	l.mu.Unlock()
	waitFor(t, "the new session", func() bool {
		got := w.String()
		i := strings.LastIndex(got, `<div class="nav-list" id="nav-list" hx-swap-oob="true">`)
		return i >= 0 && strings.Contains(got[i:], `id="sess-a4"`)
	})
}

// Pinning a session whose place does not change (b3 keeps its order here)
// still redraws its row, so its menu offers Unpin, and unpinning offers Pin
// again: the row's menu is part of what a redraw compares.
func TestAPinChangeRedrawsTheRowMenu(t *testing.T) {
	l, r := fixture()
	n := newNav(l, r, 5*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); n.Watch(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	root := testkit.Tree(t)
	hub := stream.New()
	f, err := root.Apply("nav", func(c *cordis.Context) error { return hub.Register(c, n.Source()) })
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	w := &wire{}
	c, err := hub.Connect(context.Background(), stream.Request{Tab: hub.NewTab(access.OwnerPrincipal()).ID(),
		Kind: stream.KindSession, Session: "a1", Journal: journal{make(chan event.Record)},
		Principal: access.OwnerPrincipal(), Env: ui.Req{Lang: "en"}, Writer: w})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	pin := func(on bool) {
		l.mu.Lock()
		l.listing.Groups[1].Sessions[2].Flags.Pinned = on
		l.mu.Unlock()
	}
	row := `<li class="k-row nav-row" id="sess-b3" data-status="unread" hx-swap-oob="true">`
	lastRow := func() string {
		got := w.String()
		i := strings.LastIndex(got, row)
		if i < 0 {
			return ""
		}
		return got[i:]
	}
	pin(true)
	waitFor(t, "b3's row offering Unpin", func() bool { return strings.Contains(lastRow(), `hx-delete="/sessions/b3/pin"`) })
	pin(false)
	waitFor(t, "b3's row offering Pin", func() bool { return strings.Contains(lastRow(), `hx-put="/sessions/b3/pin"`) })

	// b3's neighbour b2 is not redrawn by b3's pin, so its move forms are read
	// when its menu opens: none down while b3 is pinned, one once it is not.
	s := serveFind(t, n, access.NewService(nil), access.OwnerPrincipal)
	down := `id="sess-b2-down"`
	pin(true)
	waitFor(t, "b2 unable to move below the pinned b3", func() bool { return !strings.Contains(s.get(t, "/nav/moves?sid=b2"), down) })
	if got := s.get(t, "/nav/moves?sid=b2"); !strings.Contains(got, `id="sess-b2-up"`) {
		t.Fatalf("b2 cannot move up past b1:\n%s", got)
	}
	pin(false)
	waitFor(t, "b2 able to move below the unpinned b3", func() bool { return strings.Contains(s.get(t, "/nav/moves?sid=b2"), down) })
	if strings.Contains(w.String(), `name="ids"`) {
		t.Fatal("a streamed row carries move forms, which go stale when a neighbour changes")
	}
}

// bytesPerRun is the bytes fn allocates, averaged over runs after a warm-up.
func bytesPerRun(runs int, fn func()) float64 {
	fn()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := 0; i < runs; i++ {
		fn()
	}
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(runs)
}

// group is one workspace of n sessions, every other one pinned in a block
// before the rest.
func group(n int) *list {
	g := query.Group{Workspace: workspace.Workspace{ID: "w1", Path: "/src/alpha", Title: "alpha"}}
	for i := 0; i < n; i++ {
		e := entry(fmt.Sprintf("s%05d", i), "w1", "a session", 3)
		e.Flags.Pinned = i < n/2
		g.Sessions = append(g.Sessions, e)
	}
	return &list{listing: query.Listing{Groups: []query.Group{g}}}
}

// The list and a find over it cost in proportion to the group, not its square:
// no row carries the group's order (its move forms are read on opening), and
// one row's move forms carry the order once per direction.
func TestTheListAndFindStayLinearInTheGroup(t *testing.T) {
	render := func(n int) (string, float64, float64) {
		nv := newNav(group(n), newReads(), time.Hour)
		rq := ui.Req{Lang: "en", Principal: ownerReq}
		var html string
		draw := bytesPerRun(3, func() {
			h, err := nv.Render(context.Background(), rq, shell.Scope{}, ui.SafeHTML{})
			if err != nil {
				t.Fatal(err)
			}
			html = string(h.HTML())
		})
		s := serveFind(t, nv, access.NewService(nil), access.OwnerPrincipal)
		find := bytesPerRun(3, func() { s.get(t, "/nav/find?q=zzz") })
		return html, draw, find
	}
	small, drawSmall, findSmall := render(500)
	large, drawLarge, findLarge := render(1000)
	if strings.Contains(large, `name="ids"`) {
		t.Fatal("the list draws move forms per row")
	}
	if r := float64(len(large)) / float64(len(small)); r > 2.2 {
		t.Errorf("doubling the group grew the list %.2fx", r)
	}
	if r := drawLarge / drawSmall; r > 2.5 {
		t.Errorf("doubling the group grew the bytes the list allocates %.2fx (%.0f -> %.0f)", r, drawSmall, drawLarge)
	}
	if r := findLarge / findSmall; r > 2.5 {
		t.Errorf("doubling the group grew the bytes a find allocates %.2fx (%.0f -> %.0f)", r, findSmall, findLarge)
	}
	nv := newNav(group(1000), newReads(), time.Hour)
	moves := serveFind(t, nv, access.NewService(nil), access.OwnerPrincipal).get(t, "/nav/moves?sid=s00700")
	if c := strings.Count(moves, `name="ids"`); c != 2000 {
		t.Fatalf("a row's moves carry %d ids, want the order once per direction (2000)", c)
	}
	edge := serveFind(t, nv, access.NewService(nil), access.OwnerPrincipal).get(t, "/nav/moves?sid=s00499")
	if strings.Count(edge, `name="ids"`) != 1000 || strings.Contains(edge, "-down") {
		t.Fatalf("the last pinned row may move only up, within the pins:\n%.400s", edge)
	}
}

// A running row carries the spinner; a row in any other status does not.
func TestTheRunningRowSpins(t *testing.T) {
	l, r := fixture()
	l.pending = nil
	n := newNav(l, r, time.Hour)
	html, err := n.Render(context.Background(), ui.Req{Lang: "en", Principal: ownerReq}, shell.Scope{}, ui.SafeHTML{})
	if err != nil {
		t.Fatal(err)
	}
	got := string(html.HTML())
	for _, sid := range []string{"a1", "a2", "b2"} {
		if !regexp.MustCompile(`id="sess-` + sid + `" data-status="running"><a [^>]*>[^<]*</a> <span class="nav-spinner" aria-hidden="true"></span>`).MatchString(got) {
			t.Errorf("running %s has no spinner:\n%s", sid, got)
		}
	}
	if strings.Count(got, "nav-spinner") != 3 {
		t.Errorf("%d spinners, want 3 (only the running rows):\n%s", strings.Count(got, "nav-spinner"), got)
	}
}

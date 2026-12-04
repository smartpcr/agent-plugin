//go:build scenario

package nav_test

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/workspaces"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/theme"
)

// In a real Chromium, the nav's "new session" refused (no conversation commands
// are loaded) shows its notice in #notices: stream.js lets htmx swap the
// retargeted error answer it would otherwise drop.
func TestARefusedNewSessionShowsItsNoticeInABrowser(t *testing.T) {
	s := serveSite(t)
	b := scenario.OpenBrowser(t, filepath.Join(t.TempDir(), "profile"))
	if err := b.Navigate(s.srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`form.nav-new button`); err != nil {
		t.Fatal(err)
	}
	before, err := scenario.Eval[int](b, `document.getElementById('notices').children.length`)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Click(`form.nav-new button`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var evalErr error
	if err := scenario.Poll(ctx, func() bool {
		n, err := scenario.Eval[int](b, `document.getElementById('notices').children.length`)
		evalErr = err
		return err != nil || n > before
	}); err != nil {
		t.Fatalf("no notice in #notices after the refused submission; evidence %+v", b.Evidence())
	}
	if evalErr != nil {
		t.Fatal(evalErr)
	}
	text, err := scenario.Eval[string](b, `document.getElementById('notices').textContent`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(text) == "" {
		t.Fatal("the notice is empty")
	}
}

// agents is a fake agent registry whose running sessions a test sets.
type agents struct {
	agent.Registry
	mu      sync.Mutex
	running map[session.ID]bool
}

type runningAgent struct{ agent.Agent }

func (runningAgent) Status() agent.Status { return agent.StatusRunning }

func (a *agents) Get(id session.ID) (agent.Agent, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running[id] {
		return runningAgent{}, true
	}
	return nil, false
}

func (a *agents) set(id session.ID, on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.running[id] = on
}

// rowState is a sidebar row as the browser draws it.
type rowState struct {
	Status  string `json:"status"`
	Spinner bool   `json:"spinner"`
	Spin    string `json:"spin"`
	// Drawn is the spinner styled as the ring; Still is the browser asking
	// for reduced motion, under which the ring does not turn.
	Drawn bool `json:"drawn"`
	Still bool `json:"still"`
}

// spinning is a row drawn running with its ring, turning unless the browser
// asks for reduced motion.
func (r rowState) spinning() bool {
	want := "nav-spin"
	if r.Still {
		want = "none"
	}
	return r.Status == "running" && r.Spinner && r.Drawn && r.Spin == want
}

// In a real Chromium, two sessions run beside the open one: both rows spin.
// One finishes its turn (its agent stops and its log gains the answer): over
// the page's stream its row turns unread and stops spinning, while the other
// keeps running and spinning (implementation-plan 42.2).
func TestSidebarStateFollowsARunFinishingInABrowser(t *testing.T) {
	s := serveSite(t)
	bg := context.Background()
	fake := &agents{running: map[session.ID]bool{}}
	handles := map[session.ID]session.Handle{}
	for _, id := range []session.ID{"s2", "s3"} {
		h, err := s.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: string(id), Cwd: s.ws.Path}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close(bg) })
		appendRecord(t, h, 0)
		fake.set(id, true)
		handles[id] = h
	}
	// The product's stylesheet, as ui.theme links it, so the spinner is drawn
	// as styled.
	f, err := s.root.Apply("agents", func(ctx *cordis.Context) error {
		if err := s.shell.Declare(ctx, shell.Region{Name: shell.RegionHead, Kind: shell.List}); err != nil {
			return err
		}
		if err := s.shell.Contribute(ctx, shell.Contribution{Region: shell.RegionHead, ID: "theme.stylesheet",
			Render: func(_ context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
				return theme.Head(rq)
			}}); err != nil {
			return err
		}
		_, err := agent.Agents.Provide(ctx, fake)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	b := scenario.OpenBrowser(t, filepath.Join(t.TempDir(), "profile"))
	if err := b.Navigate(s.srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	row := func(id string) (rowState, error) {
		return scenario.Eval[rowState](b, `(() => { const r = document.getElementById('sess-`+id+`');
			if (!r) return {status: '', spinner: false, spin: '', drawn: false, still: false};
			const sp = r.querySelector('.nav-spinner');
			return {status: r.dataset.status || '', spinner: !!sp, spin: sp ? getComputedStyle(sp).animationName : '', drawn: !!sp && getComputedStyle(sp).display === 'inline-block' && getComputedStyle(sp).borderTopStyle === 'solid',
			still: matchMedia('(prefers-reduced-motion: reduce)').matches}; })()`)
	}
	wait := func(what string, cond func() bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		if err := scenario.Poll(ctx, cond); err != nil {
			a, _ := row("s2")
			c, _ := row("s3")
			t.Fatalf("%s: never (s2 %+v, s3 %+v); evidence %+v", what, a, c, b.Evidence())
		}
	}
	wait("s2 and s3 drawn running, spinning", func() bool {
		a, err1 := row("s2")
		c, err2 := row("s3")
		return err1 == nil && err2 == nil && a.spinning() && c.spinning()
	})
	wait("the page's stream live", func() bool {
		st, err := scenario.Eval[string](b, `document.getElementById('ui-state').dataset.state || ''`)
		return err == nil && st == "live"
	})
	fake.set("s2", false)
	appendRecord(t, handles["s2"], 1)
	wait("s2 unread without a spinner", func() bool {
		a, err := row("s2")
		return err == nil && a.Status == "unread" && !a.Spinner
	})
	if c, err := row("s3"); err != nil || !c.spinning() {
		t.Fatalf("s3 after s2 finished = %+v %v, want still running with its spinner", c, err)
	}
}

// In a real Chromium, every action in a row's menu reaches its route: opening
// the menu loads the move forms, and rename, fork, pin, move and delete each
// send their request (no htmx:targetError from an inherited target), the move
// reordering the workspace (DH-D-UISIDE-2).
func TestTheRowMenuActionsSendTheirRequestsInABrowser(t *testing.T) {
	s := serveSite(t)
	bg := context.Background()
	h2, err := s.svc.Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s2", Cwd: s.ws.Path}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h2.Close(bg) })
	appendRecord(t, h2, 0)
	for _, id := range []session.ID{"s1", "s2"} {
		if err := s.reg.Attach(bg, s.ws.ID, id); err != nil {
			t.Fatal(err)
		}
	}
	f, err := s.root.Apply("workspaces", func(c *cordis.Context) error {
		_, err := s.routes.Handle(c, workspaces.Routes(workspaces.Deps{
			Workspaces: func(context.Context) (*workspace.Registry, error) { return s.reg, nil },
		})...)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	rows := regexp.MustCompile(`<li class="k-row nav-row[^"]*" id="sess-(s[12])"`)
	order := func() string {
		var ids []string
		for _, m := range rows.FindAllStringSubmatch(s.get(t, "/sessions/s1"), -1) {
			ids = append(ids, m[1])
		}
		return strings.Join(ids, " ")
	}
	b := scenario.OpenBrowser(t, filepath.Join(t.TempDir(), "profile"))
	wait := func(what string, cond func() bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		if err := scenario.Poll(ctx, cond); err != nil {
			t.Fatalf("%s: never; evidence %+v", what, b.Evidence())
		}
	}
	var before string
	wait("both rows listed", func() bool { before = order(); return len(strings.Fields(before)) == 2 })
	first, second := strings.Fields(before)[0], strings.Fields(before)[1]
	if err := b.Navigate(s.srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`#sess-` + first + `-menu summary`); err != nil {
		t.Fatal(err)
	}
	if _, err := scenario.Eval[bool](b, `(() => { window.seen = []; window.errs = []; window.confirm = () => true;
		document.addEventListener('htmx:beforeRequest', e => seen.push('send ' + e.detail.elt.id));
		document.addEventListener('htmx:afterRequest', e => seen.push('done ' + e.detail.elt.id + ' ' + e.detail.xhr.status));
		document.addEventListener('htmx:targetError', e => errs.push(e.target.id || e.target.tagName));
		return true; })()`); err != nil {
		t.Fatal(err)
	}
	seen := func() []string {
		v, _ := scenario.Eval[[]string](b, `window.seen || []`)
		return v
	}
	sent := func(id string) bool {
		for _, e := range seen() {
			if strings.HasPrefix(e, "done "+id+" ") {
				return true
			}
		}
		return false
	}
	// act clicks a menu action and waits for its answer, then for its redraw
	// (settled) to land, so the next click is not on a row the stream replaces.
	act := func(row, form string, settled func() bool) {
		t.Helper()
		if _, err := scenario.Eval[bool](b, `(() => { const d = document.getElementById('sess-`+row+`-menu'); if (!d.open) d.querySelector('summary').click(); return true; })()`); err != nil {
			t.Fatal(err)
		}
		sel := `#sess-` + row + `-` + form + ` button`
		if err := b.WaitVisible(sel); err != nil {
			t.Fatalf("%s: %v; seen %v", sel, err, seen())
		}
		// A person clicks once htmx has taken the form over (initHash), not in
		// the instant after the move forms are swapped in.
		wait(form+" of "+row+" processed by htmx", func() bool {
			ok, err := scenario.Eval[bool](b, `!!(document.getElementById('sess-`+row+`-`+form+`') || {})['htmx-internal-data']?.initHash`)
			return err == nil && ok
		})
		if err := b.Click(sel); err != nil {
			t.Fatal(err)
		}
		wait("the "+form+" request of "+row+" answered (seen "+strings.Join(seen(), ", ")+")", func() bool { return sent("sess-" + row + "-" + form) })
		if settled != nil {
			wait("the page redrawn after "+form+" of "+row, settled)
		}
	}
	dom := func(js string) bool {
		ok, err := scenario.Eval[bool](b, js)
		return err == nil && ok
	}
	act(first, "down", func() bool {
		return order() == second+" "+first && dom(`[...document.querySelectorAll('#nav-list .nav-row')].map(r => r.id).join(' ') === 'sess-`+second+` sess-`+first+`'`)
	})
	// Rename, fork and delete answer 503 here (no resumer): what matters is
	// that htmx sent them to their routes.
	act(first, "rename", nil)
	act(first, "fork", nil)
	act(first, "pin", func() bool {
		return dom(`document.getElementById('sess-` + first + `-pin')?.hasAttribute('hx-delete') === true`)
	})
	act(second, "delete", nil)
	if errs, err := scenario.Eval[[]string](b, `window.errs`); err != nil || len(errs) != 0 {
		t.Fatalf("htmx target errors %v %v; seen %v", errs, err, seen())
	}
	for _, e := range seen() {
		for _, form := range []string{"down", "pin"} {
			if strings.HasPrefix(e, "done sess-"+first+"-"+form+" ") && !strings.HasPrefix(e, "done sess-"+first+"-"+form+" 2") {
				t.Fatalf("the %s answered %s; seen %v", form, e, seen())
			}
		}
	}
}

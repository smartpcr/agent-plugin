//go:build scenario

package web

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session appends the binding and the worktree the panel draws to the lane's seeded session
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session/event types the two records
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session/store/sqlite opens the home's database before the host starts
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/storage/home names the seeded home
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/stubforge is the stand-in gh the host runs, whose answers and call log the lane reads
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubforge"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/x/forge/bind is the binding record the lane's session holds
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge/bind"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/x/worktree is the worktree record the lane's session holds
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// laneForgeInsert mounts what x.forge.yml turns on, and the worktree service
// whose controls the panel draws, all with their shipped defaults.
const laneForgeInsert = "    - id: x.forge.registry\n      name: x.forge.registry\n" +
	"    - id: x.forge.github\n      name: x.forge.github\n" +
	"    - id: x.forge.gitlab\n      name: x.forge.gitlab\n" +
	"    - id: x.forge.bind\n      name: x.forge.bind\n" +
	"    - id: x.forge.ui\n      name: x.forge.ui\n" +
	"    - id: x.worktree.service\n      name: x.worktree.service\n"

// lanePullRequest is gh's answer for the bound pull request, open, its one
// check in the given state.
func lanePullRequest(status, conclusion string) []stubforge.Reply {
	return []stubforge.Reply{{Verb: "auth status"}, {Verb: "pr view", Stdout: `{"title":"Add the lane","state":"OPEN","isDraft":false,"reviewDecision":"APPROVED",` +
		`"mergeable":"MERGEABLE","additions":12,"deletions":3,"statusCheckRollup":[{"status":"` + status + `","conclusion":"` + conclusion + `"}],"closingIssuesReferences":[]}`}}
}

// seedLaneForge records a bound pull request and an entered worktree in the
// lane's session.
func seedLaneForge(t *testing.T, root, wd string) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.OpenHome(ctx, home.New(root))
	if err != nil {
		t.Fatalf("open storage.db: %v", err)
	}
	defer func() {
		if err := st.Close(ctx); err != nil {
			t.Errorf("close storage.db: %v", err)
		}
	}()
	r := cordis.New()
	r.Loggers().ClearExporters()
	defer r.Dispose()
	h, _, err := session.NewService(r, st, session.Config{}).Open(ctx, nil, laneSession, session.OpenOptions{})
	if err != nil {
		t.Fatalf("open %s: %v", laneSession, err)
	}
	bound, err := bind.Type.Draft(bind.Payload{Action: bind.Tracked, URL: "https://github.com/o/r/pull/7"})
	if err != nil {
		t.Fatal(err)
	}
	entered, err := worktree.EnteredType.Draft(worktree.Payload{Session: laneSession, Path: wd, Branch: "dsh-lane", Base: "abc", Repository: filepath.Dir(wd)})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []event.Draft{bound, entered} {
		if _, err := h.Append(ctx, d); err != nil {
			t.Fatalf("record the binding and the worktree: %v", err)
		}
	}
	if err := h.Close(ctx); err != nil {
		t.Fatalf("close the session: %v", err)
	}
}

// TestLaneForgePanelUpdatesWithoutReload is M5-TC-29's browser part: the forge
// panel of a session bound to a pull request turns from pending to passing on
// the same document after the owner presses Refresh, from a gh pr view the
// press or the shipped polling started, with the worktree's controls beside it
// and one request that is no GET but theirs: the press.
func TestLaneForgePanelUpdatesWithoutReload(t *testing.T) {
	stub := stubforge.Install(t)
	stub.Script("gh", lanePullRequest("IN_PROGRESS", "")...)
	stub.UsePath(t)
	r := startLaneEdits(t, laneForgeInsert, "", seedLaneForge, nil)
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	r.waitFor(t, "the page ready", laneReady+`true`)
	if err := r.b.Click("#session-panel-toggle"); err != nil {
		t.Fatalf("open the session panel: %v", err)
	}
	card := func(checks string) string {
		return `(() => { const c = document.querySelector('#sp-forge .fg-card'); return c?.dataset.checks === '` + checks + `' && c.offsetParent !== null && c.querySelector('.fg-checks')?.innerText.trim() === 'Checks ` + checks + `'; })()`
	}
	views := func(since time.Time) int {
		n := 0
		for _, c := range stub.Calls() {
			if c.Program == "gh" && strings.HasPrefix(strings.Join(c.Args, " "), "pr view") && !c.At.Before(since) {
				n++
			}
		}
		return n
	}
	r.waitFor(t, "the card with pending checks", card("pending"))
	if views(time.Time{}) == 0 {
		t.Fatalf("the card reads pending, but gh pr view never ran: %+v", stub.Calls())
	}
	r.keep(t)

	stub.Script("gh", lanePullRequest("COMPLETED", "SUCCESS")...)
	switched := time.Now()
	if err := r.b.Click("#forge-refresh"); err != nil {
		t.Fatalf("press the refresh control: %v", err)
	}
	// One active poll (30 s) when the throttle drops the press, and 15 s for the
	// CLI run and its delivery to the page.
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	var last error
	if err := scenario.Poll(ctx, func() bool {
		ok, err := scenario.Eval[bool](r.b, card("passing"))
		last = err
		return err == nil && ok
	}); err != nil {
		t.Fatalf("45 s after the press the card does not read passing (%v); gh ran %+v", last, stub.Calls())
	}
	t.Logf("passing %s after the press", time.Since(switched).Round(time.Millisecond))
	if views(switched) == 0 {
		t.Errorf("no gh pr view started after the switch: %+v", stub.Calls())
	}
	r.kept(t, "the status update")
	if ok, err := scenario.Eval[bool](r.b, `(() => { const w = document.querySelector('#forge-worktree'), b = w?.querySelector('#forge-worktree-leave'); `+
		`return w?.querySelector('[data-worktree]')?.textContent.includes('dsh-lane') && b != null && b.offsetParent !== null; })()`); err != nil || !ok {
		t.Errorf("the panel does not show the bound worktree's controls (%v)", err)
	}

	ev := r.b.Evidence()
	controls := []string{"/sessions/" + laneSession + "/worktree", "/sessions/" + laneSession + "/worktree/leave", "/sessions/" + laneSession + "/worktree/restore"}
	presses := 0
	for _, q := range ev.Requests {
		u, err := url.Parse(q.URL)
		switch {
		case q.Method == http.MethodGet || err == nil && slices.Contains(controls, u.Path):
		case err == nil && q.Method == http.MethodPost && u.Path == "/sessions/"+laneSession+"/forge/refresh":
			presses++
		default:
			t.Errorf("the page sent %s %s", q.Method, q.URL)
		}
	}
	if presses != 1 {
		t.Errorf("the page sent %d refresh requests, want the one press", presses)
	}
	if len(ev.ConsoleErrors) != 0 || len(ev.Violations) != 0 {
		t.Errorf("console errors %q, policy violations %+v", ev.ConsoleErrors, ev.Violations)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

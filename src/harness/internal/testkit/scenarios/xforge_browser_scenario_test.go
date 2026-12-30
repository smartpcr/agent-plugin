//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport the pages are driven through the kit's CDP browser driver, as in host_browser_test.go
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// xfNoModel requires the turn of evs to have ended blocked for a reason that
// holds why, before any request to the model.
func xfNoModel(t *testing.T, step, why string, evs []protocol.Event) {
	t.Helper()
	end := ofType(evs, "turn/end")
	if kind := turnEnd(t, evs).Reason.Kind; kind != "blocked" || !strings.Contains(string(end[0].Data), why) {
		t.Fatalf("%s: the turn ended %s; want it blocked because %q", step, end[0].Data, why)
	}
	if asked := ofType(evs, "assistant/attempt", "assistant/message"); len(asked) != 0 {
		t.Errorf("%s: the blocked turn asked the model %d times", step, len(asked))
	}
	t.Logf("evidence: DH-E-XFORGE-4 %s: %s", step, end[0].Data)
}

// xfPress presses the control at sel of b's session page once, where ready holds. A
// redraw closes the session panel and draws its forms new, so opening the panel,
// finding the control, setting what it sends and pressing it are one evaluation.
func xfPress(t *testing.T, b *browser.Browser, step, sel, ready string) {
	t.Helper()
	tcWait(t, b, step+": the live page", tcComposerReady)
	once := browser.PressControl(sel, ready)
	if !uisetPoll(t, time.Minute, func() bool {
		ok, err := browser.Eval[bool](b, once)
		return err == nil && ok
	}) {
		page, _ := browser.Eval[string](b, browser.PressState)
		t.Fatalf("%s: %s was not pressed within a minute; the page: %s", step, sel, page)
	}
}

// xfNamed is the ready that has the create form send name.
func xfNamed(name string) string {
	return `(b.form.elements.name.value = ` + jsString(name) + `) === ` + jsString(name) + ` && new FormData(b.form).get('name') === ` + jsString(name)
}

// TestSessionStartsInAWorktreeFromTheBrowser is the DH-E-XFORGE-4 scenario
// (areas/x-forge-worktree.md; impl.md step 54.7; DH-D-XFORGE-6).
//
// Given Chrome, the signed-in Claude Code route, a repository with a branch
// "taken" and the branch "dsh-taken" that a worktree named "taken" would make,
// and the built dsh web host with x.worktree and x.forge mounted;
// When the owner creates a worktree named "taken" from the session's panel and
// sends a prompt; presses Retry on the failed card; creates another with the name
// field emptied, which generates one, and sends a second; removes that checkout by hand and sends a third; and presses Restore
// and sends a fourth;
// Then the first turn ends blocked with the reason and asks no model; the retry is
// refused for the same reason and makes nothing; the second
// writes its file in the new checkout, not in the project, and the session's row
// shows the worktree glyph; the third ends blocked while the panel offers Restore,
// and writes nothing in the project; the fourth works in the restored checkout.
//
// The card's Retry repeats the refused request, name included, so a generated name
// goes through the create form, which a failed creation leaves open.
//
// Cleanup: the checkout and its branch are removed, after which git worktree list
// and the branches equal those from before.
//
//dsh:scenario DH-E-XFORGE-4
func TestSessionStartsInAWorktreeFromTheBrowser(t *testing.T) {
	scenario.Run(t, "DH-E-XFORGE-4", scenario.Needs{
		OS: []string{"linux", "windows"}, Deadline: 30 * time.Minute, Bin: true, Env: []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL"}, Programs: []string{"git", "claude"},
	}, func(s *scenario.S) {
		c := m5Chromium(t, s)
		repo := filepath.Join(s.Workspace, "browser")
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		scratchRepo(t, repo)
		git(t, repo, "branch", "taken")
		git(t, repo, "branch", "dsh-taken")
		xfRepos(t, s.Cleanup, repo)
		xfVersions(t, "git", "git", "Claude Code", "claude")
		xfPrepare(t, s, s.Home, repo)

		model := claudeCodeRoute.model(t)
		r := &attachRig{t: t, s: s, c: c}
		r.host = uisetWeb(t, s.Home, []string{"DSH_HOME=" + s.Home}, s.Bin, writeLayer(t, s19NoOpen+xfEntries+
			"- id: preset.standard\n  merge:\n    children:\n      fs.tools: {config: {applyPatch: true}}\n- insert:\n    - {id: claude, name: llm.claude-code}\n"+
			"- id: host.conversation\n  merge:\n    route: "+claudeCodeRoute.ID+"\n    models: ["+model+"]\n"))
		s.Cleanup(r.host.stop)
		r.origin = c.signIn(t, r.host.link)
		t.Logf("evidence: versions: Chromium %s", s19Version(t, c.active(t)))
		if err := c.active(t).Viewport(1440, 900); err != nil {
			t.Fatal(err)
		}
		sid := c.newSessionOn(t, r.origin, repo, claudeCodeRoute.ID, model)

		write := func(name string) string {
			return "Create a new file named " + name + " in your working directory, with the single line: written by the session. Give the file tool that relative name. Do nothing else."
		}
		wrote := func(step, name, checkout string) {
			t.Helper()
			if !xcExists(filepath.Join(checkout, name)) || xcExists(filepath.Join(repo, name)) {
				t.Errorf("%s: %s is in the checkout: %v, in the project: %v; want the checkout only", step, name, xcExists(filepath.Join(checkout, name)), xcExists(filepath.Join(repo, name)))
			}
		}

		last := r.fill(sid, "taken", write("first.txt"))
		b := c.active(t)
		xfPress(t, b, "taken", "#forge-worktree-create", xfNamed("taken"))
		// The creation holds the agent from here on; a prompt before it would start a turn.
		uisetAwait(t, b, 3*time.Minute, "the creation begun or refused", `document.querySelector('#forge-worktree-op') && !document.querySelector('#forge-worktree-op').hidden`)
		evs, _ := r.send(sid, "taken", last)
		xfNoModel(t, "taken", "could not be created", evs)
		if refused, _ := xfCheckout(repo, "taken"); xcExists(refused) || xcExists(filepath.Join(repo, "first.txt")) {
			t.Error("the refused worktree or the blocked turn left something behind")
		}

		const failed = `document.querySelector('#forge-worktree-op [role=alert]')?.textContent ?? ''`
		b = c.active(t)
		uisetAwait(t, b, time.Minute, "the failed card", failed+` !== ''`)
		why, branches := uisetEval[string](t, b, failed), isoBranches(t, repo)
		xfPress(t, b, "retry", ".fg-retry button", `(b.form.dataset.pressed = 'yes') === 'yes'`)
		uisetAwait(t, b, 3*time.Minute, "the retry refused on a card of its own", `dshAnswers.some((a) => a.includes('/worktree/retry ')) && (document.querySelector('.fg-retry') ?? {dataset: {pressed: 'yes'}}).dataset.pressed !== 'yes'`)
		again := uisetEval[string](t, b, failed)
		t.Logf("evidence: DH-E-XFORGE-4 retry: refused with %q, first with %q", again, why)
		if again != why || !strings.Contains(again, "taken") {
			t.Errorf("Retry was refused with %q; want the request repeated, so %q", again, why)
		}
		if refused, _ := xfCheckout(repo, "taken"); xcExists(refused) || !slices.Equal(isoBranches(t, repo), branches) {
			t.Errorf("the refused retry left something behind: branches %q, before %q", isoBranches(t, repo), branches)
		}

		xfPress(t, c.active(t), "generated name", "#forge-worktree-create", xfNamed(""))
		const current = `document.querySelector('.fg-current')?.dataset.worktree`
		uisetAwait(t, c.active(t), 4*time.Minute, "the session in a worktree of a generated name", current)
		checkout := uisetEval[string](t, c.active(t), current)
		// Removed below: it has to be this repository's own, by its whole path.
		if filepath.Base(checkout) == "taken" || !isoListed(t, repo, checkout) {
			t.Fatalf("the session is in %q, no registered checkout of a generated name", checkout)
		}
		xfPrepare(t, s, s.Home, checkout, filepath.Join(repo, ".git"))
		r.turn(sid, "in the worktree", write("second.txt"))
		wrote("in the worktree", "second.txt", checkout)
		uisetAwait(t, c.active(t), time.Minute, "the glyph on the session's row", `document.querySelector('#sess-`+sid+` .fg-mark[data-mark="worktree"]')`)

		if !isoListed(t, repo, checkout) {
			t.Fatalf("%s is no longer a registered checkout of %s; not removed", checkout, repo)
		}
		if !uisetPoll(t, time.Minute, func() bool { return os.RemoveAll(checkout) == nil }) {
			t.Fatalf("removing %s: %v", checkout, os.RemoveAll(checkout))
		}
		evs, _ = r.send(sid, "removed", r.fill(sid, "removed", write("third.txt")))
		xfNoModel(t, "removed", "was removed", evs)
		if xcExists(filepath.Join(repo, "third.txt")) || xcExists(checkout) {
			t.Error("the turn after the removal wrote in the project or made the checkout again")
		}

		xfPress(t, c.active(t), "restore", ".fg-cleanup .fg-restore button", "true")
		uisetAwait(t, c.active(t), 4*time.Minute, "nothing left to restore", `!document.querySelector('.fg-restore') && `+current+` === `+jsString(checkout))
		if !xcExists(filepath.Join(checkout, "README.md")) || !isoListed(t, repo, checkout) {
			t.Fatalf("Restore did not bring %s back", checkout)
		}
		xfPrepare(t, s, s.Home, checkout, filepath.Join(repo, ".git"))
		r.turn(sid, "restored", write("fourth.txt"))
		wrote("restored", "fourth.txt", checkout)
	})
}

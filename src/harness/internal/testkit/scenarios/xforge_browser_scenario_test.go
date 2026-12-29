//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// TestSessionStartsInAWorktreeFromTheBrowser is the DH-E-XFORGE-4 scenario
// (areas/x-forge-worktree.md; impl.md step 54.7; DH-D-XFORGE-6).
//
// Given Chrome, the signed-in Claude Code route, a repository with a branch
// "taken" and the branch "dsh-taken" that a worktree named "taken" would make,
// and the built dsh web host with x.worktree and x.forge mounted;
// When the owner creates a worktree named "taken" from the session's panel and
// sends a prompt; creates another without a name, which generates one, and sends
// a second; removes that checkout by hand and sends a third; and presses Restore
// and sends a fourth;
// Then the first turn ends blocked with the reason and asks no model; the second
// writes its file in the new checkout, not in the project, and the session's row
// shows the worktree glyph; the third ends blocked while the panel offers Restore,
// and writes nothing in the project; the fourth works in the restored checkout.
//
// The card's own Retry repeats the refused request, name included, so a generated
// name goes through the create form, which a failed creation leaves open.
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

		// press shows the session panel, when it is not in view, and clicks sel there.
		press := func(step, sel string) {
			t.Helper()
			b := c.active(t)
			tcWait(t, b, step+": the live page", tcComposerReady)
			inView := `(document.querySelector('` + sel + `')?.offsetParent ?? null) !== null`
			if !uisetEval[bool](t, b, inView) {
				if err := b.Click("#session-panel-toggle"); err != nil {
					t.Fatalf("%s: opening the session panel: %v", step, err)
				}
			}
			uisetAwait(t, b, time.Minute, step+": "+sel+" in view", inView)
			if err := b.Click(sel); err != nil {
				t.Fatalf("%s: pressing %s: %v", step, sel, err)
			}
		}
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
		if !uisetEval[bool](t, b, `(document.querySelector('#forge-worktree-name').value = 'taken') === 'taken'`) {
			t.Fatal("the panel has no name field")
		}
		press("taken", "#forge-worktree-create")
		// The creation holds the agent from here on; a prompt before it would start a turn.
		uisetAwait(t, b, 3*time.Minute, "the creation begun or refused", `document.querySelector('#forge-worktree-op') && !document.querySelector('#forge-worktree-op').hidden`)
		evs, _ := r.send(sid, "taken", last)
		xfNoModel(t, "taken", "could not be created", evs)
		if refused, _ := xfCheckout(repo, "taken"); xcExists(refused) || xcExists(filepath.Join(repo, "first.txt")) {
			t.Error("the refused worktree or the blocked turn left something behind")
		}

		press("generated name", "#forge-worktree-create")
		const current = `document.querySelector('.fg-current')?.dataset.worktree`
		uisetAwait(t, c.active(t), 4*time.Minute, "the session in a worktree of a generated name", current)
		checkout := uisetEval[string](t, c.active(t), current)
		if filepath.Base(checkout) == "taken" || !isoListed(t, repo, checkout) {
			t.Fatalf("the session is in %q, no registered checkout of a generated name", checkout)
		}
		xfPrepare(t, s, s.Home, checkout, filepath.Join(repo, ".git"))
		r.turn(sid, "in the worktree", write("second.txt"))
		wrote("in the worktree", "second.txt", checkout)
		uisetAwait(t, c.active(t), time.Minute, "the glyph on the session's row", `document.querySelector('#sess-`+sid+` .fg-mark[data-mark="worktree"]')`)

		if !uisetPoll(t, time.Minute, func() bool { return os.RemoveAll(checkout) == nil }) {
			t.Fatalf("removing %s: %v", checkout, os.RemoveAll(checkout))
		}
		evs, _ = r.send(sid, "removed", r.fill(sid, "removed", write("third.txt")))
		xfNoModel(t, "removed", "was removed", evs)
		if xcExists(filepath.Join(repo, "third.txt")) || xcExists(checkout) {
			t.Error("the turn after the removal wrote in the project or made the checkout again")
		}

		press("restore", ".fg-cleanup .fg-restore button")
		uisetAwait(t, c.active(t), 4*time.Minute, "nothing left to restore", `!document.querySelector('.fg-restore') && `+current+` === `+jsString(checkout))
		if !xcExists(filepath.Join(checkout, "README.md")) || !isoListed(t, repo, checkout) {
			t.Fatalf("Restore did not bring %s back", checkout)
		}
		xfPrepare(t, s, s.Home, checkout, filepath.Join(repo, ".git"))
		r.turn(sid, "restored", write("fourth.txt"))
		wrote("restored", "fourth.txt", checkout)
	})
}

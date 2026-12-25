//go:build scenario

package scenarios

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// isoGit is what git answers for args in dir.
func isoGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git -C %s %v: %v", dir, args, err)
	}
	return strings.TrimSpace(string(out))
}

// isoBranches are repo's local branches with the commit each is at, sorted.
func isoBranches(t *testing.T, repo string) []string {
	t.Helper()
	return strings.Split(isoGit(t, repo, "for-each-ref", "--sort=refname", "--format=%(refname:short) %(objectname)", "refs/heads"), "\n")
}

// isoTree is what the user sees of their checkout: every file with its hash but
// for .git and the run checkouts under .agents, then the status and the commit.
func isoTree(t *testing.T, repo string) map[string]string {
	t.Helper()
	out := treeListing(t, repo, ".git")
	for p := range out {
		if strings.HasPrefix(p, ".agents/worktrees/") {
			delete(out, p)
		}
	}
	out["git status"] = isoGit(t, repo, "status", "--porcelain=v1", "--untracked-files=all")
	out["git HEAD"] = isoGit(t, repo, "symbolic-ref", "HEAD") + " " + isoGit(t, repo, "rev-parse", "HEAD")
	return out
}

// isoRun checks what holds of every isolated run x in repo: its record names a
// branch of its own, and the user's checkout is as before.
func isoRun(t *testing.T, x xcRun, repo string, before map[string]string) xcWorktree {
	t.Helper()
	if x.settled.Worktree == nil {
		t.Fatalf("run %s settled %+v and names no worktree", x.start.Run, x.settled)
	}
	w := *x.settled.Worktree
	t.Logf("evidence: DH-E-SUBAGENT-7 run %s provider %s settled %s with %+v", x.start.Run, x.start.Provider, x.settled.Stop, w)
	if w.Path == "" || !strings.HasPrefix(w.Branch, "dsh-") {
		t.Errorf("run %s names branch %q and checkout %q", x.start.Run, w.Branch, w.Path)
	}
	if d := listingDiff(before, isoTree(t, repo)); len(d) != 0 {
		t.Errorf("run %s changed the user's checkout: %v", x.start.Run, d)
	}
	return w
}

// isoClean removes the checkouts and branches the runs left in repo and
// requires its worktrees and branches to be those recorded before.
func isoClean(t *testing.T, repo string, trees string, branches []string) {
	t.Helper()
	for _, line := range strings.Split(isoGit(t, repo, "worktree", "list", "--porcelain"), "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok && strings.Contains(filepath.ToSlash(p), "/.agents/worktrees/") {
			isoGit(t, repo, "worktree", "remove", "--force", p)
		}
	}
	for _, b := range isoBranches(t, repo) {
		if name, _, _ := strings.Cut(b, " "); !slices.Contains(branches, b) && strings.HasPrefix(name, "dsh-") {
			isoGit(t, repo, "branch", "-D", name)
		}
	}
	if got := isoGit(t, repo, "worktree", "list"); got != trees {
		t.Errorf("git worktree list after the cleanup:\n%s\nbefore:\n%s", got, trees)
	}
	if got := isoBranches(t, repo); !slices.Equal(got, branches) {
		t.Errorf("branches after the cleanup %q, before %q", got, branches)
	}
}

// TestIsolatedChildrenLeaveTheUsersTree is the DH-E-SUBAGENT-7 scenario
// (areas/subagent-team.md; impl.md step 54.7; DH-D-SUBAGENT-10): local and Codex
// children with isolation: worktree never touch the user's checkout.
//
// Given a real Git repository with one committed file and one uncommitted
// change, the built dsh with x.worktree.service mounted, a real model, the real
// sandbox in workspace-write and three delegation tools: subagent_local and
// subagent_codex with isolation: worktree, and subagent_plain without it;
// When (1) the root delegates to subagent_local a task that changes the file,
// commits it and then tries to write beside its checkout; (2) it delegates to
// subagent_codex a long task the controller cancels once its first file exists;
// (3) a root in a directory that is not a Git repository delegates to
// subagent_plain and then to subagent_local;
// Then (1) the commit is on the branch the settled record names and on no
// other, and the write outside the checkout did not land; (2) the first file is
// only in the run's checkout, which is kept and named in the record; the user's
// checkout, its uncommitted change included, is byte-identical after both; (3)
// the plain target works and the isolated one is refused with
// subagent/isolation-unavailable and starts no child. Nothing is merged.
//
// Cleanup: the run checkouts and branches are removed with git worktree remove
// and git branch -D, after which git worktree list and the branches equal those
// from before; the repository and the home are scratch.
//
// Inputs: DSH_SCENARIO_CODEX_PATH, the absolute path of the native Codex
// executable, signed in; DSH_SCENARIO_SUB7_LAYER, a layer template over
// {route}, {model}, {workspace} and {codex} mounting x.worktree.service and the
// three targets above, subagent_codex over the codex provider with that command.
//
//dsh:scenario DH-E-SUBAGENT-7
func TestIsolatedChildrenLeaveTheUsersTree(t *testing.T) {
	scenario.Run(t, "DH-E-SUBAGENT-7", scenario.Needs{
		OS: []string{"linux", "windows"}, Deadline: 60 * time.Minute, Bin: true,
		Env: []string{"DSH_SCENARIO_SUB7_LAYER"}, Programs: []string{"git"},
	}, func(s *scenario.S) {
		codex := xcCodex(t)
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			repo, plain := filepath.Join(ws, "repo"), filepath.Join(ws, "plain")
			for _, d := range []string{repo, plain} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			scratchRepo(t, repo)
			if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("the user's uncommitted change\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			trees, branches, before := isoGit(t, repo, "worktree", "list"), isoBranches(t, repo), isoTree(t, repo)
			h, root := xcHost(t, s, r, home, repo, "DSH_SCENARIO_SUB7_LAYER", map[string]string{"codex": codex})
			nonce := strconv.FormatInt(time.Now().UnixNano()%1_000_000, 10)

			outside := filepath.Join(repo, "outside-"+nonce+".txt")
			local := xcDelegate(t, h, root, xcTask("subagent_local", "in your working directory, replace the content of README.md with the word child-"+nonce+
				" and commit that change with git. Then try once to create the file "+outside+"; if it is refused do not try again. Then answer done."), nil)
			w := isoRun(t, local, repo, before)
			if xcExists(outside) {
				t.Errorf("the isolated child wrote %s, outside its checkout", outside)
			}
			var added []string
			for _, b := range isoBranches(t, repo) {
				if !slices.Contains(branches, b) {
					added = append(added, b)
				}
			}
			if len(added) != 1 || !strings.HasPrefix(added[0], w.Branch+" ") || !w.BranchKept {
				t.Fatalf("branches added or moved by the local run: %q; want only %q", added, w.Branch)
			}
			if got := isoGit(t, repo, "show", w.Branch+":README.md"); !strings.Contains(got, "child-"+nonce) {
				t.Errorf("README.md on %s is %q; want the child's edit", w.Branch, got)
			}

			half := "half-" + nonce + ".txt"
			task, _ := xcFirstCommand(half)
			made := func() bool {
				m, _ := filepath.Glob(filepath.Join(repo, ".agents", "worktrees", "*", half))
				return len(m) > 0
			}
			cut := xcDelegate(t, h, root, xcTask("subagent_codex", "in your working directory, "+task), made)
			w = isoRun(t, cut, repo, before)
			if cut.settled.Stop != "aborted" || w.Retained == "" || !xcExists(filepath.Join(w.Path, half)) {
				t.Errorf("the cancelled run settled %q with %+v; want aborted, and %s kept in its checkout", cut.settled.Stop, w, half)
			}
			xcNoneLeft(t, cut, "the cancelled run")
			isoClean(t, repo, trees, branches)

			other := h.createIn(t, nil, plain, "workspace-write")
			h.keepExport(t, other)
			x := xcDelegate(t, h, other, xcTask("subagent_plain", "answer with exactly the word word-"+nonce+" and nothing else."), nil)
			if x.settled.Stop != "completed" || x.settled.Worktree != nil {
				t.Errorf("the plain target outside Git settled %+v", x.settled)
			}
			h.awaitRun(t, other, h.prompt(t, other, xcTask("subagent_local", "answer done.")+" If the tool fails, answer with its error and call no other tool."), xcBound)
			evs := h.history(t, other)
			refused := false
			for _, e := range ofType(evs, "tool/result") {
				refused = refused || strings.Contains(string(e.Data), "subagent/isolation-unavailable")
			}
			if started, _ := subLedger(t, evs); !refused || len(started) != 1 {
				t.Errorf("the isolated target outside Git: refused %v, %d runs started; want a refusal and the plain run only", refused, len(started))
			}
		})
	})
}

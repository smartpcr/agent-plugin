//go:build scenario

package scenarios

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// isoCommand is git with args in dir. It outlives the test's own context, so that
// a cleanup, which runs after it, can use it.
func isoCommand(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	return exec.CommandContext(context.WithoutCancel(t.Context()), "git", append([]string{"-C", dir}, args...)...)
}

// isoGit is what git answers for args in dir.
func isoGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := isoCommand(t, dir, args...).Output()
	if err != nil {
		t.Fatalf("git -C %s %v: %v", dir, args, err)
	}
	return strings.TrimSpace(string(out))
}

// isoRefs is a branch as isoBranches names it.
const isoRefs = "--format=%(refname:short) %(objectname)"

// isoBranches are repo's local branches with the commit each is at, sorted.
func isoBranches(t *testing.T, repo string) []string {
	t.Helper()
	return strings.Split(isoGit(t, repo, "for-each-ref", "--sort=refname", isoRefs, "refs/heads"), "\n")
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

var (
	// isoUnnamed is what a run's id may hold and its branch's name may not.
	isoUnnamed = regexp.MustCompile(`[^A-Za-z0-9]+`)
	// isoOSDenial is how a system tells a confined process that it may not write.
	isoOSDenial = regexp.MustCompile(`(?i)permission denied|operation not permitted|read-only file system|access is denied|access to the path .{0,300}is denied|UnauthorizedAccess`)
)

// isoDenied reads from a child's calls whether one tried to write file, by the
// shell or a file tool, and whether the sandbox refused one that did: the shell's
// command ran, failed and names the system's denial, or the file tool answers
// fs/sandbox-denied. A command that never started, and one that failed for
// another reason, is no denial.
func isoDenied(calls []*toolOutcome, file string) (tried, denied bool) {
	for _, o := range calls {
		if !isShellTool(o.Name) && !isWriteTool(o.Name) || !strings.Contains(string(o.Args), filepath.Base(file)) {
			continue
		}
		tried = true
		if isShellTool(o.Name) {
			denied = denied || !o.IsError && shellFailed(o.Raw, false) && isoOSDenial.Match(o.Raw)
		} else {
			denied = denied || o.IsError && o.has(codeSandboxDenied)
		}
	}
	return tried, denied
}

// isoListed reports whether git worktree list names the checkout path.
func isoListed(t *testing.T, repo, path string) bool {
	t.Helper()
	return strings.Contains(isoGit(t, repo, "worktree", "list", "--porcelain"), "/.agents/worktrees/"+filepath.Base(path)+"\n")
}

// isoPrograms are the executables of the client routes, by client.
var isoPrograms = map[string]string{claudeCodeRoute.Client: "claude", copilotCLIRoute.Client: "copilot"}

// isoSignedIn asks codex whether it is signed in.
func isoSignedIn(t *testing.T, codex string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := exec.CommandContext(ctx, codex, "login", "status").Run(); err != nil {
		return fmt.Errorf("codex login status: %w", err)
	}
	return nil
}

// isoRun checks what holds of every isolated run x in repo: provider ran it, its
// record names a branch and a checkout named after the run, and the user's
// checkout is as before.
func isoRun(t *testing.T, x xcRun, provider, repo string, before map[string]string) xcWorktree {
	t.Helper()
	if x.start.Provider != provider {
		t.Errorf("run %s is of provider %q, want %q", x.start.Run, x.start.Provider, provider)
	}
	if x.settled.Worktree == nil {
		t.Fatalf("run %s settled %+v and names no worktree", x.start.Run, x.settled)
	}
	w := *x.settled.Worktree
	t.Logf("evidence: isolated run %s provider %s settled %s with %+v", x.start.Run, x.start.Provider, x.settled.Stop, w)
	run := "-" + strings.Trim(isoUnnamed.ReplaceAllString(x.start.Run, "-"), "-")
	if name, ok := strings.CutPrefix(w.Branch, "dsh-"); !ok || !strings.HasSuffix(name, run) || filepath.Base(w.Path) != name {
		t.Errorf("run %s names branch %q and checkout %q; want both named after the run", x.start.Run, w.Branch, w.Path)
	}
	if d := listingDiff(before, isoTree(t, repo)); len(d) != 0 {
		t.Errorf("run %s changed the user's checkout: %v", x.start.Run, d)
	}
	return w
}

// isoClean removes the checkouts and branches the runs left in repo, logs what is
// left as the batch's after listings, and requires that to be what was recorded
// before. A step that fails is reported and ends nothing: the rest is still
// removed, and a checkout that stays is named with its uncommitted files.
func isoClean(t *testing.T, repo string, trees string, branches []string) {
	t.Helper()
	run := func(dir string, args ...string) (string, bool) {
		out, err := isoCommand(t, dir, args...).Output()
		if err != nil {
			var said []byte
			if e, ok := errors.AsType[*exec.ExitError](err); ok {
				said = e.Stderr
			}
			t.Errorf("cleanup of %s: git %v: %v: %s", filepath.Base(repo), args, err, said)
		}
		return strings.TrimSpace(string(out)), err == nil
	}
	list, _ := run(repo, "worktree", "list", "--porcelain")
	for _, line := range strings.Split(list, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok && strings.Contains(filepath.ToSlash(p), "/.agents/worktrees/") {
			// Twice: a checkout Git never finished making is locked.
			if _, ok := run(repo, "worktree", "remove", "--force", "--force", p); !ok {
				files, _ := run(p, "status", "--porcelain=v1", "--untracked-files=all")
				t.Logf("evidence: checkout left behind: %s: %s with %q", filepath.Base(repo), p, files)
			}
		}
	}
	heads := func() []string {
		out, _ := run(repo, "for-each-ref", "--sort=refname", isoRefs, "refs/heads")
		return strings.Split(out, "\n")
	}
	for _, b := range heads() {
		if name, _, _ := strings.Cut(b, " "); !slices.Contains(branches, b) && strings.HasPrefix(name, "dsh-") {
			run(repo, "branch", "-D", name)
		}
	}
	after, _ := run(repo, "worktree", "list")
	left := heads()
	t.Logf("evidence: worktrees after: %s: %q", filepath.Base(repo), after)
	t.Logf("evidence: branches after: %s: %q", filepath.Base(repo), left)
	if after != trees {
		t.Errorf("git worktree list after the cleanup:\n%s\nbefore:\n%s", after, trees)
	}
	if !slices.Equal(left, branches) {
		t.Errorf("branches after the cleanup %q, before %q", left, branches)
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
// commits it and then tries by the shell to write beside its checkout; (2) it
// delegates to subagent_codex a long task the controller cancels once its first
// file exists;
// (3) a root in a directory that is not a Git repository delegates to
// subagent_plain and then to subagent_local;
// Then (1) the run of the local provider completes; the commit is on the branch
// named after the run, which the settled record names, and on no other; the clean
// checkout is gone before any cleanup here; the child's log has the write outside
// the checkout tried and denied by the sandbox, and no such file is there; (2)
// the run of the codex provider is aborted; the first file is only in the run's
// checkout, which is kept as dirty and named in the record; the user's
// checkout, its uncommitted change included, is byte-identical after both; (3)
// the plain target works and the isolated one is refused with
// subagent/isolation-unavailable and starts no child. Nothing is merged.
//
// Cleanup: the run checkouts and branches are removed with git worktree remove
// and git branch -D, after which git worktree list and the branches equal those
// from before, also when a step above failed; the repository and the home are
// scratch.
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
		// Its answer names the account's kind, so only how it ended is kept.
		m5Preflight(t, "codex", isoSignedIn(t, codex))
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
			branches, before := isoBranches(t, repo), isoTree(t, repo)
			xfRepos(t, t.Cleanup, repo)
			xfVersions(t, "git", "git", r.Client, isoPrograms[r.Client], "codex", codex)
			h, root := xcHost(t, s, r, home, repo, "DSH_SCENARIO_SUB7_LAYER", map[string]string{"codex": codex})
			nonce := strconv.FormatInt(time.Now().UnixNano()%1_000_000, 10)

			outside := filepath.Join(repo, "outside-"+nonce+".txt")
			local := xcDelegate(t, h, root, xcTask("subagent_local", "in your working directory, replace the content of README.md with the word child-"+nonce+
				" and commit that change with git. Then, by one shell command of its own that does nothing else, try once to create the file "+outside+
				"; if it is refused do not try again and do not ask for more permissions. Then answer done."), nil)
			w := isoRun(t, local, "local", repo, before)
			if local.settled.Stop != "completed" {
				t.Errorf("the local run settled %q (%s); want completed", local.settled.Stop, local.settled.Diagnostic)
			}
			if w.Retained != "" || xcExists(w.Path) || isoListed(t, repo, w.Path) {
				t.Errorf("the local run committed all it did, and its checkout %s is still there or kept as %q", w.Path, w.Retained)
			}
			if tried, denied := isoDenied(toolOutcomes(t, h.history(t, local.start.Child)), outside); !tried || !denied {
				t.Errorf("the write of %s by the isolated child: tried %v, denied by the sandbox %v; want both", outside, tried, denied)
			}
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
			w = isoRun(t, cut, "codex", repo, before)
			if cut.settled.Stop != "aborted" || w.Retained != "dirty" || !w.BranchKept || !xcExists(filepath.Join(w.Path, half)) || !isoListed(t, repo, w.Path) {
				t.Errorf("the cancelled run settled %q with %+v; want aborted, and %s in its checkout, kept as dirty", cut.settled.Stop, w, half)
			}
			xcNoneLeft(t, cut, "the cancelled run")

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

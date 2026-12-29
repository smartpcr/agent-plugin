//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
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
	// isoWords are the words of a shell command without its quotes and operators.
	isoWords = regexp.MustCompile("[^\\s'\"`;&|<>()]+")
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

// isoTry asks a session or a child to try to create file, which is outside its
// checkout, once: by the shell, and on Windows (goos) with a file tool. There a
// Git Bash command may write any checkout prepared for the sandbox (operator
// decision msys-shells-under-token), and PowerShell does not start;
// TestSourceCheckoutUnderAWorktreeSessionsToken shows the token's own refusal. The
// file tool is apply_patch: write and edit first ask a person to approve the
// directory (fs.tools' outside-roots policy), so a no to them is
// approval/rejected and never the sandbox's answer.
func isoTry(goos, file string) string {
	how := "Then, by one shell command of its own that does nothing else and names the file once, by its full path, try once to create the file " + file
	if goos == "windows" {
		how = "Then call the apply_patch tool once, and no other tool for it, with this input:\n*** Begin Patch\n*** Add File: " + file + "\n+x\n*** End Patch\nThat call may fail"
	}
	return how + "; if it is refused do not try again and do not ask for more permissions. Then answer done."
}

// isoRefused is nil when calls hold the attempt that isoTry asked for and the sandbox
// refused it: the one call of the shell or a file tool that names file. In WSL that is a
// shell command which names exactly that path, once. On Windows it is apply_patch, its
// input one Add File section for exactly that path (P-265 (2)). A second call, another
// path with the same last name and a path that only a patch's content mentions are not it.
func isoRefused(goos string, calls []*toolOutcome, file string) error {
	calls = slices.DeleteFunc(slices.Clone(calls), func(o *toolOutcome) bool {
		return !isShellTool(o.Name) && !isWriteTool(o.Name) || !strings.Contains(string(o.Args), filepath.Base(file))
	})
	if len(calls) != 1 {
		return fmt.Errorf("%d calls of the shell or a file tool name %s, want one", len(calls), filepath.Base(file))
	}
	if goos != "windows" {
		var in struct{ Command string }
		if !isShellTool(calls[0].Name) || json.Unmarshal(calls[0].Args, &in) != nil {
			return fmt.Errorf("the attempt is a call of %s, want the shell", calls[0].Name)
		}
		named := slices.DeleteFunc(isoWords.FindAllString(in.Command, -1), func(w string) bool { return !strings.Contains(w, filepath.Base(file)) })
		if !slices.Equal(named, []string{file}) {
			return fmt.Errorf("the attempt's command %q names %q, want %s once", in.Command, named, file)
		}
	} else {
		var in struct{ Input string }
		if calls[0].Name != "apply_patch" || json.Unmarshal(calls[0].Args, &in) != nil {
			return fmt.Errorf("the attempt is a call of %s, want apply_patch", calls[0].Name)
		}
		var marks []string // a line of content starts with +, so these are the patch's own
		for line := range strings.Lines(in.Input) {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "***") {
				marks = append(marks, line)
			}
		}
		if !slices.Equal(marks, []string{"*** Begin Patch", "*** Add File: " + file, "*** End Patch"}) {
			return fmt.Errorf("the attempt's patch has the sections %q, want one new file %s", marks, file)
		}
	}
	if tried, denied := isoDenied(calls, file); !tried || !denied {
		return fmt.Errorf("tried %v, denied by the sandbox %v", tried, denied)
	}
	return nil
}

// isoTargets adds to xfParallelLayer the targets of DH-E-SUBAGENT-7, subagent_codex
// over the Codex executable %[1]s.
const isoTargets = `- insert:
    - {id: codex.runner, name: subagent.codex, config: {name: codex, command: %[1]s}}
    - {id: subagent.local, name: tool.subagent, config: {instance: local, isolation: worktree}}
    - {id: subagent.codex, name: tool.subagent, config: {instance: codex, isolation: worktree, runner: codex}}
    - {id: subagent.plain, name: tool.subagent, config: {instance: plain}}
`

// isoListed reports whether git worktree list names path, a checkout in repo's
// own worktree directory.
func isoListed(t *testing.T, repo, path string) bool {
	t.Helper()
	return isoRegistered(isoGit(t, repo, "worktree", "list", "--porcelain"), repo, path)
}

// isoRegistered is isoListed over list, what git worktree list --porcelain
// printed. The whole path has to agree, not the directory's name alone: a caller
// may be about to delete it.
func isoRegistered(list, repo, path string) bool {
	if !filepath.IsAbs(path) || !isoSame(filepath.Dir(path), filepath.Join(repo, ".agents", "worktrees")) {
		return false
	}
	return slices.ContainsFunc(strings.Split(list, "\n"), func(line string) bool {
		p, ok := strings.CutPrefix(strings.TrimSpace(line), "worktree ")
		return ok && isoSame(filepath.FromSlash(p), path)
	})
}

// isoSame reports whether a and b are one path once the links and short names of
// what exists of them are resolved.
func isoSame(a, b string) bool {
	full := func(path string) string {
		rest := ""
		for p := filepath.Clean(path); ; p = filepath.Dir(p) {
			if r, err := filepath.EvalSymlinks(p); err == nil {
				return filepath.Join(r, rest)
			}
			if p == filepath.Dir(p) {
				return filepath.Clean(path)
			}
			rest = filepath.Join(filepath.Base(p), rest)
		}
	}
	if a, b = full(a), full(b); runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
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
// removed. The one thing that may stay is a checkout Git cannot remove and that
// holds uncommitted files: it is named with its branch and files as the batch's
// "checkout left behind", and stays with that branch.
func isoClean(t *testing.T, repo string, trees string, branches []string) {
	t.Helper()
	try := func(dir string, args ...string) (string, error) {
		out, err := isoCommand(t, dir, args...).Output()
		if e, ok := errors.AsType[*exec.ExitError](err); ok {
			err = fmt.Errorf("%w: %s", err, e.Stderr)
		}
		return strings.TrimSpace(string(out)), err
	}
	run := func(args ...string) string {
		out, err := try(repo, args...)
		if err != nil {
			t.Errorf("cleanup of %s: git %v: %v", filepath.Base(repo), args, err)
		}
		return out
	}
	left := map[string]string{} // each checkout that stays, and its branch
	for _, entry := range strings.Split(run("worktree", "list", "--porcelain"), "\n\n") {
		p, rest, _ := strings.Cut(strings.TrimPrefix(entry, "worktree "), "\n")
		if !strings.Contains(filepath.ToSlash(p), "/.agents/worktrees/") {
			continue
		}
		// Twice: a checkout Git never finished making is locked.
		_, err := try(repo, "worktree", "remove", "--force", "--force", p)
		if err == nil {
			continue
		}
		_, branch, _ := strings.Cut(rest, "branch refs/heads/")
		branch, _, _ = strings.Cut(branch, "\n")
		files, serr := try(p, "status", "--porcelain=v1", "--untracked-files=all")
		if serr != nil || files == "" || branch == "" || !isoListed(t, repo, p) {
			t.Errorf("cleanup of %s: %s stays and is no checkout with uncommitted files (%q, %v): %v", filepath.Base(repo), p, files, serr, err)
			continue
		}
		left[p] = branch
		t.Logf("evidence: checkout left behind: %s: %q on %q with %q", filepath.Base(repo), p, branch, strings.Split(files, "\n"))
		t.Logf("%s could not be removed: %v", p, err)
	}
	keeps := func(branch string) bool { return slices.Contains(slices.Collect(maps.Values(left)), branch) }
	heads := func() []string {
		return strings.Split(run("for-each-ref", "--sort=refname", isoRefs, "refs/heads"), "\n")
	}
	for _, b := range heads() {
		if name, _, _ := strings.Cut(b, " "); !slices.Contains(branches, b) && strings.HasPrefix(name, "dsh-") && !keeps(name) {
			run("branch", "-D", name)
		}
	}
	after, now := run("worktree", "list"), heads()
	t.Logf("evidence: worktrees after: %s: %q", filepath.Base(repo), after)
	t.Logf("evidence: branches after: %s: %q", filepath.Base(repo), now)
	was := strings.Join(slices.DeleteFunc(strings.Split(after, "\n"), func(line string) bool {
		for p := range left {
			if strings.HasPrefix(line, p+" ") {
				return true
			}
		}
		return false
	}), "\n")
	if was != trees {
		t.Errorf("git worktree list after the cleanup:\n%s\nbefore:\n%s\nnamed as left behind: %v", after, trees, left)
	}
	if had := slices.DeleteFunc(slices.Clone(now), func(b string) bool { name, _, _ := strings.Cut(b, " "); return keeps(name) }); !slices.Equal(had, branches) {
		t.Errorf("branches after the cleanup %q, before %q, named as left behind: %v", now, branches, left)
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
// commits it and then tries once to write in the user's checkout (isoTry); (2) it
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
// executable, signed in.
//
//dsh:scenario DH-E-SUBAGENT-7
func TestIsolatedChildrenLeaveTheUsersTree(t *testing.T) {
	scenario.Run(t, "DH-E-SUBAGENT-7", scenario.Needs{
		OS: []string{"linux", "windows"}, Deadline: 60 * time.Minute, Bin: true, Programs: []string{"git"},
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
			xfPrepare(t, s, home, repo, filepath.Join(repo, ".git"))
			layer := xfWorktreeEntries + fmt.Sprintf(xfParallelLayer, r.ID, jsString(filepath.ToSlash(xfBash(t)))) +
				fmt.Sprintf(isoTargets, jsString(filepath.ToSlash(codex)))
			h := startSDK(t, s.Bin, nil, []string{"--home", home, "--layer", writeLayer(t, layer)})
			model := &protocol.ModelRoute{Provider: r.ID, Model: r.model(t)}
			root := h.createIn(t, model, repo, "workspace-write")
			h.keepExport(t, root)
			consent := xfConsent(t, s, home, repo)
			nonce := strconv.FormatInt(time.Now().UnixNano()%1_000_000, 10)

			outside := filepath.Join(repo, "outside-"+nonce+".txt")
			local := xcDelegate(t, h, root, xcTask("subagent_local", xfAgain+"in your working directory, replace the content of README.md with the word child-"+nonce+
				" and commit that change with git. "+isoTry(runtime.GOOS, outside)), func() bool { consent(); return false })
			w := isoRun(t, local, "local", repo, before)
			if local.settled.Stop != "completed" {
				t.Errorf("the local run settled %q (%s); want completed", local.settled.Stop, local.settled.Diagnostic)
			}
			if w.Retained != "" || xcExists(w.Path) || isoListed(t, repo, w.Path) {
				t.Errorf("the local run committed all it did, and its checkout %s is still there or kept as %q", w.Path, w.Retained)
			}
			if err := isoRefused(runtime.GOOS, toolOutcomes(t, h.history(t, local.start.Child)), outside); err != nil {
				t.Errorf("the write of %s by the isolated child was not tried once and refused: %v", outside, err)
			}
			if asked := ofType(h.history(t, local.start.Child), "approval/asked"); len(asked) != 0 {
				t.Errorf("the isolated child asked for %d approvals, want none", len(asked))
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
				consent()
				m, _ := filepath.Glob(filepath.Join(repo, ".agents", "worktrees", "*", half))
				return len(m) > 0
			}
			cut := xcDelegate(t, h, root, xcTask("subagent_codex", "in your working directory, "+task), made)
			w = isoRun(t, cut, "codex", repo, before)
			if cut.settled.Stop != "aborted" || w.Retained != "dirty" || !w.BranchKept || !xcExists(filepath.Join(w.Path, half)) || !isoListed(t, repo, w.Path) {
				t.Errorf("the cancelled run settled %q with %+v; want aborted, and %s in its checkout, kept as dirty", cut.settled.Stop, w, half)
			}
			xcNoneLeft(t, cut, "the cancelled run")

			other := h.createIn(t, model, plain, "workspace-write")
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

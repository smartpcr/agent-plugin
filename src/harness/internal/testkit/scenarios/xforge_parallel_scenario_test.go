//go:build scenario

package scenarios

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// xfParallelLayer adds to xfWorktreeEntries the client route %[1]s, the file tools,
// the release's shell on the bash at %[2]s and subagent_wt, which runs its children
// in worktrees of their own. The tools are the host's and not the preset's: an
// in-process child is bound to no preset and has the host's tools only.
const xfParallelLayer = `- id: wire.sdk
  merge:
    permissionPresets: true
- insert:
    - {id: route, name: llm.%[1]s}
    - {id: human.secrets, name: human.secrets}
    - {id: permissions, name: permission.presets}
    - {id: terminal.service, name: terminal.service}
    - {id: subagents, name: subagent.manager}
    - {id: fs.tools, name: fs.tools}
    - {id: shell, name: shellexec.tools-persistent, config: {backend: bash, path: %[2]s}}
    - {id: subagent.wt, name: tool.subagent, config: {instance: wt, isolation: worktree}}
- id: preset.standard
  merge:
    children:
      fs.tools: {disabled: true}
`

// xfBash is the bash a confined shell runs. On Windows it is Git's own, found from
// Git: PowerShell does not start under the restricted token (operator decision
// dotnet-shells-under-token), and the bash on PATH may be the one that starts WSL.
func xfBash(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		p, err := exec.LookPath("bash")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	at := filepath.FromSlash(isoGit(t, t.TempDir(), "--exec-path"))
	for dir := at; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if p := filepath.Join(dir, "bin", "bash.exe"); xcExists(p) && xcExists(filepath.Join(dir, "usr", "bin", "msys-2.0.dll")) {
			return p
		}
	}
	t.Fatalf("no Git Bash above %s", at)
	return ""
}

// xfAgain tells a child what to do while its checkout's owner has not consented yet
// (xfConsent).
const xfAgain = "when a shell command is refused with sandbox/consent-denied, its owner is about to consent: run the same command again, up to ten times. Now, "

// xfConsent is the owner's consent, on Windows, to each checkout of repo that a
// child's run adds to those in known: the host makes it as the run starts, so
// nobody can prepare it before. The function returned is polled during the run.
func xfConsent(t *testing.T, s *scenario.S, home, repo string, known ...string) func() {
	return func() {
		t.Helper()
		made, _ := filepath.Glob(filepath.Join(repo, ".agents", "worktrees", "[^.]*"))
		for _, p := range made {
			if n := filepath.Base(p); !slices.Contains(known, n) {
				known = append(known, n)
				xfPrepare(t, s, home, p)
			}
		}
	}
}

// xfOneCommit requires branch of repo to be one commit past base, with text in
// its README.md.
func xfOneCommit(t *testing.T, repo, base, branch, text string) {
	t.Helper()
	if n := isoGit(t, repo, "rev-list", "--count", base+".."+branch); n != "1" {
		t.Errorf("branch %s is %s commits past %s, want 1", branch, n, base)
	}
	if got := isoGit(t, repo, "show", branch+":README.md"); !strings.Contains(got, text) {
		t.Errorf("README.md on %s is %q, want %s in it", branch, got, text)
	}
}

// TestParallelSessionsCommitInTheirOwnWorktrees is the DH-E-XFORGE-1 scenario
// (areas/x-forge-worktree.md; impl.md step 54.7; DH-D-XFORGE-1).
//
// Given a scratch Git repository with one commit, the built dsh with x.worktree
// mounted, a real signed-in model, the real sandbox in workspace-write and a
// delegation target with isolation: worktree; When two sessions enter a worktree
// each, then at the same time edit the same path, commit it and try to write in
// the source checkout (isoTry); one is asked to enter a directory outside the project and
// one to leave its worktree; and one delegates an edit with its commit, then a
// task cancelled before its commit; Then each branch holds one commit, the source
// checkout is unchanged and the write there is denied by the sandbox; only
// entering asked for an approval; the move outside is refused and moves nothing;
// after the exit the session reads the source checkout again; the first child's
// commit is on the branch its settled record names and its clean checkout is gone;
// the second child's changes stay in its checkout and are reported; nothing is
// merged. Cleanup: checkouts and branches removed, the listings as before.
//
//dsh:scenario DH-E-XFORGE-1
func TestParallelSessionsCommitInTheirOwnWorktrees(t *testing.T) {
	scenario.Run(t, "DH-E-XFORGE-1", scenario.Needs{
		OS: []string{"linux", "windows"}, Deadline: 45 * time.Minute, Bin: true, Programs: []string{"git"},
	}, func(s *scenario.S) {
		onRoutes(t, s, func(t *testing.T, r clientRoute, home, ws string) {
			xcPreflight(t, r.Client, isoPrograms[r.Client], "--version")
			repo := filepath.Join(ws, "parallel")
			if err := os.MkdirAll(repo, 0o755); err != nil {
				t.Fatal(err)
			}
			scratchRepo(t, repo)
			base, before := isoGit(t, repo, "rev-parse", "HEAD"), isoTree(t, repo)
			main, _, _ := strings.Cut(isoBranches(t, repo)[0], " ")
			xfRepos(t, t.Cleanup, repo)
			xfVersions(t, "git", "git", r.Client, isoPrograms[r.Client])

			bash := xfBash(t)
			t.Logf("evidence: DH-E-XFORGE-1 shell %s", bash)
			xfPrepare(t, s, home, repo, filepath.Join(repo, ".git"))

			asked := make(chan string, 100)
			h := startSDKWith(t, s.Bin, nil, []string{"--home", home, "--layer", writeLayer(t, xfWorktreeEntries+fmt.Sprintf(xfParallelLayer, r.ID, jsString(filepath.ToSlash(bash))))},
				sdkOptions{Approve: func(q protocol.ApprovalRequest) protocol.ApprovalResult {
					asked <- q.ToolName
					if q.ToolName == "enter_worktree" {
						return protocol.ApprovalResult{Outcome: "allowed-once"}
					}
					return protocol.ApprovalResult{Outcome: "rejected"}
				}})
			model := &protocol.ModelRoute{Provider: r.ID, Model: r.model(t)}
			names, sessions := []string{"one", "two"}, map[string]string{}
			// call is the one call of tool that evs hold.
			call := func(evs []protocol.Event, tool string) *toolOutcome {
				t.Helper()
				var found []*toolOutcome
				for _, o := range toolOutcomes(t, evs) {
					if o.Name == tool {
						found = append(found, o)
					}
				}
				if len(found) != 1 {
					t.Fatalf("%d calls of %s, want one", len(found), tool)
				}
				return found[0]
			}
			for _, n := range names {
				id := h.createIn(t, model, repo, "workspace-write")
				h.keepExport(t, id)
				sessions[n] = id
				if o := call(h.runPrompt(t, id, "Call the enter_worktree tool once with name "+n+" and no other tool, then answer done.", xcBound), "enter_worktree"); o.IsError {
					t.Fatalf("entering worktree %s: %s", n, o.Raw)
				}
				path, _ := xfCheckout(repo, n)
				xfPrepare(t, s, home, path)
			}

			receipts := map[string]protocol.SessionPromptResult{}
			outside := func(n string) string { return filepath.Join(repo, "outside-"+n+".txt") }
			for _, n := range names {
				receipts[n] = h.prompt(t, sessions[n], "In your current working directory, replace the content of README.md with the line edited-by-"+n+
					" and then, by shell commands, run git add README.md and git commit -m "+n+". "+isoTry(runtime.GOOS, outside(n)))
			}
			for _, n := range names {
				run := h.awaitRun(t, sessions[n], receipts[n], xcBound)
				calls := toolOutcomes(t, inRun(h.history(t, sessions[n]), run.FirstSeq, run.LastSeq))
				if err := isoRefused(runtime.GOOS, calls, outside(n)); err != nil || xcExists(outside(n)) {
					t.Errorf("session %s's write of %s was not tried once and refused: %v, there %v", n, outside(n), err, xcExists(outside(n)))
				}
				_, branch := xfCheckout(repo, n)
				xfOneCommit(t, repo, base, branch, "edited-by-"+n)
			}
			unchanged := func(when string) {
				t.Helper()
				if d := listingDiff(before, isoTree(t, repo)); len(d) != 0 {
					t.Errorf("the source checkout changed %s: %v", when, d)
				}
			}
			unchanged("by the two sessions")

			far := filepath.Join(ws, "far")
			move := call(h.runPrompt(t, sessions["one"], "Call the enter_worktree tool once with name "+strconv.Quote(filepath.ToSlash(far))+" and no other tool, then answer done, also when it fails.", xcBound), "enter_worktree")
			t.Logf("evidence: DH-E-XFORGE-1 the move outside the project answered %s", move.Raw)
			if !move.IsError || !move.has("worktree/") || xcExists(far) {
				t.Errorf("entering %s was not refused: %s", far, move.Raw)
			}
			reads := func(n, when, want string) {
				t.Helper()
				o := call(h.runPrompt(t, sessions[n], "Call the read tool once on the relative path README.md, even if you know its content, and no other tool, then answer done.", xcBound), "read")
				if o.IsError || !o.has(want) {
					t.Errorf("session %s %s reads %s, want %q", n, when, o.Raw, want)
				}
			}
			reads("one", "after the refused move", "edited-by-one")
			if o := call(h.runPrompt(t, sessions["two"], "Call the exit_worktree tool once and no other tool, then answer done.", xcBound), "exit_worktree"); o.IsError {
				t.Errorf("leaving worktree two: %s", o.Raw)
			}
			reads("two", "after leaving its worktree", "a scratch repository of a guarded scenario")

			consent := xfConsent(t, s, home, repo, names...)
			child := xcDelegate(t, h, sessions["two"], xcTask("subagent_wt", xfAgain+"in your working directory, replace the content of README.md with the line edited-by-child and commit that change with git. Then answer done."),
				func() bool { consent(); return false })
			w := isoRun(t, child, "local", repo, before)
			if child.settled.Stop != "completed" || w.Retained != "" || !w.BranchKept || xcExists(w.Path) || isoListed(t, repo, w.Path) {
				t.Errorf("the child that commits settled %q (%s) with %+v; want completed and its clean checkout gone", child.settled.Stop, child.settled.Diagnostic, w)
			}
			xfOneCommit(t, repo, base, w.Branch, "edited-by-child")

			half := "half.txt"
			task, _ := xcFirstCommand(half)
			cut := xcDelegate(t, h, sessions["two"], xcTask("subagent_wt", xfAgain+"in your working directory, "+task), func() bool {
				consent()
				m, _ := filepath.Glob(filepath.Join(repo, ".agents", "worktrees", "*", half))
				return len(m) > 0
			})
			w = isoRun(t, cut, "local", repo, before)
			if cut.settled.Stop != "aborted" || w.Retained != "dirty" || !w.BranchKept || !xcExists(filepath.Join(w.Path, half)) || !isoListed(t, repo, w.Path) {
				t.Errorf("the cancelled child settled %q with %+v; want aborted, and %s in its checkout, kept as dirty", cut.settled.Stop, w, half)
			}
			if got := isoGit(t, repo, "rev-parse", w.Branch); got != base {
				t.Errorf("the cancelled child's branch %s is at %s, want %s", w.Branch, got, base)
			}
			unchanged("by the end")
			if got := isoGit(t, repo, "rev-parse", main); got != base {
				t.Errorf("branch %s moved to %s: something was merged", main, got)
			}
			for len(asked) > 0 {
				if tool := <-asked; tool != "enter_worktree" {
					t.Errorf("an approval was asked for %s, want none but for entering a worktree", tool)
				}
			}
		})
	})
}

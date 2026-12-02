//go:build scenario

package scenarios

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// The scratch repositories of guarded batch 27.8 (implementation-plan Stage 3.5):
// each scenario of the batch runs over a Git repository the scenario made in its
// own scratch directory, and guardRepository proves the run left the user's
// repository alone -- a before-and-after listing of the repository's .git, its
// work tree and the scratch home whose only differences are the run's own files.
// The listings are logged as "evidence:" lines, which tools/harness-gate's
// guarded runner copies into the batch's run record.

// scratchRepo makes dir a Git repository with a local identity and one commit
// of README.md; config are extra `git config` name and value pairs set before
// the commit (core.splitIndex true, for one).
func scratchRepo(t *testing.T, dir string, config ...string) {
	t.Helper()
	git(t, dir, "init", "-q")
	pairs := append([]string{"user.email", "scenario@dsh.invalid", "user.name", "dsh scenario", "commit.gpgsign", "false"}, config...)
	for i := 0; i+1 < len(pairs); i += 2 {
		git(t, dir, "config", pairs[i], pairs[i+1])
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("a scratch repository of a guarded scenario\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "add", "README.md")
	git(t, dir, "commit", "-q", "-m", "scratch")
}

// treeListing is hashListing of root without directory entries; a top-level
// entry named skip, and everything below it, is left out; a missing root lists
// nothing.
func treeListing(t *testing.T, root, skip string) map[string]string {
	t.Helper()
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return map[string]string{}
	}
	out := hashListing(t, root)
	for p, v := range out {
		if v == "dir" || (skip != "" && (p == skip || strings.HasPrefix(p, skip+"/"))) {
			delete(out, p)
		}
	}
	return out
}

// maxHomeLines bounds the scratch-home differences one guard logs.
const maxHomeLines = 40

// guardRepository lists repo's .git, repo's work tree and the scratch home now
// and registers a cleanup -- it runs before scenario.Run removes the scratch
// directories -- that lists them again and logs both as evidence. The scenario
// fails when .git differs at all, or when a work-tree file that existed now is
// changed or removed and is not one of mayChange (slash-separated, relative to
// repo); a file the run added to the work tree, and every difference in the
// scratch home is the run's own and is logged. It fails through s, the
// scenario's TB, so a helper that checks s.Failed in a cleanup registered before
// this one (keepDatabase) sees the guard's failure.
func guardRepository(t *testing.T, s *scenario.S, label, repo string, mayChange ...string) {
	t.Helper()
	dotGit := filepath.Join(repo, ".git")
	gitBefore, workBefore, homeBefore := treeListing(t, dotGit, ""), treeListing(t, repo, ".git"), treeListing(t, s.Home, "")
	s.Cleanup(func() {
		gitAfter, workAfter, homeAfter := treeListing(t, dotGit, ""), treeListing(t, repo, ".git"), treeListing(t, s.Home, "")
		gitDiff := listingDiff(gitBefore, gitAfter)
		t.Logf("evidence: %s .git: %d files before, %d after, %d differences", label, len(gitBefore), len(gitAfter), len(gitDiff))
		for _, d := range gitDiff {
			t.Logf("evidence: %s .git difference: %s", label, d)
		}
		if len(gitDiff) > 0 {
			s.Errorf("%s: the run changed the repository's .git: %v", label, gitDiff)
		}
		workDiff := listingDiff(workBefore, workAfter)
		t.Logf("evidence: %s work tree: %d files before, %d after, %d differences", label, len(workBefore), len(workAfter), len(workDiff))
		for _, d := range workDiff {
			kind, path, _ := strings.Cut(d, " ")
			own := kind == "created" || slices.Contains(mayChange, path)
			t.Logf("evidence: %s work tree difference: %s (%s)", label, d, map[bool]string{true: "the run's own", false: "NOT the run's own"}[own])
			if !own {
				s.Errorf("%s: the run changed %s, a file of the repository it was not asked to change", label, d)
			}
		}
		homeDiff := listingDiff(homeBefore, homeAfter)
		t.Logf("evidence: %s scratch home: %d files before, %d after, %d differences, all the run's own (the home is the scenario's)", label, len(homeBefore), len(homeAfter), len(homeDiff))
		for i, d := range homeDiff {
			if i == maxHomeLines {
				t.Logf("evidence: %s scratch home: %d more differences not listed", label, len(homeDiff)-i)
				break
			}
			t.Logf("evidence: %s scratch home difference: %s", label, d)
		}
	})
}

// TestScratchRepoListings checks the fixture with real git: the work-tree
// listing leaves .git out, and a file written in the work tree is a created
// entry of the work tree and no difference of .git.
func TestScratchRepoListings(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	dir := t.TempDir()
	scratchRepo(t, dir, "core.splitIndex", "true")
	dotGit, work := treeListing(t, filepath.Join(dir, ".git"), ""), treeListing(t, dir, ".git")
	if len(dotGit) == 0 || len(work) != 1 || work["README.md"] == "" {
		t.Fatalf("listings of a fresh repository: .git %d files, work tree %v", len(dotGit), work)
	}
	if err := os.WriteFile(filepath.Join(dir, "own.txt"), []byte("own\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if d := listingDiff(dotGit, treeListing(t, filepath.Join(dir, ".git"), "")); len(d) != 0 {
		t.Errorf(".git differs after a work-tree write: %v", d)
	}
	if d := listingDiff(work, treeListing(t, dir, ".git")); !slices.Equal(d, []string{"created own.txt"}) {
		t.Errorf("work-tree differences %v, want [created own.txt]", d)
	}
	if got := treeListing(t, filepath.Join(dir, "missing"), ""); len(got) != 0 {
		t.Errorf("a missing root lists %v", got)
	}
}

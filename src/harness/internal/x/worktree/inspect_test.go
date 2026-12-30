package worktree_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// TestInspect: a checkout's branch, upstream distance and changed files are read
// for a read-only session too, and only for a live one in a repository.
func TestInspect(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	r.res.Default = sandbox.ReadOnly
	h := r.session(t)
	git(t, r.repo, "checkout", "-q", "-b", "fix/a")
	git(t, r.repo, "update-ref", "refs/remotes/origin/fix/a", "HEAD")
	git(t, r.repo, "config", "remote.origin.url", "https://example.com/o/r")
	git(t, r.repo, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	git(t, r.repo, "branch", "-q", "--set-upstream-to=origin/fix/a")
	write(t, filepath.Join(r.repo, "a.txt"), "two\n")
	git(t, r.repo, "commit", "-q", "-am", "second")

	c := must(r.Inspect(bg, h.ID(), worktree.ReadLimits{}))
	if c.Branch != "fix/a" || c.Upstream != "origin/fix/a" || c.Ahead != 1 || c.Behind != 0 || c.Changed != 0 || c.Remote != "https://example.com/o/r" || c.Commit != git(t, r.repo, "rev-parse", "HEAD") {
		t.Errorf("a clean checkout reads %+v", c)
	}
	if _, err := os.Stat(c.Head); err != nil {
		t.Errorf("the HEAD file: %v", err)
	}
	write(t, filepath.Join(r.repo, "a.txt"), "three\n")
	write(t, filepath.Join(r.repo, "new file.txt"), "new\n")
	git(t, r.repo, "checkout", "-q", "--detach")
	if c = must(r.Inspect(bg, h.ID(), worktree.ReadLimits{})); c.Changed != 2 || c.Branch != "" || c.Upstream != "" {
		t.Errorf("a detached checkout with two changes reads %+v", c)
	}
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Inspect(bg, h.ID(), worktree.ReadLimits{}); !herr.Has(err, worktree.CodeNotFound) {
		t.Errorf("a session that is not live: %v", err)
	}
}

// TestInspectTellsSkippedFilters: a changed file whose filter was not run is told
// apart, wherever the filter is configured, and no other change is.
func TestInspectTellsSkippedFilters(t *testing.T) {
	user := filepath.Join(t.TempDir(), "gitconfig")
	write(t, user, "[filter \"up\"]\n\tclean = tr a-z A-Z\n")
	t.Setenv("GIT_CONFIG_GLOBAL", user)
	r := newRig(t, worktree.Config{})
	write(t, filepath.Join(r.repo, ".gitattributes"), "*.bin filter=up\n*.raw -filter\n")
	for _, f := range []string{"a.bin", "a.raw"} {
		write(t, filepath.Join(r.repo, f), "STORED\n")
	}
	git(t, r.repo, "add", ".")
	git(t, r.repo, "commit", "-q", "-m", "filtered")
	h := r.session(t)
	inspect := func(what string, changed int, skipped bool) {
		t.Helper()
		if c := must(r.Inspect(bg, h.ID(), worktree.ReadLimits{})); c.Changed != changed || c.FiltersSkipped != skipped {
			t.Errorf("%s: %d changed, filters skipped %v; want %d, %v", what, c.Changed, c.FiltersSkipped, changed, skipped)
		}
	}
	write(t, filepath.Join(r.repo, "a.txt"), "changed\n")
	write(t, filepath.Join(r.repo, "a.raw"), "changed\n")
	inspect("changes no filter applies to", 2, false)
	write(t, filepath.Join(r.repo, "a.bin"), "stored\n")
	// A status that may lock the index records a.bin there as unchanged, which it then is for Inspect too.
	if out := git(t, r.repo, "--no-optional-locks", "status", "--porcelain", "a.bin"); out != "" {
		t.Fatalf("the user's Git, which runs the filter, calls a.bin changed: %s", out)
	}
	inspect("a filter of the user's configuration", 3, true)
	git(t, r.repo, "config", "filter.up.clean", "tr a-z A-Z")
	inspect("a filter of the repository's configuration", 3, true)
}

// TestInspectBounds: every file of an untracked directory is counted, up to the
// bound, and Git's output and time are bounded too.
func TestInspectBounds(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	if err := os.MkdirAll(filepath.Join(r.repo, "new", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"new/a", "new/b", "new/deep/c", "new/deep/d"} {
		write(t, filepath.Join(r.repo, filepath.FromSlash(f)), "x\n")
	}
	write(t, filepath.Join(r.repo, "a.txt"), "two\n")
	for _, c := range []struct {
		lim       worktree.ReadLimits
		changed   int
		truncated bool
	}{
		{worktree.ReadLimits{MaxUntracked: 4}, 5, false},
		{worktree.ReadLimits{MaxUntracked: 3}, 4, true},
	} {
		if got := must(r.Inspect(bg, h.ID(), c.lim)); got.Changed != c.changed || got.Truncated != c.truncated {
			t.Errorf("under %+v: %d changed, truncated %v; want %d, %v", c.lim, got.Changed, got.Truncated, c.changed, c.truncated)
		}
	}

	for n := range 60 {
		write(t, filepath.Join(r.repo, "new", fmt.Sprintf("a-file-with-a-long-name-%03d", n)), "x\n")
	}
	if got := must(r.Inspect(bg, h.ID(), worktree.ReadLimits{MaxOutputBytes: 1 << 10})); !got.Truncated || got.Changed == 0 || got.Changed >= 65 {
		t.Errorf("a status over the output limit reads %+v", got)
	}
	short := worktree.ReadLimits{Timeout: time.Nanosecond, Grace: time.Millisecond}
	if _, err := r.Inspect(bg, h.ID(), short); !herr.Has(err, subprocess.ReasonDeadline) {
		t.Errorf("an inspection out of time: %v", err)
	}
	if _, err := r.Bases(bg, h.ID(), "", 20, short); !herr.Has(err, subprocess.ReasonDeadline) {
		t.Errorf("a search out of time: %v", err)
	}
}

// TestInspectTellsNoRepositoryFromAFailure: only a directory outside any
// repository is one, not a repository Git cannot read.
func TestInspectTellsNoRepositoryFromAFailure(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	_, err := r.Inspect(bg, r.open(t, session.Header{Cwd: t.TempDir()}).ID(), worktree.ReadLimits{})
	wantReason(t, err, worktree.CodeNotRepository)
	h := r.session(t)
	write(t, filepath.Join(r.repo, ".git", "config"), "[broken\n")
	_, err = r.Inspect(bg, h.ID(), worktree.ReadLimits{})
	wantReason(t, err, worktree.CodeGit)
	_, err = r.Bases(bg, h.ID(), "", 20, worktree.ReadLimits{})
	wantReason(t, err, worktree.CodeGit)
}

// TestBases: the search finds local and remote branches by a part of their name,
// up to its limit, and never a remote's HEAD.
func TestBases(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	for _, b := range []string{"feature/one", "feature/two", "other"} {
		git(t, r.repo, "branch", b)
	}
	git(t, r.repo, "update-ref", "refs/remotes/origin/feature/three", "HEAD")
	git(t, r.repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/feature/three")
	got := must(r.Bases(bg, h.ID(), "FEATURE", 20, worktree.ReadLimits{}))
	slices.Sort(got)
	if want := []string{"feature/one", "feature/two", "origin/feature/three"}; !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
	if got := must(r.Bases(bg, h.ID(), "", 2, worktree.ReadLimits{})); len(got) != 2 {
		t.Errorf("a limit of 2 found %q", got)
	}
	if got := must(r.Bases(bg, h.ID(), "HEAD", 20, worktree.ReadLimits{})); len(got) != 0 {
		t.Errorf("a remote's HEAD is offered: %q", got)
	}
}

// TestBasesOfACutOutput: a name the output limit cuts through is not offered as
// a branch.
func TestBasesOfACutOutput(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	h := r.session(t)
	head := git(t, r.repo, "rev-parse", "HEAD")
	var refs strings.Builder
	for n := range 60 {
		fmt.Fprintf(&refs, "%s refs/heads/a-branch-with-a-long-name-%03d\n", head, n)
	}
	write(t, filepath.Join(r.repo, ".git", "packed-refs"), refs.String())
	names := strings.Split(git(t, r.repo, "for-each-ref", "--sort=-committerdate", "--format=%(refname:short)", "refs/heads"), "\n")

	// A record is "refs/heads/<name>:\n". The cut falls in the record after 40 whole ones.
	const whole = 40
	before := 0
	for _, n := range names[:whole] {
		before += len("refs/heads/" + n + ":\n")
	}
	next := len("refs/heads/" + names[whole])
	for cut, want := range map[string]struct{ limit, found int }{
		"inside a name":   {before + next - 2, whole},
		"after a name":    {before + next, whole},
		"after its colon": {before + next + 1, whole + 1},
	} {
		got, err := r.Bases(bg, h.ID(), "", 100, worktree.ReadLimits{MaxOutputBytes: want.limit})
		if err != nil || !slices.Equal(got, names[:want.found]) {
			t.Errorf("a cut %s found %q, %v; want the first %d branches", cut, got, err, want.found)
		}
	}
}

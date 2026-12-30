package worktree

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// ReadLimits bound the Git runs of a call that only reads. A zero field is the
// service's own bound, which is made for changing a large tree.
type ReadLimits struct {
	// Timeout and Grace bound one run, MaxOutputBytes what is read of it.
	Timeout, Grace time.Duration
	MaxOutputBytes int
	// MaxUntracked is the most untracked files counted; 0 counts them all.
	MaxUntracked int
}

func (l ReadLimits) over(c Config) Config {
	c.Timeout, c.Grace = cmp.Or(l.Timeout, c.Timeout), cmp.Or(l.Grace, c.Grace)
	c.MaxOutputBytes = cmp.Or(l.MaxOutputBytes, c.MaxOutputBytes)
	return c
}

// Checkout is what Git says about the checkout a session works in.
type Checkout struct {
	Path string
	// Branch is empty when the checkout is detached at Commit, and Commit is empty
	// before the first commit.
	Branch, Commit string
	// Upstream is the branch's remote branch, "" when it has none; Ahead and
	// Behind count the commits of either.
	Upstream      string
	Ahead, Behind int
	// Changed is the number of files that are changed, staged, unmerged or
	// untracked, each file of an untracked directory included. Truncated is set
	// when there are more than were counted.
	Changed   int
	Truncated bool
	// FiltersSkipped is set when a tracked file that differs from the index has a
	// filter attribute. The filter was not run, so ordinary Git may call the file
	// unchanged.
	FiltersSkipped bool
	// Head is the file that names what is checked out: it changes with a switch.
	Head string
	// Remote is the address the branch is pushed to by default, "" without one.
	Remote string
}

// Inspect implements Service.
func (s *Seam) Inspect(ctx context.Context, id session.ID, lim ReadLimits) (Checkout, error) {
	t, err := s.reach(ctx, id, "", lim.over(s.cfg))
	if err != nil {
		return Checkout{}, err
	}
	if err := t.noFilters(ctx, t.from); err != nil {
		return Checkout{}, err
	}
	top, err := t.run(ctx, t.from, "rev-parse", "--show-toplevel")
	if err != nil {
		return Checkout{}, err
	}
	dir, err := t.run(ctx, t.from, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return Checkout{}, err
	}
	out, err := t.run(ctx, top, "status", "--porcelain=v2", "--branch", "--untracked-files=all", "--ignore-submodules=none")
	c := Checkout{Path: filepath.FromSlash(top), Head: filepath.Join(filepath.FromSlash(dir), "HEAD")}
	if out != "" && herr.Has(err, subprocess.ReasonOutputLimit) {
		c.Truncated, err = true, nil
	}
	if err != nil {
		return Checkout{}, err
	}
	untracked := 0
	for _, l := range lines(out) {
		if strings.HasPrefix(l, "? ") {
			if untracked++; lim.MaxUntracked > 0 && untracked > lim.MaxUntracked {
				c.Truncated = true
				continue
			}
		}
		name, isHeader := strings.CutPrefix(l, "# branch.")
		if !isHeader {
			if !strings.HasPrefix(l, "#") {
				c.Changed++
			}
			continue
		}
		name, value, _ := strings.Cut(name, " ")
		switch {
		case name == "oid" && value != "(initial)":
			c.Commit = value
		case name == "head" && value != "(detached)":
			c.Branch = value
		case name == "upstream":
			c.Upstream = value
		case name == "ab":
			ahead, behind, _ := strings.Cut(value, " ")
			c.Ahead, c.Behind = count(ahead), count(behind)
		}
	}
	if c.Changed > 0 {
		if c.FiltersSkipped, err = t.filtered(ctx, top); err != nil {
			return Checkout{}, err
		}
	}
	// It names the default remote and contacts none. With no remote Git answers
	// the name it would have used, or fails.
	remote, err := t.run(ctx, top, "ls-remote", "--get-url")
	if e := (*exitError)(nil); errors.As(err, &e) && strings.Contains(e.stderr, "No remote configured") {
		return c, nil
	}
	if err != nil {
		return Checkout{}, err
	}
	if remote != "origin" {
		c.Remote = remote
	}
	return c, nil
}

// filtered reports whether a changed file of the checkout at top has a filter.
// It asks the attributes and not the configuration: Git LFS puts its filter in
// the user's own configuration, which run hides.
func (g *git) filtered(ctx context.Context, top string) (bool, error) {
	_, err := g.run(ctx, top, "--no-literal-pathspecs", "diff", "--quiet", "--no-ext-diff", "--ignore-submodules=all",
		"--", ".", ":(exclude,attr:!filter)", ":(exclude,attr:-filter)")
	if e := (*exitError)(nil); errors.As(err, &e) && e.code == 1 {
		return true, nil
	}
	return false, err
}

// count is the number of a "+1" or "-2" of git status.
func count(s string) int {
	n := 0
	for _, r := range strings.TrimLeft(s, "+-") {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// Bases implements Service.
func (s *Seam) Bases(ctx context.Context, id session.ID, query string, limit int, lim ReadLimits) ([]string, error) {
	t, err := s.reach(ctx, id, "", lim.over(s.cfg))
	if err != nil {
		return nil, err
	}
	// No ref's name can hold a colon, so one that ends in it was read whole.
	out, err := t.run(ctx, t.from, "for-each-ref", "--sort=-committerdate", "--format=%(refname):", "refs/heads", "refs/remotes")
	if err != nil && (out == "" || !herr.Has(err, subprocess.ReasonOutputLimit)) {
		return nil, err
	}
	query = strings.ToLower(query)
	var found []string
	for _, l := range lines(out) {
		ref, whole := strings.CutSuffix(l, ":")
		if !whole {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/remotes/")
		if strings.HasPrefix(ref, "refs/remotes/") && strings.HasSuffix(ref, "/HEAD") || !strings.Contains(strings.ToLower(name), query) {
			continue
		}
		if len(found) == limit {
			break
		}
		found = append(found, name)
	}
	return found, nil
}

// Removed implements Service.
func (s *Seam) Removed(ctx context.Context, id session.ID) ([]Op, error) {
	return s.j.rows(ctx, func(o Op) bool { return o.Session == id && o.removed() })
}

// Missing implements Service. The row of a removed checkout is running while a
// Restore works on it, and uncertain after one that a crash cut short.
func (s *Seam) Missing(ctx context.Context, id session.ID) (string, error) {
	st, err := s.Of(ctx, id)
	if err != nil || st.Current == nil {
		return "", err
	}
	path := st.Current.Path
	rows, err := s.j.rows(ctx, func(o Op) bool {
		return o.Session == id && o.Path == path && o.Kind != KindEnter && o.State != Retained
	})
	if err != nil || len(rows) == 0 {
		return "", err
	}
	if slices.ContainsFunc(rows, func(o Op) bool { return o.State == Removed }) {
		return path, nil
	}
	fi, err := os.Lstat(path)
	// A recovery is asked about because the directory was not there: one that is by
	// now is Restore's, for its policy or for good, and no reason to leave.
	if errors.Is(err, os.ErrNotExist) || err == nil && fi.IsDir() && workdir.Recovering(ctx) {
		return path, nil
	}
	return "", nil
}

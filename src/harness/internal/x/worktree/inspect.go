package worktree

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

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
	// untracked. Truncated is set when Git listed more than was read.
	Changed   int
	Truncated bool
	// Head is the file that names what is checked out: it changes with a switch.
	Head string
}

// Inspect implements Service.
func (s *Seam) Inspect(ctx context.Context, id session.ID) (Checkout, error) {
	t, err := s.reach(ctx, id, "")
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
	out, err := t.run(ctx, top, "status", "--porcelain=v2", "--branch", "--untracked-files=normal", "--ignore-submodules=none")
	c := Checkout{Path: filepath.FromSlash(top), Head: filepath.Join(filepath.FromSlash(dir), "HEAD")}
	if out != "" && herr.Has(err, subprocess.ReasonOutputLimit) {
		c.Truncated, err = true, nil
	}
	if err != nil {
		return Checkout{}, err
	}
	for _, l := range lines(out) {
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
	return c, nil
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
func (s *Seam) Bases(ctx context.Context, id session.ID, query string, limit int) ([]string, error) {
	t, err := s.reach(ctx, id, "")
	if err != nil {
		return nil, err
	}
	out, err := t.run(ctx, t.from, "for-each-ref", "--sort=-committerdate", "--format=%(refname)", "refs/heads", "refs/remotes")
	if err != nil && (out == "" || !herr.Has(err, subprocess.ReasonOutputLimit)) {
		return nil, err
	}
	query = strings.ToLower(query)
	var found []string
	for _, ref := range lines(out) {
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
	return s.j.rows(ctx, func(o Op) bool { return o.Session == id && o.State == Removed })
}

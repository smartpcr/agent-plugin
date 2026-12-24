package worktree

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// git runs Git under one policy. A start the policy or the sandbox refuses is an
// error; only a helper's network may be allowed for a second try (networked).
type git struct {
	cfg    Config
	sb     sandbox.Service
	policy sandbox.Policy
	// pre are the -c options that turn the repository's filters off.
	pre []string
	// networked, when set, is policy with the network allowed.
	networked func(context.Context) (sandbox.Policy, error)
}

type exitError struct {
	args   []string
	code   int
	stderr string
}

func (e *exitError) Error() string {
	return fmt.Sprintf("git %s: exit %d: %s", strings.Join(e.args, " "), e.code, e.stderr)
}

// run runs git args in dir. Hooks, the filesystem monitor, prompts, transports
// and lazy fetches are off, and only the repository's own configuration is read.
func (g *git) run(ctx context.Context, dir string, args ...string) (string, error) {
	path, err := subprocess.Lookup(g.cfg.GitCommand, subprocess.Env(os.Environ()))
	if err != nil {
		return "", herr.Wrap(CodeGit, err, "git was not found")
	}
	argv := append([]string{path, "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull,
		"-c", "protocol.allow=never", "-c", "submodule.recurse=false"}, g.pre...)
	argv = append(argv, args...)
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Deny: []string{"GIT_*"}, Entries: []string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_LITERAL_PATHSPECS=1", "LC_ALL=C"}})
	l, err := g.sb.Prepare(ctx, g.policy, argv)
	// A backend that cannot deny the network (Windows) runs Git with it allowed
	// and every other confinement kept; Git's own transports are off above.
	if err != nil && g.networked != nil && herr.Kind(err) == sandbox.CodeNetworkUnenforceable {
		if g.policy, err = g.networked(ctx); err != nil {
			return "", err
		}
		g.networked = nil
		l, err = g.sb.Prepare(ctx, g.policy, argv)
	}
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	res, err := subprocess.Run(ctx, subprocess.Spec{Argv: argv, Dir: dir, Env: env, Launch: l},
		subprocess.RunOptions{Timeout: g.cfg.Timeout, Grace: g.cfg.Grace, MaxOutput: g.cfg.MaxOutputBytes})
	if err != nil {
		return "", herr.Wrap(CodeGit, err, "git "+args[0])
	}
	if res.ExitCode != 0 {
		return "", herr.Wrap(CodeGit, &exitError{args, res.ExitCode, strings.TrimSpace(string(res.Stderr.Bytes))}, "git "+args[0])
	}
	return strings.TrimSpace(string(res.Stdout.Bytes)), nil
}

// repository is the main working tree of a repository and its common directory.
type repository struct{ root, common string }

// open finds dir's repository and turns its filters off for the later runs of g.
func (g *git) open(ctx context.Context, dir string) (repository, error) {
	v, err := g.run(ctx, dir, "version")
	if err != nil {
		return repository{}, err
	}
	if !atLeast231(v) {
		return repository{}, herr.Newf(CodeGit, "%s is too old: worktrees need Git 2.31 or newer", v)
	}
	common, err := g.run(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return repository{}, herr.Newf(CodeNotRepository, "%s is in no Git repository: %v", dir, err)
	}
	es, err := g.list(ctx, dir)
	if err != nil {
		return repository{}, err
	}
	if len(es) == 0 || es[0].bare {
		return repository{}, herr.Newf(CodeNotRepository, "the repository of %s has no main working tree", dir)
	}
	return repository{es[0].path, filepath.Clean(filepath.FromSlash(common))}, g.noFilters(ctx, dir)
}

func (g *git) noFilters(ctx context.Context, dir string) error {
	g.pre = nil
	out, err := g.run(ctx, dir, "config", "--name-only", "--list")
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, k := range lines(out) {
		i := strings.LastIndexByte(k, '.')
		if !strings.HasPrefix(k, "filter.") || i <= len("filter") || seen[k[:i]] {
			continue
		}
		seen[k[:i]] = true
		for _, v := range []string{".smudge=", ".clean=", ".process=", ".required=false"} {
			g.pre = append(g.pre, "-c", k[:i]+v)
		}
	}
	return nil
}

func atLeast231(version string) bool {
	f := strings.Fields(version)
	if len(f) < 3 {
		return false
	}
	p := strings.SplitN(f[2], ".", 3)
	if len(p) < 2 {
		return false
	}
	major, err1 := strconv.Atoi(p[0])
	minor, err2 := strconv.Atoi(p[1])
	return err1 == nil && err2 == nil && (major > 2 || major == 2 && minor >= 31)
}

// listed is one entry of git worktree list.
type listed struct {
	path, branch           string
	bare, detached, locked bool
}

func (g *git) list(ctx context.Context, dir string) ([]listed, error) {
	out, err := g.run(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var es []listed
	for _, l := range lines(out) {
		k, v, _ := strings.Cut(l, " ")
		if k == "worktree" {
			es = append(es, listed{path: filepath.Clean(filepath.FromSlash(v))})
			continue
		}
		if len(es) == 0 {
			continue
		}
		e := &es[len(es)-1]
		switch k {
		case "bare":
			e.bare = true
		case "detached":
			e.detached = true
		case "locked":
			e.locked = true
		case "branch":
			e.branch = strings.TrimPrefix(v, "refs/heads/")
		}
	}
	return es, nil
}

// at is the entry of path, and whether any entry has branch checked out.
func at(es []listed, path, branch string) (e listed, found, used bool) {
	for _, x := range es {
		if same(x.path, path) {
			e, found = x, true
		}
		used = used || x.branch == branch
	}
	return e, found, used
}

// tip is the commit branch points at, "" when there is no such branch.
func (g *git) tip(ctx context.Context, dir, branch string) (string, error) {
	return g.run(ctx, dir, "for-each-ref", "--format=%(objectname)", "refs/heads/"+branch)
}

// dropBranch deletes branch when it still points at base and no worktree has it
// checked out; Git compares and deletes in one step. A branch with a commit of
// its own always stays.
func (g *git) dropBranch(ctx context.Context, dir, branch, base string) error {
	es, err := g.list(ctx, dir)
	if err != nil {
		return err
	}
	if _, _, used := at(es, "", branch); used {
		return nil
	}
	if t, err := g.tip(ctx, dir, branch); err != nil || t != base {
		return err
	}
	_, err = g.run(ctx, dir, "update-ref", "-d", "refs/heads/"+branch, base)
	return err
}

// checkout fills a worktree added with --no-checkout.
func (g *git) checkout(ctx context.Context, path string) error {
	_, err := g.run(ctx, path, "reset", "--hard", "--quiet")
	return err
}

func (g *git) dirty(ctx context.Context, path string) (bool, error) {
	out, err := g.run(ctx, path, "status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none")
	return out != "", err
}

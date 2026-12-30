package worktree

import (
	"context"
	"errors"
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
// error, never tried again with less confinement.
type git struct {
	cfg    Config
	sb     sandbox.Service
	policy sandbox.Policy
	// noFilter is the environment that turns the repository's filters off. A -c
	// option would end the key at its first "=", which a filter's name may have.
	noFilter []string
	// shell starts Git from Git for Windows' own shell: Git opens the null
	// device for writing as it starts, which the Windows sandbox lets a session's
	// command do only below that shell.
	shell bool
}

type exitError struct {
	args   []string
	code   int
	stderr string
}

func (e *exitError) Error() string {
	return fmt.Sprintf("git %s: exit %d: %s", strings.Join(e.args, " "), e.code, e.stderr)
}

// unsure reports whether err leaves open what Git did: it was stopped, rather
// than refused a start or ended by itself.
func unsure(err error) bool {
	if e := (*exitError)(nil); errors.As(err, &e) {
		return e.code < 0 || e.code > 128 // 128 is Git's own fatal error
	}
	return herr.Has(err, CodeGit)
}

// run runs git args in dir. Hooks, the filesystem monitor, prompts, transports
// and lazy fetches are off, and only the repository's own configuration is read.
// Next to the error of a run that was stopped is what Git had written by then.
func (g *git) run(ctx context.Context, dir string, args ...string) (string, error) {
	path, err := subprocess.Lookup(g.cfg.GitCommand, subprocess.Env(os.Environ()))
	if err != nil {
		return "", herr.Wrap(CodeGit, err, "git was not found")
	}
	argv := append([]string{path, "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull,
		"-c", "protocol.allow=never", "-c", "submodule.recurse=false"}, args...)
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Deny: []string{"GIT_*"}, Entries: append([]string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0", "GIT_NO_LAZY_FETCH=1", "GIT_LITERAL_PATHSPECS=1", "LC_ALL=C"}, g.noFilter...)})
	if sh := gitShell(path); g.shell && sh != "" {
		argv = []string{sh, "-c", "exec " + quoted(argv)}
		// The shell would rewrite what looks like a path, in a filter's name too.
		env = append(env, "MSYS2_ARG_CONV_EXCL=*", "MSYS2_ENV_CONV_EXCL=GIT_CONFIG_KEY_")
	}
	l, err := g.sb.Prepare(ctx, g.policy, argv)
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	res, err := subprocess.Run(ctx, subprocess.Spec{Argv: argv, Dir: dir, Env: env, Launch: l},
		subprocess.RunOptions{Timeout: g.cfg.Timeout, Grace: g.cfg.Grace, MaxOutput: g.cfg.MaxOutputBytes})
	if err != nil {
		return strings.TrimSpace(string(res.Stdout.Bytes)), herr.Wrap(CodeGit, err, "git "+args[0])
	}
	if res.ExitCode != 0 {
		return "", herr.Wrap(CodeGit, &exitError{args, res.ExitCode, strings.TrimSpace(string(res.Stderr.Bytes))}, "git "+args[0])
	}
	return strings.TrimSpace(string(res.Stdout.Bytes)), nil
}

// gitShell is the shell Git for Windows ships for the git.exe at path, or "".
func gitShell(path string) string {
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		sh := filepath.Join(dir, "usr", "bin", "sh.exe")
		if fi, err := os.Stat(sh); err == nil && fi.Mode().IsRegular() {
			return sh
		}
	}
	return ""
}

// quoted is argv as words of a POSIX shell, each taken literally.
func quoted(argv []string) string {
	words := make([]string, len(argv))
	for i, a := range argv {
		words[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(words, " ")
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
	if e := (*exitError)(nil); errors.As(err, &e) && strings.Contains(e.stderr, "not a git repository") {
		return repository{}, herr.Newf(CodeNotRepository, "%s is in no Git repository: %v", dir, err)
	}
	if err != nil {
		return repository{}, err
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

// noFilters turns off, for the later runs of g, the filters configured in dir
// too. A worktree can have some of its own (config.worktree, includeIf), so it is
// called again there before a command that may run one. The list still includes
// what g had off already, and a failure leaves that off.
func (g *git) noFilters(ctx context.Context, dir string) error {
	out, err := g.run(ctx, dir, "config", "--name-only", "--list")
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var off []string
	n := 0
	for _, k := range lines(out) {
		i := strings.LastIndexByte(k, '.')
		if !strings.HasPrefix(k, "filter.") || i <= len("filter") || seen[k[:i]] {
			continue
		}
		seen[k[:i]] = true
		for _, o := range [][2]string{{".smudge", ""}, {".clean", ""}, {".process", ""}, {".required", "false"}} {
			off = append(off, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s%s", n, k[:i], o[0]),
				fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n, o[1]))
			n++
		}
	}
	g.noFilter = append(off, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n))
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

// What an operation made carries its ID, so it can be told, after a crash too,
// from what somebody made in its place: the branch in the reflog entry Git
// writes along with it, the checkout in a ref of its own (refs/worktree), which
// Git keeps in the checkout's registration. Both go with what they mark.
func branchMark(op Op) string   { return "dsh worktree " + op.ID }
func checkoutMark(op Op) string { return "refs/worktree/dsh/" + op.ID }

// makeBranch makes op's branch at its base; Git refuses when there is one.
func (g *git) makeBranch(ctx context.Context, op Op) error {
	_, err := g.run(ctx, op.Repository, "update-ref", "--create-reflog", "-m", branchMark(op),
		"refs/heads/"+op.Branch, op.Base, strings.Repeat("0", len(op.Base)))
	return err
}

// madeBranch reports whether op made its branch and nobody has changed it, or
// made it again, since.
func (g *git) madeBranch(ctx context.Context, op Op) (bool, error) {
	if t, err := g.tip(ctx, op.Repository, op.Branch); err != nil || t != op.Base {
		return false, err
	}
	last, err := g.run(ctx, op.Repository, "log", "-g", "-1", "--no-show-signature", "--format=%gs", "refs/heads/"+op.Branch, "--")
	return last == branchMark(op), err
}

func (g *git) markCheckout(ctx context.Context, op Op) error {
	_, err := g.run(ctx, op.Path, "update-ref", checkoutMark(op), op.Base)
	return err
}

// madeCheckout reports whether the checkout at op's path is the one op made.
func (g *git) madeCheckout(ctx context.Context, op Op) (bool, error) {
	out, err := g.run(ctx, op.Path, "for-each-ref", "--format=%(refname)", checkoutMark(op))
	return out == checkoutMark(op), err
}

// dropBranch deletes op's branch when op made it, it still points at its base
// and no worktree has it checked out; Git compares and deletes in one step. Any
// other branch stays.
func (g *git) dropBranch(ctx context.Context, op Op) error {
	es, err := g.list(ctx, op.Repository)
	if err != nil {
		return err
	}
	if _, _, used := at(es, "", op.Branch); used {
		return nil
	}
	if ours, err := g.madeBranch(ctx, op); err != nil || !ours {
		return err
	}
	_, err = g.run(ctx, op.Repository, "update-ref", "-d", "refs/heads/"+op.Branch, op.Base)
	return err
}

// checkout fills a worktree added with --no-checkout. Unlike reset --hard it
// keeps what an index already there has staged.
func (g *git) checkout(ctx context.Context, path string) error {
	if err := g.noFilters(ctx, path); err != nil {
		return err
	}
	_, err := g.run(ctx, path, "checkout", "--quiet")
	return err
}

// unfilled reports whether the checkout at path never had an index, which Git
// writes as it first fills one: nothing can have been staged in it.
func (g *git) unfilled(ctx context.Context, path string) (bool, error) {
	index, err := g.run(ctx, path, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		return false, err
	}
	return absent(filepath.FromSlash(index))
}

func absent(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	return false, err
}

// abandoned reports whether the registration Git still has for op's path, whose
// directory is gone, is of the checkout op made and has nothing staged: Git
// forgets the index with it.
func (g *git) abandoned(ctx context.Context, op Op) (bool, error) {
	pool := filepath.Join(op.CommonDir, "worktrees")
	ds, err := os.ReadDir(pool)
	if err != nil {
		return false, err
	}
	for _, d := range ds {
		admin := filepath.Join(pool, d.Name())
		b, err := os.ReadFile(filepath.Join(admin, "gitdir"))
		if err != nil {
			continue
		}
		link := filepath.FromSlash(strings.TrimSpace(string(b)))
		if !filepath.IsAbs(link) {
			link = filepath.Join(admin, link)
		}
		if !same(filepath.Dir(link), op.Path) {
			continue
		}
		of := "--git-dir=" + filepath.ToSlash(admin)
		mark, err := g.run(ctx, op.Repository, of, "for-each-ref", "--format=%(refname)", checkoutMark(op))
		if err != nil || mark != checkoutMark(op) {
			return false, err
		}
		if none, err := absent(filepath.Join(admin, "index")); none || err != nil {
			return none, err
		}
		_, err = g.run(ctx, op.Repository, of, "diff-index", "--cached", "--quiet", "HEAD")
		if e := (*exitError)(nil); errors.As(err, &e) && e.code == 1 {
			return false, nil
		}
		return err == nil, err
	}
	return false, nil
}

// maxDirtyFiles is how many files of a dirty checkout are named.
const maxDirtyFiles = 20

// dirty names what the checkout at path has changed or untracked, as Git quotes
// it, the first maxDirtyFiles of them; none when it is clean. Any output says it
// is dirty, also when there is more of it than a run may write.
func (g *git) dirty(ctx context.Context, path string) ([]string, error) {
	if err := g.noFilters(ctx, path); err != nil {
		return nil, err
	}
	out, err := g.run(ctx, path, "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil && (out == "" || !herr.Has(err, subprocess.ReasonOutputLimit)) {
		return nil, err
	}
	var files []string
	for l := range strings.Lines(out) {
		if len(files) == maxDirtyFiles {
			break
		}
		// run trims its output, so the first line may have lost its leading space.
		if _, name, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
			files = append(files, strings.TrimSpace(name))
		}
	}
	if out != "" && len(files) == 0 {
		files = []string{strings.TrimSpace(out)}
	}
	return files, nil
}

//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 4.3 "Default Build Cloud Module Check on Main" (P-127) reads its facts
// from git, gh and the Go toolchain. "This stage's PR head" is the stage PR's
// head, fetched as refs/remotes/origin/pr/<n>. Its go commands run in fresh
// clean checkouts of that head: a git worktree on this Windows host and a
// shallow ext4 checkout in the lane machine's WSL distribution.

const (
	dbcFeature = "cloud_platform_model_credentials_default_build_cloud_module_check_on_main.feature"
	dbcBranch  = "ws/harness-DSH-M5/phase-cloud-platform-model-credentials-stage-default-build-cloud-module-check-on-main"
	dbcTest    = "tools/harness-gate/modcheck/default_build_test.go"
	dbcGolden  = "tools/harness-gate/modcheck/testdata/default_cloud_modules.golden"
	dbcTestOID = "6113de5ac1a59831151371828b24a5f0cfaabad4"
	dbcGoldOID = "e5b267421247e0db7199c82d908c543722c7036f"
	dbcGoldTxt = "# cloud vendor modules in the default build"
	dbcPkg     = "github.com/smartpcr/agent-plugin/tools/harness-gate/modcheck"
	dbcMerger  = "forge-merger@local"
	dbcLabel   = "clean Forge merge (P-57), ungated"
	dbcBlockT  = "Default-build cloud check (P-127)"

	dbcRun = `^(TestDefaultBuildHasNoCloudModule|TestDefaultBuildFilterUsesTheRegistry)$`
	dbcCmd = "GOWORK=off go -C tools/harness-gate test -count=1 -v -run '" + dbcRun + "' ./modcheck"

	dbcDistroEnv = "DSH_E2E_DBC_WSL_DISTRO"
	dbcDistro    = "Ubuntu-24.04"
	dbcWSLGoBin  = "/usr/local/go/bin"
	dbcCmdLimit  = 20 * time.Minute
	dbcTraceMax  = 40
)

var (
	dbcPaths = []string{dbcTest, dbcGolden}
	dbcTests = []string{"TestDefaultBuildHasNoCloudModule", "TestDefaultBuildFilterUsesTheRegistry"}
	// The lane limits every go command runs under (16 of the machine's cores).
	dbcLaneEnv = []string{"GOWORK=off", "GOFLAGS=-p=16", "GOMAXPROCS=16"}
	dbcHexRe   = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// ---- the stage's shared facts ----

type dbcSuite struct {
	once sync.Once
	err  error
	root string // repository top level
	comm string // git common dir, absolute
	slug string // owner/name of origin
	pr   int
	head string

	bodyOnce sync.Once
	body     string
	bodyErr  error
}

var dbc = &dbcSuite{}

func (s *dbcSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *dbcSuite) setup() error {
	for _, tool := range []string{"git", "gh", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("fail (preflight: %s): %v", tool, err)
		}
	}
	top, err := dbcOut("", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %v", err)
	}
	s.root = filepath.FromSlash(strings.TrimSpace(top))
	comm, err := s.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	s.comm = strings.TrimSpace(comm)
	url, err := s.git("remote", "get-url", "origin")
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`github\.com[:/]([^/]+/[^/]+?)(\.git)?/?$`).FindStringSubmatch(strings.TrimSpace(url))
	if m == nil {
		return fmt.Errorf("fail (preflight: origin): %q is no GitHub remote", strings.TrimSpace(url))
	}
	s.slug = m[1]
	fmt.Printf("    $ git fetch origin main\n")
	if _, err := s.git("fetch", "-q", "origin", "+refs/heads/main:refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	fmt.Printf("    $ gh pr list -R %s --head %s --state all\n", s.slug, dbcBranch)
	out, err := dbcOut(s.root, "gh", "pr", "list", "-R", s.slug, "--head", dbcBranch, "--state", "all", "--json", "number,headRefOid", "--limit", "5")
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil || len(prs) == 0 {
		return fmt.Errorf("no PR has the head branch %s (%v)", dbcBranch, err)
	}
	s.pr = prs[0].Number
	ref := fmt.Sprintf("refs/remotes/origin/pr/%d", s.pr)
	fmt.Printf("    $ git fetch origin refs/pull/%d/head\n", s.pr)
	if _, err := s.git("fetch", "-q", "origin", fmt.Sprintf("+refs/pull/%d/head:%s", s.pr, ref)); err != nil {
		return fmt.Errorf("fail (preflight: network): %v", err)
	}
	if s.head, err = s.rev(ref); err != nil {
		return err
	}
	if s.head != prs[0].HeadRefOid {
		return fmt.Errorf("PR #%d's head is %s, the fetched ref %s", s.pr, prs[0].HeadRefOid, s.head)
	}
	fmt.Printf("    | PR #%d, head %s\n", s.pr, s.head)
	return nil
}

// fullHistory checks the clone is not shallow and origin/main is fetched.
func (s *dbcSuite) fullHistory() (string, error) {
	if err := s.ready(); err != nil {
		return "", err
	}
	shallow, err := s.git("rev-parse", "--is-shallow-repository")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(shallow) != "false" {
		return "", fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow")
	}
	main, err := s.rev("refs/remotes/origin/main")
	if err != nil {
		return "", fmt.Errorf("origin/main is not fetched: %v", err)
	}
	return main, nil
}

func dbcEnv(base []string, set ...string) []string {
	var env []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(set, func(s string) bool { return strings.EqualFold(strings.SplitN(s, "=", 2)[0], k) }) {
			env = append(env, kv)
		}
	}
	return append(env, set...)
}

// dbcOut runs name in dir and returns its stdout; a failure carries the stderr.
func dbcOut(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = dbcEnv(os.Environ(), "GOWORK=off", "GH_PROMPT_DISABLED=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return string(b), fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, dbcTail(stderr.String(), 15))
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

func (s *dbcSuite) git(args ...string) (string, error) { return dbcOut(s.root, "git", args...) }

// gitExit runs git and returns its exit code with its output, for commands
// whose exit code is the fact (diff --exit-code, merge-base --is-ancestor).
func (s *dbcSuite) gitExit(args ...string) (int, string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = s.root
	b, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, string(b), nil
	case errors.As(err, &ee):
		return ee.ExitCode(), string(b), nil
	default:
		return -1, string(b), fmt.Errorf("git %s: %v", strings.Join(args, " "), err)
	}
}

func (s *dbcSuite) rev(r string) (string, error) {
	out, err := s.git("rev-parse", "--verify", "-q", r+"^{commit}")
	return strings.TrimSpace(out), err
}

func (s *dbcSuite) lines(args ...string) ([]string, error) {
	out, err := s.git(args...)
	if err != nil {
		return nil, err
	}
	return dbcLines(out), nil
}

func (s *dbcSuite) prBody() (string, error) {
	s.bodyOnce.Do(func() {
		fmt.Printf("    $ gh pr view %d --json body\n", s.pr)
		s.body, s.bodyErr = dbcOut(s.root, "gh", "pr", "view", strconv.Itoa(s.pr), "-R", s.slug, "--json", "body", "--jq", ".body")
		if s.bodyErr != nil {
			s.bodyErr = fmt.Errorf("fail (preflight: gh): %v", s.bodyErr)
		}
	})
	return s.body, s.bodyErr
}

func dbcLines(out string) []string {
	var ls []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			ls = append(ls, l)
		}
	}
	return ls
}

func dbcTail(s string, n int) string {
	ls := strings.Split(strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
	if len(ls) > n {
		ls = append([]string{fmt.Sprintf("(%d earlier lines)", len(ls)-n)}, ls[len(ls)-n:]...)
	}
	return strings.Join(ls, "\n")
}

// ---- Forge's clean merges of main (P-57) ----

type dbcMerge struct {
	commit, p1, p2, author, tree string
	mtExit                       int
	mtTree                       string
	err                          error // why it is not a clean Forge merge of main
}

// cleanMerge reads c, the commit after prev on the first-parent chain, as
// P-57 defines a clean Forge merge of main.
func (s *dbcSuite) cleanMerge(c, prev string) dbcMerge {
	m := dbcMerge{commit: c, mtExit: -1}
	info, err := s.git("log", "-1", "--format=%P%n%ae%n%T", c)
	if err != nil {
		m.err = err
		return m
	}
	f := strings.Split(strings.TrimRight(info, "\n"), "\n")
	if len(f) != 3 {
		m.err = fmt.Errorf("git log of %s printed %q", c, info)
		return m
	}
	parents := strings.Fields(f[0])
	m.author, m.tree = f[1], f[2]
	if len(parents) != 2 {
		m.err = fmt.Errorf("%s has %d parents, not two", c[:12], len(parents))
		return m
	}
	m.p1, m.p2 = parents[0], parents[1]
	var bad []string
	if m.author != dbcMerger {
		bad = append(bad, fmt.Sprintf("its author is %s, not %s", m.author, dbcMerger))
	}
	if m.p1 != prev {
		bad = append(bad, fmt.Sprintf("its parent 1 %s is not %s, the commit before it on the chain", m.p1[:12], prev[:12]))
	}
	if code, _, err := s.gitExit("merge-base", "--is-ancestor", m.p2, "refs/remotes/origin/main"); err != nil || code != 0 {
		bad = append(bad, fmt.Sprintf("its parent 2 %s is not on origin/main (exit %d, %v)", m.p2[:12], code, err))
	}
	code, out, err := s.gitExit("merge-tree", "--write-tree", m.p1, m.p2)
	m.mtExit = code
	if ls := dbcLines(out); len(ls) > 0 {
		m.mtTree = strings.TrimSpace(ls[0])
	}
	if err != nil || code != 0 || m.mtTree != m.tree {
		bad = append(bad, fmt.Sprintf("git merge-tree --write-tree of its parents exits %d and prints %q, not its tree %s (%v)", code, m.mtTree, m.tree, err))
	}
	if len(bad) > 0 {
		m.err = fmt.Errorf("%s is no clean Forge merge of main (P-57): %s", c[:12], strings.Join(bad, "; "))
	}
	return m
}

// ---- scenario 1: the branch's two files ----

type dbcFilesState struct {
	s     *dbcSuite
	mb    string
	list  []string
	blobs map[string]string
}

func (st *dbcFilesState) given() error {
	main, err := st.s.fullHistory()
	if err != nil {
		return err
	}
	fmt.Printf("    | full-history clone, origin/main %s, PR #%d head %s\n", main[:12], st.s.pr, st.s.head[:12])
	return nil
}

// listDiff lists the stage's name-status diff from its merge base. Every
// first-parent merge after the merge base must be a clean Forge merge of
// main, so it adds nothing but main's commits and is excluded.
func (st *dbcFilesState) listDiff() error {
	mb, err := st.s.git("merge-base", "refs/remotes/origin/main", st.s.head)
	if err != nil {
		return err
	}
	st.mb = strings.TrimSpace(mb)
	fmt.Printf("    $ git merge-base origin/main %s -> %s\n", st.s.head[:12], st.mb[:12])
	chain, err := st.s.lines("rev-list", "--first-parent", "--reverse", "--parents", st.s.head, "^"+st.mb)
	if err != nil {
		return err
	}
	for _, l := range chain {
		f := strings.Fields(l)
		switch len(f) - 1 {
		case 1:
			fmt.Printf("    | %s: a commit of the stage\n", f[0][:12])
		case 2:
			if m := st.s.cleanMerge(f[0], f[1]); m.err != nil {
				return m.err
			}
			fmt.Printf("    | %s: a clean Forge merge of main %s (P-57), excluded\n", f[0][:12], f[2][:12])
		default:
			return fmt.Errorf("%s has %d parents", f[0][:12], len(f)-1)
		}
	}
	fmt.Printf("    $ git diff --name-status %s %s\n", st.mb[:12], st.s.head[:12])
	if st.list, err = st.s.lines("diff", "--name-status", st.mb, st.s.head); err != nil {
		return err
	}
	for _, p := range st.list {
		fmt.Printf("    | %s\n", p)
	}
	return nil
}

func (st *dbcFilesState) readBlobs() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	st.blobs = map[string]string{}
	for _, p := range dbcPaths {
		out, err := st.s.git("rev-parse", st.s.head+":"+p)
		if err != nil {
			return err
		}
		st.blobs[p] = strings.TrimSpace(out)
		fmt.Printf("    $ git rev-parse HEAD:%s -> %s\n", p, st.blobs[p])
	}
	return nil
}

func dbcNameStatus(list []string) error {
	var got []string
	for _, l := range list {
		f := strings.Fields(l)
		got = append(got, strings.Join(f, " "))
	}
	want := []string{"A " + dbcTest, "A " + dbcGolden}
	if !slices.Equal(got, want) {
		return fmt.Errorf("the branch's name-status diff is %q, want exactly %q", got, want)
	}
	return nil
}

func (st *dbcFilesState) listOK() error {
	if st.list == nil {
		return fmt.Errorf("the stage's diff is not listed")
	}
	return dbcNameStatus(st.list)
}

func (st *dbcFilesState) blobsOK() error {
	want := map[string]string{dbcTest: dbcTestOID, dbcGolden: dbcGoldOID}
	for _, p := range dbcPaths {
		if st.blobs[p] != want[p] {
			return fmt.Errorf("HEAD:%s is blob %q, want a88ed931's %s", p, st.blobs[p], want[p])
		}
	}
	for _, p := range dbcPaths {
		out, err := st.s.git("rev-parse", "a88ed931:"+p)
		if err != nil {
			return fmt.Errorf("read a88ed931's %s: %v", p, err)
		}
		if strings.TrimSpace(out) != want[p] {
			return fmt.Errorf("a88ed931:%s is %s, not %s", p, strings.TrimSpace(out), want[p])
		}
	}
	return nil
}

// ---- scenario 2: the two tests on each host ----

type dbcRunOut struct {
	out  string
	exit int
	took time.Duration
}

type dbcHost struct {
	name    string
	dir     string
	command func(ctx context.Context, env []string, argv ...string) *exec.Cmd
	read    func(rel string) (string, error)
	remove  func() error

	blob   string
	golden string
	test   dbcRunOut
	status string
	ran    bool
}

func (h *dbcHost) run(env []string, argv ...string) dbcRunOut {
	ctx, cancel := context.WithTimeout(context.Background(), dbcCmdLimit)
	defer cancel()
	start := time.Now()
	b, err := h.command(ctx, env, argv...).CombinedOutput()
	r := dbcRunOut{out: strings.ReplaceAll(string(b), "\r\n", "\n"), took: time.Since(start)}
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		r.exit = ee.ExitCode()
	default:
		r.exit = -1
		r.out += "\n" + err.Error()
	}
	if ctx.Err() != nil {
		r.out += "\n(stopped after " + dbcCmdLimit.String() + ")"
		if r.exit == 0 {
			r.exit = -1
		}
	}
	return r
}

func (h *dbcHost) output(argv ...string) (string, error) {
	r := h.run(nil, argv...)
	if r.exit != 0 {
		return r.out, fmt.Errorf("%s: %s exited %d\n%s", h.name, strings.Join(argv, " "), r.exit, dbcTail(r.out, 15))
	}
	return r.out, nil
}

func (h *dbcHost) verify(head string) error {
	got, err := h.output("git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if strings.TrimSpace(got) != head {
		return fmt.Errorf("%s: the checkout %s is at %s, not %s", h.name, h.dir, strings.TrimSpace(got), head)
	}
	st, err := h.output("git", "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if strings.TrimSpace(st) != "" {
		return fmt.Errorf("%s: the checkout %s is not clean:\n%s", h.name, h.dir, dbcTail(st, 15))
	}
	fmt.Printf("    | %s: fresh checkout %s at %s, git status --porcelain --untracked-files=all prints nothing\n", h.name, h.dir, head[:12])
	return nil
}

func (s *dbcSuite) windowsCheckout() (*dbcHost, error) {
	if runtime.GOOS != "windows" {
		return nil, fmt.Errorf("fail (preflight: service:windows-host): this host is %s; run the suite on the lane machine's Windows host", runtime.GOOS)
	}
	tmp, err := os.MkdirTemp("", "dbc-")
	if err != nil {
		return nil, err
	}
	wt := filepath.Join(tmp, "wt")
	fmt.Printf("    $ git worktree add --detach %s %s\n", wt, s.head[:12])
	if _, err := s.git("worktree", "add", "--detach", wt, s.head); err != nil {
		os.RemoveAll(tmp)
		return nil, err
	}
	h := &dbcHost{name: "Windows", dir: wt}
	h.command = func(ctx context.Context, env []string, argv ...string) *exec.Cmd {
		c := exec.CommandContext(ctx, argv[0], argv[1:]...)
		c.Dir = wt
		c.Env = dbcEnv(os.Environ(), env...)
		return c
	}
	h.read = func(rel string) (string, error) {
		b, err := os.ReadFile(filepath.Join(wt, filepath.FromSlash(rel)))
		return string(b), err
	}
	h.remove = func() error {
		_, err := s.git("worktree", "remove", "--force", wt)
		os.RemoveAll(tmp)
		s.git("worktree", "prune")
		return err
	}
	if err := h.verify(s.head); err != nil {
		h.remove()
		return nil, err
	}
	return h, nil
}

// dbcWSLSetup checks the head out on the distribution's ext4 file system from
// the Windows repository, and prints the directory.
const dbcWSLSetup = `set -eu
mkdir -p "$HOME/.cache/dsh-e2e"
d=$(mktemp -d "$HOME/.cache/dsh-e2e/dbc.XXXXXX")
trap 'rm -rf "$d"' ERR
git init -q "$d/r"
git -C "$d/r" fetch -q --depth 1 "$1" "$2"
git -C "$d/r" -c advice.detachedHead=false checkout -q --detach FETCH_HEAD
printf '%s\n' "$d"`

func (s *dbcSuite) wslCheckout() (*dbcHost, error) {
	if _, err := exec.LookPath("wsl.exe"); err != nil {
		return nil, fmt.Errorf("fail (preflight: service:linux-wsl): %v", err)
	}
	distro := dbcDistro
	if d := strings.TrimSpace(os.Getenv(dbcDistroEnv)); d != "" {
		distro = d
	}
	src, err := dbcOut(s.root, "wsl.exe", "-d", distro, "-e", "wslpath", "-a", filepath.ToSlash(s.comm))
	if err != nil {
		return nil, fmt.Errorf("fail (preflight: service:linux-wsl): %v", err)
	}
	fmt.Printf("    $ [WSL %s] git init && git fetch --depth 1 %s %s && git checkout --detach FETCH_HEAD\n", distro, strings.TrimSpace(src), s.head[:12])
	setup := exec.Command("wsl.exe", "-d", distro, "-e", "bash", "-c", dbcWSLSetup, "_", strings.TrimSpace(src), s.head)
	setup.Dir = s.root
	var stdout, stderr bytes.Buffer
	setup.Stdout, setup.Stderr = &stdout, &stderr
	if err := setup.Run(); err != nil {
		return nil, fmt.Errorf("checking %s out in WSL %s: %v\n%s%s", s.head[:12], distro, err, stdout.String(), stderr.String())
	}
	var d string
	for _, l := range dbcLines(stdout.String()) {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "/") && strings.Contains(l, "/.cache/dsh-e2e/dbc.") {
			d = l
		}
	}
	if d == "" {
		return nil, fmt.Errorf("checking %s out in WSL printed no directory:\n%s\n%s", s.head[:12], stdout.String(), stderr.String())
	}
	wslPath := dbcWSLGoBin + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	h := &dbcHost{name: "WSL", dir: d + "/r"}
	h.command = func(ctx context.Context, env []string, argv ...string) *exec.Cmd {
		a := append([]string{"-d", distro, "--cd", h.dir, "-e", "env", "PATH=" + wslPath}, env...)
		return exec.CommandContext(ctx, "wsl.exe", append(a, argv...)...)
	}
	h.read = func(rel string) (string, error) { return h.output("cat", path.Join(h.dir, rel)) }
	h.remove = func() error {
		_, err := dbcOut(s.root, "wsl.exe", "-d", distro, "-e", "rm", "-rf", d)
		return err
	}
	if err := h.verify(s.head); err != nil {
		h.remove()
		return nil, err
	}
	return h, nil
}

type dbcHostState struct {
	s       *dbcSuite
	hosts   []*dbcHost
	cleanup []func()
}

func (st *dbcHostState) close() {
	for i := len(st.cleanup) - 1; i >= 0; i-- {
		st.cleanup[i]()
	}
	st.cleanup, st.hosts = nil, nil
}

func (st *dbcHostState) checkouts() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	var (
		wg         sync.WaitGroup
		win, wsl   *dbcHost
		werr, lerr error
	)
	wg.Add(2)
	go func() { defer wg.Done(); win, werr = st.s.windowsCheckout() }()
	go func() { defer wg.Done(); wsl, lerr = st.s.wslCheckout() }()
	wg.Wait()
	for _, h := range []*dbcHost{win, wsl} {
		if h != nil {
			st.hosts = append(st.hosts, h)
			st.cleanup = append(st.cleanup, func() {
				if err := h.remove(); err != nil {
					fmt.Printf("    | removing the %s checkout %s: %v\n", h.name, h.dir, err)
				}
			})
		}
	}
	return errors.Join(werr, lerr)
}

func (st *dbcHostState) each(fn func(h *dbcHost) error) error {
	if len(st.hosts) != 2 {
		return fmt.Errorf("%d host checkouts, want the Windows host's and the WSL distribution's", len(st.hosts))
	}
	errs := make([]error, len(st.hosts))
	var wg sync.WaitGroup
	for i, h := range st.hosts {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = fn(h) }()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (st *dbcHostState) readGolden() error {
	return st.each(func(h *dbcHost) error {
		out, err := h.output("git", "rev-parse", "HEAD:"+dbcGolden)
		if err != nil {
			return err
		}
		h.blob = strings.TrimSpace(out)
		if h.golden, err = h.read(dbcGolden); err != nil {
			return fmt.Errorf("%s: read %s: %v", h.name, dbcGolden, err)
		}
		fmt.Printf("    | [%s] git rev-parse HEAD:%s -> %s; %d bytes\n", h.name, dbcGolden, h.blob, len(h.golden))
		return nil
	})
}

func (st *dbcHostState) runTests() error {
	return st.each(func(h *dbcHost) error {
		fmt.Printf("    $ [%s] %s\n", h.name, dbcCmd)
		h.test = h.run(dbcLaneEnv, "go", "-C", "tools/harness-gate", "test", "-count=1", "-v", "-run", dbcRun, "./modcheck")
		h.ran = true
		fmt.Printf("    | [%s] exit %d after %.1fs\n", h.name, h.test.exit, h.test.took.Seconds())
		for _, l := range dbcLines(h.test.out) {
			if strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "ok") || strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "panic:") {
				fmt.Printf("    | [%s] %s\n", h.name, l)
			}
		}
		st, err := h.output("git", "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			return err
		}
		h.status = st
		return nil
	})
}

func (st *dbcHostState) goldenOK() error {
	return st.each(func(h *dbcHost) error {
		if h.blob != dbcGoldOID {
			return fmt.Errorf("%s: the golden is blob %q, want %s", h.name, h.blob, dbcGoldOID)
		}
		if ls := strings.Split(strings.TrimRight(strings.ReplaceAll(h.golden, "\r\n", "\n"), "\n"), "\n"); len(ls) != 1 || ls[0] != dbcGoldTxt {
			return fmt.Errorf("%s: the golden reads %q, want the one line %q", h.name, h.golden, dbcGoldTxt)
		}
		return nil
	})
}

// dbcRunPassed checks a -v run of the two tests: exit 0, both PASS lines and
// the package's ok line, and no FAIL or SKIP line.
func dbcRunPassed(r dbcRunOut) error {
	var bad []string
	if r.exit != 0 {
		bad = append(bad, fmt.Sprintf("exit %d", r.exit))
	}
	for _, n := range dbcTests {
		if !regexp.MustCompile(`(?m)^--- PASS: ` + n + ` \(`).MatchString(r.out) {
			bad = append(bad, "no --- PASS: "+n)
		}
	}
	if !regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(dbcPkg) + `\s`).MatchString(r.out) {
		bad = append(bad, "no ok line for "+dbcPkg)
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s\n%s", strings.Join(bad, "; "), dbcTail(r.out, 30))
	}
	return nil
}

func dbcNoFailOrSkip(out string) error {
	if m := regexp.MustCompile(`(?m)^\s*--- (FAIL|SKIP)\b.*$`).FindAllString(out, -1); len(m) > 0 {
		return fmt.Errorf("the run prints %q", m)
	}
	return nil
}

func (st *dbcHostState) passOK() error {
	return st.each(func(h *dbcHost) error {
		if !h.ran {
			return fmt.Errorf("%s: the tests did not run", h.name)
		}
		if err := dbcRunPassed(h.test); err != nil {
			return fmt.Errorf("%s: %v", h.name, err)
		}
		return nil
	})
}

func (st *dbcHostState) noFailOK() error {
	return st.each(func(h *dbcHost) error {
		if !h.ran {
			return fmt.Errorf("%s: the tests did not run", h.name)
		}
		if err := dbcNoFailOrSkip(h.test.out); err != nil {
			return fmt.Errorf("%s: %v", h.name, err)
		}
		return nil
	})
}

func (st *dbcHostState) cleanOK() error {
	return st.each(func(h *dbcHost) error {
		if !h.ran {
			return fmt.Errorf("%s: the tests did not run", h.name)
		}
		if strings.TrimSpace(h.status) != "" {
			return fmt.Errorf("%s: git status --porcelain --untracked-files=all prints:\n%s", h.name, dbcTail(h.status, 15))
		}
		fmt.Printf("    | [%s] git status --porcelain --untracked-files=all prints nothing\n", h.name)
		return nil
	})
}

// ---- scenario 3: Forge's result on L stands for the head ----

type dbcGateState struct {
	s      *dbcSuite
	block  string
	l      string
	chain  []dbcMerge // the commits of L..HEAD, oldest first
	inited bool
}

func (st *dbcGateState) given() error {
	main, err := st.s.fullHistory()
	if err != nil {
		return err
	}
	body, err := st.s.prBody()
	if err != nil {
		return err
	}
	block, ok := dbcBlock(body, dbcBlockT)
	if !ok {
		return fmt.Errorf("PR #%d's description has no %s block", st.s.pr, dbcBlockT)
	}
	st.block = block
	fmt.Printf("    | full-history clone, origin/main %s, PR #%d head %s, block %d bytes\n", main[:12], st.s.pr, st.s.head[:12], len(block))
	return nil
}

func (st *dbcGateState) computeL() error {
	out, err := st.s.git("log", "-1", "--first-parent", "--no-merges", "--format=%H", st.s.head)
	if err != nil {
		return err
	}
	st.l = strings.TrimSpace(out)
	if !dbcHexRe.MatchString(st.l) {
		return fmt.Errorf("L is %q", st.l)
	}
	fmt.Printf("    $ git log -1 --first-parent --no-merges --format=%%H HEAD -> %s\n", st.l)
	return nil
}

func (st *dbcGateState) inspect() error {
	if st.l == "" {
		return fmt.Errorf("L is not computed")
	}
	cs, err := st.s.lines("rev-list", "--first-parent", "--reverse", st.l+".."+st.s.head)
	if err != nil {
		return err
	}
	prev := st.l
	st.chain = nil
	for _, c := range cs {
		m := st.s.cleanMerge(c, prev)
		st.chain = append(st.chain, m)
		verdict := "clean Forge merge (P-57)"
		if m.err != nil {
			verdict = m.err.Error()
		}
		fmt.Printf("    | %s parents %.12s %.12s, %s, merge-tree exit %d tree %.12s, own tree %.12s: %s\n", c[:12], m.p1, m.p2, m.author, m.mtExit, m.mtTree, m.tree, verdict)
		prev = c
	}
	st.inited = true
	return nil
}

// dbcBlock is the PR description's block whose heading line holds title: the
// lines after it up to the next heading of its level or above.
func dbcBlock(body, title string) (string, bool) {
	ls := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, l := range ls {
		t := strings.TrimSpace(l)
		if !strings.HasPrefix(t, "#") || !strings.Contains(t, title) {
			continue
		}
		level := len(t) - len(strings.TrimLeft(t, "#"))
		var b []string
		for _, n := range ls[i+1:] {
			nt := strings.TrimSpace(n)
			if lv := len(nt) - len(strings.TrimLeft(nt, "#")); lv > 0 && lv <= level && strings.HasPrefix(nt[lv:], " ") {
				break
			}
			b = append(b, n)
		}
		return strings.Join(b, "\n"), true
	}
	return "", false
}

var dbcHeaderRe = regexp.MustCompile(`(?m)^==== module tools/harness-gate :: (go test [^\n]*?) ====[ \t]*$`)

// dbcGateSection is the block's Forge test-log section of tools/harness-gate:
// its header must name a package pattern covering ./modcheck, and the section
// must hold the modcheck ok line and no FAIL, --- FAIL or panic: line.
func dbcGateSection(block string) (string, error) {
	loc := dbcHeaderRe.FindStringSubmatchIndex(block)
	if loc == nil {
		return "", fmt.Errorf("no `==== module tools/harness-gate :: go test ... ====` header line")
	}
	cmd := block[loc[2]:loc[3]]
	covers := false
	for _, f := range strings.Fields(cmd) {
		if f == "./modcheck" || f == "./modcheck/..." || f == "./..." {
			covers = true
		}
	}
	if !covers {
		return "", fmt.Errorf("the header's command %q names no package pattern covering ./modcheck", cmd)
	}
	rest := block[loc[1]:]
	if i := strings.Index(rest, "```"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.Index(rest, "\n==== module "); i >= 0 {
		rest = rest[:i]
	}
	if !regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(dbcPkg) + `\s`).MatchString(rest) {
		return "", fmt.Errorf("the section has no `ok  %s` line:\n%s", dbcPkg, rest)
	}
	if m := regexp.MustCompile(`(?m)^(FAIL|--- FAIL|panic:).*$`).FindString(rest); m != "" {
		return "", fmt.Errorf("the section holds %q", m)
	}
	return block[loc[0]:loc[1]], nil
}

func (st *dbcGateState) blockNamesL() error {
	if st.l == "" {
		return fmt.Errorf("L is not computed")
	}
	var missing []string
	need := func(what string, ok bool) {
		if !ok {
			missing = append(missing, what)
		}
	}
	need("L = `"+st.l+"`", regexp.MustCompile(`L = [^\n]*`+st.l).MatchString(st.block))
	need("Forge's build gate on L passed", regexp.MustCompile(`(?i)build gate on L\b[^\n]*:\s*passed`).MatchString(st.block))
	need("Forge's test gate on L passed", regexp.MustCompile(`(?i)test gate on L\b[^\n]*:\s*passed`).MatchString(st.block))
	header, err := dbcGateSection(st.block)
	need(fmt.Sprintf("L's tools/harness-gate test-log section (%v)", err), err == nil)
	if len(missing) > 0 {
		return fmt.Errorf("the %s block does not name: %s", dbcBlockT, strings.Join(missing, "; "))
	}
	fmt.Printf("    | block: L %s, build and test gates passed, %s\n", st.l[:12], strings.TrimSpace(header))
	return nil
}

func (st *dbcGateState) lDiffOK() error {
	mb, err := st.s.git("merge-base", "refs/remotes/origin/main", st.l)
	if err != nil {
		return err
	}
	mb = strings.TrimSpace(mb)
	got, err := st.s.lines("diff", "--name-only", mb, st.l)
	if err != nil {
		return err
	}
	fmt.Printf("    $ git diff --name-only %s %s -> %q\n", mb[:12], st.l[:12], got)
	if !slices.Equal(got, dbcPaths) {
		return fmt.Errorf("git diff --name-only $(git merge-base origin/main L) L prints %q, want exactly %q", got, dbcPaths)
	}
	return nil
}

// dbcRowFor is the block's table row of m, checked for m's values.
func dbcRowFor(block string, m dbcMerge) error {
	for _, l := range strings.Split(block, "\n") {
		cells := strings.Split(strings.TrimSpace(l), "|")
		if len(cells) < 8 || strings.Trim(strings.TrimSpace(cells[1]), "`") != m.commit {
			continue
		}
		var bad []string
		cell := func(i int) string { return strings.Trim(strings.TrimSpace(cells[i]), "`") }
		if !strings.Contains(cells[2], dbcLabel) {
			bad = append(bad, "label "+strings.TrimSpace(cells[2]))
		}
		if cell(3) != m.p1 {
			bad = append(bad, "parent 1 "+cell(3))
		}
		if cell(4) != m.p2 {
			bad = append(bad, "parent 2 "+cell(4))
		}
		if cell(5) != m.author {
			bad = append(bad, "author "+cell(5))
		}
		if mt := regexp.MustCompile("^(-?\\d+) / `?([0-9a-f]{40})`?$").FindStringSubmatch(strings.TrimSpace(cells[6])); mt == nil || mt[1] != strconv.Itoa(m.mtExit) || mt[2] != m.mtTree {
			bad = append(bad, "merge-tree "+strings.TrimSpace(cells[6]))
		}
		if cell(7) != m.tree {
			bad = append(bad, "tree "+cell(7))
		}
		if len(bad) > 0 {
			return fmt.Errorf("the block's row of %s does not match git (%s)", m.commit[:12], strings.Join(bad, "; "))
		}
		return nil
	}
	return fmt.Errorf("the block lists no row of %s", m.commit)
}

func (st *dbcGateState) mergesOK() error {
	if !st.inited {
		return fmt.Errorf("the chain from L to the head is not inspected")
	}
	var errs []error
	for _, m := range st.chain {
		if m.err != nil {
			errs = append(errs, m.err)
		}
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	// Every commit of L..HEAD needs its own row in the block (P-127 (1a)).
	for _, m := range st.chain {
		if err := dbcRowFor(st.block, m); err != nil {
			errs = append(errs, err)
			continue
		}
		fmt.Printf("    | %s: listed as %s with its parents, author and trees\n", m.commit[:12], dbcLabel)
	}
	return errors.Join(errs...)
}

func (st *dbcGateState) unchanged(from, what string) error {
	args := append([]string{"diff", "--exit-code", from, st.s.head, "--"}, dbcPaths...)
	code, out, err := st.s.gitExit(args...)
	fmt.Printf("    $ git diff --exit-code %s HEAD -- <two paths> -> exit %d\n", from[:12], code)
	if err != nil || code != 0 {
		return fmt.Errorf("the two files changed from %s %s to the head (exit %d, %v):\n%s", what, from[:12], code, err, dbcTail(out, 15))
	}
	return nil
}

func (st *dbcGateState) unchangedSinceL() error {
	if st.l == "" {
		return fmt.Errorf("L is not computed")
	}
	return st.unchanged(st.l, "L")
}

var dbcHRe = regexp.MustCompile("H = `([0-9a-f]{40})`")

func (st *dbcGateState) hostRunsOK() error {
	m := dbcHRe.FindStringSubmatch(st.block)
	if m == nil {
		return fmt.Errorf("the block names no H = `<full hash>` for its host runs")
	}
	h := m[1]
	for _, host := range []string{"Windows", "WSL"} {
		if !slices.ContainsFunc(strings.Split(st.block, "\n"), func(l string) bool { return strings.Contains(l, host) && strings.Contains(l, h) }) {
			return fmt.Errorf("the block's %s run does not name H %s", host, h)
		}
	}
	for _, p := range [][2]string{{st.l, h}, {h, st.s.head}} {
		if code, _, err := st.s.gitExit("merge-base", "--is-ancestor", p[0], p[1]); err != nil || code != 0 {
			return fmt.Errorf("git merge-base --is-ancestor %s %s exits %d (%v)", p[0][:12], p[1][:12], code, err)
		}
	}
	if h != st.l && !slices.ContainsFunc(st.chain, func(m dbcMerge) bool { return m.commit == h }) {
		return fmt.Errorf("H %s is neither L nor a commit of the first-parent chain L..HEAD", h)
	}
	fmt.Printf("    | H %s: L <= H <= HEAD on the first-parent chain\n", h[:12])
	return st.unchanged(h, "H")
}

func (st *dbcGateState) noTrigger() error {
	mb, err := st.s.git("merge-base", "refs/remotes/origin/main", st.s.head)
	if err != nil {
		return err
	}
	ls, err := st.s.lines("rev-list", "--first-parent", "--parents", strings.TrimSpace(mb)+".."+st.s.head)
	if err != nil {
		return err
	}
	n := 0
	for _, l := range ls {
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		n++
		d, err := st.s.git("diff", "--name-status", f[1], f[0])
		if err != nil {
			return err
		}
		if strings.TrimSpace(d) == "" {
			return fmt.Errorf("%s is a single-parent commit with an empty diff, a trigger commit (P-93 (3))", f[0])
		}
		fmt.Printf("    | %s: single-parent, %d changed paths\n", f[0][:12], len(dbcLines(d)))
	}
	if n == 0 {
		return fmt.Errorf("no single-parent commit after the merge base: the stage made no commit")
	}
	return nil
}

// ---- the step trace Forge reads ----

type dbcTrace struct {
	kw      map[string][]string // the feature's step keywords per scenario
	name    string
	want    []string
	ids     map[string]int
	printed []string
	done    []bool
	start   time.Time
	failed  bool
}

func dbcKeywords(feature string) (map[string][]string, error) {
	b, err := os.ReadFile(feature)
	if err != nil {
		return nil, err
	}
	m := map[string][]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(t, "Scenario: "); ok {
			cur = strings.TrimSpace(n)
			continue
		}
		for _, k := range []string{"Given ", "When ", "Then ", "And ", "But "} {
			if cur != "" && strings.HasPrefix(t, k) {
				m[cur] = append(m[cur], strings.TrimSpace(k))
			}
		}
	}
	return m, nil
}

func dbcSeconds(d float64) string { return strconv.FormatFloat(d, 'f', 3, 64) + "s" }

func (tr *dbcTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		kw := tr.kw
		*tr = dbcTrace{kw: kw, name: sc.Name, ids: map[string]int{}}
		for i, s := range sc.Steps {
			tr.ids[s.Id] = i
			tr.want = append(tr.want, s.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, s *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[s.Id]; ok && i < len(tr.kw[tr.name]) {
			kw = tr.kw[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, s.Text)
		tr.printed = append(tr.printed, s.Id)
		tr.done = append(tr.done, false)
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, s *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := dbcSeconds(time.Since(tr.start).Seconds())
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n] != s.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", s.Text, d)
		case err != nil:
			tr.failed = true
			ls := strings.Split(strings.TrimRight(strings.ReplaceAll(err.Error(), "\r\n", "\n"), "\n"), "\n")
			rest := ls[1:]
			if len(rest) > dbcTraceMax {
				rest = append(rest[:dbcTraceMax:dbcTraceMax], fmt.Sprintf("(%d more lines)", len(ls)-1-dbcTraceMax))
			}
			for _, l := range rest {
				fmt.Printf("    | %s\n", l)
			}
			fmt.Printf("  -> error: %s (%s)\n", ls[0], d)
		case status == godog.StepPassed:
			tr.done[n] = true
			fmt.Printf("  -> done. (%s)\n", d)
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%s)\n", status, d)
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil || tr.failed {
			return c, err
		}
		if len(tr.kw[tr.name]) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature lists %d keywords for %q, the scenario has %d steps", len(tr.kw[tr.name]), tr.name, len(tr.want))
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, id := range tr.printed {
			if tr.ids[id] != i || !tr.done[i] {
				return c, fmt.Errorf("trace check: step %d (%q) is out of order or not done", i+1, tr.want[i])
			}
		}
		return c, nil
	})
}

var dbcKW map[string][]string

func InitializeScenario_cloud_platform_model_credentials_default_build_cloud_module_check_on_main(ctx *godog.ScenarioContext) {
	files := &dbcFilesState{s: dbc}
	hosts := &dbcHostState{s: dbc}
	gate := &dbcGateState{s: dbc}
	(&dbcTrace{kw: dbcKW}).register(ctx)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		hosts.close()
		return c, err
	})
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("this stage's PR head in a full-history checkout with origin/main fetched", files.given)
	step("the stage's name-status diff from its merge base with origin/main is listed with Forge's clean merges of main excluded", files.listDiff)
	step("git rev-parse reads the PR head's blobs of the two modcheck files", files.readBlobs)
	step(`the list is exactly the "A" lines of default_build_test.go and default_cloud_modules.golden`, files.listOK)
	step("the two blobs are a88ed931's, "+dbcTestOID+" and "+dbcGoldOID, files.blobsOK)

	step("a fresh clean checkout of this stage's PR head on the Windows lane host and in the lane machine's WSL distribution", hosts.checkouts)
	step("on each host git rev-parse reads the golden's blob and the golden is read from the checkout", hosts.readGolden)
	step("on each host the two default-build tests run without -update", hosts.runTests)
	step(`on both hosts the golden's blob is `+dbcGoldOID+` and its one line is "`+dbcGoldTxt+`"`, hosts.goldenOK)
	step(`on both hosts the run exits 0 and prints both tests' "--- PASS" lines and the modcheck "ok" line`, hosts.passOK)
	step(`on both hosts the run prints no "--- FAIL" or "--- SKIP" line`, hosts.noFailOK)
	step("on both hosts git status --porcelain --untracked-files=all prints nothing afterwards", hosts.cleanOK)

	step("this stage's PR head in a full-history checkout with origin/main fetched and its PR description read with gh pr view", gate.given)
	step("L is computed as the head's last first-parent commit that is not a merge", gate.computeL)
	step("each commit of the first-parent chain from L to the head is inspected", gate.inspect)
	step(`the Default-build cloud check (P-127) block names L with Forge's build and test gates on L passed, a tools/harness-gate module header covering ./modcheck and the modcheck "ok" line`, gate.blockNamesL)
	step("the diff from L's merge base with origin/main to L names exactly the two modcheck files", gate.lDiffOK)
	step(`every commit after L is a clean Forge merge of main (P-57), each one listed in the block with its values as "clean Forge merge (P-57), ungated"`, gate.mergesOK)
	step("the two modcheck files are unchanged from L to the head", gate.unchangedSinceL)
	step("the block's two host runs name a commit H from L to the head, with the two files unchanged from H to the head", gate.hostRunsOK)
	step("no single-parent commit after the head's merge base with origin/main has an empty diff", gate.noTrigger)
}

// The block's test-log section is read for its header's package pattern, the
// modcheck ok line and the absence of failure lines.
func TestDefaultBuildCheckReadsGateSection(t *testing.T) {
	hdr := func(pkgs string) string {
		return "```\n==== module tools/harness-gate :: go test -count=1 -timeout 30m -p=8 " + pkgs + " ====\n"
	}
	ok := "ok  \t" + dbcPkg + "\t371.284s\n```\n"
	if _, err := dbcGateSection(hdr("./modcheck/...") + ok); err != nil {
		t.Fatalf("./modcheck/... section: %v", err)
	}
	if _, err := dbcGateSection(hdr("./...") + ok); err != nil {
		t.Fatalf("./... section: %v", err)
	}
	bad := map[string]string{
		"pattern misses modcheck": hdr("./variants/...") + ok,
		"no ok line":              hdr("./modcheck/...") + "FAIL\t" + dbcPkg + "\n```\n",
		"panic in the section":    hdr("./modcheck/...") + "panic: test timed out\n" + ok,
		"ok line after the fence": hdr("./modcheck/...") + "```\n" + ok,
		"no header":               ok,
	}
	for name, block := range bad {
		if _, err := dbcGateSection(block); err == nil {
			t.Errorf("%s: the section was read as passing", name)
		}
	}
}

// A block missing the row of the chain's last merge, the one Forge makes at
// merge time, fails: every commit of L..HEAD needs its own row.
func TestDefaultBuildCheckRequiresEveryMergeRow(t *testing.T) {
	h := func(c string) string { return strings.Repeat(c, 40) }
	row := func(m dbcMerge) string {
		return "| `" + m.commit + "` | " + dbcLabel + " | `" + m.p1 + "` | `" + m.p2 + "` | `" + dbcMerger + "` | 0 / `" + m.tree + "` | `" + m.tree + "` |\n"
	}
	m1 := dbcMerge{commit: h("a"), p1: h("1"), p2: h("2"), author: dbcMerger, tree: h("3"), mtTree: h("3")}
	m2 := dbcMerge{commit: h("b"), p1: m1.commit, p2: h("4"), author: dbcMerger, tree: h("5"), mtTree: h("5")}
	st := &dbcGateState{chain: []dbcMerge{m1, m2}, inited: true, block: row(m1)}
	if err := st.mergesOK(); err == nil {
		t.Fatal("a block without the last merge's row was read as listing every merge")
	}
	st.block += row(m2)
	if err := st.mergesOK(); err != nil {
		t.Fatalf("a block listing every merge: %v", err)
	}
}

// A merge's table row must carry git's values for each column.
func TestDefaultBuildCheckMatchesMergeRows(t *testing.T) {
	h := func(c string) string { return strings.Repeat(c, 40) }
	m := dbcMerge{commit: h("a"), p1: h("b"), p2: h("c"), author: dbcMerger, tree: h("d"), mtTree: h("d")}
	row := func(label, p2, mt string) string {
		return "| `" + m.commit + "` | " + label + " | `" + m.p1 + "` | `" + p2 + "` | `" + dbcMerger + "` | " + mt + " | `" + m.tree + "` |"
	}
	if err := dbcRowFor("x\n"+row(dbcLabel, m.p2, "0 / `"+m.tree+"`")+"\n", m); err != nil {
		t.Fatalf("a matching row: %v", err)
	}
	bad := map[string]string{
		"gated label":         row("gated", m.p2, "0 / `"+m.tree+"`"),
		"other parent 2":      row(dbcLabel, h("e"), "0 / `"+m.tree+"`"),
		"merge-tree exit":     row(dbcLabel, m.p2, "1 / `"+m.tree+"`"),
		"merge-tree tree":     row(dbcLabel, m.p2, "0 / `"+h("f")+"`"),
		"no row of the merge": strings.Replace(row(dbcLabel, m.p2, "0 / `"+m.tree+"`"), m.commit, h("9"), 1),
	}
	for name, block := range bad {
		if err := dbcRowFor(block, m); err == nil {
			t.Errorf("%s: the row was read as matching", name)
		}
	}
}

func TestE2E_cloud_platform_model_credentials_default_build_cloud_module_check_on_main(t *testing.T) {
	var err error
	if dbcKW, err = dbcKeywords(dbcFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "cloud_platform_model_credentials_default_build_cloud_module_check_on_main",
		ScenarioInitializer: InitializeScenario_cloud_platform_model_credentials_default_build_cloud_module_check_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{dbcFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the default build cloud module check scenarios failed")
	}
}

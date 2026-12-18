//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// Stage 3.17 "Preview Coverage Repair on Main" (P-112 (3)) reads its facts
// from git, gh and the Go toolchain. "This stage's branch head" is the stage
// PR's head, fetched as refs/remotes/origin/pr/<n>. Its go commands run in
// fresh clean checkouts of that head: a git worktree on this Windows host and
// a shallow ext4 checkout in the lane machine's WSL distribution.

const (
	pcrFeature  = "senders_uploads_importer_and_updater_preview_coverage_repair_on_main.feature"
	pcrBranch   = "ws/harness-DSH-M5/phase-senders-uploads-importer-and-updater-stage-preview-coverage-repair-on-main"
	pcrTestFile = "src/harness/internal/ui/preview/preview_cover_test.go"
	pcrCoverage = "tools/harness-gate/coverage.go"
	pcrPin      = `internal/ui/preview"`
	pcrModule   = "github.com/smartpcr/agent-plugin/src/harness"
	pcrPkg      = pcrModule + "/internal/ui/preview"
	pcrS        = "3c1706b6" // Stage 3.12's squash commit S
	pcrS14      = "f206fa31" // Stage 3.14's commit

	pcrDistroEnv = "DSH_E2E_PCR_WSL_DISTRO"
	pcrDistro    = "Ubuntu-24.04"
	pcrWSLGoBin  = "/usr/local/go/bin"

	// A live changed-coverage run took 98 minutes on Windows for the sealed
	// record in testdata/pcr (50 for PR #792), so each live run, first or
	// rerun, starts only when the suite's deadline leaves two hours; a suite
	// whose deadline leaves less replays the sealed record of a live run.
	pcrRecordEnv   = "DSH_M5_PCR_RECORD"
	pcrRecords     = "testdata/pcr"
	pcrRunNeed     = 120 * time.Minute
	pcrRunsPerHost = 3

	pcrTraceMax = 40

	pcrBaselineCmd = "GOWORK=off go -C src/harness test -tags= -count=1 -covermode=set -coverpkg=./internal/ui/preview -coverprofile=<file> ./internal/ui/preview"
	pcrRepeatCmd   = "GOWORK=off go -C src/harness test -tags= -count=3 -run '^TestPreviewCover' ./internal/ui/preview"
	pcrSixRun      = `^Test(CoverageDebt(PerPlatform|EntriesArePinsUnderTheFloor)?|CheckFloorEdges|CoverageFloorOverMergedProfiles|CoverageDeduplicatesAcrossPackagesAndKeepsEachPackage)$`
	pcrSixCmd      = "GOWORK=off go -C tools/harness-gate test -count=1 -v -run '" + pcrSixRun + "' ."
	pcrChangedCmd  = "GOWORK=off go -C tools/harness-gate run . changed-coverage --root ../.. --complete --limit 180m"
)

// The six tests of the tests-and-pin check step.
var pcrSix = []string{
	"TestCoverageDebt", "TestCoverageDebtPerPlatform", "TestCoverageDebtEntriesArePinsUnderTheFloor",
	"TestCheckFloorEdges", "TestCoverageFloorOverMergedProfiles", "TestCoverageDeduplicatesAcrossPackagesAndKeepsEachPackage",
}

// The lane limits every go command runs under (16 of the machine's cores).
var pcrLaneEnv = []string{"GOWORK=off", "GOFLAGS=-p=16", "GOMAXPROCS=16"}

// pcrOuterT is the suite's *testing.T, read for its deadline.
var pcrOuterT *testing.T

// ---- the stage's shared facts ----

type pcrSuite struct {
	once   sync.Once
	err    error
	root   string // repository top level
	common string // git common dir, absolute
	slug   string // owner/name of origin
	pr     int
	head   string // the PR head's SHA

	bodyOnce sync.Once
	body     string
	bodyErr  error
}

var pcr = &pcrSuite{}

func (s *pcrSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *pcrSuite) setup() error {
	for _, tool := range []string{"git", "gh", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("fail (preflight: %s): %v", tool, err)
		}
	}
	top, err := pcrOut("", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %v", err)
	}
	s.root = filepath.FromSlash(strings.TrimSpace(top))
	common, err := s.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	s.common = strings.TrimSpace(common)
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
	fmt.Printf("    $ gh pr list -R %s --head %s --state all\n", s.slug, pcrBranch)
	out, err := pcrOut(s.root, "gh", "pr", "list", "-R", s.slug, "--head", pcrBranch, "--state", "all", "--json", "number,headRefOid", "--limit", "5")
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil || len(prs) == 0 {
		return fmt.Errorf("no PR has the head branch %s (%v)", pcrBranch, err)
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

// pcrEnv is base with each of set's keys replaced by set's value.
func pcrEnv(base []string, set ...string) []string {
	var env []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(set, func(s string) bool { return strings.EqualFold(strings.SplitN(s, "=", 2)[0], k) }) {
			env = append(env, kv)
		}
	}
	return append(env, set...)
}

// pcrOut runs name in dir and returns its stdout; a failure carries the
// stderr.
func pcrOut(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = pcrEnv(os.Environ(), "GOWORK=off", "GH_PROMPT_DISABLED=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return string(b), fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, pcrTail(stderr.String(), 15))
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

func (s *pcrSuite) git(args ...string) (string, error) { return pcrOut(s.root, "git", args...) }

func (s *pcrSuite) rev(r string) (string, error) {
	out, err := s.git("rev-parse", "--verify", "-q", r+"^{commit}")
	return strings.TrimSpace(out), err
}

// lines is git's output as non-empty lines.
func (s *pcrSuite) lines(args ...string) ([]string, error) {
	out, err := s.git(args...)
	if err != nil {
		return nil, err
	}
	return pcrLines(out), nil
}

// pinAt is the output of git grep -F for the preview pin in coverage.go at c,
// with false when git grep found nothing (exit 1).
func (s *pcrSuite) pinAt(c string) (string, bool, error) {
	cmd := exec.Command("git", "grep", "-F", pcrPin, c, "--", pcrCoverage)
	cmd.Dir = s.root
	b, err := cmd.Output()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return string(b), true, nil
	case errors.As(err, &ee) && ee.ExitCode() == 1 && len(bytes.TrimSpace(b)) == 0:
		return "", false, nil
	default:
		return string(b), false, fmt.Errorf("git grep -F %s %s -- %s: %v", pcrPin, c, pcrCoverage, err)
	}
}

func (s *pcrSuite) prBody() (string, error) {
	s.bodyOnce.Do(func() {
		fmt.Printf("    $ gh pr view %d --json body\n", s.pr)
		s.body, s.bodyErr = pcrOut(s.root, "gh", "pr", "view", strconv.Itoa(s.pr), "-R", s.slug, "--json", "body", "--jq", ".body")
		if s.bodyErr != nil {
			s.bodyErr = fmt.Errorf("fail (preflight: gh): %v", s.bodyErr)
		}
	})
	return s.body, s.bodyErr
}

func pcrLines(out string) []string {
	var ls []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			ls = append(ls, l)
		}
	}
	return ls
}

func pcrTail(s string, n int) string {
	ls := strings.Split(strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
	if len(ls) > n {
		ls = append([]string{fmt.Sprintf("(%d earlier lines)", len(ls)-n)}, ls[len(ls)-n:]...)
	}
	return strings.Join(ls, "\n")
}

// pcrLeft is the time the suite's deadline leaves, and false when it has none.
func pcrLeft() (time.Duration, bool) {
	if pcrOuterT == nil {
		return 0, false
	}
	dl, ok := pcrOuterT.Deadline()
	if !ok {
		return 0, false
	}
	return time.Until(dl), true
}

// pcrCtx bounds a command by the suite's deadline, less a minute for the
// scenario's cleanups.
func pcrCtx() (context.Context, context.CancelFunc) {
	if left, ok := pcrLeft(); ok {
		return context.WithTimeout(context.Background(), left-time.Minute)
	}
	return context.WithCancel(context.Background())
}

// ---- the hosts' fresh clean checkouts ----

type pcrRun struct {
	cmd  string
	out  string
	exit int
	took time.Duration
}

// pcrHost is one fresh clean checkout of the head on one lane host.
type pcrHost struct {
	name    string // "Windows" or "WSL"
	dir     string // the checkout's root, in the host's own path form
	command func(ctx context.Context, rel string, env []string, argv ...string) *exec.Cmd
	join    func(elem ...string) string
	remove  func() error
}

func (h *pcrHost) run(ctx context.Context, rel string, env []string, argv ...string) pcrRun {
	start := time.Now()
	b, err := h.command(ctx, rel, env, argv...).CombinedOutput()
	r := pcrRun{out: strings.ReplaceAll(string(b), "\r\n", "\n"), took: time.Since(start)}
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
		r.out += "\n(stopped at the suite's deadline: " + ctx.Err().Error() + ")"
		if r.exit == 0 {
			r.exit = -1
		}
	}
	return r
}

// output runs argv on h and returns its output, failing on a non-zero exit.
func (h *pcrHost) output(rel string, argv ...string) (string, error) {
	ctx, cancel := pcrCtx()
	defer cancel()
	r := h.run(ctx, rel, nil, argv...)
	if r.exit != 0 {
		return r.out, fmt.Errorf("%s: %s exited %d\n%s", h.name, strings.Join(argv, " "), r.exit, pcrTail(r.out, 15))
	}
	return r.out, nil
}

// verify checks that h's checkout is at head and clean.
func (h *pcrHost) verify(head string) error {
	got, err := h.output("", "git", "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if strings.TrimSpace(got) != head {
		return fmt.Errorf("%s: the checkout %s is at %s, not %s", h.name, h.dir, strings.TrimSpace(got), head)
	}
	st, err := h.output("", "git", "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if strings.TrimSpace(st) != "" {
		return fmt.Errorf("%s: the checkout %s is not clean:\n%s", h.name, h.dir, pcrTail(st, 15))
	}
	fmt.Printf("    | %s: fresh checkout %s at %s, git status --porcelain --untracked-files=all prints nothing\n", h.name, h.dir, head[:12])
	return nil
}

// goTest runs a go command in the checkout under the lane limits.
func (h *pcrHost) goCmd(ctx context.Context, display string, args ...string) pcrRun {
	fmt.Printf("    $ [%s] %s\n", h.name, display)
	r := h.run(ctx, "", pcrLaneEnv, append([]string{"go"}, args...)...)
	r.cmd = display
	fmt.Printf("    | [%s] exit %d after %.1fs\n", h.name, r.exit, r.took.Seconds())
	return r
}

// windowsCheckout adds a fresh detached worktree of head outside this
// checkout.
func (s *pcrSuite) windowsCheckout(label string) (*pcrHost, error) {
	if runtime.GOOS != "windows" {
		return nil, fmt.Errorf("fail (preflight: service:windows-host): this host is %s; run the suite on the lane machine's Windows host", runtime.GOOS)
	}
	tmp, err := os.MkdirTemp("", "pcr-"+label+"-")
	if err != nil {
		return nil, err
	}
	wt := filepath.Join(tmp, "wt")
	fmt.Printf("    $ git worktree add --detach %s %s\n", wt, s.head[:12])
	if _, err := s.git("worktree", "add", "--detach", wt, s.head); err != nil {
		os.RemoveAll(tmp)
		return nil, err
	}
	h := &pcrHost{name: "Windows", dir: wt, join: filepath.Join}
	h.command = func(ctx context.Context, rel string, env []string, argv ...string) *exec.Cmd {
		c := exec.CommandContext(ctx, argv[0], argv[1:]...)
		c.Dir = filepath.Join(wt, filepath.FromSlash(rel))
		c.Env = pcrEnv(os.Environ(), env...)
		return c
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

// pcrWSLSetup checks the head out on the distribution's ext4 file system from
// the Windows repository, and prints the directory.
const pcrWSLSetup = `set -eu
mkdir -p "$HOME/.cache/dsh-e2e"
d=$(mktemp -d "$HOME/.cache/dsh-e2e/pcr.XXXXXX")
trap 'rm -rf "$d"' ERR
git init -q "$d/r"
git -C "$d/r" fetch -q --depth 1 "$1" "$2"
git -C "$d/r" -c advice.detachedHead=false checkout -q --detach FETCH_HEAD
printf '%s\n' "$d"`

func pcrWSLDistro() string {
	if d := strings.TrimSpace(os.Getenv(pcrDistroEnv)); d != "" {
		return d
	}
	return pcrDistro
}

// wslCheckout makes a fresh shallow checkout of head in the WSL distribution.
func (s *pcrSuite) wslCheckout() (*pcrHost, error) {
	if _, err := exec.LookPath("wsl.exe"); err != nil {
		return nil, fmt.Errorf("fail (preflight: service:linux-wsl): %v", err)
	}
	distro := pcrWSLDistro()
	src, err := pcrOut(s.root, "wsl.exe", "-d", distro, "-e", "wslpath", "-a", filepath.ToSlash(s.common))
	if err != nil {
		return nil, fmt.Errorf("fail (preflight: service:linux-wsl): %v", err)
	}
	fmt.Printf("    $ [WSL %s] git init && git fetch --depth 1 %s %s && git checkout --detach FETCH_HEAD\n", distro, strings.TrimSpace(src), s.head[:12])
	setup := exec.Command("wsl.exe", "-d", distro, "-e", "bash", "-c", pcrWSLSetup, "_", strings.TrimSpace(src), s.head)
	setup.Dir = s.root
	var stdout, stderr bytes.Buffer
	setup.Stdout, setup.Stderr = &stdout, &stderr
	if err := setup.Run(); err != nil {
		return nil, fmt.Errorf("checking %s out in WSL %s: %v\n%s%s", s.head[:12], distro, err, stdout.String(), stderr.String())
	}
	var d string
	for _, l := range pcrLines(stdout.String()) {
		if l = strings.TrimSpace(l); strings.HasPrefix(l, "/") && strings.Contains(l, "/.cache/dsh-e2e/pcr.") {
			d = l
		}
	}
	if d == "" {
		return nil, fmt.Errorf("checking %s out in WSL printed no directory:\n%s\n%s", s.head[:12], stdout.String(), stderr.String())
	}
	wslPath := pcrWSLGoBin + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	h := &pcrHost{name: "WSL", dir: d + "/r", join: path.Join}
	h.command = func(ctx context.Context, rel string, env []string, argv ...string) *exec.Cmd {
		a := []string{"-d", distro, "--cd", path.Join(h.dir, rel), "-e", "env", "PATH=" + wslPath}
		a = append(append(a, env...), argv...)
		return exec.CommandContext(ctx, "wsl.exe", a...)
	}
	h.remove = func() error {
		_, err := pcrOut(s.root, "wsl.exe", "-d", distro, "-e", "rm", "-rf", d)
		return err
	}
	if err := h.verify(s.head); err != nil {
		h.remove()
		return nil, err
	}
	return h, nil
}

// tempDir, readFile and removeAll reach the host's own temporary file system.
func (h *pcrHost) tempDir() (string, error) {
	if h.name == "Windows" {
		return os.MkdirTemp("", "pcr-cover-")
	}
	out, err := h.output("", "mktemp", "-d", "/tmp/pcr-cover.XXXXXX")
	return strings.TrimSpace(out), err
}

func (h *pcrHost) readFile(p string) (string, error) {
	if h.name == "Windows" {
		b, err := os.ReadFile(p)
		return string(b), err
	}
	return h.output("", "cat", p)
}

func (h *pcrHost) removeAll(p string) error {
	if h.name == "Windows" {
		return os.RemoveAll(p)
	}
	_, err := h.output("", "rm", "-rf", p)
	return err
}

// ---- scenario 1: the package's own tests ----

type pcrCover struct{ covered, total int }

// pcrCount counts a set-mode profile's statements: a block counts as covered
// when its last field is not 0. A block listed twice counts once.
func pcrCount(profile string) (pcrCover, error) {
	ls := pcrLines(profile)
	if len(ls) == 0 || !strings.HasPrefix(ls[0], "mode: ") {
		return pcrCover{}, fmt.Errorf("the profile has no mode line")
	}
	type block struct {
		stmts   int
		covered bool
	}
	blocks := map[string]*block{}
	for _, l := range ls[1:] {
		f := strings.Fields(l)
		if len(f) != 3 {
			return pcrCover{}, fmt.Errorf("malformed profile line %q", l)
		}
		n, err1 := strconv.Atoi(f[1])
		c, err2 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil {
			return pcrCover{}, fmt.Errorf("malformed profile line %q", l)
		}
		b := blocks[f[0]]
		if b == nil {
			b = &block{stmts: n}
			blocks[f[0]] = b
		}
		b.covered = b.covered || c != 0
	}
	var cv pcrCover
	for _, b := range blocks {
		cv.total += b.stmts
		if b.covered {
			cv.covered += b.stmts
		}
	}
	if cv.total == 0 {
		return cv, fmt.Errorf("the profile counts no statements")
	}
	return cv, nil
}

type pcrHostResult struct {
	host     *pcrHost
	base     pcrRun
	cover    pcrCover
	coverErr error
	repeat   pcrRun
}

type pcrOwnState struct {
	s       *pcrSuite
	results []*pcrHostResult
	cleanup []func()
}

func (st *pcrOwnState) close() {
	for i := len(st.cleanup) - 1; i >= 0; i-- {
		st.cleanup[i]()
	}
	st.cleanup = nil
}

func (st *pcrOwnState) checkouts() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	var (
		wg       sync.WaitGroup
		win, wsl *pcrHost
		werr     error
		lerr     error
	)
	wg.Add(2)
	go func() { defer wg.Done(); win, werr = st.s.windowsCheckout("own") }()
	go func() { defer wg.Done(); wsl, lerr = st.s.wslCheckout() }()
	wg.Wait()
	for _, h := range []*pcrHost{win, wsl} {
		if h != nil {
			st.results = append(st.results, &pcrHostResult{host: h})
			st.cleanup = append(st.cleanup, func() {
				if err := h.remove(); err != nil {
					fmt.Printf("    | removing the %s checkout %s: %v\n", h.name, h.dir, err)
				}
			})
		}
	}
	return errors.Join(werr, lerr)
}

// each runs fn for every host at once.
func (st *pcrOwnState) each(fn func(r *pcrHostResult) error) error {
	errs := make([]error, len(st.results))
	var wg sync.WaitGroup
	for i, r := range st.results {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = fn(r) }()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (st *pcrOwnState) baseline() error {
	if len(st.results) != 2 {
		return fmt.Errorf("%d host checkouts, want the Windows host's and the WSL distribution's", len(st.results))
	}
	return st.each(func(r *pcrHostResult) error {
		h := r.host
		tmp, err := h.tempDir()
		if err != nil {
			return fmt.Errorf("%s: temporary directory: %v", h.name, err)
		}
		prof := h.join(tmp, "preview.cover")
		ctx, cancel := pcrCtx()
		defer cancel()
		r.base = h.goCmd(ctx, strings.Replace(pcrBaselineCmd, "<file>", prof, 1),
			"-C", "src/harness", "test", "-tags=", "-count=1", "-covermode=set", "-coverpkg=./internal/ui/preview", "-coverprofile="+prof, "./internal/ui/preview")
		text, err := h.readFile(prof)
		if err != nil {
			r.coverErr = fmt.Errorf("read the profile %s: %v", prof, err)
		} else {
			r.cover, r.coverErr = pcrCount(text)
		}
		if err := h.removeAll(tmp); err != nil {
			return fmt.Errorf("%s: remove %s: %v", h.name, tmp, err)
		}
		if r.coverErr == nil {
			fmt.Printf("    | [%s] profile: %d of %d statements covered (%.1f%%); %s removed\n", h.name, r.cover.covered, r.cover.total,
				100*float64(r.cover.covered)/float64(r.cover.total), tmp)
		}
		return nil
	})
}

func (st *pcrOwnState) repeat() error {
	if len(st.results) != 2 {
		return fmt.Errorf("%d host checkouts, want two", len(st.results))
	}
	return st.each(func(r *pcrHostResult) error {
		ctx, cancel := pcrCtx()
		defer cancel()
		r.repeat = r.host.goCmd(ctx, pcrRepeatCmd, "-C", "src/harness", "test", "-tags=", "-count=3", "-run", "^TestPreviewCover", "./internal/ui/preview")
		return nil
	})
}

func (st *pcrOwnState) coverOK() error {
	var errs []error
	for _, r := range st.results {
		switch {
		case r.coverErr != nil:
			errs = append(errs, fmt.Errorf("%s: no coverage profile counted: %v (the command exited %d)\n%s", r.host.name, r.coverErr, r.base.exit, pcrTail(r.base.out, 20)))
		case 100*r.cover.covered < 86*r.cover.total:
			errs = append(errs, fmt.Errorf("%s: %d of %d statements covered: 100*%d < 86*%d", r.host.name, r.cover.covered, r.cover.total, r.cover.covered, r.cover.total))
		default:
			fmt.Printf("    | %s: 100*%d >= 86*%d\n", r.host.name, r.cover.covered, r.cover.total)
		}
	}
	return errors.Join(errs...)
}

var pcrOKRe = regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(pcrPkg) + `\s.*$`)

func pcrFailLines(out string) []string {
	var fl []string
	for _, l := range pcrLines(out) {
		if strings.Contains(l, "--- FAIL") {
			fl = append(fl, strings.TrimSpace(l))
		}
	}
	return fl
}

func (st *pcrOwnState) exitsOK() error {
	var errs []error
	for _, r := range st.results {
		for _, run := range []pcrRun{r.base, r.repeat} {
			fails := pcrFailLines(run.out)
			switch {
			case run.cmd == "":
				errs = append(errs, fmt.Errorf("%s: a command did not run", r.host.name))
			case run.exit != 0 || len(fails) > 0:
				errs = append(errs, fmt.Errorf("%s: %s exited %d with %d \"--- FAIL\" lines\n%s", r.host.name, run.cmd, run.exit, len(fails), pcrTail(run.out, 20)))
			case !pcrOKRe.MatchString(run.out) || strings.Contains(run.out, "[no tests to run]"):
				errs = append(errs, fmt.Errorf("%s: %s printed no ok line for %s with tests run\n%s", r.host.name, run.cmd, pcrPkg, pcrTail(run.out, 10)))
			default:
				fmt.Printf("    | %s: %s: exit 0, no \"--- FAIL\" line: %s\n", r.host.name, run.cmd, strings.TrimSpace(pcrOKRe.FindString(run.out)))
			}
		}
	}
	return errors.Join(errs...)
}

var (
	pcrSleepRe     = regexp.MustCompile(`\bSleep\s*\(`)
	pcrCoverTestRe = regexp.MustCompile(`(?m)^func (TestPreviewCover\w*)\(t \*testing\.T\)`)
)

func (st *pcrOwnState) noSleep() error {
	src, err := st.s.git("show", st.s.head+":"+pcrTestFile)
	if err != nil {
		return fmt.Errorf("the head %s holds no %s: %v", st.s.head[:12], pcrTestFile, err)
	}
	if strings.Contains(src, "time.Sleep") || pcrSleepRe.MatchString(src) {
		return fmt.Errorf("%s at %s calls time.Sleep", pcrTestFile, st.s.head[:12])
	}
	tests := pcrCoverTestRe.FindAllStringSubmatch(src, -1)
	if len(tests) == 0 {
		return fmt.Errorf("%s at %s declares no TestPreviewCover test", pcrTestFile, st.s.head[:12])
	}
	fmt.Printf("    | %s at %s: %d TestPreviewCover tests, no time.Sleep\n", pcrTestFile, st.s.head[:12], len(tests))
	return nil
}

// ---- scenario 2: the pin and changed coverage ----

type pcrOutcome string

const (
	pcrPass         pcrOutcome = "(a) pass"
	pcrShortfall    pcrOutcome = "(b1) shortfall"
	pcrOwnFailed    pcrOutcome = "(b2) own tests failed"
	pcrInconclusive pcrOutcome = "(c) inconclusive"
	pcrOther        pcrOutcome = "(d) other outcome"
)

var (
	pcrPreviewRe  = regexp.MustCompile(`(?m)^changed-coverage: ` + regexp.QuoteMeta(pcrPkg) + ` (.*)$`)
	pcrCompleteRe = regexp.MustCompile(`^(\d+(?:\.\d+)?)% floor (\d+) complete$`)
	pcrNotJudged  = regexp.MustCompile(`^not judged \((.*)\)$`)
	pcrOtherBinRe = regexp.MustCompile(`not judged \(test binary (\S+)\.test failed\)$`)
)

// pcrOtherRun names the run the Changed coverage step's (c) asks for before a
// rerun after another package's test binary failed: that package and its
// directory under src/harness. ok is false for any other preview line.
func pcrOtherRun(line string) (pkg, dir string, ok bool) {
	m := pcrOtherBinRe.FindStringSubmatch(line)
	if m == nil || m[1] == pcrPkg || !strings.HasPrefix(m[1], pcrModule+"/") {
		return "", "", false
	}
	return m[1], "./" + strings.TrimPrefix(m[1], pcrModule+"/"), true
}

func pcrOtherCmd(dir string) string { return "GOWORK=off go -C src/harness test -count=1 " + dir }

// pcrJudge reads one changed-coverage run by its outcome, as the Changed
// coverage step's (a) to (d) say.
func pcrJudge(r pcrRun) (pcrOutcome, string) {
	out := strings.ReplaceAll(r.out, "\r\n", "\n")
	failed := regexp.MustCompile(`(?m)^changed-coverage: FAILED: `).FindString(out) != ""
	if strings.Contains(out, "\nchanged-coverage: not judged (limit during discovery)") || strings.HasPrefix(out, "changed-coverage: not judged (limit during discovery)") {
		if r.exit == 0 {
			return pcrInconclusive, "changed-coverage: not judged (limit during discovery)"
		}
	}
	ms := pcrPreviewRe.FindAllStringSubmatch(out, -1)
	if len(ms) != 1 {
		return pcrOther, fmt.Sprintf("%d internal/ui/preview lines", len(ms))
	}
	line, rest := strings.TrimSpace(ms[0][0]), strings.TrimSpace(ms[0][1])
	if m := pcrCompleteRe.FindStringSubmatch(rest); m != nil {
		x, _ := strconv.ParseFloat(m[1], 64)
		floor, _ := strconv.Atoi(m[2])
		switch {
		case r.exit == 0 && !failed && floor == 85 && x >= 85:
			return pcrPass, line
		case r.exit == 1 && floor == 85 && x < 85 && strings.Contains(out, "changed-coverage: FAILED: 1 of 1 changed packages\n\t"+pcrPkg+": "):
			return pcrShortfall, line
		}
		return pcrOther, line
	}
	if m := pcrNotJudged.FindStringSubmatch(rest); m != nil && r.exit == 0 && !failed {
		if m[1] == "test binary "+pcrPkg+".test failed" {
			return pcrOwnFailed, line
		}
		return pcrInconclusive, line
	}
	return pcrOther, line
}

type pcrAttempt struct {
	run     pcrRun
	started time.Time
	other   *pcrRun // the other package's own run before a rerun
	record  string  // the record file written or replayed
}

type pcrPinState struct {
	s       *pcrSuite
	mb      string
	list    []string
	grepOut string
	grepHit bool
	grepRan bool
	t       string
	six     pcrRun
	cov     []pcrAttempt
	replay  bool
	records string // the records' directory; pcrRecords when empty
}

func (st *pcrPinState) given() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	shallow, err := st.s.git("rev-parse", "--is-shallow-repository")
	if err != nil {
		return err
	}
	if strings.TrimSpace(shallow) != "false" {
		return fmt.Errorf("fail (preflight: full-history checkout): this clone is shallow")
	}
	main, err := st.s.rev("refs/remotes/origin/main")
	if err != nil {
		return fmt.Errorf("origin/main is not fetched: %v", err)
	}
	body, err := st.s.prBody()
	if err != nil {
		return err
	}
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("PR #%d's description is empty", st.s.pr)
	}
	fmt.Printf("    | full-history clone, origin/main %s, PR #%d head %s, description %d bytes\n", main[:12], st.s.pr, st.s.head[:12], len(body))
	return nil
}

// list lists the stage's diff from its merge base with origin/main. Every
// merge after the merge base must be a clean Forge merge of main (P-57): its
// second parent on origin/main and git merge-tree of its parents printing its
// own tree, so it adds nothing but main's commits.
func (st *pcrPinState) listDiff() error {
	mb, err := st.s.git("merge-base", "refs/remotes/origin/main", st.s.head)
	if err != nil {
		return err
	}
	st.mb = strings.TrimSpace(mb)
	fmt.Printf("    $ git merge-base origin/main %s -> %s\n", st.s.head[:12], st.mb[:12])
	merges, err := st.s.lines("rev-list", "--merges", st.s.head, "^"+st.mb)
	if err != nil {
		return err
	}
	for _, m := range merges {
		info, err := st.s.git("log", "-1", "--format=%P%n%an <%ae>%n%T", m)
		if err != nil {
			return err
		}
		f := pcrLines(info)
		parents := strings.Fields(f[0])
		if len(parents) != 2 || !strings.Contains(f[1], "forge-merger@") {
			return fmt.Errorf("merge %s (%s, parents %v) is no Forge merge of main (P-57)", m[:12], f[1], parents)
		}
		if _, err := st.s.git("merge-base", "--is-ancestor", parents[1], "refs/remotes/origin/main"); err != nil {
			return fmt.Errorf("merge %s's second parent %s is not on origin/main (P-57)", m[:12], parents[1][:12])
		}
		tree, err := st.s.git("merge-tree", "--write-tree", parents[0], parents[1])
		if err != nil {
			return fmt.Errorf("merge %s: git merge-tree --write-tree of its parents does not merge cleanly (P-57): %v", m[:12], err)
		}
		if got := pcrLines(tree); len(got) == 0 || got[0] != f[2] {
			return fmt.Errorf("merge %s's tree %s is not git merge-tree's %q of its parents (P-57)", m[:12], f[2], tree)
		}
		fmt.Printf("    | %s: a clean Forge merge of main %s (P-57), excluded\n", m[:12], parents[1][:12])
	}
	fmt.Printf("    $ git diff --name-only %s %s\n", st.mb[:12], st.s.head[:12])
	if st.list, err = st.s.lines("diff", "--name-only", st.mb, st.s.head); err != nil {
		return err
	}
	for _, p := range st.list {
		fmt.Printf("    | %s\n", p)
	}
	return nil
}

func (st *pcrPinState) grep() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	fmt.Printf("    $ git grep -F '%s' %s -- %s\n", pcrPin, st.s.head[:12], pcrCoverage)
	out, hit, err := st.s.pinAt(st.s.head)
	if err != nil {
		return err
	}
	st.grepOut, st.grepHit, st.grepRan = out, hit, true
	fmt.Printf("    | %d lines\n", len(pcrLines(out)))
	return nil
}

func (st *pcrPinState) findT() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	fmt.Printf("    $ git log --diff-filter=A --format=%%H %s -- %s\n", st.s.head[:12], pcrTestFile)
	ts, err := st.s.lines("log", "--diff-filter=A", "--format=%H", st.s.head, "--", pcrTestFile)
	if err != nil {
		return err
	}
	if len(ts) != 1 {
		return fmt.Errorf("%d commits add %s, want one: %v", len(ts), pcrTestFile, ts)
	}
	st.t = strings.TrimSpace(ts[0])
	fmt.Printf("    | T = %s\n", st.t)
	return nil
}

func (st *pcrPinState) sixRun() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	h, err := st.s.windowsCheckout("six")
	if err != nil {
		return err
	}
	defer h.remove()
	ctx, cancel := pcrCtx()
	defer cancel()
	st.six = h.goCmd(ctx, pcrSixCmd, "-C", "tools/harness-gate", "test", "-count=1", "-v", "-run", pcrSixRun, ".")
	return nil
}

// changed runs changed-coverage live in a fresh clean worktree, rerunning an
// inconclusive run at most three runs in all, or replays the sealed records of
// such runs when the suite's deadline leaves too little.
func (st *pcrPinState) changed() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	if st.mb == "" {
		return fmt.Errorf("the merge base is not listed yet")
	}
	recording := os.Getenv(pcrRecordEnv) == "1"
	left, bounded := pcrLeft()
	if bounded && left < pcrRunNeed {
		why := fmt.Errorf("the suite's deadline leaves %s, a live run may need %s", left.Round(time.Second), pcrRunNeed)
		if recording {
			return fmt.Errorf("%v: rerun with %s=1 and -timeout 240m", why, pcrRecordEnv)
		}
		return st.replayRecords(why)
	}
	for n := 1; n <= pcrRunsPerHost; n++ {
		if left, bounded := pcrLeft(); n > 1 && bounded && left < pcrRunNeed {
			return fmt.Errorf("run %d was inconclusive and the suite's deadline leaves %s for a rerun: rerun with -timeout 240m", n-1, left.Round(time.Second))
		}
		h, err := st.s.windowsCheckout("cc")
		if err != nil {
			return err
		}
		ctx, cancel := pcrCtx()
		a := pcrAttempt{started: time.Now()}
		a.run = h.goCmd(ctx, pcrChangedCmd, "-C", "tools/harness-gate", "run", ".", "changed-coverage", "--root", "../..", "--complete", "--limit", "180m")
		// A run stopped by the suite's own deadline is no outcome of the
		// command: it is neither judged nor recorded.
		if ctx.Err() != nil {
			cancel()
			if err := h.remove(); err != nil {
				fmt.Printf("    | removing %s: %v\n", h.dir, err)
			}
			return fmt.Errorf("run %d on %s was stopped at the suite's deadline after %s, before the command's own --limit 180m: rerun with -timeout 240m", n, h.name, a.run.took.Round(time.Second))
		}
		outcome, line := pcrJudge(a.run)
		fmt.Printf("    | run %d on %s: %s: %s\n", n, h.name, outcome, line)
		// (c): before rerunning after another package's failed test binary,
		// that package's own tests run once on this host.
		if outcome == pcrInconclusive && n < pcrRunsPerHost {
			if _, dir, ok := pcrOtherRun(line); ok {
				other := h.goCmd(ctx, pcrOtherCmd(dir), "-C", "src/harness", "test", "-count=1", dir)
				fmt.Printf("%s\n", pcrIndent(pcrTail(other.out, 20)))
				a.other = &other
			}
		}
		stopped := ctx.Err() != nil
		cancel()
		if err := h.remove(); err != nil {
			fmt.Printf("    | removing %s: %v\n", h.dir, err)
		}
		if stopped {
			return fmt.Errorf("run %d on %s was inconclusive and the suite's deadline stopped that package's own test run: rerun with -timeout 240m", n, h.name)
		}
		if recording {
			p, err := st.writeRecord(n, a)
			if err != nil {
				return err
			}
			a.record = p
			fmt.Printf("    | recorded this run in %s\n", filepath.ToSlash(p))
		}
		st.cov = append(st.cov, a)
		if outcome != pcrInconclusive {
			break
		}
	}
	return nil
}

func pcrIndent(s string) string {
	ls := strings.Split(s, "\n")
	for i, l := range ls {
		ls[i] = "    | " + l
	}
	return strings.Join(ls, "\n")
}

// ---- sealed records of live changed-coverage runs ----

func (st *pcrPinState) recordPath(n int) string {
	dir := st.records
	if dir == "" {
		dir = pcrRecords
	}
	return filepath.Join(dir, fmt.Sprintf("changed-coverage-%s-%s-%d.txt", st.s.head[:12], runtime.GOOS, n))
}

func (st *pcrPinState) writeRecord(n int, a pcrAttempt) (string, error) {
	gov, _ := pcrOut("", "go", "version")
	var b strings.Builder
	fmt.Fprintf(&b, "pcr run record\ncommit: %s\nmerge-base: %s\ncommand: %s\nhost: %s/%s\ngo: %s\nworktree: fresh clean worktree\nrun: %d\nstarted: %s\nelapsed: %.1f\nexit: %d\n",
		st.s.head, st.mb, pcrChangedCmd, runtime.GOOS, runtime.GOARCH, strings.TrimSpace(gov), n, a.started.UTC().Format(time.RFC3339), a.run.took.Seconds(), a.run.exit)
	fmt.Fprintf(&b, "--- output ---\n%s", a.run.out)
	if !strings.HasSuffix(a.run.out, "\n") {
		b.WriteString("\n")
	}
	b.WriteString("--- end of output ---\n")
	if a.other != nil {
		fmt.Fprintf(&b, "--- other package: %s exit %d ---\n%s", a.other.cmd, a.other.exit, a.other.out)
		if !strings.HasSuffix(a.other.out, "\n") {
			b.WriteString("\n")
		}
		b.WriteString("--- end of other package ---\n")
	}
	sum := sha256.Sum256([]byte(b.String()))
	b.WriteString("sha256: " + hex.EncodeToString(sum[:]) + "\n")
	p := st.recordPath(n)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	return p, os.WriteFile(p, []byte(b.String()), 0o644)
}

// pcrReadRecord checks a record's seal and returns its fields and its run,
// with the other package's run when the record holds one.
func pcrReadRecord(p string) (map[string]string, pcrAttempt, error) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, pcrAttempt{}, err
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	i := strings.LastIndex(text, "sha256: ")
	if i < 0 {
		return nil, pcrAttempt{}, fmt.Errorf("%s: no sha256 line", p)
	}
	sum := sha256.Sum256([]byte(text[:i]))
	if got := strings.TrimSpace(text[i+len("sha256: "):]); got != hex.EncodeToString(sum[:]) {
		return nil, pcrAttempt{}, fmt.Errorf("%s: sha256 %s does not seal its bytes (%x)", p, got, sum)
	}
	head, rest, ok := strings.Cut(text[:i], "--- output ---\n")
	if !ok || !strings.HasPrefix(head, "pcr run record\n") {
		return nil, pcrAttempt{}, fmt.Errorf("%s: not a pcr run record", p)
	}
	out, tail, ok := strings.Cut(rest, "--- end of output ---\n")
	if !ok {
		return nil, pcrAttempt{}, fmt.Errorf("%s: no end of output", p)
	}
	fields := map[string]string{}
	for _, l := range pcrLines(head)[1:] {
		k, v, _ := strings.Cut(l, ": ")
		fields[k] = v
	}
	a := pcrAttempt{run: pcrRun{cmd: fields["command"], out: out}, record: p}
	if a.run.exit, err = strconv.Atoi(fields["exit"]); err != nil {
		return nil, pcrAttempt{}, fmt.Errorf("%s: exit %q", p, fields["exit"])
	}
	if el, err := strconv.ParseFloat(fields["elapsed"], 64); err == nil {
		a.run.took = time.Duration(el * float64(time.Second))
	}
	if tail != "" {
		m := pcrOtherSecRe.FindStringSubmatch(tail)
		if m == nil {
			return nil, pcrAttempt{}, fmt.Errorf("%s: unreadable text after the output: %q", p, pcrTail(tail, 3))
		}
		o := pcrRun{cmd: m[1], out: m[3]}
		o.exit, _ = strconv.Atoi(m[2])
		a.other = &o
	}
	return fields, a, nil
}

var pcrOtherSecRe = regexp.MustCompile(`(?s)^--- other package: (.+?) exit (-?\d+) ---\n(.*)--- end of other package ---\n$`)

func (st *pcrPinState) replayRecords(why error) error {
	st.replay = true
	var paths []string
	for n := 1; n <= pcrRunsPerHost; n++ {
		if _, err := os.Stat(st.recordPath(n)); err == nil {
			paths = append(paths, st.recordPath(n))
		}
	}
	if len(paths) == 0 {
		return fmt.Errorf("%v, and %s holds no recorded run of it on %s: record one with %s=1 and -timeout 240m", why, pcrRecords, st.s.head[:12], pcrRecordEnv)
	}
	fmt.Printf("    | %v; replaying the sealed records of live runs\n", why)
	for n, p := range paths {
		if p != st.recordPath(n+1) {
			return fmt.Errorf("the records of %s skip run %d", st.s.head[:12], n+1)
		}
		f, a, err := pcrReadRecord(p)
		if err != nil {
			return err
		}
		r := a.run
		want := map[string]string{"commit": st.s.head, "merge-base": st.mb, "command": pcrChangedCmd, "host": runtime.GOOS + "/" + runtime.GOARCH, "run": strconv.Itoa(n + 1)}
		for k, v := range want {
			if f[k] != v {
				return fmt.Errorf("%s: %s is %q, want %q", filepath.ToSlash(p), k, f[k], v)
			}
		}
		outcome, line := pcrJudge(r)
		fmt.Printf("    | %s: run %d of %s (%s, started %s): exit %d after %.1fs: %s: %s\n", filepath.ToSlash(p), n+1, f["commit"][:12], f["go"], f["started"], r.exit, r.took.Seconds(), outcome, line)
		if n < len(paths)-1 && outcome != pcrInconclusive {
			return fmt.Errorf("%s: run %d is %s, yet a later run was recorded", filepath.ToSlash(p), n+1, outcome)
		}
		st.cov = append(st.cov, a)
	}
	return nil
}

func (st *pcrPinState) listOK() error {
	if len(st.list) == 0 {
		return fmt.Errorf("the stage's diff is not listed or empty")
	}
	var extra []string
	hasTest, hasCov := false, false
	for _, p := range st.list {
		switch p {
		case pcrTestFile:
			hasTest = true
		case pcrCoverage:
			hasCov = true
		default:
			extra = append(extra, p)
		}
	}
	if !hasTest || len(extra) > 0 {
		return fmt.Errorf("the list must name %s and at most %s; it names %v (others: %v)", pcrTestFile, pcrCoverage, st.list, extra)
	}
	if !hasCov {
		if out, hit, err := st.s.pinAt(st.mb); err != nil || hit {
			return fmt.Errorf("coverage.go's diff is empty, yet main at the merge base %s holds the pin: %s %v", st.mb[:12], out, err)
		}
		fmt.Printf("    | coverage.go's diff is empty: main at %s already lacks the pin\n", st.mb[:12])
		return nil
	}
	fmt.Printf("    $ git diff -U0 %s %s -- %s\n", st.mb[:12], st.s.head[:12], pcrCoverage)
	d, err := st.s.git("diff", "-U0", st.mb, st.s.head, "--", pcrCoverage)
	if err != nil {
		return err
	}
	added, removed := pcrDiffLines(d)
	if len(added) != 0 || len(removed) != 1 || !strings.Contains(removed[0], pcrPin) {
		return fmt.Errorf("coverage.go's -U0 diff must delete only the internal/ui/preview line and add none; it adds %q and deletes %q", added, removed)
	}
	fmt.Printf("    | -%s\n", removed[0])
	return nil
}

func pcrDiffLines(d string) (added, removed []string) {
	for _, l := range strings.Split(strings.ReplaceAll(d, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
		case strings.HasPrefix(l, "+"):
			added = append(added, l[1:])
		case strings.HasPrefix(l, "-"):
			removed = append(removed, l[1:])
		}
	}
	return added, removed
}

func (st *pcrPinState) tDeletesPin() error {
	if st.t == "" || st.mb == "" {
		return fmt.Errorf("T or the merge base is not found yet")
	}
	ns, err := st.s.lines("diff", "--name-status", st.t+"^", st.t)
	if err != nil {
		return err
	}
	if !slices.Contains(ns, "A\t"+pcrTestFile) {
		return fmt.Errorf("T %s does not add %s: %q", st.t[:12], pcrTestFile, ns)
	}
	numstat, err := st.s.git("diff", "--numstat", st.t+"^", st.t, "--", pcrCoverage)
	if err != nil {
		return err
	}
	numstat = strings.TrimSpace(numstat)
	if numstat == "0\t1\t"+pcrCoverage {
		fmt.Printf("    | git diff --numstat %s^ %s -- %s: %q\n", st.t[:8], st.t[:8], pcrCoverage, numstat)
	} else if out, hit, err := st.s.pinAt(st.t + "^"); err != nil || hit {
		return fmt.Errorf("T %s's coverage.go numstat is %q, not \"0\\t1\\t%s\", and T^ still holds the pin: %s %v", st.t[:12], numstat, pcrCoverage, out, err)
	} else {
		fmt.Printf("    | T^ already lacks the pin; T only adds the test file\n")
	}
	// No commit of the branch holds the tests beside the pin.
	cs, err := st.s.lines("rev-list", st.s.head, "^"+st.mb)
	if err != nil {
		return err
	}
	if !slices.Contains(cs, st.t) {
		return fmt.Errorf("T %s is not a commit of the stage after the merge base %s", st.t[:12], st.mb[:12])
	}
	held := 0
	for _, c := range cs {
		if _, err := st.s.git("cat-file", "-e", c+":"+pcrTestFile); err != nil {
			continue
		}
		held++
		if out, hit, err := st.s.pinAt(c); err != nil || hit {
			return fmt.Errorf("commit %s holds %s beside the pin: %s %v", c[:12], pcrTestFile, out, err)
		}
	}
	fmt.Printf("    | %d commits of the stage hold the test file; none holds the pin\n", held)
	return nil
}

func (st *pcrPinState) grepEmpty() error {
	if !st.grepRan {
		return fmt.Errorf("the grep did not run")
	}
	if st.grepHit || strings.TrimSpace(st.grepOut) != "" {
		return fmt.Errorf("git grep -F '%s' %s -- %s printed:\n%s", pcrPin, st.s.head[:12], pcrCoverage, st.grepOut)
	}
	return nil
}

func (st *pcrPinState) sixPass() error {
	if st.six.cmd == "" {
		return fmt.Errorf("the six-test check did not run")
	}
	var missing []string
	for _, n := range pcrSix {
		if !regexp.MustCompile(`(?m)^\s*--- PASS: ` + regexp.QuoteMeta(n) + ` \(`).MatchString(st.six.out) {
			missing = append(missing, n)
		}
	}
	if fails := pcrFailLines(st.six.out); st.six.exit != 0 || len(fails) > 0 || len(missing) > 0 {
		return fmt.Errorf("the six-test check exited %d with %d \"--- FAIL\" lines; not passing: %v\n%s", st.six.exit, len(fails), missing, pcrTail(st.six.out, 25))
	}
	fmt.Printf("    | exit 0; --- PASS: %s\n", strings.Join(pcrSix, ", "))
	return nil
}

func (st *pcrPinState) changedPass() error {
	if len(st.cov) == 0 {
		return fmt.Errorf("the changed-coverage command did not run")
	}
	how := "live"
	if st.replay {
		how = "replayed from " + filepath.ToSlash(pcrRecords)
	}
	ls, err := pcrCheckAttempts(st.cov)
	for _, l := range ls {
		fmt.Printf("    | %s (%s)\n", l, how)
	}
	if err != nil {
		last := st.cov[len(st.cov)-1]
		return fmt.Errorf("%v\n%s", err, pcrTail(last.run.out, 25))
	}
	return nil
}

// pcrCheckAttempts reads one host's changed-coverage runs on one head as the
// Changed coverage step's (c) says: every run but the last is inconclusive, at
// most three runs, each rerun after another package's failed test binary is
// preceded by that package's own go test -count=1 run, and the last run is
// (a), exit 0.
func pcrCheckAttempts(cov []pcrAttempt) ([]string, error) {
	var ls []string
	if len(cov) == 0 || len(cov) > pcrRunsPerHost {
		return nil, fmt.Errorf("%d changed-coverage runs; one to %d are allowed per host on one head", len(cov), pcrRunsPerHost)
	}
	for i, a := range cov {
		outcome, line := pcrJudge(a.run)
		ls = append(ls, fmt.Sprintf("run %d: exit %d, %s: %s", i+1, a.run.exit, outcome, line))
		if i == len(cov)-1 {
			if outcome != pcrPass || a.run.exit != 0 {
				msg := fmt.Sprintf("changed-coverage run %d is %s, exit %d: %s", i+1, outcome, a.run.exit, line)
				if outcome == pcrInconclusive {
					msg += fmt.Sprintf("; %d inconclusive runs on this host", i+1)
					if i+1 == pcrRunsPerHost {
						msg += " is a plan gap (P-112 (3) (c))"
					}
				}
				return ls, fmt.Errorf("%s", msg)
			}
			break
		}
		if outcome != pcrInconclusive {
			return ls, fmt.Errorf("changed-coverage run %d is %s (%s), yet run %d followed it; only an inconclusive run is rerun", i+1, outcome, line, i+2)
		}
		pkg, dir, ok := pcrOtherRun(line)
		if !ok {
			continue
		}
		if a.other == nil || a.other.cmd != pcrOtherCmd(dir) {
			return ls, fmt.Errorf("run %d names %s.test failed, but %q did not run before run %d", i+1, pkg, pcrOtherCmd(dir), i+2)
		}
		if !regexp.MustCompile(`(?m)^(ok|FAIL|---)\s`).MatchString(a.other.out) {
			return ls, fmt.Errorf("run %d's other-package run %q printed no test result:\n%s", i+1, a.other.cmd, pcrTail(a.other.out, 10))
		}
		ls = append(ls, fmt.Sprintf("  before run %d: %s exit %d: %s", i+2, a.other.cmd, a.other.exit, strings.Join(pcrLines(pcrTail(a.other.out, 3)), " / ")))
	}
	return ls, nil
}

// pcrBlock is the PR description's block whose heading line holds title: the
// lines after it up to the next heading of its level or above.
func pcrBlock(body, title string) (string, bool) {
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

func (st *pcrPinState) blockNames() error {
	body, err := st.s.prBody()
	if err != nil {
		return err
	}
	block, ok := pcrBlock(body, "Preview repair (P-112)")
	if !ok {
		return fmt.Errorf("PR #%d's description has no Preview repair (P-112) block", st.s.pr)
	}
	if st.t == "" {
		return fmt.Errorf("T is not found yet")
	}
	var missing []string
	need := func(what string, ok bool) {
		if !ok {
			missing = append(missing, what)
		}
	}
	has := func(re string) bool { return regexp.MustCompile(re).MatchString(block) }
	for _, c := range []string{pcrS, pcrS14} {
		need("commit "+c, strings.Contains(block, c))
		_, err := st.s.git("merge-base", "--is-ancestor", c, st.s.head)
		need("the head holding "+c, err == nil)
	}
	need("the baseline command", strings.Contains(block, pcrBaselineCmd))
	need("T "+st.t[:8], strings.Contains(block, st.t[:8]))
	need("T's A line", has(`(?m)^A\s+`+regexp.QuoteMeta(pcrTestFile)+`\s*$`))
	if out, hit, _ := st.s.pinAt(st.t + "^"); hit && out != "" {
		need("T's M line", has(`(?m)^M\s+`+regexp.QuoteMeta(pcrCoverage)+`\s*$`))
		need("T's numstat", has(`(?m)^0\s+1\s+`+regexp.QuoteMeta(pcrCoverage)+`\s*$`))
		need("T's -U0 deletion of the pin", has(`(?m)^-\s*".*`+regexp.QuoteMeta(pcrPin)))
	}
	need("the grep printing nothing on the head", has(`(?i)grep[^\n]*prints nothing`))
	need("the six-test command", strings.Contains(block, pcrSixCmd))
	for _, n := range pcrSix {
		need(n, strings.Contains(block, n))
	}
	need("the changed-coverage command", strings.Contains(block, pcrChangedCmd))
	for _, host := range []string{"Windows", "WSL"} {
		ls, err := pcrBlockAttempts(block, host)
		for _, l := range ls {
			fmt.Printf("    | block, %s %s\n", host, l)
		}
		if err != nil {
			need(fmt.Sprintf("%s's changed-coverage runs as the Changed coverage step reads them (%v)", host, err), false)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the Preview repair (P-112) block does not name: %s", strings.Join(missing, "; "))
	}
	return nil
}

var pcrBlockLineRe = regexp.MustCompile("`(changed-coverage: [^`]*)`")

// pcrBlockAttempts reads host's rows of the block's changed-coverage table,
// | host | attempt | times | `preview line` | exit | outcome |, in order. Each
// row's outcome must be the one its line and exit code give, and the rows
// must read as pcrCheckAttempts says, the other package's command and its
// ok or FAIL line named in the block before each rerun that needs one.
func pcrBlockAttempts(block, host string) ([]string, error) {
	var cov []pcrAttempt
	for _, l := range strings.Split(block, "\n") {
		cells := strings.Split(strings.TrimSpace(l), "|")
		if len(cells) < 4 || strings.Fields(strings.TrimSpace(cells[1]) + " x")[0] != host {
			continue
		}
		at := -1
		for i, c := range cells {
			if pcrBlockLineRe.MatchString(c) {
				at = i
				break
			}
		}
		if at < 0 {
			continue
		}
		if at+2 >= len(cells) {
			return nil, fmt.Errorf("row %q has no exit and outcome cells", strings.TrimSpace(l))
		}
		n, err := strconv.Atoi(strings.TrimSpace(cells[2]))
		if err != nil || n != len(cov)+1 {
			return nil, fmt.Errorf("row %q is not attempt %d", strings.TrimSpace(l), len(cov)+1)
		}
		exit, err := strconv.Atoi(strings.TrimSpace(cells[at+1]))
		if err != nil {
			return nil, fmt.Errorf("attempt %d names no exit code: %q", n, strings.TrimSpace(cells[at+1]))
		}
		line := pcrBlockLineRe.FindStringSubmatch(cells[at])[1]
		a := pcrAttempt{run: pcrRun{exit: exit, out: line + "\n"}}
		if outcome, _ := pcrJudge(a.run); !strings.Contains(cells[at+2], string(outcome)) {
			return nil, fmt.Errorf("attempt %d's outcome %q is not %s, which exit %d and %q give", n, strings.TrimSpace(cells[at+2]), outcome, exit, line)
		}
		if pkg, dir, ok := pcrOtherRun(line); ok {
			re := regexp.MustCompile(`(?m)^\s*(ok|FAIL)\s+` + regexp.QuoteMeta(pkg) + `(?:\s[^\n]*)?$(?:(?:\n[^\n]*){0,2}?\n\s*exit: (-?\d+))?`)
			if m := re.FindStringSubmatch(block); m != nil && strings.Contains(block, pcrOtherCmd(dir)) {
				o := &pcrRun{cmd: pcrOtherCmd(dir), out: strings.TrimSpace(m[0]) + "\n"}
				if m[1] == "FAIL" {
					o.exit = 1
				}
				if m[2] != "" {
					o.exit, _ = strconv.Atoi(m[2])
				}
				a.other = o
			}
		}
		cov = append(cov, a)
	}
	return pcrCheckAttempts(cov)
}

// ---- the step trace Forge reads ----

var pcrKW map[string][]string

func pcrKeywords() (map[string][]string, error) {
	b, err := os.ReadFile(pcrFeature)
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

type pcrTraced struct {
	id, text string
	done     bool
}

// pcrTrace prints each step as "<Keyword> <text>" before it runs and its
// outcome after, and checks at the scenario's end that every feature step was
// traced in order and ended "-> done.".
type pcrTrace struct {
	name    string
	ids     map[string]int
	want    []string
	printed []pcrTraced
	start   time.Time
	failed  bool
}

func pcrTraceLines(err error) (string, []string) {
	ls := strings.Split(strings.TrimRight(strings.ReplaceAll(err.Error(), "\r\n", "\n"), "\n"), "\n")
	rest := ls[1:]
	if len(rest) > pcrTraceMax {
		rest = append(rest[:pcrTraceMax-1:pcrTraceMax-1], fmt.Sprintf("(%d more lines)", len(rest)-pcrTraceMax+1))
	}
	return ls[0], rest
}

func (tr *pcrTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = pcrTrace{name: sc.Name, ids: map[string]int{}}
		for i, st := range sc.Steps {
			tr.ids[st.Id] = i
			tr.want = append(tr.want, st.Text)
		}
		fmt.Printf("Scenario: %s\n", sc.Name)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		kw := "*"
		if i, ok := tr.ids[st.Id]; ok && i < len(pcrKW[tr.name]) {
			kw = pcrKW[tr.name][i]
		}
		fmt.Printf("  %s %s\n", kw, st.Text)
		tr.printed = append(tr.printed, pcrTraced{id: st.Id, text: st.Text})
		tr.start = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.start).Seconds()
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n].id != st.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", st.Text, pcrSeconds(d))
		case err != nil:
			tr.failed = true
			first, rest := pcrTraceLines(err)
			for _, l := range rest {
				fmt.Printf("    | %s\n", l)
			}
			fmt.Printf("  -> error: %s (%s)\n", first, pcrSeconds(d))
		case status == godog.StepPassed:
			tr.printed[n].done = true
			fmt.Printf("  -> done. (%s)\n", pcrSeconds(d))
		default:
			tr.failed = true
			fmt.Printf("  -> error: step %s (%s)\n", status, pcrSeconds(d))
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil || tr.failed {
			return c, err
		}
		if len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced", len(tr.printed), len(tr.want))
		}
		for i, p := range tr.printed {
			if p.text != tr.want[i] || !p.done {
				return c, fmt.Errorf("trace check: step %d is %q (done %v), want %q done", i+1, p.text, p.done, tr.want[i])
			}
		}
		if kws := pcrKW[tr.name]; len(kws) != len(tr.want) {
			return c, fmt.Errorf("trace check: the feature file lists %d keywords for %q, the scenario has %d steps", len(kws), tr.name, len(tr.want))
		}
		return c, nil
	})
}

// pcrSeconds formats d seconds with three decimals in the invariant culture.
func pcrSeconds(d float64) string { return strconv.FormatFloat(d, 'f', 3, 64) + "s" }

func InitializeScenario_senders_uploads_importer_and_updater_preview_coverage_repair_on_main(ctx *godog.ScenarioContext) {
	own := &pcrOwnState{s: pcr}
	pin := &pcrPinState{s: pcr}
	(&pcrTrace{}).register(ctx)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		own.close()
		return c, err
	})
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("a fresh clean checkout of this stage's branch head on the Windows lane host and in the lane machine's WSL distribution", own.checkouts)
	step("on each host the baseline coverage command runs on the preview package and the profile's blocks are counted", own.baseline)
	step("on each host the TestPreviewCover tests run with -count=3", own.repeat)
	step("on both hosts the profile shows 100*covered >= 86*total", own.coverOK)
	step(`on both hosts both commands exit 0 and print no "--- FAIL" line`, own.exitsOK)
	step("the committed preview_cover_test.go holds no time.Sleep", own.noSleep)

	step("this stage's PR head in a full-history checkout with origin/main fetched and its PR description read with gh pr view", pin.given)
	step("the stage's diff from its merge base with origin/main is listed with Forge's clean merges of main excluded", pin.listDiff)
	step("git grep looks for the internal/ui/preview pin in the PR head's tools/harness-gate/coverage.go", pin.grep)
	step("T is found as the commit that adds preview_cover_test.go", pin.findT)
	step("the six-test check of the tests-and-pin check step runs", pin.sixRun)
	step("the changed-coverage command runs with --complete --limit 180m", pin.changed)
	step("the list names only preview_cover_test.go and at most coverage.go, whose -U0 diff against the merge base deletes only the internal/ui/preview line and adds none", pin.listOK)
	step("T deletes the pin in the same commit that adds the test file, so no commit holds the tests beside the pin", pin.tDeletesPin)
	step("the grep prints nothing", pin.grepEmpty)
	step("the six-test check exits 0 with each of its six tests passing", pin.sixPass)
	step("the changed-coverage command exits 0 with the internal/ui/preview line complete, 85% or more and floor 85", pin.changedPass)
	step("the PR's Preview repair (P-112) block names those outputs", pin.blockNames)
}

// The changed-coverage reading of the Changed coverage step: (a) passes, and
// every other outcome is named as the step's (b1), (b2), (c) or (d).
func TestPreviewRepairJudgesChangedCoverage(t *testing.T) {
	line := func(rest string) string { return "changed-coverage: " + pcrPkg + " " + rest + "\n" }
	cases := []struct {
		name string
		run  pcrRun
		want pcrOutcome
	}{
		{"pass", pcrRun{exit: 0, out: "ok x\n" + line("95.1% floor 85 complete")}, pcrPass},
		{"pass at the floor", pcrRun{exit: 0, out: line("85% floor 85 complete")}, pcrPass},
		{"other floor", pcrRun{exit: 0, out: line("95.1% floor 84 complete")}, pcrOther},
		{"shortfall", pcrRun{exit: 1, out: line("84.9% floor 85 complete") + "changed-coverage: FAILED: 1 of 1 changed packages\n\t" + pcrPkg + ": 84.9% < 85% of statements (489 of 576 covered)\n"}, pcrShortfall},
		{"shortfall without its diagnostic", pcrRun{exit: 1, out: line("84.9% floor 85 complete") + "changed-coverage: FAILED: 1 of 1 changed packages\n"}, pcrOther},
		{"own tests failed", pcrRun{exit: 0, out: line("not judged (test binary " + pcrPkg + ".test failed)")}, pcrOwnFailed},
		{"another binary failed", pcrRun{exit: 0, out: line("not judged (test binary " + pcrModule + "/internal/ui/nav.test failed)")}, pcrInconclusive},
		{"limit", pcrRun{exit: 0, out: line("not judged (limit)")}, pcrInconclusive},
		{"limit during discovery", pcrRun{exit: 0, out: "changed-coverage: not judged (limit during discovery)\n"}, pcrInconclusive},
		{"no preview line", pcrRun{exit: 0, out: "changed-coverage: other 90% floor 85 complete\n"}, pcrOther},
		{"exit 2", pcrRun{exit: 2, out: "harness-gate changed-coverage: unexpected arguments\n"}, pcrOther},
		{"partial", pcrRun{exit: 0, out: line(">= 90% floor 85 partial (3 of 9 test binaries)")}, pcrOther},
	}
	for _, c := range cases {
		if got, _ := pcrJudge(c.run); got != c.want {
			t.Errorf("%s: pcrJudge = %s, want %s", c.name, got, c.want)
		}
	}
}

// A profile's statements are counted once per block, covered when any listing
// of the block has a non-zero count.
func TestPreviewRepairCountsProfileBlocks(t *testing.T) {
	got, err := pcrCount("mode: set\na.go:1.1,2.2 3 1\na.go:3.1,4.2 2 0\nb.go:1.1,2.2 5 0\nb.go:1.1,2.2 5 1\n")
	if err != nil || got != (pcrCover{covered: 8, total: 10}) {
		t.Fatalf("pcrCount = %+v, %v; want 8 of 10", got, err)
	}
	if _, err := pcrCount("a.go:1.1,2.2 3 1\n"); err == nil {
		t.Fatal("a profile without its mode line was counted")
	}
}

// A sealed record replays only while its bytes match its seal.
func TestPreviewRepairRecordSeal(t *testing.T) {
	dir := t.TempDir()
	body := "pcr run record\ncommit: c\ncommand: x\nexit: 0\nelapsed: 1.5\n--- output ---\nhello\n--- end of output ---\n"
	sum := sha256.Sum256([]byte(body))
	p := filepath.Join(dir, "r.txt")
	if err := os.WriteFile(p, []byte(body+"sha256: "+hex.EncodeToString(sum[:])+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, a, err := pcrReadRecord(p)
	if err != nil || f["commit"] != "c" || a.run.out != "hello\n" || a.run.exit != 0 || a.other != nil {
		t.Fatalf("pcrReadRecord = %v, %+v, %v", f, a, err)
	}
	if err := os.WriteFile(p, []byte(strings.Replace(body, "hello", "HELLO", 1)+"sha256: "+hex.EncodeToString(sum[:])+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pcrReadRecord(p); err == nil {
		t.Fatal("a record whose bytes changed was replayed")
	}
}

const pcrNavPkg = pcrModule + "/internal/ui/nav"

func pcrTestLine(rest string) string { return "changed-coverage: " + pcrPkg + " " + rest }

// Every run but the last is inconclusive, a rerun after another package's
// failed binary follows that package's own run, and the last run is (a).
func TestPreviewRepairChecksAttempts(t *testing.T) {
	pass := pcrAttempt{run: pcrRun{out: pcrTestLine("95.1% floor 85 complete") + "\n"}}
	nav := pcrAttempt{run: pcrRun{out: pcrTestLine("not judged (test binary "+pcrNavPkg+".test failed)") + "\n"}}
	navRun := nav
	navRun.other = &pcrRun{cmd: pcrOtherCmd("./internal/ui/nav"), exit: 1, out: "FAIL\t" + pcrNavPkg + "\t12.051s\n"}
	limit := pcrAttempt{run: pcrRun{out: pcrTestLine("not judged (limit)") + "\n"}}
	exit2 := pass
	exit2.run.exit = 2
	cases := []struct {
		name string
		cov  []pcrAttempt
		ok   bool
	}{
		{"one pass", []pcrAttempt{pass}, true},
		{"rerun after the other package's run", []pcrAttempt{navRun, limit, pass}, true},
		{"rerun without the other package's run", []pcrAttempt{nav, pass}, false},
		{"a run after a pass", []pcrAttempt{pass, pass}, false},
		{"three inconclusive runs", []pcrAttempt{limit, limit, limit}, false},
		{"four runs", []pcrAttempt{limit, limit, limit, pass}, false},
		{"last run exits 2", []pcrAttempt{exit2}, false},
		{"no run", nil, false},
	}
	for _, c := range cases {
		if _, err := pcrCheckAttempts(c.cov); (err == nil) != c.ok {
			t.Errorf("%s: pcrCheckAttempts err = %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// The block's changed-coverage table is read row by row: attempt numbers,
// exit codes, outcomes and the other package's run before each rerun.
func TestPreviewRepairReadsBlockAttempts(t *testing.T) {
	row := func(host, n, line, exit, outcome string) string {
		return "| " + host + " | " + n + " | 07:34 → 07:44 | `" + line + "` | " + exit + " | **" + outcome + "** |\n"
	}
	navLine := pcrTestLine("not judged (test binary " + pcrNavPkg + ".test failed)")
	other := "\n" + pcrOtherCmd("./internal/ui/nav") + "\n```\nFAIL\t" + pcrNavPkg + "\t12.051s\nFAIL\nexit: 1\n```\n"
	table := "| Host | Attempt | Times | Preview line | Exit | Outcome |\n|---|---|---|---|---|---|\n" +
		row("Windows", "1", pcrTestLine("95.1% floor 85 complete"), "0", "(a) pass") +
		row("WSL", "1", navLine, "0", "(c) inconclusive") +
		row("WSL", "2", pcrTestLine("94.9% floor 85 complete"), "0", "(a) pass") +
		"| Windows (go1.27.5) | 1 | 539 | 576 | true (93.6%) | 0 |\n"
	for _, host := range []string{"Windows", "WSL"} {
		ls, err := pcrBlockAttempts(table+other, host)
		if err != nil {
			t.Errorf("%s: %v (%q)", host, err, ls)
		}
		if host == "WSL" && !strings.Contains(strings.Join(ls, "\n"), pcrOtherCmd("./internal/ui/nav")+" exit 1: FAIL\t"+pcrNavPkg+"\t12.051s / FAIL / exit: 1") {
			t.Errorf("WSL: the other package's exit 1 was not read: %q", ls)
		}
	}
	bad := map[string]string{
		"no other-package run":   table,
		"outcome not the line's": strings.Replace(table, "(c) inconclusive", "(a) pass", 1) + other,
		"no exit code":           strings.Replace(table, "` | 0 | **(c)", "` | ? | **(c)", 1) + other,
		"attempt skipped":        strings.Replace(table, "| WSL | 2 |", "| WSL | 3 |", 1) + other,
	}
	for name, block := range bad {
		if _, err := pcrBlockAttempts(block, "WSL"); err == nil {
			t.Errorf("%s: the WSL rows were read as passing", name)
		}
	}
}

// Sealed records replay in run order with the other package's run, and a
// record after a non-inconclusive run is refused.
func TestPreviewRepairReplaysInconclusiveRuns(t *testing.T) {
	st := &pcrPinState{s: &pcrSuite{head: strings.Repeat("ab", 20)}, mb: strings.Repeat("cd", 20), records: t.TempDir()}
	navRun := pcrAttempt{run: pcrRun{out: pcrTestLine("not judged (test binary "+pcrNavPkg+".test failed)") + "\n"}}
	navRun.other = &pcrRun{cmd: pcrOtherCmd("./internal/ui/nav"), exit: 1, out: "--- FAIL: TestX (5.00s)\nFAIL\t" + pcrNavPkg + "\t12.051s\n"}
	pass := pcrAttempt{run: pcrRun{out: "ok x\n" + pcrTestLine("95.1% floor 85 complete") + "\n"}}
	for n, a := range []pcrAttempt{navRun, pass} {
		if _, err := st.writeRecord(n+1, a); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.replayRecords(errors.New("test")); err != nil {
		t.Fatal(err)
	}
	if len(st.cov) != 2 || st.cov[0].other == nil || st.cov[0].other.out != navRun.other.out || st.cov[0].other.exit != 1 {
		t.Fatalf("replayed %+v", st.cov)
	}
	if _, err := pcrCheckAttempts(st.cov); err != nil {
		t.Fatal(err)
	}
	if _, err := st.writeRecord(1, pass); err != nil {
		t.Fatal(err)
	}
	st.cov = nil
	if err := st.replayRecords(errors.New("test")); err == nil {
		t.Fatal("a record after a passing run was replayed")
	}
}

func TestE2E_senders_uploads_importer_and_updater_preview_coverage_repair_on_main(t *testing.T) {
	var err error
	if pcrKW, err = pcrKeywords(); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	pcrOuterT = t
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_preview_coverage_repair_on_main",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_preview_coverage_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{pcrFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the preview coverage repair scenarios failed")
	}
}

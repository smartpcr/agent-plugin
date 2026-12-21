//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 4.4 "Modules Gate Fixture Vendor Records on Main" (P-167) reads its facts
// from git, gh and the Go toolchain. "The PR head" is the stage PR's head, fetched
// as refs/remotes/origin/pr/<n>. Every guarded run of TestModulesGateNamesRM4 runs
// in a fresh `git worktree add --detach` checkout under the system temp directory,
// removed when its scenario ends.

const (
	mgfFeature = "cloud_platform_model_credentials_modules_gate_fixture_vendor_records_on_main.feature"
	mgfBranch  = "ws/harness-DSH-M5/phase-cloud-platform-model-credentials-stage-modules-gate-fixture-vendor-records-on-main"
	mgfFile    = "tools/harness-gate/modules_gate_test.go"
	mgfTest    = "TestModulesGateNamesRM4"
	mgfStage42 = "fabbbe8857020a60fd7df26fb41e9aa7a39c4df2"
	mgfSlice   = `for _, dir := range []string{"src/go", "src/sdk", "src/harness", "docs/harness/libs"} {`
	mgfPkg     = "github.com/smartpcr/agent-plugin/tools/harness-gate"
	mgfBlock   = "Modules gate fixture (P-167)"
	mgfRunCap  = 35 * time.Minute
	mgfTailMax = 40
)

// The guarded command of P-167 (1), (4), after `go`.
var mgfArgs = []string{"-C", "tools/harness-gate", "test", "-count=1", "-timeout", "30m", "-v", "-run", "^" + mgfTest + "$", "."}

var (
	mgfPassRe = regexp.MustCompile(`(?m)^\s*--- PASS: ` + mgfTest + ` \(\d+(\.\d+)?s\)`)
	mgfFailRe = regexp.MustCompile(`(?m)^\s*--- FAIL: ` + mgfTest + ` \(\d+(\.\d+)?s\)`)
	mgfAnyRe  = regexp.MustCompile(`(?m)^\s*--- (FAIL|SKIP)\b`)
	mgfSkipRe = regexp.MustCompile(`(?m)^\s*--- SKIP\b`)
	mgfOkRe   = regexp.MustCompile(`(?m)^ok\s+` + regexp.QuoteMeta(mgfPkg) + `\s`)
	mgfC3Re   = regexp.MustCompile(`docs/harness/libs/[^\s:]+\.md does not exist \(M5-C-3\)`)
	mgfHexRe  = regexp.MustCompile("`([0-9a-f]{40})`")
	// Direct requires of the cloud modules Stage 4.2 adds (D-M5-3): AWS, Google, Azure.
	mgfCloud = map[string]string{
		"AWS":    "github.com/aws/aws-sdk-go-v2",
		"Google": "golang.org/x/oauth2",
		"Azure":  "github.com/Azure/azure-sdk-for-go/sdk/azidentity",
	}
)

// ---- the stage's shared facts ----

type mgfSuite struct {
	once sync.Once
	err  error
	root string // repository top level
	slug string // owner/name of origin
	pr   int
	head string // the PR head
	base string // its merge base with origin/main

	bodyOnce sync.Once
	body     string
	bodyErr  error
}

var mgf = &mgfSuite{}

func (s *mgfSuite) ready() error {
	s.once.Do(func() { s.err = s.setup() })
	return s.err
}

func (s *mgfSuite) setup() error {
	for _, tool := range []string{"git", "gh", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("fail (preflight: %s): %v", tool, err)
		}
	}
	top, err := mgfOut("", nil, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("fail (preflight: service:repo-files): %v", err)
	}
	s.root = filepath.FromSlash(strings.TrimSpace(top))
	if sh, err := s.git("rev-parse", "--is-shallow-repository"); err != nil || strings.TrimSpace(sh) != "false" {
		return fmt.Errorf("fail (preflight: service:git): this clone is shallow or unreadable (%q, %v)", strings.TrimSpace(sh), err)
	}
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
	fmt.Printf("    $ gh pr list -R %s --head %s --state all\n", s.slug, mgfBranch)
	out, err := mgfOut(s.root, nil, "gh", "pr", "list", "-R", s.slug, "--head", mgfBranch, "--state", "all", "--json", "number,headRefOid", "--limit", "5")
	if err != nil {
		return fmt.Errorf("fail (preflight: gh): %v", err)
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil || len(prs) == 0 {
		return fmt.Errorf("no PR has the head branch %s (%v)", mgfBranch, err)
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
	base, err := s.git("merge-base", "refs/remotes/origin/main", s.head)
	if err != nil {
		return err
	}
	s.base = strings.TrimSpace(base)
	fmt.Printf("    | PR #%d, head %s, merge base %s\n", s.pr, s.head, s.base)
	return nil
}

func mgfEnv(base []string, set ...string) []string {
	var env []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if !slices.ContainsFunc(set, func(s string) bool { return strings.EqualFold(strings.SplitN(s, "=", 2)[0], k) }) {
			env = append(env, kv)
		}
	}
	return append(env, set...)
}

// mgfOut runs name in dir with stdin and returns its stdout; a failure carries the stderr.
func mgfOut(dir string, stdin []byte, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = mgfEnv(os.Environ(), "GOWORK=off", "GH_PROMPT_DISABLED=1")
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	b, err := cmd.Output()
	if err != nil {
		return string(b), fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, mgfTail(stderr.String(), 15))
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

func (s *mgfSuite) git(args ...string) (string, error) { return mgfOut(s.root, nil, "git", args...) }

func (s *mgfSuite) rev(r string) (string, error) {
	out, err := s.git("rev-parse", "--verify", "-q", r+"^{commit}")
	return strings.TrimSpace(out), err
}

func (s *mgfSuite) prBody() (string, error) {
	s.bodyOnce.Do(func() {
		fmt.Printf("    $ gh pr view %d --json body\n", s.pr)
		s.body, s.bodyErr = mgfOut(s.root, nil, "gh", "pr", "view", strconv.Itoa(s.pr), "-R", s.slug, "--json", "body", "--jq", ".body")
		if s.bodyErr != nil {
			s.bodyErr = fmt.Errorf("fail (preflight: gh): %v", s.bodyErr)
		}
	})
	return s.body, s.bodyErr
}

func mgfLines(out string) []string {
	var ls []string
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			ls = append(ls, l)
		}
	}
	return ls
}

func mgfTail(s string, n int) string {
	ls := strings.Split(strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
	if len(ls) > n {
		ls = append([]string{fmt.Sprintf("(%d earlier lines)", len(ls)-n)}, ls[len(ls)-n:]...)
	}
	return strings.Join(ls, "\n")
}

// ---- fresh worktrees and the guarded run ----

type mgfTree struct {
	s   *mgfSuite
	dir string
	at  string
}

// worktree makes a fresh `git worktree add --detach` checkout of commit under the
// system temp directory (short paths: the test copies the product modules again
// under its own t.TempDir).
func (s *mgfSuite) worktree(commit string) (*mgfTree, error) {
	dir, err := os.MkdirTemp("", "mgf")
	if err != nil {
		return nil, fmt.Errorf("fail (preflight: service:tempfs): %v", err)
	}
	fmt.Printf("    $ git worktree add --detach %s %s\n", dir, commit)
	if _, err := s.git("worktree", "add", "--detach", "-f", dir, commit); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	w := &mgfTree{s: s, dir: dir, at: commit}
	head, err := w.git("rev-parse", "HEAD")
	if err != nil {
		w.remove()
		return nil, err
	}
	if strings.TrimSpace(head) != commit {
		w.remove()
		return nil, fmt.Errorf("worktree %s is at %s, want %s", dir, strings.TrimSpace(head), commit)
	}
	st, err := w.git("status", "--porcelain", "--untracked-files=all")
	if err != nil || strings.TrimSpace(st) != "" {
		w.remove()
		return nil, fmt.Errorf("worktree %s is not clean (%v):\n%s", dir, err, st)
	}
	return w, nil
}

func (w *mgfTree) git(args ...string) (string, error) { return mgfOut(w.dir, nil, "git", args...) }

func (w *mgfTree) remove() {
	if w == nil {
		return
	}
	fmt.Printf("    $ git worktree remove --force %s\n", w.dir)
	if _, err := w.s.git("worktree", "remove", "--force", w.dir); err != nil {
		fmt.Printf("    | %v\n", strings.SplitN(err.Error(), "\n", 2)[0])
	}
	os.RemoveAll(w.dir)
	_, _ = w.s.git("worktree", "prune")
}

type mgfRun struct {
	out  string
	exit int
	took time.Duration
	err  error // the run could not start or was cut off
}

// guarded runs P-167's guarded command in w with cpus of the lane's 16 cores.
func (w *mgfTree) guarded(label string, cpus int) mgfRun {
	ctx, cancel := context.WithTimeout(context.Background(), mgfRunCap)
	defer cancel()
	fmt.Printf("    $ DSH_GATE_SELF=1 GOWORK=off go %s   (%s, in %s, GOMAXPROCS=%d)\n", strings.Join(mgfArgs, " "), label, w.dir, cpus)
	cmd := exec.CommandContext(ctx, "go", mgfArgs...)
	cmd.Dir = w.dir
	cmd.Env = mgfEnv(os.Environ(), "DSH_GATE_SELF=1", "GOWORK=off",
		"GOFLAGS=-p="+strconv.Itoa(cpus), "GOMAXPROCS="+strconv.Itoa(cpus))
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	start := time.Now()
	err := cmd.Run()
	r := mgfRun{out: strings.ReplaceAll(buf.String(), "\r\n", "\n"), took: time.Since(start)}
	var ee *exec.ExitError
	switch {
	case ctx.Err() != nil:
		r.exit, r.err = -1, fmt.Errorf("%s: cut off after %s", label, mgfRunCap)
	case err == nil:
	case errors.As(err, &ee):
		r.exit = ee.ExitCode()
	default:
		r.exit, r.err = -1, fmt.Errorf("%s: %v", label, err)
	}
	fmt.Printf("    | %s: exit %d after %s\n", label, r.exit, r.took.Round(time.Millisecond))
	for _, l := range mgfLines(r.out) {
		if mgfPassRe.MatchString(l) || mgfAnyRe.MatchString(l) || strings.HasPrefix(l, "ok ") || strings.HasPrefix(l, "FAIL") {
			fmt.Printf("    | %s\n", strings.TrimSpace(l))
		}
	}
	return r
}

func (r mgfRun) context(label string) string {
	return fmt.Sprintf("%s run (exit %d):\n%s", label, r.exit, mgfTail(r.out, mgfTailMax))
}

// ---- scenario 1: the guarded run on the PR head ----

type mgfHeadState struct {
	s     *mgfSuite
	tree  *mgfTree
	list  []string // literal `git diff --name-only <merge base> HEAD`
	walk  []string // per-commit names after the merge base, clean Forge merges excluded
	run   *mgfRun
	ready bool
}

func (st *mgfHeadState) close() { st.tree.remove(); st.tree = nil }

func (st *mgfHeadState) given() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	w, err := st.s.worktree(st.s.head)
	if err != nil {
		return err
	}
	st.tree, st.ready = w, true
	return nil
}

func (st *mgfHeadState) need() error {
	if !st.ready || st.tree == nil {
		return fmt.Errorf("no checkout of the PR head: the Given step did not run")
	}
	return nil
}

// mgfCleanMerge says whether c, a merge on the branch's first-parent chain, is a
// clean Forge merge of main (P-57): two parents, the second on origin/main, and a
// tree git merge-tree reproduces with no conflict.
func (s *mgfSuite) cleanMerge(c string, parents []string) error {
	if len(parents) != 2 {
		return fmt.Errorf("%s has %d parents", c, len(parents))
	}
	if _, err := s.git("merge-base", "--is-ancestor", parents[1], "refs/remotes/origin/main"); err != nil {
		return fmt.Errorf("%s's second parent %s is not on origin/main", c, parents[1])
	}
	tree, err := s.git("rev-parse", c+"^{tree}")
	if err != nil {
		return err
	}
	mt, err := s.git("merge-tree", "--write-tree", parents[0], parents[1])
	if err != nil {
		return fmt.Errorf("%s does not merge cleanly: %v", c, err)
	}
	if got := strings.TrimSpace(strings.SplitN(mt, "\n", 2)[0]); got != strings.TrimSpace(tree) {
		return fmt.Errorf("%s's tree %s is not git merge-tree's %s", c, strings.TrimSpace(tree), got)
	}
	return nil
}

func (st *mgfHeadState) listDiff() error {
	if err := st.need(); err != nil {
		return err
	}
	s := st.s
	fmt.Printf("    $ git diff --name-only $(git merge-base origin/main HEAD) HEAD   (merge base %s)\n", s.base)
	out, err := st.tree.git("diff", "--name-only", s.base, "HEAD")
	if err != nil {
		return err
	}
	st.list = mgfLines(out)
	chain, err := s.git("rev-list", "--first-parent", "--reverse", "--parents", s.base+".."+s.head)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, l := range mgfLines(chain) {
		f := strings.Fields(l)
		c, parents := f[0], f[1:]
		if len(parents) > 1 {
			if cerr := s.cleanMerge(c, parents); cerr == nil {
				fmt.Printf("    | %s: clean Forge merge of main (P-57), excluded\n", c)
				continue
			} else {
				fmt.Printf("    | %s: merge kept in the list: %v\n", c, cerr)
			}
		}
		names, err := s.git("diff", "--name-only", parents[0], c)
		if err != nil {
			return err
		}
		for _, n := range mgfLines(names) {
			if !seen[n] {
				seen[n] = true
				st.walk = append(st.walk, n)
			}
		}
	}
	fmt.Printf("    | list: %s\n", strings.Join(st.list, ", "))
	return nil
}

func (st *mgfHeadState) runTest() error {
	if err := st.need(); err != nil {
		return err
	}
	r := st.tree.guarded("head "+st.s.head[:8], 16)
	st.run = &r
	return r.err
}

func (st *mgfHeadState) listOK() error {
	if err := st.need(); err != nil {
		return err
	}
	if st.list == nil && st.walk == nil {
		return fmt.Errorf("the diff was not listed")
	}
	want := []string{mgfFile}
	if !slices.Equal(st.list, want) {
		return fmt.Errorf("git diff --name-only %s HEAD lists %q, want only %s", st.s.base, st.list, mgfFile)
	}
	if !slices.Equal(st.walk, want) {
		return fmt.Errorf("the branch's own commits after %s change %q, want only %s", st.s.base, st.walk, mgfFile)
	}
	return nil
}

func (st *mgfHeadState) grepOK() error {
	if err := st.need(); err != nil {
		return err
	}
	fmt.Printf("    $ git grep -n -F '\"docs/harness/libs\"' HEAD -- %s\n", mgfFile)
	out, err := st.tree.git("grep", "-n", "-F", `"docs/harness/libs"`, "HEAD", "--", mgfFile)
	if err != nil {
		return err
	}
	ls := mgfLines(out)
	for _, l := range ls {
		fmt.Printf("    | %s\n", l)
	}
	if len(ls) != 1 {
		return fmt.Errorf("git grep printed %d lines, want the one slice line:\n%s", len(ls), out)
	}
	// HEAD:<path>:<line>:<text>
	parts := strings.SplitN(ls[0], ":", 4)
	if len(parts) != 4 || parts[1] != mgfFile || strings.TrimSpace(parts[3]) != mgfSlice {
		return fmt.Errorf("git grep printed %q, want %s's line %q", ls[0], mgfFile, mgfSlice)
	}
	line, _ := strconv.Atoi(parts[2])
	from, to, _, err := mgfFunc(filepath.Join(st.tree.dir, filepath.FromSlash(mgfFile)))
	if err != nil {
		return err
	}
	if line < from || line > to {
		return fmt.Errorf("the slice line %d is outside %s (lines %d to %d)", line, mgfTest, from, to)
	}
	return nil
}

// mgfFunc parses the test file and returns TestModulesGateNamesRM4's line range and
// whether its first statement is requireSelfGate(t).
func mgfFunc(path string) (from, to int, guarded bool, err error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return 0, 0, false, err
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != mgfTest || fn.Body == nil {
			continue
		}
		from, to = fset.Position(fn.Pos()).Line, fset.Position(fn.End()).Line
		if len(fn.Body.List) > 0 {
			if es, ok := fn.Body.List[0].(*ast.ExprStmt); ok {
				if call, ok := es.X.(*ast.CallExpr); ok && len(call.Args) == 1 {
					fun, ok1 := call.Fun.(*ast.Ident)
					arg, ok2 := call.Args[0].(*ast.Ident)
					guarded = ok1 && ok2 && fun.Name == "requireSelfGate" && arg.Name == "t"
				}
			}
		}
		return from, to, guarded, nil
	}
	return 0, 0, false, fmt.Errorf("%s declares no func %s", path, mgfTest)
}

func (st *mgfHeadState) guardOK() error {
	if err := st.need(); err != nil {
		return err
	}
	_, _, guarded, err := mgfFunc(filepath.Join(st.tree.dir, filepath.FromSlash(mgfFile)))
	if err != nil {
		return err
	}
	if !guarded {
		return fmt.Errorf("%s's first statement is not requireSelfGate(t)", mgfTest)
	}
	return nil
}

// mgfPassed checks a guarded run that must pass.
func mgfPassed(r *mgfRun, label string) error {
	if r == nil {
		return fmt.Errorf("the %s run did not happen", label)
	}
	switch {
	case r.err != nil:
		return fmt.Errorf("%v\n%s", r.err, r.context(label))
	case mgfSkipRe.MatchString(r.out):
		return fmt.Errorf("the %s run printed a --- SKIP line\n%s", label, r.context(label))
	case mgfAnyRe.MatchString(r.out):
		return fmt.Errorf("the %s run printed a --- FAIL line\n%s", label, r.context(label))
	case !mgfPassRe.MatchString(r.out):
		return fmt.Errorf("the %s run printed no \"--- PASS: %s\" line\n%s", label, mgfTest, r.context(label))
	case !mgfOkRe.MatchString(r.out):
		return fmt.Errorf("the %s run printed no \"ok  %s\" line\n%s", label, mgfPkg, r.context(label))
	case r.exit != 0:
		return fmt.Errorf("the %s run exited %d, want 0\n%s", label, r.exit, r.context(label))
	}
	return nil
}

func (st *mgfHeadState) runOK() error { return mgfPassed(st.run, "head") }

// ---- scenario 2: fabbbe88 unpatched and patched ----

type mgfStage42State struct {
	s         *mgfSuite
	unpatched *mgfTree
	patched   *mgfTree
	runU      *mgfRun
	runP      *mgfRun
}

func (st *mgfStage42State) close() {
	st.unpatched.remove()
	st.patched.remove()
	st.unpatched, st.patched = nil, nil
}

// mgfCloudRequires returns which of AWS, Google and Azure gomod requires directly.
func mgfCloudRequires(gomod string) []string {
	var got []string
	for _, name := range []string{"AWS", "Google", "Azure"} {
		for _, l := range strings.Split(gomod, "\n") {
			f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(l), "require "))
			if len(f) >= 2 && strings.HasPrefix(f[1], "v") && !strings.Contains(l, "// indirect") &&
				(f[0] == mgfCloud[name] || strings.HasPrefix(f[0], mgfCloud[name]+"/")) {
				got = append(got, name)
				break
			}
		}
	}
	return got
}

func (st *mgfStage42State) given() error {
	s := st.s
	if err := s.ready(); err != nil {
		return err
	}
	if _, err := s.git("cat-file", "-e", mgfStage42+"^{commit}"); err != nil {
		fmt.Printf("    $ git fetch origin %s\n", mgfStage42)
		if _, err := s.git("fetch", "-q", "origin", mgfStage42); err != nil {
			return fmt.Errorf("fail (preflight: network): %v", err)
		}
	}
	gomod, err := s.git("show", mgfStage42+":src/harness/go.mod")
	if err != nil {
		return err
	}
	if got := mgfCloudRequires(gomod); len(got) != 3 {
		return fmt.Errorf("%s's src/harness/go.mod requires the cloud modules of %q, want AWS, Google and Azure", mgfStage42[:8], got)
	}
	w, err := s.worktree(mgfStage42)
	if err != nil {
		return err
	}
	st.unpatched = w
	return nil
}

// runBoth runs the guarded command on the fresh worktree as it is and, at the same
// time, on a second fresh worktree of the same commit with this stage's diff of
// the test file applied; each run gets half of the lane's 16 cores.
func (st *mgfStage42State) runBoth() error {
	s := st.s
	if st.unpatched == nil {
		return fmt.Errorf("no worktree of %s: the Given step did not run", mgfStage42)
	}
	fmt.Printf("    $ git diff %s %s -- %s\n", s.base, s.head, mgfFile)
	patch, err := s.git("diff", s.base, s.head, "--", mgfFile)
	if err != nil {
		return err
	}
	if strings.TrimSpace(patch) == "" {
		return fmt.Errorf("the stage's diff of %s is empty", mgfFile)
	}
	w, err := s.worktree(mgfStage42)
	if err != nil {
		return err
	}
	st.patched = w
	fmt.Printf("    $ git -C %s apply\n", w.dir)
	if _, err := mgfOut(w.dir, []byte(patch), "git", "apply"); err != nil {
		return fmt.Errorf("git apply of the stage's diff on %s: %v", mgfStage42[:8], err)
	}
	changed, err := w.git("status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return err
	}
	if ls := mgfLines(changed); len(ls) != 1 || strings.TrimSpace(ls[0]) != "M "+mgfFile {
		return fmt.Errorf("after git apply the worktree changes %q, want only %s", ls, mgfFile)
	}
	var wg sync.WaitGroup
	var u, p mgfRun
	wg.Add(2)
	go func() { defer wg.Done(); u = st.unpatched.guarded("fabbbe88 unpatched", 8) }()
	go func() { defer wg.Done(); p = st.patched.guarded("fabbbe88 patched", 8) }()
	wg.Wait()
	st.runU, st.runP = &u, &p
	return errors.Join(u.err, p.err)
}

func (st *mgfStage42State) unpatchedOK() error {
	r := st.runU
	if r == nil {
		return fmt.Errorf("the unpatched run did not happen")
	}
	const label = "unpatched"
	switch {
	case r.err != nil:
		return fmt.Errorf("%v\n%s", r.err, r.context(label))
	case !mgfFailRe.MatchString(r.out):
		return fmt.Errorf("the unpatched run printed no \"--- FAIL: %s\" line\n%s", mgfTest, r.context(label))
	case !strings.Contains(r.out, "unchanged copy: modules gate ="):
		return fmt.Errorf("the unpatched run did not fail on its unchanged copy\n%s", r.context(label))
	case !mgfC3Re.MatchString(r.out):
		return fmt.Errorf("the unpatched run printed no \"docs/harness/libs/... does not exist (M5-C-3)\" line\n%s", r.context(label))
	case r.exit != 1:
		return fmt.Errorf("the unpatched run exited %d, want 1\n%s", r.exit, r.context(label))
	}
	fmt.Printf("    | %s\n", mgfC3Re.FindString(r.out))
	return nil
}

func (st *mgfStage42State) patchedOK() error { return mgfPassed(st.runP, "patched") }

// mgfSection returns the PR description's block under the heading title, up to the
// next heading of the same or a higher level.
func mgfSection(body, title string) (string, bool) {
	ls := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, l := range ls {
		t := strings.TrimSpace(l)
		lvl := len(t) - len(strings.TrimLeft(t, "#"))
		if lvl == 0 || strings.TrimSpace(t[lvl:]) != title {
			continue
		}
		end := len(ls)
		for j := i + 1; j < len(ls); j++ {
			u := strings.TrimSpace(ls[j])
			if k := len(u) - len(strings.TrimLeft(u, "#")); k > 0 && k <= lvl && strings.HasPrefix(u[k:], " ") {
				end = j
				break
			}
		}
		return strings.Join(ls[i+1:end], "\n"), true
	}
	return "", false
}

// mgfCells splits a markdown table row on its unescaped pipes.
func mgfCells(row string) []string {
	row = strings.ReplaceAll(strings.TrimSpace(row), `\|`, "\x00")
	var cs []string
	for _, c := range strings.Split(strings.Trim(row, "|"), "|") {
		cs = append(cs, strings.TrimSpace(strings.ReplaceAll(c, "\x00", "|")))
	}
	return cs
}

// mgfCheckBlock reads the Modules gate fixture (P-167) block: the head's hash, one
// table row per run with its commit, test line with time, package line and exit
// code, and the unpatched run's first (M5-C-3) line.
func mgfCheckBlock(body, head string) error {
	block, ok := mgfSection(body, mgfBlock)
	if !ok {
		return fmt.Errorf("the PR description has no %q block", mgfBlock)
	}
	var errs []error
	if m := regexp.MustCompile("(?m)^\\s*\\**Head:?\\**:?\\s*`([0-9a-f]{40})`").FindStringSubmatch(block); m == nil || m[1] != head {
		errs = append(errs, fmt.Errorf("the block names no head hash %s", head))
	}
	type want struct {
		name, test, pkg, exit string
		row                   string
		n                     int
	}
	runs := []*want{
		{name: "head", test: "PASS", pkg: "ok", exit: "0"},
		{name: "Stage 4.2, unpatched", test: "FAIL", pkg: "FAIL", exit: "1"},
		{name: "Stage 4.2, patched", test: "PASS", pkg: "ok", exit: "0"},
	}
	for _, l := range strings.Split(block, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "|") {
			continue
		}
		hashes := mgfHexRe.FindAllStringSubmatch(l, -1)
		var w *want
		for _, h := range hashes {
			switch {
			case h[1] == head:
				w = runs[0]
			case h[1] == mgfStage42 && strings.Contains(strings.ToLower(l), "unpatched"):
				w = runs[1]
			case h[1] == mgfStage42 && strings.Contains(strings.ToLower(l), "patch"):
				w = runs[2]
			}
			if w != nil {
				break
			}
		}
		if w != nil {
			w.n++
			w.row = l
		}
	}
	for _, w := range runs {
		if w.n != 1 {
			errs = append(errs, fmt.Errorf("the block has %d rows of the %s run, want 1", w.n, w.name))
			continue
		}
		cs := mgfCells(w.row)
		if !regexp.MustCompile(`--- ` + w.test + `: ` + mgfTest + ` \(\d+(\.\d+)?s\)`).MatchString(w.row) {
			errs = append(errs, fmt.Errorf("the %s row lacks \"--- %s: %s (<time>)\": %s", w.name, w.test, mgfTest, w.row))
		}
		if !regexp.MustCompile("`" + w.pkg + `\s+` + regexp.QuoteMeta(mgfPkg) + `\s+\d+(\.\d+)?s` + "`").MatchString(w.row) {
			errs = append(errs, fmt.Errorf("the %s row lacks its \"%s  %s <time>\" line: %s", w.name, w.pkg, mgfPkg, w.row))
		}
		if last := strings.Trim(cs[len(cs)-1], "` "); last != w.exit {
			errs = append(errs, fmt.Errorf("the %s row's exit code is %q, want %s", w.name, last, w.exit))
		}
	}
	c3 := false
	for _, l := range strings.Split(block, "\n") {
		if strings.Contains(l, "unchanged copy: modules gate =") && mgfC3Re.MatchString(l) {
			c3 = true
		}
	}
	if !c3 {
		errs = append(errs, fmt.Errorf("the block quotes no unpatched \"unchanged copy: modules gate = ... does not exist (M5-C-3)\" line"))
	}
	return errors.Join(errs...)
}

func (st *mgfStage42State) blockOK() error {
	if err := st.s.ready(); err != nil {
		return err
	}
	body, err := st.s.prBody()
	if err != nil {
		return err
	}
	return mgfCheckBlock(body, st.s.head)
}

// ---- the step trace Forge reads ----

type mgfTrace struct {
	kw      map[string][]string // the feature's step keywords per scenario
	name    string
	want    []string
	ids     map[string]int
	printed []string
	done    []bool
	start   time.Time
	failed  bool
}

func mgfKeywords(feature string) (map[string][]string, error) {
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

func mgfSeconds(d float64) string { return strconv.FormatFloat(d, 'f', 3, 64) + "s" }

func (tr *mgfTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		kw := tr.kw
		*tr = mgfTrace{kw: kw, name: sc.Name, ids: map[string]int{}}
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
		d := mgfSeconds(time.Since(tr.start).Seconds())
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n] != s.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", s.Text, d)
		case err != nil:
			tr.failed = true
			ls := strings.Split(strings.TrimRight(strings.ReplaceAll(err.Error(), "\r\n", "\n"), "\n"), "\n")
			for _, l := range ls[1:] {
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

var mgfKW map[string][]string

func InitializeScenario_cloud_platform_model_credentials_modules_gate_fixture_vendor_records_on_main(ctx *godog.ScenarioContext) {
	head := &mgfHeadState{s: mgf}
	s42 := &mgfStage42State{s: mgf}
	(&mgfTrace{kw: mgfKW}).register(ctx)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		head.close()
		s42.close()
		return c, err
	})
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("a fresh clean checkout of the PR head", head.given)
	step("the stage's diff from its merge base with origin/main is listed with Forge's clean merges of main excluded", head.listDiff)
	step("the guarded modules gate fixture test runs in the checkout", head.runTest)
	step("the list is only "+mgfFile, head.listOK)
	step(`git grep for "docs/harness/libs" in the head's modules_gate_test.go prints the slice line`, head.grepOK)
	step("the test's first statement is still requireSelfGate(t)", head.guardOK)
	step(`the head run prints "--- PASS: `+mgfTest+`", no "--- SKIP" line, and exits 0`, head.runOK)

	step("a fresh worktree of "+mgfStage42+", whose src/harness/go.mod requires the AWS, Google and Azure modules", s42.given)
	step("the guarded command runs unpatched and again after this stage's diff of "+mgfFile+" is applied", s42.runBoth)
	step(`the unpatched run prints "--- FAIL: `+mgfTest+`" with "unchanged copy: modules gate =" and a "docs/harness/libs/... does not exist (M5-C-3)" line and exits 1`, s42.unpatchedOK)
	step(`the patched run prints "--- PASS: `+mgfTest+`", no "--- SKIP" line, and exits 0`, s42.patchedOK)
	step("the PR's Modules gate fixture (P-167) block names the three runs as the step says", s42.blockOK)
}

// A block naming the three runs as the step says is read as complete; one with a
// run's row missing, a wrong exit code, another head or no (M5-C-3) line is not.
func TestModulesGateFixtureBlockNamesTheThreeRuns(t *testing.T) {
	head := strings.Repeat("a", 40)
	row := func(name, commit, test, pkg, exit string) string {
		return "| " + name + " | `" + commit + "` | `--- " + test + ": " + mgfTest + " (42.31s)` | `" + pkg + "  \t" + mgfPkg + "\t42.814s` | " + exit + " |\n"
	}
	c3 := "modules_gate_test.go:144: unchanged copy: modules gate = src/harness/go.mod:11: require x: x is a Azure cloud module and docs/harness/libs/azure-sdk-for-go-azidentity.md does not exist (M5-C-3)\n"
	build := func(headLine, r1, r2, r3, quote string) string {
		return "intro\n\n## " + mgfBlock + "\n" + headLine + "\n\n| run | commit | test line | package line | exit |\n|---|---|---|---|---|\n" +
			r1 + r2 + r3 + "\n```\n" + quote + "```\n\n## Next\n"
	}
	hl := "Head: `" + head + "`"
	r1 := row("head", head, "PASS", "ok", "0")
	r2 := row("Stage 4.2, unpatched", mgfStage42, "FAIL", "FAIL", "1")
	r3 := row("Stage 4.2, patched with this stage's diff", mgfStage42+"` + `git apply \\| x", "PASS", "ok", "0")
	if err := mgfCheckBlock(build(hl, r1, r2, r3, c3), head); err != nil {
		t.Fatalf("a complete block: %v", err)
	}
	bad := map[string]string{
		"no block":             "## Something else\n" + r1 + r2 + r3 + c3,
		"other head":           build("Head: `"+strings.Repeat("b", 40)+"`", r1, r2, r3, c3),
		"patched row missing":  build(hl, r1, r2, "", c3),
		"unpatched exit 0":     build(hl, r1, row("Stage 4.2, unpatched", mgfStage42, "FAIL", "FAIL", "0"), r3, c3),
		"head run failed":      build(hl, row("head", head, "FAIL", "FAIL", "1"), r2, r3, c3),
		"no (M5-C-3) line":     build(hl, r1, r2, r3, "unchanged copy: modules gate = boom\n"),
		"rows after the block": "## " + mgfBlock + "\n" + hl + "\n## Next\n" + r1 + r2 + r3 + c3,
	}
	for name, body := range bad {
		if err := mgfCheckBlock(body, head); err == nil {
			t.Errorf("%s: the block was read as naming the three runs", name)
		}
	}
}

// Only direct requires count: a go.mod whose Google module is indirect lacks it.
func TestModulesGateFixtureCloudRequiresAreDirect(t *testing.T) {
	gomod := "module m\n\nrequire (\n\tgithub.com/Azure/azure-sdk-for-go/sdk/azidentity v1.15.0\n\tgithub.com/aws/aws-sdk-go-v2/config v1.33.27\n\tgolang.org/x/oauth2 v0.38.0 // indirect\n)\n"
	if got := mgfCloudRequires(gomod); !slices.Equal(got, []string{"AWS", "Azure"}) {
		t.Fatalf("mgfCloudRequires = %q, want [AWS Azure]", got)
	}
	if got := mgfCloudRequires(strings.Replace(gomod, " // indirect", "", 1)); len(got) != 3 {
		t.Fatalf("mgfCloudRequires = %q, want all three", got)
	}
}

func TestE2E_cloud_platform_model_credentials_modules_gate_fixture_vendor_records_on_main(t *testing.T) {
	var err error
	if mgfKW, err = mgfKeywords(mgfFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "cloud_platform_model_credentials_modules_gate_fixture_vendor_records_on_main",
		ScenarioInitializer: InitializeScenario_cloud_platform_model_credentials_modules_gate_fixture_vendor_records_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{mgfFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the modules gate fixture scenarios failed")
	}
}

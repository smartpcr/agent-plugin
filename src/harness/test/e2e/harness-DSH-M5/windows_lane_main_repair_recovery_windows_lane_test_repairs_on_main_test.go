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
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/cucumber/godog"
)

// Stage 18.1 (P-164 (2)): the e2e suite of the Windows lane test repairs on main.
// Scenarios 1 and 3 run the stage's tests in a fresh git worktree of its PR
// head; scenario 2 reads the PR description as P-87 (3) reconstructs it,
// rebuilds every published output as P-163 (4f) says and re-runs the O commands.

const (
	wlrFeature   = "windows_lane_main_repair_recovery_windows_lane_test_repairs_on_main.feature"
	wlrSlug      = "smartpcr/agent-plugin"
	wlrBranch    = "ws/harness-DSH-M5/phase-windows-lane-main-repair-recovery-stage-windows-lane-test-repairs-on-main"
	wlrModule    = "github.com/smartpcr/agent-plugin/src/harness"
	wlrMerger    = "forge-merger@local"
	wlrMaxBase   = 63
	wlrTest      = "TestLaunchHomeKeepsTheSocketShortUnderALongTemp"
	wlrRegressCm = "GOWORK=off go -C src/harness test -count=1 -v -run '^TestLaunchHomeKeepsTheSocketShortUnderALongTemp$' ./test/bench/web"
	wlrSkip      = "-skip '^(TestBudget|TestStageFailureBeforeReadyReprobesOnce$|TestRepositoryPassesEveryGate$)'"
	wlrForgeCmd  = "GOWORK=off go -C src/harness test -count=1 -timeout 30m -p=8 " + wlrSkip + " ./test/bench/web ./internal/ui/transcript ./internal/testkit/web ./internal/ui/preview"
	wlrForgeV    = "GOWORK=off go -C src/harness test -count=1 -v " + wlrSkip + " -run '^TestLaunchHomeKeepsTheSocketShortUnderALongTemp$' ./test/bench/web"
	wlrODiffCmd  = "git diff --name-only --relative=src/harness --no-renames %s %s -- src/harness"
	wlrOListCmd  = "GOWORK=off go -C src/harness list -tags= ./..."
	wlrTranscr   = wlrModule + "/internal/ui/transcript"
	wlrKitWeb    = wlrModule + "/internal/testkit/web"
	wlrOrigin    = "http://127.0.0.1:0"
	wlrMain      = "refs/remotes/origin/main"
	wlrTraceMax  = 40
)

var (
	wlrSHA     = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	wlrOutHead = regexp.MustCompile(`^\*\*Changed coverage output \(P-164\): ([0-9a-f]{7}) (windows|linux) (.+?)(?:, part (\d+) of (\d+))?\*\*$`)
	wlrCCHead  = regexp.MustCompile(`^(?:## |\*\*)Changed coverage \(P-141\)(?:, part (\d+) of (\d+))?\.?(?:\*\*)?$`)
	wlrBold    = regexp.MustCompile(`^\*\*[^*]+\*\*$`)
	wlrFence   = regexp.MustCompile("^(`{3,})[^`]*$")
	wlrCCLine  = regexp.MustCompile(`^changed-coverage: (\S+) (>= )?(\d+(?:\.\d+)?)% floor (\d+) (complete|partial \(.+\))$`)
	wlrDebt    = regexp.MustCompile(`^\s*"([^"@]+)(@\w+)?":\s*(\d+),`)
	wlrEnvWord = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*=`)
	wlrRunKind = regexp.MustCompile(`^run launch (\d+)$`)
)

// ---- the suite: PR head, worktrees, commands ----

type wlrSuite struct {
	t     *testing.T
	root  string
	pr    int
	head  string
	err   error
	ready bool
	wts   map[string]string
	desc  string
	dErr  error
	dDone bool
}

var wlr *wlrSuite

type wlrResult struct {
	line string
	out  string
	code int
}

func wlrLF(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

func wlrLines(s string) []string {
	s = strings.TrimSuffix(wlrLF(s), "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func wlrCmd(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	if err := cmd.Run(); err != nil {
		return wlrLF(o.String()), fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(e.String()))
	}
	return wlrLF(o.String()), nil
}

func (s *wlrSuite) git(args ...string) (string, error) { return wlrCmd(s.root, "git", args...) }

// resolve finds the stage's PR and its head: gh by the branch, or without gh
// the branch's local ref. The head must be a commit of this clone.
func (s *wlrSuite) resolve() error {
	if s.ready {
		return s.err
	}
	s.ready = true
	s.err = func() error {
		out, ghErr := wlrCmd(s.root, "gh", "pr", "list", "--repo", wlrSlug, "--state", "all", "--head", wlrBranch, "--json", "number,headRefOid")
		if ghErr == nil {
			var prs []struct {
				Number     int    `json:"number"`
				HeadRefOid string `json:"headRefOid"`
			}
			if err := json.Unmarshal([]byte(out), &prs); err != nil {
				return fmt.Errorf("gh pr list: %v", err)
			}
			if len(prs) != 1 {
				return fmt.Errorf("gh pr list --head %s lists %d PRs, want one", wlrBranch, len(prs))
			}
			s.pr, s.head = prs[0].Number, prs[0].HeadRefOid
			if _, err := s.git("cat-file", "-e", s.head+"^{commit}"); err != nil {
				fmt.Printf("    $ git fetch origin refs/pull/%d/head\n", s.pr)
				if _, err := s.git("fetch", "origin", fmt.Sprintf("refs/pull/%d/head", s.pr)); err != nil {
					return err
				}
			}
			fmt.Printf("    | PR #%d, head %s (gh pr list --head %s)\n", s.pr, s.head, wlrBranch)
			return nil
		}
		for _, ref := range []string{"refs/remotes/origin/" + wlrBranch, "refs/heads/" + wlrBranch} {
			if h, err := s.git("rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
				s.head = strings.TrimSpace(h)
				fmt.Printf("    | head %s from %s (gh unavailable: %v)\n", s.head, ref, ghErr)
				return nil
			}
		}
		return fmt.Errorf("fail (preflight: gh): %v; and no local ref of %s", ghErr, wlrBranch)
	}()
	return s.err
}

// worktree checks out sha in a fresh, clean, detached worktree, removed when the suite ends.
func (s *wlrSuite) worktree(sha string) (string, error) {
	base, err := os.MkdirTemp("", "wlr-")
	if err != nil {
		return "", err
	}
	d := filepath.Join(base, "wt")
	fmt.Printf("    $ git worktree add --detach %s %s\n", d, sha)
	if _, err := s.git("worktree", "add", "--detach", d, sha); err != nil {
		_ = os.RemoveAll(base)
		return "", err
	}
	s.t.Cleanup(func() {
		_, _ = s.git("worktree", "remove", "--force", d)
		_ = os.RemoveAll(base)
		_, _ = s.git("worktree", "prune")
	})
	if h, err := wlrCmd(d, "git", "rev-parse", "HEAD"); err != nil || strings.TrimSpace(h) != sha {
		return "", fmt.Errorf("worktree %s is at %q (%v), not %s", d, strings.TrimSpace(h), err, sha)
	}
	if st, err := wlrCmd(d, "git", "status", "--porcelain", "--untracked-files=all"); err != nil || st != "" {
		return "", fmt.Errorf("worktree %s is not clean (%v):\n%s", d, err, st)
	}
	return d, nil
}

// cachedWorktree is one worktree per commit, for read-only commands.
func (s *wlrSuite) cachedWorktree(sha string) (string, error) {
	if d, ok := s.wts[sha]; ok {
		return d, nil
	}
	d, err := s.worktree(sha)
	if err == nil {
		s.wts[sha] = d
	}
	return d, err
}

// wlrSplit splits a quoted command line as a POSIX shell would for these
// commands: single quotes group, and leading NAME=value words are environment.
func wlrSplit(line string) (env, argv []string, err error) {
	var words []string
	var cur strings.Builder
	in, have := false, false
	for _, r := range line {
		switch {
		case r == '\'':
			in, have = !in, true
		case r == ' ' && !in:
			if have {
				words, have = append(words, cur.String()), false
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
			have = true
		}
	}
	if in {
		return nil, nil, fmt.Errorf("unclosed quote in %q", line)
	}
	if have {
		words = append(words, cur.String())
	}
	for len(words) > 0 && wlrEnvWord.MatchString(words[0]) {
		env, words = append(env, words[0]), words[1:]
	}
	if len(words) == 0 {
		return nil, nil, fmt.Errorf("no command in %q", line)
	}
	return env, words, nil
}

// wlrRun runs a quoted command line in dir with extra environment, stdout and
// stderr together, and returns its exit code.
func wlrRun(dir, line string, extra ...string) (wlrResult, error) {
	env, argv, err := wlrSplit(line)
	if err != nil {
		return wlrResult{}, err
	}
	fmt.Printf("    $ %s\n", line)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), env...), extra...)
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err = cmd.Run()
	r := wlrResult{line: line, out: wlrLF(b.String())}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		r.code = ee.ExitCode()
	case err != nil:
		return r, err
	}
	fmt.Printf("    | exit %d, %d lines\n", r.code, len(wlrLines(r.out)))
	return r, nil
}

func wlrTail(out string) string {
	ls := wlrLines(out)
	if len(ls) > wlrTraceMax {
		ls = ls[len(ls)-wlrTraceMax:]
	}
	return strings.Join(ls, "\n")
}

// wlrGoTestOK: exit 0, every want line present, no "--- FAIL" line.
func wlrGoTestOK(r wlrResult, want ...string) error {
	if r.code != 0 {
		return fmt.Errorf("%s exits %d:\n%s", r.line, r.code, wlrTail(r.out))
	}
	for _, l := range wlrLines(r.out) {
		if strings.Contains(l, "--- FAIL") {
			return fmt.Errorf("%s prints %q", r.line, l)
		}
	}
	for _, w := range want {
		if !regexp.MustCompile(w).MatchString(r.out) {
			return fmt.Errorf("%s prints no line matching %s:\n%s", r.line, w, wlrTail(r.out))
		}
	}
	return nil
}

func wlrPassLines() []string {
	q := regexp.QuoteMeta
	w := []string{`(?m)^--- PASS: ` + wlrTest + ` \(`}
	for _, c := range []string{"63-byte_base", "64-byte_base", "runner_temp"} {
		w = append(w, `(?m)^\s+--- PASS: `+wlrTest+`/`+q(c)+` \(`)
	}
	return append(w, `(?m)^ok\s+`+q(wlrModule+"/test/bench/web")+`\s`)
}

// ---- scenarios 1 and 3: the tests on the PR head ----

type wlrRuns struct {
	s        *wlrSuite
	wt       string
	first    wlrResult
	second   wlrResult
	longBase string
	diff     string
}

func (r *wlrRuns) given() error {
	if err := r.s.resolve(); err != nil {
		return err
	}
	wt, err := r.s.worktree(r.s.head)
	r.wt = wt
	return err
}

func (r *wlrRuns) runFirst(line string) func() error {
	return func() (err error) { r.first, err = wlrRun(r.wt, line); return err }
}

func (r *wlrRuns) runSecond(line string) func() error {
	return func() (err error) { r.second, err = wlrRun(r.wt, line); return err }
}

func (r *wlrRuns) runLong() error {
	base, err := os.MkdirTemp("", "wlr-long-")
	if err != nil {
		return err
	}
	r.s.t.Cleanup(func() { _ = os.RemoveAll(base) })
	long := base
	if n := wlrMaxBase + 17 - len(base) - 1; n > 0 {
		long = filepath.Join(base, strings.Repeat("t", n))
	}
	if err := os.MkdirAll(long, 0o700); err != nil {
		return err
	}
	if len(long) <= wlrMaxBase {
		return fmt.Errorf("the long temp directory %s is %d bytes, not over %d", long, len(long), wlrMaxBase)
	}
	r.longBase = long
	fmt.Printf("    | TMP=TEMP=TMPDIR=%s (%d bytes)\n", long, len(long))
	r.second, err = wlrRun(r.wt, wlrRegressCm, "TMP="+long, "TEMP="+long, "TMPDIR="+long)
	return err
}

func (r *wlrRuns) readDiff() (err error) {
	fmt.Println("    $ git diff origin/main...HEAD -- src/harness/test/bench/web")
	r.diff, err = wlrCmd(r.wt, "git", "diff", "origin/main...HEAD", "--", "src/harness/test/bench/web")
	if err == nil && strings.TrimSpace(r.diff) == "" {
		err = fmt.Errorf("the PR head changes nothing under src/harness/test/bench/web")
	}
	return err
}

func (r *wlrRuns) passOK() error { return wlrGoTestOK(r.first, wlrPassLines()...) }

// wlrSocketLayout reads PathsFor from the worktree's own launch.go and returns
// the socket's file name for wlrOrigin, so the bound is the PR head's, not this
// binary's: it must name "web-" + 12 hex digits of sha256(origin) + ".sock".
func wlrSocketLayout(wt string) (string, error) {
	file := filepath.Join(wt, "src", "harness", "internal", "host", "launch", "launch.go")
	src, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		return "", err
	}
	var body string
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "PathsFor" && fn.Body != nil {
			body = string(src[fset.Position(fn.Body.Pos()).Offset:fset.Position(fn.Body.End()).Offset])
		}
	}
	if body == "" {
		return "", fmt.Errorf("%s declares no func PathsFor", file)
	}
	for _, w := range []string{
		`(\w+)\s*:=\s*sha256\.Sum256\(\[\]byte\(origin\)\)`,
		`filepath\.Join\(runDir,\s*"web-"\s*\+\s*hex\.EncodeToString\(\w+\[:6\]\)\)`,
		`Socket:\s*\w+\s*\+\s*"\.sock"`,
	} {
		if !regexp.MustCompile(w).MatchString(body) {
			return "", fmt.Errorf("PathsFor in %s does not match %s:\n%s", file, w, body)
		}
	}
	sum := sha256.Sum256([]byte(wlrOrigin))
	return "web-" + hex.EncodeToString(sum[:6]) + ".sock", nil
}

func (r *wlrRuns) boundOK() error {
	q := regexp.QuoteMeta
	var want []string
	for _, c := range []string{"63-byte_base", "64-byte_base"} {
		want = append(want, `(?m)^\s+--- PASS: `+wlrTest+`/`+q(c)+` \(`)
	}
	if err := wlrGoTestOK(r.first, want...); err != nil {
		return err
	}
	name, err := wlrSocketLayout(r.wt)
	if err != nil {
		return err
	}
	fmt.Printf("    | the PR head's PathsFor names the socket %s\n", name)
	worst := func(base string) int {
		return len(filepath.Join(base, "dl4294967295", "home", "run", name))
	}
	if n := worst(strings.Repeat("x", 63)); n != 107 {
		return fmt.Errorf("a 63-byte base gives a worst-case socket of %d bytes, want 107", n)
	}
	if n := worst(strings.Repeat("x", 64)); n != 108 {
		return fmt.Errorf("a 64-byte base gives a worst-case socket of %d bytes, want 108 (past the limit)", n)
	}
	tmp := os.TempDir()
	if len(tmp) > wlrMaxBase {
		fmt.Printf("    | the runner's temp %s is %d bytes: its case takes the refusal\n", tmp, len(tmp))
		return nil
	}
	if n := worst(tmp); n > 107 {
		return fmt.Errorf("the runner's temp %s gives a worst-case socket of %d bytes", tmp, n)
	} else {
		fmt.Printf("    | the runner's temp %s (%d bytes) gives a worst-case socket of %d bytes\n", tmp, len(tmp), n)
	}
	return nil
}

func (r *wlrRuns) longOK() error {
	if err := wlrGoTestOK(r.second, wlrPassLines()...); err != nil {
		return fmt.Errorf("under TMP %s (%d bytes): %w", r.longBase, len(r.longBase), err)
	}
	src, err := os.ReadFile(filepath.Join(r.wt, "src", "harness", "test", "bench", "web", "launchhome_test.go"))
	if err != nil {
		return err
	}
	fs, err := wlrFuncs(string(src))
	if err != nil {
		return err
	}
	body := fs["TestLaunchHomeKeepsTheSocketShortUnderALongTemp"]
	for _, w := range []string{"const maxLaunchBase = 63", "base := os.TempDir()", "if len(base) > maxLaunchBase {", `"63"`} {
		if !strings.Contains(string(src), w) {
			return fmt.Errorf("launchhome_test.go holds no %q: the runner temp case does not take the refusal for a base over 63", w)
		}
	}
	if !strings.Contains(body, "fmt.Sprint(len(base))") {
		return fmt.Errorf("the runner temp case does not check that the refusal names the base's length")
	}
	return nil
}

// wlrFuncs maps each function of a Go file to its source, doc comment included.
func wlrFuncs(src string) (map[string]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, d := range f.Decls {
		var from token.Pos
		switch d := d.(type) {
		case *ast.FuncDecl:
			from = d.Pos()
			if d.Doc != nil {
				from = d.Doc.Pos()
			}
			m[d.Name.Name] = src[fset.Position(from).Offset:fset.Position(d.End()).Offset]
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				for _, sp := range d.Specs {
					m["import "+sp.(*ast.ImportSpec).Path.Value] = ""
				}
				continue
			}
			from = d.Pos()
			if d.Doc != nil {
				from = d.Doc.Pos()
			}
			var names []string
			for _, sp := range d.Specs {
				switch sp := sp.(type) {
				case *ast.ValueSpec:
					for _, n := range sp.Names {
						names = append(names, n.Name)
					}
				case *ast.TypeSpec:
					names = append(names, sp.Name.Name)
				}
			}
			m["decl "+strings.Join(names, ",")] = src[fset.Position(from).Offset:fset.Position(d.End()).Offset]
		}
	}
	return m, nil
}

func (r *wlrRuns) file(rel string) (string, error) {
	b, err := os.ReadFile(filepath.Join(r.wt, filepath.FromSlash(rel)))
	return wlrLF(string(b)), err
}

func (r *wlrRuns) launchOK() error {
	src, err := r.file("src/harness/test/bench/web/startup_test.go")
	if err != nil {
		return err
	}
	fs, err := wlrFuncs(src)
	if err != nil {
		return err
	}
	l := fs["launch"]
	call := "shortLaunchHome(os.TempDir())"
	if strings.Count(src, call) != 1 || strings.Count(l, call) != 1 {
		return fmt.Errorf("startup_test.go holds %q %d times, launch %d times; want once, in launch", call, strings.Count(src, call), strings.Count(l, call))
	}
	if strings.Contains(src, "temphome.") || strings.Count(l, "root :=")+strings.Count(l, "root, err :=")+strings.Count(l, "root =") != 1 {
		return fmt.Errorf("launch takes its home from somewhere besides %s:\n%s", call, l)
	}
	at := func(s string) int { return strings.Index(l, s) }
	home, fatal, clock, spawn := at("root, err := "+call), at(`t.Fatalf("launch home: %v", err)`), at("start := time.Now()"), at("launcher.Spawn(")
	if home < 0 || fatal < 0 || clock < 0 || spawn < 0 || !(home < fatal && fatal < clock && clock < spawn) {
		return fmt.Errorf("launch does not take the home, fail on the helper's error, start its clock and spawn dsh in that order (%d, %d, %d, %d):\n%s", home, fatal, clock, spawn, l)
	}
	for _, w := range []string{"-\troot := temphome.New(t).Root()", "+\troot, err := " + call} {
		if !strings.Contains(r.diff, "\n"+w+"\n") {
			return fmt.Errorf("the diff holds no line %q", w)
		}
	}
	return nil
}

func (r *wlrRuns) helperOK() error {
	src, err := r.file("src/harness/test/bench/web/launchhome_test.go")
	if err != nil {
		return err
	}
	fs, err := wlrFuncs(src)
	if err != nil {
		return err
	}
	h, c := fs["shortLaunchHome"], fs["checkLaunchBase"]
	check, mk, ensure := strings.Index(h, "checkLaunchBase(base)"), strings.Index(h, "os.MkdirTemp(base, \"dl\")"), strings.Index(h, "home.Ensure(home.New(root))")
	if check < 0 || mk < 0 || ensure < 0 || !(check < mk && mk < ensure) {
		return fmt.Errorf("shortLaunchHome does not check the base, make its directory and ensure the home in that order:\n%s", h)
	}
	if !strings.Contains(h, "os.RemoveAll(dir)") || !strings.Contains(c, "len(base) > maxLaunchBase") || !strings.Contains(c, "len(base), maxLaunchBase)") {
		return fmt.Errorf("the helper's check or clean-up is not as P-164 (2) (a) says:\n%s\n%s", c, h)
	}
	if !strings.Contains(src, "const maxLaunchBase = 63\n") {
		return fmt.Errorf("launchhome_test.go does not bound the base at 63 bytes")
	}
	return nil
}

func (r *wlrRuns) othersOK() error {
	base, err := wlrCmd(r.wt, "git", "merge-base", "origin/main", "HEAD")
	if err != nil {
		return err
	}
	base = strings.TrimSpace(base)
	old, err := wlrCmd(r.wt, "git", "show", base+":src/harness/test/bench/web/startup_test.go")
	if err != nil {
		return err
	}
	cur, err := r.file("src/harness/test/bench/web/startup_test.go")
	if err != nil {
		return err
	}
	of, err := wlrFuncs(old)
	if err != nil {
		return err
	}
	nf, err := wlrFuncs(cur)
	if err != nil {
		return err
	}
	if of["TestBudgetLaunchToURL"] == "" || of["TestBudgetLaunchToURL"] != nf["TestBudgetLaunchToURL"] {
		return fmt.Errorf("TestBudgetLaunchToURL changes:\n--- base\n%s\n--- head\n%s", of["TestBudgetLaunchToURL"], nf["TestBudgetLaunchToURL"])
	}
	for k := range nf {
		if _, ok := of[k]; !ok {
			return fmt.Errorf("startup_test.go adds %s", k)
		}
	}
	for k, v := range of {
		gone := k == `import "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"`
		if w, ok := nf[k]; ok == gone || (k != "launch" && w != v) {
			return fmt.Errorf("startup_test.go changes %s beyond launch's home", k)
		}
	}
	ns, err := wlrCmd(r.wt, "git", "diff", "--name-status", "--no-renames", base, "HEAD", "--", "src/harness/test/bench/web", "src/harness/internal/testkit/bench")
	if err != nil {
		return err
	}
	if got := strings.Join(wlrLines(ns), "|"); got != "A\tsrc/harness/test/bench/web/launchhome_test.go|M\tsrc/harness/test/bench/web/startup_test.go" {
		return fmt.Errorf("the diff under test/bench/web and testkit/bench is %q, want only the new launchhome_test.go and startup_test.go", got)
	}
	for _, l := range wlrLines(r.diff) {
		if (strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-")) && strings.Contains(l, "bench.") {
			return fmt.Errorf("the diff changes a bench line: %q", l)
		}
	}
	return nil
}

func (r *wlrRuns) fourOK() error {
	var w []string
	for _, p := range []string{"test/bench/web", "internal/ui/transcript", "internal/testkit/web", "internal/ui/preview"} {
		w = append(w, `(?m)^ok\s+`+regexp.QuoteMeta(wlrModule+"/"+p)+`\s`)
	}
	return wlrGoTestOK(r.first, w...)
}

func (r *wlrRuns) secondOK() error {
	if err := wlrGoTestOK(r.second, `(?m)^--- PASS: `+wlrTest+` \(`); err != nil {
		return err
	}
	if regexp.MustCompile(`(?m)^=== RUN\s+TestBudget`).MatchString(r.second.out) {
		return fmt.Errorf("a TestBudget test ran under Forge's skip")
	}
	return nil
}

// ---- scenario 2: the PR description ----

type wlrPart struct {
	k, n   int
	header []string
	lines  []string
}

type wlrOut struct {
	name, sha7, goos, kind string
	head, hostGOOS, sum    string
	exit, count            int
	text                   string
}

// description is the PR description as P-87 (3) reads it: the body, each
// "Evidence comment <id>: <heading>" line replaced by that comment's body.
func (s *wlrSuite) description() (string, error) {
	if s.dDone {
		return s.desc, s.dErr
	}
	s.dDone = true
	s.dErr = func() error {
		if err := s.resolve(); err != nil {
			return err
		}
		if s.pr == 0 {
			return fmt.Errorf("fail (preflight: gh): the PR description needs gh")
		}
		fmt.Printf("    $ gh pr view %d --repo %s --json body -q .body\n", s.pr, wlrSlug)
		body, err := wlrCmd(s.root, "gh", "pr", "view", strconv.Itoa(s.pr), "--repo", wlrSlug, "--json", "body", "-q", ".body")
		if err != nil {
			return fmt.Errorf("fail (preflight: gh): %v", err)
		}
		ptr := regexp.MustCompile(`^Evidence comment (\d+): (.+)$`)
		var out []string
		n := 0
		for _, l := range strings.Split(body, "\n") {
			m := ptr.FindStringSubmatch(strings.TrimSpace(l))
			if m == nil {
				out = append(out, l)
				continue
			}
			raw, err := wlrCmd(s.root, "gh", "api", "repos/"+wlrSlug+"/issues/comments/"+m[1])
			if err != nil {
				return fmt.Errorf("evidence comment %s: %v", m[1], err)
			}
			var c struct {
				IssueURL string `json:"issue_url"`
				Body     string `json:"body"`
			}
			if err := json.Unmarshal([]byte(raw), &c); err != nil {
				return fmt.Errorf("evidence comment %s: %v", m[1], err)
			}
			if !strings.HasSuffix(c.IssueURL, fmt.Sprintf("/issues/%d", s.pr)) {
				return fmt.Errorf("evidence comment %s belongs to %s, not PR #%d", m[1], c.IssueURL, s.pr)
			}
			cb := wlrLF(c.Body)
			if strings.SplitN(cb, "\n", 2)[0] != m[2] {
				return fmt.Errorf("evidence comment %s does not begin with its pointer's heading %q", m[1], m[2])
			}
			out = append(out, strings.TrimRight(cb, "\n"))
			n++
		}
		s.desc = strings.Join(out, "\n")
		fmt.Printf("    | %d evidence comments in place of their pointer lines\n", n)
		return nil
	}()
	return s.desc, s.dErr
}

// wlrOutputs finds every output block and part in desc and rebuilds each output
// as P-163 (4f) *Rebuild check* says: the lines between the fences of parts 1
// to n, each with one LF, whose sha256sum and character count equal part 1's.
func wlrOutputs(desc string) (map[string]*wlrOut, error) {
	parts := map[string]map[int]wlrPart{}
	ls := strings.Split(desc, "\n")
	for i := 0; i < len(ls); i++ {
		m := wlrOutHead.FindStringSubmatch(ls[i])
		if m == nil {
			continue
		}
		name := m[1] + " " + m[2] + " " + m[3]
		p := wlrPart{k: 1, n: 1}
		if m[4] != "" {
			p.k, _ = strconv.Atoi(m[4])
			p.n, _ = strconv.Atoi(m[5])
		}
		j := i + 1
		for ; j < len(ls) && !wlrFence.MatchString(strings.TrimSpace(ls[j])); j++ {
			if wlrOutHead.MatchString(ls[j]) {
				return nil, fmt.Errorf("%s, part %d has no fenced output", name, p.k)
			}
			p.header = append(p.header, ls[j])
		}
		if j == len(ls) {
			return nil, fmt.Errorf("%s, part %d has no fenced output", name, p.k)
		}
		fence := wlrFence.FindStringSubmatch(strings.TrimSpace(ls[j]))[1]
		for j++; j < len(ls) && strings.TrimSpace(ls[j]) != fence; j++ {
			p.lines = append(p.lines, ls[j])
		}
		if j == len(ls) {
			return nil, fmt.Errorf("%s, part %d: its fence is never closed", name, p.k)
		}
		if parts[name] == nil {
			parts[name] = map[int]wlrPart{}
		}
		if _, dup := parts[name][p.k]; dup {
			return nil, fmt.Errorf("%s: part %d is published twice", name, p.k)
		}
		parts[name][p.k] = p
		i = j
	}
	outs := map[string]*wlrOut{}
	field := func(h []string, re string) string {
		r := regexp.MustCompile(re)
		for _, l := range h {
			if m := r.FindStringSubmatch(l); m != nil {
				return m[1]
			}
		}
		return ""
	}
	for name, ps := range parts {
		p1, ok := ps[1]
		if !ok {
			return nil, fmt.Errorf("%s: part 1 is not published", name)
		}
		var b strings.Builder
		for k := 1; k <= p1.n; k++ {
			p, ok := ps[k]
			if !ok {
				return nil, fmt.Errorf("%s: part %d of %d is not published", name, k, p1.n)
			}
			if p.n != p1.n {
				return nil, fmt.Errorf("%s: part %d says of %d, part 1 of %d", name, k, p.n, p1.n)
			}
			for _, l := range p.lines {
				b.WriteString(l + "\n")
			}
		}
		if len(ps) != p1.n {
			return nil, fmt.Errorf("%s: %d parts published, part 1 says %d", name, len(ps), p1.n)
		}
		f := strings.SplitN(name, " ", 3)
		o := &wlrOut{name: name, sha7: f[0], goos: f[1], kind: f[2], text: b.String()}
		o.head = field(p1.header, "^- head: `([0-9a-f]{40})`")
		o.hostGOOS = field(p1.header, "^- `go env GOOS GOARCH`: `(\\w+) \\w+`")
		o.sum = field(p1.header, "^- sha256sum: `([0-9a-f]{64})`")
		exit, cnt := field(p1.header, `^- exit: (\d+)(?:\s|$)`), field(p1.header, `^- count: (\d+)$`)
		if o.head == "" || o.hostGOOS == "" || o.sum == "" || exit == "" || cnt == "" {
			return nil, fmt.Errorf("%s: part 1's header lacks its head, GOOS, exit, sha256sum or count:\n%s", name, strings.Join(p1.header, "\n"))
		}
		var err1, err2 error
		o.exit, err1 = strconv.Atoi(exit)
		o.count, err2 = strconv.Atoi(cnt)
		if err := errors.Join(err1, err2); err != nil {
			return nil, fmt.Errorf("%s: part 1's exit %q or count %q: %v", name, exit, cnt, err)
		}
		if !strings.HasPrefix(o.head, o.sha7) || o.hostGOOS != o.goos {
			return nil, fmt.Errorf("%s: its header names head %s on %s", name, o.head, o.hostGOOS)
		}
		sum := sha256.Sum256([]byte(o.text))
		if got, n := hex.EncodeToString(sum[:]), utf8.RuneCountInString(o.text); got != o.sum || n != o.count {
			return nil, fmt.Errorf("%s rebuilds to sha256sum %s, count %d; part 1 states %s, count %d", name, got, n, o.sum, o.count)
		}
		outs[name] = o
	}
	return outs, nil
}

// wlrSection is desc from the line exactly head up to the next "## " heading.
func wlrSection(desc, head string) string {
	ls := strings.Split(desc, "\n")
	for i, l := range ls {
		if l != head {
			continue
		}
		j := i + 1
		for ; j < len(ls) && !strings.HasPrefix(ls[j], "## "); j++ {
		}
		return strings.Join(ls[i:j], "\n")
	}
	return ""
}

// wlrCC joins every part of the Changed coverage (P-141) block, each running
// from its heading to the next "## " heading or whole-line bold heading.
func wlrCC(desc string) (string, error) {
	var b []string
	seen, n, in := map[int]bool{}, 0, false
	for _, l := range strings.Split(desc, "\n") {
		if m := wlrCCHead.FindStringSubmatch(l); m != nil {
			k, of := 1, 1
			if m[1] != "" {
				k, _ = strconv.Atoi(m[1])
				of, _ = strconv.Atoi(m[2])
			}
			if seen[k] || (n != 0 && of != n) {
				return "", fmt.Errorf("the Changed coverage (P-141) block's part %d of %d is repeated or disagrees", k, of)
			}
			seen[k], n, in = true, of, true
		} else if strings.HasPrefix(l, "## ") || wlrBold.MatchString(l) {
			in = false
		}
		if in {
			b = append(b, l)
		}
	}
	if n == 0 {
		return "", fmt.Errorf("the PR description has no Changed coverage (P-141) block")
	}
	for k := 1; k <= n; k++ {
		if !seen[k] {
			return "", fmt.Errorf("part %d of %d of the Changed coverage (P-141) block is missing", k, n)
		}
	}
	return strings.Join(b, "\n"), nil
}

type wlrHost struct {
	run          *wlrOut
	head, base   string
	o            []string
	floor        map[string]int
	floorLine    map[string]int
	oDiff, oList *wlrOut
}

type wlrEvidence struct {
	s       *wlrSuite
	desc    string
	repairs string
	cc      string
	outs    map[string]*wlrOut
	names   []string
	diff    string
	chains  map[string][]string
	reruns  map[string][]string
	hosts   map[string]*wlrHost
}

func (e *wlrEvidence) given() (err error) {
	e.desc, err = e.s.description()
	return err
}

func (e *wlrEvidence) readBlocks() (err error) {
	if e.repairs = wlrSection(e.desc, "## Windows lane repairs (P-164)"); e.repairs == "" {
		return fmt.Errorf("the PR description has no Windows lane repairs (P-164) block")
	}
	if e.cc, err = wlrCC(e.desc); err != nil {
		return err
	}
	if e.outs, err = wlrOutputs(e.desc); err != nil {
		return err
	}
	fmt.Printf("    | %d outputs rebuilt to their sha256sum and count\n", len(e.outs))
	return nil
}

// quotedHeads are the heads the blocks quote: each run's, and the Repeated runs' and smoke run's.
func (e *wlrEvidence) quotedHeads() []string {
	hs := map[string]bool{}
	for _, o := range e.outs {
		hs[o.head] = true
	}
	for _, m := range []string{"**Repeated runs**", "**Windows smoke run**"} {
		if h, _, err := e.step(m); err == nil {
			hs[h] = true
		}
	}
	var out []string
	for h := range hs {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

func (e *wlrEvidence) readDiff() error {
	s := e.s
	ns, err := s.git("diff", "--name-status", "--no-renames", wlrMain+"..."+s.head)
	if err != nil {
		return err
	}
	e.names = wlrLines(ns)
	if e.diff, err = s.git("diff", "--no-renames", wlrMain+"..."+s.head); err != nil {
		return err
	}
	e.chains = map[string][]string{}
	for _, h := range e.quotedHeads() {
		fp, err := s.git("rev-list", "--first-parent", s.head)
		if err != nil {
			return err
		}
		if !slices.Contains(wlrLines(fp), h) {
			e.chains[h] = nil
			fmt.Printf("    | %.12s is not on the PR head's first-parent chain\n", h)
			continue
		}
		c, err := s.git("rev-list", "--first-parent", h+".."+s.head)
		if err != nil {
			return err
		}
		e.chains[h] = append([]string{}, wlrLines(c)...)
		fmt.Printf("    $ git rev-list --first-parent %.12s..%.12s: %d commits\n", h, s.head, len(e.chains[h]))
	}
	return nil
}

// cleanMerge is P-57: two parents, Forge's merger, parent 2 on main, and the
// commit's tree is git merge-tree's of its parents.
func (s *wlrSuite) cleanMerge(c string) error {
	ps, err := s.git("rev-list", "--parents", "-n", "1", c)
	if err != nil {
		return err
	}
	p := strings.Fields(ps)
	if len(p) != 3 {
		return fmt.Errorf("%.12s is not a merge (%d parents): a commit of the stage follows the run's head", c, len(p)-1)
	}
	if ae, err := s.git("log", "-1", "--format=%ae", c); err != nil || strings.TrimSpace(ae) != wlrMerger {
		return fmt.Errorf("%.12s is authored %q (%v), not %s", c, strings.TrimSpace(ae), err, wlrMerger)
	}
	if _, err := s.git("merge-base", "--is-ancestor", p[2], wlrMain); err != nil {
		return fmt.Errorf("%.12s's second parent is not on main: %v", c, err)
	}
	tree, err := s.git("rev-parse", c+"^{tree}")
	if err != nil {
		return err
	}
	mt, err := s.git("merge-tree", "--write-tree", p[1], p[2])
	if err != nil || strings.TrimSpace(strings.SplitN(mt, "\n", 2)[0]) != strings.TrimSpace(tree) {
		return fmt.Errorf("%.12s is not a clean merge: merge-tree %q (%v), tree %s", c, mt, err, tree)
	}
	return nil
}

func (e *wlrEvidence) admitted(h string) error {
	chain, ok := e.chains[h]
	if !ok || chain == nil {
		return fmt.Errorf("%.12s is not on the PR head's first-parent chain", h)
	}
	for _, c := range chain {
		if err := e.s.cleanMerge(c); err != nil {
			return err
		}
	}
	return nil
}

// wlrO is the set O from an o-diff and an o-list text: each path's package
// (a testdata path's package is the directory holding testdata), kept when listed.
func wlrO(diff, list string) []string {
	listed := map[string]bool{}
	for _, l := range wlrLines(list) {
		listed[strings.TrimSpace(l)] = true
	}
	set := map[string]bool{}
	for _, p := range wlrLines(diff) {
		d := path.Dir(strings.TrimSpace(p))
		if i := strings.Index("/"+d+"/", "/testdata/"); i >= 0 {
			d = strings.TrimSuffix(d[:max(i-1, 0)], "/")
		}
		if ip := wlrModule + "/" + d; listed[ip] {
			set[ip] = true
		}
	}
	var o []string
	for p := range set {
		o = append(o, p)
	}
	slices.Sort(o)
	return o
}

func (e *wlrEvidence) rerunO() error {
	e.reruns = map[string][]string{}
	for _, o := range e.outs {
		if !wlrRunKind.MatchString(o.kind) || e.reruns[o.head+" "+o.goos] != nil {
			continue
		}
		wt, err := e.s.cachedWorktree(o.head)
		if err != nil {
			return err
		}
		b, err := e.s.git("merge-base", wlrMain, o.head)
		if err != nil {
			return err
		}
		d, err := wlrRun(wt, fmt.Sprintf(wlrODiffCmd, strings.TrimSpace(b), o.head))
		if err != nil {
			return err
		}
		l, err := wlrRun(wt, wlrOListCmd, "GOOS="+o.goos)
		if err != nil {
			return err
		}
		if d.code != 0 || l.code != 0 {
			return fmt.Errorf("on %.12s (%s) the O commands exit %d and %d:\n%s\n%s", o.head, o.goos, d.code, l.code, wlrTail(d.out), wlrTail(l.out))
		}
		e.reruns[o.head+" "+o.goos] = wlrO(d.out, l.out)
		fmt.Printf("    | O on %.12s (%s): %v\n", o.head, o.goos, e.reruns[o.head+" "+o.goos])
	}
	return nil
}

func (e *wlrEvidence) hostsRun() error {
	e.hosts = map[string]*wlrHost{}
	for _, goos := range []string{"windows", "linux"} {
		var best *wlrOut
		bestK := -1
		for _, o := range e.outs {
			m := wlrRunKind.FindStringSubmatch(o.kind)
			if m == nil || o.goos != goos || e.admitted(o.head) != nil {
				continue
			}
			k, _ := strconv.Atoi(m[1])
			if best == nil || len(e.chains[o.head]) < len(e.chains[best.head]) || (o.head == best.head && k > bestK) {
				best, bestK = o, k
			}
		}
		if best == nil {
			var why []string
			for _, o := range e.outs {
				if wlrRunKind.MatchString(o.kind) && o.goos == goos {
					why = append(why, fmt.Sprintf("%s: %v", o.name, e.admitted(o.head)))
				}
			}
			return fmt.Errorf("no %s changed-coverage run on a head P-141 (3c) admits against %.12s: %v", goos, e.s.head, why)
		}
		quoted := false
		for _, sec := range wlrHostSections(e.cc, goos, best.head) {
			quoted = quoted || strings.Contains(sec, "Changed coverage output (P-164): "+best.name+"**")
		}
		if !quoted {
			return fmt.Errorf("no %s section of the Changed coverage (P-141) block for %.12s quotes %s", goos, best.head, best.name)
		}
		e.hosts[goos] = &wlrHost{run: best, head: best.head}
		fmt.Printf("    | %s: %s on %.12s, admitted (%d clean Forge merges after it)\n", goos, best.name, best.head, len(e.chains[best.head]))
	}
	return nil
}

func (e *wlrEvidence) oOK() error {
	for goos, h := range e.hosts {
		sha7 := h.head[:7]
		h.oDiff, h.oList = e.outs[sha7+" "+goos+" o-diff"], e.outs[sha7+" "+goos+" o-list"]
		if h.oDiff == nil || h.oList == nil {
			return fmt.Errorf("%s: no published o-diff and o-list output for %s", goos, sha7)
		}
		for _, o := range []*wlrOut{h.oDiff, h.oList} {
			if o.exit != 0 || o.head != h.head {
				return fmt.Errorf("%s exits %d on %s", o.name, o.exit, o.head)
			}
		}
		pub, rerun := wlrO(h.oDiff.text, h.oList.text), e.reruns[h.head+" "+goos]
		if !slices.Equal(pub, rerun) {
			return fmt.Errorf("%s: the published outputs give O %v, re-running them %v", goos, pub, rerun)
		}
		if !slices.Contains(pub, wlrTranscr) || !slices.Contains(pub, wlrKitWeb) {
			return fmt.Errorf("%s: O %v lacks internal/ui/transcript or internal/testkit/web", goos, pub)
		}
		h.o = pub
		fmt.Printf("    | %s O: %v\n", goos, pub)
	}
	return nil
}

// wlrFloors reads F(p) for goos from a coverage.go: DebtPin's entry, or
// CoverageFloor, each with the number of the line it comes from.
func wlrFloors(src, goos string, o []string) (map[string]int, map[string]int, error) {
	floor, floorAt := 0, 0
	debt, lines := map[string]int{}, map[string]int{}
	in := false
	for i, l := range strings.Split(src, "\n") {
		if m := regexp.MustCompile(`^const CoverageFloor = (\d+)$`).FindStringSubmatch(strings.TrimRight(l, "\r")); m != nil {
			floor, _ = strconv.Atoi(m[1])
			floorAt = i + 1
		}
		if strings.HasPrefix(l, "var CoverageDebt = map[string]int{") {
			in = true
			continue
		}
		if in && strings.HasPrefix(l, "}") {
			in = false
		}
		if m := wlrDebt.FindStringSubmatch(l); in && m != nil {
			n, _ := strconv.Atoi(m[3])
			debt[m[1]+m[2]], lines[m[1]+m[2]] = n, i+1
		}
	}
	if floorAt == 0 {
		return nil, nil, fmt.Errorf("coverage.go has no CoverageFloor")
	}
	fs, fl := map[string]int{}, map[string]int{}
	for _, p := range o {
		f := floor
		fl[p] = floorAt
		for _, k := range []string{p + "@" + goos, p} {
			if n, ok := debt[k]; ok {
				f, fl[p] = n, lines[k]
				break
			}
		}
		fs[p] = f
	}
	return fs, fl, nil
}

var (
	wlrHostHead = regexp.MustCompile("^### (Windows lane host|WSL `[^`]+` on the lane machine), launch \\d+ .*H `([0-9a-f]{40})`$")
	wlrFloorBul = regexp.MustCompile("^\\s+- ((?:`[^`]+`, )*`[^`]+`): (\\d+)\\b.*?`coverage\\.go:(\\d+)`")
	wlrQuoted   = regexp.MustCompile("`([^`]+)`")
)

// wlrHostSections returns the "### <host>, launch N ..., H `<head>`" sections
// of the Changed coverage block for goos and head.
func wlrHostSections(cc, goos, head string) []string {
	host := map[string]string{"windows": "Windows lane host", "linux": "WSL "}[goos]
	var secs []string
	cur := -1
	for _, l := range strings.Split(cc, "\n") {
		if strings.HasPrefix(l, "#") {
			cur = -1
			if m := wlrHostHead.FindStringSubmatch(l); m != nil && strings.HasPrefix(m[1], host) && m[2] == head {
				secs, cur = append(secs, ""), len(secs)
			}
		}
		if cur >= 0 {
			secs[cur] += l + "\n"
		}
	}
	return secs
}

type wlrFloorQuote struct{ floor, line int }

// wlrHostQuotes reads, from the one section of goos's head that quotes both O
// commands (exit 0, with their output headings), the declared O and each
// F(p) bullet. A WSL O written as "the same ... as on the Windows host"
// takes winO, the Windows host's declared O for the same head (nil if none).
func wlrHostQuotes(cc, goos, head, base string, winO []string) ([]string, map[string]wlrFloorQuote, error) {
	cmds := map[string]string{"o-diff": fmt.Sprintf(wlrODiffCmd, base, head), "o-list": wlrOListCmd}
	var decl []string
	for _, sec := range wlrHostSections(cc, goos, head) {
		n := 0
		for kind, c := range cmds {
			for _, l := range strings.Split(sec, "\n") {
				if strings.Contains(l, c) && strings.Contains(l, "exit 0") && strings.Contains(l, "Output: **Changed coverage output (P-164): "+head[:7]+" "+goos+" "+kind+"**") {
					n++
					break
				}
			}
		}
		if n == len(cmds) {
			decl = append(decl, sec)
		}
	}
	if len(decl) != 1 {
		return nil, nil, fmt.Errorf("%s: %d sections for %.12s quote both O commands with exit 0 and their output headings, want 1", goos, len(decl), head)
	}
	ls := strings.Split(decl[0], "\n")
	var o []string
	floors, sawO, sawF := map[string]wlrFloorQuote{}, false, false
	for i := 0; i < len(ls); i++ {
		l := ls[i]
		switch {
		case strings.HasPrefix(l, "- O (") || strings.HasPrefix(l, "- O:"):
			sawO = true
			if regexp.MustCompile(`^- O: the same .* as on the Windows host\b`).MatchString(l) {
				if winO == nil {
					return nil, nil, fmt.Errorf("%s: O is the Windows host's, which declares none for %.12s", goos, head)
				}
				o = append(o, winO...)
			}
			for ; i+1 < len(ls) && strings.HasPrefix(ls[i+1], "  "); i++ {
				for _, q := range wlrQuoted.FindAllStringSubmatch(ls[i+1], -1) {
					if strings.HasPrefix(q[1], wlrModule+"/") && strings.HasPrefix(strings.TrimSpace(ls[i+1]), "- `"+q[1]+"`") {
						o = append(o, q[1])
					}
				}
			}
		case strings.HasPrefix(l, "- F(p) for GOOS `"+goos+"`"):
			sawF = true
			for ; i+1 < len(ls) && strings.HasPrefix(ls[i+1], "  "); i++ {
				m := wlrFloorBul.FindStringSubmatch(ls[i+1])
				if m == nil {
					continue
				}
				f, _ := strconv.Atoi(m[2])
				at, _ := strconv.Atoi(m[3])
				for _, q := range wlrQuoted.FindAllStringSubmatch(m[1], -1) {
					if _, dup := floors[q[1]]; dup {
						return nil, nil, fmt.Errorf("%s: F(%s) is quoted twice", goos, q[1])
					}
					floors[q[1]] = wlrFloorQuote{f, at}
				}
			}
		}
	}
	if !sawO || !sawF {
		return nil, nil, fmt.Errorf("%s: the section declaring O for %.12s quotes O %v and F(p) for GOOS %s %v", goos, head, sawO, goos, sawF)
	}
	slices.Sort(o)
	return slices.Compact(o), floors, nil
}

func (e *wlrEvidence) quotesOK() error {
	var winO []string
	for _, goos := range []string{"windows", "linux"} {
		h := e.hosts[goos]
		b, err := e.s.git("merge-base", wlrMain, h.head)
		if err != nil {
			return err
		}
		h.base = strings.TrimSpace(b)
		src, err := e.s.git("show", h.head+":tools/harness-gate/coverage.go")
		if err != nil {
			return err
		}
		if h.floor, h.floorLine, err = wlrFloors(src, goos, h.o); err != nil {
			return err
		}
		inherit := winO
		if goos == "linux" && e.hosts["windows"].head != h.head {
			inherit = nil
		}
		o, quoted, err := wlrHostQuotes(e.cc, goos, h.head, h.base, inherit)
		if err != nil {
			return err
		}
		if !slices.Equal(o, h.o) {
			return fmt.Errorf("%s: the block declares O %v for %.12s; the rebuilt and re-run outputs give %v", goos, o, h.head, h.o)
		}
		for _, p := range h.o {
			short := strings.TrimPrefix(p, wlrModule+"/")
			want := wlrFloorQuote{h.floor[p], h.floorLine[p]}
			if got, ok := quoted[short]; !ok || got != want {
				return fmt.Errorf("%s: the block quotes F(%s) as %+v (found %v); %.12s's coverage.go gives floor %d at coverage.go:%d", goos, short, got, ok, h.head, want.floor, want.line)
			}
		}
		if len(quoted) != len(h.o) {
			return fmt.Errorf("%s: the block quotes F(p) for %d packages, O has %d", goos, len(quoted), len(h.o))
		}
		if h.floor[wlrTranscr] != 85 {
			return fmt.Errorf("%s: internal/ui/transcript's floor is %d, not 85", goos, h.floor[wlrTranscr])
		}
		if goos == "windows" {
			winO = o
		}
		fmt.Printf("    | %s quotes O %v and floors %v (coverage.go lines %v)\n", goos, o, h.floor, h.floorLine)
	}
	return nil
}

// wlrVerdict is P-164 (2) (b) (i), a host's pass, read from a run's rebuilt output.
func wlrVerdict(text string, exit int, o []string, floor map[string]int) error {
	if exit != 0 {
		return fmt.Errorf("the run exits %d", exit)
	}
	seen := map[string]int{}
	for _, l := range wlrLines(text) {
		if strings.Contains(l, "remove its CoverageDebt entry") {
			return fmt.Errorf("the run demands a CoverageDebt removal: %q", l)
		}
		if !strings.HasPrefix(l, "changed-coverage: ") {
			continue
		}
		if strings.HasPrefix(l, "changed-coverage: FAILED:") {
			return fmt.Errorf("the run fails: %q", l)
		}
		p := strings.Fields(l)[1]
		if !slices.Contains(o, p) {
			return fmt.Errorf("a line for a package outside O: %q", l)
		}
		seen[p]++
		m := wlrCCLine.FindStringSubmatch(l)
		if m == nil {
			return fmt.Errorf("%s is neither complete nor partial: %q", p, l)
		}
		x, _ := strconv.ParseFloat(m[3], 64)
		f, _ := strconv.Atoi(m[4])
		if f != floor[p] || x < float64(floor[p]) {
			return fmt.Errorf("%s: %q, want floor %d and a figure of at least it", p, l, floor[p])
		}
	}
	for _, p := range o {
		if seen[p] != 1 {
			return fmt.Errorf("%s has %d changed-coverage lines, want exactly one", p, seen[p])
		}
	}
	return nil
}

func (e *wlrEvidence) verdictOK() error {
	for goos, h := range e.hosts {
		if err := wlrVerdict(h.run.text, h.run.exit, h.o, h.floor); err != nil {
			return fmt.Errorf("%s, %s: %w", goos, h.run.name, err)
		}
		fmt.Printf("    | %s: %s passes for every package of O\n", goos, h.run.name)
	}
	return nil
}

// step finds a bold-led paragraph of the repairs block: the first full hash on
// its line, and the first fenced block after it.
func (e *wlrEvidence) step(marker string) (string, []string, error) {
	ls := strings.Split(e.repairs, "\n")
	for i, l := range ls {
		if !strings.HasPrefix(l, marker) {
			continue
		}
		h := wlrSHA.FindString(l)
		for j := i + 1; j < len(ls); j++ {
			m := wlrFence.FindStringSubmatch(strings.TrimSpace(ls[j]))
			if m == nil {
				continue
			}
			var body []string
			for j++; j < len(ls) && strings.TrimSpace(ls[j]) != m[1]; j++ {
				body = append(body, ls[j])
			}
			if h == "" {
				return "", nil, fmt.Errorf("%s names no head", marker)
			}
			return h, body, nil
		}
	}
	return "", nil, fmt.Errorf("the Windows lane repairs block has no %s step with a fenced output", marker)
}

// wlrCommands splits a fenced block into its "$ " commands and their output lines.
func wlrCommands(body []string) map[string][]string {
	m, cur := map[string][]string{}, ""
	for _, l := range body {
		if c, ok := strings.CutPrefix(l, "$ "); ok {
			cur = c
			m[cur] = []string{}
			continue
		}
		if cur != "" {
			m[cur] = append(m[cur], l)
		}
	}
	return m
}

func (e *wlrEvidence) unchanged(h string, paths ...string) error {
	d, err := e.s.git(append([]string{"diff", "--name-only", h, e.s.head, "--"}, paths...)...)
	if err != nil {
		return err
	}
	if strings.TrimSpace(d) != "" {
		return fmt.Errorf("the PR head changes files of %v after %.12s:\n%s", paths, h, d)
	}
	return nil
}

func (e *wlrEvidence) repeatedOK() error {
	h, body, err := e.step("**Repeated runs**")
	if err != nil {
		return err
	}
	if err := wlrRepeated(body); err != nil {
		return err
	}
	return e.unchanged(h, "src/harness/internal/testkit/web", "src/harness/internal/ui/preview", "src/harness/internal/host/wsfiles")
}

// wlrRepeated: exactly one -count=10 run without -race and one -race -count=3
// run, each of the two Windows tests, exit 0, ok lines for testkit/web and
// ui/preview and no --- FAIL line.
func wlrRepeated(body []string) error {
	ten, race := 0, 0
	for c, out := range wlrCommands(body) {
		f := strings.Fields(c)
		switch {
		case slices.Contains(f, "-count=10") && !slices.Contains(f, "-race"):
			ten++
		case slices.Contains(f, "-race") && slices.Contains(f, "-count=3"):
			race++
		default:
			continue
		}
		o := strings.Join(out, "\n")
		for _, w := range []string{"TestStubTreeAndHomeGoAfterAFailedRun", "TestAPreviewThatCannotFollowSaysSo"} {
			if !strings.Contains(c, w) {
				return fmt.Errorf("the repeated run %q does not run %s", c, w)
			}
		}
		for _, w := range []string{`(?m)^exit: 0$`, `(?m)^ok\s+` + regexp.QuoteMeta(wlrKitWeb) + `\s`, `(?m)^ok\s+` + regexp.QuoteMeta(wlrModule+"/internal/ui/preview") + `\s`} {
			if !regexp.MustCompile(w).MatchString(o) {
				return fmt.Errorf("the repeated run %q quotes no line matching %s:\n%s", c, w, o)
			}
		}
		if strings.Contains(o, "--- FAIL") {
			return fmt.Errorf("the repeated run %q quotes a --- FAIL line", c)
		}
	}
	if ten != 1 || race != 1 {
		return fmt.Errorf("the Repeated runs step quotes %d -count=10 and %d -race -count=3 commands, want one of each", ten, race)
	}
	return nil
}

func (e *wlrEvidence) smokeOK() error {
	h, body, err := e.step("**Windows smoke run**")
	if err != nil {
		return err
	}
	grep := fmt.Sprintf("git grep -h -c -F 'shortLaunchHome(os.TempDir())' %s -- src/harness/test/bench/web/startup_test.go", h)
	cmds := wlrCommands(body)
	if g, ok := cmds[grep]; !ok || len(g) == 0 || strings.TrimSpace(g[0]) != "1" {
		return fmt.Errorf("the smoke run does not quote %q printing 1", grep)
	}
	if g, err := e.s.git("grep", "-h", "-c", "-F", "shortLaunchHome(os.TempDir())", h, "--", "src/harness/test/bench/web/startup_test.go"); err != nil || strings.TrimSpace(g) != "1" {
		return fmt.Errorf("re-run on %.12s, %s prints %q (%v)", h, grep, g, err)
	}
	if err := e.unchanged(h, "src/harness/test/bench/web"); err != nil {
		return err
	}
	all := strings.Join(body, "\n")
	get := func(re string) string {
		if m := regexp.MustCompile(re).FindStringSubmatch(all); m != nil {
			return m[1]
		}
		return ""
	}
	wt, tmp, n := get(`(?m)^worktree: (\S+)`), get(`(?m)^tmp: (\S+)`), get(`(?m)^tmp-bytes: (\d+)$`)
	nb, _ := strconv.Atoi(n)
	if n == "" || nb > wlrMaxBase || nb != len(tmp) {
		return fmt.Errorf("the smoke run quotes tmp-bytes %q for %q (%d bytes); want its length, at most %d", n, tmp, len(tmp), wlrMaxBase)
	}
	forge := strings.EqualFold(filepath.Clean(wt), filepath.Clean(e.s.root)) || strings.Contains(strings.ToLower(wt), `\.worktree\`)
	if !regexp.MustCompile(`^[A-Za-z]:\\`).MatchString(wt) || forge || !strings.HasPrefix(strings.ToLower(tmp), strings.ToLower(wt)+`\`) {
		return fmt.Errorf("the smoke run's worktree %q is not a Windows worktree outside Forge's own holding its temp %q", wt, tmp)
	}
	out, ok := cmds["GOWORK=off go -C src/harness test -count=1 -v -run '^TestBudgetLaunchToURL$' ./test/bench/web"]
	if !ok {
		return fmt.Errorf("the smoke run does not quote the TestBudgetLaunchToURL run")
	}
	return wlrSmokeVerdict(out)
}

// wlrSmokeVerdict: a launch-to-url report with three samples, and exit 0 or an
// exit 1 whose only failure line is the over-budget verdict. Every
// "<file>.go:<n>: " line is a failure line except the t.Log of the report
// itself ("<file>.go:<n>: ok|FAIL launch-to-url samples=[...]").
func wlrSmokeVerdict(out []string) error {
	rep := regexp.MustCompile(`(?:ok|FAIL) launch-to-url samples=\[(\S+) (\S+) (\S+)\]`)
	logged := regexp.MustCompile(`\.go:\d+: (?:ok|FAIL) launch-to-url samples=\[`)
	at := regexp.MustCompile(`\.go:\d+: `)
	exitLine := regexp.MustCompile(`^exit: (0|[1-9]\d{0,2})$`)
	reported, code := false, -1
	var fails []string
	for _, l := range out {
		if m := rep.FindStringSubmatch(l); m != nil {
			for _, d := range m[1:] {
				if _, err := time.ParseDuration(d); err != nil {
					return fmt.Errorf("the report %q has a sample %q that is not a duration", l, d)
				}
			}
			reported = true
		}
		if strings.HasPrefix(strings.TrimSpace(l), "exit:") {
			m := exitLine.FindStringSubmatch(strings.TrimSpace(l))
			if m == nil {
				return fmt.Errorf("the smoke run's exit line %q is not an exit code", l)
			}
			if code != -1 {
				return fmt.Errorf("the smoke run quotes more than one exit line (%d, then %q)", code, l)
			}
			if c, err := strconv.Atoi(m[1]); err != nil {
				return fmt.Errorf("the smoke run's exit line %q: %v", l, err)
			} else {
				code = c
			}
		}
		t := strings.TrimSpace(l)
		if strings.Contains(t, "panic:") || strings.Contains(t, "bind: invalid argument") || at.MatchString(t) && !logged.MatchString(t) {
			fails = append(fails, t)
		}
	}
	if !reported {
		return fmt.Errorf("the smoke run quotes no launch-to-url report with three samples")
	}
	if code == -1 {
		return fmt.Errorf("the smoke run quotes no exit line")
	}
	switch code {
	case 0:
		if len(fails) > 0 {
			return fmt.Errorf("the smoke run exits 0 with failure lines %q", fails)
		}
	case 1:
		for _, f := range fails {
			if !strings.Contains(f, "over budget: FAIL launch-to-url") {
				return fmt.Errorf("the smoke run fails on %q, not only the budget verdict", f)
			}
		}
		if len(fails) == 0 {
			return fmt.Errorf("the smoke run exits 1 without the over-budget line")
		}
	default:
		return fmt.Errorf("the smoke run exits %d", code)
	}
	return nil
}

// wlrFileDiffs splits a unified diff by file (the b/ path).
func wlrFileDiffs(diff string) map[string][]string {
	m, cur := map[string][]string{}, ""
	for _, l := range strings.Split(diff, "\n") {
		if strings.HasPrefix(l, "diff --git ") {
			cur = l[strings.LastIndex(l, " b/")+3:]
			continue
		}
		if cur != "" && !strings.HasPrefix(l, "+++ ") && !strings.HasPrefix(l, "--- ") {
			m[cur] = append(m[cur], l)
		}
	}
	return m
}

func (e *wlrEvidence) limitsOK() error {
	files := wlrFileDiffs(e.diff)
	four := []string{"test/bench/web", "internal/ui/transcript", "internal/testkit/web", "internal/ui/preview"}
	wsProd, wsTests := false, []string{}
	for _, ns := range e.names {
		f := strings.SplitN(ns, "\t", 2)
		if r, ok := strings.CutPrefix(f[1], "src/harness/internal/host/wsfiles/"); ok && !strings.Contains(r, "/") && strings.HasSuffix(r, ".go") && !strings.HasSuffix(r, "_test.go") {
			wsProd = true
		}
	}
	for _, ns := range e.names {
		f := strings.SplitN(ns, "\t", 2)
		st, p := f[0], f[1]
		for _, l := range files[p] {
			if strings.HasSuffix(p, "_test.go") && strings.HasPrefix(l, "+") && strings.Contains(l, "t.Skip") {
				return fmt.Errorf("%s adds a skip: %q", p, l)
			}
			if strings.HasSuffix(p, "_test.go") && strings.HasPrefix(l, "-") && (strings.Contains(l, "func Test") || strings.Contains(l, "t.Fatal") || strings.Contains(l, "t.Error")) {
				return fmt.Errorf("%s removes a test or an assertion: %q", p, l)
			}
		}
		if strings.HasSuffix(p, ".golden") && st != "A" {
			return fmt.Errorf("the diff modifies the golden %s (%s)", p, st)
		}
		if p == "tools/harness-gate/coverage.go" {
			for _, l := range files[p] {
				if strings.HasPrefix(l, "+") {
					return fmt.Errorf("coverage.go's diff adds %q", l)
				}
				m := wlrDebt.FindStringSubmatch(strings.TrimPrefix(l, "-"))
				if strings.HasPrefix(l, "-") && (m == nil || !regexp.MustCompile(`(?m)^.*`+regexp.QuoteMeta(m[1])+`.*remove its CoverageDebt entry`).MatchString(e.cc)) {
					return fmt.Errorf("coverage.go's diff removes %q, which no quoted diagnostic demands", l)
				}
			}
			continue
		}
		r, ok := strings.CutPrefix(p, "src/harness/")
		if !ok {
			return fmt.Errorf("P-164 (2) Limits admit no change to %s", p)
		}
		d, base := path.Dir(r), path.Base(r)
		inFour := slices.Contains(four, d)
		testdata := ""
		for _, k := range four {
			if strings.HasPrefix(r, k+"/testdata/") {
				testdata = k
			}
		}
		switch {
		case inFour && strings.HasSuffix(base, "_test.go"):
		case strings.HasPrefix(r, "internal/testkit/web/testdata/stubdsh/"):
		case testdata != "" && st == "A":
		case d == "internal/testkit/web" && !strings.HasPrefix(base, "lane_"):
		case (d == "internal/ui/preview" || d == "internal/host/wsfiles") && strings.HasSuffix(base, ".go") && !strings.HasSuffix(base, "_test.go"):
		case d == "internal/host/wsfiles" && strings.HasSuffix(base, "_test.go") && wsProd:
			wsTests = append(wsTests, p)
		default:
			return fmt.Errorf("P-164 (2) Limits admit no %s change to %s", st, p)
		}
	}
	for _, p := range wsTests {
		named := false
		for _, l := range files[p] {
			if m := regexp.MustCompile(`^\+func (Test\w+)\(`).FindStringSubmatch(l); m != nil {
				named = named || regexp.MustCompile(`(?mi)regression test.*`+"`"+m[1]+"`").MatchString(e.repairs)
			}
		}
		if !named || !strings.Contains(e.repairs, "Preview problem notice") {
			return fmt.Errorf("%s changes, but the block names none of its new tests as the Preview problem notice step's regression test", p)
		}
	}
	fmt.Printf("    | %d changed files, each admitted by P-164 (2) Limits\n", len(e.names))
	return nil
}

// ---- the step trace Forge reads ----

type wlrTrace struct {
	kw      map[string][]string
	name    string
	want    []string
	ids     map[string]int
	printed []string
	done    []bool
	start   time.Time
	failed  bool
}

var wlrKW map[string][]string

func wlrKeywords(feature string) (map[string][]string, error) {
	b, err := os.ReadFile(feature)
	if err != nil {
		return nil, err
	}
	m, cur := map[string][]string{}, ""
	for _, l := range strings.Split(wlrLF(string(b)), "\n") {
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

func (tr *wlrTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = wlrTrace{kw: tr.kw, name: sc.Name, ids: map[string]int{}}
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
		tr.printed, tr.done, tr.start = append(tr.printed, s.Id), append(tr.done, false), time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, s *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := strconv.FormatFloat(time.Since(tr.start).Seconds(), 'f', 3, 64) + "s"
		n := len(tr.printed) - 1
		switch {
		case n < 0 || tr.printed[n] != s.Id:
			tr.failed = true
			fmt.Printf("  -> error: step %q ended without its trace line (%s)\n", s.Text, d)
		case err != nil:
			tr.failed = true
			ls := wlrLines(err.Error())
			for i, l := range ls[1:] {
				if i == wlrTraceMax {
					fmt.Printf("    | (%d more lines)\n", len(ls)-1-i)
					break
				}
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
		if len(tr.kw[tr.name]) != len(tr.want) || len(tr.printed) != len(tr.want) {
			return c, fmt.Errorf("trace check: %d of %d steps traced (%d feature keywords)", len(tr.printed), len(tr.want), len(tr.kw[tr.name]))
		}
		for i, id := range tr.printed {
			if tr.ids[id] != i || !tr.done[i] {
				return c, fmt.Errorf("trace check: step %d (%q) is out of order or not done", i+1, tr.want[i])
			}
		}
		return c, nil
	})
}

func InitializeScenario_windows_lane_main_repair_recovery_windows_lane_test_repairs_on_main(ctx *godog.ScenarioContext) {
	runs := &wlrRuns{s: wlr}
	ev := &wlrEvidence{s: wlr}
	(&wlrTrace{kw: wlrKW}).register(ctx)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }

	step("this stage's PR head, checked out in a fresh git worktree", runs.given)
	step(`the socket regression runs as "`+wlrRegressCm+`"`, runs.runFirst(wlrRegressCm))
	step("the same command runs again with TMP, TEMP and TMPDIR set to a directory of more than 63 bytes", runs.runLong)
	step(`"git diff origin/main...HEAD -- src/harness/test/bench/web" is read in that worktree`, runs.readDiff)
	step(`the run exits 0 with its "--- PASS:" line, a "--- PASS:" line for each of its three cases and no "--- FAIL:" line`, runs.passOK)
	step("a 63-byte base gives a worst-case socket path of exactly 107 bytes, and the runner's temp directory one of at most 107 bytes or the refusal", runs.boundOK)
	step("under the long temp directory the run exits 0 the same way, its runner temp case taking the refusal that names the base's length and 63", runs.longOK)
	step("the diff makes launch take its home only from shortLaunchHome(os.TempDir()) before its clock starts, failing with the helper's error before dsh is spawned", runs.launchOK)
	step("shortLaunchHome checks the base before it makes any directory and creates the home with home.Ensure", runs.helperOK)
	step("the diff changes no other line of TestBudgetLaunchToURL and no bench entry", runs.othersOK)

	step("this stage's PR head and its PR description reconstructed as P-87 (3) (a) to (c) read it", ev.given)
	step("the Windows lane repairs (P-164) block, every part of the Changed coverage (P-141) block and each Changed coverage output (P-164) output rebuilt from its parts are read", ev.readBlocks)
	step("the stage's diff against origin/main and the first-parent chain from each quoted head to the PR head are read", ev.readDiff)
	step("the two O commands are re-run on each quoted head H'", ev.rerunO)
	step("for the Windows host and for WSL the block quotes a changed-coverage run on a head H' that P-141 (3c) admits against the PR head", ev.hostsRun)
	step("on each host O equals the set both rebuilt O outputs give and the set the re-run commands give, and holds internal/ui/transcript and internal/testkit/web", ev.oOK)
	step("on each host the block quotes O, both O commands with exit 0 and their output headings, and each floor F(p) with the coverage.go line it comes from", ev.quotesOK)
	step("on each host that run exits 0 with exactly one complete or partial line per package of O at or above its floor, no FAILED line, no CoverageDebt removal and no line for a package outside O", ev.verdictOK)
	step(`the Repeated runs step quotes both commands with exit 0, ok lines for internal/testkit/web and internal/ui/preview and no "--- FAIL" line, on a head from which the PR head changes no file of the three packages`, ev.repeatedOK)
	step("the Windows smoke run quotes a head holding shortLaunchHome(os.TempDir()) once, tmp-bytes of at most 63, a worktree outside Forge's own, three launch-to-url samples and an exit of 0 or only the over-budget failure", ev.smokeOK)
	step("the diff adds no t.Skip, removes no test or assertion, modifies no golden and no tools file but coverage.go's demanded removals, and lists only files P-164 (2) Limits admits", ev.limitsOK)

	step(`Forge's per-iteration test command runs on the four packages as "`+wlrForgeCmd+`"`, runs.runFirst(wlrForgeCmd))
	step(`then "`+wlrForgeV+`" runs`, runs.runSecond(wlrForgeV))
	step(`the first exits 0 with an "ok" line for each of the four packages and no "--- FAIL" line`, runs.fourOK)
	step(`the second exits 0 with a "--- PASS: TestLaunchHomeKeepsTheSocketShortUnderALongTemp" line and runs no TestBudget test`, runs.secondOK)
}

// A published output rebuilds only from all its parts, once each, to part 1's
// sha256sum and count.
func TestWlrRebuildRefusesAMissingRepeatedOrAlteredPart(t *testing.T) {
	text := "a\nb\n"
	sum := sha256.Sum256([]byte(text))
	h := "**Changed coverage output (P-164): 1234567 windows o-diff, part %d of 2**"
	p1 := fmt.Sprintf(h, 1) + "\n\n- head: `1234567" + strings.Repeat("0", 33) + "`\n- `go env GOOS GOARCH`: `windows amd64`\n- exit: 0\n- sha256sum: `" + hex.EncodeToString(sum[:]) + "`\n- count: 4\n\n```\na\n```\n"
	p2 := fmt.Sprintf(h, 2) + "\n\n````\nb\n````\n"
	if o, err := wlrOutputs(p1 + p2); err != nil || o["1234567 windows o-diff"].text != text {
		t.Fatalf("both parts: %v, %+v", err, o)
	}
	for name, desc := range map[string]string{
		"part 2 missing":  p1,
		"part 2 repeated": p1 + p2 + p2,
		"part 2 altered":  p1 + strings.Replace(p2, "\nb\n", "\nc\n", 1),
		"count altered":   strings.Replace(p1, "count: 4", "count: 5", 1) + p2,
		"fence unclosed":  p1 + strings.TrimSuffix(p2, "````\n"),
		"exit unknown":    strings.Replace(p1, "- exit: 0", "- exit: unknown", 1) + p2,
		"exit 0x1":        strings.Replace(p1, "- exit: 0", "- exit: 0x1", 1) + p2,
		"count 4x":        strings.Replace(p1, "count: 4", "count: 4x", 1) + p2,
	} {
		if _, err := wlrOutputs(desc); err == nil {
			t.Errorf("%s: the output rebuilt", name)
		}
	}
}

// A host passes only with exit 0 and exactly one line per package of O, each at
// or above its floor F(p) and printing it, and no failure, removal or stray line.
func TestWlrVerdictRefusesEveryNonPass(t *testing.T) {
	o := []string{"m/a", "m/b"}
	floor := map[string]int{"m/a": 85, "m/b": 65}
	good := "ok x\nchanged-coverage: m/a >= 87.1% floor 85 partial (3 of 9 test binaries)\nchanged-coverage: m/b 66.1% floor 65 complete\n"
	if err := wlrVerdict(good, 0, o, floor); err != nil {
		t.Fatalf("a pass: %v", err)
	}
	for name, text := range map[string]string{
		"under its floor": strings.Replace(good, "87.1%", "84.9%", 1),
		"other floor":     strings.Replace(good, "66.1% floor 65", "66.1% floor 60", 1),
		"not judged":      strings.Replace(good, "66.1% floor 65 complete", "not judged (test binary m/c.test failed)", 1),
		"outside O":       good + "changed-coverage: m/c 90% floor 85 complete\n",
		"line repeated":   good + "changed-coverage: m/b 66.1% floor 65 complete\n",
		"line missing":    strings.SplitAfter(good, "\n")[0] + strings.SplitAfter(good, "\n")[1],
		"FAILED line":     good + "changed-coverage: FAILED: 1 package under its floor\n",
		"removal demand":  good + "m/b: 86% reaches 85%; remove its CoverageDebt entry\n",
	} {
		if err := wlrVerdict(text, 0, o, floor); err == nil {
			t.Errorf("%s: read as a pass", name)
		}
	}
	if err := wlrVerdict(good, 1, o, floor); err == nil {
		t.Error("exit 1: read as a pass")
	}
}

// The smoke run reaches measurement: exit 0 clean, or exit 1 on the budget alone.
// The lines are bench.Result.String's: t.Log(r) at :134, t.Fatalf("over budget: %v", r) at :136.
func TestWlrSmokeVerdictAdmitsOnlyTheBudgetFailure(t *testing.T) {
	rep := "%s launch-to-url samples=[3.1s 3.4s 3.2s] median=3.2s limit=3s workload=0123456789ab"
	ok := []string{"    startup_test.go:134: " + fmt.Sprintf(rep, "ok"), "--- PASS: TestBudgetLaunchToURL (29.75s)", "exit: 0"}
	over := []string{"    startup_test.go:134: " + fmt.Sprintf(rep, "FAIL"), "    startup_test.go:136: over budget: " + fmt.Sprintf(rep, "FAIL"), "--- FAIL: TestBudgetLaunchToURL (31.02s)", "FAIL", "exit: 1"}
	for name, out := range map[string][]string{"exit 0": ok, "over budget": over} {
		if err := wlrSmokeVerdict(out); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, out := range map[string][]string{
		"no report":         {"--- PASS: TestBudgetLaunchToURL (1s)", "exit: 0"},
		"warm-up":           {"    startup_test.go:121: warm-up: no launch link", "exit: 1"},
		"bind refused":      append([]string{"listen unix x.sock: bind: invalid argument"}, over...),
		"budget and other":  append([]string{"    startup_test.go:149: launch home: base too long"}, over...),
		"exit 0 over":       append(over[:len(over)-1:len(over)-1], "exit: 0"),
		"exit 2":            {ok[0], "exit: 2"},
		"two samples":       {"    startup_test.go:134: ok launch-to-url samples=[1s 2s] median=1s", "exit: 0"},
		"exit 1 silent":     {ok[0], "exit: 1"},
		"sample not a time": {"    startup_test.go:134: ok launch-to-url samples=[1s x 2s] median=1s", "exit: 0"},
		"exit unknown":      {ok[0], ok[1], "exit: unknown"},
		"exit empty":        {ok[0], ok[1], "exit: "},
		"exit 0x1":          {ok[0], ok[1], "exit: 0x1"},
		"exit -0":           {ok[0], ok[1], "exit: -0"},
		"exit 00":           {ok[0], ok[1], "exit: 00"},
		"no exit line":      {ok[0], ok[1]},
		"two exit lines":    append(slices.Clone(ok), "exit: 1"),
		"over then unknown": append(over[:len(over)-1:len(over)-1], "exit: unknown"),
	} {
		if err := wlrSmokeVerdict(out); err == nil {
			t.Errorf("%s: read as reaching measurement", name)
		}
	}
}

// The Repeated runs step needs one -count=10 run and one -race -count=3 run.
func TestWlrRepeatedNeedsOneTenRunAndOneRaceRun(t *testing.T) {
	run := "GOWORK=off go -C src/harness test %s -p=1 -run '^(TestStubTreeAndHomeGoAfterAFailedRun|TestAPreviewThatCannotFollowSaysSo)$' ./internal/testkit/web ./internal/ui/preview"
	out := []string{"ok  \t" + wlrKitWeb + "\t21.0s", "ok  \t" + wlrModule + "/internal/ui/preview\t2.1s", "exit: 0"}
	block := func(flags ...string) []string {
		var b []string
		for _, f := range flags {
			b = append(append(b, "$ "+fmt.Sprintf(run, f)), out...)
		}
		return b
	}
	if err := wlrRepeated(block("-count=10", "-race -count=3")); err != nil {
		t.Fatalf("both runs: %v", err)
	}
	for name, b := range map[string][]string{
		"two ten runs, no race": block("-count=10", "-count=10 -timeout 60m"),
		"two race runs":         block("-race -count=3", "-race -count=3 -timeout 60m"),
		"race run missing":      block("-count=10"),
		"race at -count=10":     block("-count=10", "-race -count=10"),
		"race run fails":        append(block("-count=10", "-race -count=3"), "--- FAIL: TestAPreviewThatCannotFollowSaysSo (1s)"),
	} {
		if err := wlrRepeated(b); err == nil {
			t.Errorf("%s: read as the repeated runs", name)
		}
	}
}

// Each host's O and F(p) come from that host's own section for its head; one
// host's declarations never stand in for the other's.
func TestWlrHostQuotesReadEachHostsOwnSection(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	diff := fmt.Sprintf(wlrODiffCmd, base, head)
	sec := func(host, goos, o, f string) string {
		return "### " + host + ", launch 1 (iteration 4), H `" + head + "`\n\n" +
			"- O commands:\n" +
			"  - `" + diff + " > o.txt`, exit 0. Output: **Changed coverage output (P-164): aaaaaaa " + goos + " o-diff**.\n" +
			"  - `" + wlrOListCmd + " > l.txt`, exit 0. Output: **Changed coverage output (P-164): aaaaaaa " + goos + " o-list**.\n" +
			o + f
	}
	winO := "- O (two packages):\n  - `" + wlrKitWeb + "`, from `web.go`;\n  - `" + wlrTranscr + "`, from `reads_test.go`.\n  - O holds `internal/ui/transcript`.\n"
	winF := "- F(p) for GOOS `windows`, from H's coverage.go:\n  - `internal/testkit/web`: 65. Plain entry at `coverage.go:81`.\n  - `internal/ui/transcript`: 85, from `coverage.go:17` `const CoverageFloor = 85`.\n"
	linO := "- O: the same two packages as on the Windows host.\n"
	linF := strings.ReplaceAll(winF, "`windows`", "`linux`")
	win := sec("Windows lane host", "windows", winO, winF)
	want := []string{wlrKitWeb, wlrTranscr}
	o, f, err := wlrHostQuotes(win, "windows", head, base, nil)
	if err != nil || !slices.Equal(o, want) || f["internal/testkit/web"] != (wlrFloorQuote{65, 81}) || f["internal/ui/transcript"] != (wlrFloorQuote{85, 17}) {
		t.Fatalf("windows: %v %v %v", o, f, err)
	}
	lin := sec("WSL `Ubuntu-24.04` on the lane machine", "linux", linO, linF)
	if o, _, err := wlrHostQuotes(win+lin, "linux", head, base, want); err != nil || !slices.Equal(o, want) {
		t.Fatalf("linux: %v %v", o, err)
	}
	for name, cc := range map[string]string{
		"linux F(p) only in the windows section": win + sec("WSL `Ubuntu-24.04` on the lane machine", "linux", linO, ""),
		"linux O commands only in windows'":      win + "### WSL `Ubuntu-24.04` on the lane machine, launch 1 (iteration 4), H `" + head + "`\n\n" + linO + linF,
		"linux section on another head":          win + strings.Replace(lin, head+"`", strings.Repeat("c", 40)+"`", 1),
		"linux headings name windows outputs":    win + strings.ReplaceAll(lin, "aaaaaaa linux", "aaaaaaa windows"),
	} {
		if _, _, err := wlrHostQuotes(cc, "linux", head, base, want); err == nil {
			t.Errorf("%s: read as quoted", name)
		}
	}
	if _, _, err := wlrHostQuotes(win+lin, "linux", head, base, nil); err == nil {
		t.Error("linux O inherited with no Windows O for the head: read as quoted")
	}
}

// O maps each changed path to its package, a testdata path to the directory
// holding testdata, and keeps only listed packages.
func TestWlrOMapsTestdataAndDropsUnlisted(t *testing.T) {
	diff := "internal/ui/transcript/reads_test.go\ninternal/testkit/web/testdata/stubdsh/main.go\ndocs/x.md\n"
	list := wlrModule + "/internal/ui/transcript\n" + wlrModule + "/internal/testkit/web\n"
	got := wlrO(diff, list)
	if !slices.Equal(got, []string{wlrKitWeb, wlrTranscr}) {
		t.Fatalf("O = %v", got)
	}
}

func TestE2E_windows_lane_main_repair_recovery_windows_lane_test_repairs_on_main(t *testing.T) {
	var err error
	if wlrKW, err = wlrKeywords(wlrFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := wlrCmd(".", "git", "rev-parse", "--show-toplevel")
	if err != nil {
		t.Fatalf("fail (preflight: git checkout): %v", err)
	}
	wlr = &wlrSuite{t: t, root: filepath.Clean(strings.TrimSpace(root)), wts: map[string]string{}}
	suite := godog.TestSuite{
		Name:                "windows_lane_main_repair_recovery_windows_lane_test_repairs_on_main",
		ScenarioInitializer: InitializeScenario_windows_lane_main_repair_recovery_windows_lane_test_repairs_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{wlrFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Windows lane test repairs scenarios failed")
	}
}

//go:build e2e

package e2e

import (
	"bufio"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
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

// This suite shares the package's memoized gate run (htaGate, --through vet) with
// the Stage 1.1 suite, so one go test of the package runs the 18 vet runs once.

// tsrImplSubject names Stage 2.3's implementation commit; its first parent is the
// stage base commit.
const tsrImplSubject = "[impl] End-to-end test sleeps and releases"

const (
	tsrGoldenFiles   = "testdata/s5_files.golden"
	tsrGoldenBounds  = "testdata/s5_bounds.golden"
	tsrGoldenRewrite = "testdata/s5_rewritten.golden"
	// Stage 2.3's exceptionsBefore: the 101 baseline plus the nosleep directive
	// Stage 2.1 merged before this stage's branch was cut.
	tsrGoldenLedger   = "testdata/exceptions_before_stage_2_3.golden"
	tsrStage12File    = "s510_capture_windows_test.go"
	tsrLiveTailSuffix = "_live_tail_streaming_test.go"
)

// tsrBound is one row of the bounds golden.
type tsrBound struct {
	file, kind, old, new, bound string
}

type tsrState struct {
	root string

	// vet
	gate *htaGateRun

	// race compile
	cmdOut  string
	cmdCode int

	// live tail
	liveTail    string // module-relative, forward slashes
	liveTailSrc []byte
	liveTailRun *htaVetStep

	// diff
	impl, base string
	files      []string
	baseSrc    map[string]string
	headSrc    map[string]string
	diff       map[string]string

	// ledger
	before string
	gateLn string
}

func tsrNorm(s string) string { return strings.Join(strings.Fields(s), "") }

func tsrImplCommit(root string) (string, error) {
	out, code, err := htaGit(root, "log", "-1", "--format=%H", "--fixed-strings", "--grep="+tsrImplSubject, "HEAD")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if code != 0 || sha == "" {
		return "", fmt.Errorf("no commit %q on HEAD (git exit %d): %s", tsrImplSubject, code, out)
	}
	return sha, nil
}

func (s *tsrState) stageCommits() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	s.root = root
	if s.impl, err = tsrImplCommit(root); err != nil {
		return err
	}
	out, code, err := htaGit(root, "rev-parse", "--verify", s.impl+"^1")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the stage commit %s has no parent: %s", s.impl, out)
	}
	s.base = strings.TrimSpace(out)
	return nil
}

func tsrIsS5(file string) bool {
	return strings.HasPrefix(file, "test/e2e/") && strings.HasSuffix(file, "_test.go") && !strings.HasSuffix(file, "/"+tsrStage12File) && file != tsrStage12File
}

// ---------------------------------------------------------------- S5 vet

func (s *tsrState) branchWithHgBuilt() error {
	if err := s.stageCommits(); err != nil {
		return err
	}
	if _, code, err := htaGit(s.root, "merge-base", "--is-ancestor", s.impl, "HEAD"); err != nil || code != 0 {
		return fmt.Errorf("the stage commit %s is not on HEAD (exit %d, %v)", s.impl, code, err)
	}
	if err := tsrRebasedOnMain(s.root); err != nil {
		return err
	}
	_, err := htaBuildGate()
	return err
}

// tsrRebasedOnMain requires the current main (origin/main, else local main) to be
// an ancestor of HEAD, so the vet scenario never runs against a stale base.
func tsrRebasedOnMain(root string) error {
	var mainRef, mainSha string
	for _, ref := range []string{"origin/main", "main"} {
		out, code, err := htaGit(root, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if err != nil {
			return err
		}
		if code == 0 && strings.TrimSpace(out) != "" {
			mainRef, mainSha = ref, strings.TrimSpace(out)
			break
		}
	}
	if mainRef == "" {
		return errors.New("preflight: neither origin/main nor main resolves in this checkout; fetch main (git fetch origin main) before running this scenario")
	}
	_, code, err := htaGit(root, "merge-base", "--is-ancestor", mainSha, "HEAD")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("preflight: the stage branch is not rebased on current main: %s (%s) is not an ancestor of HEAD (exit %d); rebase onto %s", mainRef, mainSha, code, mainRef)
	}
	return nil
}

func (s *tsrState) eighteenVetRuns() error {
	h := &htaState{}
	if err := h.eighteenVetRuns(); err != nil {
		return err
	}
	s.gate = h.gate
	return nil
}

func (s *tsrState) nineStandardRunsPass() error {
	return (&htaState{gate: s.gate}).nineStandardRunsPass()
}

// noS5Finding fails on a QG-4/QG-5 finding in one of the stage's own S5 files, or
// in any other S5 file byte-identical to the stage commit. Another file main added
// or changed after the stage's branch was cut is the closeout stage's residual
// sweep (pin 2).
func (s *tsrState) noS5Finding() error {
	out, code, err := htaGit(s.root, "diff", "--name-only", s.impl, "HEAD", "--", "src/harness/test/e2e/")
	if err != nil || code != 0 {
		return fmt.Errorf("git diff %s HEAD exited %d (%v): %s", s.impl, code, err, out)
	}
	since := map[string]bool{}
	for _, l := range strings.Fields(out) {
		since[strings.TrimPrefix(l, "src/harness/")] = true
	}
	own, err := tsrReadFiles()
	if err != nil {
		return err
	}
	for _, f := range own {
		// An own file renamed since (vbRenamed) stays one of the stage's own.
		delete(since, strings.TrimPrefix(f, "src/harness/"))
		delete(since, vbNow(strings.TrimPrefix(f, "src/harness/")))
	}
	var bad []string
	e2eTool := 0
	for _, st := range s.gate.steps {
		if !st.vettool || filepath.ToSlash(st.module) != "src/harness" {
			continue
		}
		if st.tags == "-tags=e2e" {
			e2eTool++
		}
		for _, f := range st.findings {
			file := tsrModRel(f.file)
			if tsrIsS5(file) && !since[file] && (strings.Contains(f.msg, "(QG-4)") || strings.Contains(f.msg, "(QG-5)")) {
				bad = append(bad, fmt.Sprintf("src/harness/%s:%d (%s): %s", file, f.line, st.tags, f.msg))
			}
		}
	}
	if e2eTool != 1 {
		return fmt.Errorf("%d src/harness -tags=e2e vettool runs, want 1:\n%s", e2eTool, s.gate.output)
	}
	if len(bad) > 0 {
		return fmt.Errorf("QG-4/QG-5 findings remain in the S5 slice:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// tsrModRel is a finding's file relative to src/harness, forward slashes.
func tsrModRel(file string) string {
	file = strings.TrimPrefix(filepath.ToSlash(file), "./")
	if i := strings.Index(file, "src/harness/"); i >= 0 {
		file = file[i+len("src/harness/"):]
	}
	return file
}

// ---------------------------------------------------------------- race compile

var (
	tsrRaceOnce sync.Once
	tsrRaceOut  string
	tsrRaceCode int
	tsrRaceErr  error
)

// tsrRace runs the compile-and-link proof once for the suite: every e2e package
// built with -race under the e2e tag, no test run.
func tsrRace() (string, int, error) {
	tsrRaceOnce.Do(func() {
		mod, err := htaModuleRoot()
		if err != nil {
			tsrRaceErr = err
			return
		}
		tsrRaceOut, tsrRaceCode, tsrRaceErr = htaGo(mod, htaEnv("CGO_ENABLED=1"), "test", "-race", "-tags=e2e", "-run", "^$", "./test/e2e/...")
	})
	return tsrRaceOut, tsrRaceCode, tsrRaceErr
}

func (s *tsrState) convertedFilesAndCC() error {
	mod, err := htaModuleRoot()
	if err != nil {
		return err
	}
	files, err := tsrReadFiles()
	if err != nil {
		return err
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(vbNow(strings.TrimPrefix(f, "src/harness/")))))
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "time.Sleep(") {
			return fmt.Errorf("%s still calls time.Sleep: the converted file is not on this tree", f)
		}
	}
	return htaCCompiler(mod)
}

func (s *tsrState) raceCompileRuns() error {
	var err error
	s.cmdOut, s.cmdCode, err = tsrRace()
	return err
}

func (s *tsrState) everyPackageLinks() error {
	if s.cmdCode != 0 {
		return fmt.Errorf("go test -race -tags=e2e -run '^$' ./test/e2e/... exited %d:\n%s", s.cmdCode, s.cmdOut)
	}
	pkgs := map[string]bool{}
	for _, line := range strings.Split(s.cmdOut, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "FAIL") || strings.Contains(line, "[build failed]") || strings.Contains(line, "[setup failed]") {
			return fmt.Errorf("a package failed to build or link: %s\n%s", line, s.cmdOut)
		}
		f := strings.Fields(line)
		if len(f) >= 2 && (f[0] == "ok" || f[0] == "?") {
			pkgs[f[1]] = true
		}
	}
	files, err := tsrReadFiles()
	if err != nil {
		return err
	}
	for _, f := range files {
		dir := filepath.ToSlash(filepath.Dir(strings.TrimPrefix(f, "src/harness/")))
		found := false
		for p := range pkgs {
			if strings.HasSuffix(p, "/"+dir) {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("package %s of %s was not built and linked:\n%s", dir, f, s.cmdOut)
		}
	}
	return nil
}

// untaggedHelpers runs the plan's default-tag command. It passes when the run
// exits 0, or when Go reports no package because every Go file under test/e2e is
// e2e-tagged (no untagged helper exists to test); any untagged file must then
// have made the run match and pass.
func (s *tsrState) untaggedHelpers() error {
	mod, err := htaModuleRoot()
	if err != nil {
		return err
	}
	out, code, err := htaGo(mod, htaEnv("CGO_ENABLED=1"), "test", "-race", "./test/e2e/...")
	if err != nil {
		return err
	}
	if code == 0 {
		return nil
	}
	if !strings.Contains(out, "matched no packages") {
		return fmt.Errorf("go test -race ./test/e2e/... exited %d:\n%s", code, out)
	}
	var untagged []string
	err = filepath.WalkDir(filepath.Join(mod, "test", "e2e"), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		m := tsrBuildRe.Find(b)
		if m == nil || !regexp.MustCompile(`\be2e\b`).Match(m) || strings.Contains(string(m), "!e2e") {
			untagged = append(untagged, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(untagged) > 0 {
		return fmt.Errorf("go test -race ./test/e2e/... matched no packages, yet these files build without the e2e tag:\n%s", strings.Join(untagged, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- live tail

func (s *tsrState) liveTailFile() error {
	files, err := tsrReadFiles()
	if err != nil {
		return err
	}
	for _, f := range files {
		if strings.HasPrefix(f, "src/harness/test/e2e/harness-DSH-M3/") && strings.HasSuffix(f, tsrLiveTailSuffix) {
			s.liveTail = strings.TrimPrefix(f, "src/harness/")
		}
	}
	if s.liveTail == "" {
		return errors.New("the S5 file list names no harness-DSH-M3 live-tail streaming test")
	}
	mod, err := htaModuleRoot()
	if err != nil {
		return err
	}
	s.liveTailSrc, err = os.ReadFile(filepath.Join(mod, filepath.FromSlash(s.liveTail)))
	return err
}

func (s *tsrState) liveTailVettool() error {
	g := htaGate()
	if g.err != nil {
		return g.err
	}
	if !g.gofmtPassed {
		return fmt.Errorf("gate 1 (gofmt) did not pass, so gate 2 never ran:\n%s", g.output)
	}
	for i := range g.steps {
		st := &g.steps[i]
		if st.vettool && st.tags == "-tags=e2e" && filepath.ToSlash(st.module) == "src/harness" {
			s.liveTailRun = st
		}
	}
	if s.liveTailRun == nil {
		return fmt.Errorf("the gate ran no src/harness -tags=e2e vettool run:\n%s", g.output)
	}
	return nil
}

func (s *tsrState) noQG5ForLiveTail() error {
	for _, f := range s.liveTailRun.findings {
		if tsrModRel(f.file) == s.liveTail && (strings.Contains(f.msg, "(QG-5)") || strings.Contains(f.msg, "(QG-4)")) {
			return fmt.Errorf("src/harness/%s:%d: %s", s.liveTail, f.line, f.msg)
		}
	}
	return nil
}

// cleanupCancelsAndWaits finds, in the function that starts the live handler
// goroutine (go func() { defer close(done); ... }()), a later t.Cleanup whose
// function calls cancel() and selects on <-done and on <-time.After(d).
func (s *tsrState) cleanupCancelsAndWaits() error {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, s.liveTail, s.liveTailSrc, 0)
	if err != nil {
		return err
	}
	var problems []string
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		blk, ok := n.(*ast.BlockStmt)
		if !ok {
			return true
		}
		for i, st := range blk.List {
			if !tsrStartsDoneGoroutine(st) {
				continue
			}
			pos := fset.Position(st.Pos())
			cleanup := false
			for _, later := range blk.List[i+1:] {
				if lit := tsrCleanupLit(later); lit != nil {
					if err := tsrCancelsAndWaits(lit); err != nil {
						problems = append(problems, fmt.Sprintf("%s: %v", pos, err))
					} else {
						cleanup = true
					}
					break
				}
			}
			if !cleanup {
				problems = append(problems, fmt.Sprintf("%s: the done goroutine has no t.Cleanup that cancels and waits", pos))
			}
			found = true
		}
		return true
	})
	if !found {
		return fmt.Errorf("%s starts no go func() { defer close(done); ... }() goroutine", s.liveTail)
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	src := string(s.liveTailSrc)
	if !strings.Contains(src, "ctx, cancel := context.WithCancel(") || !strings.Contains(src, "httptest.NewRequestWithContext(ctx,") {
		return errors.New("the live request is not bound to the cancelled context")
	}
	return nil
}

func tsrStartsDoneGoroutine(st ast.Stmt) bool {
	g, ok := st.(*ast.GoStmt)
	if !ok {
		return false
	}
	lit, ok := g.Call.Fun.(*ast.FuncLit)
	if !ok || len(lit.Body.List) == 0 {
		return false
	}
	d, ok := lit.Body.List[0].(*ast.DeferStmt)
	if !ok {
		return false
	}
	fn, ok := d.Call.Fun.(*ast.Ident)
	if !ok || fn.Name != "close" || len(d.Call.Args) != 1 {
		return false
	}
	arg, ok := d.Call.Args[0].(*ast.Ident)
	return ok && arg.Name == "done"
}

func tsrCleanupLit(st ast.Stmt) *ast.FuncLit {
	es, ok := st.(*ast.ExprStmt)
	if !ok {
		return nil
	}
	call, ok := es.X.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Cleanup" {
		return nil
	}
	lit, _ := call.Args[0].(*ast.FuncLit)
	return lit
}

func tsrCancelsAndWaits(lit *ast.FuncLit) error {
	cancelled, onDone, onDeadline := false, false, false
	for _, st := range lit.Body.List {
		switch st := st.(type) {
		case *ast.ExprStmt:
			if call, ok := st.X.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "cancel" && !onDone {
					cancelled = true
				}
			}
		case *ast.SelectStmt:
			for _, c := range st.Body.List {
				cc, ok := c.(*ast.CommClause)
				if !ok || cc.Comm == nil {
					continue
				}
				es, ok := cc.Comm.(*ast.ExprStmt)
				if !ok {
					continue
				}
				recv, ok := es.X.(*ast.UnaryExpr)
				if !ok || recv.Op != token.ARROW {
					continue
				}
				switch x := recv.X.(type) {
				case *ast.Ident:
					onDone = onDone || x.Name == "done"
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "After" && len(x.Args) == 1 {
						if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "time" {
							onDeadline = true
						}
					}
				}
			}
		}
	}
	switch {
	case !cancelled:
		return errors.New("the t.Cleanup does not call cancel() before waiting")
	case !onDone:
		return errors.New("the t.Cleanup does not wait on <-done")
	case !onDeadline:
		return errors.New("the t.Cleanup's wait on done has no time.After deadline")
	}
	return nil
}

// ---------------------------------------------------------------- no weakening

func tsrReadFiles() ([]string, error) {
	b, err := os.ReadFile(tsrGoldenFiles)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r", ""), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			files = append(files, l)
		}
	}
	return files, nil
}

func tsrReadBounds() ([]tsrBound, error) {
	f, err := os.Open(tsrGoldenBounds)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var rows []tsrBound
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		l := strings.TrimRight(sc.Text(), "\r")
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		p := strings.Split(l, "|")
		if len(p) != 5 {
			return nil, fmt.Errorf("bad bounds row %q", l)
		}
		rows = append(rows, tsrBound{file: "src/harness/test/e2e/" + p[0], kind: p[1], old: p[2], new: p[3], bound: p[4]})
	}
	return rows, sc.Err()
}

// tsrReadRewrites is the rewritten-conditions golden: file, removed line, new line.
func tsrReadRewrites() ([][3]string, error) {
	b, err := os.ReadFile(tsrGoldenRewrite)
	if err != nil {
		return nil, err
	}
	var rows [][3]string
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r", ""), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		p := strings.Split(l, "\t")
		if len(p) != 3 {
			return nil, fmt.Errorf("bad rewrite row %q", l)
		}
		rows = append(rows, [3]string{"src/harness/test/e2e/" + p[0], p[1], p[2]})
	}
	return rows, nil
}

func (s *tsrState) baseAndStageCommits() error {
	return s.stageCommits()
}

func (s *tsrState) s5DiffCompared() error {
	out, code, err := htaGit(s.root, "diff", "--name-only", s.base, s.impl)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("git diff --name-only exited %d: %s", code, out)
	}
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			s.files = append(s.files, l)
		}
	}
	slices.Sort(s.files)
	// The stage head is HEAD: the stage commit plus this branch's later repairs of
	// the same files.
	// A file renamed since (vbRenamed) is read at HEAD by the path HEAD has and
	// diffed with rename detection, so its diff holds only the edits; it stays
	// keyed by the stage's path.
	s.baseSrc, s.headSrc, s.diff = map[string]string{}, map[string]string{}, map[string]string{}
	for _, f := range s.files {
		now := s.atHead(f)
		for rev, m := range map[string]map[string]string{s.base: s.baseSrc, "HEAD": s.headSrc} {
			p := f
			if rev == "HEAD" {
				p = now
			}
			src, code, err := htaGit(s.root, "show", rev+":"+p)
			if err != nil {
				return err
			}
			if code != 0 {
				return fmt.Errorf("git show %s:%s exited %d: %s", rev, p, code, src)
			}
			m[f] = strings.ReplaceAll(src, "\r\n", "\n")
		}
		args := []string{"diff", "-M", "--unified=0", s.base, "HEAD", "--", f}
		if now != f {
			args = append(args, now)
		}
		d, code, err := htaGit(s.root, args...)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("git diff %s exited %d", f, code)
		}
		s.diff[f] = strings.ReplaceAll(d, "\r\n", "\n")
	}
	return nil
}

// atHead is f, a repository path the stage commit names, as HEAD names it: its
// renamed path (vbRenamed) once HEAD holds the rename, else f.
func (s *tsrState) atHead(f string) string {
	rel, ok := strings.CutPrefix(f, "src/harness/")
	if !ok || vbNow(rel) == rel {
		return f
	}
	now := "src/harness/" + vbNow(rel)
	if _, code, err := htaGit(s.root, "cat-file", "-e", "HEAD:"+now); err == nil && code == 0 {
		return now
	}
	return f
}

func (s *tsrState) filesMatchGolden() error {
	want, err := tsrReadFiles()
	if err != nil {
		return err
	}
	slices.Sort(want)
	if !slices.Equal(s.files, want) {
		return fmt.Errorf("the stage changed %v, want the S5 golden %v", s.files, want)
	}
	for _, f := range s.files {
		if !tsrIsS5(strings.TrimPrefix(f, "src/harness/")) {
			return fmt.Errorf("%s is outside slice S5", f)
		}
	}
	return nil
}

var (
	tsrTestFuncRe = regexp.MustCompile(`(?m)^func (Test\w*)\(`)
	tsrAssertRe   = regexp.MustCompile(`\bt\.(Error|Errorf|Fatal|Fatalf|Fail|FailNow)\(|\bfmt\.Errorf\(|\berrors\.New\(`)
	tsrSkipRe     = regexp.MustCompile(`\.(Skip|Skipf|SkipNow)\(`)
	tsrBuildRe    = regexp.MustCompile(`(?m)^//go:build .*$`)
)

func (s *tsrState) noTestOrAssertRemoved() error {
	var bad []string
	for _, f := range s.files {
		base, head := s.baseSrc[f], s.headSrc[f]
		var heads []string
		for _, m := range tsrTestFuncRe.FindAllStringSubmatch(head, -1) {
			heads = append(heads, m[1])
		}
		for _, m := range tsrTestFuncRe.FindAllStringSubmatch(base, -1) {
			if !slices.Contains(heads, m[1]) {
				bad = append(bad, fmt.Sprintf("%s: %s removed", f, m[1]))
			}
		}
		if b, h := len(tsrAssertRe.FindAllString(base, -1)), len(tsrAssertRe.FindAllString(head, -1)); h < b {
			bad = append(bad, fmt.Sprintf("%s: %d assertions at base, %d at the stage commit", f, b, h))
		}
		for _, l := range strings.Split(s.diff[f], "\n") {
			if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++") && tsrSkipRe.MatchString(l) {
				bad = append(bad, fmt.Sprintf("%s: skip added: %s", f, l))
			}
		}
	}
	// Line level: every removed assertion, condition or return line is on the stage
	// commit verbatim (moved), or is a golden rewrite whose new line is there.
	rewrites, err := tsrReadRewrites()
	if err != nil {
		return err
	}
	used := make([]bool, len(rewrites))
	for _, f := range s.files {
		head := tsrNorm(s.headSrc[f])
		for _, l := range strings.Split(s.diff[f], "\n") {
			if !strings.HasPrefix(l, "-") || strings.HasPrefix(l, "---") {
				continue
			}
			line := strings.TrimSpace(l[1:])
			if !tsrAssertRe.MatchString(line) && !strings.HasPrefix(line, "if ") && !strings.HasPrefix(line, "return ") {
				continue
			}
			if strings.Contains(head, tsrNorm(line)) {
				continue
			}
			ok := false
			for i, r := range rewrites {
				if r[0] == f && tsrNorm(r[1]) == tsrNorm(line) && strings.Contains(head, tsrNorm(r[2])) {
					ok, used[i] = true, true
					break
				}
			}
			if !ok {
				bad = append(bad, fmt.Sprintf("%s: check %q removed with no golden rewrite on the stage commit", f, line))
			}
		}
	}
	for i, r := range rewrites {
		if !used[i] {
			bad = append(bad, fmt.Sprintf("golden rewrite %q of %s matches no removed line", r[1], r[0]))
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

func (s *tsrState) noBuildLineChanged() error {
	for _, f := range s.files {
		b, h := tsrBuildRe.FindAllString(s.baseSrc[f], -1), tsrBuildRe.FindAllString(s.headSrc[f], -1)
		if !slices.Equal(b, h) {
			return fmt.Errorf("%s: //go:build lines %q became %q", f, b, h)
		}
		if !slices.Contains(h, "//go:build e2e") {
			return fmt.Errorf("%s: no //go:build e2e line", f)
		}
	}
	return nil
}

// tsrRemovedBounds is every time.Sleep(x) and time.Now().Add(x) argument on a
// removed line of a file's diff.
func tsrRemovedBounds(diff string) []string {
	var out []string
	for _, l := range strings.Split(diff, "\n") {
		if !strings.HasPrefix(l, "-") || strings.HasPrefix(l, "---") {
			continue
		}
		for _, open := range []string{"time.Sleep(", "time.Now().Add("} {
			rest := l
			for {
				i := strings.Index(rest, open)
				if i < 0 {
					break
				}
				rest = rest[i+len(open):]
				depth, j := 1, 0
				for ; j < len(rest) && depth > 0; j++ {
					switch rest[j] {
					case '(':
						depth++
					case ')':
						depth--
					}
				}
				out = append(out, tsrNorm(rest[:j-1]))
			}
		}
	}
	return out
}

// tsrPollInterval is procwait.Interval, the period of procwait.Poll; the bounds
// check reads it from procwait.go so a change there is seen.
var tsrPollInterval time.Duration

var tsrUnits = map[string]time.Duration{
	"Hour": time.Hour, "Minute": time.Minute, "Second": time.Second,
	"Millisecond": time.Millisecond, "Microsecond": time.Microsecond, "Nanosecond": time.Nanosecond,
}

// tsrConst evaluates expr when the whole expression is a constant duration:
// integer literals, time.<Unit>, +, * and parentheses. ok is false for a named
// constant, variable, call or any other operator, whose value the bounds checks
// cannot see; callers must then fail the row or prove it expression-identical.
func tsrConst(expr string) (time.Duration, bool) {
	e, err := parser.ParseExpr(expr)
	if err != nil {
		return 0, false
	}
	d, isDur, ok := tsrEval(e)
	return d, ok && isDur
}

func tsrEval(e ast.Expr) (v time.Duration, isDur, ok bool) {
	switch e := e.(type) {
	case *ast.ParenExpr:
		return tsrEval(e.X)
	case *ast.BasicLit:
		if e.Kind != token.INT {
			return 0, false, false
		}
		n, err := strconv.ParseInt(e.Value, 0, 64)
		return time.Duration(n), false, err == nil
	case *ast.SelectorExpr:
		if x, isIdent := e.X.(*ast.Ident); isIdent && x.Name == "time" {
			if u, known := tsrUnits[e.Sel.Name]; known {
				return u, true, true
			}
		}
	case *ast.BinaryExpr:
		a, ad, aok := tsrEval(e.X)
		b, bd, bok := tsrEval(e.Y)
		if !aok || !bok {
			return 0, false, false
		}
		switch {
		case e.Op == token.ADD && ad == bd:
			return a + b, ad, true
		case e.Op == token.MUL && !(ad && bd):
			return a * b, ad || bd, true
		}
	}
	return 0, false, false
}

// tsrOperandAt reports whether s[i:j] is a whole operand of the fragment s: a
// call argument or the right side of :=, with no operator applied to it.
func tsrOperandAt(s string, i, j int) bool {
	if i <= 0 || j >= len(s) || !strings.ContainsRune("),;", rune(s[j])) {
		return false
	}
	switch s[i-1] {
	case ',':
		return true
	case '(':
		if i < 2 {
			return false
		}
		c := s[i-2]
		return c == '_' || c == ')' || c == ']' || ('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
	case '=':
		return i >= 2 && s[i-2] == ':'
	}
	return false
}

// tsrHasOperand reports whether expr is a whole operand of frag.
func tsrHasOperand(frag, expr string) bool {
	s, e := tsrNorm(frag), tsrNorm(expr)
	if e == "" {
		return false
	}
	for off := 0; ; {
		k := strings.Index(s[off:], e)
		if k < 0 {
			return false
		}
		if i := off + k; tsrOperandAt(s, i, i+len(e)) {
			return true
		}
		off += k + 1
	}
}

// tsrConstOperands is every whole operand of frag that is a constant duration
// containing expr's text.
func tsrConstOperands(frag, expr string) []time.Duration {
	s, e := tsrNorm(frag), tsrNorm(expr)
	var out []time.Duration
	start := 0
	for k := 0; k <= len(s); k++ {
		if k < len(s) && !strings.ContainsRune("(),;{}", rune(s[k])) {
			continue
		}
		if op := s[start:k]; strings.Contains(op, e) && tsrOperandAt(s, start, k) {
			if d, ok := tsrConst(op); ok {
				out = append(out, d)
			}
		}
		start = k + 1
	}
	return out
}

// tsrCallArgs is the top-level arguments of the first call to fn (e.g.
// "time.NewTicker(") in frag, whitespace removed.
func tsrCallArgs(frag, fn string) ([]string, bool) {
	s := tsrNorm(frag)
	i := strings.Index(s, tsrNorm(fn))
	if i < 0 {
		return nil, false
	}
	s = s[i+len(tsrNorm(fn)):]
	var args []string
	depth, start := 1, 0
	for j := 0; j < len(s); j++ {
		switch s[j] {
		case '(', '[', '{':
			depth++
		case ']', '}':
			depth--
		case ',':
			if depth == 1 {
				args, start = append(args, s[start:j]), j+1
			}
		case ')':
			if depth--; depth == 0 {
				return append(args, s[start:j]), true
			}
		}
	}
	return nil, false
}

// tsrWindowHeld checks that a window row's new fragment holds its old bound.
// A constant old bound needs a constant whole operand of new, holding its text,
// at least as long. Any other old bound (a named constant or call) cannot be
// measured, so it is accepted only as expression-identical: the very same
// expression is a whole operand of new.
func tsrWindowHeld(r tsrBound) error {
	o, ok := tsrConst(tsrNorm(r.old))
	if !ok {
		if !tsrHasOperand(r.new, r.old) {
			return fmt.Errorf("window %q is not a constant duration and is not a whole operand of %q (expression-identical)", r.old, r.new)
		}
		return nil
	}
	var n time.Duration = -1
	for _, d := range tsrConstOperands(r.new, r.old) {
		n = max(n, d)
	}
	if n < 0 {
		return fmt.Errorf("window %v has no constant duration operand in %q", o, r.new)
	}
	if n < o {
		return fmt.Errorf("window %v shortened to %v", o, n)
	}
	return nil
}

// tsrTick evaluates a tick row: the replaced sleep and the new check period
// (the ticker's period, or procwait.Interval for procwait.Poll). same is true
// when the ticker's period is the very expression the sleep used, which holds
// the period without evaluating it. Any other row whose sleep or period is not
// a constant duration is an error.
func tsrTick(r tsrBound) (sleep, every time.Duration, same bool, err error) {
	if strings.Contains(r.new, "procwait.Poll(") {
		every = tsrPollInterval
	} else {
		args, ok := tsrCallArgs(r.new, "time.NewTicker(")
		if !ok || len(args) != 1 {
			return 0, 0, false, fmt.Errorf("tick row %q is neither a ticker nor procwait.Poll", r.new)
		}
		if args[0] == tsrNorm(r.old) {
			d, _ := tsrConst(args[0])
			return d, d, true, nil
		}
		if every, ok = tsrConst(args[0]); !ok {
			return 0, 0, false, fmt.Errorf("ticker period %q is not a constant duration nor the sleep's expression %q", args[0], r.old)
		}
	}
	sleep, ok := tsrConst(tsrNorm(r.old))
	if !ok {
		return 0, 0, false, fmt.Errorf("sleep %q is not a constant duration and %q does not reuse it", r.old, r.new)
	}
	if every <= 0 {
		return 0, 0, false, fmt.Errorf("check period %v of %q is not positive", every, r.new)
	}
	return sleep, every, false, nil
}

func tsrReadPollInterval() error {
	mod, err := htaModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(mod, "internal", "testkit", "procwait", "procwait.go"))
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`(?m)^const Interval = (.+)$`).FindSubmatch(b)
	if m == nil {
		return errors.New("procwait.go declares no const Interval")
	}
	v := string(m[1])
	if c := strings.Index(v, "//"); c >= 0 {
		v = v[:c]
	}
	var ok bool
	if tsrPollInterval, ok = tsrConst(strings.TrimSpace(v)); !ok || tsrPollInterval <= 0 {
		return fmt.Errorf("procwait.Interval %q is not a constant duration", m[1])
	}
	return nil
}

func (s *tsrState) boundsKept() error {
	if err := tsrReadPollInterval(); err != nil {
		return err
	}
	rows, err := tsrReadBounds()
	if err != nil {
		return err
	}
	var bad []string
	byFile := map[string][]string{}
	for _, r := range rows {
		byFile[r.file] = append(byFile[r.file], tsrNorm(r.old))
		head, ok := s.headSrc[r.file]
		if !ok {
			bad = append(bad, fmt.Sprintf("bounds row names %s, which the stage did not change", r.file))
			continue
		}
		if !strings.Contains(tsrNorm(head), tsrNorm(r.new)) {
			bad = append(bad, fmt.Sprintf("%s: replacement %q not in the stage commit", r.file, r.new))
		}
		if strings.Contains(tsrNorm(head), "time.Sleep(") {
			bad = append(bad, fmt.Sprintf("%s: still calls time.Sleep", r.file))
		}
		switch r.kind {
		case "window":
			// The same duration expression holds the new window or deadline.
			if !strings.Contains(tsrNorm(r.new), tsrNorm(r.old)) {
				bad = append(bad, fmt.Sprintf("%s: window %q replaced by %q, which does not hold the same bound", r.file, r.old, r.new))
			}
			if err := tsrWindowHeld(r); err != nil {
				bad = append(bad, fmt.Sprintf("%s: %v", r.file, err))
			}
		case "tick":
			// The loop still ends on the same deadline, and is checked at least as often.
			if r.bound == "" || !strings.Contains(tsrNorm(head), tsrNorm(r.bound)) {
				bad = append(bad, fmt.Sprintf("%s: tick %q has no loop bound %q on the stage commit", r.file, r.old, r.bound))
				break
			}
			kept := strings.Contains(tsrNorm(s.baseSrc[r.file]), tsrNorm(r.bound))
			for _, w := range rows {
				if w.file == r.file && w.kind == "window" && tsrNorm(w.new) == tsrNorm(r.bound) {
					kept = true
				}
			}
			if !kept {
				bad = append(bad, fmt.Sprintf("%s: loop bound %q is neither the base file's deadline nor a window row's replacement", r.file, r.bound))
			}
			sleep, every, same, err := tsrTick(r)
			if err != nil {
				bad = append(bad, fmt.Sprintf("%s: %v", r.file, err))
			} else if !same && every > sleep {
				bad = append(bad, fmt.Sprintf("%s: poll interval %v became %v (%q)", r.file, sleep, every, r.new))
			}
		case "signal":
		default:
			bad = append(bad, fmt.Sprintf("%s: unknown kind %q", r.file, r.kind))
		}
	}
	for _, f := range s.files {
		got := tsrRemovedBounds(s.diff[f])
		want := byFile[f]
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			bad = append(bad, fmt.Sprintf("%s: removed bounds %q, golden rows %q", f, got, want))
		}
	}
	// A deadline the stage kept (not removed) is unchanged: every time.Now().Add
	// of the base file is still in the head file.
	addRe := regexp.MustCompile(`time\.Now\(\)\.Add\([^\n]*?\)`)
	for _, f := range s.files {
		for _, d := range addRe.FindAllString(s.baseSrc[f], -1) {
			if !strings.Contains(s.headSrc[f], d) && !slices.Contains(byFile[f], tsrNorm(strings.TrimSuffix(strings.TrimPrefix(d, "time.Now().Add("), ")"))) {
				bad = append(bad, fmt.Sprintf("%s: deadline %s dropped without a bounds row", f, d))
			}
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

// combinedWindows checks the plan's numeric rule, "every new bound is at least
// the replaced sleep plus the existing deadline", for every sleep that paced a
// deadline loop (tick rows). The old loop checked its fact, then the deadline,
// then slept S, so its last check could run as late as D+S. The new loop's last
// check runs as late as D+G:
//   - a ticker loop proved by AST to be the base loop with only the sleep
//     replaced by a wait on the ticker (or a select whose other cases the base
//     loop already had) gets G = the ticker period T;
//   - procwait.Poll returns when its context's deadline passes, and any final
//     look runs at once, so its context C must hold the old deadline D (the
//     window row it replaced) plus the sleep: G = C - D.
//
// Window rows hold the replaced sleep S as a timer or context of the same
// duration, ahead of every kept deadline D, so their total stays S+D; signal
// rows end on the fact itself. Every tick row must have D+G >= D+S.
func (s *tsrState) combinedWindows() error {
	if err := tsrReadPollInterval(); err != nil {
		return err
	}
	rows, err := tsrReadBounds()
	if err != nil {
		return err
	}
	var bad []string
	for _, r := range rows {
		switch r.kind {
		case "window":
			if err := tsrWindowHeld(r); err != nil {
				bad = append(bad, fmt.Sprintf("%s: sleep not held before the kept deadlines: %v", r.file, err))
			}
			continue
		case "tick":
		default:
			continue
		}
		sleep, every, same, err := tsrTick(r)
		if err != nil {
			bad = append(bad, fmt.Sprintf("%s: %v", r.file, err))
			continue
		}
		var grace time.Duration
		how := ""
		if strings.Contains(r.new, "procwait.Poll(") {
			// Poll returns at its context's deadline, so the context must itself
			// hold the old deadline D (the window row it replaced) plus the sleep.
			// Both must be constant durations: an unmeasured D or C fails the row.
			var w *tsrBound
			for i := range rows {
				if rows[i].file == r.file && rows[i].kind == "window" && tsrNorm(rows[i].new) == tsrNorm(r.bound) {
					w = &rows[i]
				}
			}
			if w == nil {
				bad = append(bad, fmt.Sprintf("%s: Poll bound %q replaces no window row's deadline", r.file, r.bound))
				continue
			}
			d, ok := tsrConst(tsrNorm(w.old))
			if !ok {
				bad = append(bad, fmt.Sprintf("%s: Poll's replaced deadline %q is not a constant duration", r.file, w.old))
				continue
			}
			args, ok := tsrCallArgs(r.bound, "context.WithTimeout(")
			var c time.Duration
			if ok && len(args) == 2 {
				c, ok = tsrConst(args[1])
			}
			if !ok || len(args) != 2 {
				bad = append(bad, fmt.Sprintf("%s: Poll bound %q has no constant context.WithTimeout duration", r.file, r.bound))
				continue
			}
			grace = c - d
			how = fmt.Sprintf("procwait.Poll ends at its %v context", c)
		} else {
			m := regexp.MustCompile(`(\w+) := time\.NewTicker\(`).FindStringSubmatch(r.new)
			if m == nil {
				bad = append(bad, fmt.Sprintf("%s: tick row %q is neither a ticker nor procwait.Poll", r.file, r.new))
				continue
			}
			if err := tsrSameLoop(s.baseSrc[r.file], s.headSrc[r.file], r.old, m[1]); err != nil {
				bad = append(bad, fmt.Sprintf("%s: %v", r.file, err))
				continue
			}
			grace = every
			how = "same loop, sleep replaced by <-" + m[1] + ".C"
			if same {
				// The ticker period is the sleep's own expression: G = S exactly.
				continue
			}
		}
		if grace < sleep {
			bad = append(bad, fmt.Sprintf("%s: deadline %q + sleep %v replaced by deadline + %v (%s): the last check now runs up to %v earlier",
				r.file, r.bound, sleep, grace, how, sleep-grace))
		}
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

// tsrSameLoop proves that some loop of base holding time.Sleep(sleepExpr) equals
// the head loop that waits on <-tick.C, once the sleep is read as that wait. A
// head select around the tick wait is accepted only when each of its other
// cases is already in the base loop.
func tsrSameLoop(baseSrc, headSrc, sleepExpr, tick string) error {
	fset := token.NewFileSet()
	bf, err := parser.ParseFile(fset, "base.go", baseSrc, 0)
	if err != nil {
		return err
	}
	hf, err := parser.ParseFile(fset, "head.go", headSrc, 0)
	if err != nil {
		return err
	}
	src := func(n ast.Node) string {
		var b strings.Builder
		_ = format.Node(&b, fset, n)
		return strings.Join(strings.Fields(b.String()), "")
	}
	wait := "<-" + tick + ".C"
	isLoop := func(n ast.Node) bool {
		switch n.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			return true
		}
		return false
	}
	innermost := func(f *ast.File, holds func(ast.Node) bool) []ast.Node {
		var out []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n != nil && isLoop(n) && holds(n) {
				inner := false
				ast.Inspect(n, func(c ast.Node) bool {
					if c != nil && c != n && isLoop(c) && holds(c) {
						inner = true
					}
					return !inner
				})
				if !inner {
					out = append(out, n)
				}
			}
			return true
		})
		return out
	}
	sleepCall := "time.Sleep(" + strings.Join(strings.Fields(sleepExpr), "") + ")"
	bases := innermost(bf, func(n ast.Node) bool { return strings.Contains(src(n), sleepCall) })
	heads := innermost(hf, func(n ast.Node) bool { return strings.Contains(src(n), wait) })
	if len(bases) == 0 || len(heads) == 0 {
		return fmt.Errorf("no base loop with %s or no head loop with %s", sleepCall, wait)
	}
	for _, h := range heads {
		ht := src(h)
		var sel *ast.SelectStmt
		ast.Inspect(h, func(c ast.Node) bool {
			if s, ok := c.(*ast.SelectStmt); ok && strings.Contains(src(s), "case"+wait+":") {
				sel = s
			}
			return sel == nil
		})
		var extra []string
		if sel != nil {
			for _, c := range sel.Body.List {
				if cc, ok := c.(*ast.CommClause); ok && src(cc) != "case"+wait+":" {
					extra = append(extra, src(cc))
				}
			}
			ht = strings.Replace(ht, src(sel), wait, 1)
		}
		for _, b := range bases {
			bt := src(b)
			ok := strings.Replace(bt, sleepCall, wait, 1) == ht
			for _, e := range extra {
				ok = ok && strings.Contains(bt, e)
			}
			if ok {
				return nil
			}
		}
	}
	return fmt.Errorf("the loop waiting on %s is not the base loop with %s replaced", wait, sleepCall)
}

// ---------------------------------------------------------------- ledger

var (
	tsrProbeMu   sync.Mutex
	tsrProbeMemo = map[string]string{}
	tsrLedgerTmp string
	tsrLineRe    = regexp.MustCompile(`^exceptions: \d+ \([^)]*\)$`)
)

// tsrTreeExceptions runs the C2 probe (analyzers.Exceptions, as the vet gate
// prints it) over the three modules of rev, exported by git archive into a temp
// dir that is never committed. rev "" is the worktree itself. Results are
// memoized per rev.
func tsrTreeExceptions(root, rev string) (string, error) {
	return tsrOverlayExceptions(root, rev, nil)
}

// tsrOverlayExceptions is tsrTreeExceptions on rev's tree with HEAD's version of
// each overlay file written over it (or removed, if HEAD no longer has it).
func tsrOverlayExceptions(root, rev string, overlay []string) (string, error) {
	tsrProbeMu.Lock()
	defer tsrProbeMu.Unlock()
	key := rev
	if len(overlay) > 0 {
		key = rev + "+HEAD:" + strings.Join(overlay, ",")
	}
	if l, ok := tsrProbeMemo[key]; ok {
		return l, nil
	}
	tree := root
	if rev != "" {
		name := rev
		if len(overlay) > 0 {
			name = rev + "-stagehead"
		}
		tree = filepath.Join(tsrLedgerTmp, "tree-"+name)
		if err := os.RemoveAll(tree); err != nil {
			return "", err
		}
		if err := os.MkdirAll(tree, 0o755); err != nil {
			return "", err
		}
		tarball := filepath.Join(tsrLedgerTmp, rev+".tar")
		if out, code, err := htaGit(root, "archive", "--format=tar", "-o", tarball, rev, "src/go", "src/sdk", "src/harness"); err != nil || code != 0 {
			return "", fmt.Errorf("git archive %s exited %d (%v): %s", rev, code, err, out)
		}
		tar, err := tsrToolPath("tar")
		if err != nil {
			return "", err
		}
		if out, code, err := htaRun(tree, htaEnv(), tar, "-xf", tarball); err != nil || code != 0 {
			return "", fmt.Errorf("tar -xf exited %d (%v): %s", code, err, out)
		}
		for _, f := range overlay {
			dst := filepath.Join(tree, filepath.FromSlash(f))
			// A file renamed since (vbRenamed) is HEAD's version at its new path.
			if rel, ok := strings.CutPrefix(f, "src/harness/"); ok && vbNow(rel) != rel {
				if _, code, err := htaGit(root, "cat-file", "-e", "HEAD:src/harness/"+vbNow(rel)); err == nil && code == 0 {
					if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
						return "", err
					}
					f = "src/harness/" + vbNow(rel)
					dst = filepath.Join(tree, filepath.FromSlash(f))
				}
			}
			if _, code, err := htaGit(root, "cat-file", "-e", "HEAD:"+f); err != nil {
				return "", err
			} else if code != 0 {
				if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
					return "", err
				}
				continue
			}
			src, code, err := htaGit(root, "show", "HEAD:"+f)
			if err != nil || code != 0 {
				return "", fmt.Errorf("git show HEAD:%s exited %d (%v): %s", f, code, err, src)
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return "", err
			}
			if err := os.WriteFile(dst, []byte(src), 0o644); err != nil {
				return "", err
			}
		}
	}
	probe := filepath.Join(tsrLedgerTmp, "probe.go")
	if err := os.WriteFile(probe, []byte(htaProbeSource), 0o644); err != nil {
		return "", err
	}
	args := []string{"run", probe}
	for _, m := range []string{"go", "sdk", "harness"} {
		args = append(args, filepath.Join(tree, "src", m))
	}
	out, code, err := htaGo(filepath.Join(root, "tools", "harness-gate"), htaEnv(), args...)
	if err != nil || code != 0 {
		return "", fmt.Errorf("the C2 probe on %q exited %d (%v):\n%s", rev, code, err, out)
	}
	line := strings.TrimRight(out, "\r\n")
	tsrProbeMemo[key] = line
	return line, nil
}

// tsrStageS5Files lists the stage's own S5 files (repo-relative, forward
// slashes): the golden list plus every S5 file the stage commit changed.
func (s *tsrState) tsrStageS5Files() ([]string, error) {
	own, err := tsrReadFiles()
	if err != nil {
		return nil, err
	}
	out, code, err := htaGit(s.root, "diff", "--name-only", s.base, s.impl, "--", "src/harness/test/e2e/")
	if err != nil || code != 0 {
		return nil, fmt.Errorf("git diff %s %s exited %d (%v): %s", s.base, s.impl, code, err, out)
	}
	set := map[string]bool{}
	for _, f := range append(own, strings.Fields(out)...) {
		f = filepath.ToSlash(strings.TrimSpace(f))
		if f != "" && tsrIsS5(strings.TrimPrefix(f, "src/harness/")) {
			set[f] = true
		}
	}
	files := make([]string, 0, len(set))
	for f := range set {
		files = append(files, f)
	}
	slices.Sort(files)
	return files, nil
}

func tsrToolPath(name string) (string, error) {
	p, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("fail (preflight: %s): %w", name, err)
	}
	return p, nil
}

func (s *tsrState) exceptionsBefore() error {
	if err := s.stageCommits(); err != nil {
		return err
	}
	b, err := os.ReadFile(tsrGoldenLedger)
	if err != nil {
		return err
	}
	s.before = strings.TrimRight(string(b), "\r\n")
	if !tsrLineRe.MatchString(s.before) {
		return fmt.Errorf("golden %s is %q, not an exceptions: line", tsrGoldenLedger, s.before)
	}
	got, err := tsrTreeExceptions(s.root, s.base)
	if err != nil {
		return err
	}
	if got != s.before {
		return fmt.Errorf("the stage base tree %s prints %q, the Stage Report records %q", s.base, got, s.before)
	}
	return nil
}

// gatePrintsExceptions reads the line the gate prints for the stage head. The
// probe is first shown to print the gate's own line on this worktree (same
// analyzers.Exceptions call); it is then run on the stage head: the stage
// commit's tree with HEAD's versions of the stage's S5 files, so that this
// branch's post-impl repairs are measured while exceptions main added after the
// stage's branch was cut in other files (pin 2: the closeout sweep's) do not
// stand in for the stage's own ledger.
func (s *tsrState) gatePrintsExceptions() error {
	if err := s.stageCommits(); err != nil {
		return err
	}
	g := htaGate()
	if g.err != nil {
		return g.err
	}
	if !tsrLineRe.MatchString(g.exceptions) {
		return fmt.Errorf("the gate printed no exceptions: line (got %q):\n%s", g.exceptions, g.output)
	}
	here, err := tsrTreeExceptions(s.root, "")
	if err != nil {
		return err
	}
	if here != g.exceptions {
		return fmt.Errorf("the probe prints %q on this worktree but the gate printed %q", here, g.exceptions)
	}
	files, err := s.tsrStageS5Files()
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no S5 files for stage commit %s", s.impl)
	}
	if s.gateLn, err = tsrOverlayExceptions(s.root, s.impl, files); err != nil {
		return err
	}
	return nil
}

func (s *tsrState) identicalToBefore() error {
	if s.gateLn != s.before {
		return fmt.Errorf("stage head (%s + HEAD's S5 files) prints %q, want exceptionsBefore %q byte for byte", s.impl, s.gateLn, s.before)
	}
	return nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_test_wait_and_release_repair_end_to_end_test_sleeps_and_releases(ctx *godog.ScenarioContext) {
	s := &tsrState{}

	ctx.Step(`^the stage branch rebased on current main and hg\.exe built from the tree$`, s.branchWithHgBuilt)
	ctx.Step(`^the 18 vet runs execute from src/go, src/sdk and src/harness$`, s.eighteenVetRuns)
	ctx.Step(`^all 9 standard runs exit 0$`, s.nineStandardRunsPass)
	ctx.Step(`^no vettool run reports a QG-4 or QG-5 finding under src/harness/test/e2e/ other than in files owned by Stage 1\.2$`, s.noS5Finding)

	ctx.Step(`^the converted S5 files on this tree and a C compiler for -race$`, s.convertedFilesAndCC)
	ctx.Step(`^go test -race -tags=e2e -run '\^\$' \./test/e2e/\.\.\. runs in src/harness$`, s.raceCompileRuns)
	ctx.Step(`^every e2e package builds and links and the run exits 0$`, s.everyPackageLinks)
	ctx.Step(`^the default-tag go test -race \./test/e2e/\.\.\. passes or finds only e2e-tagged files$`, s.untaggedHelpers)

	ctx.Step(`^the live-tail streaming test file of harness-DSH-M3$`, s.liveTailFile)
	ctx.Step(`^the vettool run with -tags=e2e analyses its package$`, s.liveTailVettool)
	ctx.Step(`^no QG-5 finding is reported for that file$`, s.noQG5ForLiveTail)
	ctx.Step(`^the registered t\.Cleanup both cancels the goroutine's context and waits on its done channel with a deadline$`, s.cleanupCancelsAndWaits)

	ctx.Step(`^the stage base commit and the stage commit$`, s.baseAndStageCommits)
	ctx.Step(`^the diff of the S5 files is compared$`, s.s5DiffCompared)
	ctx.Step(`^the changed files are exactly the committed S5 file list$`, s.filesMatchGolden)
	ctx.Step(`^no Test function or assertion is removed and no t\.Skip is added$`, s.noTestOrAssertRemoved)
	ctx.Step(`^no //go:build line changes$`, s.noBuildLineChanged)
	ctx.Step(`^every replaced sleep and existing deadline keeps a bound at least as long$`, s.boundsKept)
	ctx.Step(`^every new bound is at least the replaced sleep plus the existing deadline$`, s.combinedWindows)

	ctx.Step(`^exceptionsBefore recorded in the Stage Report and reproduced on the stage base tree$`, s.exceptionsBefore)
	ctx.Step(`^the gate prints its exceptions: line on the stage head$`, s.gatePrintsExceptions)
	ctx.Step(`^the line is identical to exceptionsBefore$`, s.identicalToBefore)
}

func TestE2E_test_wait_and_release_repair_end_to_end_test_sleeps_and_releases(t *testing.T) {
	tsrLedgerTmp = t.TempDir()
	if htaTmp == "" {
		htaTmp = t.TempDir()
	}
	// The gate run (shared and memoized) and the -race compile are the long runs;
	// start both now so they overlap. Steps read their memoized results.
	var wg sync.WaitGroup
	wg.Add(2)
	t.Cleanup(wg.Wait)
	go func() { defer wg.Done(); htaGate() }()
	go func() { defer wg.Done(); tsrRace() }()
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_test_wait_and_release_repair_end_to_end_test_sleeps_and_releases,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"test_wait_and_release_repair_end_to_end_test_sleeps_and_releases.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}

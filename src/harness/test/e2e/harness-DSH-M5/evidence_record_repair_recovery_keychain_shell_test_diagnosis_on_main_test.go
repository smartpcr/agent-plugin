//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

// Stage 22.9 (P-252 (9)): the e2e suite of the keychain shell test diagnosis on main.
// Scenarios 1 to 4 run the stage's test at the PR head under go overlays that force each
// failure. Scenario 5 runs it as it is and reads its source beside the merge base's.
// Scenarios 6 and 7 read the PR's block live (P-87 (3)). The command runner, the gh reads
// and the step trace are Stage 22.1's (mcr), the checkout and the runner of a quoted go
// command Stage 22.4's (pts), the overlay writer tcr's.

const (
	kstFeature = "evidence_record_repair_recovery_keychain_shell_test_diagnosis_on_main.feature"
	kstBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-keychain-shell-test-diagnosis-on-main"
	kstE2E     = "src/harness/test/e2e/harness-DSH-M5/evidence_record_repair_recovery_keychain_shell_test_diagnosis_on_main"
	kstHeading = "### Keychain test (P-252)"

	// The PR is merged, so its head is fixed. Scenario 6 holds it to what gh reports.
	kstPR   = 992
	kstHead = "8aeadc301e584feb8ed1722650360dcefa715857"
	// kstSquash is the PR's commit on main. The judges' test reads the changed test there.
	kstSquash = "5ca62deef5f76e807e3a34882169259778c74295"

	kstFile = "src/harness/internal/boot/builtin/release_keychain_test.go"
	kstTest = "TestReleaseKeychainKeyNeverReachesAShellChild"
	kstPkg  = "./internal/boot/builtin/"

	kstOnce  = "GOWORK=off go -C src/harness test -overlay <file> -count=1 -v -run '^" + kstTest + "$' " + kstPkg
	kstThree = "GOWORK=off go -C src/harness test -count=3 -v -run '^" + kstTest + "$' " + kstPkg

	// The key is the test's own constant, no credential.
	kstKey    = "dshtest-keychain-provider-key-7f3a"
	kstCanary = "canary-value"
	kstToken  = "canary-token-value"

	kstSetLeak   = "the output of dsh secret set shows the key"
	kstOutLeak   = "the run's output shows the key"
	kstChildLeak = "the shell child's environment holds the provider key"
	kstStoreLeak = "the store file holds the plaintext key"
	kstNoDump    = "the shell child wrote no environment dump"
	kstBadDump   = "the dump is not an environment listing"

	kstRepaired = "repaired before the search: the 5 s start limit, internal/world/sandbox/launch/host.go:126"
	kstNotSeen  = "cause: not seen in 60 runs"
)

var kst *mcrSuite

// ---- the copies of the test ----

// kstEdit replaces the first text of each pair with the second. Each must be in the
// source once, so a copy never loses its change without a word.
func kstEdit(src string, pairs ...string) (string, error) {
	for i := 0; i < len(pairs); i += 2 {
		if n := strings.Count(src, pairs[i]); n != 1 {
			return "", fmt.Errorf("%s holds %q %d times, want once", kstFile, pairs[i], n)
		}
		src = strings.Replace(src, pairs[i], pairs[i+1], 1)
	}
	return src, nil
}

const (
	kstRead     = "\tgot, dumpErr := os.ReadFile(dump)\n"
	kstOut      = "\tout := h.Stdout.String() + h.Stderr.String()\n"
	kstLeakDump = `"DSHTEST_LEAK=" + key + "-canary-value\n"`
)

func kstDump(content string) []string {
	return []string{kstRead, kstRead + "\tgot, dumpErr = []byte(" + content + "), nil\n"}
}

func kstSpend(stream string) []string {
	return []string{kstOut, "\th." + stream + ".SetLimit(1)\n\t_, _ = h." + stream + ".Write([]byte(\"x\" + key))\n" + kstOut}
}

// kstCopies is what each copy changes. The missing dump's copy has no letter in the plan.
var kstCopies = map[string][]string{
	"missing": {
		"os.ReadFile(dump)", `os.ReadFile(dump + ".never-written")`,
		kstOut, kstOut + "\tout += os.Getenv(\"DSHTEST_TOKEN\")\n",
	},
	"A": kstDump(`"PATH=x\n" + ` + kstLeakDump),
	"B": kstDump(`"DSHTEST_ONLY=canary-value\n"`),
	"C": kstDump(kstLeakDump),
	"D": append(kstDump(kstLeakDump),
		`"--layer", layer, "headless"`, `"--layer", layer + ".missing", "headless"`,
		"\tsetErr := set.Run()\n", "\tsetErr := set.Run()\n\tsetOut.WriteString(key)\n",
		kstOut, kstOut+"\tout += key\n",
		"\tdefer mu.Unlock()\n", "\tdefer mu.Unlock()\n\tbodies = append(bodies, []byte(key))\n"),
	"E": kstSpend("Stdout"),
	"F": kstSpend("Stderr"),
}

// ---- a run of the test ----

type kstRun struct {
	code int
	out  string
}

var (
	kstErrorLine = regexp.MustCompile(`(?m)^ +release_keychain_test\.go:\d+: (.*)$`)
	kstBody      = regexp.MustCompile(`^the body of vendor request \d+ holds the provider key`)
	kstDropped   = regexp.MustCompile(`^the run's (stdout|stderr) is incomplete: ([1-9]\d*) bytes dropped$`)
)

// errs is the first line of each error the test reported, in order.
func (r kstRun) errs() (lines []string) {
	for _, m := range kstErrorLine.FindAllStringSubmatch(r.out, -1) {
		lines = append(lines, m[1])
	}
	return lines
}

// class is P-252 (9)'s class of a failed run: the first that fits any error line.
func (r kstRun) class() string {
	starts := func(parts ...string) func(string) bool {
		return func(l string) bool {
			return slices.ContainsFunc(parts, func(p string) bool { return strings.HasPrefix(l, p) })
		}
	}
	errs := r.errs()
	switch {
	case slices.ContainsFunc(errs, starts(kstSetLeak, kstOutLeak, kstChildLeak, kstStoreLeak)), slices.ContainsFunc(errs, kstBody.MatchString):
		return "leak"
	case slices.ContainsFunc(errs, starts("the run's stdout is incomplete", "the run's stderr is incomplete", "the run's output is incomplete")):
		return "incomplete output"
	case slices.ContainsFunc(errs, starts(kstNoDump)):
		return "no dump"
	case slices.ContainsFunc(errs, starts(kstBadDump)):
		return "bad dump"
	}
	return "other"
}

// reports: the run failed with exactly these error lines, each given by how it starts.
// An error a copy did not put in would mean that the run shows something else.
func (r kstRun) reports(want ...string) error {
	errs := r.errs()
	ok := len(errs) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = strings.HasPrefix(errs[i], want[i])
	}
	if !ok {
		return fmt.Errorf("the error lines are:\n%s\nwant lines that start with:\n%s", strings.Join(errs, "\n"), strings.Join(want, "\n"))
	}
	return nil
}

func (r kstRun) exitsOne() error {
	if r.code != 1 || strings.Count(r.out, "\n--- FAIL: "+kstTest+" (") != 1 {
		return fmt.Errorf("exit code %d with the error lines %q, want 1 and one FAIL line of the test", r.code, r.errs())
	}
	return nil
}

func (r kstRun) lacks(parts ...string) error {
	for _, p := range parts {
		if n := strings.Count(r.out, p); n != 0 {
			return fmt.Errorf("the output holds %q %d times", p, n)
		}
	}
	return nil
}

func (r kstRun) missingDump() error {
	if !strings.Contains(r.out, "<DSHTEST_TOKEN>") {
		return fmt.Errorf("the output does not hold <DSHTEST_TOKEN>; its error lines are %q", r.errs())
	}
	return r.reports(kstNoDump)
}

// showsRequest looks behind the request's own heading: the run's output names the tool
// call too.
func (r kstRun) showsRequest() error {
	_, request, found := strings.Cut(r.out, "the second vendor request:\n")
	if request, _, _ = strings.Cut(request, "\n--- FAIL: "); !found || !strings.Contains(request, "toolu_env") {
		return fmt.Errorf("the output shows the second vendor request: %t, with toolu_env: false", found)
	}
	return nil
}

// incomplete: the one error line is for this stream, and no line of the whole output, an
// error line or not, is for the other.
func (r kstRun) incomplete(stream string) error {
	other := map[string]string{"stdout": "stderr", "stderr": "stdout"}[stream]
	if err := r.lacks("the run's " + other + " is incomplete: "); err != nil {
		return err
	}
	errs := r.errs()
	if len(errs) == 1 {
		if m := kstDropped.FindStringSubmatch(errs[0]); m != nil && m[1] == stream {
			return nil
		}
	}
	return fmt.Errorf("the error lines are %q, want one for bytes dropped from %s", errs, stream)
}

func (r kstRun) passes(n int) error {
	out := "\n" + r.out
	if got := strings.Count(out, "\n--- PASS: "+kstTest+" ("); r.code != 0 || got != n || strings.Contains(r.out, "--- SKIP:") {
		return fmt.Errorf("exit code %d with %d PASS lines, want 0 with %d and no skip; the error lines are %q", r.code, got, n, r.errs())
	}
	return nil
}

// ---- the source of the test ----

// kstCheck is one t.Error or t.Fatal of the test: the condition it stands under, and its
// message up to the first value.
type kstCheck struct{ method, cond, msg string }

func (c kstCheck) fatal() bool { return strings.HasPrefix(c.method, "Fatal") }

type kstStmt struct {
	text   string
	checks []kstCheck
}

// kstSource is the test's body by statement, without comments, each on one line, and
// the file's other functions.
type kstSource struct {
	stmts []kstStmt
	funcs map[string]string
	ends  []string // skips, returns, loops and subtests: what could hide or repeat a run
	layer string
}

func kstParse(src string) (kstSource, error) {
	s := kstSource{funcs: map[string]string{}}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "release_keychain_test.go", src, 0)
	if err != nil {
		return s, err
	}
	text := func(n ast.Node) string {
		var b bytes.Buffer
		err = errors.Join(err, format.Node(&b, fset, n))
		return strings.Join(strings.Fields(b.String()), " ")
	}
	var test *ast.FuncDecl
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok {
			if f.Name.Name == kstTest {
				test = f
			} else {
				s.funcs[f.Name.Name] = text(f)
			}
		}
	}
	if test == nil {
		return s, fmt.Errorf("the file has no %s", kstTest)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && strings.HasPrefix(sel.Sel.Name, "Skip") {
			s.ends = append(s.ends, text(sel))
		}
		return true
	})
	for _, st := range test.Body.List {
		out := kstStmt{text: text(st)}
		var conds []string
		var walk func(ast.Node) bool
		walk = func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit: // the vendor's handler
				return false
			case *ast.ReturnStmt, *ast.ForStmt, *ast.BranchStmt, *ast.LabeledStmt, *ast.DeferStmt:
				if t := text(n); t != "defer mu.Unlock()" {
					s.ends = append(s.ends, t)
				}
			case *ast.RangeStmt:
				if text(n.X) != "bodies" {
					s.ends = append(s.ends, text(n))
				}
			case *ast.BasicLit:
				if n.Kind == token.STRING && strings.Contains(n.Value, "- id: sandbox.local") {
					s.layer, _ = strconv.Unquote(n.Value)
				}
			case *ast.IfStmt:
				cond := text(n.Cond)
				if n.Init != nil {
					ast.Inspect(n.Init, walk)
					cond = text(n.Init) + "; " + cond
				}
				conds = append(conds, cond)
				ast.Inspect(n.Body, walk)
				conds = conds[:len(conds)-1]
				if n.Else != nil {
					conds = append(conds, "not "+cond)
					ast.Inspect(n.Else, walk)
					conds = conds[:len(conds)-1]
				}
				return false
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok || text(sel.X) != "t" {
					return true
				}
				switch sel.Sel.Name {
				case "Error", "Errorf", "Fatal", "Fatalf":
					msg := ""
					if lit, ok := n.Args[0].(*ast.BasicLit); ok {
						msg, _ = strconv.Unquote(lit.Value)
						if i := strings.IndexAny(msg, "%:\n"); i >= 0 {
							msg = msg[:i]
						}
					}
					out.checks = append(out.checks, kstCheck{sel.Sel.Name, strings.Join(conds, " && "), msg})
				case "Run", "FailNow", "Parallel":
					s.ends = append(s.ends, text(n))
				}
			}
			return true
		}
		ast.Inspect(st, walk)
		s.stmts = append(s.stmts, out)
	}
	return s, err
}

func (s kstSource) checks() (all []kstCheck) {
	for _, st := range s.stmts {
		all = append(all, st.checks...)
	}
	return all
}

// after finds the one statement that starts with start and returns the conditions of the
// t.Errorf checks up to the first t.Fatal after it, that one, and the checks behind it.
func (s kstSource) after(start string) (soft []string, fatal kstCheck, rest []kstCheck, err error) {
	at := -1
	for i, st := range s.stmts {
		if strings.HasPrefix(st.text, start) {
			if at >= 0 {
				return nil, fatal, nil, fmt.Errorf("two statements start with %q", start)
			}
			at = i
		}
	}
	if at < 0 {
		return nil, fatal, nil, fmt.Errorf("no statement of the test starts with %q", start)
	}
	for _, st := range s.stmts[at+1:] {
		for _, c := range st.checks {
			switch {
			case fatal != kstCheck{}:
				rest = append(rest, c)
			case c.fatal():
				fatal = c
			case c.method == "Errorf":
				soft = append(soft, c.cond)
			}
		}
	}
	return soft, fatal, rest, nil
}

func (s kstSource) leaksFirst() error {
	soft, fatal, _, err := s.after("h, err := launcher.Run(")
	if err != nil {
		return err
	}
	if fatal.cond != "err != nil" {
		return fmt.Errorf("the first t.Fatalf after launcher.Run is for %q, want the launcher's error", fatal.cond)
	}
	if !slices.ContainsFunc(s.stmts, func(st kstStmt) bool { return strings.HasPrefix(st.text, "for i, body := range bodies { if ") }) {
		return errors.New("no statement of the test checks each request body")
	}
	return sabSame("the checks between launcher.Run and the first t.Fatalf", soft,
		"strings.Contains(out, key)",
		"dumpErr == nil && bytes.Contains(got, []byte(key))",
		"bytes.Contains(body, []byte(key))",
		"n := h.Stdout.Dropped(); n != 0",
		"n := h.Stderr.Dropped(); n != 0",
		"err != nil && !errors.Is(err, launcher.ErrTimeout)")
}

func (s kstSource) othersAfter() error {
	_, _, rest, err := s.after("h, err := launcher.Run(")
	if err != nil {
		return err
	}
	var conds []string
	for _, c := range rest {
		conds = append(conds, c.method+" if "+c.cond)
	}
	return sabSame("the checks after the first t.Fatalf", conds,
		"Fatalf if code := h.Process.ExitCode(); code != 0",
		"Fatalf if len(calls) != 2 || calls[0] != want || calls[1] != want",
		`Errorf if !bytes.Contains(bodies[1], []byte("toolu_env"))`,
		"Fatalf if dumpErr != nil",
		`Fatalf if !bytes.Contains(bytes.ToUpper(got), []byte("PATH="))`)
}

func (s kstSource) setChecked() error {
	soft, fatal, _, err := s.after("setErr := set.Run()")
	if err == nil && fatal.cond != "setErr != nil" {
		err = fmt.Errorf("the first t.Fatalf after dsh secret set is for %q, want its error", fatal.cond)
	}
	return errors.Join(err, sabSame("the checks between dsh secret set and that t.Fatalf", soft, "strings.Contains(setOut.String(), key)"))
}

// keeps: every check of base is in s. The stage gave two errors names of their own and
// made the check of the dump depend on its read, so those are read as base wrote them.
func (s kstSource) keeps(base kstSource) error {
	for _, st := range []string{"setErr := set.Run()", "got, dumpErr := os.ReadFile(dump)"} {
		if _, _, _, err := s.after(st); err != nil {
			return err
		}
	}
	same := strings.NewReplacer("err := set.Run(); ", "", "dumpErr == nil && ", "", "setErr", "err", "dumpErr", "err")
	have := map[kstCheck]int{}
	for _, c := range s.checks() {
		c.cond = same.Replace(c.cond)
		have[c]++
	}
	var errs []error
	checks := base.checks()
	if len(checks) == 0 {
		errs = append(errs, errors.New("the test at the merge base has no check"))
	}
	for _, c := range checks {
		c.cond = same.Replace(c.cond)
		if have[c]--; have[c] < 0 {
			errs = append(errs, fmt.Errorf("the check t.%s(%q) if %s is gone", c.method, c.msg, c.cond))
		}
	}
	for name, f := range base.funcs {
		if s.funcs[name] != f {
			errs = append(errs, fmt.Errorf("the function %s changed", name))
		}
	}
	return errors.Join(errs...)
}

func (s kstSource) startLimit() error {
	const want = "    - id: sandbox.local\n      name: sandbox.local\n      config:\n        canaryDir: %[2]s\n        launchTimeout: 60000000000\n    - id: "
	if strings.Count(s.layer, want) != 1 || strings.Count(s.layer, "launchTimeout:") != 1 {
		return fmt.Errorf("the test's layer does not give sandbox.local, and it alone, launchTimeout: 60000000000:\n%s", s.layer)
	}
	return nil
}

// runsOnce: nothing ends the test early without a failure, and nothing runs dsh again.
func (s kstSource) runsOnce() error {
	if len(s.ends) > 0 {
		return fmt.Errorf("the test holds:\n%s", strings.Join(s.ends, "\n"))
	}
	runs := 0
	for _, st := range s.stmts {
		runs += strings.Count(st.text, "launcher.Run(") + strings.Count(st.text, "set.Run()")
	}
	if runs != 2 {
		return fmt.Errorf("the test runs dsh %d times, want twice: secret set and headless", runs)
	}
	return nil
}

// ---- the block ----

type kstLaunch struct {
	n, passed, failed int
	commit            string
}

type kstBlock struct {
	lines    []string
	launches []kstLaunch
	causes   []string
}

var (
	kstRow     = regexp.MustCompile("^\\| (\\d+) \\| `([0-9a-f]{40})` \\| (\\d+) \\| (\\d+) \\| `[^`/\\\\]+\\.log` \\| `[0-9a-f]{64}` \\|$")
	kstListing = regexp.MustCompile("^[\\s>|*`-]*[A-Za-z_][A-Za-z0-9_().%-]*=\\S")
)

// kstReadBlock reads the one block, which ends at the next heading. A table row of another
// form is an error, so a launch cannot go unread.
func kstReadBlock(desc string) (kstBlock, error) {
	var b kstBlock
	in, found := false, 0
	for _, l := range strings.Split(desc, "\n") {
		if mcrHeadRe.MatchString(l) {
			if in = l == kstHeading; in {
				found++
			}
			continue
		}
		if !in {
			continue
		}
		b.lines = append(b.lines, l)
		if strings.Contains(l, "cause:") {
			b.causes = append(b.causes, l)
		}
		if !strings.HasPrefix(l, "|") || l == "| Launch | Commit | Passed | Failed | Log | SHA-256 |" || l == "|---|---|---|---|---|---|" {
			continue
		}
		m := kstRow.FindStringSubmatch(l)
		if m == nil {
			return b, fmt.Errorf("the block has the table row %q, which names no launch with its commit, counts, log and SHA-256", l)
		}
		n, err1 := strconv.Atoi(m[1])
		passed, err2 := strconv.Atoi(m[3])
		failed, err3 := strconv.Atoi(m[4])
		if err := errors.Join(err1, err2, err3); err != nil {
			return b, err
		}
		b.launches = append(b.launches, kstLaunch{n, passed, failed, m[2]})
	}
	if found != 1 {
		return b, fmt.Errorf("the PR description has %d %q blocks, want one", found, kstHeading)
	}
	return b, nil
}

func (b kstBlock) holdsOnce(line string) error {
	n := 0
	for _, l := range b.lines {
		if l == line {
			n++
		}
	}
	if n != 1 {
		return fmt.Errorf("the block holds the line %q %d times, want once", line, n)
	}
	return nil
}

func (b kstBlock) bounded() error {
	if n := len(b.launches); n < 1 || n > 3 {
		return fmt.Errorf("the block names %d launches, want one to three", n)
	}
	for i, l := range b.launches {
		if l.n != i+1 || l.passed+l.failed != 60 {
			return fmt.Errorf("row %d is launch %d with %d passed and %d failed runs, want launch %d with 60 runs", i+1, l.n, l.passed, l.failed, i+1)
		}
	}
	return nil
}

func (b kstBlock) allPass() error {
	for _, l := range b.launches {
		if l.failed != 0 || l.passed != 60 {
			return fmt.Errorf("launch %d has %d passed and %d failed runs, want 60 and 0", l.n, l.passed, l.failed)
		}
	}
	return nil
}

// cause holds the block to the one row of P-252 (9)'s table for a search without a failed
// run: launch 1, all 60 passed. No row launches again after that.
func (b kstBlock) cause() error {
	if err := errors.Join(b.bounded(), b.allPass()); err != nil {
		return err
	}
	if n := len(b.launches); n != 1 {
		return fmt.Errorf("the block names %d launches, but the table ends the search after a first one that passed 60 times", n)
	}
	return sabSame(`the "cause:" lines`, b.causes, kstNotSeen)
}

func (b kstBlock) noFailedRun() error {
	return errors.Join(b.allPass(), b.holdsOnce("Failed runs: none."))
}

func (b kstBlock) says(words ...string) error {
	text := strings.ToLower(strings.Join(b.lines, "\n"))
	for _, w := range words {
		if strings.Contains(text, w) {
			return fmt.Errorf("the block says %q", w)
		}
	}
	return nil
}

func (b kstBlock) noSecret() error {
	for i, l := range b.lines {
		if kstListing.MatchString(l) || strings.Contains(l, kstKey) {
			return fmt.Errorf("line %d of the block lists a variable or holds the provider key", i+1)
		}
	}
	return nil
}

// ---- the steps ----

type kstWorld struct {
	s   *mcrSuite
	pts *ptsWorld
	dir string

	overlays map[string]string // by copy
	runs     map[string]kstRun

	names      string
	head, base kstSource
	block      kstBlock
}

// haveHead has the PR's head in this clone: the squash merge leaves it off main.
func (w *kstWorld) haveHead() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", kstHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", kstPR))
	}
	return err
}

func (w *kstWorld) checkout() (err error) {
	if err := w.haveHead(); err != nil {
		return err
	}
	w.dir, err = w.pts.checkout(kstHead)
	return err
}

// copy writes a changed copy of the test and its overlay file outside the checkout.
// tcrOverlay fails when go does not read the overlay.
func (w *kstWorld) copy(name string) error {
	src, err := w.s.git("show", kstHead+":"+kstFile)
	if err != nil {
		return err
	}
	if src, err = kstEdit(src, kstCopies[name]...); err != nil {
		return err
	}
	tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
	if err != nil {
		return err
	}
	w.overlays[name], err = tcrOverlay(filepath.Join(w.dir, "src", "harness"), kstPkg, filepath.Join(w.dir, filepath.FromSlash(kstFile)), src, tmp)
	return err
}

func (w *kstWorld) copies(name string) func() error {
	return func() error { return w.copy(name) }
}

// runCopies runs the copies side by side: each has its own overlay file, and the test its own temporary
// directory, server and keychain. One after the other, the suite outlasts go test's default limit.
func (w *kstWorld) runCopies(env ...string) error {
	names := slices.Sorted(maps.Keys(w.overlays))
	runs, errs := make([]mcrRun, len(names)), make([]error, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() { runs[i], errs[i] = w.pts.run(w.dir, kstOnce, w.overlays[name], env...) })
	}
	wg.Wait()
	for i, name := range names {
		w.runs[name] = kstRun{runs[i].code, runs[i].out}
	}
	return errors.Join(errs...)
}

// each judges every run of the scenario; w.of judges one.
func (w *kstWorld) each(judge func(kstRun) error) func() error {
	return func() error {
		if len(w.runs) == 0 {
			return errors.New("no run to judge")
		}
		var errs []error
		for _, name := range slices.Sorted(maps.Keys(w.runs)) {
			if err := judge(w.runs[name]); err != nil {
				errs = append(errs, fmt.Errorf("copy %s: %w", name, err))
			}
		}
		return errors.Join(errs...)
	}
}

func (w *kstWorld) of(name string, judge func(kstRun) error) func() error {
	return func() error {
		r, ok := w.runs[name]
		if !ok {
			return fmt.Errorf("no run of copy %s", name)
		}
		return judge(r)
	}
}

func (w *kstWorld) mainFetched() error {
	// With s.head set, Stage 22.1's step only fetches origin/main.
	w.s.head = kstHead
	return (&mcrRepair{s: w.s}).fetched()
}

func (w *kstWorld) runThree() error {
	r, err := w.pts.run(w.dir, kstThree, "")
	w.runs["head"] = kstRun{r.code, r.out}
	return err
}

func (w *kstWorld) runNames() (err error) {
	w.names, err = w.s.must(w.dir, "git", "diff", "--name-only", "origin/main...HEAD", "--", ".", ":(exclude)"+kstE2E+"*")
	return err
}

func (w *kstWorld) readTest() error {
	src, err := os.ReadFile(filepath.Join(w.dir, filepath.FromSlash(kstFile)))
	if err != nil {
		return err
	}
	w.head, err = kstParse(string(src))
	return err
}

func (w *kstWorld) readBoth() error {
	if err := w.readTest(); err != nil {
		return err
	}
	base, err := w.s.must(w.dir, "git", "merge-base", "origin/main", "HEAD")
	if err != nil {
		return err
	}
	src, err := w.s.git("show", strings.TrimSpace(base)+":"+kstFile)
	if err != nil {
		return err
	}
	w.base, err = kstParse(src)
	return err
}

func (w *kstWorld) onePath() error {
	return sabSame("the paths", strings.Split(strings.TrimSpace(w.names), "\n"), kstFile)
}

func (w *kstWorld) worldUntouched() error {
	out, err := w.s.must(w.dir, "git", "diff", "--no-ext-diff", "--no-color", "origin/main...HEAD", "--", "src/harness/internal/world")
	if err == nil && out != "" {
		err = fmt.Errorf("the diff prints:\n%s", out)
	}
	return err
}

// livePR finds the stage's one PR on GitHub and holds the pinned head to it.
func (w *kstWorld) livePR() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", kstBranch, "--state", "all", "--json", "number,headRefOid")
	if err != nil {
		return err
	}
	var prs []struct {
		Number     int    `json:"number"`
		HeadRefOid string `json:"headRefOid"`
	}
	if err := json.Unmarshal([]byte(out), &prs); err != nil {
		return fmt.Errorf("gh pr list: %w", err)
	}
	if len(prs) != 1 || prs[0].Number != kstPR || prs[0].HeadRefOid != kstHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s that the other scenarios check out", kstBranch, prs, kstPR, kstHead)
	}
	w.s.pr = kstPR
	return w.haveHead()
}

func (w *kstWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	w.block, err = kstReadBlock(desc)
	return err
}

func (w *kstWorld) launchesOnHead() error {
	want, err := w.s.git("rev-parse", "--verify", kstHead+":"+kstFile)
	if err != nil {
		return err
	}
	for _, l := range w.block.launches {
		if _, err := w.s.git("merge-base", "--is-ancestor", l.commit, kstHead); err != nil {
			return err
		}
		got, err := w.s.git("rev-parse", "--verify", l.commit+":"+kstFile)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("launch %d ran the test %s, the PR head holds %s", l.n, strings.TrimSpace(got), strings.TrimSpace(want))
		}
	}
	return nil
}

func InitializeScenario_evidence_record_repair_recovery_keychain_shell_test_diagnosis_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, kst.kw)
	step := func(text string, fn any) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &kstWorld{s: kst, pts: &ptsWorld{s: kst}, overlays: map[string]string{}, runs: map[string]kstRun{}}
	clean := func(parts ...string) func(kstRun) error {
		return func(r kstRun) error { return r.lacks(append(parts, kstKey)...) }
	}
	class := func(want string) func(kstRun) error {
		return func(r kstRun) error {
			if got := r.class(); got != want {
				return fmt.Errorf("the class is %q, want %q; the error lines are %q", got, want, r.errs())
			}
			return nil
		}
	}
	reports := func(want ...string) func(kstRun) error {
		return func(r kstRun) error { return r.reports(want...) }
	}

	step("a clean checkout of this stage's PR head", w.checkout)
	step("<the test command> runs there once with each copy", func() error { return w.runCopies() })
	step("every run exits 1", w.each(kstRun.exitsOne))
	step(`no output holds the provider key or "canary-value"`, w.each(clean(kstCanary)))

	step("a copy of <keychain test> that reads its dump from a path no process writes and adds the value of DSHTEST_TOKEN to out", w.copies("missing"))
	step(`<the test command> runs there with that copy and "DSHTEST_TOKEN=`+kstToken+`"`, func() error { return w.runCopies("DSHTEST_TOKEN=" + kstToken) })
	step("it exits 1", w.of("missing", kstRun.exitsOne))
	step(`its output holds "`+kstNoDump+`" and "<DSHTEST_TOKEN>"`, w.of("missing", kstRun.missingDump))
	step(`the second vendor request it shows holds "toolu_env"`, w.of("missing", kstRun.showsRequest))
	step(`it holds neither the provider key nor "`+kstToken+`"`, w.of("missing", clean(kstToken)))

	step(`copy A, whose dump is a "PATH=x" line and a line "DSHTEST_LEAK=" with the provider key and "-canary-value"`, w.copies("A"))
	step(`copy B, whose dump is the one line "DSHTEST_ONLY=canary-value"`, w.copies("B"))
	step(`A's one error line holds "`+kstChildLeak+`" and "DSHTEST_LEAK"`, w.of("A", reports(kstChildLeak+": in DSHTEST_LEAK")))
	step(`B's one error line holds "`+kstBadDump+`"`, w.of("B", reports(kstBadDump)))

	step(`copy C, whose dump is the one line "DSHTEST_LEAK=" with the provider key and "-canary-value"`, w.copies("C"))
	step("copy D, with the same dump, a layer file that does not exist, and the provider key in the output of dsh secret set, in out and in one more request body", w.copies("D"))
	step(`C's error lines are "`+kstChildLeak+`" with "DSHTEST_LEAK", then "`+kstBadDump+`"`, w.of("C", reports(kstChildLeak+": in DSHTEST_LEAK", kstBadDump)))
	step(`D's error lines are the four leak lines, for the output of dsh secret set, the run's output, the child's environment and a vendor request body, then one that starts with "exit "`,
		w.of("D", reports(kstSetLeak, kstOutLeak, kstChildLeak, "the body of vendor request 1 holds the provider key", "exit ")))
	step(`P-252 (9) gives every run the class "leak"`, w.each(class("leak")))

	step(`copy E, which spends the limit of h.Stdout directly before out is built and then writes "x" and the provider key to it`, w.copies("E"))
	step("copy F, which does the same to h.Stderr", w.copies("F"))
	step(`E's one error line is "the run's stdout is incomplete: <n> bytes dropped", n being above 0, and its output holds "the run's stderr is incomplete: " nowhere`, w.of("E", func(r kstRun) error { return r.incomplete("stdout") }))
	step(`F's one error line is "the run's stderr is incomplete: <n> bytes dropped", n being above 0, and its output holds "the run's stdout is incomplete: " nowhere`, w.of("F", func(r kstRun) error { return r.incomplete("stderr") }))
	step(`no output holds "`+kstOutLeak+`" or the provider key`, w.each(clean(kstOutLeak)))
	step(`P-252 (9) gives every run the class "incomplete output"`, w.each(class("incomplete output")))

	step("origin/main is fetched", w.mainFetched)
	step(`"`+kstThree+`" runs there`, w.runThree)
	step(`"git diff --name-only origin/main...HEAD" runs there, leaving out this stage's e2e files`, w.runNames)
	step("<keychain test> is read there and at the merge base", w.readBoth)
	step(`the test command exits 0 with three "--- PASS: " lines and no "--- SKIP: " line`, w.of("head", func(r kstRun) error { return r.passes(3) }))
	step("the only path is <keychain test>", w.onePath)
	step("every check of the merge base is still there", func() error { return w.head.keeps(w.base) })
	step("between launcher.Run and the first t.Fatalf after it, which is for the launcher's error, stand the t.Errorf checks of out, the dump and each request body for the key, of both Dropped counts and of the launcher's error for completeness, and no other",
		func() error { return w.head.leaksFirst() })
	step("the checks of the exit code, the vendor calls and the dump's format come after that t.Fatalf", func() error { return w.head.othersAfter() })
	step("the check of the output of dsh secret set comes before that command's error is looked at", func() error { return w.head.setChecked() })
	step(`the test's layer has "launchTimeout: 60000000000" for sandbox.local`, func() error { return w.head.startLimit() })
	step(`"git diff origin/main...HEAD -- src/harness/internal/world" prints nothing there`, w.worldUntouched)

	step("this stage's PR, read live, whose head is the one the other scenarios check out", w.livePR)
	step("its Keychain test (P-252) block is read", w.readBlock)
	step(`it holds the line "`+kstRepaired+`" once`, func() error { return w.block.holdsOnce(kstRepaired) })
	step("it names one to three launches, each with its commit, a passed and a failed count that add up to 60, and its log's name and SHA-256", func() error { return w.block.bounded() })
	step("each launch's commit is an ancestor of the PR head and holds the PR head's <keychain test>", w.launchesOnHead)
	step(`it holds one "cause:" line, the one P-252 (9)'s table gives for the number and the result of the last launch`, func() error { return w.block.cause() })
	step(`with "`+kstNotSeen+`" the last launch has 60 passes`, func() error { return w.block.allPass() })
	step("it lists no failed run, as the failed counts say", func() error { return w.block.noFailedRun() })
	step(`it says none of "log incomplete", "search interrupted", "no launch after it" and "plan gap raised"`, func() error {
		return w.block.says("log incomplete", "search interrupted", "no launch after it", "plan gap raised")
	})
	step(`it holds no "<NAME>=<value>" listing of an environment and no provider key`, func() error { return w.block.noSecret() })

	step(`the block's launches and its "cause:" line are compared with P-252 (9)'s table`, func() error { return w.block.cause() })
	step(`case (d) holds: no run failed, and the line does not hold "not established"`, func() error {
		return errors.Join(w.block.noFailedRun(), w.block.says("not established"))
	})
	step("cases (a), (b) and (c) do not: the block shows no leak, no plan gap, no failed run and no interrupted search", func() error {
		return w.block.says("leak", "plan gap", "interrupted")
	})
	step("the test at the PR head has no t.Skip and no retry", func() error {
		if err := w.readTest(); err != nil {
			return err
		}
		return w.head.runsOnce()
	})
}

func TestE2E_evidence_record_repair_recovery_keychain_shell_test_diagnosis_on_main(t *testing.T) {
	kw, err := mcrKeywords(kstFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	kst = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                "evidence_record_repair_recovery_keychain_shell_test_diagnosis_on_main",
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_keychain_shell_test_diagnosis_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"evidence_record_repair_recovery_keychain_shell_test_diagnosis_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the keychain shell test diagnosis scenarios failed")
	}
}

// ---- the judges refuse what they must ----

func TestKstARunThatHidesALeakIsRefused(t *testing.T) {
	run := func(code int, errs ...string) kstRun {
		out := "=== RUN   " + kstTest + "\n"
		for _, e := range errs {
			out += "    release_keychain_test.go:200: " + e + "\n"
		}
		return kstRun{code, out + "--- FAIL: " + kstTest + " (1.00s)\nFAIL\n"}
	}
	child := kstChildLeak + ": in DSHTEST_LEAK"
	for name, c := range map[string]struct {
		r    kstRun
		want string
	}{
		"a leak before another failure": {run(1, child, kstBadDump+": 9 bytes, 1 lines"), "leak"},
		"a leak after another failure":  {run(1, "exit 78:", "the body of vendor request 2 holds the provider key:"), "leak"},
		"the store's leak":              {run(1, kstStoreLeak), "leak"},
		"a leak with dropped output":    {run(1, "the run's stdout is incomplete: 3 bytes dropped", kstOutLeak+":"), "leak"},
		"dropped output and no dump":    {run(1, "the run's stderr is incomplete: 3 bytes dropped", kstNoDump+": x"), "incomplete output"},
		"no dump":                       {run(1, kstNoDump+": x"), "no dump"},
		"a bad dump":                    {run(1, kstBadDump+": 9 bytes, 1 lines"), "bad dump"},
		"the key where it belongs":      {run(1, `vendor calls = ["POST /v1/messages key=<key>"], want two`), "other"},
	} {
		if got := c.r.class(); got != c.want {
			t.Errorf("%s: class %q, want %q", name, got, c.want)
		}
	}

	leak := func(r kstRun) error { return r.reports(child, kstBadDump) }
	shown := run(1, kstNoDump+": x\n        toolu_env <DSHTEST_TOKEN>\n        the second vendor request:\n        {\"tool_use_id\":\"toolu_env\"}")
	if err := errors.Join(shown.missingDump(), shown.showsRequest(), leak(run(1, child, kstBadDump)), run(1, "the run's stdout is incomplete: 35 bytes dropped").incomplete("stdout")); err != nil {
		t.Fatalf("the runs P-252 (9) asks for: %v", err)
	}
	for name, err := range map[string]error{
		"a run that passed":                 run(0).exitsOne(),
		"a build that failed":               kstRun{1, "FAIL\tx [build failed]\n"}.exitsOne(),
		"the leak after the format":         leak(run(1, kstBadDump, child)),
		"the leak not reported":             leak(run(1, kstBadDump)),
		"an error nobody put in":            leak(run(1, child, kstBadDump, "exit 1:")),
		"no byte dropped":                   run(1, "the run's stdout is incomplete: 0 bytes dropped").incomplete("stdout"),
		"the other stream":                  run(1, "the run's stderr is incomplete: 3 bytes dropped").incomplete("stdout"),
		"the other stream below the error":  run(1, "the run's stdout is incomplete: 3 bytes dropped\n        the run's stderr is incomplete: 3 bytes dropped").incomplete("stdout"),
		"the other stream outside an error": kstRun{1, "the run's stdout is incomplete: 3 bytes dropped\n" + run(1, "the run's stderr is incomplete: 3 bytes dropped").out}.incomplete("stderr"),
		"the request without the result":    run(1, kstNoDump+": x\n        toolu_env\n        the second vendor request:\n        {}").showsRequest(),
		"the token printed as it is":        run(1, kstNoDump+": x").missingDump(),
		"a value printed below the error":   run(1, child+"\n        DSHTEST_LEAK=<key>-canary-value").lacks(kstCanary),
		"a skipped pass":                    kstRun{0, "--- PASS: " + kstTest + " (1s)\n--- SKIP: x (0s)\n"}.passes(1),
		"two passes for three":              kstRun{0, strings.Repeat("--- PASS: "+kstTest+" (1s)\n", 2)}.passes(3),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestKstATestThatChecksLessIsRefused(t *testing.T) {
	show := func(rev string) string {
		src, err := exec.Command("git", "show", rev+":"+kstFile).Output()
		if err != nil {
			t.Fatalf("git show %s: %v", rev, err)
		}
		return string(src)
	}
	good := show(kstSquash)
	base, err := kstParse(show(kstSquash + "^"))
	if err != nil {
		t.Fatal(err)
	}
	judge := func(src string) error {
		s, err := kstParse(src)
		if err != nil {
			return err
		}
		return errors.Join(s.keeps(base), s.leaksFirst(), s.othersAfter(), s.setChecked(), s.startLimit(), s.runsOnce())
	}
	if err := judge(good); err != nil {
		t.Fatalf("the stage's change: %v", err)
	}
	const (
		run      = "\th, err := launcher.Run("
		launcher = "\tif err != nil {\n\t\tt.Fatalf(\"%v\\n%s\", err, scrub(key, out))\n\t}\n"
		format   = "\tif !bytes.Contains(bytes.ToUpper(got), []byte(\"PATH=\")) {"
	)
	for name, swap := range map[string][]string{
		"the launcher's error before the leaks": {launcher, "", "\tmu.Lock()\n\tdefer mu.Unlock()\n", launcher + "\tmu.Lock()\n\tdefer mu.Unlock()\n"},
		"a leak check that ends the test":       {"t.Errorf(\"the run's output shows", "t.Fatalf(\"the run's output shows"},
		"a leak check only logged":              {"t.Errorf(\"the body of vendor", "t.Logf(\"the body of vendor"},
		"one body checked":                      {"for i, body := range bodies {", "if i, body := 0, bodies[0]; true {"},
		"dropped output not looked at":          {"n := h.Stderr.Dropped(); n != 0", "n := h.Stderr.Dropped(); n < 0"},
		"the dump's format not checked":         {format, "\tif false {"},
		"a check of the merge base gone":        {"t.Fatal(\"backend keychain left", "t.Log(\"backend keychain left"},
		"the set command's error first":         {"\tsetErr := set.Run()\n", "\tsetErr := set.Run()\n\tif setErr != nil {\n\t\tt.Fatalf(\"dsh secret set: %v\", setErr)\n\t}\n"},
		"the set command's output not checked":  {"if strings.Contains(setOut.String(), key)", "if false"},
		"the default start limit":               {"        launchTimeout: 60000000000\n", ""},
		"the limit on another component":        {"        launchTimeout: 60000000000\n    - id: shells\n", "    - id: shells\n      launchTimeout: 60000000000\n"},
		"a skip":                                {run, "\tif testing.Short() {\n\t\tt.Skip()\n\t}\n" + run},
		"a silent end":                          {format, "\tif len(got) == 0 {\n\t\treturn\n\t}\n" + format},
		"a retry":                               {launcher, "\tfor err != nil {\n\t\th, err = launcher.Run(t, releaseWithin, launcher.Program{})\n\t}\n" + launcher},
		"another shell quote":                   {"return \"'\" + strings.ReplaceAll(s, \"'\", \"''\") + \"'\"", "return s"},
	} {
		src, err := kstEdit(good, swap...)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if judge(src) == nil {
			t.Errorf("%s: read as the stage's change", name)
		}
	}
	for name, edits := range kstCopies {
		src, err := kstEdit(good, edits...)
		if err == nil {
			_, err = parser.ParseFile(token.NewFileSet(), "copy.go", src, 0)
		}
		if err != nil {
			t.Errorf("copy %s: %v", name, err)
		}
	}
}

func TestKstABlockThatDoesNotReportTheSearchIsRefused(t *testing.T) {
	row := func(n, passed, failed int) string {
		return fmt.Sprintf("| %d | `%s` | %d | %d | `search-%d.log` | `%s` |\n", n, strings.Repeat("c", 40), passed, failed, n, strings.Repeat("a", 64))
	}
	good := "## [impl] x\n\n" + kstHeading + "\n\n" + kstRepaired + "\n\n| Launch | Commit | Passed | Failed | Log | SHA-256 |\n|---|---|---|---|---|---|\n" +
		row(1, 60, 0) + "\nFailed runs: none.\n\n" + kstNotSeen + "\n"
	judge := func(desc string) error {
		b, err := kstReadBlock(desc)
		if err != nil {
			return err
		}
		return errors.Join(b.holdsOnce(kstRepaired), b.bounded(), b.cause(), b.noFailedRun(), b.noSecret(),
			b.says("log incomplete", "search interrupted", "no launch after it", "plan gap", "not established", "leak"))
	}
	for name, desc := range map[string]string{
		"the block":       good,
		"a later section": good + "\n### Filtered e2e command (P-195)\n\nGOWORK=off go test\ncause: x\n| 1 |\n",
	} {
		if err := judge(desc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, swap := range map[string][2]string{
		"no block":                   {kstHeading, "### Keychain test"},
		"the block twice":            {"## [impl] x\n", good},
		"the known cause not named":  {kstRepaired, "repaired before the search: the start limit"},
		"no launch":                  {row(1, 60, 0), ""},
		"four launches":              {row(1, 60, 0), row(1, 60, 0) + row(2, 60, 0) + row(3, 60, 0) + row(4, 60, 0)},
		"a launch after 60 passes":   {row(1, 60, 0), row(1, 60, 0) + row(2, 60, 0)},
		"runs missing":               {row(1, 60, 0), row(1, 59, 0)},
		"a failed run and no entry":  {row(1, 60, 0), row(1, 59, 1)},
		"an abbreviated commit":      {strings.Repeat("c", 40), "ccccccc"},
		"no hash":                    {"`" + strings.Repeat("a", 64) + "`", ""},
		"no cause":                   {kstNotSeen, ""},
		"two causes":                 {kstNotSeen, kstNotSeen + "\n" + kstNotSeen},
		"another row's cause":        {kstNotSeen, "cause: not established after 1 launches"},
		"a plan gap":                 {kstNotSeen, "cause: leak of the provider key; plan gap raised"},
		"an interrupted search":      {"Failed runs: none.", "Failed runs: none.\nSearch interrupted."},
		"failed runs not spoken of":  {"Failed runs: none.\n", ""},
		"an environment listing":     {"Failed runs: none.", "Failed runs: none.\n    PATH=/usr/bin"},
		"the provider key":           {"Failed runs: none.", "Failed runs: none.\nit printed " + kstKey},
		"a log named by a full path": {"`search-1.log`", "`C:\\x\\search-1.log`"},
	} {
		if judge(sabSwap(good, swap[0], swap[1])) == nil {
			t.Errorf("%s: read as the search's report", name)
		}
	}
}

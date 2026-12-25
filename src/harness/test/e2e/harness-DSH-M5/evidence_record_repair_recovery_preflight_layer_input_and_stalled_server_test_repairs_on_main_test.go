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
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

// Stage 22.4 (P-230, P-233): the e2e suite of the preflight layer input and stalled
// server test repairs on main. Scenario 1 runs the shapes check in a clean worktree
// of the stage's PR head. Scenario 2 runs the stalled server test at C and at <B>
// with a stub that starts 3 s late. Scenario 3 reads the PR live (P-87 (3)) and
// checks C against git and against the PR's Test repairs (P-230) block. The command
// runner, the gh reads and the step trace are Stage 22.1's (mcr), the overlay writer
// Stage 21.2's (tcr).

const (
	ptsFeature = "evidence_record_repair_recovery_preflight_layer_input_and_stalled_server_test_repairs_on_main.feature"
	ptsBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-preflight-layer-input-and-stalled-server-test-repairs-on-main"
	ptsE2E     = "src/harness/test/e2e/harness-DSH-M5/evidence_record_repair_recovery_preflight_layer_input_and_stalled_server_test_repairs_on_main"
	ptsHeading = "### Test repairs (P-230)"

	// The PR is merged, so its head and C are fixed. Scenario 3 holds them to what
	// gh reports and to the PR's block.
	ptsPR   = 958
	ptsHead = "bab228a026f30c51c723244987e620e643bbe7fe"
	ptsC    = "1c701e649e3e21f97ba12ba647b45e42d234db0f"
	// ptsSquash is the PR's commit on main. The judges' tests read the repair there.
	ptsSquash = "1d2c98a5c0c0c4a1475e9f23e6d63dad846afb46"

	ptsScenarios = "src/harness/internal/testkit/scenarios"
	ptsXhooks    = ptsScenarios + "/xhooks_hook_scripts_scenario_test.go"
	ptsStdio     = "src/harness/internal/connect/lsp/stdio/stdio_test.go"
	ptsStub      = "src/harness/internal/testkit/stublsp/cmd/stub-lsp/main.go"
	ptsInput     = "DSH_SCENARIO_PREFLIGHT_LAYER"
	ptsTwoKinds  = "read by more than one kind"

	ptsShapesTest  = "TestS17InputsValueShapes"
	ptsStalledTest = "TestServerThatStopsReadingCannotHoldTheClient"

	// The commands of P-230 (2) and of scenario 2, as the plan and the block write them.
	ptsPlain    = "GOWORK=off go -C tools/harness-gate test -count=1 -v -run '^" + ptsShapesTest + "$' ."
	ptsShapes   = "DSH_GATE_SELF=1 " + ptsPlain
	ptsVet      = "GOWORK=off go -C src/harness vet -tags=scenario ./internal/testkit/scenarios"
	ptsRace     = "CGO_ENABLED=1 GOWORK=off go -C src/harness test '-tags=' -race -shuffle=on -v -count=3 -timeout 30m -run '^" + ptsStalledTest + "$' ./internal/connect/lsp/stdio"
	ptsTool     = "GOWORK=off go -C tools/harness-gate build -o <file outside the checkout> ."
	ptsAnalyze  = "HARNESS_GATE_VETTOOL=1 GOWORK=off go -C src/harness vet '-tags=' -vettool=<that file> ./internal/connect/lsp/stdio"
	ptsDelayed  = "GOWORK=off go -C src/harness test '-tags=' -count=1 -v -timeout 10m -run '^" + ptsStalledTest + "$' ./internal/connect/lsp/stdio"
	ptsDelayedC = "The delayed-stub run above, with C's stub delayed"
	ptsSleep    = "time.Sleep(3 * time.Second)"
)

const (
	ptsShapesRepair = iota
	ptsStdioRepair
)

// ptsRepairs are P-230 (1)'s repairs: the string that says a commit holds one, its
// numstat, and the test that fails with failure on a commit that lacks it.
var ptsRepairs = [2]struct{ name, path, line, numstat, run, test, failure string }{
	ptsShapesRepair: {"Shapes", ptsXhooks, `layerT := need(t, "` + ptsInput + `"`, "1\t1\t" + ptsXhooks + "\n", ptsShapes, ptsShapesTest, ptsInput + ": " + ptsTwoKinds},
	ptsStdioRepair:  {"Stdio", ptsStdio, "ended := make(chan error, 1)", "24\t6\t" + ptsStdio + "\n", ptsDelayed, ptsStalledTest, "messages.log"},
}

var pts *mcrSuite

// ---- judges ----

// ptsHolds reads P-230 (1) (d)'s git grep: a printed line is a held repair, no
// output with exit code 1 a missing one, and anything else no answer.
func ptsHolds(g mcrRun) (bool, error) {
	if g.code == 0 && g.out != "" || g.code == 1 && g.out == "" {
		return g.code == 0, nil
	}
	return false, fmt.Errorf("%s exits %d, which is no answer:\n%s", g.line, g.code, g.out)
}

func ptsCount(lines []string, prefix string) (n int) {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// ptsPassed: the run exits 0 with n PASS lines of test and no other result.
func ptsPassed(code int, out []string, test string, n int) error {
	if got := ptsCount(out, "--- PASS: "+test+" ("); code != 0 || got != n || ptsCount(out, "--- ") != n {
		return fmt.Errorf("exit code %d with %d PASS lines of %s, want 0 with %d and no other result:\n%s", code, got, test, n, strings.Join(out, "\n"))
	}
	return nil
}

var ptsInputNamed = regexp.MustCompile(`s17shapes_test\.go:\d+: (DSH_SCENARIO_\w+)`)

// ptsBaseline: the run of repair i at <B> passes when <B> holds the repair, and
// else fails for the reason the repair removes.
func ptsBaseline(i int, held bool, code int, out []string) error {
	r := ptsRepairs[i]
	if held {
		return ptsPassed(code, out, r.test, 1)
	}
	text := strings.Join(out, "\n")
	if code != 1 || ptsCount(out, "--- FAIL: "+r.test+" (") != 1 || !strings.Contains(text, r.failure) {
		return fmt.Errorf("exit code %d, want 1 with a FAIL line of %s and %q:\n%s", code, r.test, r.failure, text)
	}
	for _, m := range ptsInputNamed.FindAllStringSubmatch(text, -1) {
		if m[1] != ptsInput {
			return fmt.Errorf("the failure names %s too:\n%s", m[1], text)
		}
	}
	return nil
}

var ptsComment = regexp.MustCompile(`^\t*// Read as text since [0-9a-f]{7,40} \(P-230\)\.$`)

// ptsOnly: the diff touches exactly the files whose repair <B> lacks, or, when it
// lacks none, adds P-230 (1) (c)'s comment line.
func ptsOnly(held [2]bool, numstat, diff string) error {
	var want string
	for _, i := range []int{ptsStdioRepair, ptsShapesRepair} { // git's path order
		if !held[i] {
			want += ptsRepairs[i].numstat
		}
	}
	if want == "" {
		want = "1\t0\t" + ptsXhooks + "\n"
		if del, add := mcrDiffLines(diff); len(del) != 0 || len(add) != 1 || !ptsComment.MatchString(add[0]) {
			return fmt.Errorf("the diff deletes %q and adds %q, want P-230 (1) (c)'s comment line alone", del, add)
		}
	}
	if numstat != want {
		return fmt.Errorf("the numstat output is:\n%s\nwant:\n%s", numstat, want)
	}
	return nil
}

// ptsOneKind: no line of the grep gives the input to layerInput, and the hook
// scenario gives it to need.
func ptsOneKind(grep string) error {
	need := false
	for _, l := range strings.Split(grep, "\n") {
		if strings.Contains(l, "layerInput(") {
			return fmt.Errorf("the input is read as a file name: %s", l)
		}
		need = need || strings.HasPrefix(l, ptsXhooks+":") && strings.Contains(l, ptsRepairs[ptsShapesRepair].line)
	}
	if !need {
		return fmt.Errorf("%s does not read the input with need:\n%s", ptsXhooks, grep)
	}
	return nil
}

// ptsStalled is the stalled server test in src as one line, without comments.
func ptsStalled(src string) (string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "stdio_test.go", src, 0)
	if err != nil {
		return "", err
	}
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == ptsStalledTest {
			var b bytes.Buffer
			err := format.Node(&b, fset, fn)
			return strings.Join(strings.Fields(b.String()), " "), err
		}
	}
	return "", fmt.Errorf("the file has no %s", ptsStalledTest)
}

func ptsHas(test string, parts ...string) error {
	for _, p := range parts {
		if strings.Count(test, p) != 1 {
			return fmt.Errorf("the test holds %q %d times, want once:\n%s", p, strings.Count(test, p), test)
		}
	}
	return nil
}

func ptsNoSleep(test string) error {
	if strings.Contains(test, "time.Sleep") {
		return fmt.Errorf("the test sleeps:\n%s", test)
	}
	return nil
}

var ptsCancel = regexp.MustCompile(`\bcancel\b`)

// ptsTimer: the wait for the stub's "initialized" comes directly before the timer,
// and beside the deferred call only the timer ends the query's context.
func ptsTimer(test string) error {
	if n := len(ptsCancel.FindAllString(test, -1)); n != 3 {
		return fmt.Errorf("the test uses cancel %d times, want its declaration, the deferred call and the timer:\n%s", n, test)
	}
	return ptsHas(test, "ctx, cancel := context.WithCancel(t.Context()) defer cancel()", "_, err := s.p.Query(ctx, ",
		"procwait.Until(up, t, func() bool { b, _ := os.ReadFile(s.log) return strings.Contains(string(b), `\"initialized\"`) }) "+
			"deadline := time.AfterFunc(2*time.Second, cancel)")
}

func ptsCanceled(test string) error {
	return ptsHas(test, "ended <- err", "select { case err := <-ended: if !errors.Is(err, context.Canceled) { t.Fatalf(")
}

// ptsBounded: the bound counts from the timer's start, so it is 2 s and 20 s.
func ptsBounded(test string) error {
	return ptsHas(test, "cancel) defer deadline.Stop() select { case err := <-ended:", "case <-time.After(22 * time.Second): t.Fatal(")
}

// ptsClosed: the end of the test, from the read of the server's process id on, holds
// both checks and is that of <B>.
func ptsClosed(test, before string) error {
	const from = "pid := s.runs(t)[0].pid"
	_, end, ok := strings.Cut(test, from)
	_, old, had := strings.Cut(before, from)
	if !ok || !had || end != old {
		return fmt.Errorf("the test ends with %q at C and with %q at <B>", end, old)
	}
	return ptsHas(end, "closed <- s.p.Close(context.Background())", "case <-closed: case <-time.After(30 * time.Second): t.Fatal(",
		"if subprocesstest.Alive(pid) { t.Fatal(")
}

// ---- the block ----

// ptsQuote is a line of the block's prose with the fence that follows it.
type ptsQuote struct {
	section, text string
	out           []string
}

type ptsBlock struct {
	c, b     string
	sections []string
	quotes   []ptsQuote
}

var (
	ptsCLine = regexp.MustCompile("^- C: `([0-9a-f]{40})`$")
	ptsBLine = regexp.MustCompile("^- `<B>` \\(`git merge-base origin/main <C>`\\): `([0-9a-f]{40})`$")
	ptsExit  = regexp.MustCompile(`^exit: (\d+)$|\bexit code (\d+)\b`)
)

func ptsParse(desc string) (ptsBlock, error) {
	var b ptsBlock
	in, fence, section, found := false, false, "", 0
	name := func(dst *string, hash string) error {
		if *dst != "" {
			return fmt.Errorf("the block names %s and %s for one commit", *dst, hash)
		}
		*dst = hash
		return nil
	}
	for _, l := range strings.Split(desc, "\n") {
		switch {
		case strings.HasPrefix(l, "```"):
			fence = !fence
		case !fence && mcrHeadRe.MatchString(l):
			if in = l == ptsHeading; in {
				found++
			}
			section = ""
		case !in:
		case fence:
			if len(b.quotes) == 0 || b.quotes[len(b.quotes)-1].section != section {
				b.quotes = append(b.quotes, ptsQuote{section: section})
			}
			q := &b.quotes[len(b.quotes)-1]
			q.out = append(q.out, l)
		case strings.HasPrefix(l, "#### "):
			section = l
			b.sections = append(b.sections, l)
		case strings.TrimSpace(l) != "":
			var err error
			if m := ptsCLine.FindStringSubmatch(l); m != nil {
				err = name(&b.c, m[1])
			} else if m := ptsBLine.FindStringSubmatch(l); m != nil {
				err = name(&b.b, m[1])
			}
			if err != nil {
				return b, err
			}
			b.quotes = append(b.quotes, ptsQuote{section: section, text: l})
		}
	}
	switch {
	case found != 1:
		return b, fmt.Errorf("the PR description has %d %q blocks, want one", found, ptsHeading)
	case fence:
		return b, fmt.Errorf("the PR description has an unclosed fence")
	case b.c == "" || b.b == "":
		return b, fmt.Errorf("the block names C %q and <B> %q, want two full hashes", b.c, b.b)
	}
	return b, nil
}

// result is the exit code and the output the block gives in section for the one
// command its prose names as what: from the fence, or from the prose up to the next
// command when it has none.
func (b ptsBlock) result(section, what string) (int, []string, error) {
	var got []ptsQuote
	for _, q := range b.quotes {
		if q.section == section && strings.Contains(q.text, what) {
			got = append(got, q)
		}
	}
	if len(got) != 1 {
		return 0, nil, fmt.Errorf("under %q the block names %q %d times, want once", section, what, len(got))
	}
	out := got[0].out
	_, said, _ := strings.Cut(got[0].text, what)
	said, _, _ = strings.Cut(said, "`")
	if len(out) > 0 {
		said, out = out[len(out)-1], out[:len(out)-1]
	}
	m := ptsExit.FindStringSubmatch(said)
	if m == nil {
		return 0, nil, fmt.Errorf("under %q the block gives no exit code for %q", section, what)
	}
	code, err := strconv.Atoi(m[1] + m[2])
	return code, out, err
}

func ptsGrepLine(i int, rev string) string {
	r := ptsRepairs[i]
	return "git grep -nF '" + r.line + "' " + rev + " -- " + r.path
}

func ptsSection(i int, held bool) string {
	state := "missing"
	if held {
		state = "held"
	}
	return "#### " + ptsRepairs[i].name + " repair at `<B>`: " + state
}

// ptsSaysHeld: the block says of each repair at <B> what the greps say.
func ptsSaysHeld(b ptsBlock, held [2]bool) error {
	var errs []error
	for i, h := range held {
		if !slices.Contains(b.sections, ptsSection(i, h)) || slices.Contains(b.sections, ptsSection(i, !h)) {
			errs = append(errs, fmt.Errorf("the block's sections are %q, want %q and not its opposite", b.sections, ptsSection(i, h)))
			continue
		}
		code, _, err := b.result(ptsSection(i, h), "`"+ptsGrepLine(i, "<B>")+"`")
		if err == nil && (code == 0) != h {
			err = fmt.Errorf("the block gives the grep of the %s repair exit code %d", ptsRepairs[i].name, code)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func ptsQuotesBaseline(b ptsBlock, held [2]bool) error {
	var errs []error
	for i, h := range held {
		code, out, err := b.result(ptsSection(i, h), "`"+ptsRepairs[i].run+"`")
		if err == nil {
			err = ptsBaseline(i, h, code, out)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func ptsQuotesPasses(b ptsBlock) error {
	var errs []error
	for _, r := range []struct {
		what, test string
		passes     int
	}{
		{"`" + ptsShapes + "`", ptsShapesTest, 1},
		{"`" + ptsVet + "`", "", 0},
		{"`" + ptsRace + "`", ptsStalledTest, 3},
		{"`" + ptsTool + "`", "", 0},
		{"`" + ptsAnalyze + "`", "", 0},
		{ptsDelayedC, ptsStalledTest, 1},
	} {
		code, out, err := b.result("#### Passing commands at C", r.what)
		if err == nil {
			if err = ptsPassed(code, out, r.test, r.passes); err != nil {
				err = fmt.Errorf("the block on %s: %w", r.what, err)
			}
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func ptsQuotesNumstat(b ptsBlock, numstat string) error {
	var got []string
	for _, q := range b.quotes {
		if q.section == "#### `git diff --numstat origin/main...<C>`" {
			got = append(got, q.out...)
		}
	}
	if strings.Join(got, "\n")+"\n" != numstat {
		return fmt.Errorf("the block quotes the numstat output:\n%s\nit prints here:\n%s", strings.Join(got, "\n"), numstat)
	}
	return nil
}

// ---- the steps ----

type ptsWorld struct {
	s   *mcrSuite
	b   string // <B>
	tmp string // outside every checkout, by its long path

	dir               string // scenario 1's checkout
	shapes, bare, vet mcrRun
	grep              mcrRun

	dirs, overlays     map[string]string // by commit
	delayed            map[string]mcrRun
	race, tool, analys mcrRun
	test, before       string // the stalled server test at C and at <B>

	block         ptsBlock
	ancestor      mcrRun
	numstat, diff string
	atB, atC      [2]mcrRun
}

// fetched asks git only: it has the PR's head, and with it C, in this clone and
// fetches origin/main.
func (w *ptsWorld) fetched() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", ptsHead+"^{commit}")
	if err != nil {
		return err
	}
	if has.code != 0 {
		if _, err := w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", ptsPR)); err != nil {
			return err
		}
	}
	w.s.head = ptsHead
	// With s.head set, Stage 22.1's step only fetches origin/main.
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	b, err := w.s.git("merge-base", "origin/main", ptsC)
	w.b = strings.TrimSpace(b)
	return err
}

// checkout is a clean detached worktree of sha outside the repository, removed when
// the suite ends. Its path is the same in every run unless another run holds it, so
// that an earlier run's go cache serves the builds: without it the suite nears go
// test's default timeout of ten minutes. It is the long path, the one go uses itself:
// go ignores an overlay entry under a Windows 8.3 name.
func (w *ptsWorld) checkout(sha string) (string, error) {
	if d, ok := w.s.worktrees[sha]; ok {
		return d, nil
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", err
	}
	base := filepath.Join(tmp, "pts-"+sha[:12])
	if err := os.Mkdir(base, 0o700); err != nil {
		if base, err = os.MkdirTemp(tmp, "pts-"); err != nil {
			return "", err
		}
	}
	d := filepath.Join(base, "wt")
	w.s.t.Cleanup(func() {
		_ = exec.Command("git", "-C", w.s.root, "worktree", "remove", "--force", d).Run()
		_ = os.RemoveAll(base)
		_ = exec.Command("git", "-C", w.s.root, "worktree", "prune").Run()
	})
	// --force: an interrupted run can leave the path registered.
	if _, err := w.s.git("worktree", "add", "--quiet", "--force", "--detach", d, sha); err != nil {
		return "", err
	}
	if h, err := w.s.must(d, "git", "rev-parse", "HEAD"); err != nil || strings.TrimSpace(h) != sha {
		return "", fmt.Errorf("the worktree is at %q, not %s: %v", strings.TrimSpace(h), sha, err)
	}
	if st, err := w.s.must(d, "git", "status", "--porcelain"); err != nil || st != "" {
		return "", fmt.Errorf("the worktree of %s is not clean: %v\n%s", sha, err, st)
	}
	w.s.worktrees[sha] = d
	return d, nil
}

// run runs a command line as the plan writes it, in dir: its variables become the
// environment, its quotes go, and file stands for the path it leaves open.
func (w *ptsWorld) run(dir, line, file string, env ...string) (mcrRun, error) {
	f := strings.Fields(strings.NewReplacer("'", "", "<file outside the checkout>", "<file>", "<that file>", "<file>").Replace(line))
	for i := range f {
		f[i] = strings.ReplaceAll(f[i], "<file>", file)
	}
	n := slices.Index(f, "go")
	r, err := w.s.run(dir, append(f[:n:n], env...), "go", f[n+1:]...)
	r.out = strings.ReplaceAll(r.out, "\r\n", "\n")
	if err != nil {
		return r, err
	}
	for _, l := range strings.Split(r.out, "\n") {
		if strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "ok") || strings.HasPrefix(l, "FAIL\t") || strings.Contains(l, "_test.go:") && r.code != 0 {
			fmt.Printf("    | %s\n", l)
		}
	}
	fmt.Printf("    | exit %d\n", r.code)
	return r, nil
}

func ptsLines(r mcrRun) []string { return strings.Split(strings.TrimSuffix(r.out, "\n"), "\n") }

func ptsZero(runs ...mcrRun) error {
	for _, r := range runs {
		if r.code != 0 {
			return fmt.Errorf("%s exits %d:\n%s", r.line, r.code, r.out)
		}
	}
	return nil
}

func (w *ptsWorld) headCheckout() (err error) {
	if err := w.fetched(); err != nil {
		return err
	}
	w.dir, err = w.checkout(ptsHead)
	return err
}

func (w *ptsWorld) there(line string, r *mcrRun) func() error {
	return func() (err error) {
		*r, err = w.run(w.dir, line, "")
		return err
	}
}

func (w *ptsWorld) readGrep() (err error) {
	w.grep, err = w.s.run(w.dir, nil, "git", "grep", "-n", ptsInput, "--", ptsScenarios)
	return err
}

func (w *ptsWorld) shapesChecked() error {
	if strings.Contains(w.shapes.out, ptsTwoKinds) {
		return fmt.Errorf("the shapes check prints %q:\n%s", ptsTwoKinds, w.shapes.out)
	}
	return ptsPassed(w.shapes.code, ptsLines(w.shapes), ptsShapesTest, 1)
}

func (w *ptsWorld) gateUntouched() error {
	out, err := w.s.git("diff", "--no-ext-diff", "--no-color", "origin/main..."+ptsHead, "--", "tools/harness-gate")
	if err == nil && out != "" {
		err = fmt.Errorf("the PR changes tools/harness-gate:\n%s", out)
	}
	return err
}

func (w *ptsWorld) twoCheckouts() error {
	if err := w.fetched(); err != nil {
		return err
	}
	w.dirs, w.overlays, w.delayed = map[string]string{}, map[string]string{}, map[string]mcrRun{}
	for _, sha := range []string{ptsC, w.b} {
		d, err := w.checkout(sha)
		if err != nil {
			return err
		}
		w.dirs[sha] = d
	}
	tmp, err := os.MkdirTemp("", "pts-")
	if err != nil {
		return err
	}
	w.s.t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	w.tmp, err = filepath.EvalSymlinks(tmp)
	return err
}

// ptsSlow is the stub's main.go with the delay as the first statement of main.
func ptsSlow(src string) (string, error) {
	const main, imports = "\nfunc main() {\n", "\n\t\"os\"\n"
	if strings.Count(src, main) != 1 || strings.Count(src, imports) != 1 || strings.Contains(src, "\t\"time\"\n") {
		return "", fmt.Errorf("the stub's main.go has another form than the delay needs:\n%s", src)
	}
	return strings.Replace(strings.Replace(src, main, main+"\t"+ptsSleep+"\n", 1), imports, imports+"\t\"time\"\n", 1), nil
}

// slowStubs writes each checkout's overlay. tcrOverlay fails when go does not read it,
// so a pass at C cannot come from the ordinary stub.
func (w *ptsWorld) slowStubs() error {
	for sha, dir := range w.dirs {
		src, err := w.s.git("show", sha+":"+ptsStub)
		if err != nil {
			return err
		}
		if src, err = ptsSlow(src); err != nil {
			return err
		}
		tmp := filepath.Join(w.tmp, sha[:12])
		if err := os.Mkdir(tmp, 0o700); err != nil {
			return err
		}
		w.overlays[sha], err = tcrOverlay(filepath.Join(dir, "src", "harness"), "./internal/testkit/stublsp/cmd/stub-lsp",
			filepath.Join(dir, filepath.FromSlash(ptsStub)), src, tmp)
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *ptsWorld) runDelayed() (err error) {
	for _, sha := range []string{w.b, ptsC} {
		flags := strings.TrimSpace(os.Getenv("GOFLAGS") + " -overlay=" + w.overlays[sha])
		if w.delayed[sha], err = w.run(w.dirs[sha], ptsDelayed, "", "GOFLAGS="+flags); err != nil {
			return err
		}
	}
	return nil
}

func (w *ptsWorld) runRace() (err error) {
	w.race, err = w.run(w.dirs[ptsC], ptsRace, "")
	return err
}

func (w *ptsWorld) runAnalyzers() (err error) {
	tool := filepath.Join(w.tmp, "harness-gate.exe")
	if w.tool, err = w.run(w.dirs[ptsC], ptsTool, tool); err != nil {
		return err
	}
	if err := ptsZero(w.tool); err != nil {
		return err
	}
	w.analys, err = w.run(w.dirs[ptsC], ptsAnalyze, tool)
	return err
}

func (w *ptsWorld) heldAt(i int, rev string) (mcrRun, error) {
	r := ptsRepairs[i]
	return w.s.run(w.s.root, nil, "git", "grep", "-nF", r.line, rev, "--", r.path)
}

func (w *ptsWorld) stdioGrep() (err error) {
	w.atB[ptsStdioRepair], err = w.heldAt(ptsStdioRepair, w.b)
	return err
}

func (w *ptsWorld) delayedAtB() error {
	held, err := ptsHolds(w.atB[ptsStdioRepair])
	if err != nil {
		return err
	}
	r := w.delayed[w.b]
	return ptsBaseline(ptsStdioRepair, held, r.code, ptsLines(r))
}

func (w *ptsWorld) noFinding() error {
	if w.analys.code != 0 || strings.Contains(w.analys.out, ".go:") {
		return fmt.Errorf("%s exits %d:\n%s", w.analys.line, w.analys.code, w.analys.out)
	}
	return nil
}

func (w *ptsWorld) readTest() error {
	for rev, dst := range map[string]*string{ptsC: &w.test, w.b: &w.before} {
		src, err := w.s.git("show", rev+":"+ptsStdio)
		if err != nil {
			return err
		}
		if *dst, err = ptsStalled(src); err != nil {
			return fmt.Errorf("%s: %w", rev, err)
		}
	}
	return ptsNoSleep(w.test)
}

// livePR finds the stage's one PR on GitHub and holds the pinned head to it.
func (w *ptsWorld) livePR() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", ptsBranch, "--state", "all", "--json", "number,headRefOid")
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
	if len(prs) != 1 || prs[0].Number != ptsPR || prs[0].HeadRefOid != ptsHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s that scenario 1 checks out", ptsBranch, prs, ptsPR, ptsHead)
	}
	w.s.pr = ptsPR
	return w.fetched()
}

func (w *ptsWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	if w.block, err = ptsParse(desc); err != nil {
		return err
	}
	if w.block.c != ptsC || w.block.b != w.b {
		return fmt.Errorf("the block names C %s and <B> %s, scenario 2 checks out %s and git merge-base prints %s", w.block.c, w.block.b, ptsC, w.b)
	}
	fmt.Printf("    | C %s, <B> %s\n", ptsC, w.b)
	return nil
}

func (w *ptsWorld) runAncestor() (err error) {
	w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, w.s.head)
	return err
}

func (w *ptsWorld) runNumstat() (err error) {
	rest := []string{"--no-ext-diff", "--no-color", "origin/main..." + w.block.c, "--", ".", ":(exclude)" + ptsE2E + "*"}
	if w.numstat, err = w.s.git(append([]string{"diff", "--numstat"}, rest...)...); err != nil {
		return err
	}
	w.diff, err = w.s.git(append([]string{"diff"}, rest...)...)
	return err
}

func (w *ptsWorld) runGreps() (err error) {
	for i := range ptsRepairs {
		if w.atB[i], err = w.heldAt(i, w.b); err != nil {
			return err
		}
		if w.atC[i], err = w.heldAt(i, w.block.c); err != nil {
			return err
		}
	}
	return nil
}

func (w *ptsWorld) ancestorOK() error {
	if err := ptsZero(w.ancestor); err != nil {
		return err
	}
	_, err := w.s.git("diff", "--exit-code", "--stat", w.block.c, w.s.head, "--", ptsXhooks, ptsStdio)
	return err
}

func (w *ptsWorld) cHoldsBoth() error {
	for i, g := range w.atC {
		if held, err := ptsHolds(g); err != nil || !held {
			return fmt.Errorf("C does not hold the %s repair: %v", ptsRepairs[i].name, err)
		}
	}
	return nil
}

// held gives a judge what <B> holds.
func (w *ptsWorld) held(judge func([2]bool) error) func() error {
	return func() (err error) {
		var held [2]bool
		for i, g := range w.atB {
			if held[i], err = ptsHolds(g); err != nil {
				return err
			}
		}
		return judge(held)
	}
}

func InitializeScenario_evidence_record_repair_recovery_preflight_layer_input_and_stalled_server_test_repairs_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, pts.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &ptsWorld{s: pts}

	step("a clean checkout of this stage's PR head with origin/main fetched", w.headCheckout)
	step(`"`+ptsShapes+`" runs there`, w.there(ptsShapes, &w.shapes))
	step("the same command runs there without DSH_GATE_SELF", w.there(ptsPlain, &w.bare))
	step(`"`+ptsVet+`" runs there`, w.there(ptsVet, &w.vet))
	step(`"git grep -n '`+ptsInput+`' -- `+ptsScenarios+`" is read there`, w.readGrep)
	step("each command exits 0", func() error { return ptsZero(w.shapes, w.bare, w.vet, w.grep) })
	step(`the first prints "--- PASS: `+ptsShapesTest+`" and no "`+ptsTwoKinds+`"`, w.shapesChecked)
	step(`no line of the grep reads the input with "layerInput(", and the hook scenario reads it with "need("`, func() error { return ptsOneKind(w.grep.out) })
	step(`"git diff origin/main...<PR head> -- tools/harness-gate" is empty`, w.gateUntouched)

	step("clean checkouts of C and <B>", w.twoCheckouts)
	step(`outside both, a copy of the stub's main.go with "`+ptsSleep+`" as the first statement of main and "time" imported`, w.slowStubs)
	step(`"`+ptsDelayed+`" runs in each checkout with that checkout's stub replaced through "GOFLAGS=-overlay=<file>"`, w.runDelayed)
	step(`"`+ptsRace+`" runs on C without the overlay`, w.runRace)
	step(`"`+ptsTool+`" and then "`+ptsAnalyze+`" run on C without the overlay`, w.runAnalyzers)
	step(`"`+ptsGrepLine(ptsStdioRepair, "<B>")+`" is run`, w.stdioGrep)
	step(`the delayed run at <B> fits what the grep says of <B>: exit 1 with "messages.log" in its error when the repair is missing, exit 0 with one PASS line when it is held`, w.delayedAtB)
	step(`the delayed run at C exits 0 with one "--- PASS: `+ptsStalledTest+`" line`, func() error {
		return ptsPassed(w.delayed[ptsC].code, ptsLines(w.delayed[ptsC]), ptsStalledTest, 1)
	})
	step("the stdio command on C exits 0 with three such lines", func() error { return ptsPassed(w.race.code, ptsLines(w.race), ptsStalledTest, 3) })
	step("the analyzer check exits 0 with no finding", w.noFinding)
	step(`the test in "git show <C>:<stdio test>" holds no time.Sleep`, w.readTest)
	step(`it ends the query's context 2 s after the stub has logged "initialized"`, func() error { return ptsTimer(w.test) })
	step("it requires context.Canceled as the query's error", func() error { return ptsCanceled(w.test) })
	step("it fails when the query has not ended 20 s after that", func() error { return ptsBounded(w.test) })
	step("it still holds the 30 s bound on Close and the check that the server's process is gone", func() error { return ptsClosed(w.test, w.before) })

	step("this stage's PR head with origin/main fetched", w.livePR)
	step("the PR's Test repairs (P-230) block, which names C and <B>", w.readBlock)
	step(`"git merge-base --is-ancestor <C> <PR head>" is run`, w.runAncestor)
	step(`"git diff --numstat origin/main...<C>" is run, leaving out this stage's e2e files`, w.runNumstat)
	step(`P-230 (1) (d)'s two "git grep" commands are run on <B>, and on C`, w.runGreps)
	step("the first exits 0, and the two test files are the same at C and at the PR head", w.ancestorOK)
	step("the numstat equals the one the block quotes", func() error { return ptsQuotesNumstat(w.block, w.numstat) })
	step("it names exactly the files whose repair <B> does not hold: <hook scenario> with 1 added and 1 deleted line, <stdio test> with 24 added and 6 deleted lines",
		w.held(func(held [2]bool) error { return ptsOnly(held, w.numstat, w.diff) }))
	step("C holds both repairs", w.cHoldsBoth)
	step("the block says the same of each repair at <B> as the greps", w.held(func(held [2]bool) error { return ptsSaysHeld(w.block, held) }))
	step("the block quotes for <B> the failure of each missing repair, and the pass with exit code 0 of each one held",
		w.held(func(held [2]bool) error { return ptsQuotesBaseline(w.block, held) }))
	step("the block quotes the passing commands at C", func() error { return ptsQuotesPasses(w.block) })
}

func TestE2E_evidence_record_repair_recovery_preflight_layer_input_and_stalled_server_test_repairs_on_main(t *testing.T) {
	kw, err := mcrKeywords(ptsFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	// The commands say which of these they set. t.Setenv puts the caller's back.
	for _, name := range []string{"DSH_GATE_SELF", "HARNESS_GATE_VETTOOL"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	pts = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                "evidence_record_repair_recovery_preflight_layer_input_and_stalled_server_test_repairs_on_main",
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_preflight_layer_input_and_stalled_server_test_repairs_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{ptsFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the preflight layer input and stalled server test repair scenarios failed")
	}
}

// ---- the judges refuse what they must ----

const (
	ptsShapesFailed = "    s17shapes_test.go:624: " + ptsInput + ": " + ptsTwoKinds + ": map[]\n--- FAIL: " + ptsShapesTest + " (8.26s)\n"
	ptsStdioFailed  = "    stdio_test.go:196: open messages.log: no such file\n--- FAIL: " + ptsStalledTest + " (8.65s)\n"
	ptsBothChanged  = "24\t6\t" + ptsStdio + "\n1\t1\t" + ptsXhooks + "\n"
)

func ptsPass(test string, n int) string { return strings.Repeat("--- PASS: "+test+" (7.70s)\n", n) }

// ptsDraft is a PR description laid out as the stage's PR has it, for a <B> that
// holds what held says.
func ptsDraft(held [2]bool, numstat string) string {
	fence := func(out string) string { return "```\n" + out + "```\n\n" }
	d := "## [impl] x\n\n" + ptsHeading + "\n\n- C: `" + strings.Repeat("c", 40) + "`\n- `<B>` (`git merge-base origin/main <C>`): `" + strings.Repeat("b", 40) + "`\n\n"
	for i, h := range held {
		out, grep := []string{ptsShapesFailed, ptsStdioFailed}[i]+"exit: 1\n", "no output, exit code 1."
		if h {
			out, grep = ptsPass(ptsRepairs[i].test, 1)+"exit: 0\n", "one line, exit code 0."
		}
		d += ptsSection(i, h) + "\n\n`" + ptsGrepLine(i, "<B>") + "`: " + grep + "\n\nThe run at `<B>`, `" + ptsRepairs[i].run + "`:\n\n" + fence(out)
	}
	return d + "#### Passing commands at C\n\n1. `" + ptsShapes + "`\n\n" + fence(ptsPass(ptsShapesTest, 1)+"exit: 0\n") +
		"2. `" + ptsVet + "`: no output, exit code 0.\n\n" +
		"3. `" + ptsRace + "`\n\n" + fence(ptsPass(ptsStalledTest, 3)+"exit: 0\n") +
		"4. Analyzer check: `" + ptsTool + "`: exit code 0; then `" + ptsAnalyze + "`: no finding, exit code 0.\n\n" +
		"5. " + ptsDelayedC + ":\n\n" + fence(ptsPass(ptsStalledTest, 1)+"exit: 0\n") +
		"#### `git diff --numstat origin/main...<C>`\n\n" + strings.TrimSuffix(fence(numstat), "\n")
}

func ptsJudge(desc string, held [2]bool, numstat string) error {
	b, err := ptsParse(desc)
	if err != nil {
		return err
	}
	return errors.Join(ptsQuotesNumstat(b, numstat), ptsSaysHeld(b, held), ptsQuotesBaseline(b, held), ptsQuotesPasses(b))
}

func TestPtsABlockThatDoesNotProveCIsRefused(t *testing.T) {
	for _, held := range [][2]bool{{}, {true, false}, {false, true}, {true, true}} {
		// A later section, such as this suite's own quoted run, is not part of the block.
		if err := ptsJudge(ptsDraft(held, ptsBothChanged)+"\n### Filtered e2e command (P-195)\n\n```\nexit: 1\n```\n", held, ptsBothChanged); err != nil {
			t.Fatalf("the block with held %v: %v", held, err)
		}
		if ptsJudge(ptsDraft(held, ptsBothChanged), [2]bool{!held[0], held[1]}, ptsBothChanged) == nil {
			t.Errorf("held %v: read as the opposite for the shapes repair", held)
		}
	}
	good := ptsDraft([2]bool{}, ptsBothChanged)
	for name, swap := range map[string][2]string{
		"no block":                   {ptsHeading, "### Test repairs"},
		"C abbreviated":              {strings.Repeat("c", 40), "ccccccc"},
		"C named twice":              {"\n- C: `", "\n- C: `" + strings.Repeat("d", 40) + "`\n- C: `"},
		"no baseline commit":         {"- `<B>` (", "- `C^` ("},
		"another numstat":            {"\n24\t6\t", "\n24\t7\t"},
		"a path left out":            {"\n1\t1\t" + ptsXhooks, ""},
		"another path":               {"\n1\t1\t", "\n1\t0\tgo.mod\n1\t1\t"},
		"a repair called held":       {ptsSection(0, false), ptsSection(0, true)},
		"a repair called both":       {ptsSection(0, false), ptsSection(0, true) + "\n\n" + ptsSection(0, false)},
		"a grep that found a line":   {"no output, exit code 1.", "exit code 0."},
		"a baseline that passed":     {ptsStdioFailed + "exit: 1", ptsPass(ptsStalledTest, 1) + "exit: 0"},
		"a baseline without exit":    {"(8.26s)\nexit: 1\n", "(8.26s)\n"},
		"another shapes failure":     {ptsTwoKinds, "does not decode"},
		"another input failing":      {"--- FAIL: " + ptsShapesTest, "    s17shapes_test.go:624: DSH_SCENARIO_X: no reader\n--- FAIL: " + ptsShapesTest},
		"another stdio failure":      {"messages.log", "other.log"},
		"a command failed at C":      {"`" + ptsVet + "`: no output, exit code 0", "`" + ptsVet + "`: exit code 1"},
		"the vet command left out":   {"2. `" + ptsVet + "`", "2. `x`"},
		"two race passes":            {ptsPass(ptsStalledTest, 3), ptsPass(ptsStalledTest, 2)},
		"a race pass and a fail":     {ptsPass(ptsStalledTest, 3), ptsPass(ptsStalledTest, 3) + "--- FAIL: " + ptsStalledTest + " (1s)\n"},
		"the tool did not build":     {"`: exit code 0; then", "`: exit code 1; then"},
		"the analyzers found one":    {"no finding, exit code 0", "exit code 1"},
		"a skipped shapes check":     {ptsPass(ptsShapesTest, 1), "--- SKIP: " + ptsShapesTest + " (0.00s)\n"},
		"no delayed run at C":        {ptsDelayedC, "x"},
		"no shapes run under C":      {"1. `DSH_GATE_SELF=1 ", "1. `"},
		"fence never closed":         {"24\t6\t" + ptsStdio + "\n1\t1\t" + ptsXhooks + "\n```", ptsBothChanged},
		"the results of another run": {"#### Passing commands at C", "#### Passing commands"},
	} {
		if !strings.Contains(good, swap[0]) {
			t.Fatalf("%s: the case changes nothing", name)
		}
		if ptsJudge(strings.Replace(good, swap[0], swap[1], 1), [2]bool{}, ptsBothChanged) == nil {
			t.Errorf("%s: read as proof", name)
		}
	}
	if ptsJudge(good+"\n"+good, [2]bool{}, ptsBothChanged) == nil {
		t.Error("the block twice: read as proof")
	}
}

func TestPtsTheFilesMustFitWhatMainHeld(t *testing.T) {
	comment := "+\t\t// Read as text since abcdef12 (P-230).\n"
	stdio, xhooks, line := "24\t6\t"+ptsStdio+"\n", "1\t1\t"+ptsXhooks+"\n", "1\t0\t"+ptsXhooks+"\n"
	for _, c := range []struct {
		held          [2]bool
		numstat, diff string
		ok            bool
	}{
		{[2]bool{}, ptsBothChanged, "", true},
		{[2]bool{true, false}, stdio, "", true},
		{[2]bool{false, true}, xhooks, "", true},
		{[2]bool{true, true}, line, "@@ -1 +1 @@\n" + comment, true},
		{[2]bool{}, stdio, "", false},
		{[2]bool{true, false}, ptsBothChanged, "", false},
		{[2]bool{}, ptsBothChanged + "1\t0\ttools/harness-gate/inputs/s17.env\n", "", false},
		{[2]bool{true, true}, "", "", false},
		{[2]bool{true, true}, line, "@@ -1 +1 @@\n+\t\t// Read as text.\n", false},
		{[2]bool{true, true}, "2\t0\t" + ptsXhooks + "\n", "@@ -1 +1 @@\n" + comment + comment, false},
	} {
		if err := ptsOnly(c.held, c.numstat, c.diff); (err == nil) != c.ok {
			t.Errorf("held %v, numstat %q: %v, want accepted %t", c.held, c.numstat, err, c.ok)
		}
	}
	if _, err := ptsHolds(mcrRun{code: 128, out: "fatal: bad revision"}); err == nil {
		t.Error("a git grep that could not run: read as an answer")
	}
}

func TestPtsAnInputReadAsAFileNameIsRefused(t *testing.T) {
	good := ptsScenarios + "/a_test.go:1:\tl := need(t, \"" + ptsInput + "\", \"\")\n" + ptsXhooks + ":154:\t\t" + ptsRepairs[ptsShapesRepair].line + ", \"\")\n"
	if err := ptsOneKind(good); err != nil {
		t.Fatalf("the repair: %v", err)
	}
	for name, grep := range map[string]string{
		"the old read":        strings.Replace(good, "layerT := need(", "layerT := layerInput(", 1),
		"another file's read": strings.Replace(good, "l := need(", "l := layerInput(", 1),
		"no read at all":      "",
	} {
		if ptsOneKind(grep) == nil {
			t.Errorf("%s: read as one kind", name)
		}
	}
}

func TestPtsAStalledServerTestThatWaitsOtherwiseIsRefused(t *testing.T) {
	src, err := exec.Command("git", "show", ptsSquash+":"+ptsStdio).Output()
	if err != nil {
		t.Fatal(err)
	}
	good := string(src)
	before, err := ptsStalled(good)
	if err != nil {
		t.Fatal(err)
	}
	judge := func(src string) error {
		test, err := ptsStalled(src)
		if err != nil {
			return err
		}
		return errors.Join(ptsNoSleep(test), ptsTimer(test), ptsCanceled(test), ptsBounded(test), ptsClosed(test, before))
	}
	if err := judge(good); err != nil {
		t.Fatalf("the repair: %v", err)
	}
	const timer = "deadline := time.AfterFunc(2*time.Second, cancel)"
	for name, swap := range map[string][2]string{
		"a sleep":                    {timer, "time.Sleep(2 * time.Second)\n\t" + timer},
		"another delay":              {timer, "deadline := time.AfterFunc(time.Second, cancel)"},
		"the timer in a comment":     {timer, "deadline := time.NewTimer(time.Hour) // " + timer},
		"the timer before the wait":  {"procwait.Until(up, t,", timer + "\n\tprocwait.Until(up, t,"},
		"a fixed deadline":           {"context.WithCancel(t.Context())", "context.WithTimeout(t.Context(), 2*time.Second)"},
		"a second cancel":            {"\tdefer deadline.Stop()", "\tdefer deadline.Stop()\n\tcancel()"},
		"a wait for something else":  {"`\"initialized\"`", "`\"initialize\"`"},
		"any error accepted":         {"!errors.Is(err, context.Canceled)", "err == nil"},
		"a looser bound":             {"22 * time.Second", "60 * time.Second"},
		"a looser bound on Close":    {"case <-time.After(30 * time.Second):\n\t\tt.Fatal(\"Close", "case <-time.After(60 * time.Second):\n\t\tt.Fatal(\"Close"},
		"the process check left out": {"subprocesstest.Alive(pid)", "pid == 0"},
		"another test":               {"func " + ptsStalledTest, "func TestOther"},
	} {
		if !strings.Contains(good, swap[0]) {
			t.Fatalf("%s: the case changes nothing", name)
		}
		at := strings.Index(good, "func "+ptsStalledTest)
		if judge(good[:at]+strings.Replace(good[at:], swap[0], swap[1], 1)) == nil {
			t.Errorf("%s: read as the repair", name)
		}
	}
}

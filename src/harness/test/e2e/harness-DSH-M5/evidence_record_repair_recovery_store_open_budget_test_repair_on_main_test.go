//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// Stage 22.6 (P-244): the e2e suite of the store open budget test repair on main.
// Scenario 1 runs the rule's unit test at the stage's PR head and reads the budget test.
// Scenario 2 runs TestBudgetStoreAppend at C in the lane's WSL distribution, on a store
// whose opens have a slow tail. Scenario 3 reads the PR live (P-87 (3)) and checks C
// against git and against the PR's block. The readers of the test's output, its source
// and the block, the WSL scripts and the append rule are Stage 22.5's (sab), the command
// runner, the gh reads and the step trace Stage 22.1's (mcr).

const (
	sobFeature = "evidence_record_repair_recovery_store_open_budget_test_repair_on_main.feature"
	sobBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-store-open-budget-test-repair-on-main"
	sobE2E     = "src/harness/test/e2e/harness-DSH-M5/evidence_record_repair_recovery_store_open_budget_test_repair_on_main"
	sobHeading = "### Open budget repair (P-244)"

	// The PR is merged, so its head and C, which are one commit, are fixed. Scenario 3
	// holds them to what gh reports and to the PR's block.
	sobPR   = 975
	sobHead = "5d3df1f1e26a271702fc340463e016fc2a6a1b31"
	sobC    = sobHead
	// sobSquash is the PR's commit on main. The judges' tests read the budget test there.
	sobSquash = "bed9b2e6614e18bb89e727aa93c70ed7333bc7ed"

	sobOpenFile = "src/harness/internal/session/store/sqlite/open.go"
	sobNumstat  = "17\t0\t" + sabRecordFile + "\n147\t35\t" + sabBudgetFile + "\n"

	// The commands of P-244 (3). Those of (b) to (e) are P-235 (3)'s: sabThree, sabOnce
	// and sabStatic.
	sobRuleTest = "TestOpenBudgetTellsASlowDiskFromASlowStore"
	sobUnit     = "GOWORK=off go -C src/harness test -count=1 -v -run '^" + sobRuleTest + "$' ./internal/session/store/sqlite"

	sobDiskFig, sobMemoryFig = "open's disk work", "open (no disk)"
	sobNoMemory              = "F-2 no memory file system for the opens: "
	sobTail                  = 400 * time.Millisecond // (c), every tenth new store
	sobSlow                  = 600 * time.Millisecond // (d), every new store
)

var sob *mcrSuite

// ---- a run of TestBudgetStoreAppend, here or in the block ----

func sobOverOpen(p sabPass) bool {
	return slices.ContainsFunc(p.over, func(l string) bool { return strings.HasPrefix(l, "open p95 = ") })
}

// sobFits: the pass's budget lines and result are those P-244 (2) gives its figures. The
// rule is written again here, so a test that forgets one of its limits is found. The
// append rule did not change: sab judges the rest of the pass, with the opens in budget.
func sobFits(p sabPass, host string) error {
	const budget = 250 * time.Millisecond
	open, disk := p.figs[sabOpenFig], p.figs[sobDiskFig]
	mem, measured := p.figs[sobMemoryFig]
	if open.n != 100 || disk.n != 100 {
		return fmt.Errorf("the figures %q and %q have n=%d and n=%d, want 100", sabOpenFig, sobDiskFig, open.n, disk.n)
	}
	rest := p
	rest.other = slices.DeleteFunc(slices.Clone(p.other), func(l string) bool { return strings.HasPrefix(l, sobNoMemory) })
	noted := len(p.other) - len(rest.other)
	if linux := host != "Windows"; noted > 1 || (measured || noted == 1) != linux || measured && (noted == 1 || mem.n != 100) {
		return fmt.Errorf("on %s the pass has %q %v and %d lines %q", host, sobMemoryFig, mem, noted, sobNoMemory)
	}
	explained := open.p95 <= 4*disk.p95 && open.p50 <= 2*disk.p50+budget/4 &&
		(host == "Windows" || measured && mem.p95 <= budget/4)
	if open.p95 > budget && !explained {
		want := fmt.Sprintf("open p95 = %v, over its budget of %v", open.p95, budget)
		if len(p.over) == 0 || p.over[0] != want || p.result != "FAIL" {
			return fmt.Errorf("the pass ends in %q with the budget lines %q; its figures ask for FAIL with %q", p.result, p.over, want)
		}
		if rest.over = p.over[1:]; len(rest.over) == 0 {
			rest.result = "PASS"
		}
	}
	rest.figs = maps.Clone(p.figs)
	rest.figs[sabOpenFig] = sabFig{n: 20}
	return rest.fits(host)
}

// sobPasses: the run made n passes, each fits its figures, and the exit code is theirs.
func sobPasses(r sabRun, n int) ([]sabPass, error) {
	ps, err := sabPasses(r.out)
	if err == nil && len(ps) != n {
		err = fmt.Errorf("%d passes of %s, want %d", len(ps), sabStoreTest, n)
	}
	code := 0
	for _, p := range ps {
		err = errors.Join(err, sobFits(p, r.host))
		if len(p.over) > 0 {
			code = 1
		}
	}
	if err == nil && r.code != code {
		err = fmt.Errorf("exit code %d, want %d", r.code, code)
	}
	if err != nil {
		return nil, fmt.Errorf("%s on %s: %w\n%s", r.cmd, r.host, err, strings.Join(r.out, "\n"))
	}
	return ps, nil
}

// sobSlowed: the open budget refused the one pass, and figure saw the delay. A smaller
// one means go did not read the overlay (P-244 (3)).
func sobSlowed(r sabRun, what string, figure func(sabPass) time.Duration, delay time.Duration) error {
	ps, err := sobPasses(r, 1)
	if err != nil {
		return err
	}
	if got := figure(ps[0]); !sobOverOpen(ps[0]) || got < delay {
		return fmt.Errorf("budget lines %q with %s of %v, want an open p95 line and at least %v", ps[0].over, what, got, delay)
	}
	return nil
}

func sobSlowTail(r sabRun) error {
	return sobSlowed(r, "a p95 without a disk", func(p sabPass) time.Duration { return p.figs[sobMemoryFig].p95 }, sobTail)
}

func sobSlowStore(r sabRun) error {
	return sobSlowed(r, "an open median", func(p sabPass) time.Duration { return p.figs[sabOpenFig].p50 }, sobSlow)
}

func sobUnitPasses(r sabRun) error {
	if r.code != 0 || ptsCount(r.out, "--- PASS: "+sobRuleTest+" (") != 1 || ptsCount(r.out, "--- ") != 1 {
		return fmt.Errorf("%s on %s exits %d, want 0 with one PASS line:\n%s", r.cmd, r.host, r.code, strings.Join(r.out, "\n"))
	}
	return nil
}

// ---- the budget test's source ----

var sobSample = regexp.MustCompile(`^(\d+)/(\d+)$`)

// sobCases is the plan's table as the rule's test writes its cases.
func sobCases(table [][]string) ([]string, error) {
	yes := map[string]string{"yes": "true", "no": "false"}
	ms := func(n string) string {
		if n == "1" {
			return "ms"
		}
		return n + "*ms"
	}
	var cases []string
	for _, row := range table {
		if len(row) != 6 || yes[row[4]] == "" || yes[row[5]] == "" {
			return nil, fmt.Errorf("the table has the row %q", row)
		}
		c := fmt.Sprintf("{%q", row[0])
		for i, cell := range row[1:4] {
			m := sobSample.FindStringSubmatch(cell)
			switch {
			case i == 2 && cell == "none":
				c += ", nil"
			case i == 2 && cell == "10/20":
				c += ", fast"
			case m != nil:
				c += fmt.Sprintf(", samples(%s, %s)", ms(m[1]), ms(m[2]))
			default:
				return nil, fmt.Errorf("the table has the cell %q in the row %q", cell, row)
			}
		}
		cases = append(cases, c+", "+yes[row[4]]+", "+yes[row[5]]+"}")
	}
	return cases, nil
}

func sobRuled(f sabFile, table [][]string) error {
	want, err := sobCases(table)
	if err != nil {
		return err
	}
	if len(want) != 8 {
		return fmt.Errorf("the table has %d cases, want 8", len(want))
	}
	return errors.Join(
		sabSame("the cases of "+sobRuleTest, f.cases[sobRuleTest], want...),
		ptsHas(f.funcs[sobRuleTest], "const ms = time.Millisecond", "fast := samples(10*ms, 20*ms)",
			"if got := openOverBudget(c.opens, c.disk, c.memory, 250*ms, c.memoryNeeded); got != c.over { t.Errorf("),
		ptsHas(f.funcs["samples"], "func samples(median, tail time.Duration) []time.Duration {",
			"slices.Repeat([]time.Duration{median}, 90), slices.Repeat([]time.Duration{tail}, 10)"))
}

func sobEnforced(f sabFile) error {
	return ptsHas(f.funcs[sabStoreTest],
		`if openOverBudget(open, openDisk, openMemory, budgetOpenP95, runtime.GOOS == "linux") { t.Errorf("open p95 = %v, over its budget of %v", p(open, .95), budgetOpenP95) }`)
}

// ---- the block ----

// sobParse reads the block with sab's parser, which looks for its own heading.
func sobParse(desc string) (sabBlock, error) {
	lines, n := strings.Split(desc, "\n"), 0
	for i, l := range lines {
		if l == sobHeading {
			n++
			lines[i] = sabHeading
		}
	}
	if n != 1 {
		return sabBlock{}, fmt.Errorf("the PR description has %d %q blocks, want one", n, sobHeading)
	}
	return sabParse(strings.Join(lines, "\n"))
}

func sobQuotesUnit(b sabBlock) error {
	var errs []error
	for _, host := range []string{"Windows", "WSL"} {
		runs := b.of(sobUnit, host)
		if len(runs) == 0 {
			errs = append(errs, fmt.Errorf("the block quotes no run of (a) on %s", host))
		}
		for _, r := range runs {
			errs = append(errs, sobUnitPasses(r))
		}
	}
	return errors.Join(errs...)
}

// sobRepeats is how often P-244 (3) (b) lets the budget command be repeated on a host.
const sobRepeats = 2

// sobQuotesBudget: on each host the last run of (b) passes. Only a failed run may be
// repeated, so every run before it fails, on another check than the open budget.
func sobQuotesBudget(b sabBlock) error {
	var errs []error
	for _, host := range []string{"Windows", "WSL"} {
		runs := b.of(sabThree, host)
		if len(runs) == 0 || len(runs) > 1+sobRepeats {
			errs = append(errs, fmt.Errorf("the block quotes %d runs of (b) on %s, want one and at most %d repeats", len(runs), host, sobRepeats))
		}
		for i, r := range runs {
			ps, err := sobPasses(r, 3)
			if last := i == len(runs)-1; err == nil && (r.code == 0) != last {
				err = fmt.Errorf("run %d of the %d of (b) on %s exits %d, want 0 of the last alone", i+1, len(runs), host, r.code)
			}
			if slices.ContainsFunc(ps, sobOverOpen) {
				err = fmt.Errorf("a run of (b) on %s fails on open p95:\n%s", host, strings.Join(r.out, "\n"))
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// (c) and (d) are one command with an overlay file of their host.
var (
	sobLinuxOverlay   = regexp.MustCompile(`^GOFLAGS=-overlay=/\S+ `)
	sobWindowsOverlay = regexp.MustCompile(`^GOFLAGS=-overlay=[A-Z]:\\\S+ `)
)

func sobQuotesSlowed(b sabBlock, what, host string, overlay *regexp.Regexp, judge func(sabRun) error) error {
	r, err := b.once(what, host, func(cmd string) bool {
		at := overlay.FindString(cmd)
		return at != "" && cmd[len(at):] == sabOnce
	})
	if err != nil {
		return err
	}
	return judge(r)
}

func sobQuotesTail(b sabBlock) error {
	return sobQuotesSlowed(b, "c", "WSL", sobLinuxOverlay, sobSlowTail)
}

func sobQuotesStore(b sabBlock) error {
	return sobQuotesSlowed(b, "d", "Windows", sobWindowsOverlay, sobSlowStore)
}

func sobQuotesStatic(b sabBlock) error {
	r, err := b.once("e", "", func(cmd string) bool { return cmd == sabStatic })
	if err == nil && r.code != 0 {
		err = fmt.Errorf("the block gives (e) exit code %d:\n%s", r.code, strings.Join(r.out, "\n"))
	}
	return err
}

// ---- the steps ----

type sobWorld struct {
	s *mcrSuite

	dir  string // scenario 1's checkout
	unit sabRun
	file sabFile

	wslDir, wslGo string // in the distribution: holds the checkout r; go's directory
	run           sabRun
	pass          sabPass

	block    sabBlock
	ancestor mcrRun
	numstat  string
}

// haveHead has the PR's head, and with it C, in this clone.
func (w *sobWorld) haveHead() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", sobHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", sobPR))
	}
	return err
}

func (w *sobWorld) headCheckout() (err error) {
	if err := w.haveHead(); err != nil {
		return err
	}
	w.dir, err = w.s.checkout(sobHead)
	return err
}

func (w *sobWorld) runUnit() error {
	r, err := (&ptsWorld{s: w.s}).run(w.dir, sobUnit, "")
	w.unit = sabRun{host: "this host", cmd: sobUnit, out: ptsLines(r), code: r.code}
	return err
}

func (w *sobWorld) readFile() error {
	src, err := os.ReadFile(filepath.Join(w.dir, filepath.FromSlash(sabBudgetFile)))
	if err != nil {
		return err
	}
	w.file, err = sabRead(string(src))
	return err
}

func (w *sobWorld) casesOK(table *godog.Table) error {
	var rows [][]string
	for _, r := range table.Rows[1:] {
		var row []string
		for _, c := range r.Cells {
			row = append(row, c.Value)
		}
		rows = append(rows, row)
	}
	return sobRuled(w.file, rows)
}

func (w *sobWorld) wsl(script string, args ...string) (mcrRun, error) {
	return (&sabWorld{s: w.s}).wsl(script, args...)
}

// wslCheckout is a clean checkout of C, removed when the suite ends.
func (w *sobWorld) wslCheckout() error {
	const missing = "fail (preflight: service:linux-wsl): %w"
	if _, err := exec.LookPath("wsl.exe"); err != nil {
		return fmt.Errorf(missing, err)
	}
	if err := w.haveHead(); err != nil {
		return err
	}
	common, err := w.s.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	r, err := w.wsl(sabSetup, strings.TrimSpace(common), sobC)
	if err != nil {
		return err
	}
	if err := ptsZero(r); err != nil {
		return fmt.Errorf(missing, err)
	}
	for _, l := range ptsLines(r) {
		if v, ok := strings.CutPrefix(l, "dir="); ok {
			w.wslDir = v
		} else if v, ok := strings.CutPrefix(l, "go="); ok {
			w.wslGo = v
		}
	}
	if !strings.Contains(w.wslDir, "/.cache/dsh-e2e/sab.") || w.wslGo == "" {
		return fmt.Errorf("the checkout in %s printed no directory:\n%s", dbcDistro, r.out)
	}
	dir := w.wslDir
	w.s.t.Cleanup(func() { _ = exec.Command("wsl.exe", "-d", dbcDistro, "-e", "rm", "-rf", dir).Run() })
	fmt.Printf("    | %s in %s, %s\n", sobC, dir, w.wslGo)
	return nil
}

// sobDelayed is open.go with P-244 (3) (c)'s delay as the first statement of Open.
func sobDelayed(src string) (string, error) {
	const fn = "\nfunc Open(ctx context.Context, path string, opts ...Option) (*Store, error) {\n"
	if strings.Count(src, fn) != 1 || strings.Count(src, "\n\t\"os\"\n") != 1 || strings.Count(src, "\n\t\"time\"\n") != 1 {
		return "", fmt.Errorf("open.go has another form than the delay needs")
	}
	return strings.Replace(src, fn, fn+`	if _, err := os.Stat(path); err != nil {
		if slowOpens++; slowOpens%10 == 0 {
			time.Sleep(400 * time.Millisecond)
		}
	}
`, 1) + "\nvar slowOpens int\n", nil
}

func (w *sobWorld) delayedOpen() error {
	src, err := w.s.git("show", sobC+":"+sobOpenFile)
	if err != nil {
		return err
	}
	if src, err = sobDelayed(src); err != nil {
		return err
	}
	// The distribution reads the file by its long path.
	tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
	if err != nil {
		return err
	}
	file := filepath.Join(tmp, "open.go")
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		return err
	}
	r, err := w.wsl(strings.ReplaceAll(sabOverlay, "handles.go", "open.go"), w.wslDir, file, sobOpenFile)
	if err != nil {
		return err
	}
	fmt.Printf("    | %s\n", strings.Join(ptsLines(r), "\n    | "))
	return ptsZero(r)
}

func (w *sobWorld) runDelayed() error {
	r, err := w.wsl(sabBudgetEnv+sabOnce, w.wslDir+"/r", "-overlay="+w.wslDir+"/overlay.json", w.wslGo)
	if err != nil {
		return err
	}
	w.run = sabRun{host: "WSL", cmd: sabOnce, out: ptsLines(r), code: r.code}
	fmt.Printf("    | %s\n    | exit %d\n", strings.Join(w.run.out, "\n    | "), r.code)
	ps, err := sobPasses(w.run, 1)
	if err == nil {
		w.pass = ps[0]
	}
	return err
}

func (w *sobWorld) exitsOne() error {
	if w.run.code != 1 {
		return fmt.Errorf("it exits %d", w.run.code)
	}
	return nil
}

func (w *sobWorld) overOpen() error {
	if !sobOverOpen(w.pass) || !strings.HasSuffix(w.pass.over[0], ", over its budget of 250ms") {
		return fmt.Errorf("the budget lines are %q, want one of open p95 with its budget of 250ms", w.pass.over)
	}
	return nil
}

func (w *sobWorld) diskWork() error {
	if n := w.pass.figs[sobDiskFig].n; n != 100 {
		return fmt.Errorf("the line \"F-2 %s\" has n=%d, want 100", sobDiskFig, n)
	}
	return nil
}

// livePR finds the stage's one PR on GitHub and holds the pinned head to it.
func (w *sobWorld) livePR() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", sobBranch, "--state", "all", "--json", "number,headRefOid")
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
	if len(prs) != 1 || prs[0].Number != sobPR || prs[0].HeadRefOid != sobHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s that scenario 1 checks out", sobBranch, prs, sobPR, sobHead)
	}
	if err := w.haveHead(); err != nil {
		return err
	}
	w.s.pr, w.s.head = sobPR, sobHead
	// With s.head set, Stage 22.1's step only fetches origin/main.
	return (&mcrRepair{s: w.s}).fetched()
}

func (w *sobWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	if w.block, err = sobParse(desc); err == nil && w.block.c != sobC {
		err = fmt.Errorf("the block names C %s, scenario 2 checks out %s", w.block.c, sobC)
	}
	return err
}

func (w *sobWorld) runAncestor() (err error) {
	w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, w.s.head)
	return err
}

func (w *sobWorld) runNumstat() (err error) {
	w.numstat, err = w.s.git("diff", "--no-ext-diff", "--no-color", "--numstat", "origin/main..."+w.block.c, "--", ".", ":(exclude)"+sobE2E+"*")
	return err
}

func (w *sobWorld) twoFiles() error {
	if w.numstat != sobNumstat {
		return fmt.Errorf("the numstat output is:\n%s\nwant:\n%s", w.numstat, sobNumstat)
	}
	return w.block.quotesNumstat(w.numstat)
}

func InitializeScenario_evidence_record_repair_recovery_store_open_budget_test_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, sob.kw)
	step := func(text string, fn any) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &sobWorld{s: sob}

	step("a clean checkout of this stage's PR head", w.headCheckout)
	step(`"`+sobUnit+`" runs there`, w.runUnit)
	step("<budget test> is read there", w.readFile)
	step(`the command exits 0 with "--- PASS: `+sobRuleTest+`"`, func() error { return sobUnitPasses(w.unit) })
	step("its eight cases are P-244 (2)'s table, each 90 samples of a median and 10 of a tail, in ms, with a budget of 250:", w.casesOK)
	step("budgetOpenP95 is 250 ms, budgetAppendP95Default 10 ms, budgetAppendP95OnWindows 30 ms and budgetAppendFlushP95 50 ms", func() error { return w.file.budgets() })
	step(sabStoreTest+" calls t.Errorf when openOverBudget returns true", func() error { return sobEnforced(w.file) })

	step("a clean checkout of C in the lane's WSL distribution", w.wslCheckout)
	step("outside it, a copy of open.go that delays every tenth new store by 400 ms and the overlay file of P-244 (3) (c)", w.delayedOpen)
	step(`"`+sabOnce+`" runs there with "GOFLAGS=-overlay=<that overlay file>"`, w.runDelayed)
	step("it exits 1", w.exitsOne)
	step(`its output holds a line with "open p95 = " and "over its budget of 250ms"`, w.overOpen)
	step(`it holds an "F-2 open's disk work" line`, w.diskWork)
	step(`it holds an "F-2 open (no disk)" line whose p95 is at least 400 ms`, func() error { return sobSlowTail(w.run) })

	step("this stage's PR head with origin/main fetched", w.livePR)
	step("the PR's Open budget repair (P-244) block, which names C", w.readBlock)
	step(`"git merge-base --is-ancestor <C> <PR head>" is run`, w.runAncestor)
	step(`"git diff --numstat origin/main...<C>" is run, leaving out this stage's e2e files`, w.runNumstat)
	step("the first exits 0", func() error { return ptsZero(w.ancestor) })
	step("the numstat equals the one the block quotes and names only <budget test> with 147 added and 35 deleted lines and <evidence file> with 17 added and 0 deleted lines", w.twoFiles)
	step("the block quotes P-244 (3) (a) with exit code 0, on Windows and in WSL each", func() error { return sobQuotesUnit(w.block) })
	step(`it quotes a run of (b) with exit code 0 and three "--- PASS: `+sabStoreTest+` (" lines, on Windows and in WSL each, and before it on each host at most two other runs of (b), each with its failing line, none of which is an "open p95" line`,
		func() error { return sobQuotesBudget(w.block) })
	step(`it quotes (c) once, in WSL, with exit code 1, its "open p95 = " line and a p95 of at least 400 ms without a disk`, func() error { return sobQuotesTail(w.block) })
	step(`it quotes (d) once, on Windows, with exit code 1, its "open p95 = " line and an open median of at least 600 ms`, func() error { return sobQuotesStore(w.block) })
	step("it quotes (e) once, with exit code 0", func() error { return sobQuotesStatic(w.block) })
}

func TestE2E_evidence_record_repair_recovery_store_open_budget_test_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(sobFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	sob = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                "evidence_record_repair_recovery_store_open_budget_test_repair_on_main",
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_store_open_budget_test_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"evidence_record_repair_recovery_store_open_budget_test_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the store open budget test repair scenarios failed")
	}
}

// ---- the judges refuse what they must ----

const (
	sobDraftDisk = "    budget_test.go:413: F-2 open's disk work     n= 100 p50=50ms p95=600ms p99=610ms max=620ms\n"
	sobDraftMem  = "    budget_test.go:413: F-2 open (no disk)       n= 100 p50=3ms p95=5ms p99=6ms max=7ms\n"
	sobDraftOver = "    budget_test.go:423: open p95 = 700ms, over its budget of 250ms\n--- FAIL"
)

var (
	// One pass on Linux as the test prints it: a slow disk explains its open p95.
	sobDraftPass = sabSwap(sabDraftPass, "n=  20 p50=50.9ms p95=72.2ms p99=72.2ms max=85.4ms\n",
		"n= 100 p50=60ms p95=700ms p99=710ms max=720ms\n"+sobDraftDisk+sobDraftMem)
	sobDraftFail = sabSwap(sobDraftPass, "--- PASS", sobDraftOver)
	sobDraftTail = sabSwap(sobDraftFail, "p95=5ms", "p95=403ms")
	sobDraftNote = sabSwap(sobDraftFail, sobDraftMem, "    budget_test.go:371: "+sobNoMemory+"no space left on device\n")
	sobDraftWin  = sabSwap(sobDraftPass, sobDraftMem, "", sabDraftSync, "", sabDraftMem, "")
	sobDraftSlow = sabSwap(sobDraftWin, "p50=60ms", "p50=652ms", "--- PASS", sobDraftOver)
	// Another check of the test failed: P-244 (3) (b) lets that run be repeated.
	sobDraftFlush = sabSwap(sobDraftPass, "p50=6.2ms p95=13.2ms", "p50=6.2ms p95=51ms",
		"--- PASS", "    budget_test.go:426: append+flush p95 = 51ms, over its budget of 50ms\n--- FAIL")
)

func TestSobARunThatContradictsItsFiguresIsRefused(t *testing.T) {
	passes := func(r sabRun) error { _, err := sobPasses(r, 1); return err }
	for _, c := range []struct {
		name, host, out string
		code            int
		judge           func(sabRun) error
		ok              bool
	}{
		{"a slow disk", "WSL", sobDraftPass, 0, passes, true},
		{"a slow disk on Windows", "Windows", sobDraftWin, 0, passes, true},
		{"over on append+flush alone", "WSL", sobDraftFlush, 1, passes, true},
		{"over on open and append+flush", "WSL", sabSwap(sobDraftFlush, "p95=5ms", "p95=403ms",
			"    budget_test.go:426", "    budget_test.go:423: open p95 = 700ms, over its budget of 250ms\n    budget_test.go:426"), 1, passes, true},
		{"no memory file system for the opens", "WSL", sobDraftNote, 1, passes, true},
		{"an excess excused with no memory", "WSL", sabSwap(sobDraftNote, sobDraftOver, "--- PASS"), 0, passes, false},
		{"a slow disk refused", "WSL", sobDraftFail, 1, passes, false},
		{"a pass with exit code 1", "WSL", sobDraftPass, 1, passes, false},
		{"a slow tail that passed", "WSL", sabSwap(sobDraftPass, "p95=5ms", "p95=62.6ms"), 0, passes, false},
		{"over four times the disk that passed", "WSL", sabSwap(sobDraftPass, "p95=600ms", "p95=174ms"), 0, passes, false},
		{"a slow median that passed", "Windows", sabSwap(sobDraftWin, "p50=60ms", "p50=163ms"), 0, passes, false},
		{"an append excess not said", "WSL", sabSwap(sobDraftPass, "p95=265.1µs", "p95=2.6ms"), 0, passes, false},
		{"20 opens", "WSL", sabSwap(sobDraftPass, "n= 100", "n=  20"), 0, passes, false},
		{"no disk work", "WSL", sabSwap(sobDraftPass, sobDraftDisk, ""), 0, passes, false},
		{"neither memory figure nor reason", "WSL", sabSwap(sobDraftPass, sobDraftMem, ""), 0, passes, false},
		{"another error", "WSL", sabSwap(sobDraftPass, "--- PASS", "    budget_test.go:262: disk full\n--- FAIL"), 1, passes, false},

		{"the slow tail", "WSL", sobDraftTail, 1, sobSlowTail, true},
		{"the slow tail's overlay not read", "WSL", sabSwap(sobDraftTail, "p95=403ms", "p95=399ms"), 1, sobSlowTail, false},
		{"the slow tail accepted", "WSL", sobDraftPass, 0, sobSlowTail, false},
		{"the slow store", "Windows", sobDraftSlow, 1, sobSlowStore, true},
		{"the slow store's overlay not read", "Windows", sabSwap(sobDraftSlow, "p50=652ms", "p50=599ms"), 1, sobSlowStore, false},
	} {
		if err := c.judge(sabRun{host: c.host, cmd: "x", code: c.code, out: strings.Split(c.out, "\n")}); (err == nil) != c.ok {
			t.Errorf("%s: %v, want accepted %t", c.name, err, c.ok)
		}
	}
}

func TestSobABlockThatDoesNotProveCIsRefused(t *testing.T) {
	const c = "cccccccccccccccccccccccccccccccccccccccc"
	record := func(host, cmd, out string, code int) string {
		return fmt.Sprintf("```text\nhost: %s (go)\ncommit: %s\nstatus: []\nstarted: now\nrun: %s\n%sexit: %d\n```\n\n", host, c, cmd, out, code)
	}
	unit := "--- PASS: " + sobRuleTest + " (0.00s)\nPASS\n"
	unitWin, threeWSL := record("Windows", sobUnit, unit, 0), record("WSL", sabThree, strings.Repeat(sobDraftPass, 3), 0)
	threeWin := record("Windows", sabThree, strings.Repeat(sobDraftWin, 3), 0)
	tail := record("WSL", "GOFLAGS=-overlay=/o.json "+sabOnce, sobDraftTail, 1)
	slow := record("Windows", `GOFLAGS=-overlay=E:\o.json `+sabOnce, sobDraftSlow, 1)
	static := record("Windows", sabStatic, "harness-gate: PASSED all 3 gates\n", 0)
	good := "## [impl] x\n\n" + sobHeading + "\n\nC: `" + c + "`\n\n`git diff --numstat origin/main..." + c + "`:\n\n```text\n" + sobNumstat + "```\n\n" +
		unitWin + record("WSL", sobUnit, unit, 0) + threeWin + threeWSL + tail + slow + static
	judge := func(desc string) error {
		b, err := sobParse(desc)
		if err != nil {
			return err
		}
		return errors.Join(b.quotesNumstat(sobNumstat), sobQuotesUnit(b), sobQuotesBudget(b), sobQuotesTail(b), sobQuotesStore(b), sobQuotesStatic(b))
	}
	late := record("WSL", sabThree, sobDraftFlush+strings.Repeat(sobDraftPass, 2), 1)
	lateWin := record("Windows", sabThree, sabSwap(sobDraftFlush, sobDraftMem, "", sabDraftSync, "", sabDraftMem, "")+strings.Repeat(sobDraftWin, 2), 1)
	for name, desc := range map[string]string{
		"the block":                              good,
		"a run of (b) repeated for append+flush": sabSwap(good, threeWSL, late+threeWSL),
		"(b) repeated twice on each host":        sabSwap(good, threeWin, lateWin+lateWin+threeWin, threeWSL, late+late+threeWSL),
	} {
		if err := judge(desc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, swap := range map[string][2]string{
		"Stage 22.5's block":                  {sobHeading, sabHeading},
		"the block twice":                     {"## [impl] x\n", good},
		"another numstat":                     {"147\t35", "148\t35"},
		"no (a) on Windows":                   {unitWin, ""},
		"(a) skipped":                         {"--- PASS: " + sobRuleTest, "--- SKIP: " + sobRuleTest},
		"no (b) in WSL":                       {threeWSL, ""},
		"(b) with two passes":                 {threeWin, record("Windows", sabThree, strings.Repeat(sobDraftWin, 2), 0)},
		"(b) failing on open":                 {threeWSL, record("WSL", sabThree, sobDraftTail+strings.Repeat(sobDraftPass, 2), 1) + threeWSL},
		"(b) that only failed":                {threeWSL, late},
		"(b) repeated three times in WSL":     {threeWSL, late + late + late + threeWSL},
		"(b) repeated three times on Windows": {threeWin, lateWin + lateWin + lateWin + threeWin},
		"(b) repeated after it passed":        {threeWSL, threeWSL + threeWSL},
		"(b) failing after it passed":         {threeWSL, threeWSL + late},
		"(b) with no failing line":            {threeWSL, record("WSL", sabThree, strings.Repeat(sobDraftPass, 3), 1) + threeWSL},
		"(c) twice":                           {tail, tail + tail},
		"(c) without its overlay":             {"GOFLAGS=-overlay=/o.json ", ""},
		"(d) missing":                         {slow, ""},
		"(d) in WSL":                          {slow, strings.Replace(slow, "host: Windows", "host: WSL", 1)},
		"(e) failed":                          {static, strings.Replace(static, "exit: 0", "exit: 1", 1)},
		"no (e)":                              {static, ""},
	} {
		if judge(sabSwap(good, swap[0], swap[1])) == nil {
			t.Errorf("%s: read as proof", name)
		}
	}
}

func TestSobABudgetTestThatChecksLessIsRefused(t *testing.T) {
	src, err := exec.Command("git", "show", sobSquash+":"+sabBudgetFile).Output()
	if err != nil {
		t.Fatal(err)
	}
	table := [][]string{
		{"at the budget", "200/250", "1/2", "none", "yes", "no"},
		{"slow store on a fast disk", "30/300", "20/40", "10/20", "yes", "yes"},
		{"slow disk", "60/700", "50/600", "10/20", "yes", "no"},
		{"slow disk, a system without a memory file system", "60/700", "50/600", "none", "no", "no"},
		{"slow disk, no usable memory file system", "60/700", "50/600", "none", "yes", "yes"},
		{"slow tail of the store on a slow disk", "60/700", "50/600", "10/500", "yes", "yes"},
		{"slower than the disk explains", "60/900", "50/200", "10/20", "yes", "yes"},
		{"slow median on a slow disk", "180/700", "50/600", "none", "no", "yes"},
	}
	good := string(src)
	judge := func(src string) error {
		f, err := sabRead(src)
		if err != nil {
			return err
		}
		return errors.Join(sobRuled(f, table), f.budgets(), sobEnforced(f))
	}
	if err := judge(good); err != nil {
		t.Fatalf("the repair: %v", err)
	}
	for name, swap := range map[string][2]string{
		"a larger open budget":           {"250 * time.Millisecond", "500 * time.Millisecond"},
		"a case in a comment":            {"\t\t{\"slow median on a slow disk\"", "\t\t// {\"slow median on a slow disk\""},
		"a refusal turned around":        {"samples(10*ms, 500*ms), true, true}", "samples(10*ms, 500*ms), true, false}"},
		"a slower fast store":            {"fast := samples(10*ms, 20*ms)", "fast := samples(10*ms, 60*ms)"},
		"cases judged by another budget": {"c.memory, 250*ms, c.memoryNeeded", "c.memory, 500*ms, c.memoryNeeded"},
		"a shorter tail":                 {"{tail}, 10)", "{tail}, 1)"},
		"an excess only logged":          {"\t\tt.Errorf(\"open p95", "\t\tt.Logf(\"open p95"},
		"memory never needed":            {`budgetOpenP95, runtime.GOOS == "linux")`, "budgetOpenP95, false)"},
		"the store for the disk":         {"openOverBudget(open, openDisk, ", "openOverBudget(open, open, "},
	} {
		if judge(sabSwap(good, swap[0], swap[1])) == nil {
			t.Errorf("%s: read as the repair", name)
		}
	}
}

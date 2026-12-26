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
	"time"

	"github.com/cucumber/godog"
)

// Stage 22.5 (P-235): the e2e suite of the store append budget test repair on main.
// Scenario 1 runs the two unit tests at the stage's PR head and reads the budget test.
// Scenarios 2 and 3 run TestBudgetStoreAppend at C in the lane's WSL distribution, on a
// store with a slow tail and with a full /dev/shm. Scenario 4 reads the PR live
// (P-87 (3)) and checks C against git and against the PR's block. The command runner,
// the gh reads and the step trace are Stage 22.1's (mcr), the runner of a quoted go
// command Stage 22.4's (pts), the distribution's name dbc's.

const (
	sabFeature = "evidence_record_repair_recovery_store_append_budget_test_repair_on_main.feature"
	sabBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-store-append-budget-test-repair-on-main"
	sabE2E     = "src/harness/test/e2e/harness-DSH-M5/evidence_record_repair_recovery_store_append_budget_test_repair_on_main"
	sabHeading = "### Append budget repair (P-235)"

	// The PR is merged, so its head and C, which are one commit, are fixed. Scenario 4
	// holds them to what gh reports and to the PR's block.
	sabPR   = 964
	sabHead = "b6c5b795cdc8cb2ce5c68d1772b54955bc7d75e1"
	sabC    = sabHead
	// sabSquash is the PR's commit on main. The judges' tests read the budget test there.
	sabSquash = "f8012e3e7e3b1f8d0ef51a14857478c38f895573"

	sabBudgetFile = "src/harness/internal/session/store/sqlite/budget_test.go"
	sabRecordFile = "docs/stories/harness-DSH-M1/evidence/DH-S-7.md"
	sabHandles    = "src/harness/internal/session/store/sqlite/handles.go"
	sabNumstat    = "18\t0\t" + sabRecordFile + "\n215\t30\t" + sabBudgetFile + "\n"
	// The blobs P-235 (2) pins. main had changed neither file since 114d1fc1.
	sabBlobs = "bcaec1722a424fff5c268f7650d6926fc819dbe9  " + sabBudgetFile + "\n" +
		"a310dcd06e69798ee8f7abb99cac44d5eb118041  " + sabRecordFile + "\n"

	sabRuleTest   = "TestAppendBudgetTellsASlowDiskFromASlowStore"
	sabMemoryTest = "TestMemoryAppendsTellsAFullFileSystemFromAStoreError"
	sabStoreTest  = "TestBudgetStoreAppend"

	// The commands of P-235 (3), as the plan and the block write them.
	sabUnits  = "GOWORK=off go -C src/harness test -count=1 -v -run '^(" + sabRuleTest + "|" + sabMemoryTest + ")$' ./internal/session/store/sqlite"
	sabThree  = "GOWORK=off go -C src/harness test -v -count=3 -p=1 -timeout 25m -run '^" + sabStoreTest + "$' ./internal/session/store/sqlite"
	sabOnce   = "GOWORK=off go -C src/harness test -v -count=1 -p=1 -timeout 25m -run '^" + sabStoreTest + "$' ./internal/session/store/sqlite"
	sabStatic = "GOWORK=off go -C tools/harness-gate run . --root ../.. --through staticcheck"
	sabFull   = `unshare -rm sh -c 'mount -t tmpfs -o size=8m none /dev/shm && GOWORK=off go -C src/harness test -v -count=1 -p=1 -timeout 25m -run "^` + sabStoreTest + `$" ./internal/session/store/sqlite'`

	sabOpenFig, sabAppendFig, sabBothFig = "open (new, migrate)", "append", "append+flush"
	sabSyncFig, sabMemoryFig             = "disk sync", "append (no disk)"
	sabDelay                             = 12 * time.Millisecond
	sabNoMemory, sabNoSpace              = "F-2 no memory file system: ", "no space left on device"
)

var sab *mcrSuite

// ---- a run of TestBudgetStoreAppend, here or in the block ----

// sabRun is one command: its host, "Windows" or "WSL", what it printed and its exit code.
type sabRun struct {
	host, cmd, commit, status string
	out                       []string
	code                      int
}

type sabFig struct {
	n        int
	p50, p95 time.Duration
}

// sabPass is one pass of the test: the figures it printed, its budget lines, its
// "no memory file system" lines, any other line it logged, and its result.
type sabPass struct {
	figs                  map[string]sabFig
	over, noMemory, other []string
	result                string
}

var (
	sabLog    = regexp.MustCompile(`^\s+budget_test\.go:\d+: (.*)$`)
	sabFigure = regexp.MustCompile(`^F-2 (.+?) +n= *(\d+) p50=(\S+) p95=(\S+) p99=\S+ max=\S+$`)
	sabOver   = regexp.MustCompile(`^(?:open|append|append\+flush) p95 = \S+, over its budget of \S+$`)
	sabResult = regexp.MustCompile(`^--- (\w+): ` + sabStoreTest + ` \(`)
)

func sabPasses(out []string) ([]sabPass, error) {
	var ps []sabPass
	for _, l := range out {
		if l == "=== RUN   "+sabStoreTest {
			ps = append(ps, sabPass{figs: map[string]sabFig{}})
			continue
		}
		if len(ps) == 0 {
			continue
		}
		p := &ps[len(ps)-1]
		if m := sabResult.FindStringSubmatch(l); m != nil {
			p.result = m[1]
		}
		m := sabLog.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if f := sabFigure.FindStringSubmatch(m[1]); f != nil {
			n, err := strconv.Atoi(f[2])
			p50, err50 := time.ParseDuration(f[3])
			p95, err95 := time.ParseDuration(f[4])
			if err := errors.Join(err, err50, err95); err != nil {
				return nil, fmt.Errorf("%q: %w", l, err)
			}
			if _, twice := p.figs[f[1]]; twice {
				return nil, fmt.Errorf("one pass prints the figure %q twice", f[1])
			}
			p.figs[f[1]] = sabFig{n, p50, p95}
		} else if sabOver.MatchString(m[1]) {
			p.over = append(p.over, m[1])
		} else if strings.HasPrefix(m[1], sabNoMemory) {
			p.noMemory = append(p.noMemory, m[1])
		} else {
			p.other = append(p.other, m[1])
		}
	}
	return ps, nil
}

func (p sabPass) overAppend() bool {
	return slices.ContainsFunc(p.over, func(l string) bool { return strings.HasPrefix(l, "append p95 = ") })
}

// fits: the pass's budget lines and result are those P-235 (2) gives its figures.
// The rule is written again here, so a test that forgets one of its limits is found.
func (p sabPass) fits(host string) error {
	const ms = time.Millisecond
	budget, need := 10*ms, []string{sabOpenFig, sabAppendFig, sabBothFig, sabSyncFig}
	if host == "Windows" {
		budget, need = 30*ms, need[:3]
	}
	for _, name := range need {
		want := 1000
		if name == sabOpenFig {
			want = 20
		}
		if p.figs[name].n != want {
			return fmt.Errorf("the figure %q has n=%d, want %d", name, p.figs[name].n, want)
		}
	}
	app, disk := p.figs[sabAppendFig], p.figs[sabSyncFig]
	mem, measured := p.figs[sabMemoryFig]
	if noted := len(p.noMemory) == 1; len(p.noMemory) > 1 || (measured || noted) != (host != "Windows") || measured && (noted || mem.n != 1000) {
		return fmt.Errorf("on %s the pass has %q %v and the lines %q", host, sabMemoryFig, mem, p.noMemory)
	}
	var want []string
	add := func(name string, got, budget time.Duration) {
		want = append(want, fmt.Sprintf("%s = %v, over its budget of %v", name, got, budget))
	}
	if got := p.figs[sabOpenFig].p95; got > 250*ms {
		add("open p95", got, 250*ms)
	}
	if got := p.figs[sabBothFig].p95; got > 50*ms {
		add("append+flush p95", got, 50*ms)
	}
	explained := measured && mem.p95 <= budget/4 && app.p95-budget <= disk.p95-budget/4 && app.p50 <= disk.p50*3/2
	if app.p95 > budget && !explained {
		add("append p95", app.p95, budget)
	}
	result := "PASS"
	if len(want) > 0 {
		result = "FAIL"
	}
	if !slices.Equal(p.over, want) || len(p.other) > 0 || p.result != result {
		return fmt.Errorf("the pass ends in %q with the budget lines %q and the lines %q; its figures ask for %s with %q", p.result, p.over, p.other, result, want)
	}
	return nil
}

// passes: the run made n passes, each fits its figures, and the exit code is theirs.
func (r sabRun) passes(n int) ([]sabPass, error) {
	ps, err := sabPasses(r.out)
	if err == nil && len(ps) != n {
		err = fmt.Errorf("%d passes of %s, want %d", len(ps), sabStoreTest, n)
	}
	code := 0
	for _, p := range ps {
		err = errors.Join(err, p.fits(r.host))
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

func (r sabRun) one() (sabPass, error) {
	ps, err := r.passes(1)
	if err != nil {
		return sabPass{}, err
	}
	return ps[0], nil
}

// slowStore: the append budget refused the store, and the run without a disk saw the
// delay. A smaller p95 there means go did not read the overlay (P-235 (3) (c)).
func (r sabRun) slowStore() error {
	p, err := r.one()
	if err != nil {
		return err
	}
	if m := p.figs[sabMemoryFig]; !p.overAppend() || m.p95 < sabDelay {
		return fmt.Errorf("budget lines %q with a p95 of %v without a disk, want an append p95 line and at least %v", p.over, m.p95, sabDelay)
	}
	return nil
}

// noMemory: /dev/shm had no room, the test said so once, and nothing excused an excess.
func (r sabRun) noMemory() error {
	p, err := r.one()
	if err != nil {
		return err
	}
	if _, measured := p.figs[sabMemoryFig]; measured || len(p.noMemory) != 1 || !strings.Contains(p.noMemory[0], sabNoSpace) {
		return fmt.Errorf("the pass has the lines %q, and a figure without a disk: %t", p.noMemory, measured)
	}
	return nil
}

func (r sabRun) unitsPass() error {
	if r.code != 0 || ptsCount(r.out, "--- PASS: "+sabRuleTest+" (") != 1 || ptsCount(r.out, "--- PASS: "+sabMemoryTest+" (") != 1 || ptsCount(r.out, "--- ") != 2 {
		return fmt.Errorf("%s on %s exits %d, want 0 with one PASS line for each of the two tests:\n%s", r.cmd, r.host, r.code, strings.Join(r.out, "\n"))
	}
	return nil
}

// ---- the budget test's source ----

// sabFile is the budget test without comments, each part on one line: its constants
// and variables, its functions, and the cases of the table each function ranges over.
type sabFile struct {
	values, funcs map[string]string
	cases         map[string][]string
}

func sabRead(src string) (sabFile, error) {
	f := sabFile{map[string]string{}, map[string]string{}, map[string][]string{}}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "budget_test.go", src, 0)
	if err != nil {
		return f, err
	}
	text := func(n ast.Node) string {
		var b bytes.Buffer
		err = errors.Join(err, format.Node(&b, fset, n))
		return strings.Join(strings.Fields(b.String()), " ")
	}
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			for _, s := range d.Specs {
				if v, ok := s.(*ast.ValueSpec); ok && len(v.Names) == 1 && len(v.Values) == 1 {
					f.values[v.Names[0].Name] = text(v.Values[0])
				}
			}
		case *ast.FuncDecl:
			name := d.Name.Name
			f.funcs[name] = text(d)
			for _, s := range d.Body.List {
				if r, ok := s.(*ast.RangeStmt); ok {
					if table, ok := r.X.(*ast.CompositeLit); ok {
						for _, e := range table.Elts {
							f.cases[name] = append(f.cases[name], text(e))
						}
					}
				}
			}
		}
	}
	return f, err
}

func sabSame(what string, got []string, want ...string) error {
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s are:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	return nil
}

// ruled is the cases of the rule's test that end in over.
func (f sabFile) ruled(over string) (rows []string) {
	for _, c := range f.cases[sabRuleTest] {
		if strings.HasSuffix(c, ", "+over+"}") {
			rows = append(rows, c)
		}
	}
	return rows
}

func (f sabFile) accepted() error {
	return errors.Join(
		sabSame("the accepted cases", f.ruled("false"),
			`{"at the budget", samples(9*ms, 10*ms), samples(ms, 2*ms), nil, false}`,
			`{"slow disk", samples(6*ms, 18*ms), samples(5*ms, 16*ms), fast, false}`),
		ptsHas(f.funcs[sabRuleTest], "const ms = time.Millisecond",
			"if got := appendOverBudget(c.appends, c.syncs, c.memory, 10*ms); got != c.over { t.Errorf("))
}

func (f sabFile) refused() error {
	if n := len(f.cases[sabRuleTest]); n != 7 {
		return fmt.Errorf("%s has %d cases, want 7", sabRuleTest, n)
	}
	return sabSame("the refused cases", f.ruled("true"),
		`{"slow store on a fast disk", samples(2*ms, 11*ms), samples(2*ms, 2*ms), fast, true}`,
		`{"slow tail of the store on a slow disk", samples(6*ms, 18*ms), samples(5*ms, 16*ms), samples(ms/5, 12*ms), true}`,
		`{"slower than the slow disk explains", samples(6*ms, 24*ms), samples(5*ms, 16*ms), fast, true}`,
		`{"two syncs on a slow disk", samples(10*ms, 20*ms), samples(5*ms, 16*ms), fast, true}`,
		`{"no memory file system", samples(6*ms, 18*ms), samples(5*ms, 16*ms), nil, true}`)
}

// sameFigures: only what the store takes without a disk tells the slow tail from the
// slow disk.
func (f sabFile) sameFigures() error {
	figures := func(name, rest string) (string, error) {
		for _, c := range f.cases[sabRuleTest] {
			if s, ok := strings.CutPrefix(c, `{"`+name+`", `); ok && strings.HasSuffix(s, rest) {
				return strings.TrimSuffix(s, rest), nil
			}
		}
		return "", fmt.Errorf("no case %q ends in %q", name, rest)
	}
	disk, err1 := figures("slow disk", ", fast, false}")
	store, err2 := figures("slow tail of the store on a slow disk", ", samples(ms/5, 12*ms), true}")
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	return sabSame("the slow tail's append and disk figures", []string{store}, disk)
}

func (f sabFile) memoryCases() error {
	return errors.Join(
		sabSame("the memory cases", f.cases[sabMemoryTest],
			`{name: "usable", room: []error{nil}, ran: true}`,
			`{name: "missing", missing: true, unusable: os.ErrNotExist}`,
			`{name: "full before the store", room: []error{syscall.ENOSPC}, unusable: syscall.ENOSPC}`,
			`{name: "full under the store", room: []error{nil, syscall.ENOSPC}, run: storeErr, ran: true, unusable: syscall.ENOSPC}`,
			`{name: "store error with room left", room: []error{nil, nil}, run: storeErr, ran: true, err: storeErr}`),
		ptsHas(f.funcs[sabMemoryTest], "times, unusable, err := memoryAppends(dir, ",
			"if !errors.Is(unusable, c.unusable) || !errors.Is(err, c.err) || ran != c.ran || looks != len(c.room) { t.Errorf(",
			"if usable := c.unusable == nil && c.err == nil; (len(times) == 1) != usable { t.Errorf("))
}

func (f sabFile) nothingLeft() error {
	return ptsHas(f.funcs[sabMemoryTest], "if left, _ := os.ReadDir(dir); len(left) != 0 { t.Errorf(")
}

func (f sabFile) budgets() error {
	var errs []error
	for name, want := range map[string]string{
		"budgetOpenP95":            "250 * time.Millisecond",
		"budgetAppendP95Default":   "10 * time.Millisecond",
		"budgetAppendP95OnWindows": "30 * time.Millisecond",
		"budgetAppendFlushP95":     "50 * time.Millisecond",
		"budgetAppendP95":          `map[bool]time.Duration{false: budgetAppendP95Default, true: budgetAppendP95OnWindows}[runtime.GOOS == "windows"]`,
	} {
		if got := f.values[name]; got != want {
			errs = append(errs, fmt.Errorf("%s is %q, want %q", name, got, want))
		}
	}
	return errors.Join(errs...)
}

func (f sabFile) compares() error {
	return ptsHas(f.funcs[sabStoreTest],
		`{"open p95", p(open, .95), budgetOpenP95}, {"append+flush p95", p(both, .95), budgetAppendFlushP95}, } { if b.got > b.budget { t.Errorf(`,
		"if appendOverBudget(appendOnly, syncs, memory, budgetAppendP95) { t.Errorf(")
}

// ---- the block ----

// sabBlock is the PR's block: C, its runs, and the fences that hold git's output, by
// the line of prose before them.
type sabBlock struct {
	c      string
	runs   []sabRun
	fences map[string]string
}

var (
	sabCLine  = regexp.MustCompile("^C: `([0-9a-f]{40})`$")
	sabExit   = regexp.MustCompile(`^exit: (\d+)$`)
	sabSlowed = regexp.MustCompile(`^GOFLAGS=-overlay=/\S+ `)
)

func sabParse(desc string) (sabBlock, error) {
	b := sabBlock{fences: map[string]string{}}
	in, fence, intro, found := false, false, "", 0
	var lines []string
	for _, l := range strings.Split(desc, "\n") {
		switch {
		case strings.HasPrefix(l, "```"):
			if fence = !fence; fence || !in {
				lines = nil
			} else if len(lines) > 0 && strings.HasPrefix(lines[0], "host: ") {
				r, err := sabRecord(lines)
				if err != nil {
					return b, err
				}
				// go refused its version and built no test: no run, and no result.
				if !(r.code == 1 && len(r.out) == 1 && strings.HasPrefix(r.out[0], "go: go.mod requires go >= ")) {
					b.runs = append(b.runs, r)
				}
			} else {
				b.fences[intro] = strings.Join(lines, "\n") + "\n"
			}
		case fence:
			lines = append(lines, l)
		case mcrHeadRe.MatchString(l):
			if in = l == sabHeading; in {
				found++
			}
		case in && strings.TrimSpace(l) != "":
			intro = l
			if m := sabCLine.FindStringSubmatch(l); m != nil {
				if b.c != "" {
					return b, fmt.Errorf("the block names C twice, %s and %s", b.c, m[1])
				}
				b.c = m[1]
			}
		}
	}
	switch {
	case found != 1:
		return b, fmt.Errorf("the PR description has %d %q blocks, want one", found, sabHeading)
	case fence:
		return b, fmt.Errorf("the PR description has an unclosed fence")
	case b.c == "":
		return b, fmt.Errorf("the block names no C")
	}
	for _, r := range b.runs {
		if r.commit != b.c || r.status != "[]" {
			return b, fmt.Errorf("%s on %s ran at %q with the status %q, not in a clean checkout of C %s", r.cmd, r.host, r.commit, r.status, b.c)
		}
	}
	return b, nil
}

// sabRecord reads a run: a header up to its "run: " line, the output, "exit: <n>" and
// what follows it.
func sabRecord(lines []string) (sabRun, error) {
	r := sabRun{code: -1}
	for i, l := range lines {
		k, v, _ := strings.Cut(l, ": ")
		switch m := sabExit.FindStringSubmatch(l); {
		case r.cmd != "" && m != nil:
			r.code, _ = strconv.Atoi(m[1])
			return r, nil
		case r.cmd != "":
			r.out = append(r.out, l)
		case k == "host":
			r.host, _, _ = strings.Cut(v, " ")
		case k == "commit":
			r.commit = v
		case k == "status":
			r.status = v
		case k == "run":
			r.cmd = v
		case k != "started":
			return r, fmt.Errorf("the header of a quoted run has the line %d %q", i+1, l)
		}
	}
	return r, fmt.Errorf("the quoted run %q gives no exit code", r.cmd)
}

// of is the runs of cmd on host.
func (b sabBlock) of(cmd, host string) (runs []sabRun) {
	for _, r := range b.runs {
		if r.host == host && r.cmd == cmd {
			runs = append(runs, r)
		}
	}
	return runs
}

// once is the one run of a command on any host, which must be host unless that is empty.
func (b sabBlock) once(what, host string, is func(cmd string) bool) (sabRun, error) {
	var runs []sabRun
	for _, r := range b.runs {
		if is(r.cmd) {
			runs = append(runs, r)
		}
	}
	if len(runs) != 1 || host != "" && runs[0].host != host {
		return sabRun{}, fmt.Errorf("the block quotes %d runs of (%s), want one %s", len(runs), what, host)
	}
	return runs[0], nil
}

// quotes: one fence follows a line that names cmd, and holds want.
func (b sabBlock) quotes(what, cmd, want string) error {
	n := 0
	for intro, got := range b.fences {
		if strings.Contains(intro, "`"+cmd+"`") {
			if n++; got != want {
				return fmt.Errorf("the block quotes the %s:\n%s\nit is here:\n%s", what, got, want)
			}
		}
	}
	if n != 1 {
		return fmt.Errorf("the block quotes the %s %d times, want once", what, n)
	}
	return nil
}

func (b sabBlock) quotesNumstat(numstat string) error {
	return b.quotes("numstat output", "git diff --numstat origin/main..."+b.c, numstat)
}

func (b sabBlock) quotesBlobs(blobs string) error {
	return b.quotes("blob ids", "git rev-parse <C>:<path>", blobs)
}

func (b sabBlock) quotesUnits() error {
	var errs []error
	for _, host := range []string{"Windows", "WSL"} {
		runs := b.of(sabUnits, host)
		if len(runs) == 0 {
			errs = append(errs, fmt.Errorf("the block quotes no run of (a) on %s", host))
		}
		for _, r := range runs {
			errs = append(errs, r.unitsPass())
		}
	}
	return errors.Join(errs...)
}

func (b sabBlock) quotesBudget() error {
	var errs []error
	for _, host := range []string{"Windows", "WSL"} {
		good := 0
		for _, r := range b.of(sabThree, host) {
			ps, err := r.passes(3)
			if err == nil && r.code == 0 {
				good++
			}
			if slices.ContainsFunc(ps, sabPass.overAppend) {
				err = fmt.Errorf("a run of (b) on %s fails on append p95:\n%s", host, strings.Join(r.out, "\n"))
			}
			errs = append(errs, err)
		}
		if good == 0 {
			errs = append(errs, fmt.Errorf("the block quotes no run of (b) on %s that passes three times", host))
		}
	}
	return errors.Join(errs...)
}

func (b sabBlock) quotesSlowStore() error {
	r, err := b.once("c", "WSL", func(cmd string) bool {
		at := sabSlowed.FindString(cmd)
		return at != "" && cmd[len(at):] == sabOnce
	})
	if err != nil {
		return err
	}
	return r.slowStore()
}

func (b sabBlock) quotesStatic() error {
	r, err := b.once("d", "", func(cmd string) bool { return cmd == sabStatic })
	if err == nil && r.code != 0 {
		err = fmt.Errorf("the block gives (d) exit code %d:\n%s", r.code, strings.Join(r.out, "\n"))
	}
	return err
}

func (b sabBlock) quotesFull() error {
	r, err := b.once("e", "WSL", func(cmd string) bool { return cmd == sabFull })
	if err != nil {
		return err
	}
	return r.noMemory()
}

// ---- the steps ----

type sabWorld struct {
	s *mcrSuite

	dir   string // scenario 1's checkout
	units sabRun
	file  sabFile

	wslDir, wslGo string // in the distribution: holds the checkout r; go's directory
	run           sabRun // of scenario 2 or 3
	pass          sabPass

	block          sabBlock
	ancestor       mcrRun
	numstat, blobs string
}

// haveHead has the PR's head, and with it C, in this clone.
func (w *sabWorld) haveHead() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", sabHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", sabPR))
	}
	return err
}

func (w *sabWorld) headCheckout() (err error) {
	if err := w.haveHead(); err != nil {
		return err
	}
	w.dir, err = w.s.checkout(sabHead)
	return err
}

func (w *sabWorld) runUnits() error {
	r, err := (&ptsWorld{s: w.s}).run(w.dir, sabUnits, "")
	w.units = sabRun{host: "this host", cmd: sabUnits, out: ptsLines(r), code: r.code}
	return err
}

func (w *sabWorld) readFile() error {
	src, err := os.ReadFile(filepath.Join(w.dir, filepath.FromSlash(sabBudgetFile)))
	if err != nil {
		return err
	}
	w.file, err = sabRead(string(src))
	return err
}

// sabSetup checks a commit out on the distribution's ext4 file system from this clone,
// and prints the directory and the go that src/harness/go.mod asks for (P-8).
const sabSetup = `set -eu
mkdir -p "$HOME/.cache/dsh-e2e"
d=$(mktemp -d "$HOME/.cache/dsh-e2e/sab.XXXXXX")
trap 'rm -rf "$d"' ERR
git init -q "$d/r"
git -C "$d/r" fetch -q --depth 1 "$(wslpath -a "$1")" "$2"
git -C "$d/r" -c advice.detachedHead=false checkout -q --detach FETCH_HEAD
test "$(git -C "$d/r" rev-parse HEAD)" = "$2"
test -z "$(git -C "$d/r" status --porcelain)"
goroot=$(cd "$d/r/src/harness" && PATH="/usr/local/go/bin:$PATH" GOWORK=off GOTOOLCHAIN=auto go env GOROOT)
printf 'dir=%s\ngo=%s\n' "$d" "$goroot/bin"`

// sabOverlay copies the changed file $2 beside the checkout under $1, writes the
// overlay file and prints what the copy changes.
const sabOverlay = `set -eu
cp "$(wslpath -a "$2")" "$1/handles.go"
printf '{"Replace": {"%s": "%s"}}\n' "$1/r/$3" "$1/handles.go" > "$1/overlay.json"
cat "$1/overlay.json"
diff "$1/r/$3" "$1/handles.go" || test $? = 1`

// sabBudgetEnv is the environment of the budget gate's child (P-194 (8)). The command
// follows it, in the repository root $1.
const sabBudgetEnv = `unset "${!GO@}" "${!DSH_@}" RUNNER_TEMP
export GOENV=off GOFLAGS="$2" GOWORK=off GOTOOLCHAIN=local
export PATH="$3:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
cd "$1" || exit 99
`

func (w *sabWorld) wsl(script string, args ...string) (mcrRun, error) {
	return w.s.run(w.s.root, nil, "wsl.exe", append([]string{"-d", dbcDistro, "-e", "bash", "-c", script, "_"}, args...)...)
}

// wslCheckout is a clean checkout of C, removed when the suite ends.
func (w *sabWorld) wslCheckout() error {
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
	r, err := w.wsl(sabSetup, strings.TrimSpace(common), sabC)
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
	fmt.Printf("    | %s in %s, %s\n", sabC, dir, w.wslGo)
	return nil
}

// sabSlow is handles.go with P-235 (3) (c)'s delay as the first statement of Append.
func sabSlow(src string) (string, error) {
	const fn, imports = "\nfunc (w *writer) Append(ctx context.Context, b store.Batch) error {\n", "\n\t\"sync/atomic\"\n"
	if strings.Count(src, fn) != 1 || strings.Count(src, imports) != 1 || strings.Contains(src, "\t\"time\"\n") {
		return "", fmt.Errorf("handles.go has another form than the delay needs")
	}
	src = strings.Replace(src, fn, fn+"\tif b.First%10 == 0 { time.Sleep(12 * time.Millisecond) }\n", 1)
	return strings.Replace(src, imports, imports+"\t\"time\"\n", 1), nil
}

func (w *sabWorld) slowHandles() error {
	src, err := w.s.git("show", sabC+":"+sabHandles)
	if err != nil {
		return err
	}
	if src, err = sabSlow(src); err != nil {
		return err
	}
	// The distribution reads the file by its long path.
	tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
	if err != nil {
		return err
	}
	file := filepath.Join(tmp, "handles.go")
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		return err
	}
	r, err := w.wsl(sabOverlay, w.wslDir, file, sabHandles)
	if err != nil {
		return err
	}
	fmt.Printf("    | %s\n", strings.Join(ptsLines(r), "\n    | "))
	return ptsZero(r)
}

// budgetRun runs the command line as the plan writes it, and reads its one pass.
func (w *sabWorld) budgetRun(line, flags string) error {
	r, err := w.wsl(sabBudgetEnv+line, w.wslDir+"/r", flags, w.wslGo)
	if err != nil {
		return err
	}
	w.run = sabRun{host: "WSL", cmd: line, out: ptsLines(r), code: r.code}
	fmt.Printf("    | %s\n    | exit %d\n", strings.Join(w.run.out, "\n    | "), r.code)
	w.pass, err = w.run.one()
	return err
}

func (w *sabWorld) runSlow() error {
	return w.budgetRun(sabOnce, "-overlay="+w.wslDir+"/overlay.json")
}

func (w *sabWorld) runFull(doc *godog.DocString) error {
	if doc.Content != sabFull {
		return fmt.Errorf("the feature gives the command %q, P-235 (3) (e) %q", doc.Content, sabFull)
	}
	return w.budgetRun(sabFull, "")
}

// figures: the pass has each of the figures, over 1000 appends.
func (w *sabWorld) figures(names ...string) func() error {
	return func() error {
		for _, name := range names {
			if n := w.pass.figs[name].n; n != 1000 {
				return fmt.Errorf("the line \"F-2 %s\" has n=%d, want 1000", name, n)
			}
		}
		return nil
	}
}

func (w *sabWorld) overAppend() error {
	if !w.pass.overAppend() {
		return fmt.Errorf("the budget lines are %q, want one of append p95", w.pass.over)
	}
	return nil
}

// strict: one has checked the exit code and every budget line against the figures, so
// what is left is that the append p95 alone decides the append line.
func (w *sabWorld) strict() error {
	p95 := w.pass.figs[sabAppendFig].p95
	if over := p95 > 10*time.Millisecond; over != w.pass.overAppend() || over && w.run.code != 1 {
		return fmt.Errorf("an append p95 of %v ends in exit code %d with the budget lines %q", p95, w.run.code, w.pass.over)
	}
	return nil
}

// livePR finds the stage's one PR on GitHub and holds the pinned head to it.
func (w *sabWorld) livePR() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", sabBranch, "--state", "all", "--json", "number,headRefOid")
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
	if len(prs) != 1 || prs[0].Number != sabPR || prs[0].HeadRefOid != sabHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s that scenario 1 checks out", sabBranch, prs, sabPR, sabHead)
	}
	if err := w.haveHead(); err != nil {
		return err
	}
	w.s.pr, w.s.head = sabPR, sabHead
	// With s.head set, Stage 22.1's step only fetches origin/main.
	return (&mcrRepair{s: w.s}).fetched()
}

func (w *sabWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	if w.block, err = sabParse(desc); err == nil && w.block.c != sabC {
		err = fmt.Errorf("the block names C %s, scenarios 2 and 3 check out %s", w.block.c, sabC)
	}
	return err
}

func (w *sabWorld) runAncestor() (err error) {
	w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, w.s.head)
	return err
}

func (w *sabWorld) runNumstat() (err error) {
	w.numstat, err = w.s.git("diff", "--no-ext-diff", "--no-color", "--numstat", "origin/main..."+w.block.c, "--", ".", ":(exclude)"+sabE2E+"*")
	return err
}

func (w *sabWorld) runBlobs() error {
	for _, path := range []string{sabBudgetFile, sabRecordFile} {
		id, err := w.s.git("rev-parse", "--verify", w.block.c+":"+path)
		if err != nil {
			return err
		}
		w.blobs += strings.TrimSpace(id) + "  " + path + "\n"
	}
	return nil
}

func (w *sabWorld) twoFiles() error {
	if w.numstat != sabNumstat {
		return fmt.Errorf("the numstat output is:\n%s\nwant:\n%s", w.numstat, sabNumstat)
	}
	return w.block.quotesNumstat(w.numstat)
}

func (w *sabWorld) sameBlobs() error {
	if w.blobs != sabBlobs {
		return fmt.Errorf("the blobs at C are:\n%s\nP-235 (2) has:\n%s", w.blobs, sabBlobs)
	}
	return w.block.quotesBlobs(w.blobs)
}

func InitializeScenario_evidence_record_repair_recovery_store_append_budget_test_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, sab.kw)
	step := func(text string, fn any) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &sabWorld{s: sab}

	step("a clean checkout of this stage's PR head", w.headCheckout)
	step(`"`+sabUnits+`" runs there`, w.runUnits)
	step("<budget test> is read there", w.readFile)
	step(`the command exits 0 with one "--- PASS: " line for each of the two tests`, func() error { return w.units.unitsPass() })
	step("of the seven cases of "+sabRuleTest+" two are accepted: an append p95 at the budget, and one that a slow disk explains", func() error { return w.file.accepted() })
	step("five are refused: a slow store on a fast disk, a slow tail of the store on a slow disk, an excess larger than the disk explains, two syncs for each append on a slow disk, and an excess with no measurement without a disk",
		func() error { return w.file.refused() })
	step("the refused slow tail has the append and disk figures of the accepted slow disk, and a p95 of 12 ms without a disk", func() error { return w.file.sameFigures() })
	step("the five cases of "+sabMemoryTest+" use a usable memory file system, report as unusable one that is missing, full before the run or full during it, and return a store error as an error when room is left",
		func() error { return w.file.memoryCases() })
	step("each of the five leaves nothing behind", func() error { return w.file.nothingLeft() })
	step("budgetOpenP95 is 250 ms, budgetAppendP95Default 10 ms, budgetAppendP95OnWindows 30 ms and budgetAppendFlushP95 50 ms", func() error { return w.file.budgets() })
	step(sabStoreTest+` compares "open p95" and "append+flush p95" with their constants, and calls t.Errorf when appendOverBudget returns true`, func() error { return w.file.compares() })

	step("a clean checkout of C in the lane's WSL distribution", w.wslCheckout)
	step("outside it, a copy of handles.go that delays every tenth append by 12 ms and the overlay file of P-235 (3) (c)", w.slowHandles)
	step(`"`+sabOnce+`" runs there with "GOFLAGS=-overlay=<that overlay file>"`, w.runSlow)
	step("it exits 1", func() error {
		if w.run.code != 1 {
			return fmt.Errorf("it exits %d", w.run.code)
		}
		return nil
	})
	step(`its output holds a line with "append p95 = " and "over its budget of "`, w.overAppend)
	step(`it holds an "F-2 disk sync" line`, w.figures(sabSyncFig))
	step(`it holds an "F-2 append (no disk)" line whose p95 is at least 12 ms`, func() error { return w.run.slowStore() })

	step("this command of P-235 (3) (e) runs there from the repository root:", w.runFull)
	step(`its output holds an "F-2 append " line with n=1000 and an "F-2 disk sync" line`, w.figures(sabAppendFig, sabSyncFig))
	step(`it holds one line with "`+sabNoMemory+`" and "`+sabNoSpace+`"`, func() error { return w.run.noMemory() })
	step(`it holds no "F-2 append (no disk)" line and no "append (no disk): " line`, func() error {
		if text := strings.Join(w.run.out, "\n"); strings.Contains(text, sabMemoryFig) {
			return fmt.Errorf("the output holds %q:\n%s", sabMemoryFig, text)
		}
		return nil
	})
	step(`with an append p95 over 10 ms it exits 1 with an "append p95 = " error line, and otherwise it has no such line and exits 0 unless "open p95" or "append+flush p95" is over its budget`, w.strict)

	step("this stage's PR head with origin/main fetched", w.livePR)
	step("the PR's Append budget repair (P-235) block, which names C", w.readBlock)
	step(`"git merge-base --is-ancestor <C> <PR head>" is run`, w.runAncestor)
	step(`"git diff --numstat origin/main...<C>" is run, leaving out this stage's e2e files`, w.runNumstat)
	step(`"git rev-parse <C>:<path>" is run for the two paths`, w.runBlobs)
	step("the first exits 0", func() error { return ptsZero(w.ancestor) })
	step("the numstat equals the one the block quotes and names only <budget test> with 215 added and 30 deleted lines and <evidence file> with 18 added and 0 deleted lines", w.twoFiles)
	step("the blob ids equal the block's and P-235 (2)'s", w.sameBlobs)
	step("the block quotes P-235 (3) (a) with exit code 0, on Windows and in WSL each", func() error { return w.block.quotesUnits() })
	step(`it quotes a run of (b) with exit code 0 and three "--- PASS: `+sabStoreTest+` (" lines, on Windows and in WSL each, and every other run of (b) with its failing line, none of which is an "append p95" line`,
		func() error { return w.block.quotesBudget() })
	step(`it quotes (c) once, in WSL, with exit code 1 and its "append p95 = " and "F-2 append (no disk)" lines`, func() error { return w.block.quotesSlowStore() })
	step("it quotes (d) once, with exit code 0", func() error { return w.block.quotesStatic() })
	step(`it quotes (e) once, in WSL, with its "`+sabNoMemory+`" line`, func() error { return w.block.quotesFull() })
}

func TestE2E_evidence_record_repair_recovery_store_append_budget_test_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(sabFeature)
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	sab = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                "evidence_record_repair_recovery_store_append_budget_test_repair_on_main",
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_store_append_budget_test_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"evidence_record_repair_recovery_store_append_budget_test_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the store append budget test repair scenarios failed")
	}
}

// ---- the judges refuse what they must ----

// sabDraftPass is one pass on Linux as the test prints it: a slow disk explains its
// append p95.
const sabDraftPass = `=== RUN   TestBudgetStoreAppend
    budget_test.go:295: F-2 open (new, migrate)  n=  20 p50=50.9ms p95=72.2ms p99=72.2ms max=85.4ms
    budget_test.go:295: F-2 append               n=1000 p50=6.1ms p95=13.06ms p99=21ms max=58.7ms
    budget_test.go:295: F-2 append+flush         n=1000 p50=6.2ms p95=13.2ms p99=21.2ms max=59ms
    budget_test.go:295: F-2 disk sync            n=1000 p50=5.4ms p95=12.6ms p99=19.6ms max=1.9s
    budget_test.go:295: F-2 append (no disk)     n=1000 p50=124.5µs p95=265.1µs p99=436.1µs max=1.6ms
--- PASS: TestBudgetStoreAppend (19.11s)
`

// sabSwap replaces the first of each pair with the second, once.
func sabSwap(s string, pairs ...string) string {
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(s, pairs[i]) {
			panic(fmt.Sprintf("the draft does not hold %q", pairs[i]))
		}
		s = strings.Replace(s, pairs[i], pairs[i+1], 1)
	}
	return s
}

const (
	sabDraftSync = "    budget_test.go:295: F-2 disk sync            n=1000 p50=5.4ms p95=12.6ms p99=19.6ms max=1.9s\n"
	sabDraftMem  = "    budget_test.go:295: F-2 append (no disk)     n=1000 p50=124.5µs p95=265.1µs p99=436.1µs max=1.6ms\n"
	sabDraftOver = "    budget_test.go:317: append p95 = 13.06ms, over its budget of 10ms\n--- FAIL"
	sabDraftOpen = "    budget_test.go:315: open p95 = 251ms, over its budget of 250ms\n--- FAIL"
)

var (
	sabDraftFail = sabSwap(sabDraftPass, "--- PASS", sabDraftOver)
	sabDraftSlow = sabSwap(sabDraftFail, "p95=265.1µs", "p95=12.7ms")
	sabDraftFull = sabSwap(sabDraftFail, sabDraftMem, "    budget_test.go:275: F-2 no memory file system: write /dev/shm/x/room: no space left on device\n")
	sabDraftWin  = sabSwap(sabDraftPass, sabDraftSync, "", sabDraftMem, "")
	sabDraftLate = sabSwap(sabDraftPass, "p95=72.2ms", "p95=251ms", "--- PASS", sabDraftOpen)
)

func TestSabARunThatContradictsItsFiguresIsRefused(t *testing.T) {
	passes := func(r sabRun) error { _, err := r.one(); return err }
	slow, full := sabRun.slowStore, sabRun.noMemory
	for _, c := range []struct {
		name, host, out string
		code            int
		judge           func(sabRun) error
		ok              bool
	}{
		{"a slow disk", "WSL", sabDraftPass, 0, passes, true},
		{"30 ms on Windows", "Windows", sabDraftWin, 0, passes, true},
		{"over on open alone", "WSL", sabDraftLate, 1, passes, true},
		{"a pass with exit code 1", "WSL", sabDraftPass, 1, passes, false},
		{"a slow tail that passed", "WSL", sabSwap(sabDraftPass, "p95=265.1µs", "p95=2.6ms"), 0, passes, false},
		{"more than the disk explains", "WSL", sabSwap(sabDraftPass, "p95=12.6ms", "p95=5.5ms"), 0, passes, false},
		{"two syncs that passed", "WSL", sabSwap(sabDraftPass, "p50=6.1ms", "p50=8.2ms"), 0, passes, false},
		{"a slow disk refused", "WSL", sabDraftFail, 1, passes, false},
		{"a slow store on Windows", "Windows", sabSwap(sabDraftWin, "p95=13.06ms", "p95=31ms"), 0, passes, false},
		{"open over and not said", "WSL", sabSwap(sabDraftPass, "p95=72.2ms", "p95=251ms"), 0, passes, false},
		{"no disk sync", "WSL", sabSwap(sabDraftPass, sabDraftSync, ""), 0, passes, false},
		{"fewer appends", "WSL", sabSwap(sabDraftPass, "n=1000", "n= 100"), 0, passes, false},
		{"neither memory figure nor reason", "WSL", sabSwap(sabDraftPass, sabDraftMem, ""), 0, passes, false},
		{"another error", "WSL", sabSwap(sabDraftPass, "--- PASS", "    budget_test.go:262: disk full\n--- FAIL"), 1, passes, false},
		{"a run that never ended", "WSL", sabSwap(sabDraftPass, "--- PASS: TestBudgetStoreAppend (19.11s)\n", ""), 0, passes, false},
		{"no test", "WSL", "ok\n", 0, passes, false},

		{"the slow store", "WSL", sabDraftSlow, 1, slow, true},
		{"the overlay not read", "WSL", sabSwap(sabDraftSlow, "p95=12.7ms", "p95=11.9ms"), 1, slow, false},
		{"the slow store accepted", "WSL", sabDraftPass, 0, slow, false},

		{"a full /dev/shm", "WSL", sabDraftFull, 1, full, true},
		{"a full /dev/shm on a fast disk", "WSL", sabSwap(sabDraftFull, "p95=13.06ms", "p95=9.4ms", sabDraftOver, "--- PASS"), 0, full, true},
		{"an excess excused with no memory", "WSL", sabSwap(sabDraftFull, sabDraftOver, "--- PASS"), 0, full, false},
		{"another reason", "WSL", sabSwap(sabDraftFull, sabNoSpace, "permission denied"), 1, full, false},
		{"room after all", "WSL", sabDraftPass, 0, full, false},
	} {
		if err := c.judge(sabRun{host: c.host, cmd: "x", code: c.code, out: strings.Split(c.out, "\n")}); (err == nil) != c.ok {
			t.Errorf("%s: %v, want accepted %t", c.name, err, c.ok)
		}
	}
}

func TestSabABlockThatDoesNotProveCIsRefused(t *testing.T) {
	const c = "cccccccccccccccccccccccccccccccccccccccc"
	record := func(host, cmd, out string, code int) string {
		return fmt.Sprintf("#### x\n\n```text\nhost: %s (go)\ncommit: %s\nstatus: []\nstarted: now\nrun: %s\n%sexit: %d\nended: now\n```\n\n", host, c, cmd, out, code)
	}
	units := "--- PASS: " + sabMemoryTest + " (0.00s)\n--- PASS: " + sabRuleTest + " (0.00s)\nPASS\n"
	unitsWSL, threeWSL := record("WSL", sabUnits, units, 0), record("WSL", sabThree, strings.Repeat(sabDraftPass, 3), 0)
	threeWin := record("Windows", sabThree, strings.Repeat(sabDraftWin, 3), 0)
	slow := record("WSL", "GOFLAGS=-overlay=/o.json "+sabOnce, sabDraftSlow, 1)
	static, full := record("Windows", sabStatic, "harness-gate: PASSED all 3 gates\n", 0), record("WSL", sabFull, sabDraftFull, 1)
	good := "## [impl] x\n\n" + sabHeading + "\n\nC: `" + c + "`\n\nBlob ids at C (`git rev-parse <C>:<path>`):\n\n```text\n" + sabBlobs + "```\n\n" +
		"`git diff --numstat origin/main..." + c + "`:\n\n```text\n" + sabNumstat + "```\n\n" +
		record("Windows", sabUnits, units, 0) + unitsWSL + threeWin + threeWSL + slow + static + full +
		"```text\nhost: WSL (go)\nrun: " + sabThree + "\ngo: go.mod requires go >= 1.27.5 (running go 1.27.4; GOTOOLCHAIN=local)\nexit: 1\n```\n"
	judge := func(desc string) error {
		b, err := sabParse(desc)
		if err != nil {
			return err
		}
		return errors.Join(b.quotesNumstat(sabNumstat), b.quotesBlobs(sabBlobs), b.quotesUnits(), b.quotesBudget(), b.quotesSlowStore(), b.quotesStatic(), b.quotesFull())
	}
	late := record("WSL", sabThree, sabDraftLate+strings.Repeat(sabDraftPass, 2), 1)
	for name, desc := range map[string]string{
		"a later section":                good + "\n### Filtered e2e command (P-195)\n\n```\nhost: x\n```\n",
		"a run of (b) repeated for open": sabSwap(good, threeWSL, late+threeWSL),
	} {
		if err := judge(desc); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	for name, swap := range map[string][2]string{
		"no block":                    {sabHeading, "### Append budget repair"},
		"the block twice":             {"## [impl] x\n", good},
		"C abbreviated":               {"C: `" + c, "C: `ccccccc"},
		"another commit":              {"commit: " + c, "commit: " + strings.Repeat("d", 40)},
		"a changed checkout":          {"status: []", "status: [ M x]"},
		"another numstat":             {"215\t30", "216\t30"},
		"another blob":                {"bcaec172", "acaec172"},
		"no blobs":                    {"git rev-parse <C>:<path>", "x"},
		"no (a) in WSL":               {unitsWSL, ""},
		"(a) with a skipped test":     {"--- PASS: " + sabRuleTest, "--- SKIP: " + sabRuleTest},
		"no (b) in WSL":               {threeWSL, ""},
		"(b) with two passes":         {threeWin, record("Windows", sabThree, strings.Repeat(sabDraftWin, 2), 0)},
		"(b) failing on append":       {threeWSL, record("WSL", sabThree, sabDraftSlow+strings.Repeat(sabDraftPass, 2), 1) + threeWSL},
		"(b) that only failed":        {threeWSL, late},
		"(b) with no failing line":    {threeWSL, record("WSL", sabThree, strings.Repeat(sabDraftPass, 3), 1) + threeWSL},
		"(c) twice":                   {slow, slow + slow},
		"(c) without its overlay":     {"GOFLAGS=-overlay=/o.json ", ""},
		"(c) on Windows":              {slow, strings.Replace(slow, "host: WSL", "host: Windows", 1)},
		"(d) failed":                  {static, strings.Replace(static, "exit: 0", "exit: 1", 1)},
		"no (e)":                      {full, ""},
		"(e) with room":               {full, record("WSL", sabFull, sabDraftPass, 0)},
		"a run with no exit code":     {static, strings.Replace(static, "exit: 0\n", "", 1)},
		"a refusal for another cause": {"go: go.mod requires go >= 1.27.5", "go: cannot find main module"},
		"a fence never closed":        {"exit: 1\n```\n", "exit: 1\n"},
	} {
		if judge(sabSwap(good, swap[0], swap[1])) == nil {
			t.Errorf("%s: read as proof", name)
		}
	}
}

func TestSabABudgetTestThatChecksLessIsRefused(t *testing.T) {
	src, err := exec.Command("git", "show", sabSquash+":"+sabBudgetFile).Output()
	if err != nil {
		t.Fatal(err)
	}
	good := string(src)
	judge := func(src string) error {
		f, err := sabRead(src)
		if err != nil {
			return err
		}
		return errors.Join(f.accepted(), f.refused(), f.sameFigures(), f.memoryCases(), f.nothingLeft(), f.budgets(), f.compares())
	}
	if err := judge(good); err != nil {
		t.Fatalf("the repair: %v", err)
	}
	for name, swap := range map[string][2]string{
		"a larger open budget":       {"250 * time.Millisecond", "500 * time.Millisecond"},
		"a larger append budget":     {"= 10 * time.Millisecond", "= 20 * time.Millisecond"},
		"Windows' budget everywhere": {"false: budgetAppendP95Default", "false: budgetAppendP95OnWindows"},
		"a case in a comment":        {"\t\t{\"no memory file system\"", "\t\t// {\"no memory file system\""},
		"a refusal turned around":    {"samples(ms/5, 12*ms), true}", "samples(ms/5, 12*ms), false}"},
		"an easier slow tail":        {"samples(ms/5, 12*ms)", "samples(ms/5, 30*ms)"},
		"cases not judged":           {"got != c.over", "got && !got"},
		"a store error unusable":     {"ran: true, err: storeErr}", "ran: true, unusable: storeErr}"},
		"files left behind":          {"len(left) != 0", "len(left) > 9"},
		"open not compared":          {"\t\t{\"open p95\", p(open, .95), budgetOpenP95},\n", ""},
		"flush not compared":         {"budgetAppendFlushP95},", "time.Hour},"},
		"an excess only logged":      {"\t\tt.Errorf(\"append p95", "\t\tt.Logf(\"append p95"},
		"the disk for the memory":    {"appendOverBudget(appendOnly, syncs, memory, ", "appendOverBudget(appendOnly, syncs, syncs, "},
	} {
		if judge(sabSwap(good, swap[0], swap[1])) == nil {
			t.Errorf("%s: read as the repair", name)
		}
	}
}

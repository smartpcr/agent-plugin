//go:build e2e

package e2e

// Stage 10.2's mixed changed-coverage scenario (P-141 (3b) (v), (vi), (3d)):
// each run the *Changed coverage (P-141)* block lists gets its own outcome
// derived again from its quoted changed-coverage: lines and its exit code,
// and the recorded outcome, (iii) count and go test outputs must agree.

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

const tmrDiscovery = "changed-coverage: not judged (limit during discovery)"

var (
	tmrFive    = []string{"ui/transcript", "x/translate", "x/translate/model", "x/translate/web", "x/translate/view"}
	tmrEntry   = regexp.MustCompile(`^(\d+)\. (\S+) `)
	tmrHead    = regexp.MustCompile("H `([0-9a-f]{40})`")
	tmrExit    = regexp.MustCompile(`, exit (\d+)(?: \([^)]*\))?:$`)
	tmrStart   = regexp.MustCompile("started `([0-9TZ:-]+)`")
	tmrOutcome = regexp.MustCompile(`^Outcome: \*\*([^*]+)\*\*`)
	tmrLine    = regexp.MustCompile(`^changed-coverage: (\S+) (?:(?:>= )?([0-9.]+)% floor (\d+) (?:partial \(.*\)|complete)|not judged \((.*)\))$`)
	tmrBinary  = regexp.MustCompile(`not judged \(test binary (\S+)\.test failed\)$`)
	tmrUnder   = regexp.MustCompile(`^[0-9.]+% < 85% of statements`)
	tmrGoTest  = regexp.MustCompile(`^(?:ok|FAIL)\s+(\S+)`)
	tmrFix     = regexp.MustCompile("^- \\*\\*Fix \\d+\\*\\* `([0-9a-f]{40})`")
)

type tmrRun struct {
	n                 int
	host, head, start string
	exit              int
	lines, outs       []string // the quoted output; the packages of the go test outputs
	recorded          string
	class, numbered   string   // derived: (i) to (iv), the expected outcome
	ps                []string // derived: every (ii) package
	outside           []string
}

func tmrIsFive(pkg string) bool {
	return slices.Contains(tmrFive, strings.TrimPrefix(pkg, tlpModule+"/internal/"))
}

// tmrParse reads the block's numbered entries, oldest first.
func tmrParse(b string) ([]tmrRun, error) {
	var runs []tmrRun
	fences := 0 // fences seen in the current entry; odd is inside one
	for _, l := range tlpLines(b) {
		if m := tmrEntry.FindStringSubmatch(l); m != nil {
			n, _ := strconv.Atoi(m[1])
			r := tmrRun{n: n, host: m[2]}
			h, e, st := tmrHead.FindStringSubmatch(l), tmrExit.FindStringSubmatch(l), tmrStart.FindStringSubmatch(l)
			if (r.host != "Windows" && r.host != "WSL") || h == nil || e == nil || st == nil || n != len(runs)+1 {
				return nil, fmt.Errorf("entry %q lacks its number in order, host, H, start or exit code", l)
			}
			r.head, r.start = h[1], st[1]
			r.exit, _ = strconv.Atoi(e[1])
			runs, fences = append(runs, r), 0
			continue
		}
		if len(runs) == 0 {
			continue
		}
		r := &runs[len(runs)-1]
		t := strings.TrimPrefix(l, "    ")
		switch {
		case strings.TrimSpace(l) == "```":
			fences++
		case fences == 1:
			r.lines = append(r.lines, t)
		case fences%2 == 1:
			if m := tmrGoTest.FindStringSubmatch(t); m != nil {
				r.outs = append(r.outs, m[1])
			}
		default:
			if m := tmrOutcome.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
				if r.recorded != "" {
					return nil, fmt.Errorf("entry %d records two outcomes", r.n)
				}
				r.recorded = m[1]
			}
		}
	}
	for _, r := range runs {
		if r.recorded == "" || len(r.lines) == 0 {
			return nil, fmt.Errorf("entry %d has no quoted output or no outcome", r.n)
		}
	}
	return runs, nil
}

// tmrDerive is (v): the first of (iv), (ii), (iii), (i) that applies. Every
// tab-indented diagnostic under a "changed-coverage: FAILED:" line is read: one
// naming a package outside the five, or one of the five other than "<x>% <
// 85%", is (iv), and so is a FAILED: line with no diagnostic under it. Two
// lines for one package of the five are an error. A (ii) run returns every
// package of the five that fails, sorted; (i) needs exit 0 and no FAILED: line.
func tmrDerive(lines []string, exit int) (class string, ps []string, outside []string, err error) {
	var cc []string
	seen := map[string]string{}
	failed, inFailed := false, false
	iv := exit != 0 && exit != 1
	failing := map[string]bool{}
	diagnostics := 0
	for _, l := range lines {
		if m := tmrBinary.FindStringSubmatch(l); m != nil && !tmrIsFive(m[1]) && !slices.Contains(outside, m[1]) {
			outside = append(outside, m[1])
		}
		if inFailed && strings.HasPrefix(l, "\t") {
			pkg, text, ok := strings.Cut(strings.TrimPrefix(l, "\t"), ": ")
			diagnostics++
			if !ok || !tmrIsFive(pkg) || !tmrUnder.MatchString(text) {
				iv = true
			} else {
				failing[pkg] = true
			}
			continue
		}
		inFailed = false
		if !strings.HasPrefix(l, "changed-coverage:") {
			continue
		}
		cc = append(cc, l)
		if strings.HasPrefix(l, "changed-coverage: FAILED:") {
			failed, inFailed = true, true
			continue
		}
		m := tmrLine.FindStringSubmatch(l)
		if m == nil || !tmrIsFive(m[1]) {
			continue
		}
		if _, dup := seen[m[1]]; dup {
			return "", nil, nil, fmt.Errorf("%s has two changed-coverage: lines", m[1])
		}
		seen[m[1]] = l
	}
	slices.Sort(outside)
	discovery := len(cc) == 1 && cc[0] == tmrDiscovery && exit == 0
	if (!discovery && len(seen) != len(tmrFive)) || failed != (exit == 1) || (failed && diagnostics == 0) {
		iv = true
	}
	iii := discovery
	for _, pkg := range slices.Sorted(maps.Keys(seen)) {
		m := tmrLine.FindStringSubmatch(seen[pkg])
		if m[4] != "" {
			if b := tmrBinary.FindStringSubmatch(seen[pkg]); b != nil && tmrIsFive(b[1]) {
				failing[b[1]] = true
			} else {
				iii = true
			}
			continue
		}
		if m[3] != "85" {
			iv = true
		}
		if x, _ := strconv.ParseFloat(m[2], 64); x < 85 {
			failing[pkg] = true
		}
	}
	switch {
	case iv:
		return "(iv)", nil, outside, nil
	case len(failing) > 0:
		return "(ii)", slices.Sorted(maps.Keys(failing)), outside, nil
	case iii:
		return "(iii)", nil, outside, nil
	case exit != 0 || failed:
		return "(iv)", nil, outside, nil
	}
	return "(i)", nil, outside, nil
}

// tmrCheck derives each run's own outcome, numbers the (iii) runs of each
// host and head in start order (vi), and checks the recorded outcomes and
// the go test outputs (3d).
func tmrCheck(runs []tmrRun) error {
	count := map[string]int{}
	for i := range runs {
		r := &runs[i]
		if i > 0 && r.start < runs[i-1].start {
			return fmt.Errorf("entry %d started %s, before entry %d", r.n, r.start, runs[i-1].n)
		}
		key := r.host + " " + r.head
		if count[key] == 3 {
			return fmt.Errorf("entry %d is a run on %s after its (iii) 3 of 3", r.n, key[:len(r.host)+13])
		}
		var err error
		if r.class, r.ps, r.outside, err = tmrDerive(r.lines, r.exit); err != nil {
			return fmt.Errorf("entry %d: %v", r.n, err)
		}
		ok := false
		switch r.class {
		case "(i)":
			r.numbered, ok = "(i) pass", r.recorded == "(i) pass"
		case "(ii)", "(iv)":
			r.numbered = r.class
			ok = strings.HasPrefix(r.recorded, r.class+" ") && !strings.Contains(r.recorded, " of 3") &&
				(r.class == "(ii)" || strings.Contains(r.recorded, "plan gap"))
		case "(iii)":
			count[key]++
			r.numbered = fmt.Sprintf("(iii) %d of 3", count[key])
			if count[key] == 3 {
				r.numbered += ": plan gap (P-141 (3b) (vi))"
			}
			ok = r.recorded == r.numbered
		}
		if !ok {
			return fmt.Errorf("entry %d is recorded %q; its lines and exit %d give %s", r.n, r.recorded, r.exit, r.numbered)
		}
		want := []string{}
		if r.class == "(iii)" {
			want = r.outside
		}
		if got := slices.Sorted(slices.Values(r.outs)); !slices.Equal(got, want) {
			return fmt.Errorf("entry %d (%s) lists go test outputs for %q; (3d) asks for %q", r.n, r.numbered, got, want)
		}
	}
	return nil
}

type tmrState struct {
	s     *tlpState
	runs  []tmrRun
	class string
	ps    []string
	out   []string
}

func (m *tmrState) read(title string) error {
	b, err := m.s.block(title)
	if err != nil {
		return err
	}
	if m.runs, err = tmrParse(b); err != nil {
		return err
	}
	if len(m.runs) == 0 {
		return fmt.Errorf("the %q block lists no run", title)
	}
	return nil
}

func (m *tmrState) outcomes() error {
	if err := tmrCheck(m.runs); err != nil {
		return err
	}
	for _, r := range m.runs {
		fmt.Printf("    | entry %d, %s on %s, exit %d: %s (recorded %q)\n", r.n, r.host, r.head[:8], r.exit, r.numbered, r.recorded)
	}
	return nil
}

type tmrFixEntry struct{ hash, text string }

// nextAfterOwn reads the lanes-end fixes and checks each run's successor
// against git (tmrSuccessors).
func (m *tmrState) nextAfterOwn(title string) error {
	b, err := m.s.block(title)
	if err != nil {
		return err
	}
	var fixes []tmrFixEntry
	for _, l := range tlpLines(b) {
		if f := tmrFix.FindStringSubmatch(l); f != nil {
			fixes = append(fixes, tmrFixEntry{hash: f[1]})
		}
		if len(fixes) > 0 {
			fixes[len(fixes)-1].text += l + "\n"
		}
	}
	chain := func(head string) ([]string, error) {
		out, err := tlpGit("rev-list", "--first-parent", head)
		return tlpLines(out), err
	}
	touches := func(fix, dir string) (bool, error) {
		out, err := tlpGit("diff", "--name-only", fix+"^", fix, "--", dir)
		return strings.TrimSpace(out) != "", err
	}
	return tmrSuccessors(m.runs, fixes, chain, touches)
}

// tmrSuccessors: a (ii) run is followed on its host by a run on another head
// whose first-parent chain holds the (ii) head and, after it, for each (ii)
// package a listed fix changing a file under its directory. A (iv) run has no
// listed fix naming its head (tmrNamesRun) and no later run on its host and head.
func tmrSuccessors(runs []tmrRun, fixes []tmrFixEntry, chain func(string) ([]string, error), touches func(fix, dir string) (bool, error)) error {
	for i, r := range runs {
		switch r.class {
		case "(iv)":
			for _, f := range fixes {
				if tmrNamesRun(f.text, r) {
					return fmt.Errorf("lanes-end fix %s is listed for entry %d's (iv) head", f.hash[:12], r.n)
				}
			}
			for _, n := range runs[i+1:] {
				if n.host == r.host && n.head == r.head {
					return fmt.Errorf("entry %d reruns entry %d's (iv) head", n.n, r.n)
				}
			}
		case "(ii)":
			j := slices.IndexFunc(runs[i+1:], func(n tmrRun) bool { return n.host == r.host })
			if j < 0 {
				return fmt.Errorf("no run follows entry %d's (ii) on %s", r.n, r.host)
			}
			n := runs[i+1+j]
			if n.head == r.head {
				return fmt.Errorf("entry %d is a second run on the (ii) head of entry %d", n.n, r.n)
			}
			c, err := chain(n.head)
			if err != nil {
				return err
			}
			at := slices.Index(c, r.head)
			if at < 0 {
				return fmt.Errorf("entry %d's head is not on entry %d's first-parent chain", r.n, n.n)
			}
			for _, p := range r.ps {
				dir := "src/harness/" + strings.TrimPrefix(p, tlpModule+"/") + "/"
				ok := false
				for _, f := range fixes {
					if !slices.Contains(c[:at], f.hash) {
						continue
					}
					if ok, err = touches(f.hash, dir); err != nil {
						return err
					} else if ok {
						break
					}
				}
				if !ok {
					return fmt.Errorf("between entry %d's and entry %d's heads no listed lanes-end fix changes %s", r.n, n.n, dir)
				}
			}
		}
	}
	return nil
}

var (
	tmrEntryRef = regexp.MustCompile(`\bentr(?:y|ies) ([0-9][0-9A-Za-z (),]*?) of \*?Changed coverage \(P-141\)`)
	tmrRunOn    = regexp.MustCompile("\\bruns? on `([0-9a-f]{7,40})`")
	tmrEntryRun = regexp.MustCompile(`\bentry ([0-9]+)'s run\b`)
	tmrNumber   = regexp.MustCompile(`\b[0-9]+\b`)
)

// tmrNamesRun: the fix text attributes itself to run r: it names r as an
// entry of the *Changed coverage (P-141)* block ("entry 2 of *Changed
// coverage (P-141)*", "entries 3 (Windows) and 4 (WSL) of ..."), as "entry
// <n>'s run", or as the run on a backticked head r's head starts with. A fix's own hash, its parent
// or a gate run number ("Test gate run 1") is metadata, not attribution.
func tmrNamesRun(text string, r tmrRun) bool {
	for _, m := range tmrEntryRef.FindAllStringSubmatch(text, -1) {
		if slices.Contains(tmrNumber.FindAllString(m[1], -1), strconv.Itoa(r.n)) {
			return true
		}
	}
	for _, m := range tmrEntryRun.FindAllStringSubmatch(text, -1) {
		if m[1] == strconv.Itoa(r.n) {
			return true
		}
	}
	for _, m := range tmrRunOn.FindAllStringSubmatch(text, -1) {
		if strings.HasPrefix(r.head, m[1]) {
			return true
		}
	}
	return false
}

func (m *tmrState) derive(exit int, doc *godog.DocString) error {
	var err error
	m.class, m.ps, m.out, err = tmrDerive(tlpLines(strings.ReplaceAll(doc.Content, `\t`, "\t")), exit)
	return err
}

func (m *tmrState) derived(class, list string) error {
	want := []string{}
	for _, p := range strings.Fields(strings.ReplaceAll(list, ",", " ")) {
		want = append(want, tlpModule+"/internal/"+p)
	}
	if m.class != class || !slices.Equal(append([]string{}, m.ps...), want) {
		return fmt.Errorf("derived %s for %q, want %s for %q", m.class, m.ps, class, want)
	}
	return nil
}

func (m *tmrState) outputs(list string) error {
	want := []string{}
	for _, p := range strings.Fields(strings.ReplaceAll(list, ",", " ")) {
		want = append(want, tlpModule+"/internal/"+p)
	}
	if m.class != "(iii)" || !slices.Equal(m.out, want) {
		return fmt.Errorf("a %s run with outside binaries %q; want (iii) with go test outputs for %q", m.class, m.out, want)
	}
	return nil
}

func tmrSteps(ctx *godog.ScenarioContext, s *tlpState) {
	m := &tmrState{s: s}
	ctx.Step(`^the "([^"]*)" block lists each run with its host, H, start, exit code, quoted changed-coverage: lines and outcome$`, m.read)
	ctx.Step(`^each run's recorded outcome is its own outcome by \(v\)'s order and \(vi\)'s count, no host and head runs after its \(iii\) 3 of 3, and only a \(iii\) run lists a go test output, one per failed binary outside the five$`, m.outcomes)
	ctx.Step(`^the next run on a \(ii\) run's host is on a later head holding a lanes-end fix the "([^"]*)" block lists under that package$`, m.nextAfterOwn)
	ctx.Step(`^this output with exit (\d+) is derived by \(v\)'s order:$`, m.derive)
	ctx.Step(`^its own outcome is "([^"]*)" for "([^"]*)"$`, m.derived)
	ctx.Step(`^it is \(iii\) with one go test output for each of "([^"]*)"$`, m.outputs)
}

const tmrPkg = "changed-coverage: github.com/smartpcr/agent-plugin/src/harness/internal/"

func tmrFixture(bin string) []string {
	notJudged := " not judged (test binary github.com/smartpcr/agent-plugin/src/harness/internal/" + bin + ".test failed)"
	return []string{
		tmrPkg + "x/translate >= 91.2% floor 85 partial (40 of 212 test binaries)",
		tmrPkg + "x/translate/model >= 88.4% floor 85 partial (41 of 212 test binaries)",
		tmrPkg + "x/translate/web" + notJudged,
		tmrPkg + "x/translate/view" + notJudged,
		tmrPkg + "ui/transcript" + notJudged,
	}
}

func TestTmrOutsideDiagnosticOutranksOwnFailure(t *testing.T) {
	stale := append(tmrFixture("x/translate/web"), "changed-coverage: FAILED: 1 of 6 changed packages", "\tgithub.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin: 86.0% reaches 85%; remove its CoverageDebt entry")
	if c, _, _, err := tmrDerive(stale, 1); c != "(iv)" || err != nil {
		t.Fatalf("coverage.go's stale-pin diagnostic outside the five with a (ii) line gave %s, %v", c, err)
	}
	own := append(tmrFixture("x/translate/web"), "changed-coverage: FAILED: 1 of 5 changed packages", "\t"+tlpModule+"/internal/x/translate/model: 80.0% < 85% of statements (8 of 10 covered)")
	if c, ps, _, _ := tmrDerive(own, 1); c != "(ii)" || !slices.Equal(ps, []string{tlpModule + "/internal/x/translate/model", tlpModule + "/internal/x/translate/web"}) {
		t.Fatalf("an own below-floor diagnostic beside a failed x/translate/web.test gave %s for %q; both fail", c, ps)
	}
	if c, _, _, _ := tmrDerive(tmrFixture("x/translate/web")[:4], 0); c != "(iv)" {
		t.Fatalf("a run missing ui/transcript's line gave %s", c)
	}
}

func TestTmrDeriveRejectsTwoLinesForOnePackage(t *testing.T) {
	lines := append(tmrFixture("x/translate/web"), tmrPkg+"x/translate >= 70.0% floor 85 partial (40 of 212 test binaries)")
	if _, _, _, err := tmrDerive(lines, 0); err == nil {
		t.Fatal("two conflicting x/translate lines derived an outcome")
	}
}

func TestTmrSuccessorsOfAFailedRun(t *testing.T) {
	ii, iv, next, fix := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40), strings.Repeat("d", 40)
	pkg := tlpModule + "/internal/x/translate/web"
	chain := func(h string) ([]string, error) { return []string{next, fix, ii}, nil }
	touches := func(f, dir string) (bool, error) {
		return f == fix && dir == "src/harness/internal/x/translate/web/", nil
	}
	runs := []tmrRun{{n: 1, host: "WSL", head: ii, class: "(ii)", ps: []string{pkg}}, {n: 2, host: "WSL", head: next, class: "(i)"}}
	fixes := []tmrFixEntry{{hash: fix, text: "- **Fix 1** `" + fix + "`\n"}}
	if err := tmrSuccessors(runs, fixes, chain, touches); err != nil {
		t.Fatalf("a fixed (ii) run: %v", err)
	}
	if err := tmrSuccessors(runs[:1], fixes, chain, touches); err == nil {
		t.Fatal("a (ii) run with no successor passed")
	}
	if err := tmrSuccessors(runs, nil, chain, touches); err == nil {
		t.Fatal("a (ii) successor with no listed fix passed")
	}
	off := func(string) ([]string, error) { return []string{next, fix}, nil }
	if err := tmrSuccessors(runs, fixes, off, touches); err == nil {
		t.Fatal("a successor whose first-parent chain lacks the (ii) head passed")
	}
	runs[0].ps = []string{tlpModule + "/internal/ui/transcript"}
	if err := tmrSuccessors(runs, fixes, chain, touches); err == nil {
		t.Fatal("a fix outside the (ii) package passed")
	}
	runs[0].ps = []string{pkg, tlpModule + "/internal/ui/transcript"}
	if err := tmrSuccessors(runs, fixes, chain, touches); err == nil {
		t.Fatal("a second (ii) package with no fix passed because the first had one")
	}
	bad := []tmrRun{{n: 1, host: "Windows", head: iv, class: "(iv)"}}
	if err := tmrSuccessors(bad, []tmrFixEntry{{hash: fix, text: "for the (iv) run on `" + iv[:7] + "`"}}, chain, touches); err == nil {
		t.Fatal("a lanes-end fix listed for a (iv) run passed")
	}
	if err := tmrSuccessors(bad, fixes, chain, touches); err != nil {
		t.Fatalf("a (iv) run with no fix: %v", err)
	}
	inside := []tmrFixEntry{{hash: fix, text: "merge `e" + iv[:7] + "f` and entry 12 of *Changed coverage (P-141)*"}}
	if err := tmrSuccessors(bad, inside, chain, touches); err != nil {
		t.Fatalf("a fix whose text holds the (iv) sha7 only inside another hash counted as naming it: %v", err)
	}
	meta := []tmrFixEntry{{hash: fix, text: "- **Fix 1** `" + fix + "` (one parent `" + iv + "`, author `forge-engineer@local`)\n    - Test gate run 1, `test-39-1.log`: entry 1 of the log\n"}}
	if err := tmrSuccessors(bad, meta, chain, touches); err != nil {
		t.Fatalf("a fix whose parent is the (iv) head and whose gate run is 1 counted as attributed to it: %v", err)
	}
	if err := tmrSuccessors(bad, []tmrFixEntry{{hash: fix, text: "after entry 1's run"}}, chain, touches); err == nil {
		t.Fatal("a fix naming the (iv) run as entry 1's run passed")
	}
	if err := tmrSuccessors(bad, []tmrFixEntry{{hash: fix, text: "for entry 1 of *Changed coverage (P-141)*"}}, chain, touches); err == nil {
		t.Fatal("a fix naming the (iv) run as entry 1 of the block passed")
	}
	if err := tmrSuccessors(bad, []tmrFixEntry{{hash: fix, text: "after entries 3 (Windows) and 1 (WSL) of *Changed coverage (P-141)*"}}, chain, touches); err == nil {
		t.Fatal("a fix naming the (iv) run in an entries list passed")
	}
}

func TestTmrDeriveNeedsExitZeroAndNoFailedLineForPass(t *testing.T) {
	five := []string{
		tmrPkg + "x/translate >= 91.2% floor 85 partial (40 of 212 test binaries)",
		tmrPkg + "x/translate/model >= 88.4% floor 85 partial (41 of 212 test binaries)",
		tmrPkg + "x/translate/web >= 88.6% floor 85 partial (42 of 212 test binaries)",
		tmrPkg + "x/translate/view >= 92.8% floor 85 partial (43 of 212 test binaries)",
		tmrPkg + "ui/transcript 86.0% floor 85 complete",
	}
	if c, _, _, err := tmrDerive(five, 0); c != "(i)" || err != nil {
		t.Fatalf("five passing lines with exit 0 gave %s, %v", c, err)
	}
	if c, _, _, _ := tmrDerive(append(five, "changed-coverage: FAILED: 1 of 6 changed packages"), 1); c != "(iv)" {
		t.Fatalf("a FAILED: line with no diagnostic under it and exit 1 gave %s", c)
	}
	if c, _, _, _ := tmrDerive(five, 1); c != "(iv)" {
		t.Fatalf("five passing lines with exit 1 gave %s", c)
	}
}

func TestTmrCheckRejectsAFourthInconclusiveRun(t *testing.T) {
	var runs []tmrRun
	for k := 1; k <= 4; k++ {
		rec := fmt.Sprintf("(iii) %d of 3", k)
		if k == 3 {
			rec += ": plan gap (P-141 (3b) (vi))"
		}
		runs = append(runs, tmrRun{n: k, host: "WSL", head: tlpFixHash, start: fmt.Sprintf("2026-12-20T0%d:00:00Z", k), lines: []string{tmrDiscovery}, recorded: rec})
	}
	if err := tmrCheck(runs[:3]); err != nil {
		t.Fatalf("three discovery-limit runs: %v", err)
	}
	if err := tmrCheck(runs); err == nil || !strings.Contains(err.Error(), "after its (iii) 3 of 3") {
		t.Fatalf("a fourth run on the head gave %v", err)
	}
}

func TestTmrCheckRejectsAMissingOrStrayGoTestOutput(t *testing.T) {
	run := tmrRun{n: 1, host: "Windows", head: tlpFixHash, lines: tmrFixture("testkit/web"), recorded: "(iii) 1 of 3"}
	if err := tmrCheck([]tmrRun{run}); err == nil {
		t.Fatal("a (iii) run through testkit/web.test with no go test output passed")
	}
	run.outs = []string{tlpModule + "/internal/testkit/web"}
	if err := tmrCheck([]tmrRun{run}); err != nil {
		t.Fatalf("with its one output: %v", err)
	}
	run.lines, run.recorded = tmrFixture("x/translate/web"), "(ii) own failure"
	if err := tmrCheck([]tmrRun{run}); err == nil {
		t.Fatal("a (ii) run listing a go test output passed")
	}
}

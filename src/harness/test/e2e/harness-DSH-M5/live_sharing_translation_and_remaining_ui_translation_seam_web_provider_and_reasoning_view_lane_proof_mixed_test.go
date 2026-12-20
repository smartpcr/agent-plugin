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
	tmrDiag    = regexp.MustCompile(`^\t(\S+): ([0-9.]+)% < `)
	tmrGoTest  = regexp.MustCompile(`^(?:ok|FAIL)\s+(\S+)`)
	tmrFix     = regexp.MustCompile("^- \\*\\*Fix \\d+\\*\\* `([0-9a-f]{40})`")
)

type tmrRun struct {
	n                  int
	host, head, start  string
	exit               int
	lines, outs        []string // the quoted output; the packages of the go test outputs
	recorded           string
	class, p, numbered string // derived: (i) to (iv), the (ii) package, the expected outcome
	outside            []string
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

// tmrDerive is (v): the first of (iv), (ii), (iii), (i) that applies.
func tmrDerive(lines []string, exit int) (class, p string, outside []string) {
	var cc []string
	failed := false
	seen := map[string]string{}
	iv := exit != 0 && exit != 1
	for _, l := range lines {
		if m := tmrBinary.FindStringSubmatch(l); m != nil && !tmrIsFive(m[1]) && !slices.Contains(outside, m[1]) {
			outside = append(outside, m[1])
		}
		if m := tmrDiag.FindStringSubmatch(l); m != nil && exit == 1 && !tmrIsFive(m[1]) {
			iv = true
		}
		if !strings.HasPrefix(l, "changed-coverage:") {
			continue
		}
		cc = append(cc, l)
		failed = failed || strings.HasPrefix(l, "changed-coverage: FAILED:")
		if m := tmrLine.FindStringSubmatch(l); m != nil && tmrIsFive(m[1]) {
			seen[m[1]] = l
		}
	}
	slices.Sort(outside)
	discovery := len(cc) == 1 && cc[0] == tmrDiscovery && exit == 0
	if !discovery && len(seen) != len(tmrFive) {
		iv = true
	}
	if iv {
		return "(iv)", "", outside
	}
	var iii bool
	pass := !failed && exit == 0
	for _, pkg := range slices.Sorted(maps.Keys(seen)) {
		m := tmrLine.FindStringSubmatch(seen[pkg])
		switch {
		case m[4] != "":
			if b := tmrBinary.FindStringSubmatch(seen[pkg]); b != nil && tmrIsFive(b[1]) {
				return "(ii)", b[1], outside
			}
			iii, pass = true, false
		default:
			x, _ := strconv.ParseFloat(m[2], 64)
			if x < 85 {
				return "(ii)", pkg, outside
			}
			pass = pass && m[3] == "85"
		}
	}
	for _, l := range lines {
		if m := tmrDiag.FindStringSubmatch(l); m != nil && tmrIsFive(m[1]) {
			return "(ii)", m[1], outside
		}
	}
	switch {
	case discovery || iii:
		return "(iii)", "", outside
	case pass:
		return "(i)", "", outside
	}
	return "(iv)", "", outside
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
		r.class, r.p, r.outside = tmrDerive(r.lines, r.exit)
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
	p     string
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

// nextAfterOwn: the next run on a (ii) run's host is on a head whose
// first-parent chain from the (ii) head holds a listed lanes-end fix that
// changes a file under the (ii) package's directory.
func (m *tmrState) nextAfterOwn(title string) error {
	b, err := m.s.block(title)
	if err != nil {
		return err
	}
	var fixes []string
	for _, l := range tlpLines(b) {
		if f := tmrFix.FindStringSubmatch(l); f != nil {
			fixes = append(fixes, f[1])
		}
	}
	for i, r := range m.runs {
		if r.class != "(ii)" {
			continue
		}
		dir := "src/harness/" + strings.TrimPrefix(r.p, tlpModule+"/") + "/"
		for _, n := range m.runs[i+1:] {
			if n.host != r.host {
				continue
			}
			if n.head == r.head {
				return fmt.Errorf("entry %d is a second run on the (ii) head of entry %d", n.n, r.n)
			}
			chain, err := tlpGit("rev-list", "--first-parent", n.head, "^"+r.head)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(fixes, func(f string) bool {
				names, _ := tlpGit("diff", "--name-only", f+"^", f, "--", dir)
				return slices.Contains(tlpLines(chain), f) && strings.TrimSpace(names) != ""
			}) {
				return fmt.Errorf("entry %d's head holds no listed lanes-end fix under %s after entry %d's (ii)", n.n, dir, r.n)
			}
			break
		}
	}
	return nil
}

func (m *tmrState) derive(exit int, doc *godog.DocString) error {
	m.class, m.p, m.out = tmrDerive(tlpLines(strings.ReplaceAll(doc.Content, `\t`, "\t")), exit)
	return nil
}

func (m *tmrState) derived(class, p string) error {
	if m.class != class || (p != "" && m.p != tlpModule+"/internal/"+p) {
		return fmt.Errorf("derived %s for %q, want %s for %q", m.class, m.p, class, p)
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
	lines := append(tmrFixture("x/translate/web"), "changed-coverage: FAILED:", "\tgithub.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin: 50.0% < 55% of statements; remove its CoverageDebt entry")
	if c, _, _ := tmrDerive(lines, 1); c != "(iv)" {
		t.Fatalf("an exit-1 diagnostic outside the five with a (ii) line gave %s", c)
	}
	if c, _, _ := tmrDerive(tmrFixture("x/translate/web")[:4], 0); c != "(iv)" {
		t.Fatalf("a run missing ui/transcript's line gave %s", c)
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

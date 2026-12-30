//go:build e2e

package e2e

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// Stage 22.19 (P-270): the e2e suite of the browser lane's click repair on main. Scenario 1
// runs the repaired tests in a clean worktree of the PR head while an overlay redraws the
// header. Scenarios 2 to 4 hold git and the PR's block (P-87 (3)) to the plan. One judge
// reads a session run here and one the block quotes. The command runner, the gh reads and the
// step trace are Stage 22.1's (mcr), the checkout Stage 22.4's (pts), the source reader tcr's.

const (
	lorName    = "evidence_record_repair_recovery_browser_lane_open_in_click_repair_on_main"
	lorBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-browser-lane-open-in-click-repair-on-main"
	lorE2E     = "src/harness/test/e2e/harness-DSH-M5/" + lorName
	lorHeading = "### Lane click repair (P-270)"

	// The PR is merged, so its head is fixed. Scenarios 2 and 4 hold it to what gh reports.
	lorPR   = 1034
	lorHead = "111322a7cf2291a1065841483250127181dedc40"

	lorWeb    = "src/harness/internal/testkit/web/"
	lorOpenIn = "lane_open_in_test.go"
	lorOpen   = "TestLaneOpenInAndCreatePlugin"
	lorToggle = "#session-panel-toggle"
	lorBoard  = "section.work-board form.wb-mode button"
	lorLost   = "Could not find node with given id"

	lorCmd = "GOWORK=off DSH_TEST_RECONNECT_SCALE=0.05 PROBE=forced go -C src/harness test -tags scenario -overlay <file> -count=10 -timeout 30m -v -run '^%s$' ./internal/testkit/web"
)

var lor *mcrSuite

// lorProbe is the forced probe that the PR's block quotes; scenario 4 compares the two.
//
//go:embed testdata/lor/forced_probe.txt
var lorProbe string

// lorSite is one repaired click: its line at B, the repaired wait that took its place (the
// nth with that name), and the first wait after it.
type lorSite struct {
	name, test, file, sel string
	click                 int
	wait                  string
	nth                   int
	next                  string
}

// lorSites are the two openings and the click that the audit calls affected.
var lorSites = []lorSite{
	{"open-in-1", lorOpen, lorOpenIn, lorToggle, 50, "the session panel open", 0, "a redraw of #session-panel"},
	{"open-in-2", lorOpen, lorOpenIn, lorToggle, 81, "the session panel open", 1, "a redraw of #session-panel"},
	{"board", "TestLaneBoardKeepsTheDraft", "lane_work_test.go", lorBoard, 311, "teamwork's turn-on button pressed", 0, "the create form"},
}

// lorAudited is one of P-270 (3)'s three clicks. old is how often the plain log of 2026-12-29
// had its control replaced within 1000 ms, as the plan states it. says is what the test puts
// before the error of this click, and of no other.
type lorAudited struct {
	site, file string
	click      int
	sel, test  string
	old        int
	says       string
}

var lorClicks = []lorAudited{
	{"forge", "lane_forge_panel_test.go", 103, lorToggle, "TestLaneForgePanelUpdatesWithoutReload", 0, "open the session panel"},
	{"plan", "lane_plan_test.go", 55, "#docks-plan-toggle", "TestLaneLiveStreamAndPlanReview", 0, "enter plan mode"},
	{"board", "lane_work_test.go", 311, lorBoard, "TestLaneBoardKeepsTheDraft", 1, "turn teamwork on"},
}

// ---- the judges of a forced session, run here or quoted ----

type lorLine struct {
	file string
	line int
	text string
}

// lorRun is one run of a test in a session: its result, its probe lines, and what the test
// said after the last of them.
type lorRun struct {
	result, test string
	probes, said []lorLine
}

var (
	lorResult = regexp.MustCompile(`^--- (PASS|FAIL|SKIP): (\w+) \(`)
	lorSaid   = regexp.MustCompile(`^\s*(\w+\.go):(\d+): (.*)$`)
	lorForced = regexp.MustCompile(`^PROBE forced (\S+) redraws=(\d+) err=(.*)$`)
)

// lorRuns splits a session at its result lines. Lines after the last one are no run.
func lorRuns(out string) (runs []lorRun) {
	var at lorRun
	for _, l := range strings.Split(out, "\n") {
		if m := lorSaid.FindStringSubmatch(l); m != nil {
			n, _ := strconv.Atoi(m[2])
			if s := (lorLine{m[1], n, m[3]}); strings.HasPrefix(m[3], "PROBE") {
				at.probes, at.said = append(at.probes, s), nil
			} else {
				at.said = append(at.said, s)
			}
		} else if m := lorResult.FindStringSubmatch(l); m != nil {
			at.result, at.test = m[1], m[2]
			runs, at = append(runs, at), lorRun{}
		}
	}
	return runs
}

// lorProbed: ten runs of the site's test, each with its one line of at least one redraw. It
// returns the redraws.
func lorProbed(r mcrRun, s lorSite) (redraws []int, err error) {
	runs := lorRuns(r.out)
	if len(runs) != 10 {
		return nil, fmt.Errorf("%s: %d runs, want 10", r.line, len(runs))
	}
	for i, run := range runs {
		if run.test != s.test || len(run.probes) != 1 {
			return nil, fmt.Errorf("%s: run %d is of %s with %d PROBE lines, want one of %s", r.line, i+1, run.test, len(run.probes), s.test)
		}
		m := lorForced.FindStringSubmatch(run.probes[0].text)
		if m == nil || m[1] != s.name || m[3] != "<nil>" || run.probes[0].file != s.file {
			return nil, fmt.Errorf("%s: run %d has the line %+v, want one of %s in %s with err=<nil>", r.line, i+1, run.probes[0], s.name, s.file)
		}
		n, err := strconv.Atoi(m[2])
		if err != nil || n < 1 {
			return nil, fmt.Errorf("%s: run %d redrew nothing: %s", r.line, i+1, run.probes[0].text)
		}
		redraws = append(redraws, n)
	}
	return redraws, nil
}

// lorHeld: the test passed ten times and its click was never lost.
func lorHeld(r mcrRun, s lorSite) error {
	if err := osgPasses(r, 10, s.test); err != nil {
		return err
	}
	if strings.Contains(r.out, lorLost) {
		return fmt.Errorf("%s says %q:\n%s", r.line, lorLost, r.out)
	}
	return nil
}

// lorBroke: the session failed, and at least one run at the click itself: the first thing the
// test said after the probe is the lost node, within the click's own statement, or the first
// wait after it that ran out.
func lorBroke(r mcrRun, s lorSite) error {
	at := 0
	for _, run := range lorRuns(r.out) {
		if run.result != "FAIL" || len(run.probes) == 0 || len(run.said) == 0 {
			continue
		}
		p, e := run.probes[len(run.probes)-1], run.said[0]
		lost := strings.Contains(e.text, lorLost) && strings.Contains(e.text, "-32000") &&
			e.file == s.file && s.click <= p.line && p.line < e.line && e.line <= s.click+4
		if lost || strings.Contains(e.text, "waited 1m0s for "+s.next) {
			at++
		}
	}
	if r.code != 1 || at == 0 {
		return fmt.Errorf("%s: exit code %d and %d failures at %s:%d, want 1 and at least one:\n%s", r.line, r.code, at, s.file, s.click, r.out)
	}
	return nil
}

// ---- the overlays ----

// lorLay puts the probe around the site's repaired wait.
func lorLay(src string, s lorSite) (string, error) {
	p, err := tcrParse(src)
	if err != nil {
		return "", err
	}
	fd, err := p.fn(s.test)
	if err != nil {
		return "", err
	}
	var waits []ast.Stmt
	for _, st := range fd.Body.List {
		if x, ok := st.(*ast.ExprStmt); ok && strings.HasPrefix(p.text(x), "r.waitFor(t, "+strconv.Quote(s.wait)+", ") {
			waits = append(waits, st)
		}
	}
	want := 0
	for _, o := range lorSites {
		if o.test == s.test {
			want++
		}
	}
	if len(waits) != want {
		return "", fmt.Errorf("%s has %d waits for %q, want %d", s.test, len(waits), s.wait, want)
	}
	from, to := p.fset.Position(waits[s.nth].Pos()).Offset, p.fset.Position(waits[s.nth].End()).Offset
	return src[:from] + fmt.Sprintf("endProbe := forcedAt(t, r, %q, %q, \"#shell-header\")\n\t", s.name, s.sel) + src[from:to] + "\n\tendProbe()" + src[to:], nil
}

// lorOverlay writes the overlay of one site: the probe as a new file, and the edited test.
func lorOverlay(dir, tmp string, s lorSite) (string, error) {
	web := filepath.Join(dir, filepath.FromSlash(lorWeb))
	b, err := os.ReadFile(filepath.Join(web, s.file))
	if err != nil {
		return "", err
	}
	src, err := lorLay(string(b), s)
	if err != nil {
		return "", err
	}
	replace := map[string]string{}
	for name, text := range map[string]string{s.file: src, "lor_probe_test.go": lorProbe} {
		copied := filepath.Join(tmp, s.name+"-"+name+".txt")
		if err := os.WriteFile(copied, []byte(text), 0o600); err != nil {
			return "", err
		}
		replace[filepath.Join(web, name)] = copied
	}
	j, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", err
	}
	file := filepath.Join(tmp, s.name+".json")
	return file, os.WriteFile(file, j, 0o600)
}

// ---- the block ----

// lorFence is one fence of the block: the part it stands in and the line that introduces it.
type lorFence struct{ part, intro, text string }

type lorBlock struct {
	b, c   string
	parts  map[string]string // the text of each part, without its fences
	fences []lorFence
}

const (
	lorCommits = "Commits"
	lorAudit   = "Audit of the three other clicks"
	lorProof   = "Local proof (P-270 (5) (a) and (b))"
	lorHosted  = "Hosted proof (P-270 (5) (c))"
	lorProbes  = "Probes"
)

var (
	lorTop   = regexp.MustCompile(`^#{1,3} `)
	lorBLine = regexp.MustCompile("(?m)^- B, [^`]*: `([0-9a-f]{40})`$")
	lorCLine = regexp.MustCompile("(?m)^- C, [^:]*: `([0-9a-f]{40})`\\.")
)

// lorParse reads the one block, which ends at the next heading of its own level or a higher one.
func lorParse(desc string) (lorBlock, error) {
	b := lorBlock{parts: map[string]string{}}
	part, intro, in, fence, found := "", "", false, false, 0
	for _, l := range strings.Split(desc, "\n") {
		switch {
		case strings.HasPrefix(l, "```"):
			if fence = !fence; fence && in {
				b.fences = append(b.fences, lorFence{part, intro, ""})
			}
		case fence:
			if in {
				b.fences[len(b.fences)-1].text += l + "\n"
			}
		case lorTop.MatchString(l):
			if in = l == lorHeading; in {
				found++
			}
		case !in:
		case strings.HasPrefix(l, "#### "):
			part, intro = strings.TrimPrefix(l, "#### "), ""
		default:
			b.parts[part] += l + "\n"
			if strings.TrimSpace(l) != "" {
				intro = l
			}
		}
	}
	bs, cs := lorBLine.FindAllStringSubmatch(b.parts[lorCommits], -1), lorCLine.FindAllStringSubmatch(b.parts[lorCommits], -1)
	if found != 1 || fence || len(bs) != 1 || len(cs) != 1 {
		return b, fmt.Errorf("the PR description has %d %q blocks (open fence: %t) that name B %d times and C %d times, want one of each", found, lorHeading, fence, len(bs), len(cs))
	}
	b.b, b.c = bs[0][1], cs[0][1]
	return b, nil
}

// fence is the one fence of a part whose introduction matches intro.
func (b lorBlock) fence(part, intro string) (string, error) {
	re, text, n := regexp.MustCompile(intro), "", 0
	for _, f := range b.fences {
		if f.part == part && re.MatchString(f.intro) {
			text, n = f.text, n+1
		}
	}
	if n != 1 {
		return "", fmt.Errorf("the part %q has %d fences under %q, want one", part, n, intro)
	}
	return text, nil
}

// ---- the audit ----

var (
	lorAuditRow = regexp.MustCompile("(?m)^\\| `(\\w+\\.go):(\\d+)`, `([^`]+)` \\| (\\d+) \\| (\\d+) of 20(?: \\([^|]*\\))? \\| (\\d+) \\| (\\d+) of 20(?:, \\d+ ms)? \\| \\*\\*([a-z ]+)\\*\\* \\|$")
	lorAuditRun = regexp.MustCompile(`(?m)^go -C \S+\\wt-B\\src\\harness test -tags scenario -overlay \S+ -count=20 -timeout 30m -v -run \^(\w+)\$ \./internal/testkit/web\nexit (\d+); (\d+) PASS, (\d+) FAIL\n((?:\w+\.go:\d+: .*\n)*)`)
	lorPending  = regexp.MustCompile(`^(\w+\.go):(\d+): PROBE pending (\S+) replaced_ms=(-1|\d+) err=<nil>$`)
	lorCited    = regexp.MustCompile("`((?:ui|testkit)/[\\w/.]+\\.(?:go|js)):(\\d+)")
	lorWaitAt   = regexp.MustCompile("The wait before it is [^.]*?\\(`:(\\d+)`\\)")
)

// lorFinding is what the block says of one audited click.
type lorFinding struct {
	of              lorAudited
	replaced        []int // one value for each run
	failed, lost    int   // failed runs, and those of them that lost this click
	verdict, reason string
}

// measure reads a session's lines. A run has one measurement, and a failed one its errors
// below that. It lost the click when the first of them is this click's own -32000 error; any
// other failure counts for no verdict. A failed run without its error could be either, so it
// is refused.
func (f *lorFinding) measure(lines []string) error {
	at := fmt.Sprintf("%s:%d", f.of.file, f.of.click)
	said := map[int]string{} // the first error of a run
	for _, l := range lines {
		if m := lorPending.FindStringSubmatch(l); m != nil && m[1]+":"+m[2] == at && m[3] == f.of.site {
			ms, _ := strconv.Atoi(m[4])
			f.replaced = append(f.replaced, ms)
			continue
		}
		run := len(f.replaced)
		if run == 0 || !lorSaid.MatchString(l) || strings.Contains(l, "PROBE") {
			return fmt.Errorf("%s: the line %q is no measurement of it and no error of a measured run", at, l)
		}
		if _, ok := said[run]; !ok {
			said[run] = l
		}
	}
	if len(said) != f.failed {
		return fmt.Errorf("%s: %d failed runs, and the errors of %d: a failure without its cause supports no verdict", at, f.failed, len(said))
	}
	for _, l := range said {
		m := lorSaid.FindStringSubmatch(l)
		// The click's report stands right below it; an overlay can move it by three lines.
		n, _ := strconv.Atoi(m[2])
		if m[1] == f.of.file && f.of.click < n && n <= f.of.click+4 && m[3] == f.of.says+": "+lorLost+" (-32000)" {
			f.lost++
		}
	}
	return nil
}

// lorVerdict is P-270 (3)'s rule. lost counts the runs that failed at that click with -32000.
func lorVerdict(replaced []int, lost, old int) (string, error) {
	if len(replaced) != 20 {
		return "", fmt.Errorf("%d counted measurements, want 20: they support no verdict", len(replaced))
	}
	if old > 0 || lost > 0 || lorSoon(replaced) > 0 {
		return "affected", nil
	}
	return "not shown", nil
}

func lorSoon(replaced []int) (n int) {
	for _, ms := range replaced {
		if ms >= 0 && ms <= 1000 {
			n++
		}
	}
	return n
}

// findings reads the audit: one session, one table row and one reason for each click.
func (b lorBlock) findings() (all []lorFinding, err error) {
	text := b.parts[lorAudit]
	if !strings.Contains(text, "20 plain runs of each test at B with `PROBE=pending`") || !strings.Contains(text, "commit `"+b.b+"`") {
		return nil, fmt.Errorf("the audit does not say that it is 20 plain runs of each test at B, %s, with PROBE=pending", b.b)
	}
	fence, err := b.fence(lorAudit, "PROBE pending")
	if err != nil {
		return nil, err
	}
	rows, sessions := lorAuditRow.FindAllStringSubmatch(text, -1), lorAuditRun.FindAllStringSubmatch(fence, -1)
	read := 0
	for _, m := range sessions {
		read += len(m[0])
	}
	if len(rows) != len(lorClicks) || len(sessions) != len(lorClicks) || read != len(fence) {
		return nil, fmt.Errorf("the audit has %d rows and %d sessions, which are %d of its %d bytes; want %d of each and nothing else", len(rows), len(sessions), read, len(fence), len(lorClicks))
	}
	for i, c := range lorClicks {
		f := lorFinding{of: c, verdict: rows[i][8]}
		at := fmt.Sprintf("%s:%d", c.file, c.click)
		pass, _ := strconv.Atoi(sessions[i][3])
		f.failed, _ = strconv.Atoi(sessions[i][4])
		if sessions[i][1] != c.test || pass+f.failed != 20 || (sessions[i][2] == "0") != (f.failed == 0) {
			return nil, fmt.Errorf("%s: the session is of %s, exit %s with %d passes and %d failures; want 20 runs of %s", at, sessions[i][1], sessions[i][2], pass, f.failed, c.test)
		}
		if err := f.measure(strings.Split(strings.TrimSuffix(sessions[i][5], "\n"), "\n")); err != nil {
			return nil, err
		}
		if err := sabSame(at+": the row's values", rows[i][1:8], c.file, strconv.Itoa(c.click), c.sel, strconv.Itoa(len(f.replaced)),
			strconv.Itoa(lorSoon(f.replaced)), strconv.Itoa(f.failed), strconv.Itoa(c.old)); err != nil {
			return nil, err
		}
		for _, l := range strings.Split(text, "\n") {
			if strings.HasPrefix(l, "- **") && strings.Contains(l, ", `"+at+"`.**") {
				f.reason += l
			}
		}
		all = append(all, f)
	}
	return all, nil
}

// sourced: the finding names a redraw and the wait before the click, and show, which gives a
// file of src/harness/internal at B, has those lines: the wait's directly before the click's.
func (f lorFinding) sourced(show func(string) (string, error)) error {
	at := fmt.Sprintf("%s:%d", f.of.file, f.of.click)
	wait, cited := lorWaitAt.FindStringSubmatch(f.reason), lorCited.FindAllStringSubmatch(f.reason, -1)
	if wait == nil || !slices.ContainsFunc(cited, func(m []string) bool { return strings.HasPrefix(m[1], "ui/") }) {
		return fmt.Errorf("%s: the finding gives no redraw or no wait by file and line: %q", at, f.reason)
	}
	line := func(path string, n int) (string, error) {
		src, err := show(path)
		if err != nil {
			return "", err
		}
		if ls := strings.Split(src, "\n"); n >= 1 && n <= len(ls) && strings.TrimSpace(ls[n-1]) != "" {
			return ls[n-1], nil
		}
		return "", fmt.Errorf("%s: %s has no line %d at B", at, path, n)
	}
	for _, m := range cited {
		n, _ := strconv.Atoi(m[2])
		if _, err := line(m[1], n); err != nil {
			return err
		}
	}
	n, _ := strconv.Atoi(wait[1])
	before, err1 := line("testkit/web/"+f.of.file, n)
	click, err2 := line("testkit/web/"+f.of.file, f.of.click)
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	if n != f.of.click-1 || !strings.Contains(before, "r.waitFor(t, ") || !strings.Contains(click, "r.b.Click(") || !strings.Contains(click, f.of.sel) {
		return fmt.Errorf("%s: line %d is %q and the click's is %q, want the wait directly before the click of %s", at, n, before, click, f.of.sel)
	}
	return nil
}

// lorOnly: the affected clicks are those of scenario 1, and with the openings theirs are the
// only files that changed.
func lorOnly(all []lorFinding, changed []string) error {
	var affected, forced []string
	files := []string{lorWeb + lorOpenIn}
	for _, f := range all {
		if f.verdict == "affected" {
			affected, files = append(affected, f.of.site), append(files, lorWeb+f.of.file)
		}
	}
	for _, s := range lorSites {
		if s.file != lorOpenIn {
			forced = append(forced, s.name)
		}
	}
	slices.Sort(files)
	return errors.Join(sabSame("the affected clicks", affected, forced...), sabSame("the changed files", changed, files...))
}

// ---- the local proof ----

var (
	lorSession = regexp.MustCompile(`^<details><summary>Session ([1-8])/8: (B|C), (plain|open-in-1|open-in-2|board)(, baseline \(expected to fail\))?</summary>$`)
	lorCommand = regexp.MustCompile(`^go -C \S+\\wt-(B|C)\\src\\harness test -tags scenario -count=(\d+)(?: -overlay \S+\\(B|C)\\([\w-]+)\\overlay\.json)? -timeout 30m -v -run \^(\w+)\$ \./internal/testkit/web$`)
	lorEnded   = regexp.MustCompile(`^started \S+, exit (\d+) at \S+$`)
	lorRow     = regexp.MustCompile(`(?m)^\| [1-8]/8 \|.*$`)
)

// session is the one quoted session of a commit and kind that ran test count times.
func (b lorBlock) session(commit, kind, test string, count int) (r mcrRun, n int, err error) {
	found := 0
	for _, f := range b.fences {
		title := lorSession.FindStringSubmatch(f.intro)
		if f.part != lorProof || title == nil || title[2] != commit || title[3] != kind {
			continue
		}
		ls := strings.SplitN(f.text, "\n", 3)
		if len(ls) != 3 {
			return r, 0, fmt.Errorf("%s has no run", f.intro)
		}
		cmd, end := lorCommand.FindStringSubmatch(ls[0]), lorEnded.FindStringSubmatch(ls[1])
		overlay := [2]string{commit, kind}
		if kind == "plain" {
			overlay = [2]string{}
		}
		if cmd == nil || end == nil || cmd[1] != commit || [2]string{cmd[3], cmd[4]} != overlay || (title[4] != "") != (commit == "B") {
			return r, 0, fmt.Errorf("%s has the command %q and the end %q, which do not fit it", f.intro, ls[0], ls[1])
		}
		if cmd[5] != test || cmd[2] != strconv.Itoa(count) {
			continue
		}
		found++
		n, _ = strconv.Atoi(title[1])
		r = mcrRun{line: fmt.Sprintf("session %d/8 (%s, %s, %s)", n, commit, kind, test), out: ls[2]}
		r.code, _ = strconv.Atoi(end[1])
	}
	if found != 1 {
		return r, 0, fmt.Errorf("the block quotes %d sessions of %s at %s, %s, want one", found, test, commit, kind)
	}
	return r, n, nil
}

func (b lorBlock) plain() error {
	var errs []error
	for _, test := range []string{lorOpen, lorSites[2].test} {
		r, _, err := b.session("C", "plain", test, 20)
		if err == nil {
			err = osgPasses(r, 20, test)
		}
		if err == nil && len(lorRuns(r.out)) != 20 {
			err = fmt.Errorf("%s has %d runs, want 20", r.line, len(lorRuns(r.out)))
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// forced holds the three forced sessions of a commit to judge, and every run to its probe line.
func (b lorBlock) forced(commit string, judge func(mcrRun, lorSite) error) error {
	var errs []error
	for _, s := range lorSites {
		r, _, err := b.session(commit, s.name, s.test, 10)
		if err == nil {
			_, err = lorProbed(r, s)
			err = errors.Join(err, judge(r, s))
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// clean: the sessions ran at B and C without local changes, on Go 1.27.5 and with the plan's
// environment, and the block's forced probe is the one this suite uses.
func (b lorBlock) clean() error {
	head, err := b.fence(lorProof, "^$")
	if err != nil {
		return err
	}
	for _, want := range []string{"go version go1.27.5 windows/amd64\n", "\nB commit: " + b.b + "; dirty files: 0\n", "\nC commit: " + b.c + "; dirty files: 0\n", "\nGOWORK=off DSH_TEST_RECONNECT_SCALE=0.05 "} {
		if !strings.Contains(head, want) {
			return fmt.Errorf("the local proof does not say %q:\n%s", want, head)
		}
	}
	probe, err := b.fence(lorProbes, fmt.Sprintf("Forced probe, SHA-256 %X<", sha256.Sum256([]byte(lorProbe))))
	if err == nil && probe != lorProbe {
		err = errors.New("the block's forced probe is not testdata/lor/forced_probe.txt")
	}
	return err
}

// agrees: the table has the eight results of the quoted sessions.
func (b lorBlock) agrees() error {
	want := make([]string, 8)
	add := func(commit, site, test string, count int) error {
		r, n, err := b.session(commit, site, test, count)
		if err != nil {
			return err
		}
		kind, redraws := "plain", ""
		if site != "plain" {
			i := slices.IndexFunc(lorSites, func(s lorSite) bool { return s.name == site })
			ns, err := lorProbed(r, lorSites[i])
			if err != nil {
				return err
			}
			kind, redraws = "forced, "+site, fmt.Sprintf("%d to %d", slices.Min(ns), slices.Max(ns))
		}
		if commit == "B" {
			kind += ", *baseline (expected to fail)*"
		}
		want[n-1] = fmt.Sprintf("| %d/8 | %s | %s | `%s` | %d | %d | %d | %s |", n, commit, kind, test, r.code, osgCount(r.out, "--- PASS: "), osgCount(r.out, "--- FAIL: "), redraws)
		return nil
	}
	errs := []error{add("C", "plain", lorOpen, 20), add("C", "plain", lorSites[2].test, 20)}
	for _, s := range lorSites {
		errs = append(errs, add("B", s.name, s.test, 10), add("C", s.name, s.test, 10))
	}
	return errors.Join(append(errs, sabSame("the rows of the proof's table", lorRow.FindAllString(b.parts[lorProof], -1), want...))...)
}

// ---- the hosted run ----

type lorHostedRun struct {
	Attempt      int    `json:"attempt"`
	Conclusion   string `json:"conclusion"`
	HeadSha      string `json:"headSha"`
	Status       string `json:"status"`
	WorkflowName string `json:"workflowName"`
	Jobs         []struct {
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"`
	} `json:"jobs"`
}

var lorRunAt = regexp.MustCompile("(?m)^`harness-browser-lane\\.yml` run \\[(\\d+)\\]\\(https://github\\.com/" + mcrSlug + "/actions/runs/(\\d+)\\), event `pull_request`, head `([0-9a-f]{40})`")

// hostedID is the run the block names for C. P-270 (5) (c) also allows a clean merge of main
// on top of C; this PR did not need one.
func (b lorBlock) hostedID() (string, error) {
	m := lorRunAt.FindAllStringSubmatch(b.parts[lorHosted], -1)
	if len(m) != 1 || m[0][1] != m[0][2] || m[0][3] != b.c {
		return "", fmt.Errorf("the hosted proof names the runs %q, want one with the head %s", m, b.c)
	}
	return m[0][1], nil
}

func (h lorHostedRun) proves(c string) error {
	var jobs []string
	for _, j := range h.Jobs {
		jobs = append(jobs, j.Name+": "+j.Conclusion)
	}
	slices.Sort(jobs)
	if h.HeadSha != c || h.WorkflowName != "harness-browser-lane" || h.Status != "completed" || h.Conclusion != "success" || h.Attempt < 1 || h.Attempt > 3 {
		return fmt.Errorf("the hosted run is %+v, want a successful harness-browser-lane run of %s in at most 3 attempts", h, c)
	}
	return sabSame("the hosted run's jobs", jobs, "browser lane (ubuntu-latest): success", "browser lane (windows-latest): success")
}

// ---- the change ----

var (
	lorLimit     = regexp.MustCompile(`\bt\.Skip|\btime\.[A-Z]|\bset(?:Timeout|Interval)\b|\bWith(?:Timeout|Deadline)\b|\blaneWait\b`)
	lorAssert    = regexp.MustCompile(`^t\.(?:Error|Fatal)f?$`)
	lorWaits     = regexp.MustCompile(`^r\.(?:waitFor|redraw|keep|kept)$`)
	lorClick     = regexp.MustCompile(`^r\.b\.Click$`)
	lorClickOnly = regexp.MustCompile("^\\w+: if err := r\\.b\\.Click\\([\"`](.+)[\"`]\\); err != nil > t\\.Fatal(?:f\\(\"[\\w ]+: %v\", err\\)|\\(err\\))$")
)

func lorAdds(diff string) error {
	for _, l := range strings.Split(diff, "\n") {
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++ ") && lorLimit.MatchString(l) {
			return fmt.Errorf("the stage adds a skip, a sleep or a time limit: %s", l)
		}
	}
	return nil
}

// lorCalls is every call of a file that re names, with its func and the conditions it runs under.
func lorCalls(src string, re *regexp.Regexp) (all []string, err error) {
	s, err := tcrParse(src)
	if err != nil {
		return nil, err
	}
	for _, d := range s.file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			for _, c := range s.calls(fd.Body, re) {
				all = append(all, fd.Name.Name+": "+c)
			}
		}
	}
	return all, nil
}

func lorGone(base, head string, re *regexp.Regexp) (lost []string, err error) {
	before, err1 := lorCalls(base, re)
	now, err2 := lorCalls(head, re)
	if err := errors.Join(err1, err2); err != nil {
		return nil, err
	}
	if len(before) == 0 {
		return nil, fmt.Errorf("the merge base's file has no call of %s", re)
	}
	fmt.Printf("    | %d calls of %s before, %d now\n", len(before), re, len(now))
	return tcrLost(before, now), nil
}

// lorAsserts: the only assertions gone from file are those of its replaced clicks.
func lorAsserts(file, base, head string) error {
	lost, err := lorGone(base, head, lorAssert)
	if err != nil {
		return err
	}
	var got, want []string
	for _, l := range lost {
		m := lorClickOnly.FindStringSubmatch(l)
		if m == nil {
			return fmt.Errorf("%s lost the assertion %s", file, l)
		}
		got = append(got, m[1])
	}
	for _, s := range lorSites {
		if s.file == file {
			want = append(want, s.sel)
		}
	}
	return sabSame("the replaced clicks of "+file, got, want...)
}

// lorPressed: the repaired places press by no r.b.Click any more.
func lorPressed(file, head string) error {
	clicks, err := lorCalls(head, lorClick)
	if err != nil {
		return err
	}
	for _, c := range clicks {
		for _, s := range lorSites {
			if s.file == file && strings.Contains(c, s.sel) {
				return fmt.Errorf("%s still has %s", file, c)
			}
		}
	}
	return nil
}

// ---- the steps ----

type lorWorld struct {
	s         *mcrSuite
	pts       *ptsWorld
	dir, base string // the checkout of the head, and its merge base with origin/main

	overlays []string
	runs     []mcrRun

	block    lorBlock
	findings []lorFinding
	changed  []string
	texts    map[string][2]string // each changed file by its base name, at M and at X
	diff     string

	ancestor mcrRun
	later    []string
	hosted   lorHostedRun
}

func (w *lorWorld) machine() error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("fail (preflight: service:chromium): this scenario runs on the Windows lane machine, this is %s", runtime.GOOS)
	}
	v, err := w.s.must(filepath.Join(w.s.root, "src", "harness"), "go", "version")
	if err != nil {
		return err
	}
	if !strings.Contains(v, " go1.27.5 ") {
		return fmt.Errorf("fail (preflight: service:chromium): %s, want go1.27.5", strings.TrimSpace(v))
	}
	tb := &mapcTB{TB: w.s.t}
	return tb.run(func() { fmt.Printf("    | %s, %+v\n", strings.TrimSpace(v), browser.Require(tb)) })
}

// haveHead has the PR's head in this clone: the squash merge leaves it off main.
func (w *lorWorld) haveHead() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", lorHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", lorPR))
	}
	return err
}

func (w *lorWorld) checkout() (err error) {
	if err := w.haveHead(); err != nil {
		return err
	}
	w.dir, err = w.pts.checkout(lorHead)
	return err
}

func (w *lorWorld) lay() error {
	tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
	if err != nil {
		return err
	}
	for _, s := range lorSites {
		file, err := lorOverlay(w.dir, tmp, s)
		if err != nil {
			return fmt.Errorf("the overlay of %s: %w", s.name, err)
		}
		w.overlays = append(w.overlays, file)
	}
	return nil
}

func (w *lorWorld) force() error {
	for i, s := range lorSites {
		r, err := w.pts.run(w.dir, fmt.Sprintf(lorCmd, s.test), w.overlays[i])
		if err != nil {
			return err
		}
		for _, run := range lorRuns(r.out) {
			for _, p := range run.probes {
				fmt.Printf("    | %s:%d: %s\n", p.file, p.line, p.text)
			}
		}
		w.runs = append(w.runs, r)
	}
	return nil
}

func (w *lorWorld) each(judge func(mcrRun, lorSite) error) error {
	if len(w.runs) != len(lorSites) {
		return fmt.Errorf("%d sessions ran, want %d", len(w.runs), len(lorSites))
	}
	var errs []error
	for i, s := range lorSites {
		errs = append(errs, judge(w.runs[i], s))
	}
	return errors.Join(errs...)
}

// fetched fetches origin/main and takes the merge base from it.
func (w *lorWorld) fetched() error {
	if err := w.haveHead(); err != nil {
		return err
	}
	// With s.head set, Stage 22.1's step only fetches origin/main.
	w.s.head = lorHead
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	out, err := w.s.git("merge-base", "origin/main", lorHead)
	w.base = strings.TrimSpace(out)
	fmt.Printf("    | M %s\n", w.base)
	return err
}

// livePR finds the stage's one PR on GitHub and holds the pinned head to it.
func (w *lorWorld) livePR() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", lorBranch, "--state", "all", "--json", "number,headRefOid")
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
	if len(prs) != 1 || prs[0].Number != lorPR || prs[0].HeadRefOid != lorHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s", lorBranch, prs, lorPR, lorHead)
	}
	w.s.pr = lorPR
	return w.fetched()
}

func (w *lorWorld) readBlock() error {
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	w.block, err = lorParse(desc)
	fmt.Printf("    | B %s, C %s\n", w.block.b, w.block.c)
	return err
}

func (w *lorWorld) runDiff() error {
	out, err := w.s.git("diff", "--name-only", w.base, lorHead, "--", ".", ":(exclude)"+lorE2E+"*")
	w.changed = strings.Fields(out)
	return err
}

func (w *lorWorld) sameTree() error {
	b, err1 := w.s.git("rev-parse", w.block.b+":src/harness")
	m, err2 := w.s.git("rev-parse", w.base+":src/harness")
	return errors.Join(err1, err2, sabSame("src/harness at B", []string{b}, m))
}

func (w *lorWorld) sourced() error {
	var errs []error
	for _, f := range w.findings {
		errs = append(errs, f.sourced(func(path string) (string, error) {
			return w.s.git("show", w.block.b+":src/harness/internal/"+path)
		}))
	}
	return errors.Join(errs...)
}

func (w *lorWorld) verdicts() error {
	for _, f := range w.findings {
		want, err := lorVerdict(f.replaced, f.lost, f.of.old)
		if err != nil || f.verdict != want || f.of.site == "board" && want != "affected" {
			return fmt.Errorf("%s: the block's verdict is %q, the rule's %q (%v)", f.of.site, f.verdict, want, err)
		}
		fmt.Printf("    | %s: %d of %d within 1000 ms, %d failed and %d of them at the click, %d in the log of 2026-12-29: %s\n", f.of.site, lorSoon(f.replaced), len(f.replaced), f.failed, f.lost, f.of.old, want)
	}
	return nil
}

func (w *lorWorld) readBoth() (err error) {
	if err := w.runDiff(); err != nil {
		return err
	}
	if len(w.changed) == 0 {
		return errors.New("the PR changes no file")
	}
	w.texts = map[string][2]string{}
	for _, path := range w.changed {
		base, err1 := w.s.git("show", w.base+":"+path)
		head, err2 := w.s.git("show", lorHead+":"+path)
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		w.texts[strings.TrimPrefix(path, lorWeb)] = [2]string{base, head}
	}
	w.diff, err = w.s.git(append([]string{"diff", "--no-ext-diff", "--no-color", "-U0", w.base, lorHead, "--"}, w.changed...)...)
	return err
}

func (w *lorWorld) files(judge func(file, base, head string) error) error {
	var errs []error
	for file, t := range w.texts {
		if err := judge(file, t[0], t[1]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file, err))
		}
	}
	return errors.Join(errs...)
}

func (w *lorWorld) sameLimit() error {
	for _, rev := range []string{w.base, lorHead} {
		src, err := w.s.git("show", rev+":"+lorWeb+"lane_run.go")
		if err != nil {
			return err
		}
		if !strings.Contains(src, "\nconst laneWait = 60 * time.Second\n") {
			return fmt.Errorf("laneWait is not 60 s at %s", rev)
		}
	}
	return nil
}

func (w *lorWorld) onlyE2E() error {
	if err := ptsZero(w.ancestor); err != nil {
		return err
	}
	for _, sha := range w.later {
		out, err := w.s.git("show", "--format=", "--name-only", sha)
		if err != nil {
			return err
		}
		for _, path := range strings.Fields(out) {
			if !strings.HasPrefix(path, lorE2E) {
				return fmt.Errorf("%s, after C, changes %s", sha, path)
			}
		}
	}
	return nil
}

func (w *lorWorld) readHosted() error {
	id, err := w.block.hostedID()
	if err != nil {
		return err
	}
	out, err := w.s.gh("run", "view", id, "--repo", mcrSlug, "--json", "attempt,conclusion,headSha,status,workflowName,jobs")
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), &w.hosted); err != nil {
		return fmt.Errorf("gh run view: %w", err)
	}
	return nil
}

func InitializeScenario_evidence_record_repair_recovery_browser_lane_open_in_click_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, lor.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &lorWorld{s: lor, pts: &ptsWorld{s: lor}}

	step("the Windows lane machine with its Chrome and Go 1.27.5", w.machine)
	step("a clean checkout of this stage's PR head", w.checkout)
	step(`outside it one overlay for each of the two openings and for the affected board click, which redraws "#shell-header" through "htmx.swap" from before that opening or press until it has returned`, w.lay)
	step(`the test of each overlay runs with "PROBE=forced" and "-count=10"`, w.force)
	step(`each session exits 0 with 10 "--- PASS" lines, no "--- FAIL" and no "Could not find node with given id"`, func() error { return w.each(lorHeld) })
	step(`every run has its one line "PROBE forced <site> redraws=<n> err=<nil>" with <n> of at least 1`, func() error {
		return w.each(func(r mcrRun, s lorSite) error { _, err := lorProbed(r, s); return err })
	})

	step("this stage's PR, read live, whose head X is the one the other scenarios use, with origin/main fetched", w.livePR)
	step("its Lane click repair (P-270) block, which names B and C", w.readBlock)
	step("the block's audit part is read", func() (err error) { w.findings, err = w.block.findings(); return err })
	step(`"git diff --name-only <M> <X>" runs, leaving out this stage's e2e files`, w.runDiff)
	step("the audit ran at B, whose src/harness is the tree of M", w.sameTree)
	step(`it has one finding each for lane_forge_panel_test.go:103, lane_plan_test.go:55 and lane_work_test.go:311, with 20 plain runs and their 20 lines "PROBE pending <site> replaced_ms=<n> err=<nil>"`, func() error {
		for _, f := range w.findings {
			if len(f.replaced) != 20 {
				return fmt.Errorf("%s has %d measurements, want 20", f.of.site, len(f.replaced))
			}
		}
		return nil
	})
	step("each finding gives the redraws and the wait before the click by file and line, and those lines are there at B", w.sourced)
	step(`each verdict is the one that P-270 (3)'s rule gives for those values, and the board's is "affected"`, w.verdicts)
	step("the affected clicks are the ones scenario 1 forces, and the diff lists lane_open_in_test.go and exactly their files", func() error { return lorOnly(w.findings, w.changed) })

	step("this stage's PR head X, with origin/main fetched and M their merge base", w.fetched)
	step(`the files that "git diff --name-only <M> <X>" lists, leaving out this stage's e2e files, are read at both`, w.readBoth)
	step(`no added line holds "t.Skip", "time.Sleep" or a new time limit`, func() error { return lorAdds(w.diff) })
	step(`"laneWait" is 60 s at both`, w.sameLimit)
	step("every t.Error, t.Errorf, t.Fatal and t.Fatalf of M is still there under the same conditions, save the three that only report the error of a replaced Click", func() error { return w.files(lorAsserts) })
	step("every r.waitFor, r.redraw, r.keep and r.kept call of M is still there", func() error {
		return w.files(func(_, base, head string) error {
			lost, err := lorGone(base, head, lorWaits)
			return errors.Join(err, sabSame("the waits that are gone or changed", lost))
		})
	})
	step(`no r.b.Click of an affected control or of "#session-panel-toggle" is left where the repair replaced one`, func() error {
		return w.files(func(file, _, head string) error { return lorPressed(file, head) })
	})

	step(`"git merge-base --is-ancestor <C> <X>" runs`, func() (err error) {
		w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, lorHead)
		return err
	})
	step(`"git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" runs`, func() error {
		out, err := w.s.git("log", "--first-parent", "--no-merges", "--format=%H", w.block.c+".."+lorHead, "--", "src/harness")
		w.later = strings.Fields(out)
		return err
	})
	step(`the hosted run that the block names is read with "gh run view"`, w.readHosted)
	step("C is X or an ancestor of it, and the log lists only this stage's e2e commits", w.onlyE2E)
	step("the block's sessions ran in clean checkouts of B and C, with the probe that scenario 1 uses", func() error { return w.block.clean() })
	step("it quotes for C exit code 0 with 20 passes and no failure for TestLaneOpenInAndCreatePlugin and for the test of each affected click", func() error { return w.block.plain() })
	step(`it quotes for C exit code 0 with 10 passes for each forced session, and a "PROBE forced" line with a redraw and "err=<nil>" for every run`, func() error { return w.block.forced("C", lorHeld) })
	step("it quotes for B, for each forced session, such a line for every run and at least one failure at that click", func() error { return w.block.forced("B", lorBroke) })
	step("its table gives the same eight results", func() error { return w.block.agrees() })
	step(`the hosted run's head is C, with both jobs "success" in at most 3 attempts`, func() error { return w.hosted.proves(w.block.c) })
}

func TestE2E_evidence_record_repair_recovery_browser_lane_open_in_click_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(lorName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	lor = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                lorName,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_browser_lane_open_in_click_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"evidence_record_repair_recovery_browser_lane_open_in_click_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the browser lane click repair scenarios failed")
	}
}

// ---- the judges refuse what they must ----

func TestLorASessionThatShowsNoRedrawOrNoLossIsRefused(t *testing.T) {
	s := lorSites[0]
	const (
		probe = "    lane_open_in_test.go:52: PROBE forced open-in-1 redraws=3 err=<nil>\n"
		pass  = "--- PASS: TestLaneOpenInAndCreatePlugin (5.00s)\n"
		lost  = "    lane_open_in_test.go:54: Could not find node with given id (-32000)\n"
		fail  = "--- FAIL: TestLaneOpenInAndCreatePlugin (5.00s)\n"
	)
	held := func(r mcrRun) error { _, err := lorProbed(r, s); return errors.Join(err, lorHeld(r, s)) }
	broke := func(r mcrRun) error { _, err := lorProbed(r, s); return errors.Join(err, lorBroke(r, s)) }
	good, base := strings.Repeat(probe+pass, 10), strings.Repeat(probe+pass, 9)+probe+lost+fail
	for name, tc := range map[string]struct {
		judge func(mcrRun) error
		good  mcrRun
		bad   map[string]mcrRun
	}{
		"at C": {held, mcrRun{out: good}, map[string]mcrRun{
			"nine runs":           {out: strings.Repeat(probe+pass, 9)},
			"a run without probe": {out: sabSwap(good, probe, "")},
			"a probe twice":       {out: probe + good},
			"no redraw":           {out: sabSwap(good, "redraws=3", "redraws=0")},
			"a probe error":       {out: sabSwap(good, "<nil>", "closed")},
			"another site":        {out: sabSwap(good, "open-in-1", "open-in-2")},
			"a skip":              {out: sabSwap(good, "PASS", "SKIP")},
			"a loss it survived":  {out: sabSwap(good, pass, lost+pass)},
			"a failure":           {code: 1, out: base},
			"exit code 1":         {code: 1, out: good},
		}},
		"at B": {broke, mcrRun{code: 1, out: base}, map[string]mcrRun{
			"no failure":       {out: good},
			"another line":     {code: 1, out: sabSwap(base, ":54:", ":73:")},
			"another error":    {code: 1, out: sabSwap(base, lorLost, "closed")},
			"a later wait":     {code: 1, out: sabSwap(base, lorLost, "waited 1m0s for the new session with its draft")},
			"something before": {code: 1, out: sabSwap(base, lost, "    lane_open_in_test.go:53: closed\n"+lost)},
		}},
	} {
		if err := tc.judge(tc.good); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for bad, r := range tc.bad {
			if tc.judge(r) == nil {
				t.Errorf("%s, %s: accepted", name, bad)
			}
		}
	}
	if err := broke(mcrRun{code: 1, out: sabSwap(base, lorLost, "waited 1m0s for a redraw of #session-panel")}); err != nil {
		t.Errorf("the first wait after the click: %v", err)
	}
}

func TestLorTheVerdictFollowsTheRule(t *testing.T) {
	runs := func(first int) []int { return append([]int{first}, slices.Repeat([]int{-1}, 19)...) }
	for _, tc := range []struct {
		replaced  []int
		lost, old int
		want      string
	}{
		{runs(-1), 0, 0, "not shown"}, {runs(1001), 0, 0, "not shown"}, {runs(1000), 0, 0, "affected"}, {runs(0), 0, 0, "affected"},
		{runs(-1), 1, 0, "affected"}, {runs(-1), 0, 1, "affected"}, {runs(-1)[1:], 0, 0, ""},
	} {
		if got, err := lorVerdict(tc.replaced, tc.lost, tc.old); got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("%v, lost %d, old %d: %q, %v; want %q", tc.replaced, tc.lost, tc.old, got, err, tc.want)
		}
	}
}

// A failed run decides a verdict only by its cause: the same 20 measurements without a
// replacement are "affected" with a loss at the click and "not shown" with any other failure.
func TestLorOnlyALossAtTheClickCountsAsOne(t *testing.T) {
	const (
		probe = "lane_forge_panel_test.go:103: PROBE pending forge replaced_ms=-1 err=<nil>"
		loss  = "lane_forge_panel_test.go:107: open the session panel: Could not find node with given id (-32000)"
	)
	for name, tc := range map[string]struct {
		failed int
		errs   []string // of the last run
		want   string   // "" is a refusal
	}{
		"no failure":              {0, nil, "not shown"},
		"a loss at the click":     {1, []string{loss}, "affected"},
		"a loss, then the lane's": {1, []string{loss, "web.go:310: web: tripwire UnusedRecordings fired 1 time(s):"}, "affected"},
		"a later wait":            {1, []string{"lane_forge_panel_test.go:120: waited 1m0s for the card (false)"}, "not shown"},
		"a loss at another click": {1, []string{"lane_forge_panel_test.go:140: press refresh: Could not find node with given id (-32000)"}, "not shown"},
		"another click's text":    {1, []string{sabSwap(loss, "open the session panel", "press refresh")}, "not shown"},
		"another file":            {1, []string{sabSwap(loss, "lane_forge_panel_test.go", "lane_run.go")}, "not shown"},
		"another error there":     {1, []string{sabSwap(loss, lorLost+" (-32000)", "context deadline exceeded")}, "not shown"},
		"a loss after another":    {1, []string{"web.go:310: the host ended", loss}, "not shown"},
		"no cause":                {1, nil, ""},
		"one cause for two":       {2, []string{loss}, ""},
		"a cause and no failure":  {0, []string{loss}, ""},
		"a failed measurement":    {1, []string{sabSwap(probe, "<nil>", "closed")}, ""},
	} {
		f := lorFinding{of: lorClicks[0], failed: tc.failed}
		err := f.measure(append(slices.Repeat([]string{probe}, 20), tc.errs...))
		got := ""
		if err == nil {
			got, err = lorVerdict(f.replaced, f.lost, f.of.old)
		}
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("%s: %q, %v; want %q", name, got, err, tc.want)
		}
	}
}

func TestLorAWeakenedTestIsRefused(t *testing.T) {
	const (
		click = "\tif err := r.b.Click(\"#session-panel-toggle\"); err != nil {\n\t\tt.Fatal(err)\n\t}\n"
		check = "\tif drawn != served {\n\t\tt.Errorf(\"the panel lists %q\", drawn)\n\t}\n"
		wait  = "\tr.waitFor(t, \"the session panel open\", panelOpen)\n"
		base  = "package x\n\nfunc TestX(t *testing.T) {\n" + click + check + click + "}\n"
		head  = "package x\n\nfunc TestX(t *testing.T) {\n" + wait + check + wait + "}\n"
	)
	judge := func(head string) error {
		return errors.Join(lorAsserts(lorOpenIn, base, head), lorPressed(lorOpenIn, head))
	}
	if err := judge(head); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]string{
		"an assertion gone":     sabSwap(head, check, ""),
		"a weaker condition":    sabSwap(head, "drawn != served", "drawn == \"\""),
		"a click left":          sabSwap(head, wait, click),
		"a click without check": sabSwap(head, wait, "\t_ = r.b.Click(\"#session-panel-toggle\")\n"),
	} {
		if judge(bad) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, l := range []string{"\tt.Skip()", "\ttime.Sleep(d)", "\tctx, c := context.WithTimeout(ctx, d)", "const laneWait = d"} {
		if lorAdds("+++ b/x\n+"+l+"\n") == nil || lorAdds("-"+l+"\n") != nil {
			t.Errorf("%q is judged wrongly", l)
		}
	}
}

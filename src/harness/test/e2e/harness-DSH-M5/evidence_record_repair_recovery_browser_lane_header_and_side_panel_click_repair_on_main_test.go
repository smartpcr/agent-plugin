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
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cucumber/godog"
)

// Stage 22.20 (P-272, P-274): the e2e suite of the repair of the browser lane's header and
// side panel clicks. Scenario 1 runs the repaired tests in a clean worktree of the PR head
// while an overlay redraws the click's region. The others hold git and the PR's block
// (P-87 (3)) to the plan. One judge reads a run made here and one the block quotes. The
// command runner, the gh reads and the step trace are Stage 22.1's (mcr), the checkout
// Stage 22.4's (pts), the source reader tcr's, the shared readings Stage 22.19's (lor).

const (
	hscName    = "evidence_record_repair_recovery_browser_lane_header_and_side_panel_click_repair_on_main"
	hscBranch  = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-browser-lane-header-and-side-panel-click-repair-on-main"
	hscE2E     = "src/harness/test/e2e/harness-DSH-M5/" + hscName
	hscHeading = "### Lane click repair (P-272)"

	// The PR is merged, so its head is fixed. Every live read holds it to what gh reports.
	hscPR   = 1041
	hscHead = "1664a653e7f413098cad081db8e3a1be23aa86d3"

	hscCmd = "GOWORK=off DSH_TEST_RECONNECT_SCALE=0.05 PROBE=forced go -C src/harness test -tags scenario -overlay <file> -count=10 -timeout 30m -v -run '^%s$' ./internal/testkit/web"

	hscTerm    = "lane_term_test.go"
	hscReload  = "TestLaneTerminalSurvivesReload"
	hscNoSpace = "net::ERR_NO_BUFFER_SPACE"
	hscExtra   = "extra (P-274 (2a))"
)

var hsc *mcrSuite

// hscProbe is the forced probe that the PR's block quotes; scenario 4 compares the two.
//
//go:embed testdata/hsc/forced_probe.txt
var hscProbe string

// hscSite is one repaired click.
type hscSite struct {
	name, test, file string
	at               int    // its line at X, where its file is the one of C
	wait, press      string // the name of its wait, and how the wait's expression begins
	region, sel      string // what the probe redraws, and the control as a Go expression of the test
	first            string // true at the press that the probe watches
	from, end        int    // the lines at X from the test's first repaired click to the wait after its last one
	between          [2]int // the lines among those that belong to no click, when there are any
	atB              []int  // the lines at B where a failure of the click or of the wait after it is reported
	hosted           []string
	says             string   // what the old test put before the error of its Click
	gone             []string // the assertions that only reported the old press
}

const (
	hscNewSel  = `"#aside form.side-new button"`
	hscNewGone = `if err := r.b.Click("#aside form.side-new button"); err != nil > t.Fatalf("new terminal: %v", err)`
)

var hscSites = []hscSite{
	{name: "preset-use", test: "TestLaneS48PresetLock", file: "lane_s48_views_test.go", at: 315,
		wait: "minimal chosen and used", press: "lanePress(sec+`-use`, `document.querySelector('`+sec+`')?.dataset.preset === 'minimal'`, ",
		region: "#shell-header", sel: "sec+`-use`", first: "true", from: 315, end: 322, atB: []int{314, 317, 319},
		hosted: []string{"52688193140/1"}, says: "use minimal",
		gone: []string{
			"if ok, err := scenario.Eval[bool](r.b, `(() => { const c = document.querySelector('`+sec+`-choice'); c.value = 'minimal'; c.dispatchEvent(new Event('change', {bubbles: true})); return c.value === 'minimal'; })()`); err != nil || !ok > t.Fatalf(\"choose minimal: %v %v\", ok, err)",
			"if err := r.b.Click(sec + `-use`); err != nil > t.Fatalf(\"use minimal: %v\", err)",
		}},
	{name: "side-toggle", test: hscReload, file: hscTerm, at: 103,
		wait: "the side panel's toggle pressed", press: "lanePress(\"#side-toggle\", `/[?&]side=t1/.test(location.search)`, `true`)",
		region: "#shell-header", sel: `"#side-toggle"`, first: "true", from: 103, end: 107, atB: []int{72, 74},
		hosted: []string{"52487064229"}, says: "open the side panel",
		gone: []string{`if err := r.b.Click("#side-toggle"); err != nil > t.Fatalf("open the side panel: %v", err)`}},
	{name: "new-term", test: hscReload, file: hscTerm, at: 106,
		wait: "New terminal pressed", press: `laneNewTerm("t1")`,
		region: "#aside", sel: hscNewSel, first: "true", from: 103, end: 107, atB: []int{77, 79},
		hosted: []string{"51814095333", "52108304490"}, says: "new terminal", gone: []string{hscNewGone}},
	{name: "new-side", test: "TestLaneSidePanesSplit", file: "lane_side_test.go", at: 46,
		wait: "New terminal pressed", press: `laneNewTerm(side)`,
		region: "#aside", sel: hscNewSel, first: "len(ids) == 0", from: 46, end: 54, atB: []int{46, 48},
		hosted: []string{"51910578324"}, says: "new terminal",
		gone: []string{`range 3 > if err := r.b.Click("#aside form.side-new button"); err != nil > t.Fatalf("new terminal %d: %v", i, err)`}},
	// newTerm is a t.Helper, so its failures are reported at its two calls.
	{name: "new-s48term", test: "TestLaneS48TerminalRows", file: "lane_s48_term_test.go", at: 97,
		wait: "New terminal pressed", press: `laneNewTerm(side)`,
		region: "#aside", sel: hscNewSel, first: "len(ids) == 0", from: 95, end: 134, between: [2]int{121, 133}, atB: []int{120, 134},
		hosted: []string{"51925820036", "52197478698"}, says: "new terminal",
		gone: []string{strings.Replace(hscNewGone, "r.b.", "b.", 1)}},
	{name: "new-s48sync", test: "TestLaneS48TerminalSync", file: "lane_s48_sync_test.go", at: 93,
		wait: "New terminal pressed", press: `laneNewTerm("t1")`,
		region: "#aside", sel: hscNewSel, first: "true", from: 93, end: 97, atB: []int{94, 99},
		says: "new terminal", gone: []string{hscNewGone}},
}

// hscSeven are S1 to S7 of P-274: statements of TestLaneTerminalSurvivesReload at C whose
// failures are Stage 23.2's.
var hscSeven = []int{109, 114, 123, 140, 144, 190, 215}

func hscOwner(file string, line int) string {
	if i := slices.Index(hscSeven, line); file == hscTerm && i >= 0 {
		return fmt.Sprintf("Stage 23.2, S%d", i+1)
	}
	return "none"
}

// hscFiles are the five files of P-272 (2).
func hscFiles() (files []string) {
	for _, s := range hscSites {
		if !slices.Contains(files, s.file) {
			files = append(files, s.file)
		}
	}
	return files
}

// ---- the judge of a run, made here or quoted ----

type hscRun struct {
	result, test string
	probes       []string
	said         []lorLine // every other line that names a source line, and a crash
}

var (
	// hscLog are the lines that a run logs and that are no failure: the binary it drove, its
	// scenario report, and where the evidence of a failed run is.
	hscLog  = regexp.MustCompile(`^\s*(?:lane_\w+_test\.go:\d+: lane dsh: |track\.go:\d+: scenario report |web\.go:\d+: web: the run's evidence is in )`)
	hscWire = regexp.MustCompile(`^web: tripwire (\w+) fired \d+ time\(s\):`)
)

// read takes one line of a run.
func (r *hscRun) read(l string) {
	if strings.HasPrefix(l, "panic: ") || strings.HasPrefix(l, "fatal error: ") {
		r.said = append(r.said, lorLine{text: l})
		return
	}
	m := lorSaid.FindStringSubmatch(l)
	if m == nil || hscLog.MatchString(l) {
		return
	}
	if strings.HasPrefix(m[3], "PROBE") {
		r.probes = append(r.probes, m[3])
		return
	}
	n, _ := strconv.Atoi(m[2])
	r.said = append(r.said, lorLine{m[1], n, m[3]})
}

// failures are the lines of the test's own file.
func (r hscRun) failures(file string) (own []lorLine) {
	for _, l := range r.said {
		if l.file == file {
			own = append(own, l)
		}
	}
	return own
}

// foreign are the failures that no line of the test's own file accounts for. Only web.go's
// tripwires at the end of a test can follow from its own lines: the test's own look at them
// names each one that fired, and a test that ended before it leaves replies unused.
func (r hscRun) foreign(file string) (other []lorLine) {
	own := r.failures(file)
	look := slices.IndexFunc(own, func(l lorLine) bool { return strings.HasPrefix(l.text, "tripwires {") })
	for _, l := range r.said {
		if l.file == file {
			continue
		}
		if m := hscWire.FindStringSubmatch(l.text); m != nil && l.file == "web.go" {
			if look >= 0 && regexp.MustCompile(`[{ ]`+m[1]+`:\[[^\]]`).MatchString(own[look].text) || look < 0 && len(own) > 0 && m[1] == "UnusedRecordings" {
				continue
			}
		}
		other = append(other, l)
	}
	return other
}

// hscRuns splits a session at its result lines. A failure behind the last one is a run
// without a result, which no judge accepts.
func hscRuns(out string) (runs []hscRun) {
	var at hscRun
	for _, l := range strings.Split(out, "\n") {
		if m := lorResult.FindStringSubmatch(l); m != nil {
			at.result, at.test = m[1], m[2]
			runs, at = append(runs, at), hscRun{}
		} else {
			at.read(l)
		}
	}
	if len(at.said) > 0 {
		runs = append(runs, at)
	}
	return runs
}

// passes is P-274 (1) for a run at C or X.
func (s hscSite) passes(r hscRun) error {
	if r.test != s.test || r.result != "PASS" && r.result != "FAIL" {
		return fmt.Errorf("a %q run of %q, want one of %s that passed or failed", r.result, r.test, s.test)
	}
	if r.result == "PASS" {
		return nil
	}
	own := r.failures(s.file)
	if len(own) == 0 {
		return fmt.Errorf("a failed run that names no statement of %s: %+v", s.file, r.said)
	}
	for _, l := range own {
		if l.line <= s.end {
			return fmt.Errorf("a failure at %s:%d, not behind the last repaired click and its wait, which end at line %d: %s", l.file, l.line, s.end, l.text)
		}
	}
	if other := r.foreign(s.file); len(other) > 0 {
		return fmt.Errorf("a failure that is not at a statement of %s: %+v", s.file, other)
	}
	return nil
}

// held: n runs, every one passes the click, and the exit code goes with them.
func (s hscSite) held(runs []hscRun, code, n int) error {
	want := 0
	for i, r := range runs {
		if err := s.passes(r); err != nil {
			return fmt.Errorf("%s: run %d: %w", s.name, i+1, err)
		}
		if r.result == "FAIL" {
			want = 1
		}
	}
	if len(runs) != n || code != want {
		return fmt.Errorf("%s: %d runs with exit code %d, want %d with %d", s.name, len(runs), code, n, want)
	}
	return nil
}

// inFront: the run ended in front of a repaired click and has no failure at one, nor one
// outside its test. It says nothing about that click.
func (s hscSite) inFront(r hscRun) bool {
	own := r.failures(s.file)
	return r.test == s.test && r.result == "FAIL" && len(own) > 0 && len(r.foreign(s.file)) == 0 && !slices.ContainsFunc(own, func(l lorLine) bool {
		return l.line >= s.from && (l.line < s.between[0] || l.line > s.between[1])
	})
}

// again numbers the runs for which P-272 (4) (ii) has a session at C run again: they ended
// in front of a click, and every other run passes the clicks with its valid probe line. Any
// other session is judged as it is.
func (s hscSite) again(runs []hscRun) (ended []int) {
	for i, r := range runs {
		if s.inFront(r) {
			ended = append(ended, i+1)
		} else if _, err := s.redraws(r); err != nil || s.passes(r) != nil {
			return nil
		}
	}
	return ended
}

// settled gives the session that counts: the last one, after at most two more.
func (s hscSite) settled(session func() (mcrRun, error)) (mcrRun, error) {
	for more := 2; ; more-- {
		r, err := session()
		if err != nil {
			return r, err
		}
		runs := hscRuns(r.out)
		ended := s.again(runs)
		if len(ended) == 0 || more == 0 {
			return r, nil
		}
		for _, n := range ended {
			fmt.Printf("    | %s: run %d ended in front of a click, with no failure at one: %+v\n", s.name, n, runs[n-1].failures(s.file))
		}
		fmt.Printf("    | %s: the session is run again (P-272 (4) (ii)), %d of 2\n", s.name, 3-more)
	}
}

// redraws is the count of the run's one probe line.
func (s hscSite) redraws(r hscRun) (int, error) {
	if len(r.probes) != 1 {
		return 0, fmt.Errorf("%s: %d PROBE lines, want one: %q", s.name, len(r.probes), r.probes)
	}
	m := lorForced.FindStringSubmatch(r.probes[0])
	if m == nil || m[1] != s.name || m[3] != "<nil>" {
		return 0, fmt.Errorf("%s: the line %q, want one of this site with err=<nil>", s.name, r.probes[0])
	}
	n, err := strconv.Atoi(m[2])
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s: no redraw: %q", s.name, r.probes[0])
	}
	return n, nil
}

// probed: every run has its valid probe line. At B a run may also have failed in front of
// the probe's place; ended numbers those runs.
func (s hscSite) probed(runs []hscRun, atB bool) (redraws, ended []int, err error) {
	for i, r := range runs {
		n, err := s.redraws(r)
		if err == nil {
			redraws = append(redraws, n)
			continue
		}
		front := slices.ContainsFunc(r.failures(s.file), func(l lorLine) bool { return l.line < s.atB[0] })
		if !atB || len(r.probes) != 0 || r.result != "FAIL" || !front {
			return nil, nil, fmt.Errorf("run %d: %w", i+1, err)
		}
		ended = append(ended, i+1)
	}
	return redraws, ended, nil
}

// lost counts the runs of a forced session at B that failed at the click or its wait.
func (s hscSite) lost(runs []hscRun) (n int) {
	for _, r := range runs {
		_, err := s.redraws(r)
		if err == nil && r.result == "FAIL" && slices.ContainsFunc(r.failures(s.file), func(l lorLine) bool { return slices.Contains(s.atB, l.line) }) {
			n++
		}
	}
	return n
}

// ---- the overlays ----

// hscLay puts the probe around the site's wait, on the wait's own lines, so that every
// failure still names its line at X.
func hscLay(src string, s hscSite) (string, error) {
	p, err := tcrParse(src)
	if err != nil {
		return "", err
	}
	fd, err := p.fn(s.test)
	if err != nil {
		return "", err
	}
	var waits []ast.Stmt
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if x, ok := n.(*ast.ExprStmt); ok && strings.HasPrefix(p.text(x), "r.waitFor(t, "+strconv.Quote(s.wait)+", "+s.press) {
			waits = append(waits, x)
		}
		return true
	})
	if len(waits) != 1 || p.fset.Position(waits[0].Pos()).Line != s.at {
		return "", fmt.Errorf("%s has %d waits for %q, want one at line %d", s.test, len(waits), s.wait, s.at)
	}
	from, to := p.off(waits[0].Pos()), p.off(waits[0].End())
	probe := fmt.Sprintf("endProbe := func() {}; if %s { endProbe = forcedAt(t, r, %q, %s, %q) }; ", s.first, s.name, s.sel, s.region)
	return src[:from] + probe + src[from:to] + "; endProbe()" + src[to:], nil
}

// hscOverlay writes the overlay of one site: the probe as a new file, and the edited test.
func hscOverlay(dir, tmp string, s hscSite) (string, error) {
	web := filepath.Join(dir, filepath.FromSlash(lorWeb))
	b, err := os.ReadFile(filepath.Join(web, s.file))
	if err != nil {
		return "", err
	}
	src, err := hscLay(string(b), s)
	if err != nil {
		return "", err
	}
	replace := map[string]string{}
	for name, text := range map[string]string{s.file: src, "hsc_probe_test.go": hscProbe} {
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

type hscBlock struct {
	b, c     string
	parts    map[string]string // the text of each part, without its fences
	fences   []lorFence
	sessions []hscSession
}

const (
	hscCommits = "Commits"
	hscClicks  = "Repaired clicks"
	hscProof   = "Local proof (P-272 (4) (a) and (b))"
	hscHosted  = "Hosted proof (P-272 (4) (c))"
	hscProbes  = "Probe"
)

var (
	hscBLine = regexp.MustCompile("(?m)^- B, .*: `([0-9a-f]{40})`$")
	hscCLine = regexp.MustCompile("(?m)^- C, .*?: `([0-9a-f]{40})`\\.")
)

// hscParse reads the one block, which ends at the next heading of its own level or a higher one.
func hscParse(desc string) (hscBlock, error) {
	b := hscBlock{parts: map[string]string{}}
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
			if in = l == hscHeading; in {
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
	bs, cs := hscBLine.FindAllStringSubmatch(b.parts[hscCommits], -1), hscCLine.FindAllStringSubmatch(b.parts[hscCommits], -1)
	if found != 1 || fence || len(bs) != 1 || len(cs) != 1 {
		return b, fmt.Errorf("the PR description has %d %q blocks (open fence: %t) that name B %d times and C %d times, want one of each", found, hscHeading, fence, len(bs), len(cs))
	}
	b.b, b.c = bs[0][1], cs[0][1]
	var err error
	b.sessions, err = b.quoted()
	return b, err
}

// fence is the one fence of a part whose introduction starts with intro.
func (b hscBlock) fence(part, intro string) (string, error) {
	var text []string
	for _, f := range b.fences {
		if f.part == part && strings.HasPrefix(f.intro, intro) && (intro != "" || f.intro == "") {
			text = append(text, f.text)
		}
	}
	if len(text) != 1 {
		return "", fmt.Errorf("the part %q has %d fences under %q, want one", part, len(text), intro)
	}
	return text[0], nil
}

// hscClick is one row of the block's table of repaired clicks.
type hscClick struct {
	file, test string
	line       int
	hosted     []string // run, or run/attempt when the block names the attempt
}

var (
	hscClickRow = regexp.MustCompile("^\\| `(\\w+\\.go):\\d+`.* \\| `:(\\d+)(?:-\\d+)?` \\| `(\\w+)` \\| (.*) \\|$")
	hscHostedID = regexp.MustCompile(`\b(\d{11})(?:, attempt (\d+))?`)
)

func (b hscBlock) clicks() (clicks []hscClick, err error) {
	for i, l := range strings.Split(b.parts[hscClicks], "\n") {
		if !strings.HasPrefix(l, "| `") {
			continue
		}
		m := hscClickRow.FindStringSubmatch(l)
		if m == nil {
			return nil, fmt.Errorf("line %d of the repaired clicks is no row of a click: %s", i+1, l)
		}
		c := hscClick{file: m[1], test: m[3]}
		c.line, _ = strconv.Atoi(m[2])
		for _, h := range hscHostedID.FindAllStringSubmatch(m[4], -1) {
			c.hosted = append(c.hosted, strings.TrimSuffix(h[1]+"/"+h[2], "/"))
		}
		clicks = append(clicks, c)
	}
	return clicks, nil
}

// hscListed: the block lists the sites and no other click, which this suite would not force.
func hscListed(clicks []hscClick) error {
	var got, want []string
	for _, c := range clicks {
		got = append(got, fmt.Sprintf("%s:%d %s %v", c.file, c.line, c.test, c.hosted))
	}
	for _, s := range hscSites {
		want = append(want, fmt.Sprintf("%s:%d %s %v", s.file, s.at, s.test, s.hosted))
	}
	return sabSame("the block's repaired clicks", got, want...)
}

// ---- the sessions the block quotes ----

type hscSession struct {
	log, commit, kind, test string // kind is plain or the site's name
	n                       int
	extra                   bool
	code, pass, fail        int
	runs                    []hscRun
}

const hscDetails = "<details><summary>proof-"

var (
	hscSummary = regexp.MustCompile(`^<details><summary>(proof-\d)\.log, session (\d+): ([BC]), ([\w-]+), (\w+?)(, baseline \(expected to fail\))?: (counts|extra \(P-274 \(2a\)\))</summary>$`)
	hscStarted = regexp.MustCompile(`^started \S+, exit (\d+) at \S+; (\d+) PASS, (\d+) FAIL$`)
	hscOfRun   = regexp.MustCompile(`^run (\d+): (.*)$`)
)

func (s hscSession) id() string { return fmt.Sprintf("%s, %d", s.log, s.n) }

func (s hscSession) site() hscSite {
	return hscSites[slices.IndexFunc(hscSites, func(x hscSite) bool { return x.name == s.kind || s.kind == "plain" && x.test == s.test })]
}

func (b hscBlock) quoted() (all []hscSession, err error) {
	for _, f := range b.fences {
		if f.part != hscProof || !strings.HasPrefix(f.intro, hscDetails) {
			continue
		}
		s, err := b.session(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.intro, err)
		}
		all = append(all, s)
	}
	return all, nil
}

func (b hscBlock) session(f lorFence) (s hscSession, err error) {
	m := hscSummary.FindStringSubmatch(f.intro)
	if m == nil || (m[3] == "B") != (m[6] != "") {
		return s, errors.New("the summary names no session, or a baseline that is not at B")
	}
	s = hscSession{log: m[1], commit: m[3], kind: m[4], test: m[5], extra: m[7] != "counts"}
	s.n, _ = strconv.Atoi(m[2])
	sha, count, overlay := b.c, 20, ""
	if s.commit == "B" {
		sha = b.b
	}
	if s.kind != "plain" {
		// new-term-2 is the overlay at B that opens the panel by its address (P-274 (2a)).
		count, overlay = 10, `-overlay \S+\\ov\\`+s.commit+`\\`+regexp.QuoteMeta(s.kind)+`(?:-2)?\\overlay\.json `
	}
	if !slices.ContainsFunc(hscSites, func(x hscSite) bool { return x.test == s.test && (s.kind == "plain" || x.name == s.kind) }) {
		return s, errors.New("a session of no repaired click")
	}
	lines := strings.Split(strings.TrimSuffix(f.text, "\n"), "\n")
	cmd := regexp.MustCompile(fmt.Sprintf(`^go -C \S+\\wt-%s\\src\\harness test -tags scenario -count=%d %s-timeout 30m -v -run \^%s\$ \./internal/testkit/web$`, s.commit, count, overlay, s.test))
	if len(lines) < 3 || lines[0] != "host XD003, commit "+sha || !cmd.MatchString(lines[1]) {
		return s, fmt.Errorf("it does not start with the commit %s and its command:\n%s", sha, f.text)
	}
	if m = hscStarted.FindStringSubmatch(lines[2]); m == nil {
		return s, fmt.Errorf("the line %q gives no result", lines[2])
	}
	s.code, _ = strconv.Atoi(m[1])
	s.pass, _ = strconv.Atoi(m[2])
	s.fail, _ = strconv.Atoi(m[3])
	if s.pass+s.fail != count {
		return s, fmt.Errorf("%d results, want %d", s.pass+s.fail, count)
	}
	s.runs = make([]hscRun, count)
	for i := range s.runs {
		s.runs[i] = hscRun{result: "PASS", test: s.test}
	}
	failed := 0
	for _, l := range lines[3:] {
		m := hscOfRun.FindStringSubmatch(l)
		if m == nil {
			return s, fmt.Errorf("the line %q is of no run", l)
		}
		n, _ := strconv.Atoi(m[1])
		if n < 1 || n > count {
			return s, fmt.Errorf("the line %q is of no run", l)
		}
		if r := lorResult.FindStringSubmatch(m[2]); r == nil {
			s.runs[n-1].read(m[2])
		} else if s.runs[n-1].result, failed = r[1], failed+1; r[1] != "FAIL" || r[2] != s.test {
			return s, fmt.Errorf("the line %q is no failure of %s", l, s.test)
		}
	}
	for i, r := range s.runs {
		if r.result == "PASS" && len(r.said) > 0 {
			return s, fmt.Errorf("run %d has a failure line and no --- FAIL: %+v", i+1, r.said)
		}
	}
	if failed != s.fail {
		return s, fmt.Errorf("it quotes %d failed runs of %d", failed, s.fail)
	}
	return s, nil
}

// each judges every session of the block that want takes.
func (b hscBlock) each(want func(hscSession) bool, judge func(hscSession) error) error {
	var errs []error
	n := 0
	for _, s := range b.sessions {
		if want(s) {
			n++
			if err := judge(s); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", s.id(), err))
			}
		}
	}
	if n == 0 {
		errs = append(errs, errors.New("the block quotes no such session"))
	}
	return errors.Join(errs...)
}

// extras are the eight sessions at P-274 (2a).
var hscExtras = []string{
	"proof-2, 1 C plain " + hscReload + " " + hscExtra,
	"proof-2, 2 C side-toggle " + hscReload + " " + hscExtra,
	"proof-2, 3 B new-term " + hscReload + " " + hscExtra,
	"proof-2, 4 C new-term " + hscReload + " " + hscExtra,
	"proof-2, 5 C new-s48term TestLaneS48TerminalRows " + hscExtra,
	"proof-3, 1 C side-toggle " + hscReload + " " + hscExtra,
	"proof-3, 2 C new-term " + hscReload + " " + hscExtra,
	"proof-3, 3 C new-s48term TestLaneS48TerminalRows " + hscExtra,
}

// complete: the sessions that count, or the extra ones, are the ones the plan names.
func (b hscBlock) complete(extra bool) error {
	var got, want []string
	for _, s := range b.sessions {
		if s.extra == extra {
			status := "counts"
			if extra {
				status = hscExtra
			}
			got = append(got, fmt.Sprintf("%s %s %s %s %s", s.id(), s.commit, s.kind, s.test, status))
		}
	}
	if extra {
		return sabSame("the extra sessions", got, hscExtras...)
	}
	add := func(commit, kind, test string) {
		want = append(want, fmt.Sprintf("proof-1, %d %s %s %s counts", len(want)+1, commit, kind, test))
	}
	for i, s := range hscSites {
		if i == 0 || hscSites[i-1].test != s.test {
			add("C", "plain", s.test)
		}
	}
	for _, s := range hscSites {
		add("B", s.name, s.test)
		add("C", s.name, s.test)
	}
	return sabSame("the sessions that count", got, want...)
}

func hscAtC(s hscSession) bool    { return s.commit == "C" }
func hscAtB(s hscSession) bool    { return s.commit == "B" }
func hscForced(s hscSession) bool { return s.kind != "plain" }

func (s hscSession) held() error { return s.site().held(s.runs, s.code, len(s.runs)) }

func (s hscSession) broke() error {
	if n := s.site().lost(s.runs); n == 0 || s.code != 1 {
		return fmt.Errorf("the baseline exits %d with %d failures at the click, want 1 with at least one", s.code, n)
	}
	return nil
}

func (s hscSession) probed() error {
	_, _, err := s.site().probed(s.runs, s.commit == "B")
	return err
}

// row is the line of the proof's table that the quoted session gives.
func (s hscSession) row() (string, error) {
	kind, probes, passes, at := "plain", "", "", 0
	status := "**counts**"
	if s.extra {
		status = hscExtra
	}
	if s.kind != "plain" {
		redraws, ended, err := s.site().probed(s.runs, s.commit == "B")
		if err != nil || len(redraws) == 0 {
			return "", fmt.Errorf("no redraws: %w", err)
		}
		kind, probes = "forced, "+s.kind, fmt.Sprintf("%d, %d to %d", len(redraws), slices.Min(redraws), slices.Max(redraws))
		if len(ended) > 0 {
			status += "; runs " + strings.Trim(strings.ReplaceAll(fmt.Sprint(ended), " ", " and "), "[]") + " `ended before the probe`"
		}
	}
	if s.commit == "B" {
		kind, at = kind+", *baseline (expected to fail)*", s.site().lost(s.runs)
	} else {
		n := 0
		for _, r := range s.runs {
			if s.site().passes(r) == nil {
				n++
			}
		}
		passes, at = fmt.Sprintf("%d of %d", n, len(s.runs)), len(s.runs)-n
	}
	return fmt.Sprintf("| %s | %s | %s | `%s` | %d | %d | %d | %s | %d | %s | %s |", s.id(), s.commit, kind, s.test, s.code, s.pass, s.fail, passes, at, probes, status), nil
}

var hscRow = regexp.MustCompile(`(?m)^\| proof-.*$`)

func (b hscBlock) agrees() error {
	var want []string
	for _, s := range b.sessions {
		row, err := s.row()
		if err != nil {
			return fmt.Errorf("%s: %w", s.id(), err)
		}
		want = append(want, row)
	}
	return sabSame("the rows of the proof's table", hscRow.FindAllString(b.parts[hscProof], -1), want...)
}

func (b hscBlock) clean() error {
	head, err := b.fence(hscProof, "")
	if err != nil {
		return err
	}
	for _, l := range []string{
		"host: XD003; go version go1.27.5 windows/amd64",
		"B commit: " + b.b + "; dirty files: 0",
		"C commit: " + b.c + "; dirty files: 0",
	} {
		if !strings.Contains(head, l+"\n") {
			return fmt.Errorf("the proof's head has no line %q:\n%s", l, head)
		}
	}
	if !strings.Contains(head, "GOWORK=off DSH_TEST_RECONNECT_SCALE=0.05 ") {
		return fmt.Errorf("the proof's head does not give the environment of P-272:\n%s", head)
	}
	probe, err := b.fence(hscProbes, fmt.Sprintf("<details><summary>probe_test.go, SHA-256 %X</summary>", sha256.Sum256([]byte(hscProbe))))
	if err == nil && probe != hscProbe {
		err = errors.New("the block's probe is not the one that scenario 1 uses")
	}
	return err
}

// ---- the failures behind the clicks ----

const hscBehind = "**Failures behind the clicks at C, with their owners.**"

var (
	hscNamed   = regexp.MustCompile(`(?m)^(proof-\d, session \d+, run \d+(?: \(extra\))?: \w+\.go:\d+): (.+)\n  statement: (.+)\n  owner: (.+)\n`)
	hscOwnless = regexp.MustCompile("(?m)^- `(\\w+)`, `(\\w+\\.go:\\d+)`: ``(.+)``\\. At C (\\d+) runs? \\(.*$")
	hscNone    = regexp.MustCompile(`(?m)^\*\*Failures behind the clicks without an owner\*\*:? *\n?\n?(?:- )?none\.?$`)
)

// owned holds the two lists to the failure lines of every session at C. statement gives a
// line of C.
func (b hscBlock) owned(statement func(file string, line int) (string, error)) error {
	text, err := b.fence(hscProof, hscBehind)
	if err != nil {
		return err
	}
	named := hscNamed.FindAllStringSubmatch(text, -1)
	if left := hscNamed.ReplaceAllString(text, ""); left != "" {
		return fmt.Errorf("the list of failures has lines that name none:\n%s", left)
	}
	open := map[string][]string{} // the messages of each test and line without an owner
	i := 0
	for _, s := range b.sessions {
		if s.commit != "C" {
			continue
		}
		for r, run := range s.runs {
			for _, l := range run.failures(s.site().file) {
				at := fmt.Sprintf("%s, session %d, run %d", s.log, s.n, r+1)
				if s.extra {
					at += " (extra)"
				}
				at += fmt.Sprintf(": %s:%d", l.file, l.line)
				if i >= len(named) || named[i][1] != at {
					return fmt.Errorf("entry %d of the failures is not %q", i+1, at)
				}
				source, err := statement(l.file, l.line)
				if err != nil {
					return err
				}
				// The block cuts long lines and says so.
				quoted, cut := strings.CutSuffix(named[i][3], " ...")
				owner := hscOwner(l.file, l.line)
				if owner == "none" {
					owner = "none, see the next list"
				}
				if !strings.HasPrefix(l.text, named[i][2]) || quoted != source && !(cut && strings.HasPrefix(source, quoted)) || named[i][4] != owner {
					return fmt.Errorf("%s is listed as %q, want the message %q, the statement %q and the owner %q", at, named[i][2:], l.text, source, owner)
				}
				i++
				if strings.HasPrefix(owner, "none") {
					key := fmt.Sprintf("%s %s:%d", s.test, l.file, l.line)
					open[key] = append(open[key], l.text)
				}
			}
		}
	}
	if i != len(named) {
		return fmt.Errorf("the block lists %d failures, its sessions have %d", len(named), i)
	}
	rows := hscOwnless.FindAllStringSubmatch(b.parts[hscProof], -1)
	if len(rows) != len(open) || len(open) == 0 && !hscNone.MatchString(b.parts[hscProof]) {
		return fmt.Errorf("the list without an owner has %d lines, want %d, or none", len(rows), len(open))
	}
	for _, r := range rows {
		o := open[r[1]+" "+r[2]]
		if len(o) == 0 || r[4] != strconv.Itoa(len(o)) || !strings.HasPrefix(o[0], r[3]) {
			return fmt.Errorf("the line %q does not go with the sessions: %q", r[0], o)
		}
		delete(open, r[1]+" "+r[2]) // a second copy would hide a missing line
		machine := !slices.ContainsFunc(o, func(m string) bool { return !strings.Contains(m, hscNoSpace) })
		if len(o) > 1 && !machine && !regexp.MustCompile(`plan gap \S*\d`).MatchString(r[0]) {
			return fmt.Errorf("%s failed %d times at C and its line names no plan gap: %s", r[2], len(o), r[0])
		}
	}
	return nil
}

const hscNoPart = "not part of the proof"

var (
	hscLogName = regexp.MustCompile(`[\w.-]+\.log\b`)
	hscProofs  = regexp.MustCompile(`^proof-[123]\.log$`)
	hscTrial   = regexp.MustCompile(`(?i)\b(?:smoke|trials?|iter\d[\w-]*)\b`)
)

// others: the control and each earlier trial that the block names are no part of the proof
// (P-274 (2b)), and no session was run again, so every session of the table counts or is
// extra. The proof's own lines about a trial say so there; the list of logs only names them.
func (b hscBlock) others() error {
	for _, l := range []string{"\n**Sessions run again (P-272 (4)):** none.", " not part of the proof: `control-B-plain.log`"} {
		if strings.Count(b.parts[hscProof], l) != 1 {
			return fmt.Errorf("the proof does not say %q once", strings.TrimSpace(l))
		}
	}
	trials := func(l string) []string {
		return slices.DeleteFunc(append(hscLogName.FindAllString(l, -1), hscTrial.FindAllString(l, -1)...), hscProofs.MatchString)
	}
	var out []string // the names that the proof leaves out
	for _, l := range strings.Split(b.parts[hscProof], "\n") {
		names := trials(l)
		if len(names) > 0 && (!strings.Contains(l, hscNoPart) || strings.HasPrefix(l, "<details>")) {
			return fmt.Errorf("the proof names %q and does not say that it is %s: %s", names, hscNoPart, l)
		}
		out = append(out, names...)
	}
	for part, text := range b.parts {
		for _, name := range trials(text) {
			if !slices.Contains(out, name) {
				return fmt.Errorf("the part %q names %q, which the proof does not call %s", part, name, hscNoPart)
			}
		}
	}
	return nil
}

// ---- the hosted runs ----

var hscRunAt = regexp.MustCompile("(?m)^Run \\[(\\d+)\\]\\(https://github\\.com/" + mcrSlug + "/actions/runs/(\\d+)\\), event `\\w+`, head `([0-9a-f]{40})`")

// hostedID is the run the block names for C. P-272 (4) (c) also allows a clean merge of main
// on top of C; this PR did not need one.
func (b hscBlock) hostedID() (string, error) {
	m := hscRunAt.FindAllStringSubmatch(b.parts[hscHosted], -1)
	if len(m) != 1 || m[0][1] != m[0][2] || m[0][3] != b.c {
		return "", fmt.Errorf("the hosted proof names the runs %q, want one with the head %s", m, b.c)
	}
	return m[0][1], nil
}

// hscLost is the line of a job's log (go test -json) where the site's old Click lost its node.
func hscLost(log string, s hscSite) string {
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, "with given id") && strings.Contains(l, `"Test":"`+s.test+`"`) && strings.Contains(l, s.file+":") && strings.Contains(l, ": "+s.says) {
			return strings.TrimSpace(l)
		}
	}
	return ""
}

// ---- the change ----

// hscOnly: the five files and those of at most three clicks more, all of the web testkit.
func hscOnly(clicks []hscClick, changed []string) error {
	want := hscFiles()
	for _, c := range clicks {
		if !slices.Contains(want, c.file) {
			want = append(want, c.file)
		}
	}
	if len(clicks) > len(hscSites)+3 {
		return fmt.Errorf("the block adds %d clicks, at most three may be", len(clicks)-len(hscSites))
	}
	for i := range want {
		want[i] = lorWeb + want[i]
	}
	slices.Sort(want)
	return sabSame("the files of the PR", slices.Sorted(slices.Values(changed)), want...)
}

var hscClickCall = regexp.MustCompile(`\.Click$`)

// hscUnclicked: no Click is left on a control that lost one.
func hscUnclicked(file, head string) error {
	calls, err := lorCalls(head, hscClickCall)
	if err != nil {
		return err
	}
	for _, c := range calls {
		for _, sel := range []string{"#side-toggle", "#aside form.side-new button", "-use"} {
			if strings.Contains(c, sel) {
				return fmt.Errorf("%s still has %s", file, c)
			}
		}
	}
	return nil
}

// hscAsserts: the only assertions gone from a file are those of its replaced presses.
func hscAsserts(file, base, head string) error {
	lost, err := lorGone(base, head, lorAssert)
	if err != nil {
		return err
	}
	var want []string
	for _, s := range hscSites {
		if s.file == file {
			for _, g := range s.gone {
				want = append(want, s.test+": "+g)
			}
		}
	}
	return sabSame("the assertions gone from "+file, lost, want...)
}

// hscNew: the waits a file gains are its sites' presses.
func hscNew(file, base, head string) error {
	added, err := lorGone(head, base, lorWaits)
	if err != nil {
		return err
	}
	n := 0
	for _, s := range hscSites {
		if s.file != file {
			continue
		}
		n++
		press := "r.waitFor(t, " + strconv.Quote(s.wait) + ", " + s.press
		if !slices.ContainsFunc(added, func(a string) bool { return strings.HasPrefix(a, s.test+": ") && strings.Contains(a, press) }) {
			return fmt.Errorf("%s has no new wait %s", file, press)
		}
	}
	if len(added) != n {
		return fmt.Errorf("%s gains %d waits, want %d:\n%s", file, len(added), n, strings.Join(added, "\n"))
	}
	return nil
}

const (
	hscMarked   = "if (window.lanePressed === ` + q + ` || ` + done + `) return true;"
	hscCover    = "if (!(box.height > 0) || !b.contains(document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2))) return false;"
	hscMark     = "window.lanePressed = ` + q + `;"
	hscPressNow = "b.click();"
)

// hscFunc is the body of a func of the file on one line.
func hscFunc(src, name string) (string, error) {
	p, err := tcrParse(src)
	if err != nil {
		return "", err
	}
	fd, err := p.fn(name)
	if err != nil {
		return "", err
	}
	return p.text(fd.Body), nil
}

// hscChecks: the expression checks, marks and presses, in this order, and presses once.
func hscChecks(src, diff string) error {
	body, err := hscFunc(src, "lanePress")
	if err != nil {
		return err
	}
	at := -1
	for _, step := range []string{
		"q := strconv.Quote(sel)",
		"const b = document.querySelector(` + q + `);",
		"const box = b.getBoundingClientRect();",
		hscCover,
		"if (!(` + ready + `)) return false;",
		hscMark,
		hscPressNow,
	} {
		i := strings.Index(body, step)
		if i <= at || strings.Count(body, step) != 1 {
			return fmt.Errorf("lanePress does not have %q once in its place:\n%s", step, body)
		}
		at = i
	}
	n := 0
	for _, l := range strings.Split(diff, "\n") {
		if strings.HasPrefix(l, "+") {
			n += strings.Count(l, ".click()")
			if strings.Contains(l, ".Click(") {
				return fmt.Errorf("the PR adds a Click: %s", l)
			}
		}
	}
	if n != 1 {
		return fmt.Errorf("the PR adds %d click() calls, want lanePress's one", n)
	}
	return nil
}

// hscTrue: before it looks for the control, the expression is true at the mark or at the
// press's result, and nowhere else without a press. hscNew has read the results that the
// tests give; laneNewTerm's is read here.
func hscTrue(src string) error {
	body, err1 := hscFunc(src, "lanePress")
	term, err2 := hscFunc(src, "laneNewTerm")
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	before, after, ok := strings.Cut(body, hscMarked)
	_, last, _ := strings.Cut(after, hscPressNow)
	if !ok || strings.Contains(before, "document.") || strings.Count(after, "return true") != 1 || !strings.HasPrefix(last, " return true;") {
		return fmt.Errorf("lanePress is true without a press elsewhere than at its mark or result:\n%s", body)
	}
	want := "{ return lanePress(" + hscNewSel + ", `new URLSearchParams(location.search).get('side') !== `+strconv.Quote(before), `true`) }"
	return sabSame("laneNewTerm's body", []string{term}, want)
}

// ---- the steps ----

type hscWorld struct {
	s         *mcrSuite
	pts       *ptsWorld
	dir, base string // the checkout of the head, and its merge base with origin/main

	overlays []string
	sessions []mcrRun

	block   hscBlock
	clicks  []hscClick
	changed []string
	texts   map[string][2]string // each changed file by its base name, at M and at X
	five    map[string]string    // the five files at X
	diff    string
	losses  int

	ancestor mcrRun
	later    []string
	hosted   lorHostedRun
}

// fetched has the PR's head in this clone, which the squash merge leaves off main, fetches
// origin/main and takes the merge base from it.
func (w *hscWorld) fetched() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", hscHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", hscPR))
	}
	if err != nil {
		return err
	}
	// With s.head set, Stage 22.1's step only fetches origin/main.
	w.s.head = hscHead
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	out, err := w.s.git("merge-base", "origin/main", hscHead)
	w.base = strings.TrimSpace(out)
	fmt.Printf("    | X %s, M %s\n", hscHead, w.base)
	return err
}

// live finds the stage's one PR on GitHub, holds the pinned head to it and reads its block.
func (w *hscWorld) live() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", hscBranch, "--state", "all", "--json", "number,headRefOid")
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
	if len(prs) != 1 || prs[0].Number != hscPR || prs[0].HeadRefOid != hscHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s", hscBranch, prs, hscPR, hscHead)
	}
	w.s.pr = hscPR
	if err := w.fetched(); err != nil {
		return err
	}
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	if w.block, err = hscParse(desc); err != nil {
		return err
	}
	fmt.Printf("    | B %s, C %s, %d sessions\n", w.block.b, w.block.c, len(w.block.sessions))
	base, err := w.s.git("merge-base", w.block.c, "origin/main")
	if err != nil {
		return err
	}
	if base = strings.TrimSpace(base); base != w.block.b {
		return fmt.Errorf("the block's B is %s, the merge base of C and origin/main %s", w.block.b, base)
	}
	if w.clicks, err = w.block.clicks(); err != nil {
		return err
	}
	return hscListed(w.clicks)
}

func (w *hscWorld) lay() error {
	tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
	if err != nil {
		return err
	}
	for _, s := range hscSites {
		file, err := hscOverlay(w.dir, tmp, s)
		if err != nil {
			return fmt.Errorf("the overlay of %s: %w", s.name, err)
		}
		w.overlays = append(w.overlays, file)
	}
	return nil
}

func (w *hscWorld) force() error {
	for i, s := range hscSites {
		fmt.Printf("    | session %d/%d: %s\n", i+1, len(hscSites), s.name)
		r, err := s.settled(func() (mcrRun, error) {
			r, err := w.pts.run(w.dir, fmt.Sprintf(hscCmd, s.test), w.overlays[i])
			for n, run := range hscRuns(r.out) {
				fmt.Printf("    | run %d: %s %s\n", n+1, run.result, strings.Join(run.probes, "; "))
			}
			return r, err
		})
		if err != nil {
			return err
		}
		w.sessions = append(w.sessions, r)
	}
	return nil
}

func (w *hscWorld) each(judge func(mcrRun, hscSite) error) error {
	if len(w.sessions) != len(hscSites) {
		return fmt.Errorf("%d sessions ran, want %d", len(w.sessions), len(hscSites))
	}
	var errs []error
	for i, s := range hscSites {
		if err := judge(w.sessions[i], s); err != nil {
			errs = append(errs, fmt.Errorf("%w\n%s", err, w.sessions[i].out))
		}
	}
	return errors.Join(errs...)
}

// landed holds a session to P-274 (1) and names each failure behind the click.
func (w *hscWorld) landed(r mcrRun, s hscSite) error {
	runs := hscRuns(r.out)
	if err := s.held(runs, r.code, 10); err != nil {
		return err
	}
	src, err := os.ReadFile(filepath.Join(w.dir, filepath.FromSlash(lorWeb), s.file))
	if err != nil {
		return err
	}
	for i, run := range runs {
		for _, l := range run.failures(s.file) {
			statement, err := hscLine(string(src), l.line)
			if err != nil {
				return err
			}
			fmt.Printf("    | %s, run %d, behind the click: %s:%d: %s\n    |   statement: %s\n    |   owner: %s\n", s.name, i+1, l.file, l.line, l.text, statement, hscOwner(l.file, l.line))
		}
	}
	return nil
}

func hscLine(src string, n int) (string, error) {
	lines := strings.Split(src, "\n")
	if n < 1 || n > len(lines) {
		return "", fmt.Errorf("the file has no line %d", n)
	}
	return strings.TrimSpace(lines[n-1]), nil
}

func (w *hscWorld) runDiff() error {
	out, err := w.s.git("diff", "--name-only", w.base, hscHead, "--", ".", ":(exclude)"+hscE2E+"*")
	w.changed = strings.Fields(out)
	return err
}

func (w *hscWorld) readFive() error {
	w.five = map[string]string{}
	for _, file := range hscFiles() {
		src, err := w.s.git("show", hscHead+":"+lorWeb+file)
		if err != nil {
			return err
		}
		w.five[file] = src
	}
	return nil
}

func (w *hscWorld) readBoth() (err error) {
	if err := w.runDiff(); err != nil {
		return err
	}
	w.texts = map[string][2]string{}
	for _, path := range w.changed {
		base, err1 := w.s.git("show", w.base+":"+path)
		head, err2 := w.s.git("show", hscHead+":"+path)
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		w.texts[strings.TrimPrefix(path, lorWeb)] = [2]string{base, head}
	}
	if _, ok := w.texts[hscTerm]; !ok {
		return fmt.Errorf("the PR does not change %s", hscTerm)
	}
	w.diff, err = w.s.git(append([]string{"diff", "--no-ext-diff", "--no-color", "-U0", w.base, hscHead, "--"}, w.changed...)...)
	return err
}

func (w *hscWorld) files(judge func(file, base, head string) error) error {
	var errs []error
	for file, t := range w.texts {
		if err := judge(file, t[0], t[1]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file, err))
		}
	}
	return errors.Join(errs...)
}

func (w *hscWorld) sameLimit() error {
	for _, rev := range []string{w.base, hscHead} {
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

// readLosses reads the failed jobs of each run the block names, of the attempt it names or
// of all, until one has the click's loss.
func (w *hscWorld) readLosses() error {
	for i, c := range w.clicks {
		for _, h := range c.hosted {
			line, err := w.loss(h, hscSites[i])
			if err != nil {
				return err
			}
			fmt.Printf("    | %s of %s: %.400s\n", h, hscSites[i].name, line)
			if line != "" {
				w.losses++
			}
		}
	}
	return nil
}

func (w *hscWorld) loss(hosted string, s hscSite) (string, error) {
	id, attempt, one := strings.Cut(hosted, "/")
	runs := "repos/" + mcrSlug + "/actions/runs/" + id
	first, last := 1, 0
	if one {
		n, err := strconv.Atoi(attempt)
		if err != nil {
			return "", err
		}
		first, last = n, n
	} else {
		out, err := w.s.gh("api", runs, "-q", ".run_attempt")
		if err != nil {
			return "", err
		}
		if last, err = strconv.Atoi(strings.TrimSpace(out)); err != nil {
			return "", err
		}
	}
	for n := first; n <= last; n++ {
		out, err := w.s.gh("api", fmt.Sprintf("%s/attempts/%d/jobs?per_page=100", runs, n), "-q", `.jobs[] | select(.conclusion == "failure") | .id`)
		if err != nil {
			return "", err
		}
		for _, job := range strings.Fields(out) {
			log, err := w.s.gh("api", "--allow-escape-sequences", "repos/"+mcrSlug+"/actions/jobs/"+job+"/logs")
			if err != nil {
				return "", err
			}
			if l := hscLost(log, s); l != "" {
				return l, nil
			}
		}
	}
	return "", nil
}

func (w *hscWorld) allLost() error {
	want := 0
	for _, c := range w.clicks {
		want += len(c.hosted)
	}
	if want == 0 || w.losses != want {
		return fmt.Errorf("%d of the %d hosted runs that the block names have the loss of their click", w.losses, want)
	}
	return nil
}

func (w *hscWorld) onlyE2E() error {
	if err := ptsZero(w.ancestor); err != nil {
		return err
	}
	for _, sha := range w.later {
		out, err := w.s.git("show", "--format=", "--name-only", sha, "--", "src/harness")
		if err != nil {
			return err
		}
		for _, path := range strings.Fields(out) {
			if !strings.HasPrefix(path, hscE2E) {
				return fmt.Errorf("%s, after C, changes %s", sha, path)
			}
		}
	}
	return nil
}

func (w *hscWorld) readHosted() error {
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

func (w *hscWorld) owned() error {
	at := map[string]string{}
	return w.block.owned(func(file string, line int) (string, error) {
		if _, ok := at[file]; !ok {
			src, err := w.s.git("show", w.block.c+":"+lorWeb+file)
			if err != nil {
				return "", err
			}
			at[file] = src
		}
		return hscLine(at[file], line)
	})
}

func InitializeScenario_evidence_record_repair_recovery_browser_lane_header_and_side_panel_click_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, hsc.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &hscWorld{s: hsc, pts: &ptsWorld{s: hsc}}
	term := func() string { return w.texts[hscTerm][1] }

	step("this stage's PR, read live, whose block lists the six clicks of P-272", w.live)

	step("the Windows lane machine with its Chrome and Go 1.27.5", (&lorWorld{s: hsc}).machine)
	step("a clean checkout of this stage's PR head", func() (err error) { w.dir, err = w.pts.checkout(hscHead); return err })
	step(`outside it one overlay for each of those clicks, which redraws the click's region through "htmx.swap" from before the click until its wait has returned`, w.lay)
	step(`the test of each click runs with "PROBE=forced" and "-count=10", one session for each click, which is run again at most twice when a run ended in front of a click with no failure at one`, w.force)
	step("in every session all 10 runs pass the click with no failure outside the test's own statements, and each failure behind it is named with its statement and owner", func() error { return w.each(w.landed) })
	step(`every run has its one line "PROBE forced <site> redraws=<n> err=<nil>" with <n> of at least 1`, func() error {
		return w.each(func(r mcrRun, s hscSite) error { _, _, err := s.probed(hscRuns(r.out), false); return err })
	})

	step(`"git diff --name-only <M> <X>" runs, leaving out this stage's e2e files`, w.runDiff)
	step("the five files of P-272 (2) are read at X", w.readFive)
	step("the log of each hosted run that the block names for a click is read", w.readLosses)
	step("the diff lists exactly those five files and the files of the clicks that the block adds, at most three, all under src/harness/internal/testkit/web/", func() error { return hscOnly(w.clicks, w.changed) })
	step(`no Click on "#side-toggle", on "#aside form.side-new button" or on the preset's "-use" button is left in the five files`, func() error {
		var errs []error
		for file, src := range w.five {
			errs = append(errs, hscUnclicked(file, src))
		}
		return errors.Join(errs...)
	})
	step(`each of those logs has a line with "with given id" for that click's test`, w.allLost)

	step("this stage's PR head X, with origin/main fetched and M their merge base", w.fetched)
	step(`the files that "git diff --name-only <M> <X>" lists, leaving out this stage's e2e files, are read at both`, w.readBoth)
	step(`no added line holds "t.Skip", "time.Sleep" or a new time limit`, func() error { return lorAdds(w.diff) })
	step(`"laneWait" is 60 s at both`, w.sameLimit)
	step("every t.Error, t.Errorf, t.Fatal and t.Fatalf of M is still there under the same conditions, save those that only report the error of a replaced Click or of the replaced choice of the preset", func() error { return w.files(hscAsserts) })
	step("every r.waitFor call of M is still there", func() error {
		return w.files(func(_, base, head string) error {
			lost, err := lorGone(base, head, lorWaits)
			return errors.Join(err, sabSame("the waits that are gone or changed", lost))
		})
	})
	step(`each new expression checks the control's height and what covers its centre, marks the window, and only then makes its one "click()"`, func() error {
		return errors.Join(w.files(hscNew), hscChecks(term(), w.diff))
	})
	step("it is true without a press when the mark or the result of P-272 (3) is there", func() error { return hscTrue(term()) })

	step(`"git merge-base --is-ancestor <C> <X>" runs`, func() (err error) {
		w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, hscHead)
		return err
	})
	step(`"git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" runs`, func() error {
		out, err := w.s.git("log", "--first-parent", "--no-merges", "--format=%H", w.block.c+".."+hscHead, "--", "src/harness")
		w.later = strings.Fields(out)
		return err
	})
	step(`the hosted run that the block names is read with "gh run view"`, w.readHosted)
	step("C is X or an ancestor of it, and the log lists only this stage's e2e commits", w.onlyE2E)
	step("the block's sessions ran in clean checkouts of B and C, with the probe that scenario 1 uses", func() error { return w.block.clean() })
	step("the sessions that count are one plain one at C for each of the five tests, and a forced one at B and at C for each click", func() error { return w.block.complete(false) })
	step("it quotes for C 20 of 20 plain runs and 10 of 10 forced runs that pass the click", func() error { return w.block.each(hscAtC, hscSession.held) })
	step("it quotes for B at least one failure at the click in each forced session", func() error { return w.block.each(hscAtB, hscSession.broke) })
	step(`every forced run has its "PROBE forced" line with a redraw and "err=<nil>", save a run at B that is marked "ended before the probe" and failed in front of the probe`, func() error { return w.block.each(hscForced, hscSession.probed) })
	step("its table gives the results of the sessions it quotes", func() error { return w.block.agrees() })
	step("every failure line at C is listed with its statement at C and its owner, and the ones without an owner have their own list", w.owned)
	step(`the eight sessions of "proof-2.log" and "proof-3.log" are extra without a failure at a repaired click, the control and each earlier trial that the block names are no part of the proof, and no session was run again`, func() error {
		return errors.Join(w.block.complete(true), w.block.others(), w.block.each(func(s hscSession) bool { return s.extra && s.commit == "C" }, hscSession.held))
	})
	step(`the hosted run's head is C, with both jobs "success" in at most 3 attempts`, func() error { return w.hosted.proves(w.block.c) })
}

func TestE2E_evidence_record_repair_recovery_browser_lane_header_and_side_panel_click_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(hscName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	hsc = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                hscName,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_browser_lane_header_and_side_panel_click_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"evidence_record_repair_recovery_browser_lane_header_and_side_panel_click_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the browser lane header and side panel click repair scenarios failed")
	}
}

// ---- the judges refuse ----

func TestHscRunThatMissesItsClickIsRefused(t *testing.T) {
	s := hscSites[1] // side-toggle: its last click and wait end at line 107
	const probe = "    probe_test.go:71: PROBE forced side-toggle redraws=9 err=<nil>\n"
	const lane = "    lane_term_test.go:66: lane dsh: C:\\tmp\\dsh.exe\n"
	const fail = "--- FAIL: TestLaneTerminalSurvivesReload (9.00s)\n"
	const behind = "    lane_term_test.go:109: no prompt\n"
	const unused = "    web.go:310: web: tripwire UnusedRecordings fired 1 time(s):\n"
	const console = "    web.go:310: web: tripwire ConsoleErrors fired 1 time(s):\n"
	for _, c := range []struct {
		name, out string
		code      int
		pass      bool
	}{
		{"passed", probe + "--- PASS: TestLaneTerminalSurvivesReload (9.00s)\n", 0, true},
		{"failed behind the click", probe + lane + "    lane_term_test.go:109: no prompt\n" + fail, 1, true},
		{"failed at the wait", probe + "    lane_term_test.go:107: wait\n" + fail, 1, false},
		{"failed at the click before a late probe line", "    lane_term_test.go:103: wait\n" + probe + fail, 1, false},
		{"failed at the click and behind it", probe + "    lane_term_test.go:103: wait\n    lane_term_test.go:109: no prompt\n" + fail, 1, false},
		{"failed at no statement of its own", probe + lane + "    web.go:310: tripwire\n" + fail, 1, false},
		{"failed behind the click, with its logs", probe + lane + behind + "    track.go:243: scenario report C:\\tmp\\r.jsonl: {}\n    web.go:357: web: the run's evidence is in C:\\tmp\n" + fail, 1, true},
		{"failed behind the click, which left a reply unused", probe + behind + unused + fail, 1, true},
		{"failed at the tripwires, which the test names", probe + console + "    lane_term_test.go:229: tripwires {ConsoleErrors:[lost] UnusedRecordings:[] Resets:[]}\n" + fail, 1, true},
		{"failed at tripwires, of which the test names another", probe + unused + "    lane_term_test.go:229: tripwires {ConsoleErrors:[lost] UnusedRecordings:[] Resets:[]}\n" + fail, 1, false},
		{"failed behind the click and at a tripwire of its own", probe + behind + console + fail, 1, false},
		{"failed behind the click and at the host's stop", probe + behind + "    web.go:299: web: stopping dsh web: exit status 2\n" + fail, 1, false},
		{"failed behind the click and at its evidence", probe + behind + "    web.go:354: web: saving the evidence: denied\n" + fail, 1, false},
		{"failed behind the click and in another file", probe + behind + "    lane_test.go:40: no session\n" + fail, 1, false},
		{"failed behind the click and crashed", probe + behind + fail + "panic: boom\n", 1, false},
		{"failed with exit code 0", probe + "    lane_term_test.go:109: no prompt\n" + fail, 0, false},
		{"passed with exit code 1", probe + "--- PASS: TestLaneTerminalSurvivesReload (9.00s)\n", 1, false},
		{"skipped", "--- SKIP: TestLaneTerminalSurvivesReload (0.00s)\n", 0, false},
		{"another test", probe + "--- PASS: TestLaneSidePanesSplit (9.00s)\n", 0, false},
		{"no run", "", 0, false},
	} {
		if err := s.held(hscRuns(c.out), c.code, 1); (err == nil) != c.pass {
			t.Errorf("%s: %v, want a pass: %t", c.name, err, c.pass)
		}
	}
}

func TestHscProbeThatDidNotRedrawIsRefused(t *testing.T) {
	s := hscSites[1]
	good := "PROBE forced side-toggle redraws=9 err=<nil>"
	front := []lorLine{{hscTerm, s.atB[0] - 1, "the lane is not ready"}}
	for _, c := range []struct {
		name string
		run  hscRun
		atB  bool
		pass bool
	}{
		{"redrawn", hscRun{probes: []string{good}}, false, true},
		{"no line", hscRun{result: "PASS"}, false, false},
		{"two lines", hscRun{probes: []string{good, good}}, false, false},
		{"no redraw", hscRun{probes: []string{"PROBE forced side-toggle redraws=0 err=<nil>"}}, false, false},
		{"an error", hscRun{probes: []string{"PROBE forced side-toggle redraws=9 err=closed"}}, false, false},
		{"another site", hscRun{probes: []string{"PROBE forced new-term redraws=9 err=<nil>"}}, false, false},
		{"ended in front of the probe at B", hscRun{result: "FAIL", said: front}, true, true},
		{"ended in front of the probe at C", hscRun{result: "FAIL", said: front}, false, false},
		{"failed at the click of B without a line", hscRun{result: "FAIL", said: []lorLine{{hscTerm, s.atB[0], "open"}}}, true, false},
	} {
		if _, _, err := s.probed([]hscRun{c.run}, c.atB); (err == nil) != c.pass {
			t.Errorf("%s: %v, want a pass: %t", c.name, err, c.pass)
		}
	}
}

func TestHscSessionIsRunAgainOnlyForARunInFrontOfAClick(t *testing.T) {
	s := hscSites[4] // new-s48term: its clicks report at lines 120 and 134
	const probe = "    probe_test.go:71: PROBE forced new-s48term redraws=3 err=<nil>\n"
	const pass = probe + "--- PASS: TestLaneS48TerminalRows (9.00s)\n"
	failed := func(at string) string {
		return probe + "    lane_s48_term_test.go:" + at + ": failed\n--- FAIL: TestLaneS48TerminalRows (9.00s)\n"
	}
	for _, c := range []struct {
		name string
		outs []string // of the sessions there are to run
		runs int      // the sessions that ran
		pass bool
	}{
		{"all pass", []string{pass}, 1, true},
		{"ended between the clicks, then passed", []string{failed("122"), pass}, 2, true},
		{"ended in front of both, then behind both", []string{failed("80"), failed("136")}, 2, true},
		{"ended between the clicks, with a failure outside the test", []string{strings.Replace(failed("122"), "--- FAIL", "    web.go:299: web: stopping dsh web: no\n--- FAIL", 1)}, 1, false},
		{"ended between the clicks three times", []string{failed("122"), failed("122"), failed("122")}, 3, false},
		{"failed at the first click", []string{failed("120")}, 1, false},
		{"failed at the second click", []string{failed("134")}, 1, false},
		{"another run failed at a click", []string{failed("122") + failed("134")}, 1, false},
		{"another run has no probe line", []string{failed("122") + strings.TrimPrefix(pass, probe)}, 1, false},
		{"ended between the clicks, then failed at one", []string{failed("122"), failed("120")}, 2, false},
	} {
		n := 0
		r, err := s.settled(func() (mcrRun, error) {
			n++
			if n > len(c.outs) {
				return mcrRun{}, errors.New("one session too many")
			}
			out := c.outs[n-1]
			code := 0
			if strings.Contains(out, "--- FAIL") {
				code = 1
			}
			return mcrRun{out: out, code: code}, nil
		})
		runs := hscRuns(r.out)
		if err == nil {
			_, _, probed := s.probed(runs, false)
			err = errors.Join(s.held(runs, r.code, len(runs)), probed)
		}
		if n != c.runs || (err == nil) != c.pass {
			t.Errorf("%s: %d sessions, %v; want %d and a pass: %t", c.name, n, err, c.runs, c.pass)
		}
	}
}

func TestHscFailureWithoutAnOwnerThatHasNoLineIsRefused(t *testing.T) {
	const file, test, source = "lane_s48_term_test.go", "TestLaneS48TerminalRows", "t.Fatal(err)"
	s := hscSession{log: "proof-1", commit: "C", kind: "plain", test: test, n: 1}
	named := ""
	for i, line := range []int{136, 249} {
		s.runs = append(s.runs, hscRun{result: "FAIL", test: test, said: []lorLine{{file, line, "no row"}}})
		named += fmt.Sprintf("proof-1, session 1, run %d: %s:%d: no row\n  statement: %s\n  owner: none, see the next list\n", i+1, file, line, source)
	}
	row := func(line, runs int) string {
		return fmt.Sprintf("- `%s`, `%s:%d`: ``no row``. At C %d run (proof-1).\n", test, file, line, runs)
	}
	for _, c := range []struct {
		name, rows string
		pass       bool
	}{
		{"a line for each", row(136, 1) + row(249, 1), true},
		{"one line twice and the other missing", row(136, 1) + row(136, 1), false},
		{"one line missing", row(136, 1), false},
		{"a line for each and one of them twice", row(136, 1) + row(249, 1) + row(249, 1), false},
		{"a line that no session has", row(136, 1) + row(250, 1), false},
		{"a wrong number of runs", row(136, 1) + row(249, 2), false},
	} {
		b := hscBlock{
			parts:    map[string]string{hscProof: c.rows},
			fences:   []lorFence{{hscProof, hscBehind, named}},
			sessions: []hscSession{s},
		}
		err := b.owned(func(string, int) (string, error) { return source, nil })
		if (err == nil) != c.pass {
			t.Errorf("%s: %v, want a pass: %t", c.name, err, c.pass)
		}
	}
}

func TestHscTrialThatIsNotLeftOutOfTheProofIsRefused(t *testing.T) {
	const good = "The sessions of `proof-2.log` are extra.\n**Sessions run again (P-272 (4)):** none.\n" +
		"**One more run of the old code,** not part of the proof: `control-B-plain.log`, 19 PASS, 1 FAIL.\n"
	const control = "| `E:\\logs\\proof-1.log` | `AA` |\n| `E:\\logs\\control-B-plain.log` | `BB` |\n"
	for _, c := range []struct {
		name, proof, logs string
		pass              bool
	}{
		{"the control alone", good, control, true},
		{"a trial left out", good + "Earlier trial, not part of the proof: `smoke\\iter2-plain.log`, 5 PASS.\n", control + "| `iter2-plain.log` | `CC` |\n", true},
		{"a trial without a word", good + "Also `smoke\\iter2-plain.log`: 5 PASS.\n", control, false},
		{"a trial without its file", good + "An earlier trial passed 5 of 5.\n", control, false},
		{"a trial only in the list of logs", good, control + "| `iter2-plain.log` | `CC` |\n", false},
		{"one trial left out and one not", good + "Not counted, not part of the proof: `new-side.log`.\n", control + "| `new-side.log` | `CC` |\n| `new-term.log` | `DD` |\n", false},
		{"a trial as a session", good + "<details><summary>iter2-plain.log, session 1, not part of the proof: counts</summary>\n", control, false},
		{"no control", strings.Replace(good, "not part of the proof", "for the record", 1), control, false},
	} {
		b := hscBlock{parts: map[string]string{hscProof: "\n" + c.proof, "Logs": c.logs}}
		if err := b.others(); (err == nil) != c.pass {
			t.Errorf("%s: %v, want a pass: %t", c.name, err, c.pass)
		}
	}
}

// hscWebSource is a file of the web testkit as this checkout has it.
func hscWebSource(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "internal", "testkit", "web", file))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

func TestHscPressThatSkipsACheckIsRefused(t *testing.T) {
	src := hscWebSource(t, hscTerm)
	judge := func(src string) error {
		return errors.Join(hscChecks(src, "+\t\tb.click();\n"), hscTrue(src))
	}
	if err := judge(src); err != nil {
		t.Fatalf("the repaired source: %v", err)
	}
	for _, c := range [][3]string{
		{"no height", "!(box.height > 0) || ", ""},
		{"no cover check", "!b.contains(document.elementFromPoint(", "!document.contains(document.elementFromPoint("},
		{"no mark", "window.lanePressed = ` + q + `;", ""},
		{"two presses", "b.click();", "b.click(); b.click();"},
		{"no look at the mark", "window.lanePressed === ` + q + ` || ", ""},
		{"true without a press", "if (!(` + ready + `)) return false;", "if (!(` + ready + `)) return true;"},
	} {
		before, press, _ := strings.Cut(src, "func lanePress(")
		bad := before + "func lanePress(" + strings.Replace(press, c[1], c[2], 1)
		if bad == src {
			t.Errorf("%s: the source has no %q to change", c[0], c[1])
		} else if judge(bad) == nil {
			t.Errorf("%s: accepted", c[0])
		}
	}
}

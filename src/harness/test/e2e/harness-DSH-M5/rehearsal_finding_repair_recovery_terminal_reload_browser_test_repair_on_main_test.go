//go:build e2e

package e2e

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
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

// Stage 23.2 (P-274, P-276, P-280): the e2e suite of the repair of
// TestLaneTerminalSurvivesReload. Scenarios 1 and 2 run the test in a clean worktree of the PR
// head while an overlay redraws the side panel once. The others hold git and the PR's block to
// the plan. The command runner, the gh reads and the step trace are Stage 22.1's (mcr), the
// checkout Stage 22.4's (pts), the source reader tcr's, the shared readings those of Stages
// 22.19 (lor) and 22.20 (hsc).

const (
	ltrName    = "rehearsal_finding_repair_recovery_terminal_reload_browser_test_repair_on_main"
	ltrBranch  = "ws/harness-DSH-M5/phase-rehearsal-finding-repair-recovery-stage-terminal-reload-browser-test-repair-on-main"
	ltrDir     = "src/harness/test/e2e/harness-DSH-M5/"
	ltrHeading = "### Terminal test repair (P-274)"
	ltrFile    = lorWeb + hscTerm

	// The PR is merged, so its head is fixed. The live read holds it to what gh reports.
	ltrPR   = 1058
	ltrHead = "cd543bd4282f086f811871ec458df6c6567349b7"

	ltrCmd = "GOWORK=off DSH_TEST_RECONNECT_SCALE=0.05 go -C src/harness test -tags scenario -count=%d -overlay <file> -timeout 20m -v -run '^" + hscReload + "$' ./internal/testkit/web"
)

var ltr *mcrSuite

// ltrProbe is the probe that the PR's block quotes; scenario 4 compares the two.
//
//go:embed testdata/ltr/probe.txt
var ltrProbe string

// ltrSite is one of the seven places of P-274 (5)'s table. The first line of atB begins the
// operation; end is the last line at B of the wait or the check directly behind it.
type ltrSite struct {
	name, op     string
	atB, atC     []int
	end          int
	textB, textC []string // what those lines hold

	// The probe goes in front of or behind the start of a line at C. A site with a mark has its
	// action and its wait in one waitFor, so the overlay first waits until the action is done.
	before, after, mark string
}

var ltrSites = []ltrSite{
	{name: "S1", op: "fit in its pane", atB: []int{108}, atC: []int{145}, end: 109,
		textB: []string{"if fit, err := scenario.Eval"}, textC: []string{`"the terminal fitted to its pane"`},
		before: `r.waitFor(t, "the terminal fitted to its pane", `},
	{name: "S2", op: "queries written", atB: []int{113}, atC: []int{151}, end: 116,
		textB: []string{`term.write('\x1b[6n`}, textC: []string{`"the queries written"`},
		before: `r.waitFor(t, "the queries written", `},
	{name: "S3", op: "`echo lanemark` typed", atB: []int{122}, atC: []int{170}, end: 126,
		textB: []string{`echo lanemark\r`}, textC: []string{`"the command typed into the terminal"`},
		before: `r.waitFor(t, "the command typed into the terminal", `},
	{name: "S4", op: "second socket's claim, wait for the viewer", atB: []int{137, 140}, atC: []int{192, 208}, end: 140,
		textB: []string{"new WebSocket(u)", `"the island a viewer"`}, textC: []string{"claimed := ", `"the island a viewer"`},
		before: `r.waitFor(t, "the island a viewer", `, mark: `window.laneOtherCtl?.owner === true`},
	{name: "S5", op: "97x23 sent, wait for that size", atB: []int{141, 144}, atC: []int{209}, end: 144,
		textB: []string{"[1, 0, 97, 0, 23]", `"the viewer at the host's 97x23"`}, textC: []string{`"the viewer at the host's 97x23"`},
		before: `r.waitFor(t, "the viewer at the host's 97x23", `, mark: `!!window.laneOther?.laneSized`},
	{name: "S6", op: "pane narrowed, wait for the redrawn program", atB: []int{187, 190}, atC: []int{292}, end: 190,
		textB: []string{"el.style.width = '420px'", `"the program redrawn at the owner's new size"`}, textC: []string{`"the program redrawn at the owner's new size"`},
		before: `r.waitFor(t, "the program redrawn at the owner's new size", `, mark: `!!document.querySelector('#aside dsh-terminal')?.laneNarrowed`},
	{name: "S7", op: "close pressed, poll for the closed tab", atB: []int{200, 208}, atC: []int{313, 320}, end: 215,
		textB: []string{"r.b.Click(`#aside .side-tab", "scenario.Poll(closing"}, textC: []string{`"the tab's close pressed"`, "scenario.Poll(closing"},
		after: `r.waitFor(t, "the tab's close pressed", laneCloseTab)`},
}

// ---- the overlay ----

// ltrLay puts the probe into the text of the test at C. Every insertion stays on its line, so
// the failures of a probed run name the lines of the checkout.
func ltrLay(src string) (string, error) {
	put := func(at, text string, behind bool) error {
		if n := strings.Count(src, at); n != 1 {
			return fmt.Errorf("%q is %d times in the test, want once", at, n)
		}
		if behind {
			src = strings.Replace(src, at, at+text, 1)
		} else {
			src = strings.Replace(src, at, text+at, 1)
		}
		return nil
	}
	const output = "r.waitFor(t, \"the command's output\", laneTermCount+` >= 2`)"
	err := errors.Join(
		put("\t\"context\"\n", "", false),
		put(output, `laneProbe(t, r, "SENT"); `, false),
		put(output, `; laneProbeCount(t, r)`, true),
	)
	if err != nil {
		return "", err
	}
	src = strings.Replace(src, "\t\"context\"\n", "\t\"context\"; \"os\"\n", 1)
	for _, s := range ltrSites {
		probe := fmt.Sprintf(`laneProbe(t, r, %q)`, s.name)
		if s.after != "" {
			if err := put(s.after, "; "+probe, true); err != nil {
				return "", err
			}
			continue
		}
		if s.mark != "" {
			_, expr, ok := strings.Cut(src, s.before)
			const end = "})()`"
			i := strings.Index(expr, end+")\n")
			if !ok || i < 0 {
				return "", fmt.Errorf("%s: no expression behind %q", s.name, s.before)
			}
			expr = strings.ReplaceAll(expr[:i+len(end)], "\n", " ")
			probe = fmt.Sprintf("if os.Getenv(\"PROBE\") == %q { r.waitFor(t, \"the probe's %s action\", `(`+%s+`, %s)`) }; %s", s.name, s.name, expr, s.mark, probe)
		}
		if err := put(s.before, probe+"; ", false); err != nil {
			return "", err
		}
	}
	return src + "\n" + ltrProbe, nil
}

// ---- a run and a session ----

type ltrRun struct {
	hscRun
	sent []string // what the lines "SENT outputs=<n>" count
}

func ltrRuns(out string) (runs []ltrRun) {
	for _, h := range hscRuns(out) {
		r := ltrRun{hscRun: h}
		r.said = nil
		for _, l := range h.said {
			if n, ok := strings.CutPrefix(l.text, "SENT outputs="); ok {
				r.sent = append(r.sent, n)
			} else {
				r.said = append(r.said, l)
			}
		}
		runs = append(runs, r)
	}
	return runs
}

// probed: the run has the site's one line, with one redraw and no error.
func (r ltrRun) probed(site string) error {
	if want := "PROBE site=" + site + " redraws=1 error="; !slices.Equal(r.probes, []string{want}) {
		return fmt.Errorf("the PROBE lines are %q, want the one line %q", r.probes, want)
	}
	return nil
}

// lostAt: the run failed at one of the sites, whose lines are those at B.
func (r ltrRun) lostAt(sites ...ltrSite) bool {
	return r.result == "FAIL" && slices.ContainsFunc(r.failures(hscTerm), func(l lorLine) bool {
		return slices.ContainsFunc(sites, func(s ltrSite) bool { return l.line >= s.atB[0] && l.line <= s.end })
	})
}

// ltrBuffers is the test's own look at the tripwires when each error is the browser's
// net::ERR_NO_BUFFER_SPACE.
var ltrBuffers = regexp.MustCompile(`^tripwires \{ConsoleErrors:\[(?:error \(network\): Failed to load resource: net::ERR_NO_BUFFER_SPACE at \S+ ?)+\] UnusedRecordings:\[\] Resets:\[\]\}$`)

// ltrTripwires is the line of the tripwire check at C, which is behind S7.
const ltrTripwires = 353

// noSpace is P-274 (5) "Limits": the failed run says nothing about the repair.
func (r ltrRun) noSpace() bool {
	own := r.failures(hscTerm)
	return r.result == "FAIL" && len(own) == 1 && own[0].line == ltrTripwires && ltrBuffers.MatchString(own[0].text) && len(r.foreign(hscTerm)) == 0
}

// ltrFault: the session failed, and each failed run says nothing about the repair.
func ltrFault(runs []ltrRun) bool {
	failed := false
	for _, r := range runs {
		if r.result == "PASS" {
			continue
		}
		if failed = true; !r.noSpace() {
			return false
		}
	}
	return failed
}

func ltrPassed(runs []ltrRun, code, want int) error {
	pass := 0
	for _, r := range runs {
		if r.test == hscReload && r.result == "PASS" {
			pass++
		}
	}
	if code != 0 || pass != want || len(runs) != want {
		return fmt.Errorf("exit code %d, %d runs, %d passed, want 0 and %d passes", code, len(runs), pass, want)
	}
	return nil
}

func ltrProbed(runs []ltrRun, site string) error {
	var errs []error
	for i, r := range runs {
		if err := r.probed(site); err != nil {
			errs = append(errs, fmt.Errorf("%s, run %d: %w", site, i+1, err))
		}
	}
	return errors.Join(errs...)
}

// ltrOutputs: in every run the command's output shows n times once the fence is on the screen.
func ltrOutputs(runs []ltrRun, n string) error {
	for i, r := range runs {
		if !slices.Equal(r.sent, []string{n}) {
			return fmt.Errorf("run %d counts the outputs %q, want one count of %s", i+1, r.sent, n)
		}
	}
	return nil
}

// ---- the change ----

// ltrBounded are the waits that the repair adds under the test's existing limits: laneWait, and
// the 50 ms in which M already let a late reply of the island arrive.
var ltrBounded = []string{
	"context.WithTimeout(t.Context(), laneWait)",
	`t.Fatalf("waited %v for the island disconnected: %s (%v)", laneWait, seen, last)`,
	`t.Fatalf("waited %v for the terminal roster (%v)", laneWait, last)`,
	"setTimeout(() => { d.dispose(); el.laneAnswered = true; }, 50)",
}

func ltrAdds(base, diff string) error {
	if !regexp.MustCompile(`setTimeout\(\(\) => \{ d\.dispose\(\); .*\}, 50\)`).MatchString(base) {
		return errors.New("M has no wait of 50 ms for a late reply")
	}
	for _, l := range strings.Split(diff, "\n") {
		if !strings.HasPrefix(l, "+") || strings.HasPrefix(l, "+++ ") {
			continue
		}
		rest := l
		for _, known := range ltrBounded {
			rest = strings.Replace(rest, known, "", 1)
		}
		if lorLimit.MatchString(rest) || regexp.MustCompile(`\b(?:Date|performance)\.now\b`).MatchString(rest) {
			return fmt.Errorf("the repair adds a skip, a sleep or a time limit: %s", l)
		}
	}
	return nil
}

const ltrLaneWait = "\nconst laneWait = 60 * time.Second\n"

// ltrMoved names each wait and assertion of M that X has in another form, by a part of its
// text, with the wait or assertion of X that checks the same and what it holds.
var ltrMoved = []struct {
	old, now string
	has      []string
}{
	{"the terminal does not fit its pane", `"the terminal fitted to its pane"`,
		[]string{"el?.fit.proposeDimensions()", "return !!p && p.cols === el.term.cols && p.rows === el.term.rows;"}},
	{`term.write('\x1b[6n`, `"the queries written"`,
		[]string{`el.term.write('\x1b[6n\x1b[5n\x1b[c\x1b[>c\x1b[?25$p\x1b[>q\x1b[14t\x1b]11;?\x07\x1bP$qm\x1b\\', `, "el.term.onData((s) => got.push(s))", "got = window.laneReplies ||= [];"}},
	{"`window.laneReplies !== undefined`", `"the queries written"`, []string{"return !!el.laneAnswered;"}},
	{"the island answered terminal queries", "the island answered terminal queries",
		[]string{"JSON.stringify(window.laneReplies)", `err != nil || got != "[]"`, "> t.Errorf("}},
	{"type into the terminal: ", `"the command typed into the terminal"`, []string{`el.term.input('echo lanemark\r', true);`}},
	{"new WebSocket(u)", `"the island a viewer"`, []string{"const el = `+claimed+`;"}},
	{`"the island a viewer"`, `"the island a viewer"`, []string{"return `+viewer+`;"}},
	{"laneOther.send(", `"the viewer at the host's 97x23"`, []string{"if (!(`+viewer+`)) return false;", "window.laneOther.send(new Uint8Array([1, 0, 97, 0, 23]));"}},
	{`"the viewer at the host's 97x23"`, `"the viewer at the host's 97x23"`, []string{"return el.term.cols === 97 && el.term.rows === 23;"}},
	{"take control: ", `"take control pressed"`, []string{"if (!el) return false;", "el.control.click();"}},
	{"no terminal socket open at the proxy", "no terminal socket open at the proxy", []string{"if dropped == 0 > t.Fatal("}},
	{`"the island disconnected"`, "waited %v for the island disconnected", []string{"r.proxy.HoldSockets() dropped = r.proxy.CutSockets()", "scenario.Eval[string](r.b, typed)", `seen != "not disconnected"`, "> t.Fatalf("}},
	{"echo lanegone", "type while disconnected: ", []string{`if seen != "typed" > t.Fatalf(`}},
	{"type after the reconnect: ", `"the command typed after the reconnect"`, []string{"laneType(\"laneBack\", `'echo laneback\\r'`)"}},
	{"start the full-screen program: ", `"the full-screen program started"`, []string{`laneType("laneFull", `, "laneFullScreen()"}},
	{"if err != nil > t.Fatal(err)", `"the program redrawn at the owner's new size"`, []string{"window.laneCols ??= `+island+`.term.cols;"}},
	{"el.style.width = '420px'", `"the program redrawn at the owner's new size"`, []string{"pane.style.width = '420px';", "pane.style.height = '300px';", "pane.style.flex = 'none';"}},
	{`"the program redrawn at the owner's new size"`, `"the program redrawn at the owner's new size"`, []string{"if (!`+drawn+`) return false;", "return `+island+`.term.cols !== window.laneCols;"}},
	{"interrupt the program: ", `"the program's interrupt typed"`, []string{"laneType(\"laneInterrupt\", `'\\x03'`)"}},
	{"close the tab: ", `"the tab's close pressed"`, []string{"laneCloseTab)"}},
	{"closing the tab left it in the panel", "closing the tab left it in the panel", []string{"if ok, _ := scenario.Eval[bool](r.b, gone); ok { return true }", "> t.Fatal("}},
	{"window.laneTerms = undefined", "waited %v for the terminal roster", []string{"fetch('/api/terminals/`+laneSession+`'", "window.laneTerms = 'failed: ' + e;"}},
	{`"the terminal roster"`, "waited %v for the terminal roster", []string{`return last == nil && n != "" })`, "> t.Fatalf("}},
	{"if err != nil > t.Fatal(err)", "waited %v for the terminal roster", []string{"n, last = scenario.Eval[string](r.b, "}},
}

// ltrNamed are the expressions and statements at X that those waits refer to by name.
var ltrNamed = []string{
	"viewer := `window.laneOtherCtl?.owner === true && el?.dataset.owner === 'false' && el.term.options.disableStdin === true && !el.control.hidden`",
	"u.searchParams.set('ctl', '1'); const ws = window.laneOther = new WebSocket(u);",
	"if (el.dataset.state !== 'disconnected') return 'not disconnected'; try { el.term.input('echo lanegone\\r', true); } catch (e) { return 'failed: ' + e; } return 'typed';",
	"drawn := `(() => { const el = ` + island + `; return !!el && el.term.buffer.active.type === 'alternate' && ((` + laneTermFrame + `)?.querySelector('.xterm-rows')?.textContent || '').includes('lanefull=' + el.term.cols + 'x' + el.term.rows); })()`",
	"gone := `!document.querySelector('#aside .side-tab') && !document.querySelector('#aside dsh-terminal')`",
}

var ltrChecks = regexp.MustCompile(`^r\.waitFor$|^t\.(?:Error|Fatal)f?$`)

// ltrTop splits the file in front of the test.
func ltrTop(src string) (string, error) {
	top, _, ok := strings.Cut(src, "\nfunc "+hscReload+"(")
	if !ok {
		return "", fmt.Errorf("the file has no %s", hscReload)
	}
	return top, nil
}

// ltrKept: every wait and assertion of M is in X word for word, or is one of ltrMoved and X
// checks the same in its new place. The helpers in front of the test lose no line.
func ltrKept(base, head string) error {
	before, err1 := ltrTop(base)
	now, err2 := ltrTop(head)
	lost, err3 := lorGone(base, head, ltrChecks)
	calls, err4 := lorCalls(head, ltrChecks)
	body, err5 := hscFunc(head, hscReload)
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		return err
	}
	// In order: two helpers share lines, and one of them must not stand in for the other.
	rest := strings.Split(now, "\n")
	for _, l := range strings.Split(before, "\n") {
		i := slices.Index(rest, l)
		if i < 0 {
			return fmt.Errorf("the helpers of X lack the line of M, or have it elsewhere: %s", l)
		}
		rest = rest[i+1:]
	}
	var errs []error
	for _, m := range ltrMoved {
		i := slices.IndexFunc(lost, func(c string) bool { return strings.Contains(c, m.old) })
		if i < 0 {
			errs = append(errs, fmt.Errorf("M has no changed check with %q", m.old))
			continue
		}
		lost = slices.Delete(lost, i, i+1)
		var at []string
		for _, c := range calls {
			if strings.HasPrefix(c, hscReload+": ") && strings.Contains(c, m.now) {
				at = append(at, c)
			}
		}
		if len(at) != 1 {
			errs = append(errs, fmt.Errorf("X has %d checks with %q, want one", len(at), m.now))
			continue
		}
		for _, part := range m.has {
			if !strings.Contains(at[0], part) {
				errs = append(errs, fmt.Errorf("the check %q of X does not hold %q:\n%s", m.now, part, at[0]))
			}
		}
	}
	return errors.Join(append(errs, sabSame("the checks of M that X no longer has", lost), ptsHas(body, ltrNamed...))...)
}

// ltrOnce is P-274 (4): the one expression that types the command.
func ltrOnce(src string) error {
	if n := strings.Count(src, "echo lanemark"); n != 1 {
		return fmt.Errorf("%q is %d times in the file, want once", "echo lanemark", n)
	}
	calls, err := lorCalls(src, eptWaits)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(calls, func(c string) bool { return strings.Contains(c, "echo lanemark") })
	if i < 0 {
		return errors.New("no wait types the command")
	}
	expr := calls[i]
	if m := regexp.MustCompile(`textContent|innerText|xterm-rows|buffer|translateToString|laneTermCount|laneScreenCount`).FindString(expr); m != "" {
		return fmt.Errorf("the expression reads the screen, by %s:\n%s", m, expr)
	}
	if n := strings.Count(expr, ".input("); n != 1 {
		return fmt.Errorf("the expression has %d input calls, want one:\n%s", n, expr)
	}
	return eptOrder(expr,
		"if (window.laneTyped) return true;",
		`if (!el?.matches('[data-state="connected"][data-owner="true"]') || el.term.options.disableStdin || el.ws?.readyState !== WebSocket.OPEN) return false;`,
		"window.laneTyped = true;",
		`el.term.input('echo lanemark\r', true);`,
		"return true; })()`)",
	)
}

// ltrMark: the file names the mark at its look and at its one set, both in that expression.
func ltrMark(src string) error {
	if n := strings.Count(src, "laneTyped"); n != 2 {
		return fmt.Errorf("the file names laneTyped %d times, want twice", n)
	}
	return ltrOnce(src)
}

// ---- the block ----

type ltrBlock struct {
	b, c     string
	parts    map[string]string // the text of each part, without its fences
	fences   []lorFence        // each with the line in front of it
	sessions []ltrSession
}

const (
	ltrCommits = "Commits"
	ltrTable   = "Sites"
	ltrAgain   = "Session run again"
	ltrLocal   = "Local proof"
	ltrHosted  = "Hosted proof"
	ltrProbes  = "The probe"
	ltrQuoted  = "Sessions"
)

var (
	ltrBLine = regexp.MustCompile("(?m)^- B, `git merge-base <C> origin/main`, the baseline: `([0-9a-f]{40})`$")
	ltrCLine = regexp.MustCompile("(?m)^- C, the last commit of the branch that changes `src/harness`: `([0-9a-f]{40})`$")
	ltrLevel = regexp.MustCompile(`^#{1,3} `)
)

// ltrParse reads the one block, which ends at the next heading of its own level or a higher one.
func ltrParse(desc string) (ltrBlock, error) {
	b := ltrBlock{parts: map[string]string{}}
	part, last, in, fence, found := "", "", false, false, 0
	for _, l := range strings.Split(desc, "\n") {
		switch {
		case strings.HasPrefix(l, "```"):
			if fence = !fence; fence && in {
				b.fences = append(b.fences, lorFence{part, last, ""})
			}
		case fence:
			if in {
				b.fences[len(b.fences)-1].text += l + "\n"
			}
		case ltrLevel.MatchString(l):
			if in = l == ltrHeading; in {
				found++
			}
		case !in:
		case strings.HasPrefix(l, "#### "):
			part, last = strings.TrimPrefix(l, "#### "), ""
		default:
			b.parts[part] += l + "\n"
			if strings.TrimSpace(l) != "" {
				last = l
			}
		}
	}
	bs, cs := ltrBLine.FindAllStringSubmatch(b.parts[ltrCommits], -1), ltrCLine.FindAllStringSubmatch(b.parts[ltrCommits], -1)
	if found != 1 || fence || len(bs) != 1 || len(cs) != 1 {
		return b, fmt.Errorf("the PR description has %d %q blocks (open fence: %t) that name B %d times and C %d times, want one of each", found, ltrHeading, fence, len(bs), len(cs))
	}
	b.b, b.c = bs[0][1], cs[0][1]
	for _, f := range b.fences {
		if f.part != ltrQuoted {
			continue
		}
		s, err := b.session(f)
		if err != nil {
			return b, fmt.Errorf("%s: %w", f.intro, err)
		}
		b.sessions = append(b.sessions, s)
	}
	return b, b.statuses()
}

// ltrSession is a quoted session: probe is "" for a plain one.
type ltrSession struct {
	log, commit, probe string
	n, code            int
	control, stopped   bool
	from, to           time.Time
	status             string // what the table of sessions says of it
	text               string // its quoted runs
	runs               []ltrRun
}

func (s ltrSession) id() string { return fmt.Sprintf("%s, %d", s.log, s.n) }

func (s ltrSession) counts() bool { return s.status == "**counts**" }

var (
	ltrIntro = regexp.MustCompile(`^<details><summary>(proof-\d)\.log, session (\d+): ([BC]), (?:plain|one redraw, (S[1-7])|PROBE=(SENT)(, control \(expected 2\))?)(, baseline \(expected to fail\))?</summary>$`)
	ltrRan   = regexp.MustCompile(`^started (\S+), (?:exit (\d+) at (\S+)|stopped before an exit); (\d+) PASS, (\d+) FAIL$`)
	ltrLine  = regexp.MustCompile(`^run (\d+): (.*)$`)
)

func (b ltrBlock) session(f lorFence) (s ltrSession, err error) {
	m := ltrIntro.FindStringSubmatch(f.intro)
	lines := strings.SplitN(f.text, "\n", 4)
	if m == nil || len(lines) != 4 {
		return s, errors.New("the lines name no session")
	}
	s = ltrSession{log: m[1], commit: m[3], probe: m[4] + m[5], control: m[6] != "", text: lines[3]}
	s.n, _ = strconv.Atoi(m[2])
	sha, count, overlay := b.c, 20, ""
	if s.commit == "B" {
		sha, count = b.b, 40
	}
	if s.probe != "" {
		count, overlay = 5, `-overlay \S+\\ov\\`+s.commit+`\.json `
	}
	if s.control {
		count = 1
	}
	cmd := regexp.MustCompile(fmt.Sprintf(`^go -C \S+\\wt-%s\\src\\harness test -tags scenario -count=%d %s-timeout 60m -v -run \^%s\$ \./internal/testkit/web$`, s.commit, count, overlay, hscReload))
	at := ltrRan.FindStringSubmatch(lines[2])
	if lines[0] != "host XD003, commit "+sha || !cmd.MatchString(lines[1]) || at == nil || (s.commit == "B") != (m[7] != "") {
		return s, fmt.Errorf("it is no session of %d runs at %s %s:\n%s", count, s.commit, sha, strings.Join(lines[:3], "\n"))
	}
	if s.from, err = time.Parse(time.RFC3339, at[1]); err != nil {
		return s, err
	}
	if s.stopped = at[3] == ""; s.stopped {
		if at[4] != "0" || at[5] != "0" || strings.TrimSpace(s.text) != "" {
			return s, errors.New("it was stopped and has results")
		}
		return s, nil
	}
	if s.to, err = time.Parse(time.RFC3339, at[3]); err != nil || !s.from.Before(s.to) {
		return s, fmt.Errorf("it ran from %s to %s: %v", at[1], at[3], err)
	}
	s.code, _ = strconv.Atoi(at[2])

	// The block leaves out the result line of a run that passed.
	out := make([]string, count)
	for _, l := range strings.Split(strings.TrimSpace(s.text), "\n") {
		if l == "" {
			continue
		}
		r := ltrLine.FindStringSubmatch(l)
		if r == nil {
			return s, fmt.Errorf("the line %q is of no run", l)
		}
		k, _ := strconv.Atoi(r[1])
		if k < 1 || k > count {
			return s, fmt.Errorf("the line %q is of none of the %d runs", l, count)
		}
		out[k-1] += r[2] + "\n"
	}
	for k, text := range out {
		if !strings.Contains(text, "--- ") {
			text += "--- PASS: " + hscReload + " (\n"
		}
		runs := ltrRuns(text)
		if len(runs) != 1 || runs[0].test != hscReload || runs[0].result == "PASS" && len(runs[0].said) > 0 {
			return s, fmt.Errorf("run %d has not one result that goes with its lines:\n%s", k+1, text)
		}
		s.runs = append(s.runs, runs[0])
	}
	if pass, fail := s.results(); at[4] != strconv.Itoa(pass) || at[5] != strconv.Itoa(fail) || s.code != min(fail, 1) {
		return s, fmt.Errorf("it quotes %d passed and %d failed runs, which do not go with %q", pass, fail, lines[2])
	}
	return s, nil
}

func (s ltrSession) results() (pass, fail int) {
	for _, r := range s.runs {
		if r.result == "PASS" {
			pass++
		} else {
			fail++
		}
	}
	return pass, fail
}

// valid counts the runs with the probe's valid line.
func (s ltrSession) valid() (n int) {
	for _, r := range s.runs {
		if r.probed(s.probe) == nil {
			n++
		}
	}
	return n
}

// row is the line of the table of sessions that the quoted session gives.
func (s ltrSession) row() string {
	kind, exit, valid := "plain", strconv.Itoa(s.code), ""
	switch {
	case s.probe == "SENT":
		kind = "`PROBE=SENT`"
	case s.probe != "":
		kind = "one redraw, " + s.probe
	}
	if s.control {
		kind += ", *control (expected 2)*"
	}
	if s.commit == "B" {
		kind += ", *baseline (expected to fail)*"
	}
	if s.stopped {
		exit = "none"
	}
	if s.probe != "" {
		valid = strconv.Itoa(s.valid())
	}
	pass, fail := s.results()
	return fmt.Sprintf("| %s | %s | %s | %s | %d | %d | %s | %s |", s.id(), s.commit, kind, exit, pass, fail, valid, s.status)
}

var (
	ltrSessionRow = regexp.MustCompile(`(?m)^\| proof-\d, \d+ \|.*\| ([^|]+) \|$`)
	ltrSiteRow    = regexp.MustCompile(`(?m)^\| S\d \|.*$`)
)

// statuses gives each session, in the block's order, what its row of the table says of it.
func (b ltrBlock) statuses() error {
	rows := ltrSessionRow.FindAllStringSubmatch(b.parts[ltrLocal], -1)
	if len(rows) != len(b.sessions) {
		return fmt.Errorf("the table has %d sessions, the block quotes %d", len(rows), len(b.sessions))
	}
	for i := range b.sessions {
		b.sessions[i].status = rows[i][1]
	}
	return nil
}

// counted are the sessions of one kind that count.
func (b ltrBlock) counted(commit, probe string, control bool) (all []ltrSession) {
	for _, s := range b.sessions {
		if s.commit == commit && s.probe == probe && s.control == control && s.counts() {
			all = append(all, s)
		}
	}
	return all
}

// tabled holds the table of sessions to the runs, and each probed run to its one valid line.
func (b ltrBlock) tabled() error {
	var want []string
	var errs []error
	made := map[string]int{}
	for _, s := range b.sessions {
		want = append(want, s.row())
		if s.probe == "" {
			continue
		}
		made[s.commit+" "+s.probe+strconv.FormatBool(s.control)]++
		if err := ltrProbed(s.runs, s.probe); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.id(), err))
		}
	}
	for what, n := range made {
		if n > 3 {
			errs = append(errs, fmt.Errorf("%d sessions of %s, want at most 3", n, what))
		}
	}
	return errors.Join(append(errs, sabSame("the rows of the table of sessions", regexp.MustCompile(`(?m)^\| proof-.*$`).FindAllString(b.parts[ltrLocal], -1), want...))...)
}

func (b ltrBlock) plainAtC() error {
	all := b.counted("C", "", false)
	if len(all) != 3 {
		return fmt.Errorf("%d plain sessions at C count, want 3", len(all))
	}
	var errs []error
	for _, s := range all {
		if err := ltrPassed(s.runs, s.code, 20); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.id(), err))
		}
	}
	return errors.Join(errs...)
}

func (b ltrBlock) redrawnAtC() error {
	var errs []error
	one := func(probe string, control bool, runs int) []ltrRun {
		all := b.counted("C", probe, control)
		if len(all) != 1 {
			errs = append(errs, fmt.Errorf("%d sessions at C with PROBE=%s (control: %t) count, want one", len(all), probe, control))
			return nil
		}
		if err := errors.Join(ltrPassed(all[0].runs, all[0].code, runs), ltrProbed(all[0].runs, probe)); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", all[0].id(), err))
		}
		return all[0].runs
	}
	for _, s := range ltrSites {
		one(s.name, false, 5)
	}
	errs = append(errs, ltrOutputs(one("SENT", false, 5), "1"), ltrOutputs(one("SENT", true, 1), "2"))
	return errors.Join(errs...)
}

func (b ltrBlock) plainAtB() error {
	all := b.counted("B", "", false)
	if len(all) != 1 {
		return fmt.Errorf("%d plain sessions at B count, want one with a failure at a site", len(all))
	}
	n := 0
	for _, r := range all[0].runs {
		if r.lostAt(ltrSites...) {
			n++
		}
	}
	fmt.Printf("    | %d of %d plain runs at B failed at a site\n", n, len(all[0].runs))
	if len(all[0].runs) != 40 || n == 0 {
		return fmt.Errorf("the plain session at B has %d runs and %d failures at a site, want 40 and at least one", len(all[0].runs), n)
	}
	return nil
}

// atB is the result of P-274 (5) for one site: its valid runs, those that failed at it, and
// what they show.
func (b ltrBlock) atB(site ltrSite) (valid, lost int, result string, err error) {
	all := b.counted("B", site.name, false)
	for _, s := range all {
		for _, r := range s.runs {
			if r.probed(site.name) != nil {
				continue
			}
			if valid++; r.lostAt(site) {
				lost++
			}
		}
	}
	switch {
	case lost > 0:
		return valid, lost, "`shown`", nil
	case valid >= 5:
		return valid, lost, "`not shown`", nil
	case len(all) == 3:
		return valid, lost, "`undecided`", nil
	}
	return valid, lost, "", fmt.Errorf("%s: %d valid runs in %d sessions at B, and one more session is due", site.name, valid, len(all))
}

// based holds the table of sites to the quoted runs, and its lines to the test at B and C.
func (b ltrBlock) based(srcB, srcC string) error {
	list := func(lines []int) string { return strings.Trim(strings.ReplaceAll(fmt.Sprint(lines), " ", ", "), "[]") }
	var want []string
	var errs []error
	for _, s := range ltrSites {
		errs = append(errs, ltrLines(srcB, s.atB, s.textB), ltrLines(srcC, s.atC, s.textC))
		valid, lost, result, err := b.atB(s)
		pass := 0
		for _, c := range b.counted("C", s.name, false) {
			pass, _ = c.results()
		}
		errs = append(errs, err)
		want = append(want, fmt.Sprintf("| %s | %s | %s | %s | %d | %d | %s | %d of 5 pass |", s.name, s.op, list(s.atB), list(s.atC), valid, lost, result, pass))
	}
	return errors.Join(append(errs, sabSame("the rows of the table of sites", ltrSiteRow.FindAllString(b.parts[ltrTable], -1), want...))...)
}

func ltrLines(src string, at []int, texts []string) error {
	lines := strings.Split(src, "\n")
	for i, n := range at {
		if n > len(lines) || !strings.Contains(lines[n-1], texts[i]) {
			return fmt.Errorf("line %d of the test does not hold %q", n, texts[i])
		}
	}
	return nil
}

// replaced is P-274 (5) "Limits" for the sessions that do not count.
func (b ltrBlock) replaced() error {
	again := b.parts[ltrAgain]
	due := map[string]int{} // the repeats of each kind of session at C
	for i, s := range b.sessions {
		if s.counts() {
			continue
		}
		if s.stopped {
			if want := fmt.Sprintf("session %d of `%s.log` had begun; its first run was stopped with no result", s.n, s.log); s.status != "stopped, no result" || !strings.Contains(again, want) {
				return fmt.Errorf("%s was stopped and the block does not name it", s.id())
			}
			continue
		}
		kind := s.probe + strconv.FormatBool(s.control)
		due[kind]++
		next := slices.IndexFunc(b.sessions, func(n ltrSession) bool { return s.status == "replaced by "+n.id() })
		if s.commit != "C" || !ltrFault(s.runs) || next <= i || due[kind] > 2 {
			return fmt.Errorf("%s does not count (%s): want a session at C whose only failures are %s, run again later and at most twice", s.id(), s.status, hscNoSpace)
		}
		if n := b.sessions[next]; n.commit != s.commit || n.probe != s.probe || n.control != s.control || n.stopped || len(n.runs) != len(s.runs) || !n.from.After(s.to) {
			return fmt.Errorf("%s is no whole repeat of %s", n.id(), s.id())
		}
		if want := fmt.Sprintf("`%s.log`, session %d (C, plain) is **replaced**.", s.log, s.n); s.probe != "" || !strings.Contains(again, want) {
			return fmt.Errorf("the block does not mark %s as replaced", s.id())
		}
		quoted := regexp.MustCompile(`(?m)^run \d+: `).ReplaceAllString(s.text, "")
		if !slices.ContainsFunc(b.fences, func(f lorFence) bool {
			return f.part == ltrAgain && strings.TrimSpace(f.text) == strings.TrimSpace(quoted)
		}) {
			return fmt.Errorf("the block does not quote the failed run of %s", s.id())
		}
	}
	return nil
}

// explained: the block gives the readings and draws no cause from them.
func (b ltrBlock) explained() error {
	text := b.parts[ltrAgain]
	if m := regexp.MustCompile(`(?i)no (?:socket )?buffers? (?:was |were )?left|out of (?:socket )?buffers`).FindString(text); m != "" {
		return fmt.Errorf("the block names a cause: %s", m)
	}
	_, owners, _ := strings.Cut(text, "**Failures at C without an owner**")
	if !strings.Contains(owners, "`"+hscNoSpace+"`, 1 run (`proof-1.log`, session 2)") {
		return fmt.Errorf("the list of failures without an owner does not have %s:\n%s", hscNoSpace, owners)
	}
	return ptsHas(text, "*The cause is not known.*", "798 to 879 of 16,384 dynamic TCP ports", "non-paged pool 5.2 to 5.3 GB", "at least 39 GB of memory available", "commit at most 141 of 255 GB")
}

func (b ltrBlock) sameProbe() error {
	for _, f := range b.fences {
		if f.part == ltrProbes && f.text == ltrProbe {
			return nil
		}
	}
	return errors.New("the block does not quote the probe of scenarios 1 and 2")
}

var ltrRunAt = regexp.MustCompile(`(?m)^Run \[(\d+)\]\(https://github\.com/` + mcrSlug + "/actions/runs/(\\d+)\\) of `harness-browser-lane\\.yml`, head `([0-9a-f]{40})`")

// ---- the steps ----

type ltrWorld struct {
	s         *mcrSuite
	pts       *ptsWorld
	dir, base string // the checkout of the head, and its merge base with origin/main

	overlay  string
	sessions []mcrRun

	changed         []string
	before, now     string // the test's file at the two commits that are compared
	waitB, waitH    string // lane_run.go at them
	diff            string
	block           ltrBlock
	atC, difference string
	ancestor        mcrRun
	later           []string
	hosted          lorHostedRun
	hostedHead      string
}

// fetched has the PR's head in this clone, which the squash merge leaves off main, fetches
// origin/main and takes the merge base from it.
func (w *ltrWorld) fetched() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", ltrHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", ltrPR))
	}
	if err != nil {
		return err
	}
	// With s.head set, Stage 22.1's step only fetches origin/main.
	w.s.head = ltrHead
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	out, err := w.s.git("merge-base", "origin/main", ltrHead)
	w.base = strings.TrimSpace(out)
	fmt.Printf("    | X %s, M %s\n", ltrHead, w.base)
	return err
}

func (w *ltrWorld) checkedOut() (err error) {
	if err := w.fetched(); err != nil {
		return err
	}
	w.dir, err = w.pts.checkout(ltrHead)
	return err
}

// live finds the stage's one PR on GitHub, holds the pinned head to it and reads its block.
func (w *ltrWorld) live() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", ltrBranch, "--state", "all", "--json", "number,headRefOid")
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
	if len(prs) != 1 || prs[0].Number != ltrPR || prs[0].HeadRefOid != ltrHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s", ltrBranch, prs, ltrPR, ltrHead)
	}
	w.s.pr = ltrPR
	if err := w.fetched(); err != nil {
		return err
	}
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	w.block, err = ltrParse(desc)
	fmt.Printf("    | B %s, C %s, %d sessions\n", w.block.b, w.block.c, len(w.block.sessions))
	return err
}

func (w *ltrWorld) lay() error {
	b, err := os.ReadFile(filepath.Join(w.dir, filepath.FromSlash(ltrFile)))
	if err != nil {
		return err
	}
	src, err := ltrLay(string(b))
	if err != nil {
		return err
	}
	// go ignores an overlay entry under a Windows 8.3 name.
	tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
	if err != nil {
		return err
	}
	copied := filepath.Join(tmp, hscTerm+".txt")
	j, err := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(w.dir, filepath.FromSlash(ltrFile)): copied}})
	if err != nil {
		return err
	}
	w.overlay = filepath.Join(tmp, "overlay.json")
	return errors.Join(os.WriteFile(copied, []byte(src), 0o600), os.WriteFile(w.overlay, j, 0o600))
}

// session runs the test count times, and again whole, at most twice, as long as P-274 (5)
// "Limits" says that its failures say nothing.
func (w *ltrWorld) session(count int, env ...string) error {
	for again := 0; ; again++ {
		r, err := w.pts.run(w.dir, fmt.Sprintf(ltrCmd, count), w.overlay, env...)
		if err != nil {
			return err
		}
		runs := ltrRuns(r.out)
		for i, run := range runs {
			fmt.Printf("    | %s, run %d: %s %s SENT outputs=%q\n", env[0], i+1, run.result, strings.Join(run.probes, "; "), run.sent)
		}
		if again == 2 || !ltrFault(runs) {
			w.sessions = append(w.sessions, r)
			return nil
		}
		fmt.Printf("    | REPLACED: its only failures are %s, not at S1 to S7. Repeat %d of at most 2 (P-274 (5) Limits). The session was:\n%s\n", hscNoSpace, again+1, r.out)
	}
}

func (w *ltrWorld) each(sites []string, judge func(runs []ltrRun, code int, site string) error) error {
	if len(w.sessions) < len(sites) {
		return fmt.Errorf("%d sessions ran, want %d", len(w.sessions), len(sites))
	}
	var errs []error
	for i, site := range sites {
		if err := judge(ltrRuns(w.sessions[i].out), w.sessions[i].code, site); err != nil {
			errs = append(errs, fmt.Errorf("PROBE=%s: %w\n%s", site, err, w.sessions[i].out))
		}
	}
	return errors.Join(errs...)
}

func (w *ltrWorld) read(base, head string) (err error) {
	for _, f := range []struct {
		to        *string
		sha, path string
	}{{&w.before, base, ltrFile}, {&w.now, head, ltrFile}, {&w.waitB, base, lorWeb + "lane_run.go"}, {&w.waitH, head, lorWeb + "lane_run.go"}} {
		if *f.to, err = w.s.git("show", f.sha+":"+f.path); err != nil {
			return err
		}
	}
	w.diff, err = w.s.git("diff", "--no-ext-diff", "--no-color", "-U0", base, head, "--", lorWeb)
	return err
}

// settled: C is on the branch at B, and nothing behind it changes what was proved, so P-276 (5)
// asks for no new C.
func (w *ltrWorld) settled() error {
	if err := errors.Join(sabSame("the merge base of C and origin/main", []string{w.atC}, w.block.b), ptsZero(w.ancestor)); err != nil {
		return err
	}
	for _, sha := range w.later {
		out, err := w.s.git("show", "--format=", "--name-only", sha, "--", "src/harness")
		if err != nil {
			return err
		}
		for _, path := range strings.Fields(out) {
			if !strings.HasPrefix(path, ltrDir+ltrName) && !strings.HasPrefix(path, ltrDir+"testdata/ltr/") {
				return fmt.Errorf("%s, after C, changes %s", sha, path)
			}
		}
	}
	out, err := w.s.git("diff", "--name-only", w.block.c, ltrHead, "--", ltrFile)
	return errors.Join(err, sabSame("the files of the proof that differ between C and X", strings.Fields(out)))
}

func (w *ltrWorld) readHosted() error {
	m := ltrRunAt.FindAllStringSubmatch(w.block.parts[ltrHosted], -1)
	if len(m) != 1 || m[0][1] != m[0][2] {
		return fmt.Errorf("the block names the hosted runs %q, want one", m)
	}
	w.hostedHead = m[0][3]
	out, err := w.s.gh("run", "view", m[0][1], "--repo", mcrSlug, "--json", "attempt,conclusion,headSha,status,workflowName,jobs")
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out), &w.hosted); err != nil {
		return fmt.Errorf("gh run view: %w", err)
	}
	return nil
}

// hostedAtC: the run's head is C, or the merge that git makes of C and a commit of main
// without a conflict, on this branch.
func (w *ltrWorld) hostedAtC() error {
	if err := w.hosted.proves(w.hostedHead); err != nil || w.hostedHead == w.block.c {
		return err
	}
	out, err := w.s.git("rev-list", "--parents", "-n", "1", w.hostedHead)
	if err != nil {
		return err
	}
	shas := strings.Fields(out)
	if len(shas) != 3 || shas[1] != w.block.c {
		return fmt.Errorf("the hosted head and its parents are %v, want a merge on top of C %s", shas, w.block.c)
	}
	onMain, err1 := w.s.git("merge-base", shas[2], "origin/main")
	onBranch, err2 := w.s.git("merge-base", w.hostedHead, ltrHead)
	merged, err3 := w.s.git("merge-tree", "--write-tree", shas[1], shas[2]) // exits 1 on a conflict
	tree, err4 := w.s.git("rev-parse", w.hostedHead+"^{tree}")
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return err
	}
	return sabSame("main's commit, the hosted head on the branch and its tree", strings.Fields(onMain+onBranch+tree), shas[2], w.hostedHead, strings.TrimSpace(merged))
}

func InitializeScenario_rehearsal_finding_repair_recovery_terminal_reload_browser_test_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, ltr.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &ltrWorld{s: ltr, pts: &ptsWorld{s: ltr}}
	var sites []string
	for _, s := range ltrSites {
		sites = append(sites, s.name)
	}
	sent := []string{"SENT"}
	fivePass := func(runs []ltrRun, code int, _ string) error { return ltrPassed(runs, code, 5) }

	step("the Windows lane machine with its Chrome and Go 1.27.5", (&lorWorld{s: ltr}).machine)
	step("a clean checkout of this stage's PR head", w.checkedOut)
	step(`an overlay outside it that redraws "#aside" once through "htmx.swap" at the point that P-274 (5) gives for "PROBE"`, w.lay)
	step(`"TestLaneTerminalSurvivesReload" runs with "-count=5" for each of S1 to S7`, func() error {
		for _, site := range sites {
			if err := w.session(5, "PROBE="+site); err != nil {
				return err
			}
		}
		return nil
	})
	step(`every session exits 0 with 5 "--- PASS" lines`, func() error { return w.each(sites, fivePass) })
	step(`every run has its one line "PROBE site=<name> redraws=1 error=" with nothing behind "error="`, func() error {
		return w.each(sites, func(runs []ltrRun, _ int, site string) error { return ltrProbed(runs, site) })
	})

	step(`"TestLaneTerminalSurvivesReload" runs with "PROBE=SENT" and "-count=5", and types "echo lanefence" once after the output has shown`, func() error { return w.session(5, "PROBE=SENT") })
	step(`it runs once more and also types "echo lanemark" a second time after the redraw`, func() error { return w.session(1, "PROBE=SENT", "PROBE_TWICE=1") })
	step(`the session of 5 exits 0 with 5 "--- PASS" lines`, func() error { return w.each(sent, fivePass) })
	step(`each of its runs has "PROBE site=SENT redraws=1 error=" and "SENT outputs=1"`, func() error {
		return w.each(sent, func(runs []ltrRun, _ int, site string) error {
			return errors.Join(ltrProbed(runs, site), ltrOutputs(runs, "1"))
		})
	})
	step(`the single run prints "SENT outputs=2"`, func() error {
		if len(w.sessions) != 2 {
			return fmt.Errorf("%d sessions ran, want the session of 5 and the single run", len(w.sessions))
		}
		runs := ltrRuns(w.sessions[1].out)
		if err := errors.Join(ltrPassed(runs, w.sessions[1].code, 1), ltrProbed(runs, "SENT"), ltrOutputs(runs, "2")); err != nil {
			return fmt.Errorf("%w\n%s", err, w.sessions[1].out)
		}
		return nil
	})

	step("this stage's PR head X, with origin/main fetched and M their merge base", w.fetched)
	step(`"git diff --name-only <M> <X>" runs, leaving out this stage's e2e files`, func() error {
		out, err := w.s.git("diff", "--name-only", w.base, ltrHead, "--", ".", ":(exclude)"+ltrDir+ltrName+"*", ":(exclude)"+ltrDir+"testdata/ltr/*")
		w.changed = strings.Fields(out)
		return err
	})
	step("the test file is read at both", func() error { return w.read(w.base, ltrHead) })
	step(`the diff lists "src/harness/internal/testkit/web/lane_term_test.go" and nothing else, since the branch made no P-280 repair`, func() error {
		return sabSame("the files of the PR", w.changed, ltrFile)
	})
	step(`no added line holds "t.Skip", "time.Sleep" or a new time limit, and "laneWait" is still 60 s`, func() error {
		if strings.Count(w.waitB, ltrLaneWait) != 1 || strings.Count(w.waitH, ltrLaneWait) != 1 {
			return errors.New("laneWait is not 60 s at M and at X")
		}
		return ltrAdds(w.before, w.diff)
	})
	step("each condition that a waitFor, t.Error or t.Fatal of the test checks at M is still checked at X", func() error { return ltrKept(w.before, w.now) })
	step(`"echo lanemark" is in one expression only, which marks the page before its one input, types nothing when marked, asks for the owner and an open socket, and reads no screen text`, func() error { return ltrOnce(w.now) })
	step("nothing else in the file sets or clears that mark", func() error { return ltrMark(w.now) })

	step("this stage's PR, read live with its block, and origin/main fetched", w.live)
	step(`"git merge-base <C> origin/main" runs`, func() error {
		out, err := w.s.git("merge-base", w.block.c, "origin/main")
		w.atC = strings.TrimSpace(out)
		return err
	})
	step(`"git merge-base --is-ancestor <C> <X>" runs`, func() (err error) {
		w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, ltrHead)
		return err
	})
	step(`"git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" runs`, func() error {
		out, err := w.s.git("log", "--first-parent", "--no-merges", "--format=%H", w.block.c+".."+ltrHead, "--", "src/harness")
		w.later = strings.Fields(out)
		return err
	})
	step(`the hosted run that the block names is read with "gh run view"`, w.readHosted)
	step("the first prints B, the second exits 0, the third lists only this stage's e2e commits, and X has the test file of C", w.settled)
	step("the block's table of sessions goes with the runs it quotes, and no site has more than three sessions at one commit", func() error { return w.block.tabled() })
	step("it quotes for C three plain sessions that count, with exit code 0 and 20 passes each", func() error { return w.block.plainAtC() })
	step(`it quotes for C one session with one redraw for each of S1 to S7, with exit code 0 and 5 passes each, and the "SENT" session with "SENT outputs=1" in each run beside its control run with "SENT outputs=2"`, func() error { return w.block.redrawnAtC() })
	step("it quotes for B a plain session of 40 runs with at least one failure at one of S1 to S7", func() error { return w.block.plainAtB() })
	step(`the result at B of each of S1 to S7 is the one that its quoted runs give, "shown" with a failure at the site in a run with a valid probe line, and no run ended before the probe`, func() error {
		if err := w.read(w.block.b, w.block.c); err != nil {
			return err
		}
		return w.block.based(w.before, w.now)
	})
	step(`a session at C that was replaced failed only with "net::ERR_NO_BUFFER_SPACE" and not at S1 to S7, was run again whole at most twice, and the last repeat counts`, func() error { return w.block.replaced() })
	step(`the block says that the cause is not known, gives the machine's readings, and lists the error under "Failures at C without an owner"`, func() error { return w.block.explained() })
	step("the block's probe is the one that the first two scenarios use", func() error { return w.block.sameProbe() })
	step(`the hosted run's head is C or a clean merge of main on top of it, with both jobs "success" in at most 3 attempts`, w.hostedAtC)
}

func TestE2E_rehearsal_finding_repair_recovery_terminal_reload_browser_test_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(ltrName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	ltr = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                ltrName,
		ScenarioInitializer: InitializeScenario_rehearsal_finding_repair_recovery_terminal_reload_browser_test_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"rehearsal_finding_repair_recovery_terminal_reload_browser_test_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the terminal reload browser test repair scenarios failed")
	}
}

// ---- the judges refuse ----

const (
	ltrFull  = "--- FAIL: " + hscReload + " (5.91s)\n"
	ltrTrips = "    web.go:313: web: tripwire ConsoleErrors fired 1 time(s):\n" +
		"    lane_term_test.go:353: tripwires {ConsoleErrors:[error (network): Failed to load resource: net::ERR_NO_BUFFER_SPACE at http://127.0.0.1:1/a.js:0] UnusedRecordings:[] Resets:[]}\n"
)

// TestLtrOnlyTheBufferErrorRepeats: a session is made again for the one browser error alone.
func TestLtrOnlyTheBufferErrorRepeats(t *testing.T) {
	const pass = "--- PASS: " + hscReload + " (4.10s)\n"
	for _, c := range []struct {
		name, out string
		want      bool
	}{
		{"the browser error at the end", pass + ltrTrips + ltrFull, true},
		{"nothing failed", pass, false},
		{"another console error beside it", strings.Replace(ltrTrips, ":0] Unused", ":0 error (network): 502 at http://127.0.0.1:1/b] Unused", 1) + ltrFull, false},
		{"a recording left over beside it", strings.Replace(ltrTrips, "Recordings:[]", "Recordings:[r1]", 1) + ltrFull, false},
		{"a wait at a site beside it", "    lane_term_test.go:292: waited 1m0s for the program redrawn\n" + ltrTrips + ltrFull, false},
		{"another failed run in the session", ltrTrips + ltrFull + "    lane_term_test.go:145: waited 1m0s\n" + ltrFull, false},
		{"a crash", ltrTrips + ltrFull + "panic: test timed out after 20m0s\n", false},
	} {
		if got := ltrFault(ltrRuns(c.out)); got != c.want {
			t.Errorf("%s: a repeat is %t, want %t", c.name, got, c.want)
		}
	}
}

const ltrSquash = "5f682fc8c90f64f14b7e5fa9c277a930a646b288"

// ltrSource is the repaired test as a commit on main has it: the PR's squash, or its parent.
func ltrSource(t *testing.T, sha string) string {
	t.Helper()
	b, err := exec.Command("git", "show", sha+":"+ltrFile).Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	return string(b)
}

// TestLtrRefusesAWeakerTest breaks the test under review in one place at a time.
func TestLtrRefusesAWeakerTest(t *testing.T) {
	src := ltrSource(t, ltrSquash)
	if err := ltrMark(src); err != nil {
		t.Fatalf("the test as it is: %v", err)
	}
	for name, c := range map[string][2]string{
		"input before the mark": {"  window.laneTyped = true;\n  el.term.input('echo lanemark\\r', true);", "  el.term.input('echo lanemark\\r', true);\n  window.laneTyped = true;"},
		"no look at the mark":   {"  if (window.laneTyped) return true;\n", ""},
		"no owner asked for":    {"`+island+`;\n  if (!el?.matches('[data-state=\"connected\"][data-owner=\"true\"]')", "`+island+`;\n  if (!el?.matches('[data-state=\"connected\"]')"},
		"mark cleared later":    {"gone := `", "_ = `window.laneTyped = false`\n\tgone := `"},
		"command typed again":   {"gone := `", "_ = `echo lanemark`\n\tgone := `"},
	} {
		if broken := strings.Replace(src, c[0], c[1], 1); broken == src || ltrMark(broken) == nil {
			t.Errorf("%s: accepted, or not made", name)
		}
	}
	const wait = "setTimeout(() => { d.dispose(); window.x = 1; }, 50)"
	for _, l := range []string{"\tt.Skip()", "\ttime.Sleep(1)", "\tctx, c := context.WithTimeout(t.Context(), 2*laneWait)", "setTimeout(() => { d.dispose(); el.laneAnswered = true; }, 500)"} {
		if ltrAdds(wait, "+"+l) == nil {
			t.Errorf("the added line %q is accepted", l)
		}
	}
	if err := ltrAdds(wait, "+\tdown, stop := context.WithTimeout(t.Context(), laneWait)"); err != nil {
		t.Error(err)
	}
}

// TestLtrMissesADroppedCheck takes one check at a time out of the repaired test.
func TestLtrMissesADroppedCheck(t *testing.T) {
	base, src := ltrSource(t, ltrSquash+"^"), ltrSource(t, ltrSquash)
	if err := ltrKept(base, src); err != nil {
		t.Fatalf("the test as it is: %v", err)
	}
	for name, c := range map[string][2]string{
		"the rows of 97x23":     {" && el.term.rows === 23;", ";"},
		"the read-only viewer":  {" && el.term.options.disableStdin === true", ""},
		"the fit":               {"return !!p && p.cols === el.term.cols && p.rows === el.term.rows; })()`)\n\t// Status", "return !!p; })()`)\n\t// Status"},
		"the empty replies":     {` || got != "[]"`, ""},
		"the restored screen":   {"`!!`+laneTermFrame+` && `+drawn)", "`!!`+laneTermFrame)"},
		"the dropped socket":    {"if dropped == 0 {\n\t\tt.Fatal(", "if false {\n\t\tt.Fatal("},
		"the drop of the input": {`if seen != "typed" {`, `if seen == "" {`},
		"the closed tab":        {"!document.querySelector('#aside .side-tab') && !document.querySelector('#aside dsh-terminal')`", "!document.querySelector('#aside .side-tab')`"},
		"the empty roster":      {"strings.Contains(n, `\"id\"`) || ", ""},
		"the tripwires":         {`t.Errorf("tripwires %+v", w)`, `t.Logf("tripwires %+v", w)`},
		"the drawn panel":       {" > 0) || !b.contains(document.elementFromPoint(box.left", " > 0) || (box.left"},
	} {
		if broken := strings.Replace(src, c[0], c[1], 1); broken == src || ltrKept(base, broken) == nil {
			t.Errorf("without %s: accepted, or not made", name)
		}
	}
}

// TestLtrLaysEveryProbe: the overlay keeps the test's lines and has each site's probe once.
func TestLtrLaysEveryProbe(t *testing.T) {
	src := ltrSource(t, ltrSquash)
	laid, err := ltrLay(src)
	if err != nil {
		t.Fatal(err)
	}
	was, now := strings.Split(src, "\n"), strings.Split(laid, "\n")
	for _, s := range ltrSites {
		n := s.atC[len(s.atC)-1]
		if s.after != "" {
			n = s.atC[0]
		}
		if call := fmt.Sprintf("laneProbe(t, r, %q)", s.name); !strings.Contains(now[n-1], call) || strings.Count(laid, call) != 1 || strings.Contains(was[n-1], call) {
			t.Errorf("%s is not laid once at line %d: %s", s.name, n, now[n-1])
		}
	}
	if _, err := ltrLay(laid); err == nil {
		t.Error("the probe is laid twice")
	}
}

// TestLtrRefusesAFalseCount: the results that the block's judge reads from a quoted run.
func TestLtrRefusesAFalseCount(t *testing.T) {
	run := func(probe, line string) ltrRun {
		return ltrRuns("    probe.go:19: " + probe + "\n    lane_term_test.go:" + line + ": x\n" + ltrFull)[0]
	}
	s1 := ltrSites[0]
	if r := run("PROBE site=S1 redraws=1 error=", "109"); r.probed("S1") != nil || !r.lostAt(s1) {
		t.Error("a failure at S1 behind its probe is not counted")
	}
	if r := run("PROBE site=S1 redraws=1 error=", "114"); r.lostAt(s1) {
		t.Error("a failure behind S1 is counted at it")
	}
	for _, probe := range []string{"PROBE site=S1 redraws=0 error=no #aside served", "PROBE site=S1 redraws=1 error=the old #aside stayed", "PROBE site=S2 redraws=1 error="} {
		if run(probe, "109").probed("S1") == nil {
			t.Errorf("%q is valid for S1", probe)
		}
	}
	if ltrOutputs([]ltrRun{{sent: []string{"2"}}}, "1") == nil || ltrOutputs([]ltrRun{{}}, "1") == nil {
		t.Error("a command sent twice, or not counted, is accepted")
	}
}

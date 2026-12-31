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

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// Stage 23.6 (P-281): the e2e suite of the feedback form that outlives a redraw of the page
// header. Scenario 1 runs the stage's browser test in this checkout, with an overlay that logs
// what the page and the endpoint do, and judges that itself. The others hold the PR's block, its
// hosted runs and its diff to the plan. The command runner, the gh reads and the step trace are
// Stage 22.1's (mcr), the go runner Stage 22.4's (pts), the source readers tcr's and Stage
// 22.19's (lor), the ordered reading Stage 23.3's (ept).

const (
	fdrName    = "rehearsal_finding_repair_recovery_feedback_dialog_redraw_repair_on_main"
	fdrBranch  = "ws/harness-DSH-M5/phase-rehearsal-finding-repair-recovery-stage-feedback-dialog-redraw-repair-on-main"
	fdrDir     = "src/harness/test/e2e/harness-DSH-M5/"
	fdrHeading = "### Feedback form redraw (P-281)"
	fdrTest    = "TestLaneFeedbackDialogSurvivesARedraw"

	fdrLane     = lorWeb + "lane_notices_test.go"
	fdrSession  = "src/harness/internal/ui/feedbackui/session.go"
	fdrHuman    = "src/harness/internal/testkit/scenarios/human_feedback_payload_scenario_test.go"
	fdrConsent  = "src/harness/internal/testkit/scenarios/view_upload_consent_scenario_test.go"
	fdrForm     = "src/harness/internal/testkit/scenario/feedbackform.go"
	fdrChromium = "src/harness/internal/testkit/scenario/browser_chromium_test.go"

	// The PR is merged, so its head is fixed. The live read holds it to what gh reports.
	fdrPR   = 1063
	fdrHead = "4eb40841c9b9fdec2915e64efeb1a243f8775238"

	fdrCmd = "GOWORK=off DSH_TEST_RECONNECT_SCALE=0.05 DSH_LANE_BIN= go -C src/harness test -tags scenario -count=1 -overlay <file> -timeout 20m -v -run '^" + fdrTest + "$' ./internal/testkit/web"
)

var fdr *mcrSuite

// ---- scenario 1: the overlay and what it logs ----

// fdrWatch records how each click on Send was made: "mouse" for a real one, false for a script's click().
const fdrWatch = `(document.addEventListener('click', (e) => { if (e.target.closest('#feedback-result #feedback-upload button[type=submit]')) (window.fdrSends ||= []).push(e.isTrusted && e.pointerType) }, true), true)`

// fdrLay puts the log lines into the test. Each stays on the line it is put at, so a failure
// names the line of the checkout, and none changes a check.
func fdrLay(src string) (string, error) {
	const start = "\nfunc " + fdrTest + "("
	head, test, ok := strings.Cut(src, start)
	if !ok {
		return "", fmt.Errorf("the file has no %s", fdrTest)
	}
	for _, e := range []struct{ at, before, after string }{
		{at: "uploads <- rq.Method", before: `t.Logf("FDR endpoint got %s %s", rq.Method, rq.URL.Path); `},
		{at: "case <-answer:", after: ` t.Logf("FDR endpoint answers")`},
		{at: `r.redraw(t, "#feedback-open")`, after: `; t.Logf("FDR redrawn %s: %+v", when, state())`},
		{at: "preview := state()", after: `; t.Logf("FDR previewed: %+v", preview)`},
		{at: `do("click Send", `, before: "_, err = scenario.Eval[bool](r.b, `" + fdrWatch + "`); do(\"watch Send\", err); "},
		{at: "if n := len(uploads); n != 0 {", before: `sends, err := scenario.Eval[string](r.b, "JSON.stringify(window.fdrSends)"); do("read the clicks on Send", err); t.Logf("FDR sends %s", sends); `},
	} {
		if n := strings.Count(test, e.at); n != 1 {
			return "", fmt.Errorf("%q is %d times in %s, want once", e.at, n, fdrTest)
		}
		test = strings.Replace(test, e.at, e.before+e.at+e.after, 1)
	}
	return head + start + test, nil
}

// fdrState is the form as the lane test's probe prints it.
type fdrState struct {
	open, attach              bool
	text, digest, count, sent string
}

type fdrSeen struct {
	events []string // what happened, in order, without the states
	states map[string]fdrState
	sends  string
	served []string
}

var (
	fdrLogged = regexp.MustCompile(`^\s*lane_notices_test\.go:\d+: (?:FDR (.*)|feedback form served: hx-preserve=(.*))$`)
	fdrShown  = regexp.MustCompile(`^(redrawn [\w ]+|previewed): \{Open:(true|false) Text:(.*) Attach:(true|false) Digest:(\S*) Count:(\d*) Sent:(\w*)\}$`)
)

const (
	fdrText    = "redrawn with a remark written"
	fdrPreview = "redrawn with the preview shown"
	fdrHeld    = "redrawn while the upload is held"
	fdrResult  = "redrawn with the result shown"
)

func fdrRead(out string) fdrSeen {
	s := fdrSeen{states: map[string]fdrState{}}
	for _, l := range strings.Split(out, "\n") {
		m := fdrLogged.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		if m[1] == "" {
			s.served = append(s.served, m[2])
			continue
		}
		what := m[1]
		if clicks, ok := strings.CutPrefix(what, "sends "); ok {
			s.sends = clicks
			continue
		}
		if f := fdrShown.FindStringSubmatch(what); f != nil {
			what = f[1]
			s.states[what] = fdrState{open: f[2] == "true", text: f[3], attach: f[4] == "true", digest: f[5], count: f[6], sent: f[7]}
		}
		s.events = append(s.events, what)
	}
	return s
}

// passed: the one run passed, on the repaired host.
func (s fdrSeen) passed(r mcrRun) error {
	var results []string
	for _, l := range strings.Split(r.out, "\n") {
		if m := lorResult.FindStringSubmatch(l); m != nil {
			results = append(results, m[1]+" "+m[2])
		}
	}
	return errors.Join(ptsZero(r), sabSame("the results", results, "PASS "+fdrTest), sabSame("the served hx-preserve", s.served, "true"))
}

// kept: each redraw came once and in its order, and left the form open with the text and the tick.
func (s fdrSeen) kept() error {
	var redraws []string
	var errs []error
	for _, e := range s.events {
		if !strings.HasPrefix(e, "redrawn ") {
			continue
		}
		redraws = append(redraws, e)
		if f := s.states[e]; !f.open || !f.attach || f.text != "lane feedback" {
			errs = append(errs, fmt.Errorf("%s the form is %+v, want it open with its text and its tick", e, f))
		}
	}
	return errors.Join(append(errs, sabSame("the redraws", redraws, fdrText, fdrPreview, fdrHeld, fdrResult))...)
}

func (s fdrSeen) previewKept() error {
	was, now := s.states["previewed"], s.states[fdrPreview]
	if n, err := strconv.Atoi(was.count); err != nil || n < 1 || was.digest == "" || was != now {
		return fmt.Errorf("the preview was %+v and is %+v after the redraw, want the same digest and record count", was, now)
	}
	return nil
}

// sentOnce: one mouse click, one upload, and the third redraw between its arrival and its answer.
func (s fdrSeen) sentOnce() error {
	return errors.Join(sabSame("the clicks on Send", []string{s.sends}, `["mouse"]`),
		sabSame("what happened", s.events, fdrText, "previewed", fdrPreview, "endpoint got POST /session-upload", fdrHeld, "endpoint answers", fdrResult))
}

func (s fdrSeen) resultKept() error {
	digest, held, last := s.states["previewed"].digest, s.states[fdrHeld], s.states[fdrResult]
	if digest == "" || held.digest != digest || held.sent != "false" || last.digest != digest || last.sent != "true" {
		return fmt.Errorf("the held upload shows %+v and the result %+v, want the digest %q, sent only in the result", held, last, digest)
	}
	return nil
}

// ---- scenario 2: the block ----

const (
	fdrPartA      = "Session (a): the repaired host"
	fdrPartB      = "Session (b): baseline (expected to fail)"
	fdrPartHosted = "Hosted run (c): `harness-browser-lane.yml`"

	fdrCmdA = "go -C src/harness test -tags scenario -count=10 -timeout 30m -v -run '^(TestLaneFeedbackDialogSurvivesARedraw|TestLaneFeedbackDialogFitsItsWindow)$' ./internal/testkit/web"
	fdrCmdB = "go -C src/harness test -tags scenario -count=3 -timeout 30m -v -run '^TestLaneFeedbackDialogSurvivesARedraw$' ./internal/testkit/web"
)

type fdrRan struct {
	cmd, goflags, host string
	said               []string // its results, as the block counts them
	from, to           time.Time
}

type fdrBlock struct {
	b, c     string
	parts    map[string]string // each part without its fences
	fences   map[string]string // the text of each part's fences
	atC, atB fdrRan
}

// one is the only match of re, which describes a whole line, in the part.
func (b fdrBlock) one(part, re string) ([]string, error) {
	m := regexp.MustCompile("(?m)^"+re+"$").FindAllStringSubmatch(b.parts[part], -1)
	if len(m) != 1 {
		return nil, fmt.Errorf("the block's part %q has %d lines like %s, want one", part, len(m), re)
	}
	return m[0], nil
}

// fdrParse reads the one block, which ends at the next heading of its own level or a higher one.
func fdrParse(desc string) (fdrBlock, error) {
	b := fdrBlock{parts: map[string]string{}, fences: map[string]string{}}
	part, in, fence, found := "", false, false, 0
	for _, l := range strings.Split(desc, "\n") {
		switch {
		case strings.HasPrefix(l, "```"):
			fence = !fence
		case fence:
			if in {
				b.fences[part] += l + "\n"
			}
		case ltrLevel.MatchString(l):
			if in = l == fdrHeading; in {
				found++
			}
		case !in:
		case strings.HasPrefix(l, "#### "):
			part = strings.TrimPrefix(l, "#### ")
		default:
			b.parts[part] += l + "\n"
		}
	}
	if found != 1 || fence {
		return b, fmt.Errorf("the PR description has %d blocks %q (open fence: %t), want one", found, fdrHeading, fence)
	}
	mb, err1 := b.one("", "- B: `([0-9a-f]{40})` .*")
	mc, err2 := b.one("", "- C: `([0-9a-f]{40})` .*")
	if err := errors.Join(err1, err2); err != nil {
		return b, err
	}
	b.b, b.c = mb[1], mc[1]
	b.atC, err1 = b.session(fdrPartA)
	b.atB, err2 = b.session(fdrPartB)
	return b, errors.Join(err1, err2)
}

func (b fdrBlock) session(part string) (r fdrRan, err error) {
	var errs []error
	get := func(n int, re string) []string {
		m, err := b.one(part, re)
		if err != nil {
			errs = append(errs, err)
			return make([]string, n+1)
		}
		return m
	}
	r.cmd = get(1, "- Command: `([^`]+)`")[1]
	r.goflags = get(1, "- `GOFLAGS=([^`]*)`")[1]
	ran := get(3, `- Start: (\S+); elapsed: (\S+); exit code: (\d+)`)
	counts := get(3, "- `--- PASS`: (\\d+); `--- FAIL`: (\\d+); `--- SKIP`: (\\d+)")
	served := get(2, "- (\\d+) lines `feedback form served: hx-preserve=(\\w+)` and no other `feedback form served:` line")
	host := get(2, "- Host SHA-256 on all (\\d+) `lane dsh:` lines: `([0-9a-f]{64})`.*")
	get(1, "- SHA-256 of the `lane dsh:` lines \\(LF endings\\): `([0-9a-f]{64})`")
	get(1, "- SHA-256 of the log: `([0-9a-f]{64})`")
	if err := errors.Join(errs...); err != nil {
		return r, err
	}
	r.host = host[2]
	r.said = []string{"exit " + ran[3], fmt.Sprintf("%s PASS, %s FAIL, %s SKIP", counts[1], counts[2], counts[3]), served[1] + " served " + served[2], host[1] + " hosts"}
	from, err1 := time.Parse(time.RFC3339, ran[1])
	took, err2 := time.Parse("15:04:05", ran[2])
	r.from, r.to = from, from.Add(took.Sub(time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC)))
	return r, errors.Join(err1, err2)
}

func (b fdrBlock) repaired() error {
	return errors.Join(
		sabSame("the command of session (a)", []string{b.atC.cmd}, fdrCmdA),
		sabSame("the results of session (a)", b.atC.said, "exit 0", "20 PASS, 0 FAIL, 0 SKIP", "10 served true", "20 hosts"),
	)
}

var fdrOverlayFlag = regexp.MustCompile(`(?:^| )-overlay=(\S+)$`)

// overlaid: (b)'s environment is (a)'s with the overlay added to GOFLAGS, which its command leaves out.
func (b fdrBlock) overlaid() error {
	m := fdrOverlayFlag.FindStringSubmatch(b.atB.goflags)
	if m == nil || !fdrLong(m[1]) || strings.TrimSuffix(b.atB.goflags, m[0]) != b.atC.goflags || strings.Contains(b.atC.goflags, "-overlay") {
		return fmt.Errorf("GOFLAGS is %q in (a) and %q in (b), want the same with one -overlay=<absolute path> more", b.atC.goflags, b.atB.goflags)
	}
	if b.atB.from.Before(b.atC.to) {
		return fmt.Errorf("(b) began at %s, before (a) ended at %s", b.atB.from, b.atC.to)
	}
	return errors.Join(
		sabSame("the command of session (b)", []string{b.atB.cmd}, fdrCmdB),
		ptsHas(b.parts[""], "in one clean detached worktree of C outside the repository, from one detached script. Same environment but for `GOFLAGS`: `GOWORK=off`, `DSH_TEST_RECONNECT_SCALE=0.05`"),
	)
}

// fdrLong: an absolute Windows path that go matches in an overlay, so no 8.3 name and no space.
func fdrLong(path string) bool { return regexp.MustCompile(`^[A-Z]:\\[^~ ]+$`).MatchString(path) }

// failed: the baseline's three runs fail at the first redraw's check of the test at C, src.
func (b fdrBlock) failed(src string) error {
	if b.atB.host == b.atC.host {
		return fmt.Errorf("both sessions ran the host %s", b.atB.host)
	}
	if err := sabSame("the results of session (b)", b.atB.said, "exit 1", "0 PASS, 3 FAIL, 0 SKIP", "3 served none", "3 hosts"); err != nil {
		return err
	}
	m, err := b.one(fdrPartB, "- Failure line, the same in all 3 runs, at the first check after a redraw: `lane_notices_test\\.go:(\\d+): after a redraw of the header with a remark written the feedback form is \\{Open:false [^{}]*\\}, want \\{Open:true [^{}]*\\}`")
	if err != nil {
		return err
	}
	first := slices.IndexFunc(strings.Split(src, "\n"), func(l string) bool { return strings.HasPrefix(l, "\tredrawn(") }) + 1
	return sabSame("the line of the failure", []string{m[1]}, strconv.Itoa(first))
}

func (b fdrBlock) laneBinUnset() error {
	_, err1 := b.one(fdrPartA, "- `DSH_LANE_BIN` is unset")
	_, err2 := b.one(fdrPartB, "- `DSH_LANE_BIN` is unset")
	return errors.Join(err1, err2)
}

// replaces: the overlay names one file, the form's, and blob is its text at B.
func (b fdrBlock) replaces(blob string) error {
	m, err := b.one(fdrPartB, "Overlay file `([^`]+)`; its replacement is the file's text at B \\(blob `([0-9a-f]{40})`\\):")
	if err != nil {
		return err
	}
	if m[2] != blob || !strings.HasSuffix(b.atB.goflags, "-overlay="+m[1]) {
		return fmt.Errorf("the overlay file %s puts in the blob %s, want the one of GOFLAGS %q and the blob %s", m[1], m[2], b.atB.goflags, blob)
	}
	var o struct{ Replace map[string]string }
	d := json.NewDecoder(strings.NewReader(b.fences[fdrPartB]))
	d.DisallowUnknownFields()
	if err := d.Decode(&o); err != nil {
		return fmt.Errorf("the overlay file's text: %w", err)
	}
	for old, now := range o.Replace {
		if len(o.Replace) == 1 && fdrLong(old) && fdrLong(now) && strings.HasSuffix(filepathSlash(old), "/"+fdrSession) && old != now {
			return nil
		}
	}
	return fmt.Errorf("the overlay replaces %q, want %s alone", o.Replace, fdrSession)
}

// filepathSlash reads a Windows path on any host.
func filepathSlash(p string) string { return strings.ReplaceAll(p, `\`, "/") }

var fdrRunAt = regexp.MustCompile(`run \[(\d+)\]\(https://github\.com/` + mcrSlug + "/actions/runs/(\\d+)\\), `\\w+`, head `([0-9a-f]{40})` \\(C\\), conclusion `success`")

// hosted: the runs that GitHub has for C are those the block names, and none had to be run again.
func (b fdrBlock) hosted(runs map[string]lorHostedRun) error {
	var named, had []string
	for _, m := range fdrRunAt.FindAllStringSubmatch(b.parts[fdrPartHosted], -1) {
		if m[1] != m[2] || m[3] != b.c {
			return fmt.Errorf("the block names the hosted run %q, want one of C %s", m[0], b.c)
		}
		named = append(named, m[1])
	}
	var errs []error
	attempts := 0
	for id, r := range runs {
		had = append(had, id)
		attempts += r.Attempt
		errs = append(errs, r.proves(b.c))
	}
	slices.Sort(named)
	slices.Sort(had)
	if len(had) == 0 || attempts > 3 || attempts != len(runs) {
		errs = append(errs, fmt.Errorf("%d hosted runs of C with %d attempts, want 1 to 3 and none run again, as the block says", len(had), attempts))
	}
	return errors.Join(append(errs, sabSame("the hosted runs that the block names", named, had...), ptsHas(b.parts[fdrPartHosted], "- No attempt failed and none was rerun."))...)
}

// ---- scenario 3: the change ----

const fdrAttribute = ` hx-preserve="true"`

// fdrOnlyAttribute: head is base with the attribute on the form.
func fdrOnlyAttribute(base, head string) error {
	const form = `<div class="fb-session" id="feedback-dialog" popover`
	if strings.Count(base, form+">") != 1 || strings.Replace(base, form+">", form+fdrAttribute+">", 1) != head {
		return errors.New("session.go changes in more than the attribute on #feedback-dialog")
	}
	return nil
}

// fdrPress: human5Submit opens the form by the one expression, which looks at the form before it presses.
func fdrPress(human, form string) error {
	if strings.Contains(human, `Click("#feedback-open")`) {
		return errors.New(`the scenario still has Click("#feedback-open")`)
	}
	body, err := hscFunc(human, "human5Submit")
	if err != nil {
		return err
	}
	return errors.Join(
		ptsHas(body, `drive.awaitTrue(t, 30*time.Second, "opening the feedback form", scenario.OpenFeedbackForm())`),
		eptOrder(form,
			"const form = document.querySelector('#feedback-dialog'), b = document.querySelector('#feedback-open');",
			"if (form.matches(':popover-open')) return true;",
			"if (!(box.height > 0) || !b.contains(document.elementFromPoint(",
			"b.click();"),
	)
}

// fdrChecks are the assertions and the waits, each with its limit when it names one.
var fdrChecks = regexp.MustCompile(`^t\.(?:Error|Fatal)f?$|(?:^|\.)(?:waitFor|redraw|awaitTrue|Poll|WithTimeout|WithDeadline|After)$`)

// fdrReplaced is the one check that P-281 (3) replaces: the press that finds the button first.
const fdrReplaced = `human5Submit: if err := b.Click("#feedback-open"); err != nil > t.Fatalf("opening the feedback form: %v", err)`

func fdrKept(path, base, head string) error {
	lost, err := lorGone(base, head, fdrChecks)
	if err != nil {
		return err
	}
	var want []string
	if path == fdrHuman {
		want = []string{fdrReplaced}
	}
	return sabSame("the checks of "+path+" that are gone or changed", lost, want...)
}

var (
	fdrSkips  = regexp.MustCompile(`(?m)^\+.*(?:\bt\.Skip|\btime\.Sleep\b).*$`)
	fdrLimits = regexp.MustCompile(`(?m)^-.*\btime\.(?:Milli|Micro)?(?:[sS]econd|Minute)\b.*$`)
)

// ---- the steps ----

type fdrWorld struct {
	s   *mcrSuite
	pts *ptsWorld

	overlay string
	run     mcrRun
	seen    fdrSeen

	base          string // the merge base of the PR's head and origin/main
	block         fdrBlock
	printB, lastC string
	hosted        map[string]lorHostedRun

	changed []string
	diff    string
}

func (w *fdrWorld) given() error {
	if _, err := os.Stat(filepath.Join(w.s.root, filepath.FromSlash(fdrLane))); err != nil {
		return err
	}
	tb := &mapcTB{TB: w.s.t}
	return tb.run(func() { fmt.Printf("    | %+v\n", browser.Require(tb)) })
}

func (w *fdrWorld) lay() error {
	file := filepath.Join(w.s.root, filepath.FromSlash(fdrLane))
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	src, err := fdrLay(strings.ReplaceAll(string(b), "\r\n", "\n"))
	if err != nil {
		return err
	}
	// go ignores an overlay entry under a Windows 8.3 name.
	tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
	if err != nil {
		return err
	}
	copied := filepath.Join(tmp, "lane_notices_test.go.txt")
	j, err := json.Marshal(map[string]any{"Replace": map[string]string{file: copied}})
	if err != nil {
		return err
	}
	w.overlay = filepath.Join(tmp, "overlay.json")
	return errors.Join(os.WriteFile(copied, []byte(src), 0o600), os.WriteFile(w.overlay, j, 0o600))
}

func (w *fdrWorld) runTest() (err error) {
	if w.run, err = w.pts.run(w.s.root, fdrCmd, w.overlay); err != nil {
		return err
	}
	w.seen = fdrRead(w.run.out)
	for _, e := range w.seen.events {
		if s, ok := w.seen.states[e]; ok {
			e += fmt.Sprintf(": %+v", s)
		}
		fmt.Printf("    | %s\n", e)
	}
	fmt.Printf("    | clicks on Send: %s\n", w.seen.sends)
	return nil
}

// judged adds the run's output to a failed judgement of it.
func (w *fdrWorld) judged(judge func() error) func() error {
	return func() error {
		if err := judge(); err != nil {
			return fmt.Errorf("%w\n%s", err, w.run.out)
		}
		return nil
	}
}

// fetched has the PR's head in this clone, which the squash merge leaves off main, fetches
// origin/main and takes the merge base from it.
func (w *fdrWorld) fetched() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", fdrHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", fdrPR))
	}
	if err != nil {
		return err
	}
	// With s.head set, Stage 22.1's step only fetches origin/main.
	w.s.head = fdrHead
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	out, err := w.s.git("merge-base", "origin/main", fdrHead)
	w.base = strings.TrimSpace(out)
	fmt.Printf("    | X %s, M %s\n", fdrHead, w.base)
	return err
}

// live finds the stage's one PR on GitHub, holds the pinned head to it and reads its block.
func (w *fdrWorld) live() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", fdrBranch, "--state", "all", "--json", "number,headRefOid")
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
	if len(prs) != 1 || prs[0].Number != fdrPR || prs[0].HeadRefOid != fdrHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s", fdrBranch, prs, fdrPR, fdrHead)
	}
	w.s.pr = fdrPR
	if err := w.fetched(); err != nil {
		return err
	}
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	w.block, err = fdrParse(desc)
	fmt.Printf("    | B %s, C %s\n", w.block.b, w.block.c)
	return err
}

func (w *fdrWorld) readHosted() error {
	out, err := w.s.gh("run", "list", "--repo", mcrSlug, "--workflow", "harness-browser-lane.yml", "--commit", w.block.c, "--json", "databaseId")
	if err != nil {
		return err
	}
	var ids []struct {
		DatabaseID int64 `json:"databaseId"`
	}
	if err := json.Unmarshal([]byte(out), &ids); err != nil {
		return fmt.Errorf("gh run list: %w", err)
	}
	w.hosted = map[string]lorHostedRun{}
	for _, r := range ids {
		id := strconv.FormatInt(r.DatabaseID, 10)
		out, err := w.s.gh("run", "view", id, "--repo", mcrSlug, "--json", "attempt,conclusion,headSha,status,workflowName,jobs")
		if err != nil {
			return err
		}
		var h lorHostedRun
		if err := json.Unmarshal([]byte(out), &h); err != nil {
			return fmt.Errorf("gh run view: %w", err)
		}
		w.hosted[id] = h
	}
	return nil
}

func (w *fdrWorld) show(sha, path string) (string, error) { return w.s.git("show", sha+":"+path) }

// both reads a file at M and at X.
func (w *fdrWorld) both(path string) (base, head string, err error) {
	base, err1 := w.show(w.base, path)
	head, err2 := w.show(fdrHead, path)
	return base, head, errors.Join(err1, err2)
}

// noGolden: no file but the product's Go source holds the form's markup at X.
func (w *fdrWorld) noGolden() error {
	r, err := w.s.run(w.s.root, nil, "git", "grep", "-l", `class="fb-session" id="feedback-dialog"`, fdrHead, "--", "src/harness", ":(exclude)"+fdrDir)
	if err != nil {
		return err
	}
	return errors.Join(ptsZero(r), sabSame("the files that hold the form", strings.Fields(r.out), fdrHead+":"+fdrSession))
}

func (w *fdrWorld) kept() error {
	var errs []error
	for _, path := range []string{fdrLane, fdrHuman, fdrChromium} {
		base, head, err := w.both(path)
		if err == nil {
			err = fdrKept(path, base, head)
		}
		errs = append(errs, err)
	}
	return errors.Join(append(errs, sabSame("the lines of M with a time limit that X changes", fdrLimits.FindAllString(w.diff, -1)))...)
}

func InitializeScenario_rehearsal_finding_repair_recovery_feedback_dialog_redraw_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, fdr.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &fdrWorld{s: fdr, pts: &ptsWorld{s: fdr}}

	step(`Chrome, and this checkout's "`+fdrTest+`", which builds the host with session upload enabled against its own endpoint`, w.given)
	step("an overlay outside the checkout that only logs what the form, the Send button and the endpoint do", w.lay)
	step("the test runs once, and the page's stream is cut and connects again after the text is written, with the preview shown, while the upload is held at the endpoint, and after it has ended", w.runTest)
	step(`the test passes on a host that serves the form with "hx-preserve=true"`, w.judged(func() error { return w.seen.passed(w.run) }))
	step("after each of the four redraws the form is open with the same text", w.judged(func() error { return w.seen.kept() }))
	step("the preview has the same digest and record count after its redraw", w.judged(func() error { return w.seen.previewKept() }))
	step("one mouse click on Send gives exactly one upload at the endpoint, which holds it during the third redraw", w.judged(func() error { return w.seen.sentOnce() }))
	step(`the result reads data-sent="true" with that digest after the last redraw`, w.judged(func() error { return w.seen.resultKept() }))

	step(`this stage's PR, read live with its "Feedback form redraw (P-281)" block, and origin/main fetched`, w.live)
	step(`"git merge-base <C> origin/main" runs`, func() error {
		out, err := w.s.git("merge-base", w.block.c, "origin/main")
		w.printB = strings.TrimSpace(out)
		return err
	})
	step(`the "git log" command of the stage's third step runs on the PR head`, func() error {
		out, err := w.s.git("log", "-1", "--first-parent", "--no-merges", "--format=%H", "origin/main.."+fdrHead, "--", "src/harness", ":(exclude)src/harness/test/e2e")
		w.lastC = strings.TrimSpace(out)
		return err
	})
	step(`each hosted run of C is read with "gh run view"`, w.readHosted)
	step("the first prints B and the second prints C", func() error {
		return sabSame("the merge base and the last commit", []string{w.printB, w.lastC}, w.block.b, w.block.c)
	})
	step(`session (a) has exactly the command of P-281 (4), exit code 0, 20 "--- PASS", no "--- FAIL" and 10 lines "feedback form served: hx-preserve=true"`, func() error { return w.block.repaired() })
	step(`session (b) is marked "baseline (expected to fail)", and its environment differs only in "GOFLAGS", which holds "-overlay=<absolute path>" while its command holds no "-overlay"`, func() error { return w.block.overlaid() })
	step(`it has 3 lines "feedback form served: hx-preserve=none", a host SHA-256 that is not the one of (a), and 3 "--- FAIL" at the first check after a redraw`, func() error {
		src, err := w.show(w.block.c, fdrLane)
		if err != nil {
			return err
		}
		return w.block.failed(src)
	})
	step(`"DSH_LANE_BIN" is unset in both sessions`, func() error { return w.block.laneBinUnset() })
	step(`the overlay file replaces only "`+fdrSession+`", by its text at B`, func() error {
		blob, err := w.s.git("rev-parse", "--verify", w.block.b+":"+fdrSession)
		if err != nil {
			return err
		}
		return w.block.replaces(strings.TrimSpace(blob))
	})
	step(`the block names every hosted run of C, each with both jobs "success", in at most 3 attempts of which none failed`, func() error { return w.block.hosted(w.hosted) })

	step("this stage's PR head X, with origin/main fetched and M their merge base", w.fetched)
	step(`"git diff <M> <X>" is read without this stage's e2e files`, func() error {
		scope := []string{"--", ".", ":(exclude)" + fdrDir + fdrName + "*", ":(exclude)" + fdrDir + "testdata/fdr/*"}
		out, err1 := w.s.git(append([]string{"diff", "--name-only", w.base, fdrHead}, scope...)...)
		w.changed = strings.Fields(out)
		var err2 error
		w.diff, err2 = w.s.git(append([]string{"diff", "--no-ext-diff", "--no-color", "-U0", w.base, fdrHead}, scope...)...)
		return errors.Join(err1, err2)
	})
	step(`it changes only the form, "lane_notices_test.go", "human_feedback_payload_scenario_test.go" and two files of "internal/testkit/scenario", all under "src/harness"`, func() error {
		return sabSame("the files of the PR", w.changed, fdrChromium, fdrForm, fdrHuman, fdrLane, fdrSession)
	})
	step(`"session.go" gains the one attribute on "#feedback-dialog" and nothing else, and no golden file holds the form`, func() error {
		base, head, err := w.both(fdrSession)
		if err != nil {
			return err
		}
		return errors.Join(fdrOnlyAttribute(base, head), w.noGolden())
	})
	step(`"view_upload_consent_scenario_test.go" is the same at both`, func() error {
		out, err := w.s.git("rev-parse", "--verify", w.base+":"+fdrConsent)
		if err != nil {
			return err
		}
		now, err := w.s.git("rev-parse", "--verify", fdrHead+":"+fdrConsent)
		return errors.Join(err, sabSame("the blob at X", []string{now}, out))
	})
	step(`"human5Submit" has no "b.Click("#feedback-open")" and presses the button only while the form is closed`, func() error {
		human, err1 := w.show(fdrHead, fdrHuman)
		form, err2 := w.show(fdrHead, fdrForm)
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		return fdrPress(human, form)
	})
	step("no assertion or wait of M is removed or made longer", w.kept)
	step(`no added line holds "t.Skip" or "time.Sleep"`, func() error {
		return sabSame("the added lines with a skip or a sleep", fdrSkips.FindAllString(w.diff, -1))
	})
}

func TestE2E_rehearsal_finding_repair_recovery_feedback_dialog_redraw_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(fdrName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	fdr = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                fdrName,
		ScenarioInitializer: InitializeScenario_rehearsal_finding_repair_recovery_feedback_dialog_redraw_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"rehearsal_finding_repair_recovery_feedback_dialog_redraw_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the feedback dialog redraw repair scenarios failed")
	}
}

// ---- the judges refuse ----

// fdrQuoted is #1063's block as it stood at the merge. Only the negative cases read it: scenario 2
// reads the PR live.
//
//go:embed testdata/fdr/block.md
var fdrQuoted string

const fdrSquash = "41e69993578966bbce12434538fd6bcef524a33c"

func fdrSource(t *testing.T, rev, path string) string {
	t.Helper()
	b, err := exec.Command("git", "show", rev+":"+path).Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	return string(b)
}

// TestFdrRefusesAFalseBlock breaks the block in one place at a time.
func TestFdrRefusesAFalseBlock(t *testing.T) {
	src := fdrSource(t, fdrSquash, fdrLane)
	const blob = "17c7f53ccf84883713e7812fa1e1e5a819aa96b0"
	judge := func(desc string) error {
		b, err := fdrParse(desc)
		if err != nil {
			return err
		}
		return errors.Join(b.repaired(), b.overlaid(), b.failed(src), b.laneBinUnset(), b.replaces(blob))
	}
	if err := judge(fdrQuoted + "\n## Filtered e2e command (P-195)\n\n```text\n" + fdrHeading + "\n```\n"); err != nil {
		t.Fatalf("the block as it is, with a later section: %v", err)
	}
	for name, c := range map[string][2]string{
		"a failed run in (a)":          {"`--- PASS`: 20; `--- FAIL`: 0", "`--- PASS`: 19; `--- FAIL`: 1"},
		"fewer runs in (a)":            {"-count=10", "-count=5"},
		"another host attribute":       {"3 lines `feedback form served: hx-preserve=none`", "3 lines `feedback form served: hx-preserve=true`"},
		"the same host in both":        {"9d3b8d856836e6fe1ac781b168b230281bee527d748204983f4679d2a5dc19c5", "68b4c2371daaad1e104cef02f2e7109dd7963e952a88e27e9820c682f6d03d90"},
		"the overlay on the command":   {"-count=3 -timeout", "-overlay=E:\\o.json -count=3 -timeout"},
		"no overlay in GOFLAGS":        {" -overlay=E:\\dsh-p281\\overlay.json`", "`"},
		"a relative overlay":           {"-overlay=E:\\dsh-p281\\", "-overlay=dsh-p281\\"},
		"another flag in GOFLAGS":      {"-p=16 -overlay", "-p=8 -overlay"},
		"a failure at a later check":   {"lane_notices_test.go:373", "lane_notices_test.go:382"},
		"a failure with an open form":  {"form is {Open:false", "form is {Open:true"},
		"a lane binary":                {"- `DSH_LANE_BIN` is unset\n- `--- PASS`: 0", "- `DSH_LANE_BIN` is set\n- `--- PASS`: 0"},
		"another file replaced":        {`feedbackui\\session.go"`, `feedbackui\\other.go"`},
		"a second file replaced":       {`session-at-B.go"`, `session-at-B.go", "E:\\a.go": "E:\\b.go"`},
		"text that is not B's":         {"(blob `17c7f53", "(blob `27c7f53"},
		"an unmarked baseline":         {"#### Session (b): baseline (expected to fail)", "#### Session (b)"},
		"sessions beside each other":   {"Start: 2026-12-30T19:34:40", "Start: 2026-12-30T19:33:40"},
		"another environment in (b)":   {"Same environment but for `GOFLAGS`", "Same environment"},
		"the block a second time over": {fdrHeading, fdrHeading + "\n" + fdrHeading},
	} {
		if broken := strings.Replace(fdrQuoted, c[0], c[1], 1); broken == fdrQuoted || judge(broken) == nil {
			t.Errorf("%s: accepted, or not made", name)
		}
	}
}

func TestFdrRefusesAnUnnamedHostedRun(t *testing.T) {
	b, err := fdrParse(fdrQuoted)
	if err != nil {
		t.Fatal(err)
	}
	runs := func(edit func(map[string]lorHostedRun)) map[string]lorHostedRun {
		all := map[string]lorHostedRun{}
		for _, id := range []string{"52894595797", "52894598008"} {
			var h lorHostedRun
			if err := json.Unmarshal([]byte(`{"attempt":1,"conclusion":"success","headSha":"`+b.c+`","status":"completed","workflowName":"harness-browser-lane","jobs":[{"name":"browser lane (ubuntu-latest)","conclusion":"success"},{"name":"browser lane (windows-latest)","conclusion":"success"}]}`), &h); err != nil {
				t.Fatal(err)
			}
			all[id] = h
		}
		edit(all)
		return all
	}
	change := func(edit func(*lorHostedRun)) func(map[string]lorHostedRun) {
		return func(m map[string]lorHostedRun) { h := m["52894598008"]; edit(&h); m["52894598008"] = h }
	}
	if err := b.hosted(runs(func(map[string]lorHostedRun) {})); err != nil {
		t.Fatalf("the runs as they are: %v", err)
	}
	for name, edit := range map[string]func(map[string]lorHostedRun){
		"a third run":        func(m map[string]lorHostedRun) { m["1"] = m["52894598008"] },
		"a run that is gone": func(m map[string]lorHostedRun) { delete(m, "52894598008") },
		"a second attempt":   change(func(h *lorHostedRun) { h.Attempt = 2 }),
		"a failed job":       change(func(h *lorHostedRun) { h.Jobs[0].Conclusion = "failure" }),
		"another head":       change(func(h *lorHostedRun) { h.HeadSha = b.b }),
	} {
		if b.hosted(runs(edit)) == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

// TestFdrRefusesAWeakerChange breaks the merged change in one place at a time.
func TestFdrRefusesAWeakerChange(t *testing.T) {
	at := func(path string) (string, string) {
		return fdrSource(t, fdrSquash+"^", path), fdrSource(t, fdrSquash, path)
	}
	laneB, laneX := at(fdrLane)
	humanB, humanX := at(fdrHuman)
	sessionB, sessionX := at(fdrSession)
	form := fdrSource(t, fdrSquash, fdrForm)
	if err := errors.Join(fdrKept(fdrLane, laneB, laneX), fdrKept(fdrHuman, humanB, humanX), fdrOnlyAttribute(sessionB, sessionX), fdrPress(humanX, form)); err != nil {
		t.Fatalf("the change as it is: %v", err)
	}
	edit := func(src, old, now string) string {
		t.Helper()
		if !strings.Contains(src, old) {
			t.Fatalf("%q is not in the file", old)
		}
		return strings.Replace(src, old, now, 1)
	}
	const wait = `drive.awaitTrue(t, 30*time.Second, "the next preview page"`
	for name, err := range map[string]error{
		"a dropped assertion":       fdrKept(fdrLane, laneB, edit(laneX, `t.Errorf("uploads authorised by the click: `, `t.Logf("uploads authorised by the click: `)),
		"a longer wait":             fdrKept(fdrHuman, humanB, edit(humanX, wait, strings.Replace(wait, "30", "90", 1))),
		"another product edit":      fdrOnlyAttribute(sessionB, edit(sessionX, `data-size="small"`, `data-size="large"`)),
		"the attribute elsewhere":   fdrOnlyAttribute(sessionB, edit(sessionB, `id="feedback-open"`, `id="feedback-open"`+fdrAttribute)),
		"the old click":             fdrPress(edit(humanX, `b.Click("#feedback-attach")`, `b.Click("#feedback-open")`), form),
		"a press of an open form":   fdrPress(humanX, edit(form, "  if (form.matches(':popover-open')) return true;\n", "")),
		"a press before the look":   fdrPress(humanX, edit(edit(form, "  b.click();\n", ""), "  if (form.matches", "  b.click();\n  if (form.matches")),
		"another wait for the form": fdrPress(edit(humanX, "awaitTrue(t, 30*time.Second, \"opening", "awaitTrue(t, 60*time.Second, \"opening"), form),
	} {
		if err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	if fdrSkips.FindString("+\tt.Skipf(\"no browser\")\n") == "" || fdrSkips.FindString("+\ttime.Sleep(1)\n") == "" || fdrLimits.FindString("-const limit = 30 * time.Second\n") == "" {
		t.Error("a skip, a sleep or a changed limit is not found")
	}
}

// TestFdrRefusesALostForm changes one line at a time of what a passing run logs.
func TestFdrRefusesALostForm(t *testing.T) {
	const at, form = "    lane_notices_test.go:1: ", "{Open:true Text:lane feedback Attach:true Digest:"
	log := at + "feedback form served: hx-preserve=true\n" +
		at + "FDR " + fdrText + ": " + form + " Count: Sent:}\n" +
		at + "FDR previewed: " + form + "sha256:ab Count:7 Sent:false}\n" +
		at + "FDR " + fdrPreview + ": " + form + "sha256:ab Count:7 Sent:false}\n" +
		at + "FDR endpoint got POST /session-upload\n" +
		at + "FDR " + fdrHeld + ": " + form + "sha256:ab Count: Sent:false}\n" +
		at + "FDR endpoint answers\n" +
		at + "FDR " + fdrResult + ": " + form + "sha256:ab Count: Sent:true}\n" +
		at + "FDR sends [\"mouse\"]\n--- PASS: " + fdrTest + " (7.91s)\n"
	judge := func(out string) error {
		s := fdrRead(out)
		return errors.Join(s.passed(mcrRun{out: out}), s.kept(), s.previewKept(), s.sentOnce(), s.resultKept())
	}
	if err := judge(log); err != nil {
		t.Fatalf("a passing run: %v", err)
	}
	for name, c := range map[string][2]string{
		"a host without the attribute": {"hx-preserve=true", "hx-preserve=none"},
		"a closed form":                {fdrHeld + ": {Open:true", fdrHeld + ": {Open:false"},
		"a lost text":                  {fdrText + ": {Open:true Text:lane feedback", fdrText + ": {Open:true Text:"},
		"another record count":         {fdrPreview + ": " + form + "sha256:ab Count:7", fdrPreview + ": " + form + "sha256:ab Count:8"},
		"a lost result":                {"sha256:ab Count: Sent:true", " Count: Sent:"},
		"a second upload":              {"FDR endpoint answers\n", "FDR endpoint answers\n" + at + "FDR endpoint got POST /session-upload\n"},
		"an upload answered early":     {"/session-upload\n", "/session-upload\n" + at + "FDR endpoint answers\n"},
		"a click by script":            {`["mouse"]`, `[false]`},
		"a second click":               {`["mouse"]`, `["mouse","mouse"]`},
		"a skip":                       {"--- PASS", "--- SKIP"},
	} {
		if broken := strings.Replace(log, c[0], c[1], 1); broken == log || judge(broken) == nil {
			t.Errorf("%s: accepted, or not made", name)
		}
	}
}

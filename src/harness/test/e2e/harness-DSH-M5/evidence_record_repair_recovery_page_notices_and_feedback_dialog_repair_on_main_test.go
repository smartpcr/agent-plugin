//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cucumber/godog"
)

// Stage 22.16 (P-266, P-267, P-270, P-271): the e2e suite of the page notices and the feedback dialog.
// Scenarios 1 and 2 judge the browser lane's artifacts and the PR's block, read live
// (P-87 (3)), with git, and scenario 3 the review of the sign-in files. Scenarios 4 to 9 run the stage's browser tests in clean checkouts and
// read each check a step names in the source of the test that ran. Scenario 9 does so at R270,
// Stage 22.19's squash commit, the others at X.
// The runs of all scenarios start with the first step that needs a checkout or the PR, so that
// the suite can fit go test's default timeout. Helpers: mcr, pts, sab, osg, tcr (stages 22.1,
// 22.4, 22.5 and others).

const (
	pnfName   = "evidence_record_repair_recovery_page_notices_and_feedback_dialog_repair_on_main"
	pnfBranch = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-page-notices-and-feedback-dialog-repair-on-main"

	// The PR is merged, so these are fixed; the proof scenario holds them to what gh reports.
	pnfPR   = 1026
	pnfHead = "54f930e5adfedd39dd7b94696516e622d6356327" // X, and the block's proof commit C

	pnfSquash = "a6f9bc4e8f1b4208e7b5a4492f734686b1c9d32c" // R266
	// Its squash commit is R270 (P-270 (1)).
	pnfClickBranch = "ws/harness-DSH-M5/phase-evidence-record-repair-recovery-stage-browser-lane-open-in-click-repair-on-main"

	pnfModule    = "github.com/smartpcr/agent-plugin/src/harness/"
	pnfWeb       = "internal/testkit/web"
	pnfScenarios = "src/harness/internal/testkit/scenarios"
	pnfShell     = "src/harness/internal/ui/shell"
	pnfLaneFile  = ".github/workflows/harness-browser-lane.yml"
	pnfChrome    = "/home/dsh/.cache/dsh-e2e/chrome-for-testing/158.0.8127.88/linux64/chrome" // P-237 (2)

	pnfReload  = "TestReloadPromptAfterAnotherRelease"
	pnfSignIn  = "TestLaneSignInNotice"
	pnfDialog  = "TestLaneFeedbackDialogFitsItsWindow"
	pnfPrompt  = "TestEveryPromptReachesTheModel"
	pnfOpenIn  = "TestLaneOpenInAndCreatePlugin"
	pnfOffice  = "TestLaneS48OfficePreview"
	pnfPrompts = "prompts: 200 sessions, 400 turns, 0 failed turns"
	pnfNoMouse = "feedback dialog: Send is not reachable by mouse"
	pnfWaited  = "waited 1m0s for the operator's application in the panel"

	pnfElapsed = 480 // P-267 (3)
)

var (
	pnfLong = []string{"TestLaneBrowserCDPConformance", "TestLaneBrowserCDPHostKill", "TestLaneBrowserCDPPipeAndDownload", "TestLaneS48LongSessions", "TestLaneS48ReasoningStream"}
	pnf     *pnfSuite
)

// ---- the live runs ----

type pnfJob struct {
	runs []mcrRun // the last is the result; those before it had no Chrome
	err  error
	at   time.Time
	took time.Duration
	done chan struct{}
}

var (
	pnfLogLine = regexp.MustCompile(`(?m)^\s*\w+\.go:\d+: (.*)$`)
	pnfNoStart = regexp.MustCompile(`^(?:browser\.Require|scenario: starting Chromium|web): browser/start-timeout: `)
	// What the kit logs in every lane run, or in every failed one.
	pnfKitLog = regexp.MustCompile(`^(?:lane dsh: .* sha256=[0-9a-f]{64}$|scenario report .*: \{"kind":"scenario",|web: the run's evidence is in )`)
	// The model's recording is unused when no page opened.
	pnfUnused = regexp.MustCompile(`^web: tripwire UnusedRecordings fired \d+ time\(s\):$`)
)

// pnfNoChrome: the run failed only because Chrome did not start within its 10 s, which a
// loaded machine can pass. Such a run never reached the page. Any line that is not known to
// come with that is another failure.
func pnfNoChrome(r mcrRun) bool {
	starts, last := 0, ""
	for _, m := range pnfLogLine.FindAllStringSubmatch(r.out, -1) {
		l := strings.TrimSpace(m[1])
		switch {
		case pnfNoStart.MatchString(l):
			starts++
		case pnfUnused.MatchString(l) && pnfNoStart.MatchString(last), pnfKitLog.MatchString(l):
		default:
			return false
		}
		last = l
	}
	return r.code != 0 && starts > 0 && !strings.Contains(r.out, "panic:") && !strings.Contains(r.out, "test timed out")
}

type pnfSuite struct {
	*mcrSuite
	began time.Time
	jobs  map[string]*pnfJob
	last  string // the run started last
	alone bool   // each run waits for the one before it
	lanes map[int64]map[string]pnfLane
	block *pnfBlock
	click *pnfClick
	posts []pnfPost
}

// start runs do in the background, once for each name. As P-89 has it for the lane and Stage
// 7.4's suite for this machine, a run in which Chrome did not start is made again, at most
// three times in all, and wait prints each. Any other failure is the result. It waits for the
// runs in after, whatever their result, and with s.alone for the one started before it.
func (s *pnfSuite) start(name string, do func() (mcrRun, error), after ...string) {
	if s.jobs[name] != nil {
		return
	}
	j := &pnfJob{done: make(chan struct{})}
	s.jobs[name] = j
	s.t.Cleanup(func() { <-j.done }) // before the checkout's own cleanup
	if s.alone {
		after = append(after, s.last)
	}
	s.last = name
	var before []*pnfJob
	for _, a := range after {
		before = append(before, s.jobs[a])
	}
	go func() {
		defer close(j.done)
		for _, b := range before {
			if b != nil {
				<-b.done
			}
		}
		j.at = time.Now()
		for len(j.runs) < 3 {
			var r mcrRun
			r, j.err = do()
			if j.runs = append(j.runs, r); j.err != nil || !pnfNoChrome(r) {
				break
			}
		}
		j.took = time.Since(j.at)
	}()
}

var pnfSaid = regexp.MustCompile(`^\s*--- |^ok\s|^FAIL|^panic:|: prompts: |: window \d+x|browser/start-timeout`)

func (s *pnfSuite) wait(name string) (mcrRun, error) {
	j := s.jobs[name]
	<-j.done
	for i, r := range j.runs {
		fmt.Printf("    $ %s\n", r.line)
		for _, l := range ptsLines(r) {
			if pnfSaid.MatchString(l) {
				fmt.Printf("    | %s\n", l)
			}
		}
		fmt.Printf("    | attempt %d: exit %d\n", i+1, r.code)
	}
	fmt.Printf("    | %.0f s in all, from second %.0f of the suite\n", j.took.Seconds(), j.at.Sub(s.began).Seconds())
	return j.runs[len(j.runs)-1], j.err
}

// scenarioTest runs one test of the module in the checkout dir, with the lane's core limit.
func (s *pnfSuite) scenarioTest(dir, test, pkg string, count int, env ...string) func() (mcrRun, error) {
	args := []string{"-C", "src/harness", "test", "-tags", "scenario", "-count=" + strconv.Itoa(count), "-timeout", "30m", "-v", "-run", "^" + test + "$", "./" + pkg}
	if count > 1 {
		args = append(args, "-failfast") // the passes after a failure would prove nothing
	}
	return s.goTest(dir, args, env...)
}

func (s *pnfSuite) goTest(dir string, args []string, env ...string) func() (mcrRun, error) {
	return func() (mcrRun, error) {
		code, out, eout, err := tcrGo(30*time.Minute, dir, ldrGoEnv(env...), args...)
		return mcrRun{line: strings.Join(append(slices.Clone(env), "GOWORK=off go "+strings.Join(args, " ")), " "), out: out + eout, code: code}, err
	}
}

func (s *pnfSuite) promptRun(dir string) {
	s.start(pnfPrompt, s.scenarioTest(dir, pnfPrompt, "internal/testkit/scenarios", 1, "DSH_SCENARIO_PROMPT_SESSIONS=200"))
}

func (s *pnfSuite) openInRun(dir string, after ...string) {
	s.start(pnfOpenIn, s.scenarioTest(dir, pnfOpenIn, pnfWeb, 20, "DSH_TEST_RECONNECT_SCALE=0.05"), after...)
}

func (s *pnfSuite) laneRunOf(dir, test string, after ...string) {
	s.start(test, s.scenarioTest(dir, test, pnfWeb, 1), after...)
}

// listRun lists the TestLane tests at sha, in its checkout dir.
func (s *pnfSuite) listRun(dir, sha string, after ...string) {
	s.start("list "+sha, s.goTest(dir, []string{"-C", "src/harness", "test", "-tags", "scenario", "-list", "^TestLane", "./" + pnfWeb + "/..."}), after...)
}

// haveHead has X in this clone: the squash merge leaves it off main.
func (s *pnfSuite) haveHead() error {
	has, err := s.run(s.root, nil, "git", "cat-file", "-e", pnfHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", pnfPR))
	}
	return err
}

func (s *pnfSuite) checkout(sha string) (string, error) {
	if runtime.GOOS != "windows" {
		return "", fmt.Errorf("fail (preflight: service:windows-host): this scenario runs on the Windows lane host, this is %s", runtime.GOOS)
	}
	if err := s.haveHead(); err != nil {
		return "", err
	}
	return (&ptsWorld{s: s.mcrSuite}).checkout(sha)
}

// pnfClick is Stage 22.19's merged PR; its merge commit is R270.
type pnfClick struct {
	Number           int
	HeadRefOid, Body string
	MergeCommit      struct{ Oid string }
}

func pnfMerged(list string) (*pnfClick, error) {
	var prs []pnfClick
	if err := pnfJSON(list, &prs); err != nil {
		return nil, fmt.Errorf("gh pr list: %w", err)
	}
	if len(prs) != 1 || len(prs[0].MergeCommit.Oid) != 40 {
		return nil, fmt.Errorf("fail (dependency: R270): %d merged PRs of %s, want one with its merge commit; Stage 22.19 has to be on main first (P-270 (7))", len(prs), pnfClickBranch)
	}
	return &prs[0], nil
}

// clicked finds R270 on GitHub and has it and its PR's head in this clone.
func (s *pnfSuite) clicked() (*pnfClick, error) {
	if s.click != nil {
		return s.click, nil
	}
	out, err := s.gh("pr", "list", "--repo", mcrSlug, "--state", "merged", "--head", pnfClickBranch, "--json", "number,headRefOid,mergeCommit,body")
	if err != nil {
		return nil, err
	}
	c, err := pnfMerged(out)
	if err != nil {
		return nil, err
	}
	if _, err = s.git("fetch", "--quiet", "--no-tags", "origin", "main:refs/remotes/origin/main", fmt.Sprintf("refs/pull/%d/head", c.Number)); err != nil {
		return nil, err
	}
	if _, err = s.git("merge-base", "--is-ancestor", c.MergeCommit.Oid, "origin/main"); err != nil {
		return nil, fmt.Errorf("R270 is not on origin/main: %w", err)
	}
	fmt.Printf("    | R270 is %s, the squash commit of #%d\n", c.MergeCommit.Oid, c.Number)
	s.click = c
	return c, nil
}

// wslReload checks X out in the distribution and runs the reload test there. It prints
// nothing: it runs beside other steps.
func (s *pnfSuite) wslReload() (mcrRun, error) {
	line := "DSH_BROWSER=" + pnfChrome + " GOWORK=off go -C src/harness test -tags scenario -count=1 -timeout 30m -v -run '^" + pnfReload + "$' ./internal/ui/shell"
	wsl := func(script string, args ...string) (mcrRun, error) {
		limit, err := tcrLimit(30*time.Minute, tcrEnd, time.Now())
		if err != nil {
			return mcrRun{line: line}, err
		}
		// timeout ends the script inside the distribution, where killing wsl.exe would not.
		argv := append([]string{"-d", dbcDistro, "-e", "timeout", "-k", "10", strconv.Itoa(int(limit.Seconds())), "bash", "-c", script, "_"}, args...)
		code, out, eout, err := ldrExec(limit+20*time.Second, s.root, os.Environ(), "wsl.exe", argv...)
		return mcrRun{line: line, out: out + eout, code: code}, err
	}
	const missing = "fail (preflight: service:linux-wsl): %w"
	common, err := exec.Command("git", "-C", s.root, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return mcrRun{line: line}, err
	}
	r, err := wsl(sabSetup, strings.TrimSpace(string(common)), pnfHead)
	if err = errors.Join(err, ptsZero(r)); err != nil {
		return r, fmt.Errorf(missing, err)
	}
	var dir, gobin string
	for _, l := range ptsLines(r) {
		if v, ok := strings.CutPrefix(l, "dir="); ok {
			dir = v
		} else if v, ok := strings.CutPrefix(l, "go="); ok {
			gobin = v
		}
	}
	if !strings.Contains(dir, "/.cache/dsh-e2e/sab.") || gobin == "" {
		return r, fmt.Errorf("the checkout in %s printed no directory:\n%s", dbcDistro, r.out)
	}
	defer func() { _ = exec.Command("wsl.exe", "-d", dbcDistro, "-e", "rm", "-rf", dir).Run() }()
	return wsl(sabBudgetEnv+"export GOMAXPROCS=16\ntest -x "+pnfChrome+" || { echo 'no browser at "+pnfChrome+"'; exit 98; }\n"+line, dir+"/r", "-p=16", gobin)
}

// ---- the judges of a run ----

// pnfTook is the seconds of a subtest's PASS line.
func pnfTook(r mcrRun, subtest string) (float64, error) {
	m := regexp.MustCompile(`(?m)^\s+--- PASS: ` + regexp.QuoteMeta(subtest) + ` \((\d+\.\d+)s\)$`).FindStringSubmatch(r.out)
	if m == nil {
		return 0, fmt.Errorf("%s prints no pass of %s:\n%s", r.line, subtest, r.out)
	}
	return strconv.ParseFloat(m[1], 64)
}

// pnfReloaded: the case passed, over the 30 s in which the page must not reload itself.
func pnfReloaded(r mcrRun) error {
	const name = pnfReload + "/another_release"
	err := osgPasses(r, 1, name)
	if err == nil {
		var took float64
		if took, err = pnfTook(r, name); err == nil && took < 30 {
			err = fmt.Errorf("%s took %.2f s, under the 30 s it must watch the page", name, took)
		}
	}
	return err
}

func pnfPrompted(r mcrRun) error {
	if n := strings.Count(r.out, ": "+pnfPrompts+"\n"); n != 1 {
		return fmt.Errorf("%s exits %d and prints %q %d times, want once:\n%s", r.line, r.code, pnfPrompts, n, fsdTail(r.out, 30))
	}
	return osgPasses(r, 1, pnfPrompt)
}

// pnfBox is what the dialog test prints of its window.
type pnfBox struct {
	w, h, left, top, right, bottom, scroll, client int
	at                                             string
}

var pnfBoxRe = regexp.MustCompile(`window (\d+)x(\d+); dialog box left (-?\d+) top (-?\d+) right (-?\d+) bottom (-?\d+), scroll height (\d+), client height (\d+); at Send's centre \(-?\d+, -?\d+\): "(.*)"`)

func pnfBoxOf(text string) (b pnfBox, err error) {
	ms := pnfBoxRe.FindAllStringSubmatch(text, -1)
	if len(ms) != 1 {
		return b, fmt.Errorf("%d lines give the dialog's box, want one:\n%s", len(ms), text)
	}
	for i, to := range []*int{&b.w, &b.h, &b.left, &b.top, &b.right, &b.bottom, &b.scroll, &b.client} {
		if *to, err = strconv.Atoi(ms[0][i+1]); err != nil {
			return b, err
		}
	}
	b.at = ms[0][9]
	return b, nil
}

func (b pnfBox) inside() error {
	if b.w != 758 || b.h != 426 || b.left < 0 || b.top < 0 || b.right > b.w || b.bottom > b.h || b.left >= b.right || b.top >= b.bottom {
		return fmt.Errorf("the box %+v is not inside a window of 758 by 426 px", b)
	}
	return nil
}

func (b pnfBox) scrolls() error {
	if b.client <= 0 || b.scroll <= b.client {
		return fmt.Errorf("scroll height %d, client height %d: the preview does not overflow the dialog", b.scroll, b.client)
	}
	return nil
}

// ---- the source of the tests that ran ----

// pnfHolds: fn's body in src holds the parts in this order.
func pnfHolds(src, fn string, parts ...string) error {
	s, err := tcrParse(src)
	if err != nil {
		return err
	}
	fd, err := s.fn(fn)
	if err != nil {
		return err
	}
	body := s.text(fd.Body)
	for _, p := range parts {
		p = strings.Join(strings.Fields(p), " ") // as text joins the source
		i := strings.Index(body, p)
		if i < 0 {
			return fmt.Errorf("%s does not hold, after the checks before it:\n%s", fn, p)
		}
		body = body[i+len(p):]
	}
	return nil
}

// pnfOpened: before each of its two redraws of the session panel fn opens the panel by one wait
// whose expression presses the toggle itself. A click that finds the toggle first and presses it
// in a later call loses it to a redraw of the header in between.
func pnfOpened(src string) error {
	s, err := tcrParse(src)
	if err != nil {
		return err
	}
	fd, err := s.fn(pnfOpenIn)
	if err != nil {
		return err
	}
	body := s.text(fd.Body)
	if strings.Contains(body, `Click("#session-panel-toggle")`) {
		return fmt.Errorf("%s still finds #session-panel-toggle and clicks it in a later call", pnfOpenIn)
	}
	parts := strings.Split(body, `r.redraw(t, "#session-panel")`)
	if len(parts) != 3 {
		return fmt.Errorf("%s redraws the session panel %d times, want 2", pnfOpenIn, len(parts)-1)
	}
	for i, p := range parts[:2] {
		at := strings.LastIndex(p, "r.open(t)")
		if at < 0 {
			return fmt.Errorf("%s opens no page before redraw %d", pnfOpenIn, i+1)
		}
		p = p[at:]
		if strings.Count(p, "r.waitFor(t, ") != 1 || !strings.Contains(p, "panelOpen") || !strings.Contains(p, "matches(':popover-open')") {
			return fmt.Errorf("%s does not open the panel by one wait before redraw %d:\n%s", pnfOpenIn, i+1, p)
		}
	}
	return nil
}

// pnfCheck is what the source of a test that ran must hold for a step to be true of it.
// Without a sha the test ran at R270.
type pnfCheck struct {
	step, sha, file, fn string
	parts               []string
}

const (
	pnfState   = pnfShell + "/state_browser_test.go"
	pnfNotices = "src/harness/" + pnfWeb + "/lane_notices_test.go"
	pnfOpenSrc = "src/harness/" + pnfWeb + "/lane_open_in_test.go"

	pnfMarks    = `that case sets a mark on the page, serves "r2" at the address of "r1", and finds the page live with "#release-notice" shown`
	pnfAtCentre = "it prints an element at Send's centre, which the test finds to be the button or inside it"
	pnfCuts     = "the test cuts the page's streams before each of its three waits inside the session panel and the row menu"
	pnfLimit    = "the test fails a turn that has no model request within 20 s of its click"
)

var pnfChecks = []pnfCheck{
	{pnfMarks, pnfHead, pnfState, "restart", []string{"addr := srv.Listener.Addr().String()", "f.stop()", "serveRelease(t, addr, release)"}},
	{pnfMarks, pnfHead, pnfState, pnfReload, []string{`t.Run("another release"`, `serveRelease(t, "", "r1")`, "window.__mark = true",
		`restart(t, srv, f, "r2")`, "holds(b, `!`+releaseHidden+` && document.getElementById('ui-state').dataset.state === 'live'`)"}},
	{`it finds the mark still set after 30 s, and after a click on "#release-reload" the mark gone and "#ui-state[data-release]" at "r2"`, pnfHead, pnfState, pnfReload, []string{
		`restart(t, srv, f, "r2")`, "broke(t, 30*time.Second, func() bool { return !eval[bool](t, b, `window.__mark === true`) })",
		"if !eval[bool](t, b, `window.__mark === true && !`+releaseHidden) { t.Fatal(", `b.Click("#release-reload")`,
		"holds(b, `window.__mark === undefined && document.getElementById('ui-state').dataset.release === 'r2' && `+releaseHidden)"}},
	{`each of them waits for a redrawn notices region and then finds "#release-notice" hidden`, pnfHead, pnfState, pnfReload, []string{
		`{"same release", "r1", "r1"}`, `{"page release unknown", "", "r2"}`, `{"host release unknown", "r1", ""}`,
		"document.getElementById('release-notice').__old = true", "restart(t, srv, f, c.host)", "holds(b, `!document.getElementById('release-notice').__old && ",
		"if !eval[bool](t, b, releaseHidden+` && document.getElementById('release-notice').dataset.release === '`+c.host+`'`) { t.Errorf("}},

	{`it finds one notice with its time and the "sign out everything" action in each open tab of the first profile, and none on the second profile's page`, pnfHead, pnfNotices, pnfSignIn, []string{
		`scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile-B")`, `"first": r, "second": tab2, "third": tab3`,
		"signInNotices+`.length === 1`", "!isNaN(Date.parse(n.querySelector('time').dateTime))", `form[hx-post="/auth/revoke-all"] button[type=submit]`,
		"scenario.Eval[int](other.b, signInNotices+`.length`); err != nil || n != 0 { t.Errorf("}},
	{"it finds no launch token, peer id or browser label in the notice", pnfHead, pnfNotices, pnfSignIn, []string{
		"signInNotices+`[0].outerHTML`", `[]string{u.Query().Get("token"), "Chrome", "peer"}`, "if strings.Contains(html, secret) { t.Errorf("}},
	{"it finds the notice after a reconnect, and gone only from the tab where it is dismissed", pnfHead, pnfNotices, pnfSignIn, []string{
		"r.proxy.Cut() == 0", "!document.getElementById('release-notice').__old && `+streamLive+` && `+signInNotices+`.length === 1`",
		"[data-notice-dismiss]", "r.waitFor(t, \"the dismissed notice gone\", signInNotices+`.length === 0`)", "scenario.Eval[int](b2, signInNotices+`.length`); err != nil || n != 1 { t.Errorf("}},
	{`it finds one post to "/auth/revoke-all" with the page's form token, after which both profiles are answered 401`, pnfHead, pnfNotices, pnfSignIn, []string{
		`n.querySelector('input[name="_token"]').value === pageToken`, `form button[type=submit]`,
		"first() != http.StatusUnauthorized || second() != http.StatusUnauthorized", `"/auth/revoke-all"`, "if posts != 1 { t.Errorf("}},

	{pnfAtCentre, pnfHead, pnfNotices, pnfDialog, []string{"scenario.Eval[string](r.b, dialogProbe)", "if !at.InsideView || !at.OnSend { t.Fatalf("}},
	{"it clicks Send with the mouse and finds exactly one upload authorised", pnfHead, pnfNotices, pnfDialog, []string{
		"if n := len(uploads); n != 0 { t.Fatalf(", "r.b.Click(feedbackSend)", `"/feedback/upload"`, "if len(posts) != 1 || posts[0][0] != '2' { t.Errorf("}},

	{pnfLimit, pnfHead, pnfScenarios + "/prompt_ready_test.go", pnfPrompt, []string{
		"from := asked.Load()", "drive.prompt(t, prompt)", "if !within(t, promptWithin, func() bool { return asked.Load() > from }) { failed++ t.Errorf("}},

	{pnfCuts, "", pnfOpenSrc, "laneRun.redraw", []string{"r.proxy.Cut() > 0", "r.waitFor(t, "}},
	{pnfCuts, "", pnfOpenSrc, pnfOpenIn, []string{`r.redraw(t, "#session-panel")`, `r.waitFor(t, "the operator's application in the panel"`,
		`r.redraw(t, ".nav-row .nav-menu")`, `r.waitFor(t, "the application in the sidebar row's actions"`, `r.redraw(t, "#session-panel")`, `r.waitFor(t, "\"Create your plugin\" in the panel"`}},
	{"it looks for the application's button in the panel, the row menu and the file browser", "", pnfOpenSrc, pnfOpenIn, []string{
		`#session-panel [data-app="lane-app"] button`, `.nav-openin [data-app="lane-app"] button`, `#fb-openin [data-app="lane-app"] button`}},
	{`it presses "Create your plugin" only while that is the element at its own centre, and waits for the new session, its draft and the creator preset`, "", pnfOpenSrc, pnfOpenIn, []string{
		`form[data-route="plugins.create"] button`, "!b.contains(document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2))) return false;",
		"b.click();", `r.waitFor(t, "the new session with its draft"`, "startsWith('Create a plugin that')", `r.waitFor(t, "the creator preset on the new session"`}},
}

// checks holds the tests that ran to what the step says of them.
func (s *pnfSuite) checks(step string) error {
	n := 0
	for _, c := range pnfChecks {
		if c.step != step {
			continue
		}
		n++
		sha := c.sha
		if sha == "" {
			r, err := s.clicked()
			if err != nil {
				return err
			}
			sha = r.MergeCommit.Oid
		}
		src, err := s.git("show", sha+":"+c.file)
		if err == nil {
			err = pnfHolds(src, c.fn, c.parts...)
		}
		if err != nil {
			return err
		}
	}
	if n == 0 {
		return fmt.Errorf("no check is written for %q", step)
	}
	return nil
}

// pnfClicks counts the clicks on Send in src and refuses one with no tcComposerReady wait
// between it and the click before it, or the start of its function.
func pnfClicks(name, src string) (int, error) {
	s, err := tcrParse(src)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, d := range s.file.Decls {
		var clicks, waits []token.Pos
		ast.Inspect(d, func(node ast.Node) bool {
			switch v := node.(type) {
			case *ast.BasicLit:
				if v.Kind == token.STRING && strings.Contains(v.Value, "composer-send") && strings.Contains(v.Value, ".click(") {
					clicks = append(clicks, v.Pos())
				}
			case *ast.CallExpr:
				call := s.text(v.Fun)
				if strings.HasSuffix(call, ".Click") && len(v.Args) > 0 && strings.Contains(s.text(v.Args[0]), "#composer-send") {
					clicks = append(clicks, v.Pos())
				}
				if len(v.Args) > 0 && (call == "tcWait" || strings.HasSuffix(call, ".awaitTrue")) && strings.HasPrefix(s.text(v.Args[len(v.Args)-1]), "tcComposerReady") {
					waits = append(waits, v.Pos())
				}
			}
			return true
		})
		slices.Sort(clicks)
		from := d.Pos()
		for _, c := range clicks {
			if !slices.ContainsFunc(waits, func(w token.Pos) bool { return w > from && w < c }) {
				errs = append(errs, fmt.Errorf("%s:%d: Send is clicked without a tcComposerReady wait before it", name, s.fset.Position(c).Line))
			}
			from = c
			n++
		}
	}
	return n, errors.Join(errs...)
}

func (s *pnfSuite) clicks(grep string) error {
	files := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(grep), "\n") {
		if f := strings.SplitN(l, ":", 3); len(f) == 3 {
			files[f[1]] = true
		}
	}
	total := 0
	var errs []error
	for f := range files {
		src, err := s.git("show", pnfHead+":"+f)
		if err != nil {
			return err
		}
		n, err := pnfClicks(f, src)
		total, errs = total+n, append(errs, err)
	}
	fmt.Printf("    | %d clicks in %d files\n", total, len(files))
	if total == 0 {
		errs = append(errs, errors.New("no click on Send was found, so nothing was checked"))
	}
	return errors.Join(errs...)
}

// ---- the browser lane ----

type pnfEvent struct {
	Action, Package, Test, Output string
	Elapsed                       float64
}

// pnfLane is what a lane.json says of its packages and its TestLane tests.
type pnfLane struct {
	packages map[string][]pnfEvent // the pass, fail and skip events with no test
	tests    map[string][]string   // "<package> <test>" to its actions
	failed   []string
	timedOut bool
}

func pnfRead(text string) (pnfLane, error) {
	l := pnfLane{packages: map[string][]pnfEvent{}, tests: map[string][]string{}}
	for i, line := range fsdLines(strings.TrimSpace(text)) {
		var ev pnfEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return l, fmt.Errorf("lane.json line %d is no test event: %v", i+1, err)
		}
		l.timedOut = l.timedOut || strings.Contains(ev.Output, "test timed out")
		pkg := strings.TrimPrefix(ev.Package, pnfModule)
		if ev.Action == "fail" {
			l.failed = append(l.failed, pkg+" "+ev.Test)
		}
		if !slices.Contains([]string{"pass", "fail", "skip"}, ev.Action) {
			continue
		}
		if ev.Test == "" {
			l.packages[pkg] = append(l.packages[pkg], ev)
		} else {
			l.tests[pkg+" "+ev.Test] = append(l.tests[pkg+" "+ev.Test], ev.Action)
		}
	}
	return l, nil
}

func (l pnfLane) green(packages []string) error {
	if len(l.failed) != 0 || l.timedOut {
		return fmt.Errorf("fail events: %q, a test timeout: %t", l.failed, l.timedOut)
	}
	for _, p := range packages {
		if ev := l.packages[p]; len(ev) != 1 || ev[0].Action != "pass" {
			return fmt.Errorf("package %s has the events %+v, want one pass", p, ev)
		}
	}
	return nil
}

func (l pnfLane) within(packages []string, limit float64) error {
	for _, p := range packages {
		for _, ev := range l.packages[p] {
			fmt.Printf("    | %s: %.3f s\n", p, ev.Elapsed)
			if ev.Elapsed <= 0 || ev.Elapsed > limit {
				return fmt.Errorf("package %s took %.3f s, want at most %.0f", p, ev.Elapsed, limit)
			}
		}
	}
	return nil
}

func (l pnfLane) passed(pkg string, tests ...string) error {
	for _, t := range tests {
		if got := l.tests[pkg+" "+t]; !slices.Equal(got, []string{"pass"}) {
			return fmt.Errorf("%s of %s has the events %q, want one pass", t, pkg, got)
		}
	}
	return nil
}

// laneOf reads the lane.json of both jobs of a run, by artifact name.
func (s *pnfSuite) laneOf(run int64) (map[string]pnfLane, error) {
	if l := s.lanes[run]; l != nil {
		return l, nil
	}
	id := strconv.FormatInt(run, 10)
	raw, err := s.gh("api", "repos/"+mcrSlug+"/actions/runs/"+id+"/artifacts?per_page=100")
	if err != nil {
		return nil, err
	}
	var arts struct{ Artifacts []blrArtifact }
	if err := pnfJSON(raw, &arts); err != nil {
		return nil, err
	}
	lanes := map[string]pnfLane{}
	for _, name := range blrImages {
		i := slices.IndexFunc(arts.Artifacts, func(a blrArtifact) bool { return a.Name == name })
		if i < 0 || arts.Artifacts[i].Expired {
			return nil, fmt.Errorf("run %s has no artifact %s, or it expired, so its lane.json cannot be read", id, name)
		}
		dir := s.t.TempDir()
		if _, err := s.gh("run", "download", id, "--repo", mcrSlug, "--name", name, "--dir", dir); err != nil {
			return nil, err
		}
		b, err := os.ReadFile(filepath.Join(dir, "lane.json"))
		if err != nil {
			return nil, err
		}
		if lanes[name], err = pnfRead(string(b)); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	s.lanes[run] = lanes
	return lanes, nil
}

// pnfListed reads go test -list: the package of each TestLane test, one that is listed once.
func pnfListed(out string) (map[string]string, error) {
	of, names := map[string]string{}, []string{}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "TestLane") {
			names = append(names, l)
		} else if f := strings.Fields(l); len(f) > 1 && f[0] == "ok" {
			for _, n := range names {
				if p, twice := of[n]; twice {
					return nil, fmt.Errorf("%s is listed for %s and for %s", n, p, f[1])
				}
				of[n] = strings.TrimPrefix(f[1], pnfModule)
			}
			names = nil
		}
	}
	if len(names) != 0 || len(of) == 0 {
		return nil, fmt.Errorf("the list gives %d tests with a package and leaves %q without one:\n%s", len(of), names, out)
	}
	return of, nil
}

type pnfJobs struct {
	HeadSha, Status, Conclusion, WorkflowName string
	Jobs                                      []struct{ Name, Conclusion string }
}

// green: a finished run of the browser lane on head with both of its jobs a success.
func (v pnfJobs) green(head string) error {
	ok := map[string]bool{}
	for _, j := range v.Jobs {
		ok[j.Name] = j.Conclusion == "success"
	}
	for name := range blrImages {
		if v.HeadSha != head || v.Status != "completed" || v.Conclusion != "success" || !ok[name] {
			return fmt.Errorf("the run is %+v, want both jobs of %s a success on %s", v, name, head)
		}
	}
	return nil
}

func (s *pnfSuite) runView(run int64) (v pnfJobs, err error) {
	out, err := s.gh("run", "view", strconv.FormatInt(run, 10), "--repo", mcrSlug, "--json", "headSha,status,conclusion,workflowName,jobs")
	if err == nil {
		err = pnfJSON(out, &v)
	}
	return v, err
}

// ---- the block ----

type pnfBlock struct {
	c, base     string
	run         int64
	lane, local string // its sections on the lane run and on the local proof
}

var (
	pnfCLine = regexp.MustCompile("(?m)^- \\*\\*C: `([0-9a-f]{40})`\\*\\*")
	pnfBLine = regexp.MustCompile("(?m)^- \\*\\*B: `([0-9a-f]{40})`\\*\\*")
	pnfRunNo = regexp.MustCompile(`: run \*\*(\d+)\*\*, event `)
	pnfMove  = regexp.MustCompile("(?m)^- Move (\\d) \\(`(\\w+)`\\): `not needed \\(run (\\d+)\\)`\\.$")
)

// pnfParse reads the block's head and the two sections on C. Later sections quote the same
// commands for replaced proof commits.
func pnfParse(desc string) (*pnfBlock, error) {
	const head, lane, local = "### Page repairs (P-266)", "#### Browser lane run on C (P-267 (3))", "#### Local proof on C"
	text, seen := map[string]string{}, map[string]int{}
	at, fence := "", false
	for _, l := range strings.Split(desc, "\n") {
		if strings.HasPrefix(l, "```") {
			fence = !fence
		} else if !fence && strings.HasPrefix(l, "#") {
			at = l
			seen[l]++
		}
		text[at] += l + "\n"
	}
	b := &pnfBlock{lane: text[lane], local: text[local]}
	c, base, run := pnfCLine.FindAllStringSubmatch(text[head], -1), pnfBLine.FindAllStringSubmatch(text[head], -1), pnfRunNo.FindAllStringSubmatch(b.lane, -1)
	if fence || seen[head] != 1 || seen[lane] != 1 || seen[local] != 1 || len(c) != 1 || len(base) != 1 || len(run) != 1 {
		return nil, fmt.Errorf("the PR has %d, %d and %d of the block's headings and %d C, %d B and %d run lines, want one of each; open fence: %t",
			seen[head], seen[lane], seen[local], len(c), len(base), len(run), fence)
	}
	b.c, b.base = c[0][1], base[0][1]
	var err error
	b.run, err = strconv.ParseInt(run[0][1], 10, 64)
	return b, err
}

func (b *pnfBlock) moves() error {
	var got []string
	for _, m := range pnfMove.FindAllStringSubmatch(b.lane, -1) {
		got = append(got, strings.Join(m[1:], " "))
	}
	id := strconv.FormatInt(b.run, 10)
	return sabSame("the block's moves", got, "1 lanecdp "+id, "2 lanefiles "+id, "3 lanework "+id)
}

// row finds the one row of the local proof whose first cell holds proof and holds its host,
// exit code and result.
func (b *pnfBlock) row(proof, host string, exit int, result ...string) error {
	var rows [][]string
	for _, l := range strings.Split(b.local, "\n") {
		if cells := strings.Split(strings.Trim(l, "| "), " | "); len(cells) == 4 && strings.Contains(cells[0], proof) {
			rows = append(rows, cells)
		}
	}
	if len(rows) != 1 {
		return fmt.Errorf("the local proof has %d rows with %q, want one", len(rows), proof)
	}
	c := rows[0]
	if !strings.HasPrefix(c[1], host) || c[2] != strconv.Itoa(exit) {
		return fmt.Errorf("the block quotes %q with exit code %s on %s, want %d on %s", proof, c[2], c[1], exit, host)
	}
	for _, r := range result {
		if !strings.Contains(c[3], r) {
			return fmt.Errorf("the block's result of %q does not hold %q: %s", proof, r, c[3])
		}
	}
	return nil
}

func (b *pnfBlock) seconds(lanes map[string]pnfLane) error {
	for job, name := range map[string]string{"ubuntu-latest": "browser-lane-linux", "windows-latest": "browser-lane-windows"} {
		web, long := lanes[name].packages[pnfWeb], lanes[name].packages[pnfWeb+"/lanelong"]
		if len(web) != 1 || len(long) != 1 {
			return fmt.Errorf("%s has no one event for each package", name)
		}
		want := fmt.Sprintf("\n| %s | 1 | `success` | %.3f s | %.3f s |", job, web[0].Elapsed, long[0].Elapsed)
		if strings.Count(b.lane, want) != 1 {
			return fmt.Errorf("the block has no row that starts with %q:\n%s", want, b.lane)
		}
	}
	return nil
}

// dialog is the quoted output of the dialog's run of a kind, repaired or baseline.
func (b *pnfBlock) dialog(kind string) string {
	_, rest, _ := strings.Cut(b.local, "\nDialog, *"+kind)
	_, rest, _ = strings.Cut(rest, "\n```\n")
	out, _, _ := strings.Cut(rest, "\n```\n")
	return out
}

func (b *pnfBlock) baseline() error {
	out := b.dialog("baseline (expected to fail)*:")
	box, err := pnfBoxOf(out)
	if err == nil && box.inside() == nil {
		err = fmt.Errorf("the baseline's box %+v is inside the window", box)
	}
	if err == nil && !regexp.MustCompile(`(?m)^\s*\w+\.go:\d+: `+pnfNoMouse).MatchString(out) {
		err = fmt.Errorf("the baseline quotes no error line with %q:\n%s", pnfNoMouse, out)
	}
	return errors.Join(err, b.row("the same command, with B's style sheet", "Windows", 1, "--- FAIL"))
}

var (
	pnfClickHead = regexp.MustCompile(`^(#+) .*Lane click repair \(P-270\)`)
	pnfClickC    = regexp.MustCompile("(?m)^- (?:\\*\\*)?C\\b.*?`([0-9a-f]{40})`")
	pnfClickRow  = regexp.MustCompile("(?m)^\\| (\\d+/\\d+) \\| C \\| plain \\| `" + pnfOpenIn + "` \\| (\\d+) \\| (\\d+) \\| (\\d+) \\|")
	pnfClickPass = regexp.MustCompile(`(?m)^\s*--- PASS: ` + pnfOpenIn + ` \(`)
)

// pnfClickProof reads that stage's proof commit C from its block. It holds the block's one row of
// plain runs of the Open in test at C, and that session's quoted command and output, to 20 passes.
func pnfClickProof(desc string) (string, error) {
	var text []string
	level, heads, fence := "", 0, false
	for _, l := range strings.Split(strings.ReplaceAll(desc, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, "```") {
			fence = !fence
		} else if m := pnfClickHead.FindStringSubmatch(l); !fence && m != nil {
			level = m[1]
			heads++
		} else if marks := len(l) - len(strings.TrimLeft(l, "#")); !fence && marks > 0 && marks <= len(level) {
			level = ""
		}
		if level != "" {
			text = append(text, l)
		}
	}
	block := strings.Join(text, "\n")
	cs, rows := pnfClickC.FindAllStringSubmatch(block, -1), pnfClickRow.FindAllStringSubmatch(block, -1)
	if fence || heads != 1 || len(cs) != 1 || len(rows) != 1 || !strings.Contains(block, "\n| # | Commit | Kind | Test | Exit | PASS | FAIL |") {
		return "", fmt.Errorf("the PR has %d Lane click repair (P-270) blocks with %d proof commits C and %d rows of plain runs of %s at C, want one of each; open fence: %t", heads, len(cs), len(rows), pnfOpenIn, fence)
	}
	sha, row := cs[0][1], rows[0]
	if got := row[2] + " " + row[3] + " " + row[4]; got != "0 20 0" {
		return "", fmt.Errorf("the block's exit code, passes and failures at C are %s, want 0 20 0", got)
	}
	if strings.Count(block, "\nC commit: "+sha+"; dirty files: 0\n") != 1 {
		return "", fmt.Errorf("the block does not say that its runs at C had a clean checkout of %s", sha)
	}
	head := "<summary>Session " + row[1] + ": C, plain</summary>\n\n```\n"
	_, out, _ := strings.Cut(block, head)
	out, _, _ = strings.Cut(out, "\n```\n")
	cmd, _, _ := strings.Cut(out, "\n")
	if strings.Count(block, head) != 1 || !strings.Contains(cmd, " -count=20 ") || !strings.HasSuffix(cmd, " -run ^"+pnfOpenIn+"$ ./"+pnfWeb) || strings.Contains(cmd, "-overlay") ||
		!strings.Contains(out, ", exit 0 at ") || len(pnfClickPass.FindAllString(out, -1)) != 20 || strings.Contains(out, "--- FAIL") {
		return "", fmt.Errorf("the block's session %s does not quote -count=20, exit 0 and 20 passes without a failure:\n%s", row[1], out)
	}
	return sha, nil
}

// ---- the review of the sign-in files (P-271) ----

var (
	pnfSignInFiles = []string{"src/harness/internal/host/auth/auth.go", "src/harness/internal/ui/product/signin.go", "src/harness/internal/ui/product/component.go"}

	pnfItem    = regexp.MustCompile(`^P-271 item \((\d+)\): (pass|fail)\b`)
	pnfRef     = regexp.MustCompile(`\bsrc/[\w./-]+:\d+\b|\bTest[A-Z]\w*`)
	pnfRefused = regexp.MustCompile(`^Reviewed head: ` + pnfHead + `; review refused: HTTP (4\d\d) \S`)
)

// pnfPost is a review of #1026, which has a state and a commit, or a conversation comment.
type pnfPost struct {
	ID        int64
	Body      string
	State     string
	CommitID  string    `json:"commit_id"`
	Submitted time.Time `json:"submitted_at"`
	Created   time.Time `json:"created_at"`
	Updated   time.Time `json:"updated_at"`
}

func (p pnfPost) lines() []string {
	return strings.Split(strings.ReplaceAll(p.Body, "\r\n", "\n"), "\n")
}

func (p pnfPost) at() time.Time {
	if p.State != "" {
		return p.Submitted
	}
	return p.Created
}

// pnfReviews are the posts whose first line is that of P-271 (2), the newest first.
func pnfReviews(posts []pnfPost) ([]pnfPost, error) {
	var own []pnfPost
	for _, p := range posts {
		if strings.TrimSpace(p.lines()[0]) == "P-271 review of "+pnfSquash {
			own = append(own, p)
		}
	}
	if len(own) == 0 {
		return nil, fmt.Errorf("#%d has no review and no comment that starts with \"P-271 review of %s\"", pnfPR, pnfSquash)
	}
	slices.SortStableFunc(own, func(a, b pnfPost) int { return b.at().Compare(a.at()) })
	return own, nil
}

func (p pnfPost) independent() error {
	if !strings.Contains(strings.ToLower(p.Body), "independent reviewer agent") {
		return errors.New("the review does not say that it is an independent reviewer agent's")
	}
	return nil
}

// items: one pass line for each item, each with evidence that has holds to be at R266.
func (p pnfPost) items(has func(ref string) error) error {
	seen, refs, at := map[string]int{}, map[string]int{}, ""
	for _, l := range p.lines() {
		if m := pnfItem.FindStringSubmatch(l); m != nil {
			at = m[1]
			if m[2] != "pass" {
				return fmt.Errorf("item (%s) is a %s", at, m[2])
			}
			seen[at]++
		}
		if at == "" {
			continue
		}
		for _, ref := range pnfRef.FindAllString(l, -1) {
			if err := has(ref); err != nil {
				return fmt.Errorf("item (%s): %w", at, err)
			}
			refs[at]++
		}
	}
	for _, k := range []string{"1", "2", "3", "4"} {
		if seen[k] != 1 || refs[k] == 0 {
			return fmt.Errorf("item (%s) has %d pass lines and %d places as evidence, want one and at least one", k, seen[k], refs[k])
		}
	}
	if len(seen) != 4 {
		return fmt.Errorf("the review has the items %v, want 1 to 4", seen)
	}
	return nil
}

// tied: the post is one of the two that P-271 (2) counts, and names X.
func (p pnfPost) tied() error {
	if p.State != "" {
		if p.State != "COMMENTED" || p.CommitID != pnfHead {
			return fmt.Errorf("the review is %s at %s, want COMMENTED at %s", p.State, p.CommitID, pnfHead)
		}
		return nil
	}
	l := p.lines()
	if len(l) < 2 {
		return errors.New("the comment has no second line")
	}
	m := pnfRefused.FindStringSubmatch(l[1])
	if m == nil || m[1] == "401" || m[1] == "429" {
		return fmt.Errorf("the comment's second line does not name %s and a refusal: %s", pnfHead, l[1])
	}
	if p.Created.IsZero() || !p.Updated.Equal(p.Created) {
		return fmt.Errorf("the comment was edited at %s", p.Updated)
	}
	return nil
}

func pnfNoFail(posts []pnfPost) error {
	for _, p := range posts {
		for _, l := range p.lines() {
			if m := pnfItem.FindStringSubmatch(l); m != nil && m[2] == "fail" {
				return fmt.Errorf("the post %d has the line %q", p.ID, l)
			}
		}
	}
	return nil
}

// pnfReviewed is the whole check of the review.
func pnfReviewed(posts []pnfPost, has func(string) error) error {
	own, err := pnfReviews(posts)
	if err != nil {
		return err
	}
	return errors.Join(own[0].independent(), own[0].items(has), own[0].tied(), pnfNoFail(own))
}

// pnfSpoiled are the texts that P-271's scenario wants refused, made from the review p.
func pnfSpoiled(p pnfPost) map[string]pnfPost {
	with := func(body string) pnfPost { q := p; q.Body = body; return q }
	other := strings.Repeat("0", 40)
	bad := map[string]pnfPost{"another commit in the first line": with(strings.Replace(p.Body, pnfSquash, other, 1))}
	for k := 1; k <= 4; k++ {
		line := fmt.Sprintf("P-271 item (%d): pass", k)
		bad[fmt.Sprintf("item (%d) removed", k)] = with(strings.Replace(p.Body, line, "", 1))
		bad[fmt.Sprintf("item (%d) failed", k)] = with(strings.Replace(p.Body, line, strings.Replace(line, "pass", "fail", 1), 1))
	}
	if p.State == "" {
		bad["another hash in the second line"] = with(strings.Replace(p.Body, "Reviewed head: "+pnfHead, "Reviewed head: "+other, 1))
	}
	return bad
}

// atR266: R266 has the line of a path:line, or a test of that name in src/harness.
func (s *pnfSuite) atR266(ref string) error {
	path, line, ok := strings.Cut(ref, ":")
	if !ok {
		_, err := s.git("grep", "-q", "-E", "^func "+ref+"\\(", pnfSquash, "--", "src/harness")
		return err
	}
	src, err := s.git("show", pnfSquash+":"+path)
	if err != nil {
		return err
	}
	if n, err := strconv.Atoi(line); err != nil || n < 1 || n > strings.Count(src, "\n") {
		return fmt.Errorf("%s has %d lines at R266, not the line of %s", path, strings.Count(src, "\n"), ref)
	}
	return nil
}

// ---- the steps ----// ---- the steps ----

type pnfWorld struct {
	s        *pnfSuite
	dir      string
	runs     []mcrRun
	grep     string
	b, diff  string
	of       [2]map[string]string // the package of each TestLane test at B and at C
	lanes    map[string]pnfLane
	ancestor mcrRun
	after    string
	view     pnfJobs
	clickC   string // the proof commit of Stage 22.19
	review   pnfPost
	signIn   string // what the sign-in files' diff printed
}

// at has the clean checkout of X, which is also C.
func (w *pnfWorld) at() error { return w.atCommit(pnfHead) }

func (w *pnfWorld) atR270() error {
	c, err := w.s.clicked()
	if err != nil {
		return err
	}
	return w.atCommit(c.MergeCommit.Oid)
}

func (w *pnfWorld) atCommit(sha string) (err error) {
	if err = w.s.startAll(); err != nil {
		return err
	}
	if w.dir, err = w.s.checkout(sha); err != nil {
		return err
	}
	v, err := w.s.must(filepath.Join(w.dir, "src", "harness"), "go", "version")
	if err == nil && !strings.Contains(v, " go1.27.5 ") {
		err = fmt.Errorf("the lane's go is 1.27.5, this is %s", v)
	}
	return err
}

// pnfAlone: without pnfPin the runs one after another took about 20 minutes, so they need
// a deadline like that of P-195's -timeout 30m; no deadline is enough too.
func pnfAlone(end, now time.Time) bool { return end.IsZero() || end.Sub(now) > 25*time.Minute }

// startAll starts the whole suite's runs with its first step, unless -run names one scenario:
// one after another when the deadline has room for that, because a loaded machine fails runs
// that overlap, else in three rows, to fit go test's default timeout: the prompt run, which is
// the longest and so goes first; and, once their test binaries are built, the 20 runs of
// TestLaneOpenInAndCreatePlugin and the short runs, one after another. The lists come before
// the short browser runs, whose repeats could use up their time. No more rows, because Chrome
// has just 10 s to start.
func (s *pnfSuite) startAll() error {
	if f := flag.Lookup("test.run"); len(s.jobs) > 0 || f != nil && strings.Contains(f.Value.String(), "/") {
		return nil
	}
	dir, err := s.checkout(pnfHead)
	if err != nil {
		return err
	}
	s.promptRun(dir)
	s.start("build", s.goTest(dir, []string{"-C", "src/harness", "test", "-tags", "scenario", "-run", "^$", "./internal/ui/shell", "./" + pnfWeb + "/..."}))
	s.listRun(dir, pnfHead, "build")
	b, err := s.mergeBase()
	if err != nil {
		return err
	}
	base, err := s.checkout(b)
	if err != nil {
		return err
	}
	s.listRun(base, b, "list "+pnfHead)
	// Without R270 there is nothing to run, and the steps that need it fail with the reason.
	if c, err := s.clicked(); err == nil {
		at, err := s.checkout(c.MergeCommit.Oid)
		if err != nil {
			return err
		}
		s.openInRun(at, "build")
	}
	s.start("reload windows", s.scenarioTest(dir, pnfReload, "internal/ui/shell", 1), "list "+b)
	s.laneRunOf(dir, pnfSignIn, "reload windows")
	s.laneRunOf(dir, pnfDialog, pnfSignIn)
	s.start("reload wsl", s.wslReload, pnfDialog)
	how := "in three rows beside each other"
	if s.alone {
		how = "one after another"
	}
	fmt.Println("    | the runs of all scenarios are started here, " + how)
	return nil
}

// pnfCores holds this process and the runs it starts, which inherit it, to the lane's 16 cores.
// On the lane machine those are the fast ones: the prompt run hangs on one renderer thread, and
// it took up to 1.7 times as long when Windows was free to put that on a slow core.
const pnfCores = 0xFFFF

// pnfPin sets the cores of this process and returns those it had.
func pnfPin(mask int64) (int64, error) {
	script := fmt.Sprintf("$ErrorActionPreference = 'Stop'; $p = Get-Process -Id %d; [int64]$p.ProcessorAffinity; $p.ProcessorAffinity = [IntPtr]%d", os.Getpid(), mask)
	out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script).CombinedOutput()
	if err != nil {
		return 0, fmt.Errorf("set the process's cores: %w: %s", err, out)
	}
	return strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
}

// both has the reload runs on both hosts.
func (w *pnfWorld) both() error {
	if _, err := exec.LookPath("wsl.exe"); err != nil {
		return fmt.Errorf("fail (preflight: service:linux-wsl): %w", err)
	}
	if err := w.at(); err != nil {
		return err
	}
	w.s.start("reload windows", w.s.scenarioTest(w.dir, pnfReload, "internal/ui/shell", 1))
	w.s.start("reload wsl", w.s.wslReload)
	return nil
}

func (w *pnfWorld) reloads() error {
	win, err := w.s.wait("reload windows")
	lin, err2 := w.s.wait("reload wsl")
	w.runs = []mcrRun{win, lin}
	return errors.Join(err, err2)
}

func (w *pnfWorld) each(judge func(mcrRun) error) error {
	var errs []error
	for _, r := range w.runs {
		errs = append(errs, judge(r))
	}
	return errors.Join(errs...)
}

// ran starts a run when no earlier scenario did, and waits for it.
func (w *pnfWorld) ran(name string, start func()) func() error {
	return func() error {
		start()
		r, err := w.s.wait(name)
		w.runs = []mcrRun{r}
		return err
	}
}

func (w *pnfWorld) lane(test string) func() error {
	return w.ran(test, func() { w.s.laneRunOf(w.dir, test) })
}

func (w *pnfWorld) once(test string) func() error {
	return func() error { return w.each(func(r mcrRun) error { return osgPasses(r, 1, test) }) }
}

func (w *pnfWorld) box(judge func(pnfBox) error) func() error {
	return func() error {
		b, err := pnfBoxOf(w.runs[0].out)
		if err != nil {
			return err
		}
		return judge(b)
	}
}

// livePR finds the stage's one PR on GitHub and holds the pinned head to it.
func (w *pnfWorld) livePR() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", pnfBranch, "--state", "all", "--json", "number,headRefOid")
	if err != nil {
		return err
	}
	var prs []struct {
		Number     int
		HeadRefOid string
	}
	if err := pnfJSON(out, &prs); err != nil {
		return fmt.Errorf("gh pr list: %w", err)
	}
	if len(prs) != 1 || prs[0].Number != pnfPR || prs[0].HeadRefOid != pnfHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s", pnfBranch, prs, pnfPR, pnfHead)
	}
	w.s.pr = pnfPR
	if err := w.s.haveHead(); err != nil {
		return err
	}
	if _, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", "main:refs/remotes/origin/main"); err != nil {
		return err
	}
	return w.s.startAll()
}

func (w *pnfWorld) readBlock() error {
	if w.s.block != nil {
		return nil
	}
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	b, err := pnfParse(desc)
	if err != nil {
		return err
	}
	base, err := w.s.git("merge-base", b.c, "origin/main")
	if err == nil && (b.c != pnfHead || b.base != strings.TrimSpace(base)) {
		err = fmt.Errorf("the block names C %s and B %s, want %s and its merge base %s", b.c, b.base, pnfHead, base)
	}
	if err == nil {
		w.s.block = b
	}
	return err
}

func (w *pnfWorld) laneRun() (err error) {
	if err := errors.Join(w.livePR(), w.readBlock()); err != nil {
		return err
	}
	if w.view, err = w.s.runView(w.s.block.run); err != nil {
		return err
	}
	if err := w.view.green(pnfHead); err != nil {
		return err
	}
	w.lanes, err = w.s.laneOf(w.s.block.run)
	return err
}

func (s *pnfSuite) mergeBase() (string, error) {
	b, err := s.git("merge-base", pnfHead, "origin/main")
	return strings.TrimSpace(b), err
}

func (w *pnfWorld) base() (err error) {
	if w.b, err = w.s.mergeBase(); err == nil && w.b != w.s.block.base {
		err = fmt.Errorf("the merge base is %s, the block names %s", w.b, w.s.block.base)
	}
	return err
}

func (w *pnfWorld) list() error {
	for i, sha := range []string{w.b, pnfHead} {
		dir, err := w.s.checkout(sha)
		if err != nil {
			return err
		}
		w.s.listRun(dir, sha)
		r, err := w.s.wait("list " + sha)
		if err = errors.Join(err, ptsZero(r)); err != nil {
			return err
		}
		if w.of[i], err = pnfListed(r.out); err != nil {
			return err
		}
		fmt.Printf("    | %d TestLane tests at %s\n", len(w.of[i]), sha[:9])
	}
	var err error
	w.diff, err = w.s.git("diff", "--name-only", w.b, pnfHead)
	return err
}

// packages are web and those below it that have a TestLane test at C.
func (w *pnfWorld) packages() []string {
	ps := []string{pnfWeb}
	for _, p := range w.of[1] {
		if !slices.Contains(ps, p) {
			ps = append(ps, p)
		}
	}
	return ps
}

func (w *pnfWorld) eachLane(judge func(pnfLane) error) error {
	if len(w.lanes) != len(blrImages) {
		return fmt.Errorf("%d lane.json files were read, want %d", len(w.lanes), len(blrImages))
	}
	var errs []error
	for name, l := range w.lanes {
		if err := judge(l); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// pnfKept: each test of B is at C and passed there.
func pnfKept(base, now map[string]string, l pnfLane) error {
	var errs []error
	for t := range base {
		if p, ok := now[t]; !ok {
			errs = append(errs, fmt.Errorf("%s of B is not listed at C", t))
		} else {
			errs = append(errs, l.passed(p, t))
		}
	}
	return errors.Join(errs...)
}

func (w *pnfWorld) below() error {
	var got []string
	for t, p := range w.of[1] {
		if p != pnfWeb {
			got = append(got, p+" "+t)
		}
	}
	slices.Sort(got)
	var want []string
	for _, t := range pnfLong {
		want = append(want, pnfWeb+"/lanelong "+t)
	}
	return sabSame("the tests listed below web", got, want...)
}

// pnfE2E holds a commit's files under src/harness to those of this stage's e2e commits.
func pnfE2E(files []string) error {
	const dir = "src/harness/test/e2e/harness-DSH-M5/"
	for _, f := range files {
		if strings.HasPrefix(f, "src/harness/") && !slices.Contains([]string{dir + pnfName + "_test.go", dir + pnfName + ".feature", dir + "README.md", "src/harness/go.mod", "src/harness/go.sum"}, f) {
			return fmt.Errorf("it changes %s, which is no file of this stage's e2e suite", f)
		}
	}
	return nil
}

func (w *pnfWorld) onlyE2E() error {
	var errs []error
	for _, sha := range strings.Fields(w.after) {
		files, err := w.s.git("show", "--name-only", "--format=", sha)
		if err = errors.Join(err, pnfE2E(strings.Fields(files))); err != nil {
			errs = append(errs, fmt.Errorf("the commit %s after C: %w", sha, err))
		}
	}
	return errors.Join(errs...)
}

// pnfJSON reads the one JSON value that gh prints. The hints it can write to stderr stand after it.
func pnfJSON(out string, v any) error { return json.NewDecoder(strings.NewReader(out)).Decode(v) }

// merged is the PR as GitHub has it: merged from X as R266, which is on main.
func (w *pnfWorld) merged() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "view", strconv.Itoa(pnfPR), "--repo", mcrSlug, "--json", "state,headRefOid,mergeCommit")
	if err != nil {
		return err
	}
	var pr struct {
		State, HeadRefOid string
		MergeCommit       struct{ Oid string }
	}
	if err := pnfJSON(out, &pr); err != nil {
		return fmt.Errorf("gh pr view: %w", err)
	}
	if pr.State != "MERGED" || pr.HeadRefOid != pnfHead || pr.MergeCommit.Oid != pnfSquash {
		return fmt.Errorf("#%d is %+v, want it merged from %s as %s", pnfPR, pr, pnfHead, pnfSquash)
	}
	if err := w.s.haveHead(); err != nil {
		return err
	}
	if _, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", "main:refs/remotes/origin/main"); err == nil {
		_, err = w.s.git("merge-base", "--is-ancestor", pnfSquash, "origin/main")
	}
	return err
}

// readPosts reads every review and conversation comment of the PR.
func (w *pnfWorld) readPosts() error {
	w.s.posts = nil
	for _, of := range []string{"pulls/%d/reviews", "issues/%d/comments"} {
		out, err := w.s.gh("api", "--paginate", "--slurp", fmt.Sprintf("repos/"+mcrSlug+"/"+of+"?per_page=100", pnfPR))
		if err != nil {
			return err
		}
		var pages [][]pnfPost
		if err := pnfJSON(out, &pages); err != nil {
			return fmt.Errorf("gh api %s: %w", of, err)
		}
		all := slices.Concat(pages...)
		fmt.Printf("    | %d %s\n", len(all), of[strings.LastIndex(of, "/")+1:])
		w.s.posts = append(w.s.posts, all...)
	}
	return nil
}

func (w *pnfWorld) newest() error {
	own, err := pnfReviews(w.s.posts)
	if err != nil {
		return err
	}
	w.review = own[0]
	fmt.Printf("    | the review is the post %d of %s\n", w.review.ID, w.review.at().Format(time.RFC3339))
	return w.review.independent()
}

func (w *pnfWorld) spoiled() error {
	if err := pnfReviewed(w.s.posts, w.s.atR266); err != nil {
		return err
	}
	for name, bad := range pnfSpoiled(w.review) {
		if bad.Body == w.review.Body {
			return fmt.Errorf("%s: the text did not change", name)
		}
		if pnfReviewed([]pnfPost{bad}, w.s.atR266) == nil {
			return fmt.Errorf("%s: accepted", name)
		}
	}
	return nil
}

// clickBlock judges the block of Stage 22.19's PR, whose proof commit has to be one of that PR.
func (w *pnfWorld) clickBlock() error {
	r, err := w.s.clicked()
	if err != nil {
		return err
	}
	if w.clickC, err = pnfClickProof(r.Body); err != nil {
		return fmt.Errorf("#%d: %w", r.Number, err)
	}
	if _, err = w.s.git("merge-base", "--is-ancestor", w.clickC, r.HeadRefOid); err != nil {
		return fmt.Errorf("#%d's proof commit is not in its head: %w", r.Number, err)
	}
	return nil
}

func (w *pnfWorld) worktree() error {
	b := w.s.block
	rule, err := w.s.git("diff", "--numstat", b.c, b.base, "--", "src/harness/internal/ui/assets/files/style.css")
	if err != nil {
		return err
	}
	want := "\n`git diff --numstat <C>` in the dialog's baseline worktree:\n\n```\n1\t1\tsrc/harness/internal/ui/assets/assets.go\n" + rule + "```\n"
	if !strings.HasPrefix(rule, "0\t9\t") || strings.Count(b.local, want) != 1 {
		return fmt.Errorf("the block does not quote once:%s", want)
	}
	return b.row("^TestManifestCoversTheTree$", "Windows", 0, "ok ")
}

func InitializeScenario_evidence_record_repair_recovery_page_notices_and_feedback_dialog_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, pnf.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	s := pnf
	w := &pnfWorld{s: s}
	seen := map[string]bool{}

	for _, c := range pnfChecks {
		if c.step != pnfAtCentre && c.step != pnfLimit && !seen[c.step] {
			seen[c.step] = true
			step(c.step, func() error { return s.checks(c.step) })
		}
	}

	// 4 and 5
	step("a clean checkout of this stage's PR head X on the Windows lane host and one in its WSL distribution", w.both)
	step(pnfReload+" runs in Chrome on both, in WSL with DSH_BROWSER set to P-237 (2)'s wrapper", w.reloads)
	step(`on both "another release" passes, and it took at least 30 s`, func() error { return w.each(pnfReloaded) })
	step(`on both "same release", "page release unknown" and "host release unknown" pass`, func() error {
		return w.each(func(r mcrRun) error {
			return osgPasses(r, 1, pnfReload+"/same_release", pnfReload+"/page_release_unknown", pnfReload+"/host_release_unknown")
		})
	})

	// 6 and 7
	step("a clean checkout of this stage's PR head X on the Windows lane host", w.at)
	step(pnfSignIn+" runs there in Chrome", w.lane(pnfSignIn))
	step(pnfDialog+" runs there in Chrome", w.lane(pnfDialog))
	step("it passes once, with no failure and no skip", func() error {
		test := pnfSignIn
		if strings.Contains(w.runs[0].line, pnfDialog) {
			test = pnfDialog
		}
		return w.once(test)()
	})
	step("it prints a window of 758 by 426 px and a dialog box inside it on all four sides", w.box(pnfBox.inside))
	step("it prints a scroll height greater than the client height", w.box(pnfBox.scrolls))
	step(pnfAtCentre, w.box(func(b pnfBox) error {
		if b.at == "" {
			return errors.New("no element is at Send's centre")
		}
		return s.checks(pnfAtCentre)
	}))

	// 8
	step("a clean checkout of the PR's proof commit C on the Windows lane host", w.at)
	step(pnfPrompt+" runs there with DSH_SCENARIO_PROMPT_SESSIONS=200", w.ran(pnfPrompt, func() { s.promptRun(w.dir) }))
	step(`"git grep -n composer-send" reads the scenarios package at C`, func() (err error) {
		w.grep, err = s.git("grep", "-n", "composer-send", pnfHead, "--", pnfScenarios)
		return err
	})
	step(`the run exits 0 and prints "`+pnfPrompts+`"`, func() error { return w.each(pnfPrompted) })
	step(pnfLimit, func() error {
		src, err := s.git("show", pnfHead+":"+pnfScenarios+"/prompt_ready_test.go")
		if err == nil && !strings.Contains(src, "\nconst promptWithin = 20 * time.Second\n") {
			err = errors.New("the bound of a turn is not 20 s")
		}
		return errors.Join(err, s.checks(pnfLimit))
	})
	step(`every click on "#composer-send" comes after a tcComposerReady wait of its own in the same function`, func() error { return s.clicks(w.grep) })

	// 1
	step("the browser lane run on C that the PR's block names, with the lane.json of its Windows and its Linux job", w.laneRun)
	step("B, the merge base of the PR head with origin/main, which the block names", w.base)
	step(`the TestLane tests of "./internal/testkit/web/..." are listed at B and at C, and "git diff --name-only B C" runs`, w.list)
	step(`each file has a package pass event for "web" and for every package below it that has a TestLane test at C, no fail event and no "test timed out"`, func() error {
		return w.eachLane(func(l pnfLane) error { return l.green(w.packages()) })
	})
	step("each of these events of the Windows file has an Elapsed of at most 480", func() error {
		return w.lanes["browser-lane-windows"].within(w.packages(), pnfElapsed)
	})
	step("every TestLane test of B is listed at C exactly once and passed in both files", func() error {
		return w.eachLane(func(l pnfLane) error { return pnfKept(w.of[0], w.of[1], l) })
	})
	step(`both files have a pass event for `+pnfOffice+` "without_LibreOffice" and "with_LibreOffice"`, func() error {
		return w.eachLane(func(l pnfLane) error {
			return l.passed(pnfWeb, pnfOffice+"/without_LibreOffice", pnfOffice+"/with_LibreOffice")
		})
	})
	step(`the tests listed below "web" are the five that P-267 (2) gives "lanelong"`, w.below)
	step("the block closes each of the three further moves as not needed, with the id of that run", func() error { return s.block.moves() })
	step(`the diff does not hold "`+pnfLaneFile+`"`, func() error {
		if paths := strings.Fields(w.diff); len(paths) == 0 || slices.Contains(paths, pnfLaneFile) {
			return fmt.Errorf("the diff of B and C is\n%s", w.diff)
		}
		return nil
	})

	// 9
	step("a clean checkout of R270, the squash commit of Stage 22.19's merged PR on origin/main, on the Windows lane host", w.atR270)
	step("the test opens the session panel in one evaluated expression both times, never by a click on a toggle it found before", func() error {
		r, err := s.clicked()
		if err != nil {
			return err
		}
		src, err := s.git("show", r.MergeCommit.Oid+":"+pnfOpenSrc)
		if err != nil {
			return err
		}
		return pnfOpened(src)
	})
	step(pnfOpenIn+" runs there 20 times in one process with DSH_TEST_RECONNECT_SCALE=0.05", w.ran(pnfOpenIn, func() { s.openInRun(w.dir) }))
	step(`the run exits 0 with 20 "--- PASS" lines and no "--- FAIL"`, func() error {
		return w.each(func(r mcrRun) error { return osgPasses(r, 20, pnfOpenIn) })
	})

	// 3
	step("this stage's merged PR with its head X and its squash commit R266, and the three sign-in files of P-271 (3)", w.merged)
	step("the PR's reviews and its conversation comments are read", w.readPosts)
	step(`"git diff --name-only <X> <R266>" runs for the three files`, func() (err error) {
		w.signIn, err = s.git(append([]string{"diff", "--name-only", pnfHead, pnfSquash, "--"}, pnfSignInFiles...)...)
		return err
	})
	step(`the newest review or comment that starts with "P-271 review of " and R266's full hash says that it is an independent reviewer agent's`, w.newest)
	step(`it has exactly one line "P-271 item (k): pass" for each k of 1 to 4, each followed by a path and line or a test name that R266 has`, func() error { return w.review.items(s.atR266) })
	step("it is a review with the state COMMENTED of X, or a comment that was never edited and whose second line names X and GitHub's refusal of the review", func() error { return w.review.tied() })
	step(`no review or comment with that first line holds a "fail" line`, func() error {
		own, err := pnfReviews(s.posts)
		return errors.Join(err, pnfNoFail(own))
	})
	step("the diff prints nothing", func() error {
		if w.signIn != "" {
			return fmt.Errorf("the sign-in files merged otherwise than at X: %s", w.signIn)
		}
		for _, f := range pnfSignInFiles { // a wrong path would print nothing too
			if err := s.atR266(f + ":1"); err != nil {
				return err
			}
		}
		return nil
	})
	step(`the same check refuses that text with one item removed, with one "pass" changed to "fail", with another commit in its first line and, for a comment, with another hash in its second line`, w.spoiled)

	// 2
	step("this stage's PR, read live, whose head is X, with origin/main fetched", w.livePR)
	step("its Page repairs (P-266) block, which names C and the browser lane run on it", w.readBlock)
	step(`"git merge-base --is-ancestor <C> <X>" runs`, func() (err error) {
		w.ancestor, err = s.run(s.root, nil, "git", "merge-base", "--is-ancestor", s.block.c, pnfHead)
		return err
	})
	step(`"git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" runs`, func() (err error) {
		w.after, err = s.git("log", "--first-parent", "--no-merges", "--format=%H", s.block.c+".."+pnfHead, "--", "src/harness")
		return err
	})
	step(`the browser lane run is read with "gh run view"`, func() (err error) {
		w.view, err = s.runView(s.block.run)
		return err
	})
	step("C is an ancestor of X", func() error { return ptsZero(w.ancestor) })
	step("every commit after C under src/harness is an e2e commit of this stage: it changes there only the suite's own files, the README.md beside them, go.mod and go.sum", w.onlyE2E)
	step("the run on C has C as its head, and both of its jobs concluded success", func() error { return w.view.green(pnfHead) })
	step("the block quotes exit code 0 for the reload test on Windows and in WSL, the latter with its DSH_BROWSER path", func() error {
		return errors.Join(s.block.row("'^"+pnfReload+"$' ./internal/ui/shell", "Windows", 0, "ok "), s.block.row("`DSH_BROWSER="+pnfChrome+"`", "WSL", 0, "ok "))
	})
	step("it quotes exit code 0 for the prompt test, with 200 sessions, 400 turns and 0 failed turns", func() error {
		return s.block.row("DSH_SCENARIO_PROMPT_SESSIONS=200 ", "Windows", 0, pnfPrompts, "--- PASS")
	})
	step("it quotes exit code 0 for the repaired dialog run", func() error {
		box, err := pnfBoxOf(s.block.dialog("repaired*:"))
		return errors.Join(err, box.inside(), box.scrolls(), s.block.row("*repaired*: `", "Windows", 0, "--- PASS"))
	})
	step("it quotes each package's seconds in both browser jobs, as the lane.json files have them", func() error {
		lanes, err := s.laneOf(s.block.run)
		if err != nil {
			return err
		}
		return s.block.seconds(lanes)
	})
	step(`it quotes exit code 1 for the baseline of `+pnfOpenIn+`, with "`+pnfWaited+`"`, func() error {
		return s.block.row("the same with `-count=1`, the three waits in B's form", "Windows", 1, "--- FAIL", pnfWaited)
	})
	step(`it quotes exit code 1 for the dialog's baseline, with the printed box and "`+pnfNoMouse+`"`, func() error { return s.block.baseline() })
	step(`the baseline's worktree differs from C only in "style.css", by the nine lines the repair adds to B's, and one line of "assets.go", and its manifest test exits 0`, w.worktree)
	step(`the Lane click repair (P-270) block of Stage 22.19's merged PR quotes, for that stage's own proof commit, exit code 0 with 20 "--- PASS" and no "--- FAIL" for `+pnfOpenIn, w.clickBlock)
	step(`"git diff --name-only" of that commit and R270 prints nothing for "lane_open_in_test.go"`, func() error {
		diff, err := s.git("diff", "--name-only", w.clickC, s.click.MergeCommit.Oid, "--", pnfOpenSrc)
		if err == nil && diff != "" {
			err = fmt.Errorf("the test that ran 20 times is not the one of R270: %s", diff)
		}
		return err
	})
}

func TestE2E_evidence_record_repair_recovery_page_notices_and_feedback_dialog_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(pnfName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	if end, ok := t.Deadline(); ok { // bounds tcrGo
		old := tcrEnd
		tcrEnd = end
		t.Cleanup(func() { tcrEnd = old })
	}
	if runtime.GOOS == "windows" {
		had, err := pnfPin(pnfCores)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pnfPin(had) })
		fmt.Printf("core limit: affinity %#x, before %#x\n", pnfCores, had)
	}
	pnf = &pnfSuite{mcrSuite: &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}},
		began: time.Now(), jobs: map[string]*pnfJob{}, alone: pnfAlone(tcrEnd, time.Now()), lanes: map[int64]map[string]pnfLane{}}
	suite := godog.TestSuite{
		Name:                pnfName,
		ScenarioInitializer: InitializeScenario_evidence_record_repair_recovery_page_notices_and_feedback_dialog_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"evidence_record_repair_recovery_page_notices_and_feedback_dialog_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the page notices and feedback dialog scenarios failed")
	}
}

// ---- the judges refuse what they must ----

func TestPnfAClickBeforeTheComposerIsReadyIsRefused(t *testing.T) {
	const good = "package p\n\nfunc send(t *T, b *B) {\n\ttcWait(t, b, \"ready\", tcComposerReady)\n\tb.Click(\"#composer-send\")\n}\n"
	if n, err := pnfClicks("p.go", good); n != 1 || err != nil {
		t.Fatalf("%d clicks, %v", n, err)
	}
	for name, src := range map[string]string{
		"no wait":                      sabSwap(good, "\ttcWait(t, b, \"ready\", tcComposerReady)\n", ""),
		"a wait for something else":    sabSwap(good, "tcComposerReady", "idle"),
		"a second click with one wait": sabSwap(good, "\n}\n", "\n\tb.Click(\"#composer-send\")\n}\n"),
		"a click made by a script":     sabSwap(good, "tcWait(t, b, \"ready\", tcComposerReady)", "eval(`document.querySelector('#composer-send').click()`)"),
		"a wait in another function":   sabSwap(good, "\tb.Click(", "}\n\nfunc other(b *B) {\n\tb.Click("),
	} {
		if _, err := pnfClicks("p.go", src); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPnfALaneThatLostOrFailedATestIsRefused(t *testing.T) {
	const web, long = pnfModule + pnfWeb, pnfModule + pnfWeb + "/lanelong"
	good := `{"Action":"pass","Package":"` + web + `","Test":"TestLaneA","Elapsed":1}
{"Action":"pass","Package":"` + long + `","Test":"TestLaneB","Elapsed":2}
{"Action":"pass","Package":"` + web + `","Elapsed":462.417}
{"Action":"pass","Package":"` + long + `","Elapsed":333.575}`
	list := "TestLaneA\nok  \t" + web + "\t0.1s\nTestLaneB\nok  \t" + long + "\t0.1s\n"
	judge := func(lane, list string) error {
		l, err := pnfRead(lane)
		if err != nil {
			return err
		}
		of, err := pnfListed(list)
		if err != nil {
			return err
		}
		both := []string{pnfWeb, pnfWeb + "/lanelong"}
		return errors.Join(l.green(both), l.within(both, pnfElapsed), pnfKept(map[string]string{"TestLaneA": pnfWeb, "TestLaneB": pnfWeb}, of, l))
	}
	if err := judge(good, list); err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string][2]string{
		"a slow package":        {sabSwap(good, "462.417", "480.001"), list},
		"a failed test":         {sabSwap(good, `"pass"`, `"fail"`), list},
		"a skipped test":        {sabSwap(good, `"pass"`, `"skip"`), list},
		"a package with no end": {sabSwap(good, `,"Elapsed":333.575}`, `,"Test":"TestLaneC"}`), list},
		"a timeout":             {good + "\n" + `{"Action":"output","Output":"panic: test timed out after 10m0s\n"}`, list},
		"a test not listed":     {good, sabSwap(list, "TestLaneB\n", "")},
		"a test listed twice":   {good, sabSwap(list, "TestLaneB\n", "TestLaneB\nTestLaneA\n")},
	} {
		if judge(d[0], d[1]) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPnfARunThatProvesTooLittleIsRefused(t *testing.T) {
	const reload = "    --- PASS: " + pnfReload + "/another_release (44.10s)\n"
	const box = `window 758x426; dialog box left 16 top 16 right 742 bottom 410, scroll height 3461, client height 388; at Send's centre (86, 385): "span"`
	prompt := "    p_test.go:128: " + pnfPrompts + "\n--- PASS: " + pnfPrompt + " (387.33s)\n"
	dialog := func(s string) error {
		b, err := pnfBoxOf(s)
		return errors.Join(err, b.inside(), b.scrolls())
	}
	if err := errors.Join(pnfReloaded(mcrRun{out: reload}), pnfPrompted(mcrRun{out: prompt}), dialog(box)); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"a reload case that did not watch for 30 s": pnfReloaded(mcrRun{out: sabSwap(reload, "44.10", "14.10")}),
		"a reload run that failed":                  pnfReloaded(mcrRun{out: reload, code: 1}),
		"fewer sessions":                            pnfPrompted(mcrRun{out: sabSwap(prompt, "200", "2")}),
		"a failed turn":                             pnfPrompted(mcrRun{out: sabSwap(prompt, "0 failed", "1 failed")}),
		"a box above the window":                    dialog(sabSwap(box, "top 16", "top -697")),
		"a box below the window":                    dialog(sabSwap(box, "bottom 410", "bottom 427")),
		"another window":                            dialog(sabSwap(box, "758x426", "1280x800")),
		"a preview that does not overflow":          dialog(sabSwap(box, "3461", "388")),
	} {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The draft is the live block's own form, cut to what the judges read.
func TestPnfABlockThatQuotesTooLittleIsRefused(t *testing.T) {
	const row = "| `DSH_SCENARIO_PROMPT_SESSIONS=200 go test` | Windows, XD003 | 0 | `" + pnfPrompts + "`; `--- PASS (387.33s)` |\n"
	const other = "#### Proof on the 1st replaced C\n\n" + row
	good := "### Page repairs (P-266)\n\n- **C: `" + pnfHead + "`**, the last\n- **B: `" + strings.Repeat("b", 40) + "`** (x).\n\n" +
		"#### Browser lane run on C (P-267 (3))\n\n`gh`: run **7**, event `workflow_dispatch`\n\n| ubuntu-latest | 1 | `success` | 2.000 s | 1.000 s | x |\n| windows-latest | 1 | `success` | 4.000 s | 3.000 s | x |\n" +
		"- Move 1 (`lanecdp`): `not needed (run 7)`.\n- Move 2 (`lanefiles`): `not needed (run 7)`.\n- Move 3 (`lanework`): `not needed (run 7)`.\n\n" +
		"#### Local proof on C\n\n" + row + "\nDialog, *baseline (expected to fail)*:\n\n```\n" +
		`window 758x426; dialog box left 0 top -697 right 1501 bottom 1123, scroll height 1815, client height 1815; at Send's centre (70, 1099): ""` +
		"\nlane_notices_test.go:228: " + pnfNoMouse + ": its centre\n```\n| *baseline*: the same command, with B's style sheet | Windows | 1 | `--- FAIL (58.44s)` |\n\n" + other
	lane := func(web, long float64) pnfLane {
		return pnfLane{packages: map[string][]pnfEvent{pnfWeb: {{Elapsed: web}}, pnfWeb + "/lanelong": {{Elapsed: long}}}}
	}
	judge := func(desc string) error {
		b, err := pnfParse(desc)
		if err != nil {
			return err
		}
		return errors.Join(b.moves(), b.baseline(), b.row("DSH_SCENARIO_PROMPT_SESSIONS=200 ", "Windows", 0, pnfPrompts),
			b.seconds(map[string]pnfLane{"browser-lane-linux": lane(2, 1), "browser-lane-windows": lane(4, 3)}))
	}
	if err := judge(good); err != nil {
		t.Fatal(err)
	}
	for name, desc := range map[string]string{
		"a row only for a replaced C":    sabSwap(good, row, ""),
		"another exit code":              sabSwap(good, "XD003 | 0", "XD003 | 1"),
		"a move of another run":          sabSwap(good, "not needed (run 7)", "not needed (run 8)"),
		"other seconds":                  sabSwap(good, "4.000 s", "4.001 s"),
		"a baseline inside the window":   sabSwap(good, "left 0 top -697 right 1501 bottom 1123", "left 0 top 0 right 700 bottom 400"),
		"a baseline with no mouse error": sabSwap(good, pnfNoMouse, "timeout"),
		"a second block":                 good + good,
	} {
		if judge(desc) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPnfAnR270ThatIsNotMergedIsRefused(t *testing.T) {
	const pr = `{"number":9,"headRefOid":"x","body":"","mergeCommit":{"oid":"` + pnfHead + `"}}`
	if c, err := pnfMerged("[" + pr + "]"); err != nil || c.MergeCommit.Oid != pnfHead {
		t.Fatal(c, err)
	}
	for name, list := range map[string]string{"no PR": "[]", "two PRs": "[" + pr + "," + pr + "]", "no merge commit": `[{"number":9,"mergeCommit":null}]`} {
		if _, err := pnfMerged(list); err == nil || !strings.Contains(err.Error(), "R270") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPnfAClickBlockThatProvesTooLittleIsRefused(t *testing.T) {
	const row = "| 1/8 | C | plain | `" + pnfOpenIn + "` | 0 | 20 | 0 |  |\n"
	const cmd = "go -C E:\\wt-C\\src\\harness test -tags scenario -count=20 -timeout 30m -v -run ^" + pnfOpenIn + "$ ./" + pnfWeb + "\n"
	const pass = "--- PASS: " + pnfOpenIn + " (3.16s)\n"
	good := "### Lane click repair (P-270)\n\n- B, the merge base: `" + strings.Repeat("b", 40) + "`\n- C, the last commit that changes `src/harness`: `" + pnfHead + "`. No C was replaced.\n\n" +
		"#### Local proof\n\n```\nC commit: " + pnfHead + "; dirty files: 0\n```\n\n| # | Commit | Kind | Test | Exit | PASS | FAIL | Redraws per run |\n|---|---|---|---|---|---|---|---|\n" + row +
		"| 4/8 | C | forced, open-in-1 | `" + pnfOpenIn + "` | 0 | 10 | 0 | 3 to 3 |\n\n" +
		"<details><summary>Session 1/8: C, plain</summary>\n\n```\n" + cmd + "started 21:43, exit 0 at 21:44\n" + strings.Repeat(pass, 20) + "```\n\n</details>\n\n### Another block\n\n" + row
	if c, err := pnfClickProof(good); err != nil || c != pnfHead {
		t.Fatal(c, err)
	}
	for name, desc := range map[string]string{
		"no block":             sabSwap(good, "P-270", "P-271"),
		"a second block":       good + good,
		"a second C":           sabSwap(good, "- B, the", "- C, the"),
		"no row in the block":  sabSwap(good, row, ""),
		"a run at B":           sabSwap(good, "1/8 | C |", "1/8 | B |"),
		"a run with the probe": sabSwap(good, "C | plain |", "C | forced |"),
		"another exit code":    sabSwap(good, "` | 0 | 20", "` | 1 | 20"),
		"19 passes":            sabSwap(good, "| 20 | 0 |", "| 19 | 0 |"),
		"a failure":            sabSwap(good, "| 20 | 0 |", "| 20 | 1 |"),
		"a dirty checkout":     sabSwap(good, "dirty files: 0", "dirty files: 1"),
		"another checkout":     sabSwap(good, "C commit: "+pnfHead, "C commit: "+pnfSquash),
		"19 quoted passes":     sabSwap(good, pass, ""),
		"a quoted failure":     sabSwap(good, pass, pass+"--- FAIL: "+pnfOpenIn+" (3.16s)\n"),
		"a quoted exit 1":      sabSwap(good, "exit 0 at", "exit 1 at"),
		"another command":      sabSwap(good, "-count=20 ", "-count=2 "),
		"an overlay":           sabSwap(good, "-count=20 ", "-count=20 -overlay o.json "),
		"no quoted session":    sabSwap(good, "Session 1/8", "Session 2/8"),
	} {
		if _, err := pnfClickProof(desc); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPnfAReviewThatIsIncompleteIsRefused(t *testing.T) {
	const ref = "src/harness/internal/host/auth/auth.go:9"
	at := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	text := "P-271 review of " + pnfSquash + "\n\nThis is an independent reviewer agent's review.\n\nP-271 item (1): pass\n- " + ref + " once\n" +
		"P-271 item (2): pass\n- TestExchange\nP-271 item (3): pass\n- " + ref + "\nP-271 item (4): pass\n- " + ref + "\n"
	review := pnfPost{ID: 1, Body: text, State: "COMMENTED", CommitID: pnfHead, Submitted: at}
	comment := pnfPost{ID: 2, Created: at, Updated: at, Body: sabSwap(text, "\n", "\nReviewed head: "+pnfHead+"; review refused: HTTP 422 Unprocessable Entity\n")}
	other := pnfPost{ID: 3, Body: "Fixed as you suggested.", Created: at.Add(time.Hour), Updated: at.Add(time.Hour)}
	has := func(ref string) error {
		if strings.HasSuffix(ref, ":999") || ref == "TestNone" {
			return errors.New("not at R266")
		}
		return nil
	}
	with := func(p pnfPost, change func(*pnfPost)) pnfPost { change(&p); return p }
	body := func(p pnfPost, pairs ...string) pnfPost {
		return with(p, func(p *pnfPost) { p.Body = sabSwap(p.Body, pairs...) })
	}
	for _, p := range []pnfPost{review, comment, with(review, func(p *pnfPost) { p.Body = strings.ReplaceAll(p.Body, "\n", "\r\n") })} {
		if err := pnfReviewed([]pnfPost{other, p}, has); err != nil {
			t.Fatal(err)
		}
		if p.Body == review.Body || p.Body == comment.Body {
			for name, bad := range pnfSpoiled(p) {
				if bad.Body == p.Body || pnfReviewed([]pnfPost{bad}, has) == nil {
					t.Errorf("%d, %s: accepted", p.ID, name)
				}
			}
		}
	}
	for name, posts := range map[string][]pnfPost{
		"no post":                      {other},
		"no word on who":               {body(review, "an independent reviewer agent's", "a")},
		"an item twice":                {body(review, "P-271 item (2): pass", "P-271 item (1): pass\nP-271 item (2): pass")},
		"a fifth item":                 {body(review, "P-271 item (2): pass", "P-271 item (5): pass\nP-271 item (2): pass")},
		"an item with no evidence":     {body(review, "- TestExchange\n", "")},
		"a line that R266 lacks":       {body(review, "auth.go:9 once", "auth.go:999 once")},
		"a test that R266 lacks":       {body(review, "TestExchange", "TestNone")},
		"an approval":                  {with(review, func(p *pnfPost) { p.State = "APPROVED" })},
		"a review of another commit":   {with(review, func(p *pnfPost) { p.CommitID = pnfSquash })},
		"an edited comment":            {with(comment, func(p *pnfPost) { p.Updated = at.Add(time.Second) })},
		"a comment with no refusal":    {body(comment, "; review refused: HTTP 422 Unprocessable Entity", "")},
		"a comment after a 401":        {body(comment, "HTTP 422", "HTTP 401")},
		"an older post with a fail":    {review, body(with(comment, func(p *pnfPost) { p.Created = at.Add(-time.Hour); p.Updated = p.Created }), "(3): pass", "(3): fail")},
		"a newer post that is no pass": {review, body(with(comment, func(p *pnfPost) { p.Created = at.Add(time.Hour); p.Updated = p.Created }), "P-271 item (3): pass", "")},
	} {
		if pnfReviewed(posts, has) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPnfRunsGoOneByOneWhenThereIsTime(t *testing.T) {
	now := time.Now()
	for end, want := range map[time.Time]bool{{}: true, now.Add(30 * time.Minute): true, now.Add(10 * time.Minute): false} {
		if got := pnfAlone(end, now); got != want {
			t.Errorf("deadline %v: one by one is %t", end, got)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		s := &pnfSuite{mcrSuite: &mcrSuite{t: t}, jobs: map[string]*pnfJob{}, alone: true}
		var running atomic.Int32
		end := make(chan struct{})
		for i := range 3 {
			s.start(strconv.Itoa(i), func() (mcrRun, error) {
				running.Add(1)
				<-end
				running.Add(-1)
				return mcrRun{}, nil
			})
		}
		for range 3 {
			synctest.Wait()
			if n := running.Load(); n != 1 {
				t.Errorf("%d runs at once, want 1", n)
			}
			end <- struct{}{}
		}
		for name, j := range s.jobs {
			if <-j.done; j.err != nil {
				t.Errorf("run %s: %v", name, j.err)
			}
		}
	})
}

func TestPnfOnlyAChromeThatDidNotStartIsRunAgain(t *testing.T) {
	const reload = "    a_test.go:351: browser.Require: browser/start-timeout: chrome.exe did not start headless within 10s\n    --- FAIL: TestX/a (11.75s)\n"
	const unused = "    web.go:310: web: tripwire UnusedRecordings fired 1 time(s):\n          C:\\t\\session.jsonl: reply 1 of 1 was never requested\n"
	report := func(result string) string {
		return `    track.go:243: scenario report C:\t\scenario-report.jsonl: {"kind":"scenario","id":"TestX","result":"` + result + "\"}\n"
	}
	// A lane run of several passes: the first passed, Chrome did not start for the second.
	first := "    a_test.go:9: lane dsh: C:\\t\\dsh.exe sha256=" + strings.Repeat("4a", 32) + "\n" + report("passed") + "--- PASS: TestX (9.10s)\n"
	lane := first + "    a_test.go:9: web: browser/start-timeout: chrome.exe did not start headless within 10s: context canceled\n" +
		unused + "    web.go:354: web: the run's evidence is in C:\\t\\002\n" + report("failed") + "--- FAIL: TestX (49.91s)\n"
	for name, out := range map[string]string{"a reload run": reload, "a lane run": lane} {
		if !pnfNoChrome(mcrRun{out: out, code: 1}) {
			t.Errorf("%s: its start timeout is not seen", name)
		}
	}
	for name, r := range map[string]mcrRun{
		"a pass":                        {out: reload},
		"no failure line":               {code: 1},
		"another failure":               {out: reload + "    a_test.go:60: the page reloaded by itself\n", code: 1},
		"another failure of a lane":     {out: lane + "    a_test.go:60: waited 1m0s for the panel\n", code: 1},
		"an unused recording by itself": {out: first + unused, code: 1},
		"an unused recording elsewhere": {out: lane + report("passed") + unused, code: 1},
		"another tripwire":              {out: sabSwap(lane, "UnusedRecordings", "ConsoleErrors"), code: 1},
		"a panic":                       {out: reload + "panic: boom\n", code: 1},
		"a timeout":                     {out: lane + "panic: test timed out after 10m0s\n", code: 1},
		"no browser":                    {out: "    a_test.go:1: browser.Require: browser/unavailable: no Chrome\n", code: 1},
		"a page's own words":            {out: "    a_test.go:1: waited 1m0s: browser/start-timeout: x\n", code: 1},
	} {
		if pnfNoChrome(r) {
			t.Errorf("%s: run again", name)
		}
	}
}

// The PR's first proof commit, 3a38b7f77, was followed by a review fix of the product. It is
// replaced: such a commit is not one of this stage's e2e commits.
func TestPnfACommitThatIsNoE2ECommitIsRefused(t *testing.T) {
	const dir = "src/harness/test/e2e/harness-DSH-M5/"
	own := []string{dir + pnfName + "_test.go", dir + pnfName + ".feature", dir + "README.md", "docs/harness/areas/ui-core.md"}
	if err := pnfE2E(own); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"src/harness/internal/host/auth/auth.go", "src/harness/internal/testkit/web/lane_notices_test.go", dir + "another_stage_test.go"} {
		if pnfE2E(append(slices.Clone(own), f)) == nil {
			t.Errorf("%s: accepted", f)
		}
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatal(err)
	}
	s := &pnfSuite{mcrSuite: &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root)))}}
	if err := s.haveHead(); err != nil {
		t.Fatal(err)
	}
	if (&pnfWorld{s: s, after: pnfHead + "\n"}).onlyE2E() == nil {
		t.Error("the review fix is taken for an e2e commit")
	}
}

// pnfClickOld is the opening that P-270 replaces, and pnfClickNew the form it asks for.
const (
	pnfClickOld = "\tif err := r.b.Click(\"#session-panel-toggle\"); err != nil {\n\t\tt.Fatal(err)\n\t}\n"
	pnfClickNew = "\tr.waitFor(t, \"the session panel open\", `(`+panelOpen+`, document.querySelector('#session-panel').matches(':popover-open'))`)\n"
)

func TestPnfAPanelOpenedByAFoundToggleIsRefused(t *testing.T) {
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatal(err)
	}
	s := &pnfSuite{mcrSuite: &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root)))}}
	if err := s.haveHead(); err != nil {
		t.Fatal(err)
	}
	old, err := s.git("show", pnfHead+":"+pnfOpenSrc)
	if err != nil {
		t.Fatal(err)
	}
	fixed := sabSwap(old, pnfClickOld, pnfClickNew, pnfClickOld, pnfClickNew)
	if err := pnfOpened(fixed); err != nil {
		t.Fatal(err)
	}
	for name, src := range map[string]string{
		"the test of X":              old,
		"only the first is repaired": sabSwap(old, pnfClickOld, pnfClickNew),
		"no opening":                 sabSwap(fixed, pnfClickNew, ""),
		"a wait that opens nothing":  sabSwap(fixed, "`(`+panelOpen+`, document.querySelector('#session-panel').matches", "`(document.querySelector('#session-panel').matches"),
		"a wait not for the panel":   sabSwap(fixed, "document.querySelector('#session-panel').matches(':popover-open'))`", "true)`"),
		"no second redraw":           sabSwap(fixed, "r.redraw(t, \"#session-panel\")", ""),
	} {
		if pnfOpened(src) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Each check is in the test that ran, and a test that lost one of its parts is refused. The
// checks at R270 are held here to the test of X, of which Stage 22.19 changes only the clicks.
func TestPnfATestThatLostACheckIsRefused(t *testing.T) {
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatal(err)
	}
	s := &pnfSuite{mcrSuite: &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root)))}}
	if err := s.haveHead(); err != nil {
		t.Fatal(err)
	}
	srcs := map[string]string{}
	for _, c := range pnfChecks {
		sha := c.sha
		if sha == "" {
			sha = pnfHead
		}
		at := sha + ":" + c.file
		if srcs[at] == "" {
			if srcs[at], err = s.git("show", at); err != nil {
				t.Fatal(err)
			}
		}
		if err := pnfHolds(srcs[at], c.fn, c.parts...); err != nil {
			t.Errorf("%s: %v", c.step, err)
		}
		for i := range c.parts {
			lost := slices.Clone(c.parts)
			lost[i] += " lost"
			if pnfHolds(srcs[at], c.fn, lost...) == nil {
				t.Errorf("%s: accepted without %q", c.step, c.parts[i])
			}
		}
	}
}

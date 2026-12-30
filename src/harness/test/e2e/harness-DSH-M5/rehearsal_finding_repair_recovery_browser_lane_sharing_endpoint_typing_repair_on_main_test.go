//go:build e2e

package e2e

import (
	"crypto/sha256"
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

// Stage 23.3 (P-277): the e2e suite of the repair of the sharing endpoint's typing. Scenario 1
// runs the two repaired tests in a clean worktree of the PR head while an overlay redraws the
// section. The others hold git and the PR's block to the plan. The judge of a run is Stage
// 22.20's (hsc), with the typing in place of its click; the command runner, the gh reads and
// the step trace are Stage 22.1's (mcr), the checkout Stage 22.4's (pts), the source reader
// tcr's, the shared readings Stage 22.19's (lor).

const (
	eptName    = "rehearsal_finding_repair_recovery_browser_lane_sharing_endpoint_typing_repair_on_main"
	eptBranch  = "ws/harness-DSH-M5/phase-rehearsal-finding-repair-recovery-stage-browser-lane-sharing-endpoint-typing-repair-on-main"
	eptE2E     = "src/harness/test/e2e/harness-DSH-M5/" + eptName
	eptHeading = "## Endpoint typing repair (P-277)"

	// The PR is merged, so its head is fixed. The live read holds it to what gh reports.
	eptPR   = 1055
	eptHead = "f92fb28f10255eb0dc7fb95e20ed9e47ad4bbaa4"

	eptField = "sharing-model-request-endpoint"
	eptWait  = "the endpoint set and its save pressed"
	eptPress = `lanePress("#` + eptField + `-save", `
	eptBound = "PROBE bound"
)

var ept *mcrSuite

// eptProbe is the forced probe that the PR's block quotes; scenario 3 compares the two.
//
//go:embed testdata/ept/forced_probe.txt
var eptProbe string

// eptSites are the two repaired places, with their lines at X, whose two files are C's.
var eptSites = []hscSite{
	{name: "first-run", test: "TestLaneFirstRunWithoutCSPViolations", file: "lane_first_run_test.go",
		at: 59, from: 59, end: 66, atB: []int{57, 58, 59}, wait: eptWait, press: eptPress,
		region: "#settings-sharing", sel: `"#` + eptField + `"`, first: "true", says: "'`+endpoint+`'"},
	{name: "providers", test: "TestLaneSettingsProvidersFromAFreshHome", file: "settings_providers_test.go",
		at: 62, from: 62, end: 69, atB: []int{60, 61, 62}, wait: eptWait, press: eptPress,
		region: "#settings-sharing", sel: `"#` + eptField + `"`, first: "true", says: "`+q(endpoint)+`"},
}

func eptFiles() (paths []string) {
	for _, s := range eptSites {
		paths = append(paths, lorWeb+s.file)
	}
	return paths
}

// eptBase is a site as it stands at B: the typing, the press and the wait for the stored endpoint.
func eptBase(s hscSite) hscSite {
	s.from, s.end = s.atB[0], s.atB[2]
	return s
}

// ---- the overlay ----

// eptOverlay writes the overlay of one site: the probe as a new file, and the test with the
// probe around its typing.
func eptOverlay(dir, tmp string, s hscSite) (string, error) {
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
	for name, text := range map[string]string{s.file: src, "ept_probe_test.go": eptProbe} {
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

// ---- the change ----

var (
	eptWaits = regexp.MustCompile(`^(?:r\.waitFor|wait)$`)
	eptTypes = regexp.MustCompile(`^(?:typeIn|click)$|\.(?:SendKeys|Click)$`)
)

// eptUntyped: no typing into the endpoint and no old press of its Save is left.
func eptUntyped(src string) error {
	calls, err := lorCalls(src, eptTypes)
	if err != nil {
		return err
	}
	if len(calls) == 0 {
		return errors.New("the file types and presses nothing, so nothing was read")
	}
	for _, c := range calls {
		if strings.Contains(c, eptField) {
			return fmt.Errorf("the file still has %s", c)
		}
	}
	return nil
}

// eptKept: every wait and every assertion of base is still in head.
func eptKept(base, head string) error {
	var errs []error
	for what, re := range map[string]*regexp.Regexp{"waits": eptWaits, "assertions": lorAssert} {
		lost, err := lorGone(base, head, re)
		errs = append(errs, err, sabSame("the "+what+" that are gone or changed", lost))
	}
	return errors.Join(errs...)
}

// eptOrder: text has each step once, in this order.
func eptOrder(text string, steps ...string) error {
	at := -1
	for _, step := range steps {
		i := strings.Index(text, step)
		if i <= at || strings.Count(text, step) != 1 {
			return fmt.Errorf("%q is not there once in its place:\n%s", step, text)
		}
		at = i
	}
	return nil
}

// eptSets: the one new wait of the site's file presses Save through lanePress, when its form is
// bound and the field has taken the endpoint.
func eptSets(s hscSite, base, head string) error {
	added, err := lorGone(head, base, eptWaits)
	if err != nil {
		return err
	}
	if len(added) != 1 || !strings.HasPrefix(added[0], s.test+": r.waitFor(t, "+strconv.Quote(eptWait)+", "+eptPress) {
		return fmt.Errorf("%s gains the waits %q, want one around lanePress in %s", s.file, added, s.test)
	}
	if n := strings.Count(added[0], "return "); n != 2 {
		return fmt.Errorf("the expression returns at %d places, want 2: without a bound form, and with the value checked:\n%s", n, added[0])
	}
	return eptOrder(added[0],
		"?.defaultValue === ",
		"if (!b.form['htmx-internal-data']) return false;",
		"const e = b.form.querySelector('#"+eptField+"');",
		"e.value = "+s.says+";",
		"e.dispatchEvent(new Event('input', {bubbles: true}));",
		"return e.value === "+s.says+";",
	)
}

// eptPresses: lanePress asks for its last argument, then marks, then presses once.
func eptPresses(src string) error {
	body, err := hscFunc(src, "lanePress")
	if err != nil {
		return err
	}
	return eptOrder(body, hscMarked, "if (!(` + ready + `)) return false;", hscMark, hscPressNow)
}

// ---- the block ----

type eptBlock struct {
	b, c     string
	parts    map[string]string // the text of each part, without its fences
	fences   []lorFence        // each with the two lines in front of it
	sessions []eptSession
}

const (
	eptCommits  = "Commits and diff"
	eptResult   = "Result"
	eptHosted   = "Hosted run"
	eptSearch   = "Search for other calls (P-277 (5))"
	eptTable    = "Sessions"
	eptCounted  = "Counted sessions, line by line"
	eptReplaced = "Replaced sessions, redraw every 1 ms (not counted)"
	eptProbes   = "Probe"
)

var (
	eptBLine = regexp.MustCompile("(?m)^- B, the baseline: `([0-9a-f]{40})`$")
	eptCLine = regexp.MustCompile("(?m)^- C, the repair: `([0-9a-f]{40})`$")
)

// eptParse reads the one block, which ends at the next heading of its own level or a higher one.
func eptParse(desc string) (eptBlock, error) {
	b := eptBlock{parts: map[string]string{}}
	part, last, intro, in, fence, found := "", "", "", false, false, 0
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
		case strings.HasPrefix(l, "# "), strings.HasPrefix(l, "## "):
			if in = l == eptHeading; in {
				found++
			}
		case !in:
		case strings.HasPrefix(l, "### "):
			part, last, intro = strings.TrimPrefix(l, "### "), "", ""
		default:
			b.parts[part] += l + "\n"
			if strings.TrimSpace(l) != "" {
				last, intro = l, last+"\n"+l
			}
		}
	}
	bs, cs := eptBLine.FindAllStringSubmatch(b.parts[eptCommits], -1), eptCLine.FindAllStringSubmatch(b.parts[eptCommits], -1)
	if found != 1 || fence || len(bs) != 1 || len(cs) != 1 {
		return b, fmt.Errorf("the PR description has %d %q blocks (open fence: %t) that name B %d times and C %d times, want one of each", found, eptHeading, fence, len(bs), len(cs))
	}
	b.b, b.c = bs[0][1], cs[0][1]
	for _, f := range b.fences {
		if f.part == eptCounted || f.part == eptReplaced {
			s, err := b.session(f)
			if err != nil {
				return b, fmt.Errorf("%s: %w", strings.TrimSpace(f.intro), err)
			}
			b.sessions = append(b.sessions, s)
		}
	}
	return b, nil
}

// fence is the one fence of a part whose text starts with first.
func (b eptBlock) fence(part, first string) (string, error) {
	var text []string
	for _, f := range b.fences {
		if f.part == part && strings.HasPrefix(f.text, first) {
			text = append(text, f.text)
		}
	}
	if len(text) != 1 {
		return "", fmt.Errorf("the part %q has %d fences that start with %q, want one", part, len(text), first)
	}
	return text[0], nil
}

// eptSession is a quoted session; site has the lines of its commit.
type eptSession struct {
	log, commit, kind string
	n, code           int
	replaced          bool
	site              hscSite
	from, to          time.Time
	runs              []hscRun
}

var eptIntro = regexp.MustCompile("^\\*\\*`(proof-\\d)\\.log` session (\\d+): ([BC]) `([0-9a-f]{40})`, (plain|forced), `(\\w+)`(, replaced, redraw every 1 ms)?(, baseline \\(expected to fail\\))?\\*\\*\n" +
	"Host xd003, (\\S+) to (\\S+), exit code (\\d+), (\\d+) `--- PASS`, (\\d+) `--- FAIL`, (\\d+ of \\d+) runs pass the typing\\.$")

func (b eptBlock) session(f lorFence) (s eptSession, err error) {
	m := eptIntro.FindStringSubmatch(f.intro)
	if m == nil {
		return s, errors.New("the lines in front of the fence name no session")
	}
	s = eptSession{log: m[1], commit: m[3], kind: m[5], replaced: m[7] != ""}
	s.n, _ = strconv.Atoi(m[2])
	s.code, _ = strconv.Atoi(m[11])
	i := slices.IndexFunc(eptSites, func(x hscSite) bool { return x.test == m[6] })
	if i < 0 {
		return s, errors.New("a session of no repaired test")
	}
	sha := b.c
	if s.site = eptSites[i]; s.commit == "B" {
		s.site, sha = eptBase(s.site), b.b
	}
	if m[4] != sha || (s.commit == "B") != (m[8] != "") || s.replaced != (f.part == eptReplaced) || s.kind == "plain" && (s.commit == "B" || s.replaced) {
		return s, fmt.Errorf("the commit, the baseline or the part is not the one of a session at %s, %s", s.commit, sha)
	}
	var err1, err2 error
	s.from, err1 = time.Parse(time.RFC3339, m[9])
	s.to, err2 = time.Parse(time.RFC3339, m[10])
	if err := errors.Join(err1, err2); err != nil || !s.from.Before(s.to) {
		return s, fmt.Errorf("it ran from %s to %s: %v", m[9], m[10], err)
	}
	count, overlay := 20, ""
	if s.kind == "forced" {
		count, overlay = 10, `-overlay \S+\\ov\\`+s.commit+`\\`+s.site.name+`\\overlay\.json `
	}
	line, runs, _ := strings.Cut(f.text, "\n")
	cmd := regexp.MustCompile(fmt.Sprintf(`^go -C \S+\\wt-%s\\src\\harness test -tags scenario -count=%d %s-timeout 30m -v -run \^%s\$ \./internal/testkit/web$`, s.commit, count, overlay, s.site.test))
	if !cmd.MatchString(line) {
		return s, fmt.Errorf("its command is %s", line)
	}
	s.runs = hscRuns(runs)
	pass, fail := s.results()
	code := min(fail, 1)
	if len(s.runs) != count || pass+fail != count || s.code != code || m[12] != strconv.Itoa(pass) || m[13] != strconv.Itoa(fail) || m[14] != s.passed() {
		return s, fmt.Errorf("it quotes %d runs, %d passed and %d failed, %s past the typing, want %d that go with its line", len(s.runs), pass, fail, s.passed(), count)
	}
	return s, nil
}

func (s eptSession) results() (pass, fail int) {
	for _, r := range s.runs {
		switch {
		case r.test == s.site.test && r.result == "PASS":
			pass++
		case r.test == s.site.test && r.result == "FAIL":
			fail++
		}
	}
	return pass, fail
}

func (s eptSession) passed() string {
	n := 0
	for _, r := range s.runs {
		if s.site.passes(r) == nil {
			n++
		}
	}
	return fmt.Sprintf("%d of %d", n, len(s.runs))
}

// probed counts the runs with a valid PROBE forced line, and those that the probe's own limit
// ended. A run without a valid line must have ended in front of the typing.
func (s eptSession) probed() (valid, bound int, err error) {
	for i, r := range s.runs {
		var probes []string
		for _, p := range r.probes {
			if !strings.HasPrefix(p, eptBound) {
				probes = append(probes, p)
			}
		}
		if len(probes) < len(r.probes) {
			bound++
		}
		_, err := s.site.redraws(hscRun{probes: probes})
		if err == nil {
			valid++
		} else if len(r.probes) > 0 || !s.site.inFront(r) {
			return 0, 0, fmt.Errorf("%s, %d, run %d: %w", s.log, s.n, i+1, err)
		}
	}
	return valid, bound, nil
}

// row is the line of the table of sessions that the quoted session gives.
func (s eptSession) row() (string, error) {
	forced, limit, counted := "n/a", "n/a", "yes"
	if s.kind == "forced" {
		valid, bound, err := s.probed()
		if err != nil {
			return "", err
		}
		forced, limit = strconv.Itoa(valid), strconv.Itoa(bound)
	}
	if s.replaced {
		counted = "**no**; replaced, redraw every 1 ms"
	}
	if s.commit == "B" {
		counted += "; baseline (expected to fail)"
	}
	pass, fail := s.results()
	return fmt.Sprintf("| `%s.log` %d | %s | %s | %s | %d | %d | %d | %s | %s | %s | %s |", s.log, s.n, s.commit, s.kind, s.site.name, s.code, pass, fail, s.passed(), forced, limit, counted), nil
}

// all gives the counted sessions of one test at one commit as one.
func (b eptBlock) all(test, commit, kind string) (all eptSession, sessions int) {
	for _, s := range b.sessions {
		if s.site.test == test && s.commit == commit && s.kind == kind && !s.replaced {
			sessions++
			s.runs = slices.Concat(all.runs, s.runs)
			all = s
		}
	}
	return all, sessions
}

// proves is P-277 (4) at C: enough runs got to the typing, and each of them passes it, in (b)
// with its probe's line and not ended by its limit.
func (b eptBlock) proves() error {
	var errs []error
	for _, site := range eptSites {
		for _, want := range []struct {
			kind string
			runs int
		}{{"plain", 20}, {"forced", 10}} {
			s, _ := b.all(site.test, "C", want.kind)
			there := 0
			for i, r := range s.runs {
				if site.inFront(r) {
					continue
				}
				there++
				err := site.passes(r)
				if want.kind == "forced" {
					_, probe := site.redraws(r)
					err = errors.Join(err, probe)
				}
				if err != nil {
					errs = append(errs, fmt.Errorf("%s, %s at C, run %d: %w", site.name, want.kind, i+1, err))
					continue
				}
				for _, l := range r.failures(site.file) {
					fmt.Printf("    | %s, %s, run %d, behind the typing: %s:%d: %s\n", site.name, want.kind, i+1, l.file, l.line, l.text)
				}
			}
			if there < want.runs {
				errs = append(errs, fmt.Errorf("%s: %d %s runs at C got to the typing, want at least %d", site.name, there, want.kind, want.runs))
			}
		}
	}
	return errors.Join(errs...)
}

// baseline is the result of P-277 (4) at B for one test, over its counted sessions together.
// lost leaves out a run with a PROBE bound line, since it wants the forced line alone.
func (b eptBlock) baseline(site hscSite) (string, error) {
	s, sessions := b.all(site.test, "B", "forced")
	n := s.site.lost(s.runs)
	switch {
	case n > 0:
		return fmt.Sprintf("**shown**: %d of %d runs fail at the typing or its wait", n, len(s.runs)), nil
	case sessions >= 2:
		return fmt.Sprintf("**not shown**: 0 of %d runs fail at the typing or its wait", len(s.runs)), nil
	}
	return "", fmt.Errorf("%s: no failure in %d counted sessions at B, and one more is due", site.name, sessions)
}

var (
	eptResultRow  = regexp.MustCompile("(?m)^\\| `TestLane.*$")
	eptSessionRow = regexp.MustCompile("(?m)^\\| `proof-\\d\\.log` \\d+ .*$")
)

// based holds the block's table of results to the sessions.
func (b eptBlock) based() error {
	var want []string
	for _, site := range eptSites {
		result, err := b.baseline(site)
		if err != nil {
			return err
		}
		plain, _ := b.all(site.test, "C", "plain")
		forced, _ := b.all(site.test, "C", "forced")
		atB, _ := b.all(site.test, "B", "forced")
		_, bound, err := atB.probed()
		if err != nil {
			return err
		}
		want = append(want, fmt.Sprintf("| `%s` | %s pass | %s pass | %s | %d |", site.test, plain.passed(), forced.passed(), result, bound))
	}
	return sabSame("the rows of the block's results", eptResultRow.FindAllString(b.parts[eptResult], -1), want...)
}

// clean: where the sessions ran, and that the table of them has their numbers.
func (b eptBlock) clean() error {
	for _, l := range []string{"clean detached worktrees of B and C, go1.27.5 windows/amd64, `GOWORK=off`, `DSH_TEST_RECONNECT_SCALE=0.05`", "and `PROBE=forced` in the forced sessions only."} {
		if strings.Count(b.parts[eptTable], l) != 1 {
			return fmt.Errorf("the block does not say %q once of its sessions", l)
		}
	}
	var want []string
	for _, s := range b.sessions {
		row, err := s.row()
		if err != nil {
			return err
		}
		want = append(want, row)
	}
	return sabSame("the rows of the table of sessions", eptSessionRow.FindAllString(b.parts[eptTable], -1), want...)
}

func (b eptBlock) allProbed() error {
	var errs []error
	n := 0
	for _, s := range b.sessions {
		if s.kind == "forced" {
			n++
			_, _, err := s.probed()
			errs = append(errs, err)
		}
	}
	if n == 0 {
		errs = append(errs, errors.New("the block quotes no forced session"))
	}
	return errors.Join(errs...)
}

// tenMS: the probe is scenario 1's, and only sessions made after those with the first probe,
// which redrew every 1 ms, are counted (P-277 (4) (b)).
func (b eptBlock) tenMS() error {
	probe, err := b.fence(eptProbes, "//go:build scenario\n")
	if err != nil {
		return err
	}
	if probe != eptProbe || !strings.Contains(b.parts[eptProbes], fmt.Sprintf("SHA-256 `%x`", sha256.Sum256([]byte(eptProbe)))) {
		return errors.New("the block's probe, or the hash it gives, is not that of the probe of scenario 1")
	}
	if err := eptOrder(probe, "setInterval(() => {", "htmx.swap(document.body, html, {swapStyle: 'none'});", " }, 10);", "time.AfterFunc(laneWait, "); err != nil {
		return err
	}
	for _, old := range b.sessions {
		for _, s := range b.sessions {
			if old.replaced && s.kind == "forced" && !s.replaced && s.from.Before(old.to) {
				return fmt.Errorf("%s, %d is counted and started before %s, %d ended, which redrew every 1 ms", s.log, s.n, old.log, old.n)
			}
		}
	}
	return nil
}

var (
	eptNone   = regexp.MustCompile(`(?m)^Time of the search: (\S+)\. Calls found: \*\*none\*\*\.$`)
	eptRead   = regexp.MustCompile(`updated since (\S+) \(.*?(\d+) failure\) for .with given id.:`)
	eptJobRow = regexp.MustCompile(`(?m)^\| (\d{11}) \| \d+ \| \d+ browser lane \([\w-]+\) \| [1-9]\d* \| (\d+) \|$`)
)

// eptSince is the last read of Stage 22.20, where the search of P-277 (5) begins.
var eptSince = time.Date(2026, 12, 30, 10, 21, 27, 0, time.UTC)

// searched is P-277 (5): the time of the search and "none", with no hit in any failed job.
func (b eptBlock) searched() error {
	text := b.parts[eptSearch]
	at, read := eptNone.FindAllStringSubmatch(text, -1), eptRead.FindAllStringSubmatch(text, -1)
	if len(at) != 1 || len(read) != 1 {
		return fmt.Errorf("the block does not give one time and the result none of one search:\n%s", text)
	}
	made, err1 := time.Parse(time.RFC3339, at[0][1])
	since, err2 := time.Parse(time.RFC3339, read[0][1])
	if err := errors.Join(err1, err2); err != nil || since.After(eptSince) || !made.After(since) {
		return fmt.Errorf("the search of %s reads from %s, want from %s at the latest: %v", at[0][1], read[0][1], eptSince, err)
	}
	failed := map[string]bool{}
	for _, r := range eptJobRow.FindAllStringSubmatch(text, -1) {
		if failed[r[1]] = true; r[2] != "0" {
			return fmt.Errorf("the search found none and has a hit: %s", r[0])
		}
	}
	if strconv.Itoa(len(failed)) != read[0][2] {
		return fmt.Errorf("the search lists %d failed runs, it read %s", len(failed), read[0][2])
	}
	return nil
}

var eptRunAt = regexp.MustCompile("(?m)^`harness-browser-lane\\.yml` run (\\d+) \\(`\\w+`\\), attempt ([1-3]), `success`\\. Head `([0-9a-f]{40})`")

// ---- the steps ----

type eptWorld struct {
	s         *mcrSuite
	pts       *ptsWorld
	dir, base string // the checkout of the head, and its merge base with origin/main

	overlays []string
	sessions []mcrRun

	changed []string
	texts   map[string][2]string // each of the two files at the two commits that are compared
	diff    string

	block       eptBlock
	atC         string // git merge-base <C> origin/main
	ancestor    mcrRun
	later       []string
	numstat     string
	hosted      lorHostedRun
	hostedHead  string
	hostedTries string
}

// fetched has the PR's head in this clone, which the squash merge leaves off main, fetches
// origin/main and takes the merge base from it.
func (w *eptWorld) fetched() error {
	has, err := w.s.run(w.s.root, nil, "git", "cat-file", "-e", eptHead+"^{commit}")
	if err == nil && has.code != 0 {
		_, err = w.s.git("fetch", "--quiet", "--no-tags", "origin", fmt.Sprintf("refs/pull/%d/head", eptPR))
	}
	if err != nil {
		return err
	}
	// With s.head set, Stage 22.1's step only fetches origin/main.
	w.s.head = eptHead
	if err := (&mcrRepair{s: w.s}).fetched(); err != nil {
		return err
	}
	out, err := w.s.git("merge-base", "origin/main", eptHead)
	w.base = strings.TrimSpace(out)
	fmt.Printf("    | X %s, M %s\n", eptHead, w.base)
	return err
}

// live finds the stage's one PR on GitHub, holds the pinned head to it and reads its block.
func (w *eptWorld) live() error {
	if _, err := w.s.gh("auth", "status"); err != nil {
		return err
	}
	out, err := w.s.gh("pr", "list", "--repo", mcrSlug, "--head", eptBranch, "--state", "all", "--json", "number,headRefOid")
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
	if len(prs) != 1 || prs[0].Number != eptPR || prs[0].HeadRefOid != eptHead {
		return fmt.Errorf("the PRs of %s are %+v, want #%d alone with the head %s", eptBranch, prs, eptPR, eptHead)
	}
	w.s.pr = eptPR
	if err := w.fetched(); err != nil {
		return err
	}
	desc, err := w.s.description()
	if err != nil {
		return err
	}
	w.block, err = eptParse(desc)
	fmt.Printf("    | B %s, C %s, %d sessions\n", w.block.b, w.block.c, len(w.block.sessions))
	return err
}

func (w *eptWorld) lay() error {
	// go ignores an overlay entry under a Windows 8.3 name.
	tmp, err := filepath.EvalSymlinks(w.s.t.TempDir())
	if err != nil {
		return err
	}
	for _, s := range eptSites {
		file, err := eptOverlay(w.dir, tmp, s)
		if err != nil {
			return fmt.Errorf("the overlay of %s: %w", s.name, err)
		}
		w.overlays = append(w.overlays, file)
	}
	return nil
}

func (w *eptWorld) force() error {
	for i, s := range eptSites {
		fmt.Printf("    | session %d/%d: %s\n", i+1, len(eptSites), s.name)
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

func (w *eptWorld) each(judge func(mcrRun, hscSite) error) error {
	if len(w.sessions) != len(eptSites) {
		return fmt.Errorf("%d sessions ran, want %d", len(w.sessions), len(eptSites))
	}
	var errs []error
	for i, s := range eptSites {
		if err := judge(w.sessions[i], s); err != nil {
			errs = append(errs, fmt.Errorf("%w\n%s", err, w.sessions[i].out))
		}
	}
	return errors.Join(errs...)
}

func eptTyped(r mcrRun, s hscSite) error {
	runs := hscRuns(r.out)
	for i, run := range runs {
		for _, l := range run.failures(s.file) {
			fmt.Printf("    | %s, run %d: %s:%d: %s\n", s.name, i+1, l.file, l.line, l.text)
		}
	}
	return s.held(runs, r.code, 10)
}

func (w *eptWorld) runDiff() error {
	out, err := w.s.git("diff", "--name-only", w.base, eptHead, "--", ".", ":(exclude)"+eptE2E+"*", ":(exclude)src/harness/test/e2e/harness-DSH-M5/testdata/ept/*")
	w.changed = strings.Fields(out)
	return err
}

// readBoth reads the two files, and what changed in the web testkit, at two commits.
func (w *eptWorld) readBoth(base, head string) (err error) {
	w.texts = map[string][2]string{}
	for _, s := range eptSites {
		before, err1 := w.s.git("show", base+":"+lorWeb+s.file)
		now, err2 := w.s.git("show", head+":"+lorWeb+s.file)
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		w.texts[s.file] = [2]string{before, now}
	}
	if w.diff, err = w.s.git("diff", "--no-ext-diff", "--no-color", "-U0", base, head, "--", lorWeb); err != nil {
		return err
	}
	w.numstat, err = w.s.git("diff", "--no-ext-diff", "--numstat", base, head, "--", lorWeb)
	return err
}

func (w *eptWorld) files(judge func(s hscSite, base, head string) error) error {
	var errs []error
	for _, s := range eptSites {
		if err := judge(s, w.texts[s.file][0], w.texts[s.file][1]); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.file, err))
		}
	}
	return errors.Join(errs...)
}

// settled: C is on the branch at B, and nothing behind it changes what was proved.
func (w *eptWorld) settled() error {
	if err := errors.Join(sabSame("the merge base of C and origin/main", []string{w.atC}, w.block.b), ptsZero(w.ancestor)); err != nil {
		return err
	}
	for _, sha := range w.later {
		out, err := w.s.git("show", "--format=", "--name-only", sha, "--", "src/harness")
		if err != nil {
			return err
		}
		for _, path := range strings.Fields(out) {
			if !strings.HasPrefix(path, eptE2E) {
				return fmt.Errorf("%s, after C, changes %s", sha, path)
			}
		}
	}
	out, err := w.s.git(append([]string{"diff", "--name-only", w.block.c, eptHead, "--"}, eptFiles()...)...)
	return errors.Join(err, sabSame("the files of the proof that differ between C and X", strings.Fields(out)))
}

// noOther: the search found none, and the diff from B to C is the block's and takes away only
// the typing and the press of the two repaired places.
func (w *eptWorld) noOther() error {
	numstat, err := w.block.fence(eptCommits, "")
	if err != nil {
		return err
	}
	return errors.Join(w.block.searched(), sabSame("the numstat of the block", strings.Split(numstat, "\n"), strings.Split(w.numstat, "\n")...),
		w.files(func(s hscSite, base, head string) error {
			lost, err1 := lorGone(base, head, eptTypes)
			added, err2 := lorGone(head, base, eptTypes)
			return errors.Join(err1, err2, sabSame("the calls added", added),
				sabSame("the calls gone", lost, s.test+`: typeIn("`+eptField+`", endpoint)`, s.test+`: click("`+eptField+`-save")`))
		}))
}

func (w *eptWorld) readHosted() error {
	m := eptRunAt.FindAllStringSubmatch(w.block.parts[eptHosted], -1)
	if len(m) != 1 {
		return fmt.Errorf("the block names the hosted runs %q, want one", m)
	}
	w.hostedTries, w.hostedHead = m[0][2], m[0][3]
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
func (w *eptWorld) hostedAtC() error {
	if err := w.hosted.proves(w.hostedHead); err != nil {
		return err
	}
	if n := strconv.Itoa(w.hosted.Attempt); n != w.hostedTries {
		return fmt.Errorf("the hosted run is at attempt %s, the block says %s", n, w.hostedTries)
	}
	if w.hostedHead == w.block.c {
		return nil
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
	onBranch, err2 := w.s.git("merge-base", w.hostedHead, eptHead)
	merged, err3 := w.s.git("merge-tree", "--write-tree", shas[1], shas[2]) // exits 1 on a conflict
	tree, err4 := w.s.git("rev-parse", w.hostedHead+"^{tree}")
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return err
	}
	return sabSame("main's commit, the hosted head on the branch and its tree", strings.Fields(onMain+onBranch+tree), shas[2], w.hostedHead, strings.TrimSpace(merged))
}

func InitializeScenario_rehearsal_finding_repair_recovery_browser_lane_sharing_endpoint_typing_repair_on_main(ctx *godog.ScenarioContext) {
	(&mcrTrace{}).register(ctx, ept.kw)
	step := func(text string, fn func() error) { ctx.Step("^"+regexp.QuoteMeta(text)+"$", fn) }
	w := &eptWorld{s: ept, pts: &ptsWorld{s: ept}}

	step("the Windows lane machine with its Chrome and Go 1.27.5", (&lorWorld{s: ept}).machine)
	step("a clean checkout of this stage's PR head", func() (err error) {
		if err := w.fetched(); err != nil {
			return err
		}
		w.dir, err = w.pts.checkout(eptHead)
		return err
	})
	step(`outside it one overlay for each of the two tests, which redraws "#settings-sharing" through "htmx.swap" every 10 ms with the markup it has at that moment, from before the typing until the press on Save has returned or 60 s have passed`, w.lay)
	step(`"TestLaneFirstRunWithoutCSPViolations" and "TestLaneSettingsProvidersFromAFreshHome" run with "PROBE=forced" and "-count=10", one session for each, which is made again at most twice when a run ended in front of the typing`, w.force)
	step("in both sessions all 10 runs pass the typing, and each failure behind it is named", func() error { return w.each(eptTyped) })
	step(`every run has its one line "PROBE forced <site> redraws=<n> err=<nil>" with <n> of at least 1`, func() error {
		return w.each(func(r mcrRun, s hscSite) error { _, _, err := s.probed(hscRuns(r.out), false); return err })
	})
	step(`no run has a "PROBE bound" line`, func() error {
		return w.each(func(r mcrRun, s hscSite) error {
			if strings.Contains(r.out, eptBound) {
				return fmt.Errorf("%s: the probe's limit ended a run", s.name)
			}
			return nil
		})
	})

	step("this stage's PR head X, with origin/main fetched and M their merge base", w.fetched)
	step(`"git diff --name-only <M> <X>" runs, leaving out this stage's e2e files`, w.runDiff)
	step("the two files are read at both", func() error { return w.readBoth(w.base, eptHead) })
	step(`the diff lists "lane_first_run_test.go" and "settings_providers_test.go" under src/harness/internal/testkit/web/ and nothing else`, func() error {
		return sabSame("the files of the PR", w.changed, eptFiles()...)
	})
	step(`no SendKeys, typeIn or click on "sharing-model-request-endpoint" or its Save is left in the two files`, func() error {
		return w.files(func(_ hscSite, _, head string) error { return eptUntyped(head) })
	})
	step(`no added line holds "t.Skip", "time.Sleep" or a new time limit`, func() error { return lorAdds(w.diff) })
	step("every waitFor, wait, t.Error, t.Errorf, t.Fatal and t.Fatalf of M is still there under the same conditions", func() error {
		return w.files(func(_ hscSite, base, head string) error { return eptKept(base, head) })
	})
	step("each file has one new wait, whose expression calls lanePress, asks for a bound form, and sets the field and checks its value", func() error { return w.files(eptSets) })
	step("lanePress asks for that before it marks the window and makes its one press", func() error {
		src, err := w.s.git("show", eptHead+":"+lorWeb+hscTerm)
		if err != nil {
			return err
		}
		return eptPresses(src)
	})

	step("this stage's PR, read live with its block, and origin/main fetched", w.live)
	step(`"git merge-base <C> origin/main" runs`, func() error {
		out, err := w.s.git("merge-base", w.block.c, "origin/main")
		w.atC = strings.TrimSpace(out)
		return err
	})
	step(`"git merge-base --is-ancestor <C> <X>" runs`, func() (err error) {
		w.ancestor, err = w.s.run(w.s.root, nil, "git", "merge-base", "--is-ancestor", w.block.c, eptHead)
		return err
	})
	step(`"git log --first-parent --no-merges --format=%H <C>..<X> -- src/harness" runs`, func() error {
		out, err := w.s.git("log", "--first-parent", "--no-merges", "--format=%H", w.block.c+".."+eptHead, "--", "src/harness")
		w.later = strings.Fields(out)
		return err
	})
	step(`"git diff <B> <C> -- src/harness/internal/testkit/web" is read`, func() error { return w.readBoth(w.block.b, w.block.c) })
	step(`the hosted run that the block names is read with "gh run view"`, w.readHosted)
	step("the first prints B, the second exits 0, the third lists only this stage's e2e commits, and X has the two files of C", w.settled)
	step(`the block has the time of its search for other calls and its result "none", and the diff from B to C changes no call but the two repaired ones`, w.noOther)
	step("the block's sessions ran in clean checkouts of B and C, and its result lines, exit codes and tables go with the runs it quotes", func() error { return w.block.clean() })
	step("it quotes for C at least 20 plain runs and 10 forced runs of each test that got to the typing, and each of them passes it", func() error { return w.block.proves() })
	step(`for each test its result at B is the one that all counted sessions at B give together, "shown" or, after two of them, "not shown"`, func() error { return w.block.based() })
	step(`every forced run that got to the probe has its line with at least one redraw and "err=<nil>"`, func() error { return w.block.allProbed() })
	step("the block's probe is the one that scenario 1 uses and redraws every 10 ms, every counted forced session was made after the last one with a redraw every 1 ms, and none of those is counted", func() error { return w.block.tenMS() })
	step(`the hosted run's head is C or a clean merge of main on top of it, with both jobs "success" in at most 3 attempts`, w.hostedAtC)
}

func TestE2E_rehearsal_finding_repair_recovery_browser_lane_sharing_endpoint_typing_repair_on_main(t *testing.T) {
	kw, err := mcrKeywords(eptName + ".feature")
	if err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	root, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		t.Fatalf("fail (preflight: service:repo-files): %v", err)
	}
	ept = &mcrSuite{t: t, root: filepath.Clean(strings.TrimSpace(string(root))), kw: kw, worktrees: map[string]string{}}
	suite := godog.TestSuite{
		Name:                eptName,
		ScenarioInitializer: InitializeScenario_rehearsal_finding_repair_recovery_browser_lane_sharing_endpoint_typing_repair_on_main,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"rehearsal_finding_repair_recovery_browser_lane_sharing_endpoint_typing_repair_on_main.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the browser lane sharing endpoint typing repair scenarios failed")
	}
}

// ---- the judges refuse ----

// eptQuoted is a block's session of the first site as the PR writes it, one run for each of runs.
func eptQuoted(n int, commit, kind, tag, from, to string, runs []string) string {
	s, sha, count, overlay := eptSites[0], strings.Repeat("c", 40), 20, ""
	if commit == "B" {
		s, sha, tag = eptBase(s), strings.Repeat("b", 40), tag+", baseline (expected to fail)"
	}
	if kind == "forced" {
		count, overlay = 10, `-overlay E:\ov\`+commit+`\first-run\overlay.json `
	}
	text := strings.Join(runs, "")
	q := eptSession{site: s, runs: hscRuns(text)}
	pass, fail := q.results()
	return fmt.Sprintf("**`proof-1.log` session %d: %s `%s`, %s, `%s`%s**\n\nHost xd003, 2026-12-30T%s:00Z to 2026-12-30T%s:00Z, exit code %d, %d `--- PASS`, %d `--- FAIL`, %s runs pass the typing.\n\n```text\n"+
		`go -C E:\wt-%s\src\harness test -tags scenario -count=%d %s-timeout 30m -v -run ^%s$ ./internal/testkit/web`+"\n\n%s```\n\n",
		n, commit, sha, kind, s.test, tag, from, to, min(fail, 1), pass, fail, q.passed(), commit, count, overlay, s.test, text)
}

const (
	eptOK      = "--- PASS: TestLaneFirstRunWithoutCSPViolations (3.00s)\n"
	eptFail    = "--- FAIL: TestLaneFirstRunWithoutCSPViolations (9.00s)\n"
	eptLine    = "    once.go:78: PROBE forced first-run redraws=3 err=<nil>\n"
	eptLimited = "    ept_probe_test.go:71: PROBE bound first-run: the typing and the press have not returned after 1m0s of redraws\n"
	eptLost    = "    lane_first_run_test.go:57: type in sharing-model-request-endpoint: gone\n"
)

func eptDesc(sessions string) string {
	return eptHeading + "\n\n### " + eptCommits + "\n\n- B, the baseline: `" + strings.Repeat("b", 40) + "`\n- C, the repair: `" + strings.Repeat("c", 40) + "`\n\n### " + eptCounted + "\n\n" + sessions + "## Another block\n"
}

func TestEptSessionThatDoesNotGoWithItsLinesIsRefused(t *testing.T) {
	good := eptQuoted(1, "C", "plain", "", "07:00", "07:10", slices.Repeat([]string{eptOK}, 20))
	if b, err := eptParse(eptDesc(good)); err != nil || len(b.sessions) != 1 {
		t.Fatalf("a good session gives %d sessions, %v", len(b.sessions), err)
	}
	for _, c := range []struct{ name, old, new string }{
		{"a run is missing", eptOK, ""},
		{"a run failed and its line says it passed", eptOK, eptLost + eptFail},
		{"another exit code", "exit code 0", "exit code 1"},
		{"another count of passes past the typing", "20 of 20", "19 of 20"},
		{"another commit", strings.Repeat("c", 40) + "`, plain", strings.Repeat("d", 40) + "`, plain"},
		{"the worktree of B", `\wt-C\`, `\wt-B\`},
		{"another test in the command", "^TestLaneFirstRunWithoutCSPViolations$", "^TestLaneOther$"},
		{"a replaced session among the counted ones", "Violations`**", "Violations`, replaced, redraw every 1 ms**"},
		{"it ended before it began", "07:10:00Z", "06:10:00Z"},
	} {
		bad := strings.Replace(good, c.old, c.new, 1)
		if bad == good {
			t.Fatalf("%s: nothing was changed", c.name)
		}
		if _, err := eptParse(eptDesc(bad)); err == nil {
			t.Errorf("%s: the block was read", c.name)
		}
	}
}

func TestEptRunThatDidNotPassTheTypingProvesNothing(t *testing.T) {
	site := eptSites[0]
	defer func(all []hscSite) { eptSites = all }(eptSites)
	eptSites = eptSites[:1]
	const behind = "    lane_first_run_test.go:67: no enabled toggle\n"
	for _, c := range []struct {
		name  string
		first string // the first of the ten forced runs
		more  int    // passing runs of one more session
		pass  bool
	}{
		{"passed", eptLine + eptOK, 0, true},
		{"failed behind the typing", eptLine + behind + eptFail, 0, true},
		{"failed at the wait for the stored endpoint", eptLine + "    lane_first_run_test.go:66: waited\n" + eptFail, 0, false},
		{"ended by the probe's limit", eptLimited + eptLine + behind + eptFail, 0, false},
		{"passed without its probe's line", eptOK, 0, false},
		{"passed without a redraw", strings.Replace(eptLine, "=3", "=0", 1) + eptOK, 0, false},
		{"ended in front of the typing", "    lane_first_run_test.go:50: no setup\n" + eptFail, 0, false},
		{"ended in front of the typing, with one more session", "    lane_first_run_test.go:50: no setup\n" + eptFail, 10, true},
	} {
		forced := func(first string, n int) eptSession {
			return eptSession{commit: "C", kind: "forced", site: site, runs: hscRuns(first + strings.Repeat(eptLine+eptOK, n))}
		}
		b := eptBlock{sessions: []eptSession{{commit: "C", kind: "plain", site: site, runs: hscRuns(strings.Repeat(eptOK, 20))}, forced(c.first, 9)}}
		if c.more > 0 {
			b.sessions = append(b.sessions, forced("", c.more))
		}
		if err := b.proves(); (err == nil) != c.pass {
			t.Errorf("%s: %v, want a pass: %t", c.name, err, c.pass)
		}
	}
}

func TestEptBaselineIsOneResultOverItsSessions(t *testing.T) {
	site := eptSites[0]
	none, lost, limited := eptLine+eptOK, eptLost+eptLine+eptFail, eptLimited+eptLine+eptLost+eptFail
	for _, c := range []struct {
		name     string
		sessions []string
		replaced int // the sessions at the start that do not count
		want     string
	}{
		{"shown at once", []string{none + lost}, 0, "**shown**: 1 of 2"},
		{"shown by the second session", []string{none, lost}, 0, "**shown**: 1 of 2"},
		{"not shown after two", []string{none, none}, 0, "**not shown**: 0 of 2"},
		{"only at the probe's limit", []string{limited, limited}, 0, "**not shown**: 0 of 2"},
		{"one session without a failure", []string{none}, 0, ""},
		{"a failure in a replaced session", []string{lost, none}, 1, ""},
		{"no session", nil, 0, ""},
	} {
		var b eptBlock
		for i, out := range c.sessions {
			b.sessions = append(b.sessions, eptSession{commit: "B", kind: "forced", site: eptBase(site), runs: hscRuns(out), replaced: i < c.replaced})
		}
		got, err := b.baseline(site)
		if (err == nil) != (c.want != "") || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestEptWeakenedRepairIsRefused(t *testing.T) {
	const head = "package web\nfunc TestLaneFirstRunWithoutCSPViolations(t *testing.T) {\n" +
		"\twait(\"the sharing section\", `x`)\n" +
		"\tr.waitFor(t, \"" + eptWait + "\", " + eptPress + "el(\"" + eptField + "\")+`?.defaultValue === '`+endpoint+`'`, `(() => {\n" +
		"  if (!b.form['htmx-internal-data']) return false;\n  const e = b.form.querySelector('#" + eptField + "');\n" +
		"  e.value = '`+endpoint+`';\n  e.dispatchEvent(new Event('input', {bubbles: true}));\n  return e.value === '`+endpoint+`';\n})()`))\n" +
		"\ttypeIn(\"setup-key\", endpoint)\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n"
	base := regexp.MustCompile(`(?s)\tr\.waitFor.*?\n\}\)\(\)`+"`"+`\)\)\n`).ReplaceAllLiteralString(head, "\ttypeIn(\""+eptField+"\", endpoint)\n\tclick(\""+eptField+"-save\")\n")
	judge := func(src string) error {
		return errors.Join(eptUntyped(src), eptKept(base, src), eptSets(eptSites[0], base, src))
	}
	if err := judge(head); err != nil {
		t.Fatalf("the repair is refused: %v", err)
	}
	for _, c := range []struct{ name, old, new string }{
		{"the typing is back", "\ttypeIn(\"setup-key\"", "\ttypeIn(\"" + eptField + "\", endpoint)\n\ttypeIn(\"setup-key\""},
		{"a wait is gone", "\twait(\"the sharing section\", `x`)\n", ""},
		{"an assertion runs under another condition", "if err != nil {", "if err != nil && late {"},
		{"no bound form is asked for", "  if (!b.form['htmx-internal-data']) return false;\n", ""},
		{"the value is checked before it is set", "  e.value = '`+endpoint+`';\n", "  return e.value === '`+endpoint+`';\n  e.value = '`+endpoint+`';\n"},
		{"the value is not checked", "return e.value === '`+endpoint+`';", "return true;"},
		{"no input event", "  e.dispatchEvent(new Event('input', {bubbles: true}));\n", ""},
		{"it is true at once on another page", "  const e =", "  if (!b.id) return true;\n  const e ="},
	} {
		bad := strings.Replace(head, c.old, c.new, 1)
		if bad == head {
			t.Fatalf("%s: nothing was changed", c.name)
		}
		if err := judge(bad); err == nil {
			t.Errorf("%s: the change was taken", c.name)
		}
	}
}

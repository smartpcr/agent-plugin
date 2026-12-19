//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"
)

// harness:DSH-M5 Stage 3.9 "Harness Gate Tests Within the Per Iteration Limit"
// (DH-S-50, PR #757, merged). The scenarios read the PR head H with full
// history, its description and evidence comments, DH-S-50.md on E and the
// measurement and session logs the stage left on the shared Windows lane
// machine (E:\work\lanes, or DSH_LANE_LOGS). They rerun only what is cheap: the
// guarded tests with DSH_GATE_SELF unset, the order-dependence test on F three
// times, and lanediag --check with a launcher built from origin/main. The 400 s
// P-52 run, the 56-minute guarded run and the 60-minute self gate are read from
// their logs, never rerun (standing rule: no full gate inside an iteration).

const gtplFeature = "senders_uploads_importer_and_updater_harness_gate_tests_within_the_per_iteration_limit.feature"

type gtplWorld struct {
	x, e, f       string
	lane          *gtplLaneRun
	st            int
	guarded       []gtplGuarded
	live          gtplRun
	chain         []string
	cases         map[string]string
	chainErrs     []error
	check         *gtplCheck
	recShow       string
	logAfter      string
	diffQuiet     int
	lsH           []string
	numstat, u0   string
	r2, ep        string
	r2Log, r2Rec  []byte
	l, l2         string
	partA, partB  string
	rootForgeText string
}

// ---------------------------------------------------------------------------
// Shared Givens.

func (w *gtplWorld) prReady() error {
	p, err := gtplReady()
	if err != nil {
		return err
	}
	e, err := gtplE()
	if err != nil {
		return err
	}
	w.e = e
	fmt.Printf("    PR #%s (%s) head %s, E = G %s\n", gtplPR, p.state, p.head[:8], e[:8])
	return nil
}

func (w *gtplWorld) scenarioX() error {
	if err := w.prReady(); err != nil {
		return err
	}
	x, err := gtplX()
	if err != nil {
		return err
	}
	w.x = x
	fmt.Printf("    X = %s\n", x)
	return nil
}

func (w *gtplWorld) xHolds312() error {
	s, err := gtplSquash("[impl] Operator Test Gate Commit on Main")
	if err != nil {
		return err
	}
	if s != gtplS312 {
		return fmt.Errorf("Stage 3.12's squash commit is %s, want %s", s, gtplS312)
	}
	return gtplMustAncestor(s, w.x)
}

func (w *gtplWorld) laneRunClean() error {
	l, err := gtplLane()
	if err != nil {
		return err
	}
	w.lane = l
	var errs []error
	if !gtplHasLine2(l.out, "commit: "+w.x) {
		errs = append(errs, fmt.Errorf("scenarios.out does not record commit: %s", w.x))
	}
	floor, err := gtplGoFloor(w.x)
	if err != nil {
		return err
	}
	if floor != gtplLaneGo {
		errs = append(errs, fmt.Errorf("src/harness/go.mod at X is go %s, lane Go is %s", floor, gtplLaneGo))
	}
	if !strings.Contains(l.out, "go: go version go"+gtplLaneGo+" ") {
		errs = append(errs, fmt.Errorf("scenarios.out does not record go version go%s", gtplLaneGo))
	}
	for _, want := range []string{"worktree dirty lines before: 0", "worktree dirty lines after: 0", "S39 SCENARIOS DONE"} {
		if !strings.Contains(l.out, want) {
			errs = append(errs, fmt.Errorf("scenarios.out has no %q", want))
		}
	}
	if !strings.Contains(l.ps1, "git -C $wt rev-parse HEAD") || !strings.Contains(l.ps1, "git -C $wt status --porcelain") {
		errs = append(errs, errors.New("the runner does not record the worktree's HEAD and dirty lines"))
	}
	wt := regexp.MustCompile(`\$wt = '([^']+)'`).FindStringSubmatch(l.ps1)
	chain, err := gtplBlock("Scenario commit and chain X..E (")
	if err != nil {
		return err
	}
	if wt == nil || !strings.Contains(chain, "`"+wt[1]+"`, `git worktree add --detach` at X, 0 dirty lines") {
		errs = append(errs, errors.New("the chain block does not record the runner's worktree as a fresh git worktree add --detach of X"))
	}
	first := strings.Index(l.ps1, "& go -C")
	if rm := strings.Index(l.ps1, "Remove-Item Env:DSH_GATE_SELF"); rm < 0 || rm > first {
		errs = append(errs, errors.New("the runner does not unset DSH_GATE_SELF before its first go command"))
	}
	logs, _ := filepath.Glob(filepath.Join(gtplLanes(), "lanerun-s39-"+l.x7+"-*.txt"))
	if len(logs) != 1 {
		errs = append(errs, fmt.Errorf("want one lanerun-s39-%s-*.txt launcher log, found %d", l.x7, len(logs)))
	} else {
		b, err := os.ReadFile(logs[0])
		if err != nil {
			return err
		}
		_, prev, err := gtplSeal(b)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", logs[0], err))
		case prev != "lanerun: exit 0" || !strings.Contains(string(b), "s39-"+l.x7+"-scenarios.ps1"):
			errs = append(errs, fmt.Errorf("%s does not run the scenarios runner to lanerun: exit 0", logs[0]))
		}
	}
	return errors.Join(errs...)
}

func gtplHasLine2(text, line string) bool {
	for _, l := range strings.Split(text, "\n") {
		if strings.HasSuffix(strings.TrimSpace(l), line) {
			return true
		}
	}
	return false
}

func (w *gtplWorld) selfTimeoutX() error {
	st, err := gtplSelfTimeout(w.x)
	if err != nil {
		return err
	}
	w.st = st
	fmt.Printf("    selfTimeout at X: %d minutes\n", st)
	return nil
}

func (w *gtplWorld) cmdOf(log string) (gtplPS1Cmd, error) {
	c, ok := w.lane.cmds[log]
	if !ok {
		return c, fmt.Errorf("the runner has no go command writing s39-%s-%s.log", w.lane.x7, log)
	}
	if c.gowork != "off" {
		return c, fmt.Errorf("the runner's %s command ran without GOWORK=off", log)
	}
	return c, nil
}

func (w *gtplWorld) readLog(name string) func() error {
	return func() error {
		if w.lane == nil {
			l, err := gtplLane()
			if err != nil {
				return err
			}
			w.lane = l
		}
		if strings.TrimSpace(w.lane.logs[name]) == "" {
			return fmt.Errorf("s39-%s-%s.log is empty", w.lane.x7, name)
		}
		_, err := w.lane.end(name)
		return err
	}
}

// ---------------------------------------------------------------------------
// Scenario: Plain go test fits the per-iteration limit.

func (w *gtplWorld) forgeCommand() error {
	c, err := w.cmdOf("forge")
	if err != nil {
		return err
	}
	if c.self != "" {
		return fmt.Errorf("the forge command ran with DSH_GATE_SELF=%s", c.self)
	}
	if c.cmd != gtplP52 {
		return fmt.Errorf("the runner ran\n  %s\nnot Forge's per-iteration command\n  %s", c.cmd, gtplP52)
	}
	doc, err := gtplShowText(w.e, gtplDHS50)
	if err != nil {
		return err
	}
	if !strings.Contains(doc, "`GOWORK=off "+gtplP52+"`") {
		return errors.New("DH-S-50.md's command 2 is not Forge's per-iteration command")
	}
	return nil
}

func (w *gtplWorld) forgeExit() error {
	code, err := w.lane.end("forge")
	if err != nil {
		return err
	}
	log := w.lane.logs["forge"]
	txt, v, err := gtplRootOK(log)
	if err != nil {
		return err
	}
	w.rootForgeText = txt
	var errs []error
	if code != 0 {
		errs = append(errs, fmt.Errorf("the forge command exited %d", code))
	}
	if v > 1200 {
		errs = append(errs, fmt.Errorf("root package ok %s s is over 1200 s", txt))
	}
	for _, l := range strings.Split(log, "\n") {
		if strings.HasPrefix(l, "FAIL") || strings.HasPrefix(l, "--- FAIL") || strings.HasPrefix(l, "panic:") {
			errs = append(errs, fmt.Errorf("forge log line %q", l))
		}
	}
	fmt.Printf("    forge exit %d, root ok %s s\n", code, txt)
	return errors.Join(errs...)
}

func (w *gtplWorld) forgeRecorded() error {
	rows, err := gtplResults()
	if err != nil {
		return err
	}
	if !strings.Contains(rows[gtplTitles[0]], "root `ok` "+w.rootForgeText+" s") {
		return fmt.Errorf("DH-S-50.md's row does not record root ok %s s: %s", w.rootForgeText, rows[gtplTitles[0]])
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Guarded tests run under the self gate.

func (w *gtplWorld) guardedTable() error {
	g, err := gtplGuardedTable()
	if err != nil {
		return err
	}
	w.guarded = g
	files := map[string]string{}
	var errs []error
	for _, t := range g {
		src, ok := files[t.file]
		if !ok {
			if src, err = gtplShowText(w.x, "tools/harness-gate/"+t.file); err != nil {
				return err
			}
			files[t.file] = src
		}
		_, body, ok := strings.Cut(src, "\nfunc "+t.name+"(t *testing.T) {\n")
		if !ok {
			errs = append(errs, fmt.Errorf("%s is not declared in %s at X", t.name, t.file))
			continue
		}
		first := ""
		for _, l := range strings.Split(body, "\n") {
			if first = strings.TrimSpace(l); first != "" {
				break
			}
		}
		if first != "requireSelfGate(t)" {
			errs = append(errs, fmt.Errorf("%s's first statement at X is %q, not requireSelfGate(t)", t.name, first))
		}
	}
	fmt.Printf("    %d guarded tests, each guarded by requireSelfGate(t) at X\n", len(g))
	return errors.Join(errs...)
}

func (w *gtplWorld) readGuardedSelf() error { return w.readLog("guarded-self")() }

func (w *gtplWorld) runGuardedUnset() error {
	wt, err := gtplWorktree(w.x)
	if err != nil {
		return err
	}
	re := "^(" + strings.Join(gtplGuardedNames(w.guarded), "|") + ")$"
	w.live, err = gtplGoTest(wt, 30*time.Minute, "-count=1", "-v", "-timeout", strconv.Itoa(w.st)+"m", "-run", re, ".")
	if err != nil {
		return err
	}
	fmt.Printf("    $ GOWORK=off go -C tools/harness-gate test -count=1 -v -timeout %dm -run '<%d names>' .  (DSH_GATE_SELF unset) -> exit %d in %s\n", w.st, len(w.guarded), w.live.code, w.live.took.Round(time.Second))
	return gtplCleanTree(wt, w.x)
}

func (w *gtplWorld) guardedUsedTable() error {
	names := gtplGuardedNames(w.guarded)
	if !slices.Equal(w.lane.guarded, names) {
		return fmt.Errorf("the runner's $guarded names (%d) differ from DH-S-50.md's table (%d)", len(w.lane.guarded), len(names))
	}
	if !strings.Contains(w.lane.out, fmt.Sprintf("guarded names: %d", len(names))) {
		return errors.New("scenarios.out does not count the table's names")
	}
	if w.lane.st < w.st {
		return fmt.Errorf("the runner's -timeout %dm is under selfTimeout %d minutes", w.lane.st, w.st)
	}
	for _, log := range []string{"guarded-unset", "guarded-self"} {
		c, err := w.cmdOf(log)
		if err != nil {
			return err
		}
		want := fmt.Sprintf("go -C tools/harness-gate test -count=1 -v -timeout %dm -run $guarded .", w.lane.st)
		if c.cmd != want || !c.timeoutST {
			return fmt.Errorf("the %s command is %q, want %q with -timeout from gates.go", log, c.cmd, want)
		}
	}
	return nil
}

func (w *gtplWorld) guardedPass() error {
	c, err := w.cmdOf("guarded-self")
	if err != nil {
		return err
	}
	if c.self != "1" {
		return fmt.Errorf("the guarded-self command ran with DSH_GATE_SELF=%q", c.self)
	}
	log := w.lane.logs["guarded-self"]
	v := gtplVerdicts(log)
	var errs []error
	for _, n := range gtplGuardedNames(w.guarded) {
		if !slices.Equal(v[n], []string{"PASS"}) {
			errs = append(errs, fmt.Errorf("%s: verdicts %v, want one PASS", n, v[n]))
		}
	}
	if strings.Contains(log, "--- SKIP") || strings.Contains(log, "--- FAIL") {
		errs = append(errs, errors.New("the guarded-self log has a --- SKIP or --- FAIL line"))
	}
	return errors.Join(errs...)
}

func (w *gtplWorld) guardedNoPanic() error {
	log := w.lane.logs["guarded-self"]
	if strings.Contains(log, "panic: test timed out") {
		return errors.New("the guarded-self log prints panic: test timed out")
	}
	code, err := w.lane.end("guarded-self")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the guarded-self command exited %d", code)
	}
	txt, v, err := gtplRootOK(log)
	if err != nil {
		return err
	}
	if v > float64(w.st*60) {
		return fmt.Errorf("ok %s s is over selfTimeout %d s", txt, w.st*60)
	}
	fmt.Printf("    guarded-self ok %s s, at most %d s\n", txt, w.st*60)
	return nil
}

func (w *gtplWorld) guardedSkipBoth() error {
	names := gtplGuardedNames(w.guarded)
	c, err := w.cmdOf("guarded-unset")
	if err != nil {
		return err
	}
	if c.self != "" {
		return fmt.Errorf("the recorded guarded-unset command ran with DSH_GATE_SELF=%s", c.self)
	}
	code, err := w.lane.end("guarded-unset")
	if err != nil {
		return err
	}
	var errs []error
	if code != 0 {
		errs = append(errs, fmt.Errorf("recorded guarded-unset exited %d", code))
	}
	if err := gtplSkipsNaming(w.lane.logs["guarded-unset"], names); err != nil {
		errs = append(errs, fmt.Errorf("recorded: %w", err))
	}
	if w.live.code != 0 {
		errs = append(errs, fmt.Errorf("the run now exited %d\n%s", w.live.code, w.live))
	}
	if err := gtplSkipsNaming(w.live.stdout, names); err != nil {
		errs = append(errs, fmt.Errorf("now: %w", err))
	}
	if _, _, err := gtplRootOK(w.live.stdout); err != nil {
		errs = append(errs, fmt.Errorf("now: %w", err))
	}
	return errors.Join(errs...)
}

func (w *gtplWorld) guardedRecorded() error {
	rows, err := gtplResults()
	if err != nil {
		return err
	}
	row := rows[gtplTitles[1]]
	for _, want := range []string{fmt.Sprintf("`-timeout %dm`", w.lane.st), fmt.Sprintf("`selfTimeout` %d minutes", w.st), fmt.Sprintf("%d `--- PASS`", len(w.guarded))} {
		if !strings.Contains(row, want) {
			return fmt.Errorf("DH-S-50.md's row does not record %s: %s", want, row)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: The self gate fits its own bound.

func (w *gtplWorld) readSelf() error { return w.readLog("self")() }

func (w *gtplWorld) selfCommand() error {
	c, err := w.cmdOf("self")
	if err != nil {
		return err
	}
	if c.self != "1" {
		return fmt.Errorf("the self gate command ran with DSH_GATE_SELF=%q", c.self)
	}
	want := fmt.Sprintf("go -C tools/harness-gate test -tags= -count=1 -timeout %dm -skip '^TestRepositoryPassesEveryGate$' ./...", w.st)
	if c.cmd != want || !c.timeoutST || w.lane.st != w.st {
		return fmt.Errorf("the self gate command is %q, want %q with -timeout read from gates.go", c.cmd, want)
	}
	return nil
}

func (w *gtplWorld) selfExit() error {
	code, err := w.lane.end("self")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the self gate exited %d", code)
	}
	log := w.lane.logs["self"]
	if strings.Contains(log, "panic: test timed out") || strings.Contains(log, "--- FAIL") {
		return errors.New("the self gate log has a panic: test timed out or --- FAIL line")
	}
	return nil
}

func (w *gtplWorld) selfTwoThirds() error {
	txt, v, err := gtplRootOK(w.lane.logs["self"])
	if err != nil {
		return err
	}
	bound := w.st * 60 * 2 / 3
	if v > float64(bound) {
		return fmt.Errorf("root ok %s s is over two thirds of selfTimeout, %d s", txt, bound)
	}
	w.rootForgeText = txt
	fmt.Printf("    self gate root ok %s s, at most %d s\n", txt, bound)
	return nil
}

func (w *gtplWorld) selfAtLeast14() error {
	s14, err := gtplSquash("[impl] Main Catalogue and Persisted Notes Repair")
	if err != nil {
		return err
	}
	if s14 != gtplS14 {
		return fmt.Errorf("Stage 1.4's squash commit is %s, want %s", s14, gtplS14)
	}
	if err := gtplMustAncestor(s14, w.x); err != nil {
		return err
	}
	st14, err := gtplSelfTimeout(s14)
	if err != nil {
		return err
	}
	if w.st < st14 {
		return fmt.Errorf("selfTimeout %d minutes at X is under Stage 1.4's %d", w.st, st14)
	}
	return nil
}

func (w *gtplWorld) selfRecorded() error {
	rows, err := gtplResults()
	if err != nil {
		return err
	}
	row := rows[gtplTitles[2]]
	for _, want := range []string{"root `ok` " + w.rootForgeText + " s", fmt.Sprintf("at most %d s", w.st*40), fmt.Sprintf("`selfTimeout` %d minutes", w.st), fmt.Sprintf("-timeout %dm", w.st)} {
		if !strings.Contains(row, want) {
			return fmt.Errorf("DH-S-50.md's row does not record %q: %s", want, row)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Scenario runs stand on the final evidence commit.

// gtplRecordSHA7s is the sha7s whose record commits P-92 (3) admits: Z's and
// each earlier E listed in the Superseded runs block.
func gtplRecordSHA7s() (map[string]bool, error) {
	sup, err := gtplBlock("Superseded runs (P-92)")
	if err != nil {
		return nil, err
	}
	ok := map[string]bool{"8f5b58f": true}
	for _, m := range regexp.MustCompile("\\*\\*Earlier E `([0-9a-f]{7,40})`").FindAllStringSubmatch(sup, -1) {
		ok[m[1][:7]] = true
	}
	for _, m := range regexp.MustCompile("\\*\\*E' `([0-9a-f]{7,40})` \\(superseded by P-119\\)\\.\\*\\*").FindAllStringSubmatch(sup, -1) {
		ok[m[1][:7]] = true
	}
	return ok, nil
}

// gtplClassify names c's case in P-92 (3)'s list, or errors.
func gtplClassify(c string, records map[string]bool, m string) (string, error) {
	parents, err := gtplParents(c)
	if err != nil {
		return "", err
	}
	if len(parents) == 2 {
		if err := gtplCleanMerge(c, parents); err != nil {
			return "", err
		}
		return "clean merge of origin/main", nil
	}
	if len(parents) != 1 {
		return "", fmt.Errorf("%s has %d parents", c, len(parents))
	}
	names, err := gtplNameOnly(c)
	if err != nil {
		return "", err
	}
	if len(names) == 1 && names[0] == gtplDHS50 {
		return "DH-S-50.md only", nil
	}
	if len(names) == 1 && names[0] == gtplCoverageGo && c == m {
		return "main repair (m)", nil
	}
	status, err := gtplNameStatus(c)
	if err != nil {
		return "", err
	}
	for _, s := range status {
		p, ok := strings.CutPrefix(s, "A\t")
		if !ok || !strings.HasPrefix(p, gtplRuns) {
			return "", fmt.Errorf("%s: %q is neither DH-S-50.md-only, a clean merge, (m) nor a record commit", c, s)
		}
		base := path.Base(p)
		found := false
		for sha := range records {
			found = found || strings.Contains(base, "-"+sha+"-")
		}
		if !found {
			return "", fmt.Errorf("%s adds %s, which carries no sha7 of Z or a superseded E", c, p)
		}
	}
	return "record or refusal commit of a superseded run", nil
}

func gtplMainRepair() (string, error) {
	return gtplMemo("m", func() (string, error) {
		out, err := gtplGit("log", "--first-parent", "--no-merges", "--format=%H", "-S", "testkit/fakesoffice/cmd/soffice", gtplLBase+".."+gtplHead, "--", gtplCoverageGo)
		if err != nil {
			return "", err
		}
		return gtplOne("git log -S soffice", out)
	})
}

func (w *gtplWorld) listChain() error {
	out, err := gtplGit("rev-list", "--first-parent", w.x+".."+w.e)
	if err != nil {
		return err
	}
	w.chain = gtplLines(out)
	records, err := gtplRecordSHA7s()
	if err != nil {
		return err
	}
	m, err := gtplMainRepair()
	if err != nil {
		return err
	}
	counts := map[string]int{}
	w.cases = map[string]string{}
	for _, c := range w.chain {
		k, err := gtplClassify(c, records, m)
		if err != nil {
			w.chainErrs = append(w.chainErrs, err)
			continue
		}
		w.cases[c] = k
		counts[k]++
	}
	fmt.Printf("    git rev-list --first-parent X..E: %d commits %v\n", len(w.chain), counts)
	return nil
}

func (w *gtplWorld) resultsSameX() error {
	rows, err := gtplResults()
	if err != nil {
		return err
	}
	for _, t := range gtplTitles {
		cells := strings.Split(rows[t], "|")
		if len(cells) < 3 || !strings.HasPrefix(strings.TrimSpace(cells[len(cells)-2]), "pass on X = `"+w.x[:8]) {
			return fmt.Errorf("row %q does not pass on X %s: %s", t, w.x[:8], rows[t])
		}
	}
	return nil
}

func (w *gtplWorld) chainAncestors() error {
	f, err := gtplF()
	if err != nil {
		return err
	}
	return errors.Join(gtplMustAncestor(gtplS312, w.x), gtplMustAncestor(f, w.x), gtplMustAncestor(w.x, w.e))
}

func (w *gtplWorld) eIsG() error {
	// Stage 3.19 merged as a Forge squash, so its subject names the workstream.
	s19, err := gtplSquash("-phase-senders-uploads-importer-and-updater-stage-fleet-coverage-repair-on-main (#")
	if err != nil {
		return err
	}
	if s19 != gtplS19 {
		return fmt.Errorf("S19 is %s, want %s", s19, gtplS19)
	}
	g, err := gtplFoundG()
	if err != nil {
		return err
	}
	xp, err := gtplNewX()
	if err != nil {
		return err
	}
	if xp == "" && w.e != g {
		return fmt.Errorf("no new X after G exists, yet E is %s, not G", w.e)
	}
	if xp != "" && w.e == g {
		return fmt.Errorf("G is superseded by new X %s, yet E is G", xp[:8])
	}
	if err := gtplLanesEndNamesE(w.e, xp); err != nil {
		return err
	}
	return gtplMustAncestor(s19, w.e)
}

// gtplA5Line is the one line P-122 (4) (A5) appends to the Lanes end block
// when (A4) replaces G as E by a new X after G.
func gtplA5Line(e, xp string) string {
	return "E is now `" + e[:7] + "` (P-122 (4) A4): G superseded by new X `" + xp[:7] +
		"`; G's records and both session entries are in *Superseded runs (P-92)*; no lane runs on `" + e[:7] + "`."
}

// gtplLanesEndNamesE checks the Lanes end (P-122) block's appended line: none
// while G is E (xp ""), else exactly one, its last line, equal to gtplA5Line.
func gtplLanesEndNamesE(e, xp string) error {
	b, err := gtplBlock("Lanes end (P-122)")
	if err != nil {
		return err
	}
	return gtplCheckA5(gtplLines(b), e, xp)
}

func gtplCheckA5(lines []string, e, xp string) error {
	var appended []string
	for _, l := range lines {
		if strings.Contains(l, "E is now `") || strings.Contains(l, "(P-122 (4) A4): G superseded") {
			appended = append(appended, l)
		}
	}
	if xp == "" {
		if len(appended) != 0 {
			return fmt.Errorf("G is E, yet the Lanes end (P-122) block has an appended A5 line: %q", appended[0])
		}
		return nil
	}
	want := gtplA5Line(e, xp)
	if len(appended) != 1 || lines[len(lines)-1] != want {
		return fmt.Errorf("the Lanes end (P-122) block does not end with exactly the one A5 line\n  want %q\n  got  %q", want, appended)
	}
	return nil
}

func (w *gtplWorld) chainCases() error {
	if len(w.chain) == 0 {
		return errors.New("X..E lists no commit")
	}
	return errors.Join(w.chainErrs...)
}

// gtplChainRow is the chain block's row of c: its first cell's aliases (the
// names after " = " in "`<c>` = R2 (...)") and its case cell.
type gtplChainRow struct {
	aliases []string
	cell    string
}

var gtplAliasRE = regexp.MustCompile(` = ([A-Za-z_0-9']+)`)

func gtplChainRows(block string) map[string]gtplChainRow {
	rows := map[string]gtplChainRow{}
	re := regexp.MustCompile("^\\| `([0-9a-f]{40})`([^|]*)\\|(.*)\\|\\s*$")
	for _, l := range strings.Split(block, "\n") {
		m := re.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		var aliases []string
		for _, a := range gtplAliasRE.FindAllStringSubmatch(m[2], -1) {
			aliases = append(aliases, a[1])
		}
		rows[m[1]] = gtplChainRow{aliases, m[3]}
	}
	return rows
}

// names reports whether cell names commit p by its sha8 or an alias of its row.
func gtplNamesCommit(cell, prefix, p string, rows map[string]gtplChainRow) bool {
	if strings.Contains(cell, prefix+"`"+p[:8]+"`") {
		return true
	}
	for _, a := range rows[p].aliases {
		if strings.Contains(cell, prefix+a+" ") || strings.Contains(cell, prefix+a+",") {
			return true
		}
	}
	return false
}

func (w *gtplWorld) chainListed() error {
	b, err := gtplBlock("Scenario commit and chain X..E (")
	if err != nil {
		return err
	}
	rows := gtplChainRows(b)
	var errs []error
	for _, c := range w.chain {
		row, ok := rows[c]
		if !ok {
			errs = append(errs, fmt.Errorf("the chain block has no row for %s", c))
			continue
		}
		cell := row.cell
		parents, err := gtplParents(c)
		if err != nil {
			return err
		}
		bad := func(what string) {
			errs = append(errs, fmt.Errorf("%s's row (case %q) %s: %s", c[:8], w.cases[c], what, gtplTail(cell)))
		}
		switch w.cases[c] {
		case "clean merge of origin/main":
			tree, err := gtplGit("rev-parse", c+"^{tree}")
			if err != nil {
				return err
			}
			if !strings.Contains(cell, "clean merge of `main`") {
				bad("does not call it a clean merge of `main`")
			}
			if !gtplNamesCommit(cell, "", parents[0], rows) || !strings.Contains(cell, "`"+parents[1][:8]+"`") {
				bad("does not name both parents")
			}
			if !strings.Contains(cell, "`"+strings.TrimSpace(tree)+"` equals") {
				bad("does not give its tree as equal to git merge-tree")
			}
		case "DH-S-50.md only":
			if !strings.Contains(cell, "changes only `"+gtplDHS50+"`") {
				bad("does not say it changes only DH-S-50.md")
			}
			if !gtplNamesCommit(cell, "one parent ", parents[0], rows) {
				bad("does not name its one parent")
			}
		case "main repair (m)":
			if !strings.Contains(cell, "`"+gtplCoverageGo+"`") {
				bad("does not name tools/harness-gate/coverage.go")
			}
		case "record or refusal commit of a superseded run":
			st, err := gtplNameStatus(c)
			if err != nil {
				return err
			}
			if !strings.Contains(cell, "adds only") && !strings.Contains(cell, "exactly") {
				bad("does not say what it adds alone")
			}
			named := true
			for _, s := range st {
				if !strings.Contains(cell, path.Base(strings.TrimPrefix(s, "A\t"))) {
					named = false
				}
			}
			// A row may describe its adds instead of naming them: then it gives
			// their exact count, the run's sha7 and the directory, and every
			// added file is in that directory and carries that sha7.
			words := []string{"zero", "one", "two", "three", "four", "five", "six"}
			if !named {
				sha := regexp.MustCompile("record commit of `([0-9a-f]{7})`").FindStringSubmatch(cell)
				dir := regexp.MustCompile("under `(runs/[a-z/]*)`").FindStringSubmatch(cell)
				ok := sha != nil && dir != nil && len(st) < len(words) && strings.Contains(cell, "exactly "+words[len(st)]+" `A` lines")
				for _, s := range st {
					f := strings.TrimPrefix(s, "A\t")
					if !ok || !strings.HasPrefix(s, "A\t") || !strings.HasPrefix(f, "docs/stories/harness-DSH-M1/evidence/"+dir[1]) || strings.Contains(strings.TrimPrefix(f, "docs/stories/harness-DSH-M1/evidence/"+dir[1]), "/") || !strings.Contains(path.Base(f), "-"+sha[1]+"-") {
						ok = false
						break
					}
				}
				if !ok {
					bad(fmt.Sprintf("neither names its %d added files nor gives their exact count, sha7 and directory", len(st)))
				}
			}
		default:
			bad("has no case: the commit is not classified")
		}
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Scenario: The lanes on E are settled as P-92 settles them.

func (w *gtplWorld) runLanediag() error {
	c, err := gtplLanediag()
	w.check = c
	return err
}

func (w *gtplWorld) noSoffice() error {
	r, err := gtplGitRun("grep", "-F", "testkit/fakesoffice/cmd/soffice", w.e, "--", gtplCoverageGo)
	if err != nil {
		return err
	}
	if r.code != 1 || strings.TrimSpace(r.stdout) != "" {
		return fmt.Errorf("git grep soffice on E: %s", r)
	}
	return errors.Join(gtplMustAncestor(gtplS312, w.e), gtplMustAncestor(gtplS19, w.e))
}

// gtplParts splits the Superseded runs block's E' listing into parts (a) and (b).
func gtplParts() (string, string, error) {
	sup, err := gtplBlock("Superseded runs (P-92)")
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(sup, "\n")
	find := func(from int, prefix string) int {
		for i := from; i < len(lines); i++ {
			if strings.HasPrefix(lines[i], prefix) {
				return i
			}
		}
		return -1
	}
	head := find(0, "**E' `9776dc17` (superseded by P-119).**")
	if head < 0 || strings.TrimSpace(lines[head]) != "**E' `9776dc17` (superseded by P-119).**" {
		return "", "", errors.New("the Superseded runs block has no line **E' `9776dc17` (superseded by P-119).**")
	}
	a := find(head+1, "**Records of E' `9776dc17` ")
	end := find(a+1, "**`--check` after R2:**")
	b := find(end+1, "**Disposition (P-119).**")
	if a < 0 || end < 0 || b < 0 {
		return "", "", fmt.Errorf("the E' listing is not part (a) then part (b): lines %d, %d, %d", a, end, b)
	}
	return strings.Join(lines[a:end+1], "\n"), strings.Join(lines[b:], "\n"), nil
}

type gtplRecFile struct{ commit, name string }

var gtplEPrimeRecords = []gtplRecFile{
	{"ec8e547c663ec95a5473616988376640229560ef", "win-9776dc1-20261217T2055Z.txt"},
	{"ec8e547c663ec95a5473616988376640229560ef", "lanerun-win-9776dc1-20261217T2055Z.txt"},
	{"fc3b59e9b86447c071edf11ef7c7e69474ef9f87", "win-9776dc1-20261218T0630Z.txt"},
	{"fc3b59e9b86447c071edf11ef7c7e69474ef9f87", "lanerun-win-9776dc1-20261218T0630Z.txt"},
	{"0be6e1cc9456c0d914282fb6e996cd979a9774f9", "wsl-9776dc1-20261218T0950Z.txt"},
	{"0be6e1cc9456c0d914282fb6e996cd979a9774f9", "wsl-9776dc1-20261218T0950Z-rehearse.txt"},
	{"0be6e1cc9456c0d914282fb6e996cd979a9774f9", "lanerun-wsl-9776dc1-20261218T0950Z.txt"},
	{"0be6e1cc9456c0d914282fb6e996cd979a9774f9", "lanerun-wsl-9776dc1-20261218T0950Z-inner.txt"},
}

func (w *gtplWorld) ePrimeRecords() error {
	var errs []error
	for _, r := range gtplEPrimeRecords {
		status, err := gtplNameStatus(r.commit)
		if err != nil {
			return err
		}
		if !slices.Contains(status, "A\t"+gtplRuns+r.name) {
			errs = append(errs, fmt.Errorf("%s does not add %s", r.commit[:8], r.name))
		}
		d, err := gtplGitRun("diff", "--quiet", r.commit, gtplHead, "--", gtplRuns+r.name)
		if err != nil {
			return err
		}
		if d.code != 0 {
			errs = append(errs, fmt.Errorf("%s at H differs from %s", r.name, r.commit[:8]))
		}
	}
	a, b, err := gtplParts()
	if err != nil {
		return err
	}
	w.partA, w.partB = a, b
	earlier, err := gtplBlock("Earlier records (P-92)")
	if err != nil {
		return err
	}
	inEarlier := map[string]bool{}
	for _, l := range strings.Split(earlier, "\n") {
		inEarlier[strings.TrimSpace(l)] = true
	}
	for _, l := range gtplProse(a) {
		t := strings.TrimSpace(l)
		if len(t) >= 40 && !strings.HasPrefix(t, "| ---") && inEarlier[t] {
			errs = append(errs, fmt.Errorf("part (a)'s line is also in Earlier records: %q", gtplTail(t)))
		}
	}
	for _, r := range gtplEPrimeRecords {
		if !strings.HasPrefix(r.name, "lanerun-") && !strings.Contains(a, r.name) {
			errs = append(errs, fmt.Errorf("part (a) does not list %s", r.name))
		}
	}
	return errors.Join(errs...)
}

const gtplMarkA = "covered attempt; `budget` covered by operator answer (A) to `stage-3-9-windows-budget` (P-115), no session"

func (w *gtplWorld) winAttempt1Covered() error {
	plan, err := gtplShowText(gtplHead, gtplPlan)
	if err != nil {
		return err
	}
	var errs []error
	if !strings.Contains(plan, "`stage-3-9-windows-budget` (2026-12-18): \"Accept attempt 1's matched budget gate as covered, for Stage 3.9 only; no session; never qualifying; no later record is accepted.\"") {
		errs = append(errs, errors.New("the plan at H does not record the operator's answer (A) to stage-3-9-windows-budget"))
	}
	rec, err := gtplShowText("ec8e547c663ec95a5473616988376640229560ef", gtplRuns+"win-9776dc1-20261217T2055Z.txt")
	if err != nil {
		return err
	}
	if !gtplHasLine(rec, "commit: "+gtplEPrime) {
		errs = append(errs, errors.New("attempt 1's record does not read commit: "+gtplEPrime))
	}
	sec, verdict, err := gtplGateSection(rec, "budget")
	if err != nil {
		return err
	}
	if verdict != "FAIL" {
		errs = append(errs, fmt.Errorf("attempt 1's budget gate is %s", verdict))
	}
	var top, p95 int
	var pkgFails []string
	p95RE := regexp.MustCompile(`budget_test\.go:117: p95 = (\S+) over `)
	for _, l := range sec {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "--- FAIL: ") {
			if !strings.HasPrefix(t, "--- FAIL: TestBudgetDirSourceFirstMatches ") && !strings.HasPrefix(t, "--- FAIL: TestBudgetDirSourceFirstMatches/") {
				errs = append(errs, fmt.Errorf("budget gate fails another test: %q", t))
			}
			if strings.HasPrefix(l, "--- FAIL: ") {
				top++
			}
		}
		if strings.Contains(t, "budget_test.go:117:") {
			m := p95RE.FindStringSubmatch(t)
			d, perr := time.ParseDuration(strings.TrimSuffix(m2(m), ""))
			if m == nil || perr != nil || d <= 3*time.Second {
				errs = append(errs, fmt.Errorf("budget_test.go:117 line not a p95 over 3 s: %q", t))
			}
			p95++
		}
		if strings.Contains(t, "matching lines, want") || strings.Contains(t, "cut short:") {
			errs = append(errs, fmt.Errorf("budget gate line %q", t))
		}
		if strings.HasPrefix(l, "FAIL\t") {
			pkgFails = append(pkgFails, strings.Fields(l)[1])
		}
	}
	if top == 0 || p95 == 0 {
		errs = append(errs, fmt.Errorf("budget gate has %d top-level --- FAIL and %d p95 lines", top, p95))
	}
	if !slices.Equal(pkgFails, []string{"github.com/smartpcr/agent-plugin/src/harness/internal/util/search"}) {
		errs = append(errs, fmt.Errorf("budget gate FAIL package lines %v, want only internal/util/search", pkgFails))
	}
	for _, g := range gtplFailingGates(rec) {
		if g != "budget" && !strings.Contains(w.partA, "**`"+g+"`: covered**") {
			errs = append(errs, fmt.Errorf("part (a) gives no covering evidence for attempt 1's %s gate", g))
		}
	}
	if tsec, _, err := gtplGateSection(rec, "test"); err == nil && strings.Contains(strings.Join(tsec, "\n"), "panic: test timed out") {
		errs = append(errs, errors.New("attempt 1's test gate has panic: test timed out"))
	}
	mb, err := gtplGit("merge-base", "origin/main", gtplEPrime)
	if err != nil {
		return err
	}
	if out, err := gtplGit("diff", "--name-only", strings.TrimSpace(mb), gtplEPrime, "--", "src"); err != nil || strings.TrimSpace(out) != "" {
		errs = append(errs, fmt.Errorf("git diff --name-only $(git merge-base origin/main C) C -- src printed %q (%v)", out, err))
	}
	if !strings.Contains(w.partA, "$ git diff --name-only $(git merge-base origin/main "+gtplEPrime+") "+gtplEPrime+" -- src") {
		errs = append(errs, errors.New("part (a) does not give the diff check with C = attempt 1's commit: line"))
	}
	if !strings.Contains(w.partA, gtplMarkA) {
		errs = append(errs, errors.New("part (a) does not mark attempt 1 "+gtplMarkA))
	}
	for _, l := range strings.Split(w.partB, "\n") {
		if strings.HasPrefix(l, "- ") && strings.Contains(l, "operator answer (A)") != strings.HasPrefix(l, "- Windows attempt 1, `win-9776dc1-20261217T2055Z.txt`") {
			errs = append(errs, fmt.Errorf("part (b) bullet is wrongly marked: %q", gtplTail(l)))
		}
	}
	if l, ok := gtplLineWith(w.partB, "- Windows attempt 1, "); !ok || !strings.Contains(l, gtplMarkA) {
		errs = append(errs, errors.New("part (b) does not mark Windows attempt 1 "+gtplMarkA))
	}
	if earlier, _ := gtplBlock("Earlier records (P-92)"); strings.Contains(earlier, "covered by operator answer") {
		errs = append(errs, errors.New("Earlier records covers a record by an operator answer"))
	}
	for _, glob := range []string{"lanerun-settle-cov3-9776dc1-*.txt", "lanerun-settle-budget3-9776dc1-*.txt"} {
		files, _ := filepath.Glob(filepath.Join(gtplLanes(), glob))
		if len(files) != 1 {
			errs = append(errs, fmt.Errorf("want one %s on the lane machine, found %d", glob, len(files)))
			continue
		}
		b, err := os.ReadFile(files[0])
		if err != nil {
			return err
		}
		for _, l := range gtplLines(string(b)) {
			if !strings.Contains(w.partA, l) {
				errs = append(errs, fmt.Errorf("part (a) does not hold %s whole: missing %q", filepath.Base(files[0]), l))
				break
			}
		}
	}
	return errors.Join(errs...)
}

func m2(m []string) string {
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// gtplBullet is part (b)'s bullet starting prefix and the lines of the fenced
// block that follows it, if any, before the next bullet.
func gtplBullet(partB, prefix string) (string, []string) {
	lines := strings.Split(partB, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, prefix) {
			j := i + 1
			for j < len(lines) && !strings.HasPrefix(lines[j], "- ") {
				j++
			}
			fence, _ := gtplFenceAfter(lines[i+1:j], 0)
			return l, fence
		}
	}
	return "", nil
}

func (w *gtplWorld) partBMarks() error {
	type want struct {
		prefix, mark, commit, file string
		quote                      []string
	}
	for _, x := range []want{
		{"- Windows attempt 2, ", "not settled; no session (P-119 (2))", "fc3b59e9", "win-9776dc1-20261218T0630Z.txt", []string{"harness-gate: FAIL budget (3m16.985s)"}},
		{"- WSL attempt 1, ", "P-92 (5) (d)'s record", "0be6e1cc", "wsl-9776dc1-20261218T0950Z.txt", []string{"harness-gate: FAIL test (5m53.731s)", "harness-gate: FAIL coverage (22m31.231s)", "github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet: 84.8% < 85% of statements (363 of 428 covered)"}},
	} {
		l, fence := gtplBullet(w.partB, x.prefix)
		if l == "" || !strings.Contains(l, x.mark) || !strings.Contains(l, "`git show "+x.commit+":"+gtplRuns+x.file+"`") {
			return fmt.Errorf("part (b) does not mark %q %q naming git show %s:", x.prefix, x.mark, x.commit)
		}
		if !slices.Equal(fence, x.quote) {
			return fmt.Errorf("part (b) quotes %q for %q, want %q", fence, x.prefix, x.quote)
		}
		rec, err := gtplShowText(x.commit, gtplRuns+x.file)
		if err != nil {
			return err
		}
		for _, q := range x.quote {
			if !gtplHasLine(rec, q) {
				return fmt.Errorf("%s in %s has no line %q", x.file, x.commit, q)
			}
		}
	}
	return nil
}

type gtplSession struct {
	name, file, seal, exit, result, test string
}

var gtplSessions = []gtplSession{
	{"launchtourl", "lanerun-budget-launchtourl-d11941a-20261219T0105Z.txt", "5bff2a82ee1508b6ecd5708223a837239ed261c50e1347e32f75b79d8039388e", "0", "passed 3 of 3", "TestBudgetLaunchToURL"},
	{"dirsource", "lanerun-budget-dirsource-d11941a-20261219T0107Z.txt", "eeecaa8b9fc17d293b0b0ab383e0ca20d8c9b53c884f4012ab2d7d8b550b32d9", "1", "failed 3 of 3", "TestBudgetDirSourceFirstMatches"},
}

const gtplDirsourceEnd = "not accepted; Stage 3.9's lanes end here; the lane proof of its code is Stage 3.13's records (P-122 (4))"

func (w *gtplWorld) sessionsEarlierOnly() error {
	p, err := gtplReady()
	if err != nil {
		return err
	}
	earlier, home, err := gtplGHome()
	if err != nil {
		return err
	}
	fmt.Printf("    G's sessions are read from %s\n", home)
	rec, err := gtplShowText(gtplGRecords, gtplRuns+"win-d11941a-20261218T2200Z.txt")
	if err != nil {
		return err
	}
	commit := regexp.MustCompile(`(?m)^commit: ([0-9a-f]{40})$`).FindStringSubmatch(rec)
	if commit == nil || commit[1] != gtplG {
		return errors.New("G's record does not read commit: " + gtplG)
	}
	ticket := commit[1][:7] + "-win"
	dm := regexp.MustCompile("Driver output `([^`]+)`").FindStringSubmatch(earlier)
	if dm == nil {
		return errors.New("Earlier records names no driver output")
	}
	drv, err := os.ReadFile(filepath.Join(gtplLanes(), filepath.Base(dm[1])))
	if err != nil {
		return fmt.Errorf("driver output: %w", err)
	}
	driver := gtplNorm(string(drv))
	floor, err := gtplGoFloor(gtplG)
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range gtplSessions {
		b, err := os.ReadFile(filepath.Join(gtplLanes(), s.file))
		if err != nil {
			return err
		}
		seal, prev, err := gtplSeal(b)
		if err != nil || seal != s.seal {
			errs = append(errs, fmt.Errorf("%s: seal %s, want %s (%v)", s.file, seal, s.seal, err))
		}
		if prev != "lanerun: exit "+s.exit || !strings.Contains(string(b), "\nlanerun: build ") && !strings.HasPrefix(string(b), "lanerun: build ") {
			errs = append(errs, fmt.Errorf("%s: outcome %q, want lanerun: exit %s after a lanerun: build line", s.file, prev, s.exit))
		}
		for _, bad := range []string{"killed at hold deadline", "killed on interrupt", "tree not emptied", "lock error:", "set-up error:"} {
			if strings.Contains(string(b), bad) {
				errs = append(errs, fmt.Errorf("%s has a %q line", s.file, bad))
			}
		}
		sec := gtplDetails(earlier, "<details><summary>Session <code>"+s.test+"</code>")
		if sec == "" {
			errs = append(errs, fmt.Errorf("%s has no session entry for %s", home, s.test))
		}
		for _, f := range []string{s.file, "s39-d11941a-budget-" + s.name + ".ps1", "s39-d11941a-budget-" + s.name + ".out"} {
			data, err := os.ReadFile(filepath.Join(gtplLanes(), f))
			if err != nil {
				return err
			}
			if !gtplHasFence(sec, data) {
				errs = append(errs, fmt.Errorf("the %s session entry does not hold %s whole in one fenced block", s.test, f))
			}
		}
		var own []string
		for _, l := range strings.Split(driver, "\n") {
			if _, rest, ok := strings.Cut(l, " "+s.name+": "); ok {
				own = append(own, rest)
			}
		}
		inv := slices.IndexFunc(own, func(l string) bool { return strings.HasPrefix(l, "invocation: ") })
		if inv < 0 || !strings.Contains(own[inv], "--ticket "+ticket+" ") || !strings.Contains(own[inv], "--log "+filepath.Join(gtplLanes(), s.file)+" ") {
			errs = append(errs, fmt.Errorf("%s: no invocation: line with --ticket %s and --log %s", s.name, ticket, s.file))
		} else if !strings.Contains(earlier, s.name+": "+own[inv]) {
			errs = append(errs, fmt.Errorf("Earlier records does not quote %s's invocation: line", s.name))
		}
		if !slices.Contains(own, "launcher exit: "+s.exit) || !strings.Contains(earlier, s.name+": launcher exit: "+s.exit) {
			errs = append(errs, fmt.Errorf("%s: launcher exit: %s is not in the driver output and Earlier records", s.name, s.exit))
		}
		step5 := slices.IndexFunc(own, func(l string) bool { return strings.HasPrefix(l, "  | step 5: ") })
		ver := slices.Index(own, "  | go version go"+floor+" windows/amd64")
		if step5 < 0 || ver < 0 || ver > step5 {
			errs = append(errs, fmt.Errorf("%s: no go version go%s before its step 5: line", s.name, floor))
		}
		if s.exit == "0" {
			if step5 < 0 || step5+1 >= len(own) || !strings.HasPrefix(own[step5+1], "  | ok  \t") || slices.ContainsFunc(own, func(l string) bool { return strings.HasPrefix(l, "  | FAIL") }) {
				errs = append(errs, fmt.Errorf("%s: step 5 is not followed by its package's ok line with no FAIL line", s.name))
			} else if own[step5] != "  | step 5: go -C src/harness test -count=3 -p=1 -timeout 25m -run '^TestBudgetLaunchToURL$' ./test/bench/web" {
				errs = append(errs, fmt.Errorf("%s: step 5 command %q", s.name, own[step5]))
			}
		}
		row, ok := gtplLineWith(earlier, "| `lanerun-budget-", s.file)
		if !ok || !strings.Contains(row, "**"+s.result+"**") {
			errs = append(errs, fmt.Errorf("Earlier records' session row for %s does not read %s", s.file, s.result))
		}
		if s.exit != "0" && (!strings.Contains(row, gtplDirsourceEnd) || strings.Contains(row, "passed") || strings.Contains(row, "covered")) {
			errs = append(errs, fmt.Errorf("the search session row is not %q only: %s", gtplDirsourceEnd, gtplTail(row)))
		}
		if strings.Count(earlier, s.seal) == 0 || strings.Count(p.all(), s.seal) != strings.Count(earlier, s.seal) {
			errs = append(errs, fmt.Errorf("seal %s is not in Earlier records only", s.seal[:8]))
		}
	}
	names := map[string]bool{}
	for _, m := range regexp.MustCompile(`lanerun-budget-[a-z0-9]+-d11941a-\d{8}T\d{4}Z\.txt`).FindAllString(p.all(), -1) {
		names[m] = true
	}
	if len(names) != len(gtplSessions) || strings.Count(earlier, "<details><summary>Session ") != len(gtplSessions) {
		errs = append(errs, fmt.Errorf("the PR names %d session logs of G and %d session entries, want %d", len(names), strings.Count(earlier, "<details><summary>Session "), len(gtplSessions)))
	}
	dsec := gtplDetails(earlier, "<details><summary>Driver whole")
	for _, f := range []string{"s39-d11941a-budget-driver.ps1", filepath.Base(dm[1])} {
		data, err := os.ReadFile(filepath.Join(gtplLanes(), f))
		if err != nil {
			return err
		}
		if !gtplHasFence(dsec, data) {
			errs = append(errs, fmt.Errorf("%s does not hold the driver's %s whole in one fenced block", home, f))
		}
	}
	if home != "Earlier records (P-92)" {
		if o, _ := gtplBlock("Earlier records (P-92)"); strings.Contains(o, "lanerun-budget-") {
			errs = append(errs, errors.New("G is superseded, yet Earlier records keeps a line of its session entries"))
		}
	}
	return errors.Join(errs...)
}

// gtplGHome is the one block P-122 (1) names for G's entries: Earlier records
// while G is E, else G's section of Superseded runs under its "superseded by new
// X" line, up to the next superseded heading.
func gtplGHome() (string, string, error) {
	e, err := gtplE()
	if err != nil {
		return "", "", err
	}
	if e == gtplG {
		b, err := gtplBlock("Earlier records (P-92)")
		return b, "Earlier records (P-92)", err
	}
	sup, err := gtplBlock("Superseded runs (P-92)")
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(sup, "\n")
	start := slices.IndexFunc(lines, func(l string) bool { return gtplNewXRE.MatchString(l) })
	if start < 0 {
		return "", "", errors.New("E is not G, yet Superseded runs has no G line")
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "**") && (strings.Contains(lines[i], "(superseded by") || strings.HasPrefix(lines[i], "**Earlier E ")) {
			end = i
			break
		}
	}
	return strings.Join(lines[start:end], "\n"), "G's section of Superseded runs (P-92)", nil
}

// gtplDetails is the <details> section of text whose opening line starts with
// open, up to its </details>; "" if there is none.
func gtplDetails(text, open string) string {
	i := strings.Index(text, open)
	if i < 0 {
		return ""
	}
	j := strings.Index(text[i:], "</details>")
	if j < 0 {
		return text[i:]
	}
	return text[i : i+j]
}

// gtplHasFence reports whether a fenced block of text holds exactly the lines
// of data (line endings normalized, the final newline dropped).
func gtplHasFence(text string, data []byte) bool {
	want := strings.Split(strings.TrimSuffix(gtplNorm(string(data)), "\n"), "\n")
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); {
		fence, next := gtplFenceAfter(lines, i)
		if fence != nil && slices.Equal(fence, want) {
			return true
		}
		if next <= i {
			break
		}
		i = next
	}
	return false
}

func (w *gtplWorld) noLaterG() error {
	p, err := gtplReady()
	if err != nil {
		return err
	}
	ls, err := gtplLsRuns(gtplHead)
	if err != nil {
		return err
	}
	var g []string
	for _, f := range ls {
		if strings.Contains(path.Base(f), "-d11941a-") {
			g = append(g, path.Base(f))
		}
	}
	sort.Strings(g)
	var errs []error
	if !slices.Equal(g, []string{"lanerun-win-d11941a-20261218T2200Z.txt", "win-d11941a-20261218T2200Z.txt"}) {
		errs = append(errs, fmt.Errorf("runs/ at H holds G files %v, want only attempt 1's two", g))
	}
	if strings.Contains(p.all(), "counted attempt") {
		errs = append(errs, errors.New("the PR marks a record \"counted attempt\""))
	}
	for _, l := range strings.Split(p.all(), "\n") {
		if gtplAcceptedHeading.MatchString(l) {
			errs = append(errs, fmt.Errorf("the PR has an Accepted failures block: %q", l))
		}
	}
	earlier, _, err := gtplGHome()
	if err != nil {
		return err
	}
	rec, err := gtplShowText(gtplHead, gtplRuns+"win-d11941a-20261218T2200Z.txt")
	if err != nil {
		return err
	}
	if _, v, err := gtplGateSection(rec, "budget"); err != nil {
		errs = append(errs, err)
	} else if v == "PASS" && !strings.Contains(earlier, "not evidence of `TestBudgetDirSourceFirstMatches`'s 3 s Windows budget (P-115 (6))") {
		errs = append(errs, errors.New("G's budget gate passes and Earlier records does not mark it not evidence (P-115 (6))"))
	}
	if row, ok := gtplLineWith(earlier, "| Windows | 1 | 1 |", "win-d11941a-20261218T2200Z.txt"); !ok || !strings.Contains(row, "not accepted") || strings.Contains(row, "covered attempt") {
		errs = append(errs, errors.New("G's attempt 1 row is not \"not accepted\""))
	}
	return errors.Join(errs...)
}

func (w *gtplWorld) lanediagNamed() error {
	if err := w.lanediagExit0(); err != nil {
		return err
	}
	earlier, err := gtplBlock("Earlier records (P-92)")
	if err != nil {
		return err
	}
	if w.check.built {
		m := regexp.MustCompile("git worktree add --detach \\S+ origin/main` \\(`([0-9a-f]{40})`").FindStringSubmatch(earlier)
		if m == nil || !strings.Contains(earlier, "harness-gate.exe lanediag --check --out ") {
			return errors.New("Earlier records does not name the built launcher's lanediag --check and its origin/main hash")
		}
		if err := gtplMustAncestor(m[1], w.check.originMain); err != nil {
			return err
		}
	} else if !strings.Contains(earlier, "go -C tools/harness-gate run . lanediag --check") {
		return errors.New("Earlier records does not name the go run lanediag --check")
	}
	if !strings.Contains(earlier, "every class recomputes`, exit 0") {
		return errors.New("Earlier records does not give lanediag --check's exit 0")
	}
	return nil
}

func (w *gtplWorld) lanediagExit0() error {
	if w.check == nil {
		return errors.New("lanediag --check did not run")
	}
	if w.check.run.code != 0 {
		return fmt.Errorf("lanediag --check: %s", w.check.run)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Stage 3.9's lanes end under P-122 option A with no further record.

func (w *gtplWorld) operatorA() error {
	plan, err := gtplShowText(gtplHead, gtplPlan)
	if err != nil {
		return err
	}
	_, sec, ok := strings.Cut(plan, "\n- **P-122: ")
	if !ok {
		return errors.New("the plan at H has no P-122")
	}
	if i := strings.Index(sec, "\n- **P-"); i >= 0 {
		sec = sec[:i]
	}
	for _, want := range []string{
		"*Decision (the operator's answer A to Open Question `stage-3-9-g-dirsource-budget`, 2026-12-19",
		"*Operator answer:* **A** (2026-12-19): \"Stage 3.9's lanes end at attempt 1 on G with nothing accepted; the lane proof of its code is Stage 3.13's records (P-122 (4)); no dependency changes\"",
	} {
		if !strings.Contains(sec, want) {
			return fmt.Errorf("P-122 at H does not record %q", want)
		}
	}
	return nil
}

func (w *gtplWorld) readGRecords() error {
	var err error
	if w.recShow, err = gtplGit("show", "--name-status", "--format=%P", gtplGRecords); err != nil {
		return err
	}
	if w.logAfter, err = gtplGit("log", "--first-parent", "--no-merges", "--diff-filter=A", "--name-only", "--format=%H", gtplGRecords+".."+gtplHead, "--", gtplRuns); err != nil {
		return err
	}
	if w.lsH, err = gtplLsRuns(gtplHead); err != nil {
		return err
	}
	d, err := gtplGitRun("diff", "--quiet", gtplGRecords, gtplHead, "--", gtplRuns+"win-d11941a-20261218T2200Z.txt", gtplRuns+"lanerun-win-d11941a-20261218T2200Z.txt")
	w.diffQuiet = d.code
	return err
}

func (w *gtplWorld) gRecParent() error {
	l := gtplLines(w.recShow)
	want := []string{gtplG, "A\t" + gtplRuns + "lanerun-win-d11941a-20261218T2200Z.txt", "A\t" + gtplRuns + "win-d11941a-20261218T2200Z.txt"}
	if !slices.Equal(l, want) {
		return fmt.Errorf("git show --name-status --format=%%P %s prints %q, want %q", gtplGRecords[:8], l, want)
	}
	return nil
}

func (w *gtplWorld) noLaterAdds() error {
	if strings.TrimSpace(w.logAfter) != "" {
		return fmt.Errorf("commits after the records commit add under runs/:\n%s", w.logAfter)
	}
	return nil
}

func (w *gtplWorld) gByteForByte() error {
	if w.diffQuiet != 0 {
		return fmt.Errorf("git diff --quiet exits %d", w.diffQuiet)
	}
	return nil
}

func (w *gtplWorld) noOtherG() error {
	var g []string
	for _, f := range w.lsH {
		if strings.Contains(path.Base(f), "-d11941a-") {
			g = append(g, f)
		}
	}
	sort.Strings(g)
	want := []string{gtplRuns + "lanerun-win-d11941a-20261218T2200Z.txt", gtplRuns + "win-d11941a-20261218T2200Z.txt"}
	if !slices.Equal(g, want) {
		return fmt.Errorf("ls-tree at H lists G files %q, want %q", g, want)
	}
	if w.e != gtplG {
		for _, f := range w.lsH {
			if strings.Contains(path.Base(f), "-"+w.e[:7]+"-") {
				return fmt.Errorf("ls-tree at H lists %s, a file of the E %s that replaced G", f, w.e[:7])
			}
		}
	}
	return nil
}

func (w *gtplWorld) eToH() error {
	out, err := gtplGit("rev-list", "--first-parent", w.e+".."+gtplHead)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range gtplLines(out) {
		if c == gtplGRecords && w.e == gtplG {
			continue
		}
		parents, err := gtplParents(c)
		if err != nil {
			return err
		}
		if len(parents) == 2 {
			if err := gtplCleanMerge(c, parents); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		if ok, err := gtplOnlyDHS50(c, parents); err != nil || !ok {
			errs = append(errs, fmt.Errorf("%s is not the records commit, a clean merge or DH-S-50.md-only (%v)", c, err))
		}
	}
	fmt.Printf("    git rev-list --first-parent E..H: %d commits\n", len(gtplLines(out)))
	return errors.Join(errs...)
}

func (w *gtplWorld) attempt1Mark() error {
	earlier, home, err := gtplGHome()
	if err != nil {
		return err
	}
	if row, ok := gtplLineWith(earlier, "| Windows | 1 | 1 |", "win-d11941a-20261218T2200Z.txt"); !ok || !strings.Contains(row, "**P-92 (5) (d)'s record; not accepted**") {
		return fmt.Errorf("%s does not list attempt 1 on G as \"P-92 (5) (d)'s record; not accepted\"", home)
	}
	return w.noAcceptedBlock()
}

func (w *gtplWorld) noAcceptedBlock() error {
	p, err := gtplReady()
	if err != nil {
		return err
	}
	for _, l := range strings.Split(p.all(), "\n") {
		if gtplAcceptedHeading.MatchString(l) {
			return fmt.Errorf("the PR has an Accepted failures block: %q", l)
		}
	}
	return nil
}

// gtplAcceptedHeading is a heading or bold lead line opening an Accepted
// failures (P-45) block; prose that only mentions the block does not match.
var gtplAcceptedHeading = regexp.MustCompile(`^\s*(#+\s*|\*\*)Accepted failures`)

// gtplBlockLine is the index of the body line that opens the block gtplBlock
// finds for title: a "### " heading or an evidence comment pointer whose title
// starts with title; -1 when the body has neither.
func gtplBlockLine(lines []string, title string) int {
	return slices.IndexFunc(lines, func(l string) bool {
		if m := gtplPointerRE.FindStringSubmatch(strings.TrimSpace(l)); m != nil {
			return strings.HasPrefix(m[2], title)
		}
		return strings.HasPrefix(l, "### "+title)
	})
}

func (w *gtplWorld) lanesEndBlock() error {
	p, err := gtplReady()
	if err != nil {
		return err
	}
	lines := strings.Split(p.body, "\n")
	sup := slices.IndexFunc(lines, func(l string) bool {
		return gtplPointerRE.MatchString(l) && strings.HasSuffix(l, ": ### Superseded runs (P-92)")
	})
	le := gtplBlockLine(lines, "Lanes end (P-122)")
	if sup < 0 || le < sup {
		return fmt.Errorf("the Lanes end (P-122) block (line %d) does not follow the Superseded runs block (line %d)", le, sup)
	}
	b, err := gtplBlock("Lanes end (P-122)")
	if err != nil {
		return err
	}
	var errs []error
	if !strings.Contains(b, "**Lanes end (P-122).**") {
		errs = append(errs, errors.New("the block has no **Lanes end (P-122).** paragraph"))
	}
	for _, t := range []string{"Superseded runs (P-92)", "Earlier records (P-92)"} {
		if o, _ := gtplBlock(t); strings.Contains(o, "**Lanes end (P-122).**") {
			errs = append(errs, fmt.Errorf("the %s block holds the Lanes end paragraph", t))
		}
	}
	for _, s := range gtplSessions {
		if strings.Contains(b, s.seal[:8]) {
			errs = append(errs, fmt.Errorf("the block quotes seal %s", s.seal[:8]))
		}
		if l, ok := gtplLineWith(b, "`"+s.file+"`, "+s.result); !ok || l == "" {
			errs = append(errs, fmt.Errorf("the block does not name %s with %s", s.file, s.result))
		}
	}
	if !strings.Contains(b, "lanediag --check") || !gtplHasLine(b, "exit 0") {
		errs = append(errs, errors.New("the block does not give lanediag --check exiting 0"))
	}
	lines = strings.Split(b, "\n")
	found := false
	for i := 0; i < len(lines); {
		fence, next := gtplFenceAfter(lines, i)
		i = next
		if len(fence) == 0 || fence[0] != "waiting capture (P-122 (4) A5)" {
			continue
		}
		found = true
		cap := strings.Join(fence, "\n")
		head := slices.Index(fence, "PS> git rev-parse HEAD")
		if !regexp.MustCompile(`(?m)^UTC: \d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$`).MatchString(cap) || head < 0 || head+1 >= len(fence) || !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(fence[head+1]) {
			errs = append(errs, errors.New("the waiting capture lacks its UTC time or the checkout's HEAD"))
		} else if err := gtplMustAncestor(fence[head+1], gtplHead); err != nil {
			errs = append(errs, err)
		}
		if err := gtplWaitingCapture(fence); err != nil {
			errs = append(errs, err)
		}
	}
	if !found {
		errs = append(errs, errors.New("the block has no fenced waiting capture (P-122 (4) A5)"))
	}
	xp, err := gtplNewX()
	if err != nil {
		return err
	}
	e, err := gtplE()
	if err != nil {
		return err
	}
	if err := gtplLanesEndNamesE(e, xp); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// gtplWaitingCapture checks the capture's command and its whole output, the
// rest of the fence (P-122 (4) A5): Test-Path counts only when it prints
// False and nothing else; Get-Content -Raw must print the whole waiting.json,
// which must parse and declare no pid and name no lanerun.
func gtplWaitingCapture(fence []string) error {
	const tp, gc = "PS> Test-Path .forge/waiting.json", "PS> Get-Content -Raw .forge/waiting.json"
	i, j := slices.Index(fence, tp), slices.Index(fence, gc)
	switch {
	case (i < 0) == (j < 0):
		return fmt.Errorf("the waiting capture quotes not exactly one of %q and %q", tp, gc)
	case i >= 0:
		if out := fence[i+1:]; !slices.Equal(out, []string{"False"}) {
			return fmt.Errorf("the waiting capture's Test-Path output is %q, want only \"False\" (P-122 (4) A5)", out)
		}
		return nil
	}
	out := strings.Join(fence[j+1:], "\n")
	if regexp.MustCompile(`(?i)lanerun`).MatchString(out) {
		return errors.New("the waiting capture's waiting.json names lanerun")
	}
	var wj struct {
		Jobs []struct {
			Name string `json:"name"`
			Pid  int    `json:"pid"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal([]byte(out), &wj); err != nil {
		return fmt.Errorf("the waiting capture's Get-Content output is not the whole waiting.json: %w", err)
	}
	for _, jb := range wj.Jobs {
		if jb.Pid != 0 {
			return fmt.Errorf("the waiting capture's waiting.json still declares pid %d (%s) for Stage 3.9", jb.Pid, jb.Name)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: The order-dependence test judges the replay by the product's bound.

func (w *gtplWorld) findF() error {
	f, err := gtplF()
	if err != nil {
		return err
	}
	w.f = f
	fmt.Printf("    F = %s\n", f)
	return nil
}

func (w *gtplWorld) readFDiffs() error {
	var err error
	if w.numstat, err = gtplGit("diff", "--numstat", w.f+"^", w.f); err != nil {
		return err
	}
	w.u0, err = gtplGit("diff", "-U0", w.f+"^", w.f)
	return err
}

func (w *gtplWorld) runF() error {
	wt, err := gtplWorktree(w.f)
	if err != nil {
		return err
	}
	w.live, err = gtplGoTest(wt, 30*time.Minute, "-count=3", "-v", "-run", "^"+gtplOrderTest+"$", ".")
	if err != nil {
		return err
	}
	fmt.Printf("    $ GOWORK=off go -C tools/harness-gate test -count=3 -v -run '^%s$' . -> exit %d in %s\n", gtplOrderTest, w.live.code, w.live.took.Round(time.Second))
	return gtplCleanTree(wt, w.f)
}

func (w *gtplWorld) numstatIs() error {
	if got := strings.TrimRight(w.numstat, "\n"); got != "1\t1\ttools/harness-gate/lanediag_test.go" {
		return fmt.Errorf("numstat is %q", got)
	}
	return nil
}

func (w *gtplWorld) removedAdded() error {
	var minus, plus []string
	for _, l := range strings.Split(w.u0, "\n") {
		switch {
		case strings.HasPrefix(l, "---") || strings.HasPrefix(l, "+++"):
		case strings.HasPrefix(l, "-"):
			minus = append(minus, l[1:])
		case strings.HasPrefix(l, "+"):
			plus = append(plus, l[1:])
		}
	}
	const cut = `, "--pass-within", "15s"`
	if len(minus) != 1 || len(plus) != 1 || strings.Count(minus[0], cut) != 1 || strings.Replace(minus[0], cut, "", 1) != plus[0] {
		return fmt.Errorf("-U0 removes %q and adds %q", minus, plus)
	}
	return nil
}

func (w *gtplWorld) fPasses() error {
	var errs []error
	if w.live.code != 0 {
		errs = append(errs, fmt.Errorf("the run exited %d", w.live.code))
	}
	if n := strings.Count(w.live.stdout, "\n--- PASS: "+gtplOrderTest+" ("); n != 3 {
		errs = append(errs, fmt.Errorf("%d --- PASS lines, want 3", n))
	}
	if strings.Contains(w.live.stdout, "lanediag_test.go:") || strings.Contains(w.live.stdout, "--- FAIL") {
		errs = append(errs, errors.New("the run printed a lanediag_test.go: error or --- FAIL line"))
	}
	if len(errs) > 0 {
		errs = append(errs, errors.New(w.live.String()))
	}
	return errors.Join(errs...)
}

func (w *gtplWorld) testBoundBlock() error {
	b, err := gtplBlock("Test bound (P-101)")
	if err != nil {
		return err
	}
	if !strings.Contains(b, "**F** = `"+w.f+"`") {
		return errors.New("the Test bound block does not name F")
	}
	if strings.Count(b, "--- PASS: "+gtplOrderTest+" (") != 3 || !strings.Contains(b, "ok  \t"+gtplGateModule+"\t") {
		return errors.New("the Test bound block does not give the three --- PASS lines and the ok line")
	}
	if !strings.Contains(b, "`GOWORK=off go -C tools/harness-gate test -count=3 -v -run '^"+gtplOrderTest+"$' .`") {
		return errors.New("the Test bound block does not name the command")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Launch records of 7dbd9eb are kept and E' holds the Windows lane longer.

const (
	gtplR2Log = gtplRuns + "interrupted/lanerun-win-7dbd9eb-20261217T0150Z.txt"
	gtplR2Rec = gtplRuns + "interrupted/win-7dbd9eb-20261217T0150Z.txt"
)

func (w *gtplWorld) findR2EP() error {
	out, err := gtplGit("log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%H", gtplHead, "--", gtplR2Log)
	if err != nil {
		return err
	}
	if w.r2, err = gtplOne("git log --diff-filter=A R2's log", out); err != nil {
		return err
	}
	if w.r2 != gtplR2 {
		return fmt.Errorf("R2 is %s, want %s", w.r2, gtplR2)
	}
	out, err = gtplGit("rev-list", "--first-parent", "--no-merges", "--reverse", w.r2+".."+gtplHead)
	if err != nil {
		return err
	}
	for _, c := range gtplLines(out) {
		if ok, err := gtplOnlyDHS50(c, []string{"x"}); err != nil {
			return err
		} else if ok {
			w.ep = c
			break
		}
	}
	if w.ep != gtplEPrime {
		return fmt.Errorf("E' is %q, want %s", w.ep, gtplEPrime)
	}
	return nil
}

func (w *gtplWorld) readR2() error {
	var err error
	if w.r2Log, err = gtplShow(w.r2, gtplR2Log); err != nil {
		return err
	}
	w.r2Rec, err = gtplShow(w.r2, gtplR2Rec)
	return err
}

func (w *gtplWorld) r2Adds() error {
	p, err := gtplParents(w.r2)
	if err != nil {
		return err
	}
	st, err := gtplNameStatus(w.r2)
	if err != nil {
		return err
	}
	if len(p) != 1 || !slices.Equal(st, []string{"A\t" + gtplR2Log, "A\t" + gtplR2Rec}) {
		return fmt.Errorf("R2 has parents %v and name-status %q", p, st)
	}
	return nil
}

func (w *gtplWorld) r2LogKilled() error {
	s := string(w.r2Log)
	if _, _, err := gtplSeal(w.r2Log); err != nil {
		return fmt.Errorf("R2's launcher log: %w", err)
	}
	if !gtplHasLine(s, "lanerun: hold 4h0m0s") || !gtplHasLine(s, "lanerun: killed at hold deadline 4h0m0s") || !strings.Contains(s, "\nlanerun: command \"C:\\\\Program Files\\\\PowerShell\\\\7\\\\pwsh.exe\" ") {
		return fmt.Errorf("R2's launcher log lacks its hold, kill or whole pwsh.exe command line:\n%s", s)
	}
	if strings.Contains(s, "lanerun: exit") || strings.Contains(s, "lanerun: set-up error:") {
		return errors.New("R2's launcher log has a lanerun: exit or set-up error line")
	}
	return nil
}

func (w *gtplWorld) r2RecNoSeal() error {
	l := gtplLines(string(w.r2Rec))
	if len(l) == 0 || strings.HasPrefix(l[len(l)-1], "sha256:") {
		return errors.New("R2's gate record ends with a sha256: line")
	}
	return nil
}

func (w *gtplWorld) log0149() error {
	const p = gtplRuns + "lanerun-win-7dbd9eb-20261217T0149Z.txt"
	for _, at := range []string{w.ep, gtplHead} {
		r, err := gtplGitRun("diff", "--exit-code", gtplRec0149, at, "--", p)
		if err != nil {
			return err
		}
		if r.code != 0 {
			return fmt.Errorf("the 0149Z log at %s differs from %s", at[:8], gtplRec0149[:8])
		}
	}
	ls, err := gtplLsRuns(gtplHead)
	if err != nil {
		return err
	}
	var top []string
	for _, f := range ls {
		if !strings.Contains(strings.TrimPrefix(f, gtplRuns), "/") && strings.Contains(f, "-7dbd9eb-") {
			top = append(top, f)
		}
	}
	if !slices.Equal(top, []string{p}) {
		return fmt.Errorf("top-level runs/ files of 7dbd9eb: %q", top)
	}
	return nil
}

func (w *gtplWorld) epAfterR2() error {
	p, err := gtplParents(w.ep)
	if err != nil {
		return err
	}
	ok, err := gtplOnlyDHS50(w.ep, p)
	if err != nil {
		return err
	}
	if len(p) != 1 || p[0] != w.r2 || !ok {
		return fmt.Errorf("E' has parents %v and changes more than DH-S-50.md (%v)", p, ok)
	}
	return nil
}

func (w *gtplWorld) epWinLogs() error {
	ls, err := gtplLsRuns(gtplHead)
	if err != nil {
		return err
	}
	re := regexp.MustCompile(`^win-9776dc1-(\d{8}T\d{4}Z)\.txt$`)
	n := 0
	var errs []error
	for _, f := range ls {
		m := re.FindStringSubmatch(strings.TrimPrefix(f, gtplRuns))
		if m == nil {
			continue
		}
		n++
		log, err := gtplShowText(gtplHead, gtplRuns+"lanerun-win-9776dc1-"+m[1]+".txt")
		if err != nil {
			errs = append(errs, fmt.Errorf("%s has no launcher log of its stamp: %w", f, err))
			continue
		}
		if !gtplHasLine(log, "lanerun: hold 6h40m0s") || !strings.Contains(log, "\nlanerun: command \"C:\\\\Program Files\\\\PowerShell\\\\7\\\\pwsh.exe\" ") || strings.Contains(log, "set-up error") {
			errs = append(errs, fmt.Errorf("lanerun-win-9776dc1-%s.txt lacks hold 6h40m0s or the whole pwsh.exe path, or has a set-up error", m[1]))
		}
	}
	if n == 0 {
		errs = append(errs, errors.New("no Windows gate record of E' at H"))
	}
	return errors.Join(errs...)
}

func (w *gtplWorld) supersededR2() error {
	sup, err := gtplBlock("Superseded runs (P-92)")
	if err != nil {
		return err
	}
	l1, ok1 := gtplLineWith(sup, "| Windows launch 1 |", "lanerun-win-7dbd9eb-20261217T0149Z.txt")
	l2, ok2 := gtplLineWith(sup, "| Windows launch 2 |", "interrupted/lanerun-win-7dbd9eb-20261217T0150Z.txt", "interrupted/win-7dbd9eb-20261217T0150Z.txt")
	if !ok1 || !strings.Contains(l1, "launch defect") || !strings.Contains(l1, "No attempt") {
		return errors.New("Superseded runs does not list launch 1 as a launch defect with no attempt")
	}
	if !ok2 || !strings.Contains(l2, "interrupted attempt 1") || !strings.Contains(l2, "not judged") {
		return errors.New("Superseded runs does not list R2's run as interrupted attempt 1, not judged")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Superseded launcher logs preserve the WSL pair.

func (w *gtplWorld) zCompare() error {
	if _, err := gtplBlock("Superseded runs (P-92)"); err != nil {
		return err
	}
	var err error
	w.lsH, err = gtplLsRuns(w.e)
	return err
}

func (w *gtplWorld) zAdds() ([]string, error) {
	st, err := gtplNameStatus(gtplZRecords)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, s := range st {
		p, ok := strings.CutPrefix(s, "A\t")
		if !ok {
			return nil, fmt.Errorf("%s: %q is not an add", gtplZRecords[:8], s)
		}
		files = append(files, p)
	}
	return files, nil
}

func (w *gtplWorld) zUnchanged() error {
	files, err := w.zAdds()
	if err != nil {
		return err
	}
	if len(files) != 3 {
		return fmt.Errorf("d898cc93 adds %d files, want 3", len(files))
	}
	for _, f := range files {
		r, err := gtplGitRun("diff", "--quiet", gtplZRecords, w.e, "--", f)
		if err != nil {
			return err
		}
		if r.code != 0 || !slices.Contains(w.lsH, f) {
			return fmt.Errorf("%s is not unchanged at E", f)
		}
	}
	return nil
}

func (w *gtplWorld) present(name string) bool { return slices.Contains(w.lsH, gtplRuns+name) }

func (w *gtplWorld) win0659() error {
	const n = "lanerun-win-8f5b58f-20261216T0659Z.txt"
	sup, _ := gtplBlock("Superseded runs (P-92)")
	if !w.present(n) {
		if l, ok := gtplLineWith(sup, n); !ok || !strings.Contains(l, "missing") {
			return fmt.Errorf("%s is absent at E and not listed as missing", n)
		}
	}
	return nil
}

func (w *gtplWorld) wslPair() error {
	const out, in = "lanerun-wsl-8f5b58f-20261216T0840Z.txt", "lanerun-wsl-8f5b58f-20261216T0840Z-inner.txt"
	a, b := w.present(out), w.present(in)
	if a != b {
		return fmt.Errorf("WSL launcher log present %v, inner log present %v", a, b)
	}
	if a {
		return nil
	}
	// Both absent: the block names at least one as missing, the other as
	// missing too or as a withheld mate.
	sup, err := gtplBlock("Superseded runs (P-92)")
	if err != nil {
		return err
	}
	missing := 0
	for _, n := range []string{out, in} {
		l, ok := gtplLineWith(sup, n)
		switch {
		case ok && strings.Contains(l, "missing"):
			missing++
		case ok && strings.Contains(l, "withheld"):
		default:
			return fmt.Errorf("%s is absent at E and the block neither lists it as missing nor as a withheld mate", n)
		}
	}
	if missing == 0 {
		return errors.New("the WSL pair is absent at E and the block lists neither log as missing")
	}
	return nil
}

func (w *gtplWorld) zRows() error {
	sup, err := gtplBlock("Superseded runs (P-92)")
	if err != nil {
		return err
	}
	files, err := w.zAdds()
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range files {
		name := path.Base(f)
		row, ok := gtplLineWith(sup, "| `"+name+"` |")
		if !ok {
			errs = append(errs, fmt.Errorf("the block has no row for %s", name))
			continue
		}
		if strings.HasSuffix(name, "-rehearse.txt") {
			if !strings.Contains(row, "none") {
				errs = append(errs, fmt.Errorf("rehearsal row %q", row))
			}
			continue
		}
		rec, err := gtplShowText(w.e, f)
		if err != nil {
			return err
		}
		for _, g := range gtplFailingGates(rec) {
			if !strings.Contains(row, "`"+g+"`") {
				errs = append(errs, fmt.Errorf("%s's row does not list failing gate %s", name, g))
			}
		}
		self := regexp.MustCompile(`(?m)^harness-gate: PASS self \([^)]+\)$`).FindString(rec)
		if self == "" || !strings.Contains(row, "`"+self+"`") {
			errs = append(errs, fmt.Errorf("%s's row does not give its self result %q", name, self))
		}
	}
	return errors.Join(errs...)
}

func (w *gtplWorld) lHash() error {
	sup, err := gtplBlock("Superseded runs (P-92)")
	if err != nil {
		return err
	}
	m := regexp.MustCompile("\\*\\*\\(L\\)\\*\\* is `([0-9a-f]{40})`").FindStringSubmatch(sup)
	var want []string
	for _, f := range w.lsH {
		if b := path.Base(f); strings.HasPrefix(b, "lanerun-") && strings.Contains(b, "-8f5b58f-") {
			want = append(want, "A\t"+f)
		}
	}
	if len(want) == 0 {
		if m != nil || !strings.Contains(sup, "no (L)") {
			return errors.New("no launcher log of Z is present at E, yet the block does not read \"no (L)\" alone")
		}
		return nil
	}
	if m == nil {
		return errors.New("launcher logs of Z are present at E, yet the block gives no hash of (L)")
	}
	st, err := gtplNameStatus(m[1])
	if err != nil {
		return err
	}
	if !slices.Equal(st, want) {
		return fmt.Errorf("(L) %s adds %q, the present logs are %q", m[1][:8], st, want)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: The WSL launch defect on E' is filed without an attempt and the
// WSL lane starts wsl.sh.

var gtplWSLFiles = map[string]string{
	"launchfail-wsl-9776dc1-20261218T0805Z.txt":       "68ea2e2c29637096af4174e2a5598208d656030a5b37644c38b497d504d22c5b",
	"launchfail-wsl-9776dc1-20261218T0805Z-inner.txt": "230efbbc3febccc55cd724f01087796aeae1ad6437f48729eac854ee7df22dfe",
	"lanerun-wsl-9776dc1-20261218T0914Z.txt":          "b18b55b25b11fccb4dafc5bdddabca5a66a21639545c8fb62f9917c5819b01f0",
	"lanerun-wsl-9776dc1-20261218T0914Z-inner.txt":    "2a2d69123ce7764b77ab8d974a94c5c77b5fc21795d1372c2deceeed83c88941",
}

func (w *gtplWorld) findL() error {
	find := func(name string) (string, error) {
		out, err := gtplGit("log", "--first-parent", "--no-merges", "--diff-filter=A", "--format=%H", gtplHead, "--", gtplRuns+name)
		if err != nil {
			return "", err
		}
		return gtplOne("git log --diff-filter=A "+name, out)
	}
	var err error
	if w.l, err = find("launchfail-wsl-9776dc1-20261218T0805Z.txt"); err != nil {
		return err
	}
	if w.l2, err = find("lanerun-wsl-9776dc1-20261218T0914Z.txt"); err != nil {
		return err
	}
	w.lsH, err = gtplLsRuns(gtplHead)
	fmt.Printf("    L = %s, L2 = %s\n", w.l[:8], w.l2[:8])
	return err
}

func (w *gtplWorld) addsPair(c, stamp, prefix string) error {
	p, err := gtplParents(c)
	if err != nil {
		return err
	}
	st, err := gtplNameStatus(c)
	if err != nil {
		return err
	}
	a, b := prefix+"-wsl-9776dc1-"+stamp+".txt", prefix+"-wsl-9776dc1-"+stamp+"-inner.txt"
	want := []string{"A\t" + gtplRuns + a, "A\t" + gtplRuns + b}
	sort.Strings(st)
	sort.Strings(want)
	if len(p) != 1 || !slices.Equal(st, want) {
		return fmt.Errorf("%s has parents %v and name-status %q", c[:8], p, st)
	}
	for _, n := range []string{a, b} {
		data, err := gtplShow(c, gtplRuns+n)
		if err != nil {
			return err
		}
		if got := gtplFileSHA(data); got != gtplWSLFiles[n] {
			return fmt.Errorf("%s as %s added it: SHA-256 %s, want %s", n, c[:8], got, gtplWSLFiles[n])
		}
		r, err := gtplGitRun("diff", "--quiet", c, gtplHead, "--", gtplRuns+n)
		if err != nil {
			return err
		}
		if r.code != 0 {
			return fmt.Errorf("%s at H differs from %s's blob", n, c[:8])
		}
	}
	return nil
}

func (w *gtplWorld) onlyNamed(stamp, prefix string) error {
	var got []string
	for _, f := range w.lsH {
		if strings.Contains(f, "9776dc1-"+stamp) {
			got = append(got, f)
		}
	}
	want := []string{gtplRuns + prefix + "-wsl-9776dc1-" + stamp + "-inner.txt", gtplRuns + prefix + "-wsl-9776dc1-" + stamp + ".txt"}
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		return fmt.Errorf("files of the %s run at H: %q, want %q", stamp, got, want)
	}
	return nil
}

func (w *gtplWorld) seal0914() error {
	for _, n := range []string{"lanerun-wsl-9776dc1-20261218T0914Z.txt", "lanerun-wsl-9776dc1-20261218T0914Z-inner.txt"} {
		data, err := gtplShow(gtplHead, gtplRuns+n)
		if err != nil {
			return err
		}
		_, prev, err := gtplSeal(data)
		if err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
		if prev != "lanerun: exit 3" {
			return fmt.Errorf("%s: the line before the seal is %q", n, prev)
		}
	}
	return nil
}

var gtplWSLCmdRE = regexp.MustCompile(`(?m)^lanerun: command C:\\Windows\\System32\\wsl\.exe -e bash -lc "(.*)"$`)

type gtplWSLLog struct{ stamp, wdir, outer, inner string }

func (w *gtplWorld) wslLogs() ([]gtplWSLLog, error) {
	re := regexp.MustCompile(`^lanerun-wsl-9776dc1-(\d{8}T\d{4}Z)\.txt$`)
	var out []gtplWSLLog
	for _, f := range w.lsH {
		m := re.FindStringSubmatch(strings.TrimPrefix(f, gtplRuns))
		if m == nil {
			continue
		}
		outer, err := gtplShowText(gtplHead, f)
		if err != nil {
			return nil, err
		}
		inner, err := gtplShowText(gtplHead, gtplRuns+"lanerun-wsl-9776dc1-"+m[1]+"-inner.txt")
		if err != nil {
			return nil, fmt.Errorf("%s has no inner log: %w", f, err)
		}
		c := gtplWSLCmdRE.FindStringSubmatch(outer)
		if c == nil {
			return nil, fmt.Errorf("%s has no wsl.exe -e bash -lc command line", f)
		}
		wd := regexp.MustCompile(`^cd (/\S+) && `).FindStringSubmatch(c[1])
		if wd == nil {
			return nil, fmt.Errorf("%s: inner command does not start with cd <wdir>", f)
		}
		out = append(out, gtplWSLLog{m[1], wd[1], outer, inner})
	}
	if len(out) == 0 {
		return nil, errors.New("no top-level lanerun-wsl-9776dc1 launcher log at H")
	}
	return out, nil
}

const (
	gtplWSLGoBin  = "/home/dsh/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.5.linux-amd64/bin"
	gtplWSLPython = "/home/dsh/opt/cpython-3.12.16/bin/python3"
)

func (w *gtplWorld) innerCmds() error {
	logs, err := w.wslLogs()
	if err != nil {
		return err
	}
	var errs []error
	others := 0
	for _, l := range logs {
		inner := gtplWSLCmdRE.FindStringSubmatch(l.outer)[1]
		tail := fmt.Sprintf("exec %[1]s/../harness-gate-9776dc1 lanerun --hold 235m --end-on-stdin-eof --log %[1]s/../lanerun-wsl-9776dc1-%[2]s-inner.txt -- bash %[1]s/tools/harness-gate/lanes/wsl.sh", l.wdir, l.stamp)
		if l.stamp == "20261218T0914Z" {
			if inner != "cd "+l.wdir+" && "+tail {
				errs = append(errs, fmt.Errorf("the 0914Z inner command is not P-117 (3)'s unamended form: %s", inner))
			}
			continue
		}
		others++
		want := "cd " + l.wdir + " && export PATH=" + gtplWSLGoBin + ":$PATH DSH_PYTHON=" + gtplWSLPython + " && " + tail
		if inner != want {
			errs = append(errs, fmt.Errorf("the %s inner command is not P-118 (3)'s:\n  got  %s\n  want %s", l.stamp, inner, want))
		}
	}
	if others == 0 {
		errs = append(errs, errors.New("no lanerun-wsl-9776dc1 launcher log other than the 0914Z one is committed"))
	}
	return errors.Join(errs...)
}

// gtplLaneOutcome decodes a lanerun log's outcome as laneLogOutcome
// (tools/harness-gate/lanediag.go) does: the first outcome line decides.
func gtplLaneOutcome(lines []string) string {
	for _, l := range lines {
		switch {
		case strings.HasPrefix(l, "lanerun: exit "):
			if n, err := strconv.Atoi(strings.TrimPrefix(l, "lanerun: exit ")); err == nil {
				return strconv.Itoa(n)
			}
		case strings.HasPrefix(l, "lanerun: killed at "), l == "lanerun: killed on interrupt":
			return "killed"
		case strings.HasPrefix(l, "lanerun: not acquired within "):
			return "not acquired"
		case strings.HasPrefix(l, "lanerun: turn of "):
			return "turn"
		case strings.HasPrefix(l, "lanerun: queue busy after "):
			return "queue busy"
		case strings.HasPrefix(l, "lanerun: tree not emptied"):
			return "tree not emptied"
		}
	}
	return "set-up"
}

func (w *gtplWorld) outcomesAgree() error {
	if err := w.lanediagExit0(); err != nil {
		return err
	}
	logs, err := w.wslLogs()
	if err != nil {
		return err
	}
	exitRE := regexp.MustCompile(`^lanerun: exit (\d+)$`)
	var errs []error
	for _, l := range logs {
		_, prev, err := gtplSeal([]byte(l.outer))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s launcher log: %w", l.stamp, err))
			continue
		}
		if _, _, err := gtplSeal([]byte(l.inner)); err != nil {
			errs = append(errs, fmt.Errorf("%s inner log: %w", l.stamp, err))
			continue
		}
		// A supervisor-stopped run or a reserved exit 120..123 is judged by
		// lanediag --check alone (P-117 (3)), which exited 0 above.
		if m := exitRE.FindStringSubmatch(prev); m != nil {
			n, _ := strconv.Atoi(m[1])
			if n < 120 || n > 123 {
				if got := gtplLaneOutcome(strings.Split(l.inner, "\n")); got != m[1] {
					errs = append(errs, fmt.Errorf("%s: launcher log exits %d, inner log's outcome is %s", l.stamp, n, got))
				}
			} else {
				fmt.Printf("    %s: reserved exit %d, judged by lanediag --check alone\n", l.stamp, n)
			}
		} else {
			fmt.Printf("    %s: outcome %q, judged by lanediag --check alone\n", l.stamp, prev)
		}
		if !gtplHasLine(l.inner, "lanerun: command bash "+l.wdir+"/tools/harness-gate/lanes/wsl.sh") || !gtplHasLine(l.inner, "lanerun: hold 3h55m0s") || strings.Contains(l.inner, "lanerun: set-up error:") {
			errs = append(errs, fmt.Errorf("%s: the inner log does not run wsl.sh with hold 3h55m0s", l.stamp))
		}
	}
	return errors.Join(errs...)
}

func (w *gtplWorld) wslMarks() error {
	a, b, err := gtplParts()
	if err != nil {
		return err
	}
	earlier, err := gtplBlock("Earlier records (P-92)")
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range []struct {
		bullet, mark, commit string
		names, partBNames    []string
	}{
		{"- WSL launch `0805Z`", "launch defect (P-117), no attempt", w.l,
			[]string{"lanerun-wsl-9776dc1-20261218T0805Z.txt", "lanerun-wsl-9776dc1-20261218T0805Z-inner.txt"},
			[]string{"launchfail-wsl-9776dc1-20261218T0805Z.txt", "launchfail-wsl-9776dc1-20261218T0805Z-inner.txt"}},
		{"- WSL run `0914Z`", "preflight stop at check 3, `/usr/local/go` go1.27.4 (P-118), no attempt", w.l2,
			[]string{"lanerun-wsl-9776dc1-20261218T0914Z.txt", "lanerun-wsl-9776dc1-20261218T0914Z-inner.txt"},
			[]string{"lanerun-wsl-9776dc1-20261218T0914Z.txt", "lanerun-wsl-9776dc1-20261218T0914Z-inner.txt"}},
	} {
		row, ok := gtplLineWith(a, "**"+m.mark+"**")
		if !ok {
			errs = append(errs, fmt.Errorf("part (a) does not mark %q", m.mark))
		} else {
			// Part (a) lists the run under its original names with both hashes.
			for i, n := range m.names {
				h := gtplWSLFiles[m.partBNames[i]]
				if !strings.Contains(row, n+"` (") || !strings.Contains(row, "SHA-256 `"+h+"`") {
					errs = append(errs, fmt.Errorf("part (a)'s %q row does not list %s with SHA-256 %s", m.mark, n, h[:8]))
				}
			}
		}
		l, _ := gtplBullet(b, m.bullet)
		if !strings.Contains(l, m.mark) || !strings.Contains(l, "`"+m.commit[:8]+"`") {
			errs = append(errs, fmt.Errorf("part (b) does not mark %s %q naming %s", m.bullet, m.mark, m.commit[:8]))
		}
		for _, n := range m.partBNames {
			if !strings.Contains(l, "`"+n+"`") {
				errs = append(errs, fmt.Errorf("part (b)'s %s bullet does not name %s", m.bullet, n))
			}
		}
	}
	for _, s := range []string{"9776dc1-20261218T0805Z", "9776dc1-20261218T0914Z"} {
		if strings.Contains(earlier, s) {
			errs = append(errs, fmt.Errorf("Earlier records has a line about %s", s))
		}
	}
	// The WSL lane's first record of E' after L2 is its attempt 1.
	out, err := gtplGit("log", "--first-parent", "--no-merges", "--reverse", "--diff-filter=A", "--name-only", "--format=", w.l2+".."+gtplHead, "--", gtplRuns)
	if err != nil {
		return err
	}
	first := ""
	for _, f := range gtplLines(out) {
		if regexp.MustCompile(`^wsl-9776dc1-\d{8}T\d{4}Z\.txt$`).MatchString(path.Base(f)) {
			first = path.Base(f)
			break
		}
	}
	if l, _ := gtplBullet(b, "- WSL attempt 1, "); first == "" || !strings.Contains(l, "`"+first+"`") {
		errs = append(errs, fmt.Errorf("part (b)'s WSL attempt 1 is not the first WSL record of E' after L2 (%q)", first))
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Step trace.

type gtplTraceStep struct{ line, status string }

type gtplTraceScenario struct {
	title string
	steps []gtplTraceStep
}

type gtplFeatureScenario struct {
	title string
	steps []string
}

var (
	gtplTraceMu  sync.Mutex
	gtplTraceLog []*gtplTraceScenario
)

func gtplReadFeature() ([]gtplFeatureScenario, map[string]string, error) {
	data, err := os.ReadFile(gtplFeature)
	if err != nil {
		return nil, nil, err
	}
	var out []gtplFeatureScenario
	keywords := map[string]string{}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if title, ok := strings.CutPrefix(line, "Scenario:"); ok {
			out = append(out, gtplFeatureScenario{title: strings.TrimSpace(title)})
			continue
		}
		for _, kw := range []string{"Given", "When", "Then", "And", "But"} {
			if text, ok := strings.CutPrefix(line, kw+" "); ok && len(out) > 0 {
				out[len(out)-1].steps = append(out[len(out)-1].steps, kw+" "+text)
				if _, seen := keywords[text]; !seen {
					keywords[text] = kw
				}
			}
		}
	}
	return out, keywords, nil
}

type gtplTracer struct {
	feature []gtplFeatureScenario
	current *gtplTraceScenario
	want    []string
	start   time.Time
	failed  bool
}

func (tr *gtplTracer) beforeScenario(sc *godog.Scenario) {
	tr.current = &gtplTraceScenario{title: sc.Name}
	tr.failed = false
	tr.want = nil
	for _, f := range tr.feature {
		if f.title == sc.Name {
			tr.want = f.steps
		}
	}
	gtplTraceMu.Lock()
	gtplTraceLog = append(gtplTraceLog, tr.current)
	gtplTraceMu.Unlock()
	fmt.Printf("Scenario: %s\n", sc.Name)
}

// line is the step's keyword line as the feature writes it at this position.
func (tr *gtplTracer) line(st *godog.Step) string {
	i := len(tr.current.steps)
	if i < len(tr.want) && strings.HasSuffix(tr.want[i], " "+st.Text) {
		return tr.want[i]
	}
	return "Step " + st.Text
}

func (tr *gtplTracer) beforeStep(st *godog.Step) {
	if tr.failed || tr.current == nil {
		return
	}
	line := tr.line(st)
	tr.current.steps = append(tr.current.steps, gtplTraceStep{line: line})
	fmt.Printf("  %s\n", line)
	tr.start = time.Now()
}

func (tr *gtplTracer) afterStep(status godog.StepResultStatus, err error) {
	if tr.failed || tr.current == nil || len(tr.current.steps) == 0 {
		return
	}
	last := &tr.current.steps[len(tr.current.steps)-1]
	secs := strconv.FormatFloat(time.Since(tr.start).Seconds(), 'f', 3, 64) + "s"
	switch {
	case err == nil && status == godog.StepPassed:
		last.status = "done"
		fmt.Printf("  -> done. (%s)\n", secs)
	case status == godog.StepSkipped:
		last.status = "skipped"
		fmt.Printf("  -> skipped: %v (%s)\n", err, secs)
		tr.failed = true
	default:
		msg := fmt.Sprintf("step %s", status)
		if err != nil {
			msg, _, _ = strings.Cut(err.Error(), "\n")
		}
		last.status = "error"
		fmt.Printf("  -> error: %s (%s)\n", msg, secs)
		tr.failed = true
	}
}

// gtplCheckTrace checks that every wanted scenario ran and traced every one of
// its steps, in order, each done.
func gtplCheckTrace(want []gtplFeatureScenario) error {
	gtplTraceMu.Lock()
	defer gtplTraceMu.Unlock()
	var errs []error
	for _, sc := range want {
		i := slices.IndexFunc(gtplTraceLog, func(t *gtplTraceScenario) bool { return t.title == sc.title })
		if i < 0 {
			errs = append(errs, fmt.Errorf("scenario %q did not run", sc.title))
			continue
		}
		got := gtplTraceLog[i].steps
		for j, line := range sc.steps {
			switch {
			case j >= len(got):
				errs = append(errs, fmt.Errorf("scenario %q: step %q printed nothing", sc.title, line))
			case got[j].line != line:
				errs = append(errs, fmt.Errorf("scenario %q: step %d traced as %q, want %q", sc.title, j+1, got[j].line, line))
			case got[j].status != "done":
				errs = append(errs, fmt.Errorf("scenario %q: step %q ended %q, want done", sc.title, line, got[j].status))
			}
		}
		if len(got) > len(sc.steps) {
			errs = append(errs, fmt.Errorf("scenario %q traced %d steps, the feature has %d", sc.title, len(got), len(sc.steps)))
		}
	}
	return errors.Join(errs...)
}

// ---------------------------------------------------------------------------
// Registration and entrypoint.

func gtplStep(text string) string { return "^" + regexp.QuoteMeta(text) + "$" }

func InitializeScenario_senders_uploads_importer_and_updater_harness_gate_tests_within_the_per_iteration_limit(ctx *godog.ScenarioContext) {
	w := &gtplWorld{}
	feature, _, _ := gtplReadFeature()
	tr := &gtplTracer{feature: feature}
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*w = gtplWorld{}
		tr.beforeScenario(sc)
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		tr.beforeStep(st)
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, _ *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		tr.afterStep(status, err)
		return c, nil
	})

	steps := map[string]func() error{
		// Shared.
		"the scenario commit X that DH-S-50.md on E names for all three scenario results":                      w.scenarioX,
		"X holds Stage 3.12's squash commit":                                                                   w.xHolds312,
		"the lane machine's run of X used a fresh clean worktree of X, lane Go 1.27.5 and DSH_GATE_SELF unset": w.laneRunClean,
		"selfTimeout read from tools/harness-gate/gates.go on X":                                               w.selfTimeoutX,
		"the PR head with full history, origin/main fetched and the PR description":                            w.prReady,
		"lanediag --check runs by P-90 (C3)'s rule for the launcher":                                           w.runLanediag,
		"lanediag --check exits 0":                                                                             w.lanediagExit0,
		// Plain go test.
		"the log of Forge's per-iteration command run on X is read":               w.readLog("forge"),
		"the command run is exactly Forge's per-iteration command for the module": w.forgeCommand,
		"it exits 0 and the root package's ok line reports at most 1200 seconds":  w.forgeExit,
		"DH-S-50.md records the same root package time for X":                     w.forgeRecorded,
		// Guarded tests.
		"the guarded-test table recorded in DH-S-50.md, each test guarded by requireSelfGate on X":         w.guardedTable,
		"the log of the guarded-test command run on X with DSH_GATE_SELF=1 is read":                        w.readGuardedSelf,
		"the guarded-test command runs now in a fresh clean worktree of X with DSH_GATE_SELF unset":        w.runGuardedUnset,
		"the run used the recorded table's names and a -timeout of at least selfTimeout":                   w.guardedUsedTable,
		"every listed test reports --- PASS and none reports --- SKIP under DSH_GATE_SELF=1":               w.guardedPass,
		`no "panic: test timed out" is printed and the ok line reports at most selfTimeout in seconds`:     w.guardedNoPanic,
		"with the variable unset each listed test reports --- SKIP naming DSH_GATE_SELF, recorded and now": w.guardedSkipBoth,
		"DH-S-50.md records the -timeout used and selfTimeout":                                             w.guardedRecorded,
		// Self gate.
		"the log of the self gate command run on X is read":                               w.readSelf,
		"the command run is the self gate command with -timeout selfTimeout":              w.selfCommand,
		`it exits 0 and prints no "panic: test timed out"`:                                w.selfExit,
		"the root package's ok line reports at most two thirds of selfTimeout in seconds": w.selfTwoThirds,
		"selfTimeout is at least the bound Stage 1.4 left":                                w.selfAtLeast14,
		"DH-S-50.md records the self gate result and selfTimeout for X":                   w.selfRecorded,
		// Chain.
		"DH-S-50.md on E is read and git rev-list --first-parent X..E is listed and each commit is checked":                                                               w.listChain,
		"all three scenario results in DH-S-50.md name the same commit X and pass":                                                                                        w.resultsSameX,
		"Stage 3.12's squash commit and F are ancestors of X, and X is an ancestor of E":                                                                                  w.chainAncestors,
		`E is G, the one commit that adds "New E (P-119): " after E', or the E selected at Z_X' once a new X after G replaces it, and S19 on origin/main is its ancestor`: w.eIsG,
		"every commit of X..E is DH-S-50.md-only, a clean merge of origin/main, a record commit of a superseded E or the main repair":                                     w.chainCases,
		"the PR description lists each commit of X..E with its case":                                                                                                      w.chainListed,
		// Lanes on E.
		"E's coverage.go has no soffice entry and Stage 3.12's squash commit and S19 are ancestors of E":                              w.noSoffice,
		"E''s records are byte for byte as their record commits added them and are listed in Superseded runs in two parts":            w.ePrimeRecords,
		"Windows attempt 1 of E' alone has its budget gate covered by operator answer (A), with no session":                           w.winAttempt1Covered,
		"part (b) marks Windows attempt 2 and WSL attempt 1 with the lines their records hold":                                        w.partBMarks,
		"both BudgetEnv sessions on G are entered whole in the one block P-122 (1) names, the search session failed and never passed": w.sessionsEarlierOnly,
		"no record of G later than attempt 1 exists, none is a counted attempt and none is accepted":                                  w.noLaterG,
		"lanediag --check exits 0 and Earlier records names its command, build and exit code":                                         w.lanediagNamed,
		// Lanes end.
		"the operator's answer A to stage-3-9-g-dirsource-budget recorded under P-122":                                           w.operatorA,
		"G's records commit, the runs added after it and the runs tree at H are read":                                            w.readGRecords,
		"the records commit has parent G and adds exactly G's two files":                                                         w.gRecParent,
		"no Stage 3.9 commit after the records commit adds any file under runs/":                                                 w.noLaterAdds,
		"G's two files at H are byte for byte as the records commit added them":                                                  w.gByteForByte,
		"the runs tree at H lists no other file of G":                                                                            w.noOtherG,
		"every commit of E..H is the records commit, a clean merge of origin/main or a DH-S-50.md-only commit":                   w.eToH,
		`attempt 1 on G is "P-92 (5) (d)'s record; not accepted" and is named in no Accepted failures block`:                     w.attempt1Mark,
		"the Lanes end (P-122) block follows Superseded runs, quotes no seal, names both sessions and holds the waiting capture": w.lanesEndBlock,
		// Order dependence.
		"F, found by the Test bound check step's git log -S command":                                                                                         w.findF,
		`"git diff --numstat <F>^ <F>" and "git diff -U0 <F>^ <F>" are read`:                                                                                 w.readFDiffs,
		`"GOWORK=off go -C tools/harness-gate test -count=3 -v -run '^TestLanediagKeepsAnOrderDependentDeadlockOwn$' ." runs in a fresh clean worktree of F`: w.runF,
		`the numstat prints exactly the one tab-separated line "1 1 tools/harness-gate/lanediag_test.go"`:                                                    w.numstatIs,
		`the one removed line differs from the one added line only by the missing ', "--pass-within", "15s"'`:                                                w.removedAdded,
		`the run exits 0 with three "--- PASS: TestLanediagKeepsAnOrderDependentDeadlockOwn" lines and no "lanediag_test.go:" error line`:                    w.fPasses,
		"the PR's Test bound (P-101) block names F and that output":                                                                                          w.testBoundBlock,
		// R2 and E'.
		"R2 and E' found as P-110 (2) and (3) say":                                                                                       w.findR2EP,
		"R2's files, the 0149Z log and E''s Windows launcher logs and gate records are read":                                             w.readR2,
		"R2 has one parent and adds exactly its two files under runs/interrupted/":                                                       w.r2Adds,
		"R2's launcher log was killed at its 4h0m0s hold deadline with the pwsh.exe path whole and ends with its seal":                   w.r2LogKilled,
		"R2's gate record has no sha256 line at its end":                                                                                 w.r2RecNoSeal,
		"the 0149Z log is unchanged and is the only top-level file of runs/ holding -7dbd9eb-":                                           w.log0149,
		"E' follows R2 on the first-parent chain and changes only DH-S-50.md":                                                            w.epAfterR2,
		"every Windows gate record of E' has a launcher log of its stamp with hold 6h40m0s, the pwsh.exe path whole and no set-up error": w.epWinLogs,
		"Superseded runs lists 7dbd9eb's launch 1 as a launch defect with no attempt and R2's run as interrupted attempt 1, not judged":  w.supersededR2,
		// Z's WSL pair.
		"the runs tree at E is compared with the Superseded runs (P-92) block":                 w.zCompare,
		"the three files from d898cc93 are unchanged at E":                                     w.zUnchanged,
		"lanerun-win-8f5b58f-20261216T0659Z.txt is present unless listed as missing":           w.win0659,
		"the WSL launcher log and its inner log are both present or both absent":               w.wslPair,
		"the block lists the three original records with their failing gates and self results": w.zRows,
		"the block gives the hash of (L), whose diff adds exactly the present logs":            w.lHash,
		// WSL launch defect.
		"L and L2 are found and read and every top-level lanerun-wsl-9776dc1 launcher log and its inner log are read": w.findL,
		"L has one parent and adds exactly the two launchfail logs with their SHA-256 values": func() error {
			return w.addsPair(w.l, "20261218T0805Z", "launchfail")
		},
		"no file of the 0805Z launch is under runs/interrupted/ or carries a lanerun- name": func() error {
			return w.onlyNamed("20261218T0805Z", "launchfail")
		},
		"L2 has one parent and adds exactly the two 0914Z logs with their SHA-256 values": func() error {
			return w.addsPair(w.l2, "20261218T0914Z", "lanerun")
		},
		`each 0914Z log ends with a seal over every byte before it, after "lanerun: exit 3"`: w.seal0914,
		"no file of the 0914Z run is under runs/interrupted/ or carries a launchfail- name": func() error {
			return w.onlyNamed("20261218T0914Z", "lanerun")
		},
		"the 0914Z log holds the unamended inner command and every other launcher log runs P-118 (3)'s inner command": w.innerCmds,
		"each launcher log's outcome agrees with its inner log's, and each inner log runs wsl.sh with hold 3h55m0s":   w.outcomesAgree,
		"both WSL entries are marked in parts (a) and (b) of the E' listing and in no Earlier records line":           w.wslMarks,
	}
	for text, fn := range steps {
		ctx.Step(gtplStep(text), fn)
	}
}

// gtplSelectsScenario reports whether go test's -run filter can select the
// subtest of the scenario titled title.
func gtplSelectsScenario(title string) bool {
	f := flag.Lookup("test.run")
	if f == nil {
		return true
	}
	parts := strings.SplitN(f.Value.String(), "/", 2)
	if len(parts) < 2 {
		return true
	}
	re, err := regexp.Compile(parts[1])
	if err != nil {
		return true
	}
	return re.MatchString(strings.ReplaceAll(title, " ", "_"))
}

func TestE2E_senders_uploads_importer_and_updater_harness_gate_tests_within_the_per_iteration_limit(t *testing.T) {
	want, _, err := gtplReadFeature()
	if err != nil {
		t.Fatal(err)
	}
	want = slices.DeleteFunc(want, func(sc gtplFeatureScenario) bool { return !gtplSelectsScenario(sc.title) })
	if len(want) == 0 {
		t.Fatal("the -run filter selects no scenario of the feature")
	}
	gtplTraceMu.Lock()
	gtplTraceLog = nil
	gtplTraceMu.Unlock()
	gtplResetMemo()
	t.Cleanup(gtplRemoveWorktrees)

	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_harness_gate_tests_within_the_per_iteration_limit,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{gtplFeature},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
	if err := gtplCheckTrace(want); err != nil {
		t.Fatalf("step trace: %v", err)
	}
}

// The Lanes end order check finds the block as a body heading or as a pointer
// to an evidence comment, like gtplBlock does.
func TestGtplBlockLineFindsHeadingOrPointer(t *testing.T) {
	sup := "Evidence comment 101: ### Superseded runs (P-92)"
	for name, c := range map[string]struct {
		lines []string
		want  int
	}{
		"body heading":          {[]string{sup, "", "### Lanes end (P-122)"}, 2},
		"evidence comment":      {[]string{sup, "Evidence comment 102: ### Lanes end (P-122)"}, 1},
		"pointer with a suffix": {[]string{sup, "Evidence comment 102: ### Lanes end (P-122) - Stage 3.9"}, 1},
		"neither":               {[]string{sup, "**Lanes end (P-122).**", "Evidence comment 102: ### Earlier records (P-92)"}, -1},
	} {
		if got := gtplBlockLine(c.lines, "Lanes end (P-122)"); got != c.want {
			t.Errorf("%s: line %d, want %d", name, got, c.want)
		}
	}
}

// The Lanes end checks reject the weak evidence P-122 (4) (A5) does not admit.
func TestGtplLanesEndRejectsWeakEvidence(t *testing.T) {
	const e, xp = "abcdef0123456789abcdef0123456789abcdef01", "0123456abcdef0123456789abcdef0123456789a"
	head := []string{"waiting capture (P-122 (4) A5)", "UTC: 2026-12-19T03:32:24Z", "PS> git rev-parse HEAD", gtplHead}
	for name, fence := range map[string][]string{
		"Test-Path printing True":           append(slices.Clone(head), "PS> Test-Path .forge/waiting.json", "True"),
		"Test-Path with no output":          append(slices.Clone(head), "PS> Test-Path .forge/waiting.json"),
		"Test-Path output with extra lines": append(slices.Clone(head), "PS> Test-Path .forge/waiting.json", "False", "lanerun 4242"),
		"no command":                        slices.Clone(head),
		"Get-Content declaring a pid":       append(slices.Clone(head), "PS> Get-Content -Raw .forge/waiting.json", `{"jobs":[{"name":"windows lane","pid":4242}]}`),
		"Get-Content naming lanerun":        append(slices.Clone(head), "PS> Get-Content -Raw .forge/waiting.json", `{"jobs":[{"name":"lanerun","log":"x"}]}`),
		"Get-Content not JSON":              append(slices.Clone(head), "PS> Get-Content -Raw .forge/waiting.json", "{"),
	} {
		if gtplWaitingCapture(fence) == nil {
			t.Errorf("waiting capture with %s was accepted", name)
		}
	}
	for _, ok := range [][]string{
		append(slices.Clone(head), "PS> Test-Path .forge/waiting.json", "False"),
		append(slices.Clone(head), "PS> Get-Content -Raw .forge/waiting.json", `{"reason":"none","jobs":[]}`),
	} {
		if err := gtplWaitingCapture(ok); err != nil {
			t.Errorf("valid waiting capture rejected: %v", err)
		}
	}
	body := []string{"**Lanes end (P-122).**", "Stage 3.9 runs no further lane; the lane proof of its code is Stage 3.13's records (P-122 (4), option A)"}
	line := gtplA5Line(e, xp)
	for name, c := range map[string]struct {
		lines []string
		xp    string
	}{
		"A4 without the appended line":        {body, xp},
		"a line that only names E":            {append(slices.Clone(body), "E is now `"+e[:7]+"`."), xp},
		"the A5 line not last":                {append(slices.Clone(body), line, "later text"), xp},
		"the A5 line twice":                   {append(slices.Clone(body), line, line), xp},
		"the A5 line naming another new X":    {append(slices.Clone(body), gtplA5Line(e, e)), xp},
		"an appended line while G is still E": {append(slices.Clone(body), line), ""},
	} {
		if gtplCheckA5(c.lines, e, c.xp) == nil {
			t.Errorf("Lanes end block with %s was accepted", name)
		}
	}
	if err := gtplCheckA5(append(slices.Clone(body), line), e, xp); err != nil {
		t.Errorf("block ending with the exact A5 line rejected: %v", err)
	}
	if err := gtplCheckA5(body, gtplG, ""); err != nil {
		t.Errorf("block with no appended line while G is E rejected: %v", err)
	}
}

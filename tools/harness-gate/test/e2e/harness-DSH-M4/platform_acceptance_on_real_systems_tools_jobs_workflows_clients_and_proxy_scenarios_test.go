//go:build e2e

package e2e

// Stage 7.3 "Tools, Jobs, Workflows, Clients and Proxy Scenarios" (harness:DSH-M4,
// impl.md DH-S-39 steps 39.7 to 39.15). The lane scenarios run the unmodified
// harness-gate acceptance runner with --stage DH-S-39 on the WSL distribution and
// on this Windows host, exactly as the impl's evidence runs do, and read the
// evidence record it writes; the lane plumbing (psLaneExec, psAuthored, ...) is
// the Stage 5.2 suite's, in this package. The enabling-table scenario is golden
// over the committed DH-S-39 record, enabling table and profiles_pass.golden.
//
// The whole feature runs up to five lane runs, each after its preflight:
//
//	go test -tags e2e ./test/e2e/harness-DSH-M4/ -run TestE2E_platform_acceptance_on_real_systems_tools_jobs_workflows_clients_and_proxy_scenarios -timeout 720m

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// tjPreflightSource replaces main.go of harness-gate through "go build -overlay"
// only to call the DH-S-39 runner's own preflight from outside the package:
// acceptance.SelectS39 and acceptance.PreflightRows over
// acceptance.HostS39Probe(hostServiceProbe), the probe s39Host of s32run.go uses,
// with the lane shell's environment. It prints each row's record line and exits 1
// when any row is not ready.
//
//	s39-preflight <lane> <route> <comma-separated rows>
const tjPreflightSource = `package main

import (
	"context"
	"fmt"
	"os"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
)

func main() {
	lane, route, ids := os.Args[1], os.Args[2], os.Args[3]
	r, err := acceptance.ParseRoute(route)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	rows, err := acceptance.SelectS39(lane, acceptance.SplitRequired(ids))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	res, err := acceptance.PreflightRows(context.Background(), lane, r, rows, os.LookupEnv, acceptance.HostS39Probe(hostServiceProbe).Check)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	code := 0
	for _, p := range res {
		fmt.Printf("preflight: %s\n", p)
		if !p.Ready() {
			code = 1
		}
	}
	os.Exit(code)
}
`

const (
	tjPreflightLimit = 15 * time.Minute
	// tjRunLimit bounds one DH-S-39 acceptance run: the runner's scenario budget
	// (UICONV-4 alone has a 45m deadline) plus its build, preflight and secret scan.
	tjRunLimit = 120 * time.Minute
	tjFeature  = "720m"
)

var (
	tjBuildMu  sync.Mutex
	tjBuilt    = map[string]psBinaries{}
	tjBuildDir string
)

// tjBuild builds, once per system, the unmodified harness-gate binary and the
// DH-S-39 preflight binary (the same package with main.go replaced).
func tjBuild(goos string) (psBinaries, error) {
	tjBuildMu.Lock()
	defer tjBuildMu.Unlock()
	if b, ok := tjBuilt[goos]; ok {
		return b, nil
	}
	mod, err := psModuleRoot()
	if err != nil {
		return psBinaries{}, err
	}
	if tjBuildDir == "" {
		if tjBuildDir, err = os.MkdirTemp("", "harness-gate-e2e-s73-"); err != nil {
			return psBinaries{}, err
		}
	}
	src := filepath.Join(tjBuildDir, "preflight.go")
	if err := os.WriteFile(src, []byte(tjPreflightSource), 0o644); err != nil {
		return psBinaries{}, err
	}
	overlay, _ := json.Marshal(map[string]map[string]string{"Replace": {filepath.Join(mod, "main.go"): src}})
	ov := filepath.Join(tjBuildDir, "overlay.json")
	if err := os.WriteFile(ov, overlay, 0o644); err != nil {
		return psBinaries{}, err
	}
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	b := psBinaries{
		gate:      filepath.Join(tjBuildDir, "harness-gate-"+goos+ext),
		preflight: filepath.Join(tjBuildDir, "s39-preflight-"+goos+ext),
	}
	env := append(psGoEnv(), "GOWORK=off", "GOOS="+goos, "CGO_ENABLED=0")
	for _, args := range [][]string{{"build", "-o", b.gate, "."}, {"build", "-overlay", ov, "-o", b.preflight, "."}} {
		cmd := exec.Command("go", args...)
		cmd.Dir, cmd.Env = mod, env
		if out, err := cmd.CombinedOutput(); err != nil {
			return psBinaries{}, fmt.Errorf("go %s (GOOS=%s): %v\n%s", strings.Join(args, " "), goos, err, out)
		}
	}
	tjBuilt[goos] = b
	return b, nil
}

// tjExec is psLaneExec after this feature's own -timeout check, so a run the
// -timeout cannot cover fails before it starts and names this feature's budget.
func tjExec(lane, bin string, args []string, limit time.Duration) (string, int, error) {
	if psHasDeadline {
		if left := time.Until(psDeadline) - psCleanupMargin; left < limit {
			return "", -1, fmt.Errorf("%s on the %s lane may take up to %s but the go test -timeout leaves %s: rerun with -timeout %s",
				filepath.Base(bin), lane, limit, left.Round(time.Second), tjFeature)
		}
	}
	return psLaneExec(lane, bin, args, limit)
}

// tjRun is one lane's DH-S-39 acceptance run and the record it wrote.
type tjRun struct {
	runID, evidence, out, record string
	code                         int
}

type tjWorld struct {
	route acceptance.Route
	lanes []string
	ids   []string
	runs  map[string]*tjRun

	table, golden string
	states        []closure.EnablingState
	regenerated   string
}

// --- Givens ---

func (w *tjWorld) authored(list string) error {
	ids := acceptance.SplitRequired(list)
	tests, err := psAuthored(ids)
	if err != nil {
		return err
	}
	var missing []string
	for _, id := range ids {
		if tests[id] == "" {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("no //dsh:scenario test under src authors %s, so the runner has nothing to run for those rows", strings.Join(missing, ", "))
	}
	return nil
}

// preflight runs the DH-S-39 preflight of ids on every lane of lanes, on the
// lane host, and fails naming each lane's first missing dependency per row.
func (w *tjWorld) preflight(lanes, ids string) error {
	r, err := psRoute()
	if err != nil {
		return err
	}
	w.route, w.lanes, w.ids = r, acceptance.SplitRequired(lanes), acceptance.SplitRequired(ids)
	var errs []error
	for _, lane := range w.lanes {
		if _, err := acceptance.SelectS39(lane, w.ids); err != nil {
			errs = append(errs, fmt.Errorf("%s lane: %w", lane, err))
			continue
		}
		b, err := tjBuild(psGoos(lane))
		if err != nil {
			return err
		}
		out, code, err := tjExec(lane, b.preflight, []string{lane, string(r), strings.Join(w.ids, ",")}, tjPreflightLimit)
		switch {
		case err != nil:
			errs = append(errs, err)
		case code != 0:
			errs = append(errs, fmt.Errorf("the %s-lane DH-S-39 preflight of %s on route %s did not pass (exit %d); each row's first missing dependency:\n%s",
				lane, strings.Join(w.ids, ","), r, code, strings.TrimSpace(out)))
		}
	}
	return errors.Join(errs...)
}

// --- Whens ---

// runLanes runs harness-gate acceptance --stage DH-S-39 for the preflighted rows
// on every preflighted lane; each lane run has its own run id and record.
func (w *tjWorld) runLanes() error {
	if len(w.lanes) == 0 {
		return errors.New("no lane passed a preflight before the run")
	}
	dir, err := psEvidenceDir()
	if err != nil {
		return err
	}
	w.runs = map[string]*tjRun{}
	var errs []error
	for _, lane := range w.lanes {
		b, err := tjBuild(psGoos(lane))
		if err != nil {
			return err
		}
		run := &tjRun{runID: fmt.Sprintf("s73-e2e-%s-%s", lane, time.Now().UTC().Format("20060102T150405Z"))}
		run.evidence = filepath.Join(dir, acceptance.S39Stage+"-"+run.runID+".txt")
		ev := run.evidence
		if psViaWSL(lane) {
			ev = psWSLPath(ev)
		}
		args := []string{"acceptance", "--root", ".", "--story", "harness:DSH-M4", "--stage", acceptance.S39Stage,
			"--lane", lane, "--route", string(w.route), "--scenario", strings.Join(w.ids, ","), "--run", run.runID, "--evidence", ev}
		psLogf("DH-S-39 evidence record for run %s: %s", run.runID, run.evidence)
		if run.out, run.code, err = tjExec(lane, b.gate, args, tjRunLimit); err != nil {
			errs = append(errs, err)
			continue
		}
		if run.code == 2 {
			errs = append(errs, fmt.Errorf("harness-gate acceptance could not start on the %s lane (exit 2):\n%s", lane, strings.TrimSpace(run.out)))
			continue
		}
		rec, err := os.ReadFile(run.evidence)
		if err != nil {
			errs = append(errs, fmt.Errorf("harness-gate acceptance on the %s lane wrote no evidence record (exit %d): %w\n%s", lane, run.code, err, run.out))
			continue
		}
		run.record = strings.ReplaceAll(string(rec), "\r\n", "\n")
		w.runs[lane] = run
	}
	return errors.Join(errs...)
}

// --- Thens on the lane records ---

func tjLines(record string) []string { return strings.Split(record, "\n") }

// recordsPass checks one lane's record: its command line names its run id and
// DH-S-39, the commit is this checkout's HEAD, the sha256 matches, exit 0, the
// secret scan passed, and per row a ready preflight line with its credential kind
// and account class and its authored test's "--- PASS" line.
func (w *tjWorld) recordsPass(lane string, ids []string, head string, tests map[string]string) error {
	run, ok := w.runs[lane]
	if !ok {
		return fmt.Errorf("no %s-lane record was written", lane)
	}
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	lines := tjLines(run.record)
	if !slices.ContainsFunc(lines, func(l string) bool {
		return strings.HasPrefix(l, "command: harness-gate acceptance ") && strings.Contains(l+" ", " --run "+run.runID+" ") &&
			strings.Contains(l+" ", " --stage "+acceptance.S39Stage+" ")
	}) {
		fail("record's command line does not name --stage %s and run id %s", acceptance.S39Stage, run.runID)
	}
	if !strings.Contains(run.record, "\ncommit: "+head+"\n") {
		fail("record does not name the build identity commit: %s", head)
	}
	if body, sum, ok := strings.Cut(run.record, "sha256: "); !ok {
		fail("record has no sha256 line")
	} else if h := sha256.Sum256([]byte(body)); strings.TrimSpace(sum) != hex.EncodeToString(h[:]) {
		fail("record sha256 does not match its content")
	}
	if run.code != 0 || !strings.Contains(run.record, "\nexit: 0\n") {
		fail("harness-gate acceptance exit %d, want 0", run.code)
	}
	if !strings.Contains(run.record, "\nsecrets: passed: ") {
		fail("record lacks a passed secret scan")
	}
	rows, err := acceptance.SelectS39(lane, ids)
	if err != nil {
		return err
	}
	for _, row := range rows {
		cred := row.CredentialOn(w.route)
		prefix := fmt.Sprintf("preflight: %s (step %s, lane %s, credential %s): preflight ", row.ID, row.Step, lane, cred)
		suffix := ": ready; account class: " + acceptance.AccountClass(cred, os.LookupEnv)
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, prefix) && strings.HasSuffix(l, suffix) }) {
			fail("%s: no ready preflight line %q...%q", row.ID, prefix, suffix)
		}
		test := tests[row.ID]
		if test == "" {
			fail("%s: no //dsh:scenario test is authored in src", row.ID)
			continue
		}
		if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "--- PASS: "+test+" ") }) {
			fail("%s: its scenario test %s did not record --- PASS", row.ID, test)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("run %s (%s lane, route %s) does not record pass for %v:\n%w\n--- record %s ---\n%s",
			run.runID, lane, w.route, ids, errors.Join(errs...), run.evidence, psSummary(run.record))
	}
	return nil
}

func (w *tjWorld) eachRecordsPassPerBackend(list, result string) error {
	if result != "pass" {
		return fmt.Errorf("unsupported result %q", result)
	}
	ids := psIDPattern.FindAllString(list, -1)
	if !slices.Equal(ids, w.ids) {
		return fmt.Errorf("the run selected %v, the check names %v", w.ids, ids)
	}
	repo, err := psRepoRoot()
	if err != nil {
		return err
	}
	head, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		return fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	tests, err := psAuthored(ids)
	if err != nil {
		return err
	}
	var errs []error
	for _, lane := range w.lanes {
		if err := w.recordsPass(lane, ids, strings.TrimSpace(string(head)), tests); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (w *tjWorld) distinctRunIDs() error {
	seen := map[string]string{}
	for _, lane := range w.lanes {
		run, ok := w.runs[lane]
		if !ok {
			return fmt.Errorf("no %s-lane record", lane)
		}
		if other, dup := seen[run.runID]; dup {
			return fmt.Errorf("the %s and %s lanes share run id %s", other, lane, run.runID)
		}
		seen[run.runID] = lane
	}
	if len(seen) < 2 {
		return fmt.Errorf("%d backend records, want one per backend (Linux and Windows)", len(seen))
	}
	return nil
}

// serviceReady checks that every lane's record holds the ready preflight line of
// id naming service among the services it checked.
func (w *tjWorld) serviceReady(service, id string) error {
	var errs []error
	for _, lane := range w.lanes {
		run, ok := w.runs[lane]
		if !ok {
			errs = append(errs, fmt.Errorf("no %s-lane record", lane))
			continue
		}
		prefix := "preflight: " + id + " ("
		if !slices.ContainsFunc(tjLines(run.record), func(l string) bool {
			if !strings.HasPrefix(l, prefix) || !strings.Contains(l, ": ready; account class: ") {
				return false
			}
			_, svcs, _ := strings.Cut(l, "): preflight ")
			svcs, _, _ = strings.Cut(svcs, ": ready")
			return slices.Contains(strings.Split(svcs, ", "), service)
		}) {
			errs = append(errs, fmt.Errorf("%s lane, run %s: no ready preflight of %s that checked %q\n%s", lane, run.runID, id, service, psSummary(run.record)))
		}
	}
	return errors.Join(errs...)
}

// candidateRun checks that test passed inside an acceptance-candidate run of
// DH-S-39 named after the lane's run id, and that the run was closed.
func (w *tjWorld) candidateRun(test string) error {
	var errs []error
	for _, lane := range w.lanes {
		run, ok := w.runs[lane]
		if !ok {
			errs = append(errs, fmt.Errorf("no %s-lane record", lane))
			continue
		}
		open := "scenarios: acceptance-candidate run " + run.runID + " of " + acceptance.S39Stage + " on scratch home "
		closed := "scenarios: acceptance-candidate run " + run.runID + " closed"
		lines := tjLines(run.record)
		iOpen := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, open) })
		iPass := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "--- PASS: "+test+" ") })
		iClose := slices.Index(lines, closed)
		if iOpen < 0 || iPass < iOpen || iClose < iPass {
			errs = append(errs, fmt.Errorf("%s lane, run %s: want %q, then --- PASS: %s, then %q (lines %d, %d, %d)", lane, run.runID, open, test, closed, iOpen, iPass, iClose))
		}
	}
	return errors.Join(errs...)
}

// subtestPassed checks every lane's record for the subtest's "--- PASS" line:
// for TestAllTrafficGoesThroughInterceptingProxy/through_the_proxy that is the
// proxy log naming every host of the run and the capture finding no direct
// connection.
func (w *tjWorld) subtestPassed(subtest string) error {
	var errs []error
	for _, lane := range w.lanes {
		run, ok := w.runs[lane]
		if !ok {
			errs = append(errs, fmt.Errorf("no %s-lane record", lane))
			continue
		}
		if !slices.ContainsFunc(tjLines(run.record), func(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "--- PASS: "+subtest+" ") }) {
			errs = append(errs, fmt.Errorf("%s lane, run %s: %s did not record --- PASS\n%s", lane, run.runID, subtest, psSummary(run.record)))
		}
		if strings.Contains(run.record, "direct connections bypassed the proxy") {
			errs = append(errs, fmt.Errorf("%s lane, run %s: the record reports connections that bypassed the proxy", lane, run.runID))
		}
	}
	return errors.Join(errs...)
}

// --- The enabling table (golden) ---

func tjReadRepo(rel string) (string, error) {
	repo, err := psRepoRoot()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(rel)))
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

func tjProfileLines(doc string) string {
	var out []string
	for _, l := range strings.Split(doc, "\n") {
		if strings.HasPrefix(l, "| "+closure.ProfilesFeature+" |") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n") + "\n"
}

// tjBundle5Rows are the DH-E-BUNDLE-5 rows of a real pass: the owner's run-time
// key, a commit SHA and the run record of each lane, as the golden was cut with.
var tjBundle5Rows = map[string]string{
	"Linux (WSL)": "| DH-E-BUNDLE-5 | Linux (WSL) | acceptance | required | E6; owner-runtime-key | 0123abc | pass | runs/DH-S-39-r39-wsl.txt |",
	"Windows":     "| DH-E-BUNDLE-5 | Windows | acceptance | required | E6; owner-runtime-key | 0123abc | pass | runs/DH-S-39-r39-win.txt |",
}

func (w *tjWorld) recordWithPass(id, result, linux, windows string) error {
	if id != closure.ProfilesScenario || result != "pass" {
		return fmt.Errorf("the enabling rows are decided by %s pass, not %s %s", closure.ProfilesScenario, id, result)
	}
	src, err := tjReadRepo(closure.RecordPath("harness:DSH-M4", acceptance.S39Stage))
	if err != nil {
		return err
	}
	for _, variant := range []string{linux, windows} {
		row, ok := tjBundle5Rows[variant]
		if !ok {
			return fmt.Errorf("no pass row for variant %q", variant)
		}
		prefix := "| " + id + " | " + variant + " |"
		lines, n := strings.Split(src, "\n"), 0
		for i, l := range lines {
			if strings.HasPrefix(l, prefix) {
				lines[i], n = row, n+1
			}
		}
		if n != 1 {
			return fmt.Errorf("the committed DH-S-39 record has %d %q rows, want 1", n, prefix)
		}
		src = strings.Join(lines, "\n")
	}
	rec, err := closure.ParseRecord("DH-S-39.md", strings.NewReader(src))
	if err != nil {
		return err
	}
	if w.states, err = closure.S39ProfileStates(rec); err != nil {
		return err
	}
	w.table, err = tjReadRepo(closure.EnablingTablePath)
	return err
}

func (w *tjWorld) regenerate() (err error) {
	w.regenerated, err = closure.RegenerateProfiles(w.table, w.states)
	return err
}

func (w *tjWorld) profilesState(a, b, state, p1, p2 string) error {
	if a != "acp" || b != "sdk-minimal" || !strings.Contains(closure.ProfilesFeature, "`"+a+"`") || !strings.Contains(closure.ProfilesFeature, "`"+b+"`") {
		return fmt.Errorf("%q is not the row of %s and %s", closure.ProfilesFeature, a, b)
	}
	want := state == "enabled"
	var errs []error
	for _, p := range []string{p1, p2} {
		if p == "" {
			continue
		}
		i := slices.IndexFunc(w.states, func(s closure.EnablingState) bool { return s.Platform == p })
		if i < 0 {
			errs = append(errs, fmt.Errorf("no state for %s", p))
			continue
		}
		if s := w.states[i]; s.Enabled() != want || !strings.HasPrefix(s.State, state) {
			errs = append(errs, fmt.Errorf("%s: %q, want %s", p, s.State, state))
		}
		line := "| " + closure.ProfilesFeature + " | DH-S-39 | DH-E-BUNDLE-5 (39.14) | " + p + " | " + w.states[i].State + " | "
		if !strings.Contains(w.regenerated, line) {
			errs = append(errs, fmt.Errorf("the regenerated table has no row %q", line))
		}
	}
	return errors.Join(errs...)
}

func (w *tjWorld) profilesStateOne(a, b, state, p string) error {
	return w.profilesState(a, b, state, p, "")
}

func (w *tjWorld) matchesGolden(rel string) error {
	mod, err := psModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(mod, "closure", "testdata", filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	want := strings.ReplaceAll(string(b), "\r\n", "\n")
	if got := tjProfileLines(w.regenerated); got != want {
		return fmt.Errorf("regenerated profile rows differ from closure/testdata/%s\n got:\n%s\nwant:\n%s", rel, got, want)
	}
	return nil
}

func (w *tjWorld) nothingElseChanged() error {
	if strings.ReplaceAll(w.regenerated, tjProfileLines(w.regenerated), "") != strings.ReplaceAll(w.table, tjProfileLines(w.table), "") {
		return fmt.Errorf("regenerating the profile rows changed another line of %s", closure.EnablingTablePath)
	}
	return nil
}

// committedRecordAgrees regenerates the table from the committed record, unmodified:
// the result is the committed table byte for byte, and a platform is enabled only
// where that record holds a DH-E-BUNDLE-5 pass row for it.
func (w *tjWorld) committedRecordAgrees(id string) error {
	src, err := tjReadRepo(closure.RecordPath("harness:DSH-M4", acceptance.S39Stage))
	if err != nil {
		return err
	}
	rec, err := closure.ParseRecord("DH-S-39.md", strings.NewReader(src))
	if err != nil {
		return err
	}
	states, err := closure.S39ProfileStates(rec)
	if err != nil {
		return err
	}
	got, err := closure.RegenerateProfiles(w.table, states)
	if err != nil {
		return err
	}
	if got != w.table {
		return fmt.Errorf("%s profile rows are not the ones the committed DH-S-39 record regenerates\n got:\n%s\nwant:\n%s", closure.EnablingTablePath, tjProfileLines(got), tjProfileLines(w.table))
	}
	for _, s := range states {
		variant := map[string]string{"Linux": "Linux (WSL)", "Windows": "Windows"}[s.Platform]
		passed := variant != "" && slices.ContainsFunc(rec.Scenarios.Rows, func(r closure.Row) bool {
			return r.Get("scenario") == id && r.Get("variant") == variant && r.Get("result") == "pass"
		})
		if s.Enabled() && !passed {
			return fmt.Errorf("%s is %q without a %s pass row in the committed record", s.Platform, s.State, id)
		}
	}
	return nil
}

func InitializeScenario_platform_acceptance_on_real_systems_tools_jobs_workflows_clients_and_proxy_scenarios(ctx *godog.ScenarioContext) {
	w := &tjWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*w = tjWorld{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		for lane, run := range w.runs {
			psLogf("DH-S-39 evidence record of the %s lane, run %s, retained at %s (scenario error: %v)", lane, run.runID, run.evidence, err)
		}
		return c, nil
	})

	ctx.Step(`^each of "([^"]*)" has an authored //dsh:scenario test$`, w.authored)
	ctx.Step(`^the "([^"]*)" lanes pass the DH-S-39 preflight for "([^"]*)" on the signed-in model route$`, w.preflight)

	ctx.Step(`^DH-S-39 steps? 39\.\d+(?: to 39\.\d+)? runs? on each of those lanes$`, w.runLanes)

	ctx.Step(`^((?:"DH-E-[A-Z0-9-]+"(?:, | and )?)+) each record "([^"]*)" per backend with run id, build identity and credential kind$`, w.eachRecordsPassPerBackend)
	ctx.Step(`^each backend's record names a distinct run id$`, w.distinctRunIDs)
	ctx.Step(`^on every backend the "([^"]*)" preflight of "([^"]*)" was ready$`, w.serviceReady)
	ctx.Step(`^on every backend the record ran "([^"]*)" inside an acceptance-candidate run that closed$`, w.candidateRun)
	ctx.Step(`^on every backend the record shows "([^"]*)" passed: the proxy logged every outbound connection and none bypassed it$`, w.subtestPassed)

	ctx.Step(`^the committed DH-S-39 record with "([^"]*)" recorded "([^"]*)" on "([^"]*)" and "([^"]*)"$`, w.recordWithPass)
	ctx.Step(`^the enabling table is regenerated$`, w.regenerate)
	ctx.Step(`^"([^"]*)" and "([^"]*)" are "(enabled|disabled)" on "([^"]*)" and "([^"]*)"$`, w.profilesState)
	ctx.Step(`^"([^"]*)" and "([^"]*)" are "(enabled|disabled)" on "([^"]*)"$`, w.profilesStateOne)
	ctx.Step(`^the regenerated profile rows match the committed golden "([^"]*)"$`, w.matchesGolden)
	ctx.Step(`^no other line of the committed enabling table changed$`, w.nothingElseChanged)
	ctx.Step(`^regenerated from the committed DH-S-39 record itself, the profile rows equal the committed enabling table and enable no platform without a "([^"]*)" pass$`, w.committedRecordAgrees)
}

func TestE2E_platform_acceptance_on_real_systems_tools_jobs_workflows_clients_and_proxy_scenarios(t *testing.T) {
	psDeadline, psHasDeadline = t.Deadline()
	psT = t
	t.Cleanup(func() {
		psT = nil
		if tjBuildDir != "" {
			os.RemoveAll(tjBuildDir)
		}
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_platform_acceptance_on_real_systems_tools_jobs_workflows_clients_and_proxy_scenarios,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"platform_acceptance_on_real_systems_tools_jobs_workflows_clients_and_proxy_scenarios.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}

//go:build e2e

package e2e

// Stage 7.3 "Tools, Jobs, Workflows, Clients and Proxy Scenarios" (harness:DSH-M4,
// impl.md DH-S-39 steps 39.7 to 39.15). Two tiers run the same Gherkin:
//
//   - in-process (the default, the gate's): every dependency is provisioned for
//     the run. The tools/jobs and two-browser rows run their product twins (the
//     src/harness tests of the code each row's //dsh:scenario test drives) on
//     every backend reachable from this host: natively, and on Linux as
//     cross-compiled test binaries inside the WSL distribution. Each backend
//     writes a checksummed record naming its run id and commit. The proxy row
//     starts an intercepting proxy with a per-run CA, checks it with the DH-S-39
//     runner's own tls-proxy preflight, and runs the release candidate's dsh
//     (built from src/harness) headless through it: the model route and an MCP
//     server over HTTP.
//   - lanes (DSH_E2E_S73_TIER=lanes, the operator's provided machines): the
//     unmodified harness-gate acceptance runner with --stage DH-S-39 on the WSL
//     distribution and on this Windows host. It reads the evidence record that
//     the runner writes. The lane plumbing (psLaneExec, psAuthored, ...) is the
//     Stage 5.2 suite's, in this package. The whole feature then needs
//     -timeout 720m.
//
// The enabling-table scenario is golden over the committed DH-S-39 record,
// enabling table and profiles_pass.golden.

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/acceptance"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
	"github.com/smartpcr/agent-plugin/tools/harness-gate/inputs"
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

	proxy              *tjProxy
	tmp, driver        string
	through, noCA, pac tjEgress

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

// --- The in-process tier ---

// tjLanesTier reports whether the operator asked for the provided machines.
func tjLanesTier() bool { return strings.TrimSpace(os.Getenv("DSH_E2E_S73_TIER")) == "lanes" }

const (
	tjHarnessModule = "github.com/smartpcr/agent-plugin/src/harness"
	// tjTwinLimit bounds one twin unit's build and run on one backend.
	tjTwinLimit = 6 * time.Minute
)

// tjUnit is one product test run: a src/harness package, an optional -run
// filter and build tags, and an optional line its verbose output must hold.
// browser units drive Chrome: on the WSL backend, the pinned Chrome for Testing
// tjWSLChrome provisions. inputs units are authored //dsh:scenario tests: the
// release dsh and the scenario driver are built for the backend and put first
// on PATH (DSH_BIN names dsh), and the committed inputs file (repo-relative)
// supplies their DSH_SCENARIO_* command templates. env, when set, is one more
// NAME=value of the test process's environment, on the local and WSL backends
// (a string, so a unit stays comparable; several are separated by newlines).
type tjUnit struct {
	pkg, run, tags, want, inputs, env string
	browser                           bool
}

// tjUnitEnv is u.env as environment entries.
func tjUnitEnv(u tjUnit) []string {
	if u.env == "" {
		return nil
	}
	return strings.Split(u.env, "\n")
}

// tjTwins maps each row to the src/harness tests of the code its //dsh:scenario
// test drives (the decisions that test cites). DH-E-CLI-3 is `dsh tool`
// (internal/cli/toolcmd) and the status table scripts read, and its authored
// test on the release dsh. DH-E-UICONV-4 is two
// tabs of the owner posting one approval at once over a loopback host: one is
// settled, the other answers 409 and is drawn the settled card; and on every
// backend two real Chrome instances on the testhook dsh web
// (TestS73TwoBrowsersOneApproval in internal/testkit/web) pressing "Allow once"
// on the same approval at the same instant.
var tjTwins = map[string][]tjUnit{
	"DH-E-TOOLS-2": {{pkg: "./internal/tools/"}, {pkg: "./internal/world/shellexec/tools/"},
		{pkg: "./internal/testkit/scenarios/", run: "^" + tjTools2 + "$", tags: "scenario", inputs: tjS39Inputs,
			want: "--- PASS: " + tjTools2 + " "}},
	"DH-E-TOOLS-3": {{pkg: "./internal/tools/core/"},
		{pkg: "./internal/testkit/scenarios/", run: "^" + tjTools3 + "$", tags: "scenario", inputs: tjS39Inputs,
			want: "--- PASS: " + tjTools3 + " "}},
	"DH-E-TOOLS-4": {{pkg: "./internal/tools/"}, {pkg: "./internal/world/shellexec/tools/"},
		{pkg: "./internal/testkit/scenarios/", run: "^" + tjTools4 + "$", tags: "scenario", inputs: tjS39Inputs,
			want: "--- PASS: " + tjTools4 + " "}},
	"DH-E-CLI-3": {{pkg: "./internal/cli/toolcmd/"}, {pkg: "./internal/cli/output/", run: "^TestStatus"},
		{pkg: "./internal/testkit/scenarios/", run: "^" + tjCli3 + "$", tags: "scenario", inputs: tjS39Inputs,
			want: "--- PASS: " + tjCli3 + " "}},
	"DH-E-STORAGE-3": {{pkg: "./internal/storage/spill/local/"}, {pkg: "./internal/session/store/sqlite/", run: "Spill"},
		{pkg: "./internal/testkit/scenarios/", run: "^" + tjStorage3 + "$", tags: "scenario", inputs: tjS39Inputs,
			want: "--- PASS: " + tjStorage3 + " "}},
	"DH-E-JOBS-1": {{pkg: "./internal/delegate/jobs/local/"},
		{pkg: "./internal/testkit/scenarios/", run: "^" + tjJobs1 + "$", tags: "scenario", inputs: tjS39Inputs,
			want: "--- PASS: " + tjJobs1 + " "}},
	"DH-E-PTC-2": {{pkg: "./internal/delegate/workflow/engine/"}, {pkg: "./internal/delegate/workflow/tools/"},
		{pkg: "./internal/testkit/scenarios/", run: "^" + tjPtc2 + "$", tags: "scenario", inputs: tjS39Inputs,
			want: "--- PASS: " + tjPtc2 + " "}},
	"DH-E-PTC-3": {{pkg: "./internal/delegate/workflow/engine/"}, {pkg: "./internal/delegate/workflow/tools/"},
		{pkg: "./internal/testkit/scenarios/", run: "^" + tjPtc3 + "$", tags: "scenario", inputs: tjS39Inputs,
			want: "--- PASS: " + tjPtc3 + " "}},
	"DH-E-PTC-4": {{pkg: "./internal/delegate/workflow/engine/"}, {pkg: "./internal/delegate/workflow/tools/"},
		{pkg: "./internal/testkit/scenarios/", run: "^" + tjPtc4 + "$", tags: "scenario", inputs: tjS39Inputs,
			want: "--- PASS: " + tjPtc4 + " "}},
	"DH-E-UICONV-4": {{pkg: "./internal/ui/interaction/", run: "^(" + tjTabs + "|" + tjSettledCard + ")$",
		want: "--- PASS: " + tjTabs + " \n--- PASS: " + tjSettledCard + " "},
		{pkg: "./internal/testkit/web/", run: "^" + tjTwoChrome + "$", tags: "scenario", browser: true,
			want: "--- PASS: " + tjTwoChrome + " "}},
}

const (
	tjTabs        = "TestFirstAnswerWinsAcrossTabs"
	tjSettledCard = "TestDuplicateAnswerShowsTheSettledCard"
	tjTwoChrome   = "TestS73TwoBrowsersOneApproval"
	// tjTools3 is DH-E-TOOLS-3's authored scenario test, driven by the release
	// dsh through the scenario driver's tools3 script.
	tjTools3 = "TestDeadlineStopsCommandThatIgnoresTermination"
	// tjCli3 is DH-E-CLI-3's authored scenario test, driven by the release dsh
	// through the scenario driver's cli3 script and cli3-person.
	tjCli3 = "TestScriptsSeeDocumentedToolStatuses"
	// tjTools2 is DH-E-TOOLS-2's authored scenario test, driven by the release
	// dsh through the scenario driver's tools2 script.
	tjTools2 = "TestSandboxedScriptCannotSkipNestedApproval"
	// tjTools4 is DH-E-TOOLS-4's authored scenario test, driven by the release
	// dsh through the scenario driver's tools4 script.
	tjTools4 = "TestLoopingScriptIsBounded"
	// tjPtc2 is DH-E-PTC-2's authored scenario test, driven by the release dsh
	// through the scenario driver's ptc2-run.
	tjPtc2 = "TestWorkflowConfinedOnBackend"
	// tjStorage3 is DH-E-STORAGE-3's authored scenario test, driven by the
	// release dsh through the scenario driver's storage3 script (a scripted
	// Anthropic-dialect endpoint on the release llm.deepseek route).
	tjStorage3 = "TestFiveMegabyteOutputBoundedAndRecoverable"
	// tjJobs1 is DH-E-JOBS-1's authored scenario test, driven by the release
	// dsh through the scenario driver's jobs1 script (the same scripted
	// endpoint; host killed, then resumed).
	tjJobs1 = "TestBackgroundJobAcrossHostKill"
	// tjPtc3 is DH-E-PTC-3's authored scenario test, driven by the release dsh
	// through the scenario driver's ptc3-run.
	tjPtc3 = "TestWorkflowCancelAndBudget"
	// tjPtc4 is DH-E-PTC-4's authored scenario test, driven by the release dsh
	// through the scenario driver's ptc4 script (host killed, then resumed).
	tjPtc4      = "TestWorkflowHostKilledDuringRun"
	tjS39Inputs = "tools/harness-gate/inputs/guarded-dh-s-39.env"
)

// tjInputsEnv is u's committed inputs file as NAME=VALUE pairs.
func tjInputsEnv(u tjUnit) ([]string, error) {
	repo, err := psRepoRoot()
	if err != nil {
		return nil, err
	}
	f, err := inputs.Load(filepath.Join(repo, filepath.FromSlash(u.inputs)))
	if err != nil {
		return nil, err
	}
	var env []string
	for _, name := range f.Names() {
		v, _ := f.Lookup(name)
		env = append(env, name+"="+v)
	}
	return env, nil
}

// tjBackendInputsEnv is tjInputsEnv for backend: the inputs name the Linux
// sandbox backend, so on the Windows backends (local or over ssh)
// DSH_SCENARIO_PTC2_BACKEND is replaced by the one Windows confines with.
func tjBackendInputsEnv(backend string, u tjUnit) ([]string, error) {
	env, err := tjInputsEnv(u)
	if err != nil || (backend != "win" && backend != "win-ssh") {
		return env, err
	}
	const name = "DSH_SCENARIO_PTC2_BACKEND"
	env = slices.DeleteFunc(env, func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
	return append(env, name+"=restricted-token"), nil
}

// tjScenarioEnv builds the release dsh and the scenario driver for backend into
// dir/n and returns the environment of an inputs unit: the inputs file's
// DSH_SCENARIO_* values, DSH_BIN, and the directory to put first on PATH.
func tjScenarioEnv(ctx context.Context, backend, dir string, u tjUnit, n int) (env []string, bin string, err error) {
	harness, err := tjHarnessDir()
	if err != nil {
		return nil, "", err
	}
	if env, err = tjBackendInputsEnv(backend, u); err != nil {
		return nil, "", err
	}
	bin = filepath.Join(dir, fmt.Sprintf("scn%d", n))
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return nil, "", err
	}
	exe, goEnv := "", psGoEnv()
	if backend == "wsl" {
		goEnv = append(goEnv, "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	} else if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	for _, b := range [][]string{
		{"build", "-o", filepath.Join(bin, "dsh"+exe), "./cmd/dsh"},
		{"build", "-tags", "testhook,e2e", "-o", filepath.Join(bin, "dsh-scenario-driver"+exe), "./internal/testkit/scenariodriver/cmd/dsh-scenario-driver"},
	} {
		c := exec.CommandContext(ctx, "go", b...)
		c.Dir, c.Env = harness, goEnv
		if out, err := c.CombinedOutput(); err != nil {
			return nil, "", fmt.Errorf("go %s (%s): %v\n%s", strings.Join(b, " "), backend, err, out)
		}
	}
	dsh := filepath.Join(bin, "dsh"+exe)
	if backend == "wsl" {
		dsh = psWSLPath(dsh)
	}
	return append(env, "DSH_BIN="+dsh), bin, nil
}

func tjHarnessDir() (string, error) {
	repo, err := psRepoRoot()
	return filepath.Join(repo, "src", "harness"), err
}

// tjBudget bounds one twin unit by tjTwinLimit and by the go test -timeout less
// psCleanupMargin, whichever ends first; a unit that hits it fails and says so.
func tjBudget() (context.Context, context.CancelFunc, error) {
	end := time.Now().Add(tjTwinLimit)
	if psHasDeadline && psDeadline.Add(-psCleanupMargin).Before(end) {
		end = psDeadline.Add(-psCleanupMargin)
	}
	if time.Until(end) < 30*time.Second {
		return nil, nil, fmt.Errorf("the go test -timeout leaves %s after a %s cleanup margin: rerun with a larger -timeout", time.Until(end).Round(time.Second), psCleanupMargin)
	}
	ctx, cancel := context.WithDeadline(context.Background(), end)
	return ctx, cancel, nil
}

// tjBackends are the backends this host reaches: its own, and from Windows the
// WSL distribution's Linux; from Linux, the Windows host tjSSHTarget names (the
// Linux gate host runs only the controller, operator answer
// is-the-linux-only-gate-host-expected-to-provide). DH-S-39 needs Linux and
// Windows, so a missing one fails.
func tjBackends() ([]string, error) {
	switch runtime.GOOS {
	case "windows":
		if _, err := exec.LookPath("wsl.exe"); err != nil {
			return nil, fmt.Errorf("the Linux backend is the WSL distribution, but wsl.exe is not on PATH: %w", err)
		}
		out, err := exec.Command("wsl.exe", tjWSLArgs("--exec", "uname", "-s")...).Output()
		if err != nil || strings.TrimSpace(string(out)) != "Linux" {
			return nil, fmt.Errorf("the WSL distribution does not run (uname -s %q): %v", strings.TrimSpace(string(out)), err)
		}
		return []string{"win", "wsl"}, nil
	case "linux":
		target, repo := tjSSHTarget()
		if target == "" || repo == "" {
			return nil, errors.New("this Linux host is the Linux backend; DH-S-39 needs Windows too: set DSH_S73_WINDOWS_SSH (an ssh destination of the Windows host) and DSH_S73_WINDOWS_REPO (its checkout of this repository at this commit), or run from Windows with WSL")
		}
		out, err := exec.Command("ssh", tjSSHArgs(target, "cmd", "/c", "ver")...).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "Windows") {
			return nil, fmt.Errorf("the Windows backend %s does not answer over ssh (ver: %q): %v", target, strings.TrimSpace(string(out)), err)
		}
		return []string{"linux", "win-ssh"}, nil
	}
	return nil, fmt.Errorf("DH-S-39 runs on Linux and Windows, not from %s", runtime.GOOS)
}

// tjSSHTarget is the remote Windows backend of a Linux controller: the ssh
// destination and the path of its checkout of this repository.
func tjSSHTarget() (target, repo string) {
	return strings.TrimSpace(os.Getenv("DSH_S73_WINDOWS_SSH")), strings.TrimSpace(os.Getenv("DSH_S73_WINDOWS_REPO"))
}

func tjSSHArgs(target string, args ...string) []string {
	return append([]string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=20", "--", target}, args...)
}

// tjPSQuote is s as a PowerShell single-quoted literal.
func tjPSQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// tjRemoteScript is the PowerShell the remote Windows backend runs for u: in
// its checkout, which must be at head with no local modifications, the same go
// test the local Windows backend runs, with an inputs unit's dsh and scenario
// driver built there.
func tjRemoteScript(repo, head string, u tjUnit, env []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "$ErrorActionPreference = 'Stop'\nSet-Location -LiteralPath %s\n", tjPSQuote(repo))
	fmt.Fprintf(&b, "$h = (git rev-parse HEAD).Trim()\nif ($h -ne %s) { Write-Output \"the Windows backend's checkout is at $h, not %s\"; exit 3 }\n", tjPSQuote(head), head)
	b.WriteString("$s = (git status --porcelain --untracked-files=all | Out-String).Trim()\nif ($LASTEXITCODE) { Write-Output \"git status failed in the Windows backend's checkout\"; exit 3 }\nif ($s) { Write-Output \"the Windows backend's checkout has local modifications:\"; Write-Output $s; exit 3 }\n")
	b.WriteString("Set-Location src/harness\n$env:GOWORK = 'off'; $env:GOFLAGS = ''\n")
	if u.inputs != "" {
		// The build directory is removed in finally on every path, and no exit
		// runs inside try, so the lab host keeps no binaries from this unit.
		b.WriteString("$rc = 1\n$b = Join-Path ([IO.Path]::GetTempPath()) ('s73-' + [guid]::NewGuid())\ntry {\n")
		b.WriteString("go build -o \"$b/dsh.exe\" ./cmd/dsh; $rc = $LASTEXITCODE\n")
		b.WriteString("if (-not $rc) { go build -tags testhook,e2e -o \"$b/dsh-scenario-driver.exe\" ./internal/testkit/scenariodriver/cmd/dsh-scenario-driver; $rc = $LASTEXITCODE }\n")
		b.WriteString("if (-not $rc) {\n$env:PATH = \"$b;$env:PATH\"; $env:DSH_BIN = \"$b\\dsh.exe\"\n")
		for _, kv := range env {
			k, v, _ := strings.Cut(kv, "=")
			fmt.Fprintf(&b, "Set-Item -LiteralPath env:%s -Value %s\n", k, tjPSQuote(v))
		}
	}
	b.WriteString("go test")
	if u.tags != "" {
		b.WriteString(" -tags " + tjPSQuote(u.tags))
	}
	b.WriteString(" -v")
	if u.run != "" {
		b.WriteString(" -run " + tjPSQuote(u.run))
	}
	b.WriteString(" " + tjPSQuote(u.pkg) + " 2>&1\n")
	if u.inputs != "" {
		b.WriteString("$rc = $LASTEXITCODE\n}\n} finally { Remove-Item -LiteralPath $b -Recurse -Force -ErrorAction SilentlyContinue }\nexit $rc\n")
	} else {
		b.WriteString("exit $LASTEXITCODE\n")
	}
	return b.String()
}

// TestS73RemoteScriptConfinesPTC2WithRestrictedToken: the remote Windows
// backend's script for DH-E-PTC-2 sets the Windows sandbox backend, not the
// Linux one the committed inputs name.
func TestS73RemoteScriptConfinesPTC2WithRestrictedToken(t *testing.T) {
	u := tjUnit{pkg: "./internal/testkit/scenarios/", run: "^" + tjPtc2 + "$", tags: "scenario", inputs: tjS39Inputs}
	in, err := tjInputsEnv(u)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(in, "DSH_SCENARIO_PTC2_BACKEND=bwrap") {
		t.Fatalf("the inputs no longer name bwrap for PTC-2, so this test proves nothing: %q", in)
	}
	env, err := tjBackendInputsEnv("win-ssh", u)
	if err != nil {
		t.Fatal(err)
	}
	var sets []string
	for _, l := range strings.Split(tjRemoteScript(`C:\repo`, strings.Repeat("0", 40), u, env), "\n") {
		if strings.HasPrefix(l, "Set-Item -LiteralPath env:DSH_SCENARIO_PTC2_BACKEND ") {
			sets = append(sets, l)
		}
	}
	if want := "Set-Item -LiteralPath env:DSH_SCENARIO_PTC2_BACKEND -Value 'restricted-token'"; len(sets) != 1 || sets[0] != want {
		t.Fatalf("the remote script sets DSH_SCENARIO_PTC2_BACKEND by %q, want only %q", sets, want)
	}
	if lin, err := tjBackendInputsEnv("linux", u); err != nil || !slices.Equal(lin, in) {
		t.Fatalf("the Linux backend's inputs were changed: %q, %v", lin, err)
	}
}

// tjRemoteCommand runs script in PowerShell on the Windows host target.
func tjRemoteCommand(ctx context.Context, target, script string) *exec.Cmd {
	u := utf16.Encode([]rune(script))
	raw := make([]byte, 2*len(u))
	for i, c := range u {
		binary.LittleEndian.PutUint16(raw[2*i:], c)
	}
	return exec.CommandContext(ctx, "ssh", tjSSHArgs(target, "powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(raw))...)
}

func tjWSLArgs(args ...string) []string {
	if d := strings.TrimSpace(os.Getenv("DSH_WSL_DISTRO")); d != "" {
		return append([]string{"-d", d}, args...)
	}
	return args
}

// tjWSLGoBin is the bin directory of the WSL distribution's Go toolchain, which
// product tests that build dsh find on their PATH.
var tjWSLGoBin string

// tjWSLGoScript installs Go $1 into ~/.cache/dsh-s73/$1 of the distribution
// unless it is there, checking the archive against the sha256 $2, and prints
// its bin directory.
const tjWSLGoScript = `set -eu
d="$HOME/.cache/dsh-s73/$1"
if [ ! -x "$d/go/bin/go" ]; then
  t=$(mktemp -d)
  trap 'rm -rf "$t"' EXIT
  curl -fsSL --max-time 600 -o "$t/go.tgz" "https://go.dev/dl/$1.linux-amd64.tar.gz"
  echo "$2  $t/go.tgz" | sha256sum -c --quiet
  tar -C "$t" -xzf "$t/go.tgz"
  mkdir -p "$d" && rm -rf "$d/go" && mv "$t/go" "$d/go"
fi
"$d/go/bin/go" version >&2
echo "$d/go/bin"`

// tjWSLGo provisions this host's Go version (from go.dev, checksum-verified)
// inside the WSL distribution when it has none, once per distribution.
func tjWSLGo() (string, error) {
	ver := runtime.Version()
	ctx, cancel, err := tjBudget()
	if err != nil {
		return "", err
	}
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://go.dev/dl/?mode=json&include=all", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("the WSL backend needs Go %s; reading its checksum from go.dev: %w", ver, err)
	}
	defer resp.Body.Close()
	var rels []struct {
		Version string `json:"version"`
		Files   []struct{ Filename, Sha256 string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&rels); err != nil {
		return "", fmt.Errorf("go.dev release list: %w", err)
	}
	sum := ""
	for _, r := range rels {
		for _, f := range r.Files {
			if f.Filename == ver+".linux-amd64.tar.gz" {
				sum = f.Sha256
			}
		}
	}
	if sum == "" {
		return "", fmt.Errorf("go.dev lists no %s.linux-amd64.tar.gz", ver)
	}
	cmd := exec.CommandContext(ctx, "wsl.exe", tjWSLArgs("--exec", "bash", "-c", tjWSLGoScript, "s73-go", ver, sum)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("installing Go %s in the WSL distribution: %v\n%s", ver, err, stderr.String())
	}
	psLogf("WSL backend toolchain: %s", strings.TrimSpace(stderr.String()))
	return strings.TrimSpace(string(out)), nil
}

// tjChromeVersion is the pinned Chrome for Testing of the WSL backend's browser
// units, and tjChromeSHA256 the sha256 of its linux64 archive.
const (
	tjChromeVersion = "158.0.8127.107"
	tjChromeSHA256  = "6cd5523dce2a8fe69e1578f36602afcee2ddda3d89ca8030abe25d60929353f7"
)

// tjWSLChromeDir is the directory tjWSLChrome provisioned: chrome-linux64/ and
// lib/, the shared libraries Chrome needs that the distribution lacks.
var tjWSLChromeDir string

// tjWSLChromeScript installs Chrome for Testing $1 into
// ~/.cache/dsh-s73/chrome-$1 of the distribution unless it is there, checking
// the archive against the sha256 $2, with libnss3, libnspr4 and libasound2
// unpacked beside it from the distribution's own signed archive (a private,
// freshly updated package index, so neither root nor a current system index is
// needed), and prints the directory.
const tjWSLChromeScript = `set -eu
d="$HOME/.cache/dsh-s73/chrome-$1"
if [ ! -x "$d/chrome-linux64/chrome" ]; then
  t=$(mktemp -d)
  trap 'rm -rf "$t"' EXIT
  curl -fsSL --max-time 600 -o "$t/chrome.zip" "https://storage.googleapis.com/chrome-for-testing-public/$1/linux64/chrome-linux64.zip"
  echo "$2  $t/chrome.zip" | sha256sum -c --quiet
  mkdir -p "$t/lists/partial" "$t/cache/archives/partial"
  o="-o Dir::State::Lists=$t/lists -o Dir::Cache=$t/cache -o Debug::NoLocking=1"
  apt-get $o -q update >&2
  (cd "$t" && apt-get $o download libnss3 libnspr4 >&2 && { apt-get $o download libasound2t64 >&2 || apt-get $o download libasound2 >&2; })
  mkdir -p "$t/root"
  for f in "$t"/*.deb; do dpkg -x "$f" "$t/root"; done
  python3 -c 'import sys, zipfile; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])' "$t/chrome.zip" "$t"
  chmod +x "$t/chrome-linux64/chrome" "$t/chrome-linux64/chrome_crashpad_handler"
  mkdir -p "$d" && rm -rf "$d/chrome-linux64" "$d/lib"
  mv "$t/root/usr/lib/x86_64-linux-gnu" "$d/lib" && mv "$t/chrome-linux64" "$d/chrome-linux64"
fi
LD_LIBRARY_PATH="$d/lib" "$d/chrome-linux64/chrome" --version >&2
echo "$d"`

// tjWSLChrome provisions the pinned Chrome for Testing inside the WSL
// distribution, once per distribution.
func tjWSLChrome() (string, error) {
	ctx, cancel, err := tjBudget()
	if err != nil {
		return "", err
	}
	defer cancel()
	cmd := exec.CommandContext(ctx, "wsl.exe", tjWSLArgs("--exec", "bash", "-c", tjWSLChromeScript, "s73-chrome", tjChromeVersion, tjChromeSHA256)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("installing Chrome for Testing %s in the WSL distribution: %v\n%s", tjChromeVersion, err, stderr.String())
	}
	psLogf("WSL backend browser: %s", strings.TrimSpace(stderr.String()))
	return strings.TrimSpace(string(out)), nil
}

// tjUnitRun is one unit's result on one backend.
type tjUnitRun struct {
	out  string
	pass bool
	why  string
}

// tjRunUnit builds and runs u on backend: "go test -v" here for this host's
// backend; for wsl a GOOS=linux test binary run in the package directory inside
// the distribution.
func tjRunUnit(backend, dir string, u tjUnit, n int) tjUnitRun {
	harness, err := tjHarnessDir()
	if err != nil {
		return tjUnitRun{why: err.Error()}
	}
	ctx, cancel, err := tjBudget()
	if err != nil {
		return tjUnitRun{why: err.Error()}
	}
	defer cancel()
	build := []string{"test"}
	if u.tags != "" {
		build = append(build, "-tags", u.tags)
	}
	var scnEnv []string
	scnBin := ""
	if u.inputs != "" && backend == "win-ssh" {
		if scnEnv, err = tjBackendInputsEnv(backend, u); err != nil {
			return tjUnitRun{why: err.Error()}
		}
	} else if u.inputs != "" {
		if scnEnv, scnBin, err = tjScenarioEnv(ctx, backend, dir, u, n); err != nil {
			return tjUnitRun{why: err.Error()}
		}
	}
	var cmd *exec.Cmd
	if backend == "wsl" {
		bin := filepath.Join(dir, fmt.Sprintf("unit%d.test", n))
		c := exec.CommandContext(ctx, "go", append(build, "-c", "-o", bin, u.pkg)...)
		c.Dir, c.Env = harness, append(psGoEnv(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
		if out, err := c.CombinedOutput(); err != nil {
			return tjUnitRun{out: string(out), why: fmt.Sprintf("go test -c GOOS=linux %s: %v", u.pkg, err)}
		}
		args := []string{"-test.v"}
		if u.run != "" {
			args = append(args, "-test.run", u.run)
		}
		repo, _ := psRepoRoot()
		gitDir, err := psGitDir(repo)
		if err != nil {
			return tjUnitRun{why: err.Error()}
		}
		path := tjWSLGoBin + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
		if scnBin != "" {
			path = psWSLPath(scnBin) + ":" + path
		}
		// dsh builds inside these tests stamp VCS data: git in the distribution
		// reads this worktree as psLaneExec has it do.
		env := []string{"/usr/bin/env", "PATH=" + path, "GOTOOLCHAIN=local", "GOFLAGS=",
			"GIT_DIR=" + psWSLPath(gitDir), "GIT_WORK_TREE=" + psWSLPath(repo), "GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=core.filemode", "GIT_CONFIG_VALUE_0=false", "GIT_CONFIG_KEY_1=safe.directory", "GIT_CONFIG_VALUE_1=*"}
		env = append(env, scnEnv...)
		env = append(env, tjUnitEnv(u)...)
		if u.browser {
			env = append(env, "DSH_BROWSER="+tjWSLChromeDir+"/chrome-linux64/chrome", "LD_LIBRARY_PATH="+tjWSLChromeDir+"/lib")
		}
		cmd = exec.CommandContext(ctx, "wsl.exe", tjWSLArgs(append(append([]string{"--cd", psWSLPath(filepath.Join(harness, filepath.FromSlash(u.pkg))), "--exec"}, env...), append([]string{psWSLPath(bin)}, args...)...)...)...)
	} else if backend == "win-ssh" {
		head, err := tjHead()
		if err != nil {
			return tjUnitRun{why: err.Error()}
		}
		target, repo := tjSSHTarget()
		cmd = tjRemoteCommand(ctx, target, tjRemoteScript(repo, head, u, scnEnv))
	} else {
		args := append(build, "-v")
		if u.run != "" {
			args = append(args, "-run", u.run)
		}
		cmd = exec.CommandContext(ctx, "go", append(args, u.pkg)...)
		cmd.Dir, cmd.Env = harness, append(append(psGoEnv(), scnEnv...), tjUnitEnv(u)...)
		if scnBin != "" {
			cmd.Env = append(cmd.Env, "PATH="+scnBin+string(os.PathListSeparator)+os.Getenv("PATH"))
		}
	}
	cmd.WaitDelay = 30 * time.Second
	raw, err := cmd.CombinedOutput()
	r := tjUnitRun{out: strings.ReplaceAll(string(raw), "\r\n", "\n")}
	imp := tjHarnessModule + "/" + strings.Trim(strings.TrimPrefix(u.pkg, "./"), "/")
	switch {
	case ctx.Err() != nil:
		dl, _ := ctx.Deadline()
		r.why = fmt.Sprintf("did not finish by %s (the twin limit %s or the go test -timeout less %s)", dl.Format(time.TimeOnly), tjTwinLimit, psCleanupMargin)
	case err != nil:
		r.why = fmt.Sprintf("exited: %v", err)
	case strings.Contains(r.out, "no tests to run"):
		r.why = "ran no test"
	case backend != "wsl" && !slices.ContainsFunc(strings.Split(r.out, "\n"), func(l string) bool { return strings.HasPrefix(l, "ok  \t"+imp+"\t") }):
		r.why = "no ok line for " + imp
	case backend == "wsl" && !slices.Contains(strings.Split(r.out, "\n"), "PASS"):
		r.why = "no PASS line"
	case u.want != "" && slices.ContainsFunc(strings.Split(u.want, "\n"), func(l string) bool { return !strings.Contains(r.out, l) }):
		r.why = fmt.Sprintf("not every one of the lines %q", strings.Split(u.want, "\n"))
	default:
		r.pass = true
	}
	return r
}

// runTwins runs, on every backend, each distinct unit of the selected rows (four
// at a time) and writes one record per backend.
func (w *tjWorld) runTwins() error {
	dir, err := psEvidenceDir()
	if err != nil {
		return err
	}
	head, err := tjHead()
	if err != nil {
		return err
	}
	tree, status, err := tjTree()
	if err != nil {
		return err
	}
	w.runs = map[string]*tjRun{}
	var units []tjUnit
	for _, id := range w.ids {
		if len(tjTwins[id]) == 0 {
			return fmt.Errorf("%s has no product twin in this suite", id)
		}
		for _, u := range tjTwins[id] {
			if !slices.Contains(units, u) {
				units = append(units, u)
			}
		}
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	bins, err := os.MkdirTemp("", "s73-twin-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(bins)
	if slices.Contains(w.lanes, "wsl") && tjWSLGoBin == "" {
		if tjWSLGoBin, err = tjWSLGo(); err != nil {
			return err
		}
	}
	if slices.Contains(w.lanes, "wsl") && tjWSLChromeDir == "" && slices.ContainsFunc(units, func(u tjUnit) bool { return u.browser }) {
		if tjWSLChromeDir, err = tjWSLChrome(); err != nil {
			return err
		}
	}
	// Both backends run at once: four WSL units at a time, Windows units one at a
	// time (their hosts pick free loopback ports, which a concurrent one can take).
	results := make([][]tjUnitRun, len(w.lanes))
	var wg sync.WaitGroup
	for bi, backend := range w.lanes {
		results[bi] = make([]tjUnitRun, len(units))
		sem := make(chan struct{}, 4)
		if backend != "wsl" {
			sem = make(chan struct{}, 1)
		}
		for i, u := range units {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				results[bi][i] = tjRunUnit(backend, bins, u, bi*len(units)+i)
			})
		}
	}
	wg.Wait()
	for bi, backend := range w.lanes {
		res := results[bi]
		run := &tjRun{runID: "s73-inproc-" + backend + "-" + stamp}
		run.evidence = filepath.Join(dir, acceptance.S39Stage+"-"+run.runID+".txt")
		var b strings.Builder
		fmt.Fprintf(&b, "command: go test (DH-S-39 in-process twins) --run %s\nrun: %s\ncommit: %s\ntree: %s\nbackend: %s\n", run.runID, run.runID, head, tree, backend)
		for _, l := range status {
			fmt.Fprintf(&b, "status: %s\n", l)
		}
		for _, id := range w.ids {
			verdict := "pass"
			var parts []string
			for _, u := range tjTwins[id] {
				r := res[slices.Index(units, u)]
				parts = append(parts, u.pkg+" "+u.run)
				if !r.pass {
					verdict = "fail (" + u.pkg + ": " + r.why + ")"
				}
			}
			fmt.Fprintf(&b, "row: %s: %s: %s\n", id, strings.Join(parts, "; "), verdict)
		}
		for i, u := range units {
			fmt.Fprintf(&b, "--- unit %s %s %s ---\n%s\n", u.pkg, u.tags, u.run, strings.TrimSpace(res[i].out))
		}
		if !slices.ContainsFunc(res, func(r tjUnitRun) bool { return !r.pass }) {
			b.WriteString("exit: 0\n")
		} else {
			b.WriteString("exit: 1\n")
		}
		sum := sha256.Sum256([]byte(b.String()))
		run.record = b.String() + "sha256: " + hex.EncodeToString(sum[:]) + "\n"
		if err := os.WriteFile(run.evidence, []byte(run.record), 0o644); err != nil {
			return err
		}
		psLogf("DH-S-39 in-process record of the %s backend: %s", backend, run.evidence)
		w.runs[backend] = run
	}
	return nil
}

func tjHead() (string, error) {
	repo, err := psRepoRoot()
	if err != nil {
		return "", err
	}
	head, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse HEAD: %w", err)
	}
	return strings.TrimSpace(string(head)), nil
}

// tjTree is this checkout's working-tree state: "clean", or "dirty sha256:<hex>"
// over its porcelain status and its diff against HEAD, with the status lines.
// The local backends test the working tree, so a commit alone does not identify
// the code they ran.
func tjTree() (string, []string, error) {
	repo, err := psRepoRoot()
	if err != nil {
		return "", nil, err
	}
	return tjTreeAt(repo)
}

func tjTreeAt(repo string) (string, []string, error) {
	st, err := exec.Command("git", "-C", repo, "status", "--porcelain", "--untracked-files=all").Output()
	if err != nil {
		return "", nil, fmt.Errorf("git status --porcelain: %w", err)
	}
	text := strings.TrimRight(strings.ReplaceAll(string(st), "\r\n", "\n"), "\n")
	if text == "" {
		return "clean", nil, nil
	}
	diff, err := exec.Command("git", "-C", repo, "diff", "--binary", "HEAD").Output()
	if err != nil {
		return "", nil, fmt.Errorf("git diff HEAD: %w", err)
	}
	h := sha256.New()
	h.Write(st)
	h.Write(diff)
	return "dirty sha256:" + hex.EncodeToString(h.Sum(nil)), strings.Split(text, "\n"), nil
}

// TestS73TreeIdentifiesUncommittedEdits: a commit alone is not the build
// identity; two different uncommitted edits on one commit are dirty and
// distinguishable, and only an unmodified checkout is clean.
func TestS73TreeIdentifiesUncommittedEdits(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "core.autocrlf=false"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("package a\n")
	git("add", "a.go")
	git("commit", "-q", "-m", "a")
	if tree, status, err := tjTreeAt(repo); err != nil || tree != "clean" || status != nil {
		t.Fatalf("committed checkout: %q %q %v, want clean", tree, status, err)
	}
	write("package a // one\n")
	one, status, err := tjTreeAt(repo)
	if err != nil || !strings.HasPrefix(one, "dirty sha256:") || len(status) != 1 {
		t.Fatalf("edited checkout: %q %q %v, want dirty with one status line", one, status, err)
	}
	write("package a // two\n")
	if two, _, err := tjTreeAt(repo); err != nil || two == one || !strings.HasPrefix(two, "dirty sha256:") {
		t.Fatalf("a different edit on the same commit: %q (first %q) %v, want a different dirty hash", two, one, err)
	}
	write("package a\n")
	if err := os.WriteFile(filepath.Join(repo, "new.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if tree, _, err := tjTreeAt(repo); err != nil || tree == "clean" {
		t.Fatalf("an untracked file: %q %v, want dirty", tree, err)
	}
}

// twinRecordsPass checks every backend's record: run id, this commit, a clean
// working tree (then and now), checksum, exit 0 and a "row: <id>: ...: pass"
// line per row.
func (w *tjWorld) twinRecordsPass(ids []string) error {
	head, err := tjHead()
	if err != nil {
		return err
	}
	var errs []error
	if tree, status, err := tjTree(); err != nil {
		return err
	} else if tree != "clean" {
		errs = append(errs, fmt.Errorf("the checkout is not clean (%s), so commit %s does not identify the code tested:\n  %s", tree, head, strings.Join(status, "\n  ")))
	}
	for _, backend := range w.lanes {
		run, ok := w.runs[backend]
		if !ok {
			errs = append(errs, fmt.Errorf("no %s-backend record was written", backend))
			continue
		}
		lines := tjLines(run.record)
		var bad []string
		if !slices.Contains(lines, "run: "+run.runID) || !slices.Contains(lines, "commit: "+head) {
			bad = append(bad, "the run id or commit "+head+" is not recorded")
		}
		if !slices.Contains(lines, "tree: clean") {
			i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "tree: ") })
			bad = append(bad, "the tested working tree was not clean: "+lines[max(i, 0)])
		}
		if body, sum, _ := strings.Cut(run.record, "sha256: "); sha256.Sum256([]byte(body)) != tjHex32(strings.TrimSpace(sum)) {
			bad = append(bad, "the sha256 does not match")
		}
		if !slices.Contains(lines, "exit: 0") {
			bad = append(bad, "exit is not 0")
		}
		for _, id := range ids {
			if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "row: "+id+": ") && strings.HasSuffix(l, ": pass") }) {
				i := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "row: "+id+": ") })
				bad = append(bad, fmt.Sprintf("%s does not record pass: %s", id, lines[max(i, 0)]))
			}
		}
		if len(bad) > 0 {
			errs = append(errs, fmt.Errorf("%s backend, run %s (%s):\n  %s\n%s", backend, run.runID, run.evidence, strings.Join(bad, "\n  "), psSummary(run.record)))
		}
	}
	return errors.Join(errs...)
}

func tjHex32(s string) (out [32]byte) {
	b, _ := hex.DecodeString(s)
	copy(out[:], b)
	return out
}

// machines is the "Linux and Windows machines" Given: the lanes' DH-S-39
// preflight in the lanes tier, else the backends this host reaches.
func (w *tjWorld) machines(ids string) error {
	if tjLanesTier() {
		return w.preflight("wsl,win", ids)
	}
	w.ids = acceptance.SplitRequired(ids)
	for _, id := range w.ids {
		if len(tjTwins[id]) == 0 {
			return fmt.Errorf("%s has no product twin in this suite", id)
		}
	}
	var err error
	w.lanes, err = tjBackends()
	return err
}

func (w *tjWorld) runOnEachBackend() error {
	if tjLanesTier() {
		return w.runLanes()
	}
	return w.runTwins()
}

func (w *tjWorld) recordPassPerBackend(list, result string) error {
	if tjLanesTier() {
		return w.eachRecordsPassPerBackend(list, result)
	}
	ids := psIDPattern.FindAllString(list, -1)
	if result != "pass" || !slices.Equal(ids, w.ids) {
		return fmt.Errorf("the run selected %v, the check names %v %s", w.ids, ids, result)
	}
	return w.twinRecordsPass(ids)
}

// oneAnswerAccepted: in the lanes tier the chromium preflight was ready and
// TestTwoBrowsersOneApproval passed inside a closed candidate run; in-process each
// backend's record holds the passes of the two-tab answer (one 204, one 409, both
// tabs drawn the settled row), of the late answer drawn the settled card, and of
// two real Chrome instances answering one approval at once (one 204, one 409,
// every page drawing it settled).
func (w *tjWorld) oneAnswerAccepted() error {
	if tjLanesTier() {
		return errors.Join(w.serviceReady("chromium", "DH-E-UICONV-4"), w.candidateRun("TestTwoBrowsersOneApproval"))
	}
	var errs []error
	for _, backend := range w.lanes {
		for _, want := range []string{tjTabs, tjSettledCard, tjTwoChrome} {
			if run := w.runs[backend]; run == nil || !strings.Contains(run.record, "--- PASS: "+want+" ") {
				errs = append(errs, fmt.Errorf("%s backend: %s did not pass", backend, want))
			}
		}
	}
	return errors.Join(errs...)
}

// tjProxy is a TLS-intercepting forward proxy with a per-run CA. It logs each
// CONNECT and each request it decrypts, with its User-Agent, and forwards
// requests to one loopback origin. The origin counts the requests that came
// through the proxy and those that did not (bypass).
type tjProxy struct {
	srv          *httptest.Server
	origin       *httptest.Server
	ca           *x509.Certificate
	caKey        *ecdsa.PrivateKey
	caFile, via  string
	mu           sync.Mutex
	log          []string
	modelBodies  []string
	listed       chan struct{} // closed once the MCP server answered tools/list
	listedOnce   sync.Once
	leaves       map[string]*tls.Certificate
	hits, bypass atomic.Int32
}

func tjStartProxy(dir string) (*tjProxy, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "s73 per-run intercepting CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(2 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	p := &tjProxy{caKey: key, caFile: filepath.Join(dir, "ca.pem"), via: hex.EncodeToString(der[len(der)-8:]), leaves: map[string]*tls.Certificate{}, listed: make(chan struct{})}
	if p.ca, err = x509.ParseCertificate(der); err != nil {
		return nil, err
	}
	if err := os.WriteFile(p.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		return nil, err
	}
	p.origin = httptest.NewTLSServer(http.HandlerFunc(p.serveOrigin))
	p.srv = httptest.NewServer(p)
	return p, nil
}

// serveOrigin answers what the proxy forwards: the scripted model on
// tjModelHost, the MCP server on tjMCPHost and anything else (the preflight's
// probe) with a plain body. It counts the requests that came through the proxy
// (hits) and those that did not (bypass), and keeps each model request body.
func (p *tjProxy) serveOrigin(rw http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-S73-Via") != p.via {
		p.bypass.Add(1)
		http.Error(rw, "not through the proxy", http.StatusForbidden)
		return
	}
	p.hits.Add(1)
	body, _ := io.ReadAll(r.Body)
	switch h, _, _ := strings.Cut(r.Host, ":"); h {
	case tjModelHost:
		p.mu.Lock()
		p.modelBodies = append(p.modelBodies, string(body))
		turn := len(p.modelBodies)
		p.mu.Unlock()
		offered := strings.Contains(string(body), `"name":"`+tjMCPTool+`"`)
		if !offered && turn <= tjMaxModelTurns {
			// dsh bridges an MCP server's tools in the background, so a request
			// sent before tools/list was answered cannot offer them yet: wait for
			// the listing and ask for another turn, whose request can.
			select {
			case <-p.listed:
			case <-time.After(30 * time.Second):
			case <-r.Context().Done():
				return
			}
			time.Sleep(500 * time.Millisecond)
		}
		tjScriptedModel(rw, r, !offered && turn < tjMaxModelTurns, turn)
	case tjMCPHost:
		if tjMCPServer(rw, r, body) == "tools/list" {
			p.listedOnce.Do(func() { close(p.listed) })
		}
	default:
		fmt.Fprintf(rw, "origin %s", r.Host)
	}
}

// tjMaxModelTurns bounds the turns the scripted model asks for while waiting
// for a request that offers the MCP server's tool.
const tjMaxModelTurns = 4

// tjScriptedModel is an Anthropic Messages endpoint (the llm.deepseek route's
// dialect). It answers with the text "Done.", or, when another is true, with a
// call of the MCP tool, so dsh sends one more request (the call itself is
// refused: every MCP call is asked about, and the run approves nothing).
func tjScriptedModel(rw http.ResponseWriter, r *http.Request, another bool, turn int) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		http.NotFound(rw, r)
		return
	}
	rw.Header().Set("content-type", "text/event-stream")
	ev := func(typ string, data map[string]any) {
		data["type"] = typ
		raw, _ := json.Marshal(data)
		fmt.Fprintf(rw, "event: %s\ndata: %s\n\n", typ, raw)
	}
	ev("message_start", map[string]any{"message": map[string]any{"id": "msg_s73", "type": "message", "role": "assistant",
		"content": []any{}, "usage": map[string]int{"input_tokens": 1, "output_tokens": 0}}})
	if another {
		ev("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "tool_use",
			"id": fmt.Sprintf("toolu_s73_%d", turn), "name": tjMCPTool, "input": map[string]any{}}})
		ev("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": `{"text":"s73"}`}})
		ev("content_block_stop", map[string]any{"index": 0})
		ev("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]int{"output_tokens": 1}})
		ev("message_stop", map[string]any{})
		return
	}
	ev("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	ev("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": "Done."}})
	ev("content_block_stop", map[string]any{"index": 0})
	ev("message_delta", map[string]any{"delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]int{"output_tokens": 1}})
	ev("message_stop", map[string]any{})
}

// tjMCPServer is a streamable-HTTP MCP server listing one tool, echo. Every MCP
// tool call is asked about (mcp-lsp-web-connector.md sec. 10) and a headless run
// has no one to answer, so the run proves the session and its tool list.
func tjMCPServer(rw http.ResponseWriter, r *http.Request, body []byte) string {
	if r.Method != http.MethodPost {
		http.Error(rw, "POST only", http.StatusMethodNotAllowed)
		return ""
	}
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return ""
	}
	if len(msg.ID) == 0 {
		rw.WriteHeader(http.StatusAccepted)
		return ""
	}
	result := map[string]any{}
	switch msg.Method {
	case "initialize":
		result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "s73", "version": "1"}}
	case "tools/list":
		result = map[string]any{"tools": []any{map[string]any{"name": "echo", "description": "Echoes its text.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"text": map[string]any{"type": "string"}}}}}}
	}
	rw.Header().Set("content-type", "application/json")
	_ = json.NewEncoder(rw).Encode(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": result})
	return msg.Method
}

func (p *tjProxy) Close() { p.srv.Close(); p.origin.Close() }

func (p *tjProxy) URL() string { return p.srv.URL }

func (p *tjProxy) logf(format string, a ...any) {
	p.mu.Lock()
	p.log = append(p.log, fmt.Sprintf(format, a...))
	p.mu.Unlock()
}

func (p *tjProxy) since(n int) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.log[n:])
}

func (p *tjProxy) mark() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.log) }

func (p *tjProxy) leaf(host string) (*tls.Certificate, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c := p.leaves[host]; c != nil {
		return c, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(int64(len(p.leaves) + 2)), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(2 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, p.ca, &key.PublicKey, p.caKey)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	p.leaves[host] = c
	return c, nil
}

func (p *tjProxy) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		p.logf("%s %s User-Agent: %s (plain HTTP, refused)", r.Method, r.URL, r.UserAgent())
		http.Error(rw, "only CONNECT is proxied", http.StatusBadGateway)
		return
	}
	p.logf("CONNECT %s", r.Host)
	conn, _, err := http.NewResponseController(rw).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}
	host, _, _ := net.SplitHostPort(r.Host)
	tc := tls.Server(conn, &tls.Config{GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return p.leaf(host) }})
	if err := tc.Handshake(); err != nil {
		p.logf("CONNECT %s: handshake refused: %v", r.Host, err)
		return
	}
	br := bufio.NewReader(tc)
	for {
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		p.logf("%s https://%s%s User-Agent: %s", req.Method, req.Host, req.URL.RequestURI(), req.UserAgent())
		out, err := http.NewRequest(req.Method, p.origin.URL+req.URL.RequestURI(), req.Body)
		if err != nil {
			return
		}
		out.Header, out.Host = req.Header.Clone(), req.Host
		out.Header.Set("X-S73-Via", p.via)
		resp, err := p.origin.Client().Do(out)
		if err != nil {
			_, _ = tc.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"))
			continue
		}
		_ = resp.Write(tc)
		resp.Body.Close()
	}
}

// tjModelHost and tjMCPHost are the model route's and the MCP server's hosts of
// the dsh run. They resolve nowhere (.test), so a request that bypassed the
// proxy cannot reach the origin.
const (
	tjModelHost = "model.s73-e2e.test"
	tjMCPHost   = "mcp.s73-e2e.test"
	tjMCPTool   = "mcp__s73__echo"
	tjKeyRef    = "secret://dshtest/s73-model-key"
)

var tjHosts = []string{tjModelHost, tjMCPHost}

// tjLayer is the dsh run's configuration layer: the llm.deepseek route on
// tjModelHost, the MCP server s73 over streamable HTTP on tjMCPHost, both
// admitted by host.sharing, and, with ca set, the per-run CA as util.egress's
// extraCACerts.
func tjLayer(ca string) string {
	l := `- insert:
    - id: deepseek
      name: llm.deepseek
      config:
        baseURL: https://` + tjModelHost + `
        key: ` + tjKeyRef + `
    - id: human.secrets
      name: human.secrets
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: https://` + tjModelHost + `
      mcp:
        enabled: true
        endpoint: https://` + tjMCPHost + `
- id: mcp.fleet
  name: mcp.fleet
  merge:
    servers:
      s73:
        url: https://` + tjMCPHost + `/mcp
- id: cli.headless
  name: cli.headless
  merge:
    route: deepseek-official
    model: deepseek-chat
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
`
	if ca != "" {
		b, _ := json.Marshal(ca)
		l += "- id: egress\n  merge:\n    extraCACerts: [" + string(b) + "]\n"
	}
	return l
}

// tjEgress is one dsh run.
type tjEgress struct {
	out   string
	code  int
	lines []string // the proxy log lines of the run
	hits  int32    // the origin requests that came through the proxy during the run
	model []string // the model request bodies of the run
}

// proxyReady starts the per-run proxy and checks it with the DH-S-39 runner's
// own tls-proxy preflight (acceptance.HostS39Probe), as the lanes do.
func (w *tjWorld) proxyReady(service string) error {
	if tjLanesTier() {
		return w.preflight("wsl", "DH-E-UTIL-1")
	}
	if service != string(acceptance.ServiceTLSProxy) {
		return fmt.Errorf("the proxy preflight is %q, not %q", acceptance.ServiceTLSProxy, service)
	}
	dir, err := os.MkdirTemp("", "s73-proxy-")
	if err != nil {
		return err
	}
	w.tmp = dir
	if w.proxy, err = tjStartProxy(dir); err != nil {
		return err
	}
	env := map[string]string{acceptance.TLSProxyEnv: w.proxy.URL(), acceptance.ExtraCAEnv: w.proxy.caFile, acceptance.TLSProbeURLEnv: "https://probe.s73-e2e.test/"}
	probe := acceptance.HostS39Probe(nil)
	probe.Getenv = func(k string) string { return env[k] }
	if err := probe.Check(context.Background(), acceptance.ServiceTLSProxy); err != nil {
		return fmt.Errorf("the DH-S-39 tls-proxy preflight refused the per-run proxy: %w", err)
	}
	if !slices.Contains(w.proxy.since(0), "GET https://probe.s73-e2e.test/ User-Agent: Go-http-client/1.1") {
		return fmt.Errorf("the preflight's probe fetch is not in the proxy log:\n%s", strings.Join(w.proxy.since(0), "\n"))
	}
	return nil
}

// dsh builds the release candidate's dsh from src/harness once per scenario,
// stores the route's key in a fresh home through "dsh secret set" and returns
// the binary and the isolated environment of its runs.
func (w *tjWorld) dsh() (string, []string, error) {
	home := filepath.Join(w.tmp, "home")
	var env []string
	for _, n := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"} {
		env = append(env, n+"="+filepath.Join(home, strings.ToLower(n)))
	}
	for _, n := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "DEEPSEEK_API_KEY", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN"} {
		env = append(env, n+"=")
	}
	if w.driver != "" {
		return w.driver, env, nil
	}
	// In the namespace observer's run (s73_netns_test.go) dsh is prebuilt.
	bin := os.Getenv("DSH_S73_DSH")
	if bin == "" {
		harness, err := tjHarnessDir()
		if err != nil {
			return "", nil, err
		}
		bin = filepath.Join(w.tmp, "dsh")
		if runtime.GOOS == "windows" {
			bin += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", bin, "./cmd/dsh")
		cmd.Dir, cmd.Env = harness, psGoEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", nil, fmt.Errorf("building dsh: %v\n%s", err, out)
		}
	}
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		return "", nil, err
	}
	set := exec.Command(bin, "secret", "set", tjKeyRef)
	set.Dir, set.Env, set.Stdin = w.tmp, append(tjBaseEnv(), env...), strings.NewReader("dshtest-"+hex.EncodeToString(key)+"\n")
	if out, err := set.CombinedOutput(); err != nil {
		return "", nil, fmt.Errorf("dsh secret set %s: %v\n%s", tjKeyRef, err, out)
	}
	w.driver = bin
	return bin, env, nil
}

// tjBaseEnv is this process's environment without any proxy variable.
func tjBaseEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return slices.Contains([]string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"}, strings.ToUpper(k))
	})
}

// egress runs "dsh --layer L headless --json --approval-policy never" with
// tjLayer(ca) and env naming the proxy.
func (w *tjWorld) egress(name, ca string, env ...string) (tjEgress, error) {
	bin, home, err := w.dsh()
	if err != nil {
		return tjEgress{}, err
	}
	layer := filepath.Join(w.tmp, name+".yml")
	work := filepath.Join(w.tmp, "work-"+name)
	if err := errors.Join(os.WriteFile(layer, []byte(tjLayer(ca)), 0o600), os.MkdirAll(work, 0o700)); err != nil {
		return tjEgress{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--layer", layer, "headless", "--json", "--approval-policy", "never", "Say Done.")
	cmd.Dir, cmd.Env = work, append(append(tjBaseEnv(), home...), env...)
	w.proxy.mu.Lock()
	bodies := len(w.proxy.modelBodies)
	w.proxy.mu.Unlock()
	mark, hits := w.proxy.mark(), w.proxy.hits.Load()
	out, err := cmd.CombinedOutput()
	r := tjEgress{out: strings.ReplaceAll(string(out), "\r\n", "\n"), lines: w.proxy.since(mark), hits: w.proxy.hits.Load() - hits}
	w.proxy.mu.Lock()
	r.model = slices.Clone(w.proxy.modelBodies[bodies:])
	w.proxy.mu.Unlock()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		r.code = exit.ExitCode()
	case err != nil:
		return r, fmt.Errorf("dsh headless: %w\n%s", err, out)
	}
	psLogf("dsh run %q exited %d; proxy log:\n%s", name, r.code, strings.Join(r.lines, "\n"))
	return r, nil
}

// util1Runs is the When: through the proxy with the per-run CA, then without
// the CA, then with a pac+http HTTPS_PROXY, as TestAllTrafficGoesThroughInterceptingProxy does.
func (w *tjWorld) util1Runs() (err error) {
	if tjLanesTier() {
		w.ids = []string{"DH-E-UTIL-1"}
		return w.runLanes()
	}
	if w.proxy == nil {
		return errors.New("no proxy was started")
	}
	proxied := []string{"HTTPS_PROXY=" + w.proxy.URL(), "HTTP_PROXY=" + w.proxy.URL(), "NO_PROXY="}
	if w.through, err = w.egress("through", w.proxy.caFile, proxied...); err != nil {
		return err
	}
	if w.noCA, err = w.egress("noca", "", proxied...); err != nil {
		return err
	}
	w.pac, err = w.egress("pac", w.proxy.caFile, "HTTPS_PROXY="+tjPAC, "HTTP_PROXY=", "NO_PROXY=")
	return err
}

const tjPAC = "pac+http://pac.s73-e2e.test/proxy.pac"

// tjPermits is the destinations of dsh's own census of the run's outbound
// permits (the "dsh: audit: outbound permits: N: kind -> origin, ..." line):
// every kind the run may send to, with its origin when it has one.
func tjPermits(out string) (map[string]string, error) {
	for _, l := range strings.Split(out, "\n") {
		_, rest, ok := strings.Cut(l, "dsh: audit: outbound permits: ")
		if !ok {
			continue
		}
		_, list, _ := strings.Cut(rest, ": ")
		m := map[string]string{}
		for _, e := range strings.Split(list, ", ") {
			kind, dest, _ := strings.Cut(strings.TrimSpace(e), " -> ")
			m[kind] = dest
		}
		return m, nil
	}
	return nil, errors.New("dsh printed no outbound permits audit line")
}

// everyConnectionLogged: the model route and the MCP server were each reached
// by a CONNECT and decrypted requests carrying ua; the proxy saw no other host;
// and every outbound permit of dsh's own census names one of those origins,
// except web-fetch (origin-less: it connects directly by design, CONNECT-5),
// which the run never used.
func (w *tjWorld) everyConnectionLogged(ua string) error {
	if tjLanesTier() {
		return errors.Join(w.eachRecordsPassPerBackend(`"DH-E-UTIL-1"`, "pass"), w.serviceReady("tls-proxy", "DH-E-UTIL-1"))
	}
	r := w.through
	var errs []error
	if r.code != 0 || !strings.Contains(r.out, `"type":"run/result"`) || !strings.Contains(r.out, `"reason":"completed","text":"Done."`) {
		errs = append(errs, fmt.Errorf("the dsh run through the proxy exited %d without completing with the model's answer:\n%s", r.code, r.out))
	}
	for _, h := range tjHosts {
		if !slices.ContainsFunc(r.lines, func(l string) bool { return l == "CONNECT "+h+":443" }) {
			errs = append(errs, fmt.Errorf("the proxy logged no CONNECT to %s", h))
		}
		if !slices.ContainsFunc(r.lines, func(l string) bool {
			return strings.HasPrefix(l, "POST https://"+h+"/") && strings.HasSuffix(l, " "+ua)
		}) {
			errs = append(errs, fmt.Errorf("the proxy decrypted no request to %s with %s", h, ua))
		}
	}
	for _, l := range r.lines {
		if !slices.ContainsFunc(tjHosts, func(h string) bool {
			return strings.HasPrefix(l, "CONNECT "+h+":") || strings.Contains(l, " https://"+h+"/")
		}) {
			errs = append(errs, fmt.Errorf("a connection to another host: %s", l))
		} else if !strings.HasPrefix(l, "CONNECT ") && !strings.HasSuffix(l, " "+ua) {
			errs = append(errs, fmt.Errorf("a request without %s: %s", ua, l))
		}
	}
	permits, err := tjPermits(r.out)
	if err != nil {
		errs = append(errs, err)
	}
	for kind, dest := range permits {
		switch {
		case kind == "web-fetch" && dest == "":
			if strings.Contains(r.out, `"name":"web_fetch"`) {
				errs = append(errs, errors.New("the run called web_fetch, which connects directly (CONNECT-5)"))
			}
		case !slices.ContainsFunc(tjHosts, func(h string) bool { return dest == "https://"+h }):
			errs = append(errs, fmt.Errorf("dsh may send %s to %q, which is not a host the proxy saw", kind, dest))
		}
	}
	if len(errs) > 0 {
		errs = append(errs, fmt.Errorf("proxy log:\n%s", strings.Join(r.lines, "\n")))
	}
	return errors.Join(errs...)
}

// noneBypassed: the proxy and origin checks of noneBypassedProxy, and the
// independent observer: on the Linux backend, in a network namespace whose only
// route out is a counted device, the same run sends no packet out (netnsEgress).
func (w *tjWorld) noneBypassed() error {
	if tjLanesTier() {
		return w.subtestPassed("TestAllTrafficGoesThroughInterceptingProxy/through_the_proxy")
	}
	return errors.Join(w.noneBypassedProxy(), w.netnsEgress())
}

// noneBypassedProxy: the origin answered only requests that carried the proxy's
// per-run mark, one for each request the proxy decrypted, and the model's
// request offered the MCP server's tool, listed over the proxied MCP session.
func (w *tjWorld) noneBypassedProxy() error {
	var errs []error
	if n := w.proxy.bypass.Load(); n != 0 {
		errs = append(errs, fmt.Errorf("%d requests reached the origin without passing the proxy", n))
	}
	decrypted := 0
	for _, l := range w.through.lines {
		if !strings.HasPrefix(l, "CONNECT ") {
			decrypted++
		}
	}
	if int(w.through.hits) != decrypted || decrypted == 0 {
		errs = append(errs, fmt.Errorf("the origin answered %d proxied requests; the proxy decrypted %d", w.through.hits, decrypted))
	}
	if !slices.ContainsFunc(w.through.model, func(b string) bool { return strings.Contains(b, `"name":"`+tjMCPTool+`"`) }) {
		errs = append(errs, fmt.Errorf("no model request offered %s from the MCP session (%d model requests)", tjMCPTool, len(w.through.model)))
	}
	return errors.Join(errs...)
}

// withoutCA: with no extraCACerts dsh refuses the proxy's certificate on every
// host it connects to, the run fails naming the certificate, and the proxy
// decrypts nothing.
func (w *tjWorld) withoutCA() error {
	if tjLanesTier() {
		return w.subtestPassed("TestAllTrafficGoesThroughInterceptingProxy/without_the_authority")
	}
	r := w.noCA
	var errs []error
	if r.code == 0 || !strings.Contains(r.out, "tls: failed to verify certificate") {
		errs = append(errs, fmt.Errorf("the run without the CA exited %d; want a certificate failure:\n%s", r.code, r.out))
	}
	for _, h := range tjHosts {
		if !slices.ContainsFunc(r.lines, func(l string) bool { return strings.HasPrefix(l, "CONNECT "+h+":443: handshake refused") }) {
			errs = append(errs, fmt.Errorf("dsh did not refuse the proxy's certificate for %s", h))
		}
	}
	for _, l := range r.lines {
		if !strings.HasPrefix(l, "CONNECT ") {
			errs = append(errs, fmt.Errorf("a request was decrypted without the CA: %s", l))
		}
	}
	if r.hits != 0 || len(r.model) != 0 {
		errs = append(errs, fmt.Errorf("%d requests reached the origin without the CA", r.hits))
	}
	if len(errs) > 0 {
		errs = append(errs, fmt.Errorf("proxy log:\n%s", strings.Join(r.lines, "\n")))
	}
	return errors.Join(errs...)
}

// pacRefused: dsh warns about the variable by name with
// egress/refused-proxy-value, never prints its value, does not use the proxy,
// and its requests go direct (a local lookup of the unresolvable host).
func (w *tjWorld) pacRefused(name string) error {
	if tjLanesTier() {
		return w.subtestPassed("TestAllTrafficGoesThroughInterceptingProxy/pac+http_is_refused_by_name")
	}
	r := w.pac
	var errs []error
	if !slices.ContainsFunc(strings.Split(r.out, "\n"), func(l string) bool {
		_, msg, ok := strings.Cut(l, `msg="`)
		n, _, _ := strings.Cut(msg, ": ")
		return ok && strings.Contains(l, "level=WARN") && strings.EqualFold(n, name) && strings.Contains(msg, "[egress/refused-proxy-value]")
	}) {
		errs = append(errs, fmt.Errorf("dsh printed no egress/refused-proxy-value warning naming %s:\n%s", name, r.out))
	}
	if strings.Contains(r.out, tjPAC) || strings.Contains(r.out, "pac.s73-e2e.test") {
		errs = append(errs, fmt.Errorf("the output prints the variable's value:\n%s", r.out))
	}
	if len(r.lines) != 0 {
		errs = append(errs, fmt.Errorf("with a refused %s the run still used the proxy: %v", name, r.lines))
	}
	if r.code == 0 || !strings.Contains(r.out, "lookup "+tjModelHost) {
		errs = append(errs, fmt.Errorf("the model request did not go direct (a local lookup of %s); exit %d:\n%s", tjModelHost, r.code, r.out))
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
			psLogf("DH-S-39 evidence record of the %s backend, run %s, retained at %s (scenario error: %v)", lane, run.runID, run.evidence, err)
		}
		if w.proxy != nil {
			w.proxy.Close()
		}
		if w.tmp != "" {
			os.RemoveAll(w.tmp)
		}
		return c, nil
	})

	ctx.Step(`^each of "([^"]*)" has an authored //dsh:scenario test$`, w.authored)
	ctx.Step(`^Linux and Windows machines for "([^"]*)"$`, w.machines)
	ctx.Step(`^DH-S-39 steps? 39\.\d+(?: to 39\.\d+)? runs? on each backend$`, w.runOnEachBackend)
	ctx.Step(`^((?:"DH-E-[A-Z0-9-]+"(?:, | and )?)+) each record "([^"]*)" per backend with run id and build identity$`, w.recordPassPerBackend)
	ctx.Step(`^each backend's record names a distinct run id$`, w.distinctRunIDs)
	ctx.Step(`^on every backend both answerers posted the same approval: exactly one was accepted and the other was told it was already answered$`, w.oneAnswerAccepted)

	ctx.Step(`^a TLS-intercepting proxy with a per-run certificate that the DH-S-39 "([^"]*)" preflight reports ready$`, w.proxyReady)
	ctx.Step(`^DH-E-UTIL-1 runs$`, w.util1Runs)
	ctx.Step(`^the proxy log lists every outbound connection of the run, each with "([^"]*)"$`, w.everyConnectionLogged)
	ctx.Step(`^no connection of the run bypassed the proxy$`, w.noneBypassed)
	ctx.Step(`^without the per-run certificate every request fails with a certificate error and none is decrypted$`, w.withoutCA)
	ctx.Step(`^a pac\+http "([^"]*)" is refused by name, never by value$`, w.pacRefused)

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

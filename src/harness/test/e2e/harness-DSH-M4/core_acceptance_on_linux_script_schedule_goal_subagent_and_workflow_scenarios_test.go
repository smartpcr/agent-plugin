//go:build e2e

package e2e

// Stage 5.3 (implementation-plan.md), DH-S-32 steps 32.5 to 32.11:
//
//   - Delegation and workflow scenarios pass (service:model-route-copilot):
//     with DSH_SCENARIO_ROUTES set, the rows' runners in
//     internal/testkit/scenarios run as a child go test under the scenario tag
//     with DSH_REQUIRE_SCENARIOS naming the rows, after the lane and route
//     preflights (one tiny completion on the route's client); each row records
//     its runner's go test result. Without it the route is the scripted
//     in-process testkit route of a testhook dsh, and each row records its
//     stand-in: its runner is resolved by its //dsh:scenario directive and
//     listed under DH-S-32, the stage's runner oracles (dhs32_stage53_check_test.go)
//     pass, and the real dsh delegates to a child whose report reaches the root.
//   - Browser rows pass in Chromium (service:chromium): browser.Preflight on
//     DSH_BROWSER, else the machine's Chrome; live, the two runners; stand-in,
//     the keyless browser lane (internal/testkit/web, TC-16s) that approves a
//     tool call on its inline card and shows its tool card in real Chromium.
//     DSH_BROWSER naming a missing binary records "fail (preflight: chromium)".
//   - Host kill with children leaves a settled tree (service:dsh-process): a
//     testhook dsh on a scratch home, scripted root and child routes; the host
//     is killed alone with two children running, then a second dsh resumes the
//     root; the process table is listed before and after.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var ssgOuterT *testing.T

const (
	ssgScenarioPkg = "./internal/testkit/scenarios"
	ssgWebPkg      = "./internal/testkit/web"
	ssgLaneTest    = "TestLaneSendApproveOnceAndReload"
	ssgRoutesEnv   = "DSH_SCENARIO_ROUTES"
	ssgRequireEnv  = "DSH_REQUIRE_SCENARIOS"
	ssgIndex       = "test/harness/acceptance-index.yaml"
	ssgPass        = "pass"
	// ssgSleepRunning is the line testkit_sleep writes once its body runs (boot/builtin/testhook.go).
	ssgSleepRunning = "testkit_sleep: running"
)

// ssgRunners maps each Stage 5.3 row to its runner in internal/testkit/scenarios.
var ssgRunners = map[string]string{
	"DH-E-PTC-5":      "TestScriptCallingModeLoopsFromOneScript",
	"DH-E-UICONV-5":   "TestToolCardsTellTheTruth",
	"DH-E-JOBS-3":     "TestScheduleFiresAfterDowntimeOnce",
	"DH-E-JOBS-4":     "TestGoalRunsRoundsAndStops",
	"DH-E-SUBAGENT-1": "TestRealModelDelegatesAndForks",
	"DH-E-SUBAGENT-2": "TestStopAndKillLeaveNoChild",
	"DH-E-SUBAGENT-6": "TestTwoAgentsShareATaskBoard",
	"DH-E-SUBAGENT-3": "TestChildApprovalReachesABrowser",
	"DH-E-PTC-1":      "TestRealModelWorkflowLogsEveryMember",
}

// ssgOracles are the pure checks of the stage's runners (dhs32_stage53_check_test.go)
// and the route selection they share (signedin_routes_test.go).
var ssgOracles = []string{"TestBoardFaults", "TestDeliveryFaults", "TestReminderField", "TestNumbered", "TestRecoveryFaults", "TestRoundOpen", "TestParseRoutes"}

// ssgDelegationRows are the rows whose stand-in also needs the real dsh delegation.
var ssgDelegationRows = []string{"DH-E-SUBAGENT-1", "DH-E-SUBAGENT-2", "DH-E-SUBAGENT-6"}

// ssgHarnessDir is src/harness, three levels above this package's directory.
func ssgHarnessDir() (string, error) {
	dir, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(dir, "cmd", "dsh")); err != nil {
		return "", fmt.Errorf("%s is not src/harness: %w", dir, err)
	}
	return dir, nil
}

func ssgSplit(list string) []string {
	var out []string
	for _, s := range strings.Split(list, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// ssgChildEnv is this environment without the Go settings a child go test must
// not inherit, plus extra.
func ssgChildEnv(extra ...string) []string {
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "GOFLAGS", "GOOS", "GOARCH", ssgRequireEnv:
			return true
		}
		return false
	})
	return append(env, extra...)
}

// ssgGoTestJSON runs go test -json -count=1 over pkg with the scenario tag and
// returns each named top-level test's final action (pass, fail or skip); a test
// that never reported is absent.
func ssgGoTestJSON(ctx context.Context, pkg string, tests []string, env []string) (map[string]string, string, error) {
	dir, err := ssgHarnessDir()
	if err != nil {
		return nil, "", err
	}
	run := "^(" + strings.Join(tests, "|") + ")$"
	cmd := exec.CommandContext(ctx, "go", "test", "-tags", "scenario", "-json", "-count=1", "-timeout", "4h", "-run", run, pkg)
	cmd.Dir, cmd.Env = dir, env
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	runErr := cmd.Run()
	results := map[string]string{}
	var log strings.Builder
	sc := bufio.NewScanner(bytes.NewReader(out.Bytes()))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var ev struct{ Action, Test, Output string }
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		if ev.Output != "" {
			log.WriteString(ev.Output)
		}
		if ev.Test != "" && !strings.Contains(ev.Test, "/") && slices.Contains([]string{"pass", "fail", "skip"}, ev.Action) {
			results[ev.Test] = ev.Action
		}
	}
	log.WriteString(stderr.String())
	if runErr != nil && len(results) == 0 {
		return nil, log.String(), fmt.Errorf("go test %s: %w\n%s", pkg, runErr, ssgTail(log.String(), 4000))
	}
	return results, log.String(), nil
}

func ssgTail(s string, n int) string {
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

// --- runner wiring -------------------------------------------------------------

// ssgWiring checks that row resolves to exactly one runner by its
// //dsh:scenario directive, that the runner is the one the stage names, and that
// the acceptance index lists the row under DH-S-32.
func ssgWiring(row string) error {
	dir, err := ssgHarnessDir()
	if err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(dir, "internal", "testkit", "scenarios", "*_test.go"))
	if err != nil {
		return err
	}
	directive := regexp.MustCompile(`(?m)^//dsh:scenario ` + regexp.QuoteMeta(row) + `\s*\n(?:\s*\n)*func (Test\w+)\(`)
	var found []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		for _, m := range directive.FindAllStringSubmatch(string(b), -1) {
			found = append(found, filepath.Base(f)+":"+m[1])
		}
	}
	if len(found) != 1 || !strings.HasSuffix(found[0], ":"+ssgRunners[row]) {
		return fmt.Errorf("%s resolves to runners %v; want exactly %s", row, found, ssgRunners[row])
	}
	idx, err := os.ReadFile(filepath.Join(dir, "..", "..", filepath.FromSlash(ssgIndex)))
	if err != nil {
		return err
	}
	text := strings.ReplaceAll(string(idx), "\r\n", "\n")
	start := strings.Index(text, "\n  DH-S-32:\n")
	if start < 0 {
		return fmt.Errorf("%s has no DH-S-32 section", ssgIndex)
	}
	section := text[start+1:]
	if end := regexp.MustCompile(`\n  DH-S-\d+:`).FindStringIndex(section[1:]); end != nil {
		section = section[:end[0]+1]
	}
	if !regexp.MustCompile(`(?m)^\s+- id: ` + regexp.QuoteMeta(row) + `\s*$`).MatchString(section) {
		return fmt.Errorf("%s does not list %s under DH-S-32", ssgIndex, row)
	}
	return nil
}

// --- scripted model routes -------------------------------------------------------

func ssgSSE(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		fmt.Fprint(w, e)
	}
}

func ssgTool(id, name string, args any) string {
	b, _ := json.Marshal(map[string]any{"id": id, "name": name, "args": args})
	return fmt.Sprintf("event: tool\ndata: %s\n\n", b)
}

func ssgAnswer(text string) string {
	b, _ := json.Marshal(map[string]string{"text": text})
	return fmt.Sprintf("event: text\ndata: %s\n\nevent: finish\ndata: {\"reason\":\"stop\"}\n\n", b)
}

const ssgCalls = "event: finish\ndata: {\"reason\":\"tool_calls\"}\n\n"

// ssgRoutes are a root route and a child route, each answering by its own
// request count through script; the testkit route sends a digest, not the
// messages, so the count is all a script sees.
type ssgRoutes struct {
	mu          sync.Mutex
	root, kid   int
	rootURL     string
	kidURL      string
	stop        chan struct{}
	servers     []*httptest.Server
	kidsRunning chan struct{}
}

func newSSGRoutes(rootScript, kidScript func(n int, w http.ResponseWriter, r *http.Request, stop <-chan struct{})) *ssgRoutes {
	m := &ssgRoutes{stop: make(chan struct{}), kidsRunning: make(chan struct{}, 16)}
	root := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.root++
		n := m.root
		m.mu.Unlock()
		rootScript(n, w, r, m.stop)
	}))
	kid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		m.kid++
		n := m.kid
		m.mu.Unlock()
		kidScript(n, w, r, m.stop)
	}))
	m.rootURL, m.kidURL = root.URL, kid.URL
	m.servers = []*httptest.Server{root, kid}
	return m
}

func (m *ssgRoutes) counts() (int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.root, m.kid
}

func (m *ssgRoutes) close() {
	select {
	case <-m.stop:
	default:
		close(m.stop)
	}
	for _, s := range m.servers {
		s.Close()
	}
}

// ssgLayer mounts the two scripted routes, the in-process subagent tool whose
// children run on route kid, and testkit_sleep.
func ssgLayer(m *ssgRoutes) string {
	return fmt.Sprintf(`- insert:
    - id: route
      name: llm.testkit-route
      config: {id: fake, url: %q}
    - id: kidroute
      name: llm.testkit-route
      config: {id: kid, url: %q}
    - id: catalogue
      name: llm.catalogue
      config:
        default: fake
        entries:
          - {id: fake, route: fake, model: scripted, wire: openai-chat, displayName: Root, contextWindow: 200000}
          - {id: kid, route: kid, model: scripted, wire: openai-chat, displayName: Kid, contextWindow: 200000}
    - id: subagents
      name: subagent.manager
    - id: sleep
      name: tools.testkit-sleep
- id: cli.headless
  name: cli.headless
  merge:
    route: fake
- id: preset.standard
  name: agent.preset
  merge:
    children:
      subagent.tools: {}
      tool.subagent: {config: {routes: [kid]}}
`, m.rootURL, m.kidURL)
}

var ssgRunLine = regexp.MustCompile(`dsh headless: run (ses_[0-9a-f]+) on route`)

// ssgProc is one started dsh headless process.
type ssgProc struct {
	cmd    *exec.Cmd
	stderr *testkit.Buffer
	done   chan struct{}
}

func ssgStart(ctx context.Context, bin, dir string, args ...string) (*ssgProc, error) {
	cmd := exec.CommandContext(ctx, bin, append([]string{"--home", dir, "headless"}, args...)...)
	wd, err := os.MkdirTemp("", "ssg-wd-")
	if err != nil {
		return nil, err
	}
	cmd.Env, cmd.Dir = os.Environ(), wd
	p := &ssgProc{cmd: cmd, stderr: &testkit.Buffer{}, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &testkit.Buffer{}, p.stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() { defer close(p.done); _ = cmd.Wait(); _ = os.RemoveAll(wd) }()
	return p, nil
}

func (p *ssgProc) kill() {
	if p == nil {
		return
	}
	_ = p.cmd.Process.Kill()
	<-p.done
}

// ssgLog is a session's record payloads of type typ in the home's database.
func ssgLog(ctx context.Context, dir, id string, typ ...string) ([]string, error) {
	st, err := sqlite.Open(ctx, home.New(dir).DB())
	if err != nil {
		return nil, err
	}
	defer func() { _ = st.Close(ctx) }()
	rd, err := st.OpenRead(ctx, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rd.Close(ctx) }()
	recs, err := rd.Read(ctx, 0, 0, store.ReadOptions{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range recs {
		if len(typ) == 0 || slices.Contains(typ, r.Type) {
			out = append(out, r.Payload)
		}
	}
	return out, nil
}

// ssgLedger reads the root's subagent/started and subagent/settled records.
func ssgLedger(ctx context.Context, dir, root string) ([]subagent.Started, []subagent.Settled, error) {
	var started []subagent.Started
	var settled []subagent.Settled
	ps, err := ssgLog(ctx, dir, root, subagent.StartedType.Name())
	if err != nil {
		return nil, nil, err
	}
	for _, p := range ps {
		var s subagent.Started
		if err := json.Unmarshal([]byte(p), &s); err != nil {
			return nil, nil, err
		}
		started = append(started, s)
	}
	ps, err = ssgLog(ctx, dir, root, subagent.SettledType.Name())
	if err != nil {
		return nil, nil, err
	}
	for _, p := range ps {
		var s subagent.Settled
		if err := json.Unmarshal([]byte(p), &s); err != nil {
			return nil, nil, err
		}
		settled = append(settled, s)
	}
	return started, settled, nil
}

// --- process listing -----------------------------------------------------------

type ssgPS struct {
	pid, ppid int
	cmd       string
}

// ssgProcesses lists the process table: pid, parent pid and command line.
func ssgProcesses(ctx context.Context) ([]ssgPS, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command",
			`Get-CimInstance Win32_Process | ForEach-Object { '{0} {1} {2}' -f $_.ProcessId,$_.ParentProcessId,$_.CommandLine }`)
	} else {
		cmd = exec.CommandContext(ctx, "ps", "-eo", "pid=,ppid=,args=")
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("list processes: %w", err)
	}
	var procs []ssgPS
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		ppid, e2 := strconv.Atoi(f[1])
		if e1 != nil || e2 != nil {
			continue
		}
		procs = append(procs, ssgPS{pid: pid, ppid: ppid, cmd: strings.Join(f[2:], " ")})
	}
	return procs, nil
}

// ssgTree is the host and its descendants, plus any process whose command line
// names the scratch home.
func ssgTree(procs []ssgPS, host int, homeDir string) []ssgPS {
	children := map[int][]ssgPS{}
	var tree []ssgPS
	for _, p := range procs {
		children[p.ppid] = append(children[p.ppid], p)
		if p.pid == host || (homeDir != "" && strings.Contains(strings.ToLower(p.cmd), strings.ToLower(homeDir))) {
			tree = append(tree, p)
		}
	}
	for queue := children[host]; len(queue) > 0; queue = queue[1:] {
		tree = append(tree, queue[0])
		queue = append(queue, children[queue[0].pid]...)
	}
	return tree
}

// ssgSurvivors are the members of before still running with the same command
// line (a reused pid with another command is not a survivor), plus any process
// naming the scratch home.
func ssgSurvivors(ctx context.Context, before []ssgPS, homeDir string) ([]ssgPS, error) {
	now, err := ssgProcesses(ctx)
	if err != nil {
		return nil, err
	}
	var left []ssgPS
	for _, p := range now {
		if strings.Contains(strings.ToLower(p.cmd), strings.ToLower(homeDir)) && !strings.Contains(p.cmd, "Get-CimInstance") {
			left = append(left, p)
			continue
		}
		for _, b := range before {
			if b.pid == p.pid && b.cmd == p.cmd {
				left = append(left, p)
				break
			}
		}
	}
	return left, nil
}

// --- world ---------------------------------------------------------------------

type ssgState struct {
	ctx    context.Context
	cancel context.CancelFunc

	// Rows.
	live      bool
	preflight map[string]string
	records   map[string]string
	notes     []string

	// Browser.
	info      browser.Info
	browserOK error

	// Host kill.
	bin, home, root string
	routes          *ssgRoutes
	host            *ssgProc
	before          []ssgPS
	beforeKid       int
	procs           []*ssgProc
}

func (s *ssgState) reset() {
	if s.cancel != nil {
		s.cancel()
	}
	for _, p := range s.procs {
		p.kill()
	}
	if s.routes != nil {
		s.routes.close()
	}
	*s = ssgState{}
	s.ctx, s.cancel = context.WithTimeout(context.Background(), 4*time.Hour)
	s.preflight, s.records = map[string]string{}, map[string]string{}
}

// ssgBinary builds the testhook dsh once per suite run.
var (
	ssgBinOnce sync.Once
	ssgBin     string
)

func (s *ssgState) binary() (string, error) {
	ssgBinOnce.Do(func() {
		dir, err := ssgHarnessDir()
		if err != nil {
			return
		}
		ssgBin = launcher.Build(ssgOuterT, dir, "./cmd/dsh", "testhook")
	})
	if ssgBin == "" {
		return "", errors.New("the testhook dsh was not built")
	}
	return ssgBin, nil
}

// --- Scenario: Delegation and workflow scenarios pass ----------------------------

// ssgRouteID is the signed-in route the operator selected; copilot-cli by default.
func ssgRouteID() string {
	ids := ssgSplit(strings.ReplaceAll(os.Getenv(ssgRoutesEnv), " ", ","))
	if len(ids) == 1 && ids[0] == "claude-code" {
		return "claude-code"
	}
	return "copilot-cli"
}

// ssgLinuxLane says whether this host is the WSL Linux lane.
func ssgLinuxLane() error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("the lane host is %s, not Linux", runtime.GOOS)
	}
	if os.Getenv("WSL_DISTRO_NAME") != "" {
		return nil
	}
	if b, err := os.ReadFile("/proc/version"); err == nil && strings.Contains(strings.ToLower(string(b)), "microsoft") {
		return nil
	}
	return errors.New("the Linux host is not WSL")
}

// ssgRoutePreflight is one tiny completion on the route's own signed-in client.
func ssgRoutePreflight(ctx context.Context, route string) error {
	client := "copilot"
	if route == "claude-code" {
		client = "claude"
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, client, "-p", "Reply with the single word ok.").CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s -p: %v", client, err)
	}
	if strings.TrimSpace(string(out)) == "" {
		return fmt.Errorf("%s -p answered nothing", client)
	}
	return nil
}

func (s *ssgState) theLinuxLaneWithASignedInRoute() error {
	s.live = strings.TrimSpace(os.Getenv(ssgRoutesEnv)) != ""
	if !s.live {
		s.notes = append(s.notes, "no signed-in route provided ("+ssgRoutesEnv+" unset): the rows run on the scripted in-process route")
		return nil
	}
	route := ssgRouteID()
	if err := ssgLinuxLane(); err != nil {
		s.preflight["linux-wsl"] = err.Error()
	}
	if err := ssgRoutePreflight(s.ctx, route); err != nil {
		s.preflight["model-route-"+strings.TrimSuffix(route, "-cli")] = err.Error()
	}
	return nil
}

// recordPreflight records every row as failing the first failed preflight.
func (s *ssgState) recordPreflight(rows []string) bool {
	for _, svc := range []string{"linux-wsl", "model-route-copilot", "model-route-claude-code", "chromium"} {
		if why, ok := s.preflight[svc]; ok {
			for _, r := range rows {
				s.records[r] = "fail (preflight: " + svc + ")"
			}
			s.notes = append(s.notes, svc+": "+why)
			return true
		}
	}
	return false
}

// runLive runs the rows' runners as required scenarios and records each result.
func (s *ssgState) runLive(rows []string, extra ...string) error {
	if s.recordPreflight(rows) {
		return nil
	}
	var tests []string
	for _, r := range rows {
		tests = append(tests, ssgRunners[r])
	}
	env := ssgChildEnv(append(extra, ssgRequireEnv+"="+strings.Join(rows, ","), ssgRoutesEnv+"="+ssgRouteID())...)
	results, log, err := ssgGoTestJSON(s.ctx, ssgScenarioPkg, tests, env)
	if err != nil {
		return err
	}
	for _, r := range rows {
		switch a := results[ssgRunners[r]]; a {
		case "pass":
			s.records[r] = ssgPass
		case "":
			s.records[r] = "fail (not run)"
		default:
			s.records[r] = a
		}
	}
	s.notes = append(s.notes, ssgTail(log, 6000))
	return nil
}

// standIn records each row from its wiring, the runner oracles and, for the
// delegation rows, the real dsh delegation.
func (s *ssgState) standIn(rows []string, extra map[string]error) error {
	results, log, err := ssgGoTestJSON(s.ctx, ssgScenarioPkg, ssgOracles, ssgChildEnv())
	if err != nil {
		return err
	}
	var oracleErr error
	for _, o := range ssgOracles {
		if results[o] != "pass" {
			oracleErr = fmt.Errorf("runner oracle %s: %q\n%s", o, results[o], ssgTail(log, 4000))
			break
		}
	}
	for _, r := range rows {
		why := ssgWiring(r)
		if why == nil {
			why = oracleErr
		}
		if why == nil {
			why = extra[r]
		}
		if why != nil {
			s.records[r] = "fail"
			s.notes = append(s.notes, r+": "+why.Error())
			continue
		}
		s.records[r] = ssgPass
	}
	return nil
}

// delegate runs the real dsh on a scripted route: the root delegates to a child
// and waits; the child answers with a code; the root's log must settle the run
// completed and hold the child's report.
func (s *ssgState) delegate() error {
	bin, err := s.binary()
	if err != nil {
		return err
	}
	code := "alpha-" + strconv.FormatInt(time.Now().UnixNano()%1_000_000, 10)
	m := newSSGRoutes(func(n int, w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) {
		if n == 1 {
			ssgSSE(w, ssgTool("d1", "subagent", map[string]any{"description": "read alpha", "prompt": "report the code", "name": "reader", "provider": "kid", "wait": true}), ssgCalls)
			return
		}
		ssgSSE(w, ssgAnswer("the child reported its code"))
	}, func(_ int, w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) {
		ssgSSE(w, ssgAnswer("the code is "+code))
	})
	defer m.close()
	dir := temphome.New(ssgOuterT).Root()
	temphome.Layer(ssgOuterT, dir, profile.Headless, ssgLayer(m))
	p, err := ssgStart(s.ctx, bin, dir, "delegate the read")
	if err != nil {
		return err
	}
	s.procs = append(s.procs, p)
	select {
	case <-p.done:
	case <-time.After(3 * time.Minute):
		return fmt.Errorf("dsh headless did not finish the delegating turn:\n%s", p.stderr)
	}
	if c := p.cmd.ProcessState.ExitCode(); c != 0 {
		return fmt.Errorf("dsh headless exited %d:\n%s", c, p.stderr)
	}
	run := ssgRunLine.FindStringSubmatch(p.stderr.String())
	if run == nil {
		return fmt.Errorf("no run line:\n%s", p.stderr)
	}
	started, settled, err := ssgLedger(s.ctx, dir, run[1])
	if err != nil {
		return err
	}
	if len(started) != 1 || started[0].Kind != subagent.KindSpawn || started[0].Depth != 1 {
		return fmt.Errorf("the root's ledger started %+v; want one depth-1 spawn", started)
	}
	if len(settled) != 1 || settled[0].Stop != subagent.StopCompleted || settled[0].Run != started[0].Run {
		return fmt.Errorf("the root's ledger settled %+v; want its run completed", settled)
	}
	all, err := ssgLog(s.ctx, dir, run[1])
	if err != nil {
		return err
	}
	for _, rec := range all {
		if strings.Contains(rec, code) {
			return nil
		}
	}
	return fmt.Errorf("the root's log never holds the child's report %q", code)
}

func (s *ssgState) delegationRowsRun() error {
	rows := []string{"DH-E-PTC-5", "DH-E-JOBS-3", "DH-E-JOBS-4", "DH-E-SUBAGENT-1", "DH-E-SUBAGENT-2", "DH-E-SUBAGENT-6", "DH-E-PTC-1"}
	if s.live {
		return s.runLive(rows)
	}
	extra := map[string]error{}
	derr := s.delegate()
	for _, r := range ssgDelegationRows {
		extra[r] = derr
	}
	return s.standIn(rows, extra)
}

func (s *ssgState) rowsRecord(list, want string) error {
	var bad []string
	for _, r := range ssgSplit(list) {
		if got := s.records[r]; got != want {
			bad = append(bad, fmt.Sprintf("%s records %q", r, got))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("want %q: %s\n%s", want, strings.Join(bad, "; "), strings.Join(s.notes, "\n"))
	}
	return nil
}

// --- Scenario: Browser rows pass in Chromium -------------------------------------

func (s *ssgState) aPinnedChromeInDSHBrowser() error {
	s.live = strings.TrimSpace(os.Getenv(ssgRoutesEnv)) != ""
	ctx, cancel := context.WithTimeout(s.ctx, time.Minute)
	defer cancel()
	s.info, s.browserOK = browser.Preflight(ctx)
	if s.browserOK != nil {
		s.preflight["chromium"] = s.browserOK.Error()
		return nil
	}
	if s.info.Major < browser.MinMajor {
		return fmt.Errorf("the preflight passed %s at major %d below the floor %d", s.info.Path, s.info.Major, browser.MinMajor)
	}
	s.notes = append(s.notes, fmt.Sprintf("chromium: %s (%s, %s)", s.info.Path, s.info.Source, s.info.Product))
	return nil
}

func (s *ssgState) browserRowsRun() error {
	rows := []string{"DH-E-UICONV-5", "DH-E-SUBAGENT-3"}
	if s.recordPreflight(rows) {
		return nil
	}
	envBrowser := browser.EnvBrowser + "=" + s.info.Path
	if s.live {
		if err := ssgLinuxLane(); err != nil {
			s.preflight["linux-wsl"] = err.Error()
		}
		return s.runLive(rows, envBrowser)
	}
	results, log, err := ssgGoTestJSON(s.ctx, ssgWebPkg, []string{ssgLaneTest}, ssgChildEnv(envBrowser))
	if err != nil {
		return err
	}
	var laneErr error
	if results[ssgLaneTest] != "pass" {
		laneErr = fmt.Errorf("the browser lane %s recorded %q\n%s", ssgLaneTest, results[ssgLaneTest], ssgTail(log, 4000))
	}
	return s.standIn(rows, map[string]error{"DH-E-UICONV-5": laneErr, "DH-E-SUBAGENT-3": laneErr})
}

func (s *ssgState) missingBrowserRecords(list, want string) error {
	missing := filepath.Join(ssgOuterT.TempDir(), "no-such-chrome", "chrome")
	probe := browser.Probe{Getenv: func(k string) string {
		if k == browser.EnvBrowser {
			return missing
		}
		return os.Getenv(k)
	}}
	saved := s.records
	s.records, s.preflight = map[string]string{}, map[string]string{}
	defer func() { s.records = saved }()
	_, err := probe.Preflight(s.ctx)
	if err == nil {
		return fmt.Errorf("the preflight passed with %s=%s", browser.EnvBrowser, missing)
	}
	if !herr.Has(err, browser.ReasonUnavailable) {
		return fmt.Errorf("the preflight failed with %v; want %s", err, browser.ReasonUnavailable)
	}
	s.preflight["chromium"] = err.Error()
	if err := s.browserRowsRun(); err != nil {
		return err
	}
	return s.rowsRecord(list, want)
}

// --- Scenario: Host kill with children leaves a settled tree ---------------------

func (s *ssgState) aHostWithTwoChildren(c1, c2 string) error {
	bin, err := s.binary()
	if err != nil {
		return err
	}
	s.bin = bin
	hold := func(r *http.Request, stop <-chan struct{}) {
		select {
		case <-r.Context().Done():
		case <-stop:
		case <-time.After(10 * time.Minute):
		}
	}
	running := make(chan struct{}, 16)
	m := newSSGRoutes(func(n int, w http.ResponseWriter, _ *http.Request, _ <-chan struct{}) {
		switch n {
		case 1: // two children, neither waited for
			ssgSSE(w,
				ssgTool("c1", "subagent", map[string]any{"description": c1, "prompt": "work until stopped", "name": c1, "provider": "kid"}),
				ssgTool("c2", "subagent", map[string]any{"description": c2, "prompt": "work until stopped", "name": c2, "provider": "kid"}),
				ssgCalls)
		case 2: // hold the root's turn open
			ssgSSE(w, ssgTool("s1", "testkit_sleep", map[string]any{}), ssgCalls)
		default:
			ssgSSE(w, ssgAnswer("done"))
		}
	}, func(_ int, _ http.ResponseWriter, r *http.Request, stop <-chan struct{}) {
		running <- struct{}{}
		hold(r, stop) // each child's turn runs until its host dies
	})
	m.kidsRunning = running
	s.routes = m
	s.home = temphome.New(ssgOuterT).Root()
	temphome.Layer(ssgOuterT, s.home, profile.Headless, ssgLayer(m))
	p, err := ssgStart(s.ctx, bin, s.home, "start two children")
	if err != nil {
		return err
	}
	s.host, s.procs = p, append(s.procs, p)
	deadline := time.After(3 * time.Minute)
	for kids := 0; kids < 2; {
		select {
		case <-m.kidsRunning:
			kids++
		case <-p.done:
			return fmt.Errorf("the host exited %d before both children ran:\n%s", p.cmd.ProcessState.ExitCode(), p.stderr)
		case <-deadline:
			return fmt.Errorf("both children never ran:\n%s", p.stderr)
		}
	}
	for !strings.Contains(p.stderr.String(), ssgSleepRunning) {
		select {
		case <-p.done:
			return fmt.Errorf("the host exited before its root held:\n%s", p.stderr)
		case <-deadline:
			return fmt.Errorf("the root never reached testkit_sleep:\n%s", p.stderr)
		case <-time.After(20 * time.Millisecond):
		}
	}
	run := ssgRunLine.FindStringSubmatch(p.stderr.String())
	if run == nil {
		return fmt.Errorf("no run line:\n%s", p.stderr)
	}
	s.root = run[1]
	started, _, err := ssgLedger(s.ctx, s.home, s.root)
	if err != nil {
		return err
	}
	names := map[string]bool{}
	for _, st := range started {
		names[st.Name] = true
	}
	if len(started) != 2 || !names[c1] || !names[c2] {
		return fmt.Errorf("the root's ledger started %+v; want %s and %s", started, c1, c2)
	}
	return nil
}

func (s *ssgState) hostKilled() error {
	procs, err := ssgProcesses(s.ctx)
	if err != nil {
		return err
	}
	s.before = ssgTree(procs, s.host.cmd.Process.Pid, s.home)
	if len(s.before) == 0 {
		return fmt.Errorf("the listing before the kill does not hold the host pid %d", s.host.cmd.Process.Pid)
	}
	_, s.beforeKid = s.routes.counts()
	ssgOuterT.Logf("evidence: host pid %d tree before the kill: %+v", s.host.cmd.Process.Pid, s.before)
	// Kill the host process alone, as a crash would: no polite stop of its tree.
	if err := s.host.cmd.Process.Kill(); err != nil {
		return err
	}
	select {
	case <-s.host.done:
	case <-time.After(time.Minute):
		return errors.New("the host outlived its kill")
	}
	return nil
}

func (s *ssgState) noProcessOfTheKilledTree() error {
	var left []ssgPS
	var err error
	for end := time.Now().Add(10 * time.Second); ; {
		if left, err = ssgSurvivors(s.ctx, s.before, s.home); err != nil {
			return err
		}
		if len(left) == 0 || time.Now().After(end) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	ssgOuterT.Logf("evidence: processes of the killed tree after the kill: %+v", left)
	if len(left) > 0 {
		return fmt.Errorf("processes of the killed host's tree remain: %+v", left)
	}
	return nil
}

func (s *ssgState) ledgerStartedNoSettlement(n int) error {
	started, settled, err := ssgLedger(s.ctx, s.home, s.root)
	if err != nil {
		return err
	}
	if len(started) != n || len(settled) != 0 {
		return fmt.Errorf("the root's ledger after the kill: started %+v, settled %+v; want %d started and none settled", started, settled, n)
	}
	return nil
}

func (s *ssgState) restartAndResume() error {
	p, err := ssgStart(s.ctx, s.bin, s.home, "--session", s.root, "again")
	if err != nil {
		return err
	}
	s.procs = append(s.procs, p)
	select {
	case <-p.done:
	case <-time.After(3 * time.Minute):
		return fmt.Errorf("the restarted host did not finish:\n%s", p.stderr)
	}
	if c := p.cmd.ProcessState.ExitCode(); c != 0 {
		return fmt.Errorf("the restarted host exited %d:\n%s", c, p.stderr)
	}
	return nil
}

func (s *ssgState) bothChildrenEnded(stop string) error {
	started, settled, err := ssgLedger(s.ctx, s.home, s.root)
	if err != nil {
		return err
	}
	ssgOuterT.Logf("evidence: root %s ledger after the restart: started %+v; settled %+v", s.root, started, settled)
	runs := map[string]int{}
	for _, st := range settled {
		runs[st.Run]++
		if string(st.Stop) != stop || !strings.Contains(st.Diagnostic, "host exited") {
			return fmt.Errorf("run %s settled %q (%q); want %q with the host-exit diagnostic", st.Run, st.Stop, st.Diagnostic, stop)
		}
	}
	for _, st := range started {
		if runs[st.Run] != 1 {
			return fmt.Errorf("run %s (%s) settled %d times; want once", st.Run, st.Name, runs[st.Run])
		}
	}
	if len(settled) != 2 {
		return fmt.Errorf("%d settlements; want 2", len(settled))
	}
	return nil
}

func (s *ssgState) noRunContinued() error {
	started, _, err := ssgLedger(s.ctx, s.home, s.root)
	if err != nil {
		return err
	}
	if len(started) != 2 {
		return fmt.Errorf("the restart started runs: %+v", started)
	}
	if _, kid := s.routes.counts(); kid != s.beforeKid {
		return fmt.Errorf("the child route took %d requests after the restart; want none", kid-s.beforeKid)
	}
	return nil
}

func (s *ssgState) noOrphanRemains() error {
	return s.noProcessOfTheKilledTree()
}

// InitializeScenario_core_acceptance_on_linux_script_schedule_goal_subagent_and_workflow_scenarios registers the Stage 5.3 steps.
func InitializeScenario_core_acceptance_on_linux_script_schedule_goal_subagent_and_workflow_scenarios(ctx *godog.ScenarioContext) {
	s := &ssgState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		s.reset()
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		s.reset()
		s.cancel()
		return c, nil
	})
	ctx.Step(`^the Linux lane with a signed-in route$`, s.theLinuxLaneWithASignedInRoute)
	ctx.Step(`^steps 32\.5, 32\.7, 32\.8, 32\.9 and 32\.11 run$`, s.delegationRowsRun)
	ctx.Step(`^the rows "([^"]*)" record "([^"]*)"$`, s.rowsRecord)
	ctx.Step(`^a pinned Chrome for Testing in DSH_BROWSER$`, s.aPinnedChromeInDSHBrowser)
	ctx.Step(`^steps 32\.6 and 32\.10 run$`, s.browserRowsRun)
	ctx.Step(`^with DSH_BROWSER naming a missing binary the rows "([^"]*)" record "([^"]*)"$`, s.missingBrowserRecords)
	ctx.Step(`^a dsh host on a scratch home whose root runs two children "([^"]*)" and "([^"]*)"$`, s.aHostWithTwoChildren)
	ctx.Step(`^the host is killed with the two children running$`, s.hostKilled)
	ctx.Step(`^the process listing shows no process of the killed host's tree$`, s.noProcessOfTheKilledTree)
	ctx.Step(`^the root's ledger shows (\d+) started runs and no settlement$`, s.ledgerStartedNoSettlement)
	ctx.Step(`^a new dsh host restarts on the home and resumes the root$`, s.restartAndResume)
	ctx.Step(`^the root's ledger shows both children ended "([^"]*)" by the host exit$`, s.bothChildrenEnded)
	ctx.Step(`^no child run was continued after the restart$`, s.noRunContinued)
	ctx.Step(`^no orphan process of either host remains$`, s.noOrphanRemains)
}

func TestE2E_core_acceptance_on_linux_script_schedule_goal_subagent_and_workflow_scenarios(t *testing.T) {
	ssgOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_acceptance_on_linux_script_schedule_goal_subagent_and_workflow_scenarios,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_acceptance_on_linux_script_schedule_goal_subagent_and_workflow_scenarios.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the Stage 5.3 scenarios failed")
	}
}

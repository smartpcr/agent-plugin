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
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/goal"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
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
	return ssgStartIn(ctx, bin, dir, "", nil, args...)
}

// ssgStartIn starts dsh headless in wd (a temporary directory when empty) with
// env added to this environment.
func ssgStartIn(ctx context.Context, bin, dir, wd string, env []string, args ...string) (*ssgProc, error) {
	cmd := exec.CommandContext(ctx, bin, append([]string{"--home", dir, "headless"}, args...)...)
	own := wd == ""
	if own {
		var err error
		if wd, err = os.MkdirTemp("", "ssg-wd-"); err != nil {
			return nil, err
		}
	}
	cmd.Env, cmd.Dir = append(os.Environ(), env...), wd
	p := &ssgProc{cmd: cmd, stderr: &testkit.Buffer{}, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &testkit.Buffer{}, p.stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		defer close(p.done)
		_ = cmd.Wait()
		if own {
			_ = os.RemoveAll(wd)
		}
	}()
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

// --- stand-in rows: each row's own behaviour on a testhook dsh ------------------

// ssgScript answers the n-th request of one scripted route.
type ssgScript func(n int, w http.ResponseWriter, r *http.Request)

// ssgNet is one scripted testkit route per catalogue id, each with its own
// request count, so each agent of a tree follows a script of its own.
type ssgNet struct {
	mu   sync.Mutex
	n    map[string]int
	url  map[string]string
	ids  []string
	srv  []*httptest.Server
	stop chan struct{}
	once sync.Once
}

func newSSGNet(scripts map[string]ssgScript) *ssgNet {
	m := &ssgNet{n: map[string]int{}, url: map[string]string{}, stop: make(chan struct{})}
	for id, f := range scripts {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			m.mu.Lock()
			m.n[id]++
			n := m.n[id]
			m.mu.Unlock()
			f(n, w, r)
		}))
		m.url[id], m.ids, m.srv = srv.URL, append(m.ids, id), append(m.srv, srv)
	}
	slices.Sort(m.ids)
	return m
}

func (m *ssgNet) count(id string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.n[id]
}

// hold keeps a request open until its agent drops it or the net closes.
func (m *ssgNet) hold(r *http.Request) {
	select {
	case <-r.Context().Done():
	case <-m.stop:
	case <-time.After(5 * time.Minute):
	}
}

func (m *ssgNet) close() {
	m.once.Do(func() { close(m.stop) })
	for _, s := range m.srv {
		s.Close()
	}
}

// layer mounts every route and the catalogue (default fake), then the root
// inserts (list items indented four spaces) and the top-level entries tail.
func (m *ssgNet) layer(inserts, tail string) string {
	var b strings.Builder
	b.WriteString("- insert:\n")
	for _, id := range m.ids {
		fmt.Fprintf(&b, "    - id: route-%s\n      name: llm.testkit-route\n      config: {id: %s, url: %q}\n", id, id, m.url[id])
	}
	b.WriteString("    - id: catalogue\n      name: llm.catalogue\n      config:\n        default: fake\n        entries:\n")
	for _, id := range m.ids {
		fmt.Fprintf(&b, "          - {id: %s, route: %s, model: scripted, wire: openai-chat, displayName: %s, contextWindow: 200000}\n", id, id, id)
	}
	return b.String() + inserts + tail
}

const ssgHeadlessTail = "- id: cli.headless\n  name: cli.headless\n  merge:\n    route: fake\n"

// ssgUntil polls ok every 100ms until it holds or within passes.
func ssgUntil(within time.Duration, ok func() bool) bool {
	for end := time.Now().Add(within); ; time.Sleep(100 * time.Millisecond) {
		if ok() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// ssgDecode is the records of typ in session id's log, decoded.
func ssgDecode[T any](ctx context.Context, dir, id, typ string) ([]T, error) {
	ps, err := ssgLog(ctx, dir, id, typ)
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(ps))
	for _, p := range ps {
		var v T
		if err := json.Unmarshal([]byte(p), &v); err != nil {
			return nil, fmt.Errorf("%s %s: %w", typ, p, err)
		}
		out = append(out, v)
	}
	return out, nil
}

// ssgToolEnv is the environment of a run whose scripts call back into dsh: no
// inherited endpoint or token or API key, and on Unix a short runtime
// directory, since the endpoint's socket path must stay under sun_path.
func ssgToolEnv() ([]string, error) {
	env := []string{tools.EnvEndpoint + "=", tools.EnvToken + "=", "ANTHROPIC_API_KEY=", "OPENAI_API_KEY="}
	if runtime.GOOS != "windows" {
		rt, err := os.MkdirTemp("", "dshssg-")
		if err != nil {
			return nil, err
		}
		ssgOuterT.Cleanup(func() { _ = os.RemoveAll(rt) })
		env = append(env, "XDG_RUNTIME_DIR="+rt)
	}
	return env, nil
}

// headless runs dsh headless on a new home with layer to completion and
// returns the root session id.
func (s *ssgState) headless(layer, wd string, env []string, prompt string) (string, string, *ssgProc, error) {
	bin, err := s.binary()
	if err != nil {
		return "", "", nil, err
	}
	dir := temphome.New(ssgOuterT).Root()
	temphome.Layer(ssgOuterT, dir, profile.Headless, layer)
	p, err := ssgStartIn(s.ctx, bin, dir, wd, env, prompt)
	if err != nil {
		return "", "", nil, err
	}
	s.procs = append(s.procs, p)
	select {
	case <-p.done:
	case <-time.After(3 * time.Minute):
		return "", dir, p, fmt.Errorf("dsh headless did not finish:\n%s", p.stderr)
	}
	run := ssgRunLine.FindStringSubmatch(p.stderr.String())
	if run == nil {
		return "", dir, p, fmt.Errorf("no run line (exit %d):\n%s", p.cmd.ProcessState.ExitCode(), p.stderr)
	}
	if c := p.cmd.ProcessState.ExitCode(); c != 0 {
		return run[1], dir, p, fmt.Errorf("dsh headless exited %d:\n%s", c, p.stderr)
	}
	return run[1], dir, p, nil
}

// ssgSubagentLayer is the subagent manager at maxDepth over net with the
// subagent control tools and the inserts (list items indented four spaces),
// all mounted in the tree: a child is composed from the tree, not from the
// root's preset.
func ssgSubagentLayer(m *ssgNet, maxDepth int, inserts string) string {
	return m.layer(fmt.Sprintf("    - id: subagents\n      name: subagent.manager\n      config: {maxDepth: %d}\n", maxDepth)+
		"    - id: subagent.tools\n      name: subagent.tools\n"+inserts, ssgHeadlessTail)
}

// rowSubagent1 (DH-E-SUBAGENT-1): the root spawns a reader that spawns a
// checker of its own (depth 2) and forks a second reader; each report reaches
// its creator and every run settles completed.
func (s *ssgState) rowSubagent1() error {
	nonce := strconv.FormatInt(time.Now().UnixNano()%1_000_000, 10)
	codeA, codeB := "alpha-"+nonce, "beta-"+nonce
	m := newSSGNet(map[string]ssgScript{
		"fake": func(n int, w http.ResponseWriter, _ *http.Request) {
			switch n {
			case 1:
				ssgSSE(w, ssgAnswer("ready"))
				return
			case 2:
				ssgSSE(w, ssgTool("d1", "subagent", map[string]any{"description": "read alpha", "prompt": "report the code in alpha.txt", "name": "reader", "provider": "kid", "wait": true}),
					ssgTool("f1", "subagent_fork", map[string]any{"description": "read beta", "prompt": "report the code in beta.txt", "name": "forker", "provider": "fkid", "wait": true}), ssgCalls)
				return
			}
			ssgSSE(w, ssgAnswer("both children reported"))
		},
		"kid": func(n int, w http.ResponseWriter, _ *http.Request) {
			if n == 1 {
				ssgSSE(w, ssgTool("g1", "subagent", map[string]any{"description": "check alpha", "prompt": "check alpha.txt exists", "name": "checker", "provider": "gkid", "wait": true}), ssgCalls)
				return
			}
			ssgSSE(w, ssgAnswer("the code is "+codeA))
		},
		"gkid": func(_ int, w http.ResponseWriter, _ *http.Request) { ssgSSE(w, ssgAnswer("alpha.txt exists")) },
		"fkid": func(_ int, w http.ResponseWriter, _ *http.Request) { ssgSSE(w, ssgAnswer("the code is "+codeB)) },
	})
	defer m.close()
	// The fork target reads the session service, which a preset child cannot
	// inject; it mounts in the tree with the inject the entry declares.
	layer := ssgSubagentLayer(m, 2, "    - id: tool.subagent\n      name: tool.subagent\n      config: {routes: [kid, gkid]}\n"+
		"    - id: subagent-fork\n      name: tool.subagent\n      inject: [session.core]\n      config: {instance: fork, fork: true, routes: [fkid]}\n")
	// A fork begins from its creator's completed turns: the first turn only
	// answers, the second, on the same session, delegates and forks.
	wd := ssgOuterT.TempDir()
	root, dir, _, err := s.headless(layer, wd, nil, "get ready")
	if err != nil {
		return err
	}
	if err := s.again(dir, wd, root, "delegate, nest and fork"); err != nil {
		return err
	}
	started, settled, err := ssgLedger(s.ctx, dir, root)
	if err != nil {
		return err
	}
	ssgOuterT.Logf("evidence: DH-E-SUBAGENT-1 root %s: started %+v; settled %+v", root, started, settled)
	// The root's ledger is its tree's: the reader and the fork it created, and
	// the checker the reader created.
	var reader, fork, checker *subagent.Started
	for i := range started {
		switch st := &started[i]; {
		case st.Kind == subagent.KindSpawn && st.Depth == 1 && st.Name == "reader" && string(st.Route) == "kid" && string(st.Creator) == root:
			reader = st
		case st.Kind == subagent.KindFork && st.Depth == 1 && st.Name == "forker" && string(st.Creator) == root:
			fork = st
		case st.Kind == subagent.KindSpawn && st.Depth == 2 && st.Name == "checker" && string(st.Route) == "gkid":
			checker = st
		}
	}
	if len(started) != 3 || reader == nil || fork == nil || checker == nil || checker.Creator != reader.Child {
		return fmt.Errorf("the root's ledger started %+v; want a depth-1 spawn reader on kid, a fork forker and a depth-2 checker the reader created", started)
	}
	if err := ssgAllCompleted(started, settled); err != nil {
		return err
	}
	if n := m.count("gkid"); n != 1 {
		return fmt.Errorf("the depth-2 route took %d requests; want 1", n)
	}
	return ssgLogHolds(s.ctx, dir, root, codeA, codeB)
}

// again runs dsh headless in wd on dir's session root with prompt to completion.
func (s *ssgState) again(dir, wd, root, prompt string) error {
	bin, err := s.binary()
	if err != nil {
		return err
	}
	p, err := ssgStartIn(s.ctx, bin, dir, wd, nil, "--session", root, prompt)
	if err != nil {
		return err
	}
	s.procs = append(s.procs, p)
	select {
	case <-p.done:
	case <-time.After(3 * time.Minute):
		return fmt.Errorf("dsh headless --session %s did not finish:\n%s", root, p.stderr)
	}
	if c := p.cmd.ProcessState.ExitCode(); c != 0 {
		return fmt.Errorf("dsh headless --session %s exited %d:\n%s", root, c, p.stderr)
	}
	return nil
}

func ssgAllCompleted(started []subagent.Started, settled []subagent.Settled) error {
	stops := map[string]subagent.StopReason{}
	for _, st := range settled {
		if _, dup := stops[string(st.Run)]; dup {
			return fmt.Errorf("run %s settled twice", st.Run)
		}
		stops[string(st.Run)] = st.Stop
	}
	for _, st := range started {
		if stops[string(st.Run)] != subagent.StopCompleted {
			return fmt.Errorf("run %s (%s) settled %q; want completed", st.Run, st.Name, stops[string(st.Run)])
		}
	}
	return nil
}

// ssgLogHolds checks that session id's log holds every text.
func ssgLogHolds(ctx context.Context, dir, id string, texts ...string) error {
	all, err := ssgLog(ctx, dir, id)
	if err != nil {
		return err
	}
	joined := strings.Join(all, "\n")
	for _, t := range texts {
		if !strings.Contains(joined, t) {
			return fmt.Errorf("the log of %s never holds %q", id, t)
		}
	}
	return nil
}

// rowSubagent2 (DH-E-SUBAGENT-2): run A stops a host with three running
// children politely (the SDK's shutdown request and end of input): every run
// settles before any resume and no process of the host's tree remains. Run B
// kills a host with children and resumes the root: every run ends interrupted
// by the host exit, none is continued, and no process remains.
func (s *ssgState) rowSubagent2() error {
	bin, err := s.binary()
	if err != nil {
		return err
	}
	running := make(chan struct{}, 8)
	var m *ssgNet
	m = newSSGNet(map[string]ssgScript{
		"fake": func(n int, w http.ResponseWriter, _ *http.Request) {
			switch n {
			case 1:
				var calls []string
				for _, c := range []string{"c1", "c2", "c3"} {
					calls = append(calls, ssgTool(c, "subagent", map[string]any{"description": c, "prompt": "work until stopped", "name": c, "provider": "kid"}))
				}
				ssgSSE(w, append(calls, ssgCalls)...)
			case 2:
				ssgSSE(w, ssgTool("s1", "testkit_sleep", map[string]any{}), ssgCalls)
			default:
				ssgSSE(w, ssgAnswer("stopped"))
			}
		},
		"kid": func(_ int, _ http.ResponseWriter, r *http.Request) { running <- struct{}{}; m.hold(r) },
	})
	defer m.close()
	dir := temphome.New(ssgOuterT).Root()
	temphome.Layer(ssgOuterT, dir, profile.SDK, m.layer("    - id: subagents\n      name: subagent.manager\n"+
		"    - id: tool.subagent\n      name: tool.subagent\n      config: {routes: [kid]}\n"+
		"    - id: subagent.tools\n      name: subagent.tools\n    - id: sleep\n      name: tools.testkit-sleep\n", ""))
	stderr := &testkit.Buffer{}
	h, err := sdk.Start(s.ctx, sdk.Options{Bin: bin, Home: dir, Dir: ssgOuterT.TempDir(), Stderr: stderr,
		ClientInfo: protocol.Implementation{Name: "ssg-e2e", Version: "1"}})
	if err != nil {
		return fmt.Errorf("sdk start: %v\n%s", err, stderr)
	}
	closed := false
	defer func() {
		if !closed {
			_ = h.Close(context.Background())
		}
	}()
	ses, err := h.Create(s.ctx, sdk.CreateOptions{Cwd: ssgOuterT.TempDir(), Model: &protocol.ModelRoute{Provider: "fake", Model: "scripted"}})
	if err != nil {
		return fmt.Errorf("create: %v\n%s", err, stderr)
	}
	if _, err := ses.Prompt(s.ctx, sdk.Input{Text: "start three children"}); err != nil {
		return fmt.Errorf("prompt: %v\n%s", err, stderr)
	}
	for kids, deadline := 0, time.After(2*time.Minute); kids < 3; kids++ {
		select {
		case <-running:
		case <-deadline:
			all, _ := ssgLog(s.ctx, dir, ses.ID)
			return fmt.Errorf("three children never ran (%d kid requests, %d root requests):\n%s\n%s", m.count("kid"), m.count("fake"), strings.Join(all, "\n"), stderr)
		}
	}
	if !ssgUntil(time.Minute, func() bool { return strings.Contains(stderr.String(), ssgSleepRunning) }) {
		return fmt.Errorf("the root never held in testkit_sleep:\n%s", stderr)
	}
	procs, err := ssgProcesses(s.ctx)
	if err != nil {
		return err
	}
	before := ssgTree(procs, h.Pid(), dir)
	ssgOuterT.Logf("evidence: DH-E-SUBAGENT-2 run A host pid %d tree before the stop: %+v", h.Pid(), before)
	closed = true
	if err := h.Close(s.ctx); err != nil {
		return fmt.Errorf("the polite stop: %v\n%s", err, stderr)
	}
	if e := h.Ending(); e.Rung != sdk.RungShutdown {
		return fmt.Errorf("the host left on rung %q (exit %d); want the shutdown request to stop it\n%s", e.Rung, e.ExitCode, stderr)
	}
	var left []ssgPS
	ssgUntil(10*time.Second, func() bool { left, err = ssgSurvivors(s.ctx, before, dir); return err == nil && len(left) == 0 })
	if err != nil || len(left) > 0 {
		return fmt.Errorf("run A: processes of the stopped host remain: %+v (%v)", left, err)
	}
	started, settled, err := ssgLedger(s.ctx, dir, ses.ID)
	if err != nil {
		return err
	}
	ssgOuterT.Logf("evidence: DH-E-SUBAGENT-2 run A before any resume: started %+v; settled %+v", started, settled)
	ended := map[string]bool{}
	for _, st := range settled {
		ended[string(st.Run)] = true
	}
	for _, st := range started {
		if !ended[string(st.Run)] {
			return fmt.Errorf("run A: run %s (%s) is unsettled after the polite stop", st.Run, st.Name)
		}
	}
	if len(started) != 3 || len(settled) != 3 {
		return fmt.Errorf("run A: %d started, %d settled; want three of each", len(started), len(settled))
	}
	// Run B: the kill, on a world of its own.
	b := &ssgState{ctx: s.ctx}
	defer func() {
		for _, p := range b.procs {
			p.kill()
		}
		if b.routes != nil {
			b.routes.close()
		}
	}()
	for _, step := range []func() error{
		func() error { return b.aHostWithTwoChildren("k1", "k2") }, b.hostKilled, b.noProcessOfTheKilledTree,
		b.restartAndResume, func() error { return b.bothChildrenEnded(string(subagent.StopInterrupted)) }, b.noRunContinued, b.noOrphanRemains,
	} {
		if err := step(); err != nil {
			return fmt.Errorf("run B: %w", err)
		}
	}
	return nil
}

// rowSubagent6 (DH-E-SUBAGENT-6): two members share the root's task board; m1
// claims the first task, m2 is refused the blocked second, the root interrupts
// m1, whose claim the board releases with a cause, and m3 reclaims the first
// task, completes it and then claims and completes the second.
func (s *ssgState) rowSubagent6() error {
	claimed := make(chan struct{})
	var once sync.Once
	var m *ssgNet
	upd := func(id, op string, rev int) string {
		return ssgTool(op+id, "team_task_update", map[string]any{"id": id, "op": op, "expected_revision": rev})
	}
	m = newSSGNet(map[string]ssgScript{
		"fake": func(n int, w http.ResponseWriter, _ *http.Request) {
			switch n {
			case 1:
				ssgSSE(w, ssgTool("t1", "team_task_create", map[string]any{"subject": "first"}), ssgCalls)
			case 2:
				ssgSSE(w, ssgTool("t2", "team_task_create", map[string]any{"subject": "second", "blocked_by": "1"}), ssgCalls)
			case 3:
				ssgSSE(w, ssgTool("m1", "subagent", map[string]any{"description": "member", "prompt": "claim work", "name": "m1", "provider": "m1"}),
					ssgTool("m2", "subagent", map[string]any{"description": "member", "prompt": "claim work", "name": "m2", "provider": "m2"}), ssgCalls)
			case 4:
				select {
				case <-claimed:
				case <-time.After(2 * time.Minute):
				}
				ssgSSE(w, ssgTool("i1", "interrupt_agent", map[string]any{"agent": "m1"}), ssgCalls)
			case 5:
				ssgSSE(w, ssgTool("m3", "subagent", map[string]any{"description": "member", "prompt": "claim work", "name": "m3", "provider": "m3", "wait": true}), ssgCalls)
			default:
				ssgSSE(w, ssgAnswer("the board is done"))
			}
		},
		"m1": func(n int, w http.ResponseWriter, r *http.Request) {
			if n == 1 {
				ssgSSE(w, upd("1", "claim", 1), ssgCalls)
				return
			}
			once.Do(func() { close(claimed) })
			m.hold(r)
		},
		"m2": func(n int, w http.ResponseWriter, _ *http.Request) {
			if n == 1 {
				ssgSSE(w, upd("2", "claim", 1), ssgCalls)
				return
			}
			ssgSSE(w, ssgAnswer("the second task is blocked"))
		},
		"m3": func(n int, w http.ResponseWriter, _ *http.Request) {
			script := []string{upd("1", "claim", 3), upd("1", "complete", 4), upd("2", "claim", 1), upd("2", "complete", 2)}
			if n <= len(script) {
				ssgSSE(w, script[n-1], ssgCalls)
				return
			}
			ssgSSE(w, ssgAnswer("both tasks are done"))
		},
	})
	defer m.close()
	layer := ssgSubagentLayer(m, 1, "    - id: team.board\n      name: team.board\n      config: {defaultEnabled: true}\n"+
		"    - id: team.tools\n      name: team.tools\n    - id: tool.subagent\n      name: tool.subagent\n      config: {routes: [m1, m2, m3]}\n")
	root, dir, _, err := s.headless(layer, "", nil, "share the board")
	if err != nil {
		return err
	}
	tasks, err := ssgDecode[team.Task](s.ctx, dir, root, team.TaskType.Name())
	if err != nil {
		return err
	}
	started, _, err := ssgLedger(s.ctx, dir, root)
	if err != nil {
		return err
	}
	ssgOuterT.Logf("evidence: DH-E-SUBAGENT-6 root %s: team/task %+v; members %+v", root, tasks, started)
	member := map[string]string{}
	for _, st := range started {
		member[st.Name] = string(st.Child)
	}
	return ssgBoard(tasks, member)
}

// ssgBoard checks the board's history: task 1 claimed by m1, released with a
// cause naming the owner's run, claimed by m3 and completed; task 2 never
// owned before task 1 completed, then claimed and completed by m3.
func ssgBoard(tasks []team.Task, member map[string]string) error {
	var one, two []string
	firstDone, secondOwned := -1, -1
	for i, k := range tasks {
		step := string(k.Status) + ":" + string(k.Owner)
		switch k.ID {
		case "1":
			if k.Status == team.StatusPending && k.Owner == "" && k.Cause != "" {
				step = "released:" + k.Cause
			}
			one = append(one, step)
			if k.Status == team.StatusCompleted && firstDone < 0 {
				firstDone = i
			}
		case "2":
			two = append(two, step)
			if k.Owner != "" && secondOwned < 0 {
				secondOwned = i
			}
		}
	}
	m1, m3 := member["m1"], member["m3"]
	if m1 == "" || m3 == "" || member["m2"] == "" {
		return fmt.Errorf("members %v; want m1, m2 and m3 started", member)
	}
	want := []string{"pending:", "in_progress:" + m1, "", "in_progress:" + m3, "completed:" + m3}
	if len(one) != len(want) || one[0] != want[0] || one[1] != want[1] || !strings.HasPrefix(one[2], "released:") ||
		!strings.Contains(one[2], "m1") || one[3] != want[3] || one[4] != want[4] {
		return fmt.Errorf("task 1 went %q; want pending, owned by m1 %s, released naming m1, owned by m3 %s, completed", one, m1, m3)
	}
	if secondOwned < 0 || secondOwned < firstDone || len(two) < 3 || two[len(two)-1] != "completed:"+m3 {
		return fmt.Errorf("task 2 went %q (owned at %d, task 1 done at %d); want no owner before task 1 completed, then m3 to complete it", two, secondOwned, firstDone)
	}
	return nil
}

// rowJobs3 (DH-E-JOBS-3): a schedule on the root comes due five times while no
// host runs; a restarted host delivers it once, the missed count carried.
func (s *ssgState) rowJobs3() error {
	bin, err := s.binary()
	if err != nil {
		return err
	}
	m := newSSGNet(map[string]ssgScript{"fake": func(n int, w http.ResponseWriter, _ *http.Request) {
		ssgSSE(w, ssgTool(fmt.Sprintf("s%d", n), "testkit_sleep", map[string]any{}), ssgCalls)
	}})
	defer m.close()
	dir := temphome.New(ssgOuterT).Root()
	temphome.Layer(ssgOuterT, dir, profile.Headless, m.layer("    - id: sleep\n      name: tools.testkit-sleep\n"+
		"    - id: schedule\n      name: jobs.schedule\n      config: {fire: true, wakeCap: 1000000000}\n", ssgHeadlessTail))
	start := func(prompt string) (*ssgProc, string, error) {
		p, err := ssgStartIn(s.ctx, bin, dir, "", nil, prompt)
		if err != nil {
			return nil, "", err
		}
		s.procs = append(s.procs, p)
		if !ssgUntil(2*time.Minute, func() bool { return strings.Contains(p.stderr.String(), ssgSleepRunning) }) {
			return p, "", fmt.Errorf("the host never held its root:\n%s", p.stderr)
		}
		run := ssgRunLine.FindStringSubmatch(p.stderr.String())
		if run == nil {
			return p, "", fmt.Errorf("no run line:\n%s", p.stderr)
		}
		return p, run[1], nil
	}
	a, root, err := start("hold")
	if err != nil {
		return err
	}
	a.kill()
	db, err := sqlite.Open(s.ctx, home.New(dir).DB())
	if err != nil {
		return err
	}
	defer func() { _ = db.Close(s.ctx) }()
	st, err := schedule.Open(s.ctx, db, schedule.DefaultConfig())
	if err != nil {
		return err
	}
	// Accepted five minutes ago, every minute: five occurrences fell due
	// while no host ran, and the next is close to a minute away.
	st.Now = func() time.Time { return time.Now().Add(-5*time.Minute - 5*time.Second) }
	sch, err := st.Create(s.ctx, schedule.Caller{Owner: "op"}, schedule.CreateRequest{Title: "ping", Prompt: "ping the build",
		Timing: schedule.Timing{Kind: schedule.KindEvery, Ms: time.Minute.Milliseconds()},
		Target: schedule.Target{Kind: schedule.TargetSession, Session: root}})
	if err != nil {
		return err
	}
	rows := func() (n, missed int, state string, err error) {
		err = db.ReadTx(s.ctx, func(tx *sql.Tx) error {
			return tx.QueryRowContext(s.ctx, `SELECT count(*), coalesce(max(missed), 0), coalesce(max(state), '') FROM schedule_deliveries WHERE schedule_id = ?`, sch.ID).Scan(&n, &missed, &state)
		})
		return
	}
	if n, _, _, err := rows(); err != nil || n != 0 {
		return fmt.Errorf("%d deliveries (%v) with no host running; want none", n, err)
	}
	if _, _, err := start("restart"); err != nil {
		return err
	}
	var n, missed int
	var state string
	ssgUntil(time.Minute, func() bool { n, missed, state, err = rows(); return err == nil && n > 0 })
	if err != nil || n != 1 {
		return fmt.Errorf("the restarted host made %d deliveries (%v); want one", n, err)
	}
	time.Sleep(5 * time.Second)
	n2, _, _, err := rows()
	ssgOuterT.Logf("evidence: DH-E-JOBS-3 schedule %s on root %s: %d delivery (state %s, missed %d); %d after 5s", sch.ID, root, n, state, missed, n2)
	if err != nil || n2 != 1 {
		return fmt.Errorf("%d deliveries 5s after the catch-up (%v); want still one", n2, err)
	}
	if missed < 3 {
		return fmt.Errorf("the catch-up delivery carries missed %d; want the occurrences that fell due while down (at least 3)", missed)
	}
	return nil
}

// rowJobs4 (DH-E-JOBS-4): a goal of at most two rounds runs round 1 and round
// 2 as their own goal-sourced turns, then blocks with round-limit; no turn is
// left open.
func (s *ssgState) rowJobs4() error {
	bin, err := s.binary()
	if err != nil {
		return err
	}
	m := newSSGNet(map[string]ssgScript{"fake": func(n int, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			ssgSSE(w, ssgTool("g1", "create_goal", map[string]any{"objective": "make the checks pass", "max_goal_rounds": 2}), ssgCalls)
			return
		}
		ssgSSE(w, ssgAnswer(fmt.Sprintf("worked on the goal (request %d)", n)))
	}})
	defer m.close()
	dir := temphome.New(ssgOuterT).Root()
	temphome.Layer(ssgOuterT, dir, profile.SDK, m.layer("    - id: goal\n      name: jobs.goal\n    - id: goal.tools\n      name: tool.goal\n"+
		"    - id: goal.rounds\n      name: jobs.goal-rounds\n", ""))
	stderr := &testkit.Buffer{}
	h, err := sdk.Start(s.ctx, sdk.Options{Bin: bin, Home: dir, Dir: ssgOuterT.TempDir(), Stderr: stderr,
		ClientInfo: protocol.Implementation{Name: "ssg-e2e", Version: "1"}})
	if err != nil {
		return fmt.Errorf("sdk start: %v\n%s", err, stderr)
	}
	defer func() { _ = h.Close(context.Background()) }()
	ses, err := h.Create(s.ctx, sdk.CreateOptions{Cwd: ssgOuterT.TempDir(), Model: &protocol.ModelRoute{Provider: "fake", Model: "scripted"}})
	if err != nil {
		return fmt.Errorf("create: %v\n%s", err, stderr)
	}
	if _, err := ses.Prompt(s.ctx, sdk.Input{Text: "create the goal"}); err != nil {
		return fmt.Errorf("prompt: %v\n%s", err, stderr)
	}
	var changes []goal.Change
	ssgUntil(2*time.Minute, func() bool {
		changes, err = ssgDecode[goal.Change](s.ctx, dir, ses.ID, goal.ChangeType())
		return err == nil && len(changes) > 0 && changes[len(changes)-1].Phase != goal.PhaseActive
	})
	if err != nil {
		return err
	}
	msgs, err := ssgLog(s.ctx, dir, ses.ID, "user/message")
	if err != nil {
		return err
	}
	var rounds []int
	producer := regexp.MustCompile(`"goal:[^":]+:\d+:(\d+)"`)
	for _, p := range msgs {
		if mm := producer.FindStringSubmatch(p); mm != nil {
			n, _ := strconv.Atoi(mm[1])
			rounds = append(rounds, n)
		}
	}
	turns, err := ssgLog(s.ctx, dir, ses.ID, "turn/start", "turn/end")
	if err != nil {
		return err
	}
	ssgOuterT.Logf("evidence: DH-E-JOBS-4 session %s: rounds %v; goal changes %+v; %d turn records", ses.ID, rounds, changes, len(turns))
	if len(changes) == 0 {
		return errors.New("no goal/change was recorded")
	}
	last := changes[len(changes)-1]
	if last.Phase != goal.PhaseBlocked || last.Blocked == nil || last.Blocked.Code != goal.BlockRoundLimit {
		return fmt.Errorf("the goal ended %s %+v; want blocked{%s}", last.Phase, last.Blocked, goal.BlockRoundLimit)
	}
	if !slices.Equal(rounds, []int{1, 2}) {
		return fmt.Errorf("goal-sourced messages carry rounds %v; want [1 2]", rounds)
	}
	if len(turns)%2 != 0 {
		return fmt.Errorf("%d turn/start and turn/end records; a turn is left open", len(turns))
	}
	return nil
}

// rowPTC1 (DH-E-PTC-1): one workflow call runs a script that starts three
// members through `dsh tool call workflow_agent`; the log holds the run start,
// each member's start and completed end, and the run's completed end with a
// complete cleanup.
func (s *ssgState) rowPTC1() error {
	bin, err := s.binary()
	if err != nil {
		return err
	}
	q, interp, script := func(v string) string { return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'" }, "bash", ""
	if runtime.GOOS == "windows" {
		q, interp = func(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }, "pwsh"
	}
	for i := 1; i <= 3; i++ {
		if interp == "pwsh" {
			script += fmt.Sprintf("& %s tool call workflow_agent --arg prompt=member-%d\nif ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }\n", q(bin), i)
		} else {
			script += fmt.Sprintf("%s tool call workflow_agent --arg prompt=member-%d || exit $?\n", q(bin), i)
		}
	}
	m := newSSGNet(map[string]ssgScript{"fake": func(n int, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			ssgSSE(w, ssgTool("w1", "workflow", map[string]any{"meta": map[string]string{"name": "three-members", "description": "three members in turn"},
				"script": script, "interpreter": interp}), ssgCalls)
			return
		}
		ssgSSE(w, ssgAnswer("member done"))
	}})
	defer m.close()
	env, err := ssgToolEnv()
	if err != nil {
		return err
	}
	layer := m.layer("    - id: subagents\n      name: subagent.manager\n    - id: workflow.engine\n      name: workflow.engine\n"+
		"    - id: workflow.agent\n      name: workflow.agent\n    - id: workflow.tools\n      name: workflow.tools\n",
		ssgHeadlessTail+"- id: sandbox.policy\n  merge:\n    defaultMode: danger-full-access\n")
	root, dir, _, err := s.headless(layer, "", env, "run the workflow")
	if err != nil {
		return err
	}
	runs, err := ssgDecode[workflow.RunStart](s.ctx, dir, root, workflow.RunStartType.Name())
	if err != nil {
		return err
	}
	starts, err := ssgDecode[workflow.MemberStart](s.ctx, dir, root, workflow.MemberStartType.Name())
	if err != nil {
		return err
	}
	ends, err := ssgDecode[workflow.MemberEnd](s.ctx, dir, root, workflow.MemberEndType.Name())
	if err != nil {
		return err
	}
	runEnds, err := ssgDecode[workflow.RunEnd](s.ctx, dir, root, workflow.RunEndType.Name())
	if err != nil {
		return err
	}
	ssgOuterT.Logf("evidence: DH-E-PTC-1 root %s: run starts %+v; members %+v; ends %+v; run ends %+v", root, runs, starts, ends, runEnds)
	if len(runs) != 1 || len(runEnds) != 1 || runEnds[0].RunID != runs[0].RunID {
		return fmt.Errorf("%d run starts and %d run ends; want one run", len(runs), len(runEnds))
	}
	if len(starts) != 3 || len(ends) != 3 {
		return fmt.Errorf("%d member starts and %d ends; want three of each", len(starts), len(ends))
	}
	for i, e := range ends {
		if e.Member.Outcome != workflow.MemberCompleted || e.Member.Seq != starts[i].Member.Seq || e.RunID != runs[0].RunID {
			return fmt.Errorf("member end %+v; want member %d completed in run %s", e, starts[i].Member.Seq, runs[0].RunID)
		}
	}
	if e := runEnds[0]; e.Stop != workflow.StopCompleted || e.Cleanup.State != workflow.CleanupComplete || e.AgentsStarted != 3 || e.ExitCode != 0 {
		return fmt.Errorf("run end %+v; want completed, exit 0, three agents and a complete cleanup", e)
	}
	return nil
}

// rowPTC5 (DH-E-PTC-5): with program.mode one shell call loops over twelve
// files with `dsh tool call read`, each read a nested call and result under
// that call, and counts the marked ones; without it the same script makes no
// nested call.
func (s *ssgState) rowPTC5() error {
	bin, err := s.binary()
	if err != nil {
		return err
	}
	shell := "bash"
	script := "n=0; for f in f*.txt; do dsh tool call read --arg file_path=$f --text | grep -q PTCMARK && n=$((n+1)); done; echo count=$n"
	if runtime.GOOS == "windows" {
		shell = "pwsh"
		script = "$n = 0; foreach ($f in Get-ChildItem f*.txt) { if ((dsh tool call read --arg file_path=$($f.Name) --text) -match 'PTCMARK') { $n++ } }; \"count=$n\""
	}
	pathDir := ssgOuterT.TempDir()
	exe := "dsh"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if b, err := os.ReadFile(bin); err != nil {
		return err
	} else if err := os.WriteFile(filepath.Join(pathDir, exe), b, 0o755); err != nil {
		return err
	}
	for _, mounted := range []bool{true, false} {
		wd := ssgOuterT.TempDir()
		for i := 1; i <= 12; i++ {
			text := fmt.Sprintf("file %d\n", i)
			if i%3 == 0 {
				text += "PTCMARK\n"
			}
			if err := os.WriteFile(filepath.Join(wd, fmt.Sprintf("f%02d.txt", i)), []byte(text), 0o600); err != nil {
				return err
			}
		}
		m := newSSGNet(map[string]ssgScript{"fake": func(n int, w http.ResponseWriter, _ *http.Request) {
			if n == 1 {
				ssgSSE(w, ssgTool("sh1", shell, map[string]any{"command": script}), ssgCalls)
				return
			}
			ssgSSE(w, ssgAnswer("counted"))
		}})
		children := "      fs.tools: {}\n      shellexec.tools: {}\n"
		if mounted {
			children += "      program.mode: {}\n"
		}
		layer := m.layer("    - id: sandbox.local\n      name: sandbox.local\n      config:\n        canaryDir: "+strconv.Quote(ssgOuterT.TempDir())+"\n"+
			"    - id: shells\n      name: shellexec.testkit-shells\n    - id: shellexec.tools\n      name: shellexec.tools\n",
			ssgHeadlessTail+"- id: sandbox.policy\n  merge:\n    defaultMode: danger-full-access\n- id: preset.standard\n  name: agent.preset\n  merge:\n    children:\n"+children)
		env, err := ssgToolEnv()
		if err != nil {
			m.close()
			return err
		}
		env = append(env, "PATH="+pathDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		root, dir, _, err := s.headless(layer, wd, env, "count the marked files")
		m.close()
		if err != nil {
			return err
		}
		calls, err := ssgDecode[tools.NestedCall](s.ctx, dir, root, tools.NestedCallType.Name())
		if err != nil {
			return err
		}
		results, err := ssgDecode[tools.NestedResult](s.ctx, dir, root, tools.NestedResultType.Name())
		if err != nil {
			return err
		}
		out, err := ssgLog(s.ctx, dir, root, "tool/result")
		if err != nil {
			return err
		}
		counted := strings.Contains(strings.Join(out, "\n"), "count=4")
		ssgOuterT.Logf("evidence: DH-E-PTC-5 mounted=%v root %s: %d nested calls, %d nested results, count=4 in the shell result: %v", mounted, root, len(calls), len(results), counted)
		if !mounted {
			if len(calls)+len(results) > 0 || counted {
				return fmt.Errorf("without program.mode the script made %d nested calls (counted %v); want none", len(calls), counted)
			}
			continue
		}
		if len(calls) != 12 || len(results) != 12 || !counted {
			return fmt.Errorf("with program.mode: %d nested calls, %d results, counted %v; want 12, 12 and count=4", len(calls), len(results), counted)
		}
		for i, c := range calls {
			if c.Name != "read" || c.Parent != calls[0].Parent || results[i].CallID != c.CallID || results[i].IsError {
				return fmt.Errorf("nested call %d %+v / result %+v; want twelve reads under one shell call, each answered", i, c, results[i])
			}
		}
	}
	return nil
}

// ssgRows are the delegation rows and their stand-in executions.
var ssgRows = []struct {
	row string
	run func(*ssgState) error
}{
	{"DH-E-PTC-5", (*ssgState).rowPTC5},
	{"DH-E-JOBS-3", (*ssgState).rowJobs3},
	{"DH-E-JOBS-4", (*ssgState).rowJobs4},
	{"DH-E-SUBAGENT-1", (*ssgState).rowSubagent1},
	{"DH-E-SUBAGENT-2", (*ssgState).rowSubagent2},
	{"DH-E-SUBAGENT-6", (*ssgState).rowSubagent6},
	{"DH-E-PTC-1", (*ssgState).rowPTC1},
}

// standIn records each row pass only when its runner is wired and its own
// behaviour holds on the testhook dsh.
func (s *ssgState) standIn() {
	for _, r := range ssgRows {
		err := ssgWiring(r.row)
		if err == nil {
			err = r.run(s)
		}
		if err != nil {
			s.records[r.row] = "fail"
			s.notes = append(s.notes, r.row+": "+err.Error())
			continue
		}
		s.records[r.row] = ssgPass
	}
}

func (s *ssgState) delegationRowsRun() error {
	if s.live {
		var rows []string
		for _, r := range ssgRows {
			rows = append(rows, r.row)
		}
		return s.runLive(rows)
	}
	s.standIn()
	return nil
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
	return s.browserStandIn(rows)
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

func (s *ssgState) browserStandIn(rows []string) error { for _, r := range rows { s.records[r] = "fail" }; return nil }


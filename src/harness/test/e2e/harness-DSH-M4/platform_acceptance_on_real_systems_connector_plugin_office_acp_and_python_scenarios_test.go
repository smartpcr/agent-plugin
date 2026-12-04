//go:build e2e

package e2e

// Stage 7.4 (DH-S-39 steps 39.16-39.20): the connector, plugin, Office, ACP and
// Python wheel rows. Live mode (the scenario's operator inputs are set)
// preflights the service and runs the impl's row runners in a child
// `go test -tags scenario`, recording each row from DSH_SCENARIO_REPORT. Stand-in
// mode proves the wiring, that the rows are required-fail (never skip) without
// inputs, and the product behaviour each row stands on against a local stand-in.

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/office/soffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/release/pywheel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakesoffice"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

const (
	cpoScenariosPkg = "./internal/testkit/scenarios/"
	cpoVersion      = "v0.4.0-rc.1"
	cpoStandInPass  = "pass (stand-in: "
)

// cpoRunners maps each row to its runner in the impl's scenario package.
var cpoRunners = map[string]string{
	"DH-E-CONNECT-1": "TestRealStdioServersSurviveKillAndEdit",
	"DH-E-CONNECT-5": "TestFetchBypassesProxyAndRefusesPrivate",
	"DH-E-CONNECT-6": "TestVendorSearchAndNoToolWithoutKey",
	"DH-E-CONNECT-7": "TestBrowserServerThroughAgentHandle",
	"DH-E-EXT-1":     "TestPluginFromLocalDirectory",
	"DH-E-EXT-2":     "TestPluginFaultsSpareHost",
	"DH-E-EXT-4":     "TestMCPPluginDirectory",
	"DH-E-MEDIA-1":   "TestOfficeDocumentsOnLinux",
	"DH-E-MEDIA-2":   "TestOfficeDocumentsOnWindows",
	"DH-E-MEDIA-3":   "TestOfficeTimeoutAndCancel",
	"DH-E-SDK-3":     "TestACPClientMCPAndExtraDirectoryThenResume",
	"DH-E-ACPSDK-1":  "TestIndependentACPClientDrivesBinary",
	"DH-E-PYSDK-1":   "TestInstalledWheelDrivesApprovalCancelResume",
	"DH-E-PYSDK-2":   "TestInstallersChooseAndVerifyWheel",
	"DH-E-PYSDK-3":   "TestKilledHostAndClientLeaveHonestSession",
}

// cpoService describes one acceptance scenario's backing service.
type cpoService struct {
	name   string
	rows   []string
	units  []string // the impl's unit tests for the scenario's helpers
	liveOn []string // any of these set means the operator provided the service
	onOS   map[string][]string
}

var cpoServices = map[string]cpoService{
	"mcp": {name: "mcp-servers",
		rows:   []string{"DH-E-CONNECT-1", "DH-E-CONNECT-5", "DH-E-CONNECT-6", "DH-E-CONNECT-7", "DH-E-EXT-1", "DH-E-EXT-2", "DH-E-EXT-4"},
		units:  []string{"TestConnectKeyEnvHidesAmbientKey", "TestConnectDecodeReadsToolResultText", "TestConnectPendingSkipsEarlierAndDecided"},
		liveOn: []string{"DSH_SCENARIO_CONNECT_ROUTE", "DSH_SCENARIO_EXT_LAYER"}},
	"office": {name: "libreoffice",
		rows:   []string{"DH-E-MEDIA-1", "DH-E-MEDIA-2", "DH-E-MEDIA-3"},
		liveOn: []string{"DSH_SCENARIO_MEDIA_LAYER"},
		onOS:   map[string][]string{"linux": {"DH-E-MEDIA-1", "DH-E-MEDIA-3"}, "windows": {"DH-E-MEDIA-2", "DH-E-MEDIA-3"}}},
	"wheel": {name: "clean-vm",
		rows:   []string{"DH-E-PYSDK-1", "DH-E-PYSDK-2", "DH-E-PYSDK-3"},
		units:  []string{"TestPysdkReadinessNeedsRunningChild", "TestPysdkBoundsAndReapsDriver", "TestPysdkTeardownRunsInScenarioLifecycle"},
		liveOn: []string{"DSH_SCENARIO_PYSDK_RELEASE"}},
	"acp": {name: "acp-client",
		rows:   []string{"DH-E-SDK-3", "DH-E-ACPSDK-1"},
		units:  []string{"TestACPActiveNeedsAgentUpdate"},
		liveOn: []string{"DSH_SCENARIO_ACP_LAYER", "DSH_SCENARIO_ACPSDK1_CLIENT"}},
}

var (
	cpoTmp     string
	cpoDshOnce sync.Once
	cpoDsh     string
	cpoDshErr  error
)

func cpoHarnessDir() string { d, _ := filepath.Abs(filepath.Join("..", "..", "..")); return d }

func cpoExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func cpoPython() string {
	if runtime.GOOS == "windows" {
		return "python"
	}
	return "python3"
}

// cpoGoBuild builds pkg (relative to src/harness) into dir.
func cpoGoBuild(pkg, out string, extra ...string) error {
	args := append([]string{"build", "-trimpath", "-o", out}, extra...)
	cmd := exec.Command("go", append(args, pkg)...)
	cmd.Dir = cpoHarnessDir()
	cmd.Env = append(cpoChildEnv(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build %s: %v\n%s", pkg, err, out)
	}
	return nil
}

func cpoBuildDsh() (string, error) {
	cpoDshOnce.Do(func() {
		cpoDsh = filepath.Join(cpoTmp, "bin", cpoExe("dsh"))
		cpoDshErr = cpoGoBuild("./cmd/dsh", cpoDsh, "-ldflags", "-s -w -X main.version="+cpoVersion)
	})
	return cpoDsh, cpoDshErr
}

// cpoChildEnv is the environment for child processes without the knobs that
// would change what the child go test builds or requires.
func cpoChildEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "GOFLAGS", "GOOS", "GOARCH", "DSH_REQUIRE_SCENARIOS", "DSH_SCENARIO_REPORT", "DSH_BIN":
			continue
		}
		env = append(env, kv)
	}
	return env
}

// cpoStripInputs removes every operator input so the runners see none.
func cpoStripInputs(env []string) []string {
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "DSH_SCENARIO_") || strings.HasPrefix(k, "DSH_CLEAN_VM_") || k == "DSH_OWNER_RUNTIME_KEY" {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// cpoGoTest runs tests of the impl's scenario package; it returns the report rows.
func cpoGoTest(env []string, tests []string, required []string) ([]scenario.Row, string, error) {
	dsh, err := cpoBuildDsh()
	if err != nil {
		return nil, "", err
	}
	report := filepath.Join(cpoTmp, fmt.Sprintf("report-%d.jsonl", time.Now().UnixNano()))
	cmd := exec.Command("go", "test", "-tags", "scenario", "-count=1", "-timeout", "4h", "-run", "^("+strings.Join(tests, "|")+")$", cpoScenariosPkg)
	cmd.Dir = cpoHarnessDir()
	cmd.Env = append(env, "DSH_BIN="+dsh, "DSH_SCENARIO_REPORT="+report, "DSH_REQUIRE_SCENARIOS="+strings.Join(required, ","))
	out, runErr := cmd.CombinedOutput()
	var rows []scenario.Row
	if f, err := os.Open(report); err == nil {
		rows, err = scenario.ReadReport(f)
		f.Close()
		if err != nil {
			return nil, string(out), err
		}
	}
	return rows, string(out), runErr
}

// cpoWiring checks the //dsh:scenario directive above each row's runner and
// the row's entry under DH-S-39 in the acceptance index.
func cpoWiring(rows []string) error {
	idx, err := os.ReadFile(filepath.Join(cpoHarnessDir(), "..", "..", "test", "harness", "acceptance-index.yaml"))
	if err != nil {
		return err
	}
	text := strings.ReplaceAll(string(idx), "\r\n", "\n")
	start := strings.Index(text, "\n  DH-S-39:\n")
	if start < 0 {
		return fmt.Errorf("acceptance index has no DH-S-39 section")
	}
	section := text[start+1:]
	if end := regexp.MustCompile(`\n  DH-S-\d+:`).FindStringIndex(section[1:]); end != nil {
		section = section[:end[0]+1]
	}
	var src strings.Builder
	files, _ := filepath.Glob(filepath.Join(cpoHarnessDir(), "internal", "testkit", "scenarios", "*_scenario_test.go"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		src.WriteString(strings.ReplaceAll(string(b), "\r\n", "\n"))
	}
	for _, row := range rows {
		want := "//dsh:scenario " + row + "\nfunc " + cpoRunners[row] + "(t *testing.T) {"
		if !strings.Contains(src.String(), want) {
			return fmt.Errorf("%s: no %q in the scenario package", row, want)
		}
		if !strings.Contains(section, "    - id: "+row+"\n") {
			return fmt.Errorf("%s is not indexed under DH-S-39", row)
		}
	}
	return nil
}

type cpoState struct {
	svc     cpoService
	live    bool
	results map[string]string
	pids    []int    // stand-in soffice processes
	record  string   // wheel record file
	wheels  []string // wheel paths the record must list
}

func (s *cpoState) use(key string) {
	s.svc = cpoServices[key]
	s.results = map[string]string{}
	for _, k := range s.svc.liveOn {
		s.live = s.live || os.Getenv(k) != ""
	}
}

func (s *cpoState) failAll(why string) {
	for _, r := range s.svc.rows {
		s.results[r] = "fail (" + why + ")"
	}
}

// ---- Givens: preflight (live) or stand-in (no operator inputs) ----

func (s *cpoState) mcpAndPlugin(ctx context.Context) error {
	s.use("mcp")
	if s.live {
		if _, err := exec.LookPath(cpoPython()); err != nil {
			s.failAll("preflight: python-runtime: " + err.Error())
			return nil
		}
		var in struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		}
		if raw := os.Getenv("DSH_SCENARIO_EXT4_MCP"); raw != "" {
			if err := json.Unmarshal([]byte(raw), &in); err != nil || in.Command == "" {
				s.failAll("preflight: mcp-servers: DSH_SCENARIO_EXT4_MCP has no command")
				return nil
			}
			if n, err := cpoFleetTools(ctx, append([]string{in.Command}, in.Args...)); err != nil || n == 0 {
				s.failAll(fmt.Sprintf("preflight: mcp-servers: %d tools, %v", n, err))
			}
		}
		return nil
	}
	stub := filepath.Join(cpoTmp, "bin", cpoExe("stub-mcp"))
	if err := cpoGoBuild(stubmcp.Package, stub); err != nil {
		return err
	}
	if n, err := cpoFleetTools(ctx, []string{stub}); err != nil || n == 0 {
		return fmt.Errorf("stand-in MCP server listed %d tools: %v", n, err)
	}
	return cpoPluginStandIn()
}

// cpoFleetTools starts argv as a stdio MCP server in the product fleet, lists
// its tools, calls echo when offered, and closes it.
func cpoFleetTools(ctx context.Context, argv []string) (int, error) {
	f := fleet.New(fleet.Options{Version: "e2e"})
	defer f.Close(context.Background())
	c, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := f.Add(c, fleet.Entry{Name: "probe", Argv: argv, Launch: sandbox.Trusted("e2e: operator or stand-in MCP server")}); err != nil {
		return 0, err
	}
	if st, _ := f.Status("probe"); st.State != fleet.Connected {
		return 0, fmt.Errorf("state %s", st.State)
	}
	tools := f.Tools("probe")
	for _, t := range tools {
		if t.Name == "echo" {
			r, err := f.Call(c, "probe", "echo", json.RawMessage(`{"text":"stage 7.4"}`))
			if err != nil || r.IsError || len(r.Blocks) == 0 || r.Blocks[0].Text != "stage 7.4" {
				return 0, fmt.Errorf("echo = %+v, %v", r, err)
			}
		}
	}
	return len(tools), nil
}

// cpoPluginStandIn lays out the impl's own test plugin (extPluginPy), checks
// `dsh plugin inspect` and the digest refusal of `dsh plugin add`, then speaks
// the plugin protocol to it: initialize, tools/list, a call, and a crash.
func cpoPluginStandIn() error {
	src, err := os.ReadFile(filepath.Join(cpoHarnessDir(), "internal", "testkit", "scenarios", "ext_plugin_scenario_test.go"))
	if err != nil {
		return err
	}
	m := regexp.MustCompile("(?s)const extPluginPy = `(.*?)`").FindSubmatch(src)
	if m == nil {
		return fmt.Errorf("the test plugin extPluginPy is gone from ext_plugin_scenario_test.go")
	}
	dir, ctl := filepath.Join(cpoTmp, "plugin", "ext1"), filepath.Join(cpoTmp, "plugin", "ext1.mode")
	manifest, _ := json.Marshal(map[string]any{"manifest": 1, "name": "ext1", "version": "1.0.0", "protocol": "plugin", "protocolVersions": []int{1},
		"run": map[string]any{"command": cpoPython(), "args": []string{"plugin.py", "ext1", ctl}}, "capabilities": []map[string]any{{"name": "tools.offer", "reason": "e2e"}}})
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for p, b := range map[string][]byte{filepath.Join(dir, "plugin.py"): m[1], filepath.Join(dir, "dsh-plugin.json"): manifest, ctl: nil} {
		if err := os.WriteFile(p, b, 0o644); err != nil {
			return err
		}
	}
	dsh, err := cpoBuildDsh()
	if err != nil {
		return err
	}
	home := filepath.Join(cpoTmp, "plugin-home")
	out, err := exec.Command(dsh, "--home", home, "plugin", "inspect", dir).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "ext1 1.0.0 (plugin)") || !strings.Contains(string(out), "requests tools.offer") {
		return fmt.Errorf("dsh plugin inspect: %v\n%s", err, out)
	}
	digest := regexp.MustCompile(`digest (sha256:[0-9a-f]{64})`).FindStringSubmatch(string(out))
	if digest == nil {
		return fmt.Errorf("dsh plugin inspect printed no digest:\n%s", out)
	}
	bad := "sha256:" + strings.Repeat("0", 64)
	out, err = exec.Command(dsh, "--home", home, "plugin", "add", "--profile", "headless", "--digest", bad, dir).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "it is now "+digest[1]) {
		return fmt.Errorf("dsh plugin add with a stale digest was not refused: %v\n%s", err, out)
	}
	return cpoDrivePlugin(dir, ctl)
}

func cpoDrivePlugin(dir, ctl string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, cpoPython(), "plugin.py", "ext1", ctl)
	cmd.Dir = dir
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		return err
	}
	rd := bufio.NewReader(stdout)
	call := func(id int, method string, params any) (map[string]any, error) {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		if _, err := stdin.Write(append(b, '\n')); err != nil {
			return nil, err
		}
		line, err := rd.ReadBytes('\n')
		if err != nil {
			return nil, fmt.Errorf("%s: %w", method, err)
		}
		var r map[string]any
		return r, json.Unmarshal(line, &r)
	}
	r, err := call(1, "initialize", map[string]any{"protocolVersion": 1, "stateDir": dir})
	if err != nil || fmt.Sprint(r["result"]) != "map[name:ext1 protocolVersion:1 version:1.0.0]" {
		return fmt.Errorf("plugin initialize = %v, %v", r, err)
	}
	r, err = call(2, "tools/list", map[string]any{})
	if err != nil || strings.Count(fmt.Sprint(r["result"]), "name:") != 3 {
		return fmt.Errorf("plugin tools/list = %v, %v", r, err)
	}
	r, err = call(3, "tools/call", map[string]any{"name": "greet", "arguments": map[string]any{}})
	if err != nil || !strings.Contains(fmt.Sprint(r["result"]), "greeting from ext1") {
		return fmt.Errorf("plugin greet = %v, %v", r, err)
	}
	// EXT-2's crash fault: the plugin dies, the host (this process) does not.
	if err := os.WriteFile(ctl, []byte("crash"), 0o644); err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}})
	_, _ = stdin.Write(append(b, '\n'))
	err = cmd.Wait()
	if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 3 {
		return fmt.Errorf("crash-mode plugin exit = %v, want exit status 3", err)
	}
	return nil
}

func (s *cpoState) libreOffice(ctx context.Context) error {
	s.use("office")
	if s.live {
		path := "soffice"
		if runtime.GOOS == "windows" && os.Getenv("DSH_SCENARIO_MEDIA2_SOFFICE") != "" {
			path = os.Getenv("DSH_SCENARIO_MEDIA2_SOFFICE")
		}
		out, err := exec.Command(path, "--version").CombinedOutput()
		v := regexp.MustCompile(`LibreOffice (\d+)\.`).FindStringSubmatch(string(out))
		if err != nil || v == nil {
			s.failAll(fmt.Sprintf("preflight: libreoffice: %s --version: %v %s", path, err, out))
		} else if major, _ := strconv.Atoi(v[1]); major < 7 {
			s.failAll("preflight: libreoffice: " + strings.TrimSpace(string(out)) + " is below the minimum 7.0")
		}
		return nil
	}
	fake := filepath.Join(cpoTmp, "bin", cpoExe("soffice"))
	if err := cpoGoBuild(fakesoffice.Package, fake); err != nil {
		return err
	}
	in := filepath.Join(cpoTmp, "office", "in.docx")
	if err := os.MkdirAll(filepath.Dir(in), 0o755); err != nil {
		return err
	}
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, _ := zw.Create("word/document.xml")
	_, _ = w.Write([]byte("<w:document/>"))
	_ = zw.Close()
	if err := os.WriteFile(in, b.Bytes(), 0o600); err != nil {
		return err
	}
	// MEDIA-1/2: probe and convert; MEDIA-3: a hung soffice is killed at the timeout.
	for i, fo := range []fakesoffice.Options{{}, {Sleep: time.Minute}} {
		fo.Record = filepath.Join(cpoTmp, "office", fmt.Sprintf("record-%d", i))
		e, err := soffice.New(soffice.Options{
			Config: soffice.Config{Path: fake}, Env: subprocess.Env(append(os.Environ(), fo.Env()...)), Locations: []string{},
			Home: filepath.Join(cpoTmp, "office", fmt.Sprintf("home-%d", i)), Timeout: 5 * time.Second,
			Plan: soffice.SandboxPlanner(&sandboxtest.Resolver{UnconfinedKinds: []string{soffice.HelperKind}}, nil, soffice.ConfinementOff),
		})
		if err != nil {
			return err
		}
		st := e.Probe(ctx)
		if st.State != office.StateAvailable || st.Engine.Version != "24.2.0" {
			e.Close()
			return fmt.Errorf("probe = %+v, want the stand-in available at 24.2.0 (minimum %s)", st, soffice.DefaultMinVersion)
		}
		out := filepath.Join(cpoTmp, "office", fmt.Sprintf("out-%d.pdf", i))
		start := time.Now()
		err = e.ToPDF(ctx, in, out)
		e.Close()
		if fo.Sleep == 0 {
			if got, rerr := os.ReadFile(out); err != nil || rerr != nil || string(got) != fakesoffice.PDF {
				return fmt.Errorf("ToPDF = %v; output %q %v", err, got, rerr)
			}
		} else if err == nil || time.Since(start) > 45*time.Second {
			return fmt.Errorf("a hung soffice was not stopped at the timeout: %v after %s", err, time.Since(start))
		}
		data, _ := os.ReadFile(fo.Record)
		for _, m := range regexp.MustCompile(`(?m)^start (\d+)`).FindAllStringSubmatch(string(data), -1) {
			pid, _ := strconv.Atoi(m[1])
			s.pids = append(s.pids, pid)
		}
	}
	if len(s.pids) < 4 {
		return fmt.Errorf("the stand-in recorded %d soffice starts, want probe and run for both engines", len(s.pids))
	}
	return nil
}

func (s *cpoState) wheelOnRelease() error {
	s.use("wheel")
	if s.live {
		for _, p := range []string{"gh", "ssh", "scp"} {
			if _, err := exec.LookPath(p); err != nil {
				s.failAll("preflight: clean-vm: " + p + " is not on PATH")
				return nil
			}
		}
		if os.Getenv("DSH_CLEAN_VM_WSL") == "" && os.Getenv("DSH_CLEAN_VM_WIN") == "" {
			s.failAll("preflight: clean-vm: neither DSH_CLEAN_VM_WSL nor DSH_CLEAN_VM_WIN is set")
		}
		s.record = os.Getenv("DSH_SCENARIO_PYSDK_RECORD")
		return nil
	}
	dsh, err := cpoBuildDsh()
	if err != nil {
		return err
	}
	dir := filepath.Join(cpoTmp, "release")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var sums strings.Builder
	for _, name := range []string{runtime.GOOS + "_" + runtime.GOARCH, "any"} {
		tg, err := pywheel.Lookup(name)
		if err != nil {
			return err
		}
		bin := dsh
		if name == "any" {
			bin = ""
		}
		res, err := pywheel.Write(pywheel.Options{Target: tg, Version: cpoVersion, Binary: bin, Sources: filepath.Join(cpoHarnessDir(), "..", "sdk", "python", "dsh_sdk"), OutDir: dir})
		if err != nil {
			return err
		}
		fmt.Fprintf(&sums, "%s  ./%s\n", res.SHA256, filepath.Base(res.Path))
		s.wheels = append(s.wheels, res.Path)
	}
	s.record = filepath.Join(dir, "record.txt")
	return os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o644)
}

// cpoCleanPy checks the stand-in release on a "clean machine": no Go reachable,
// every wheel verified against SHA256SUMS and recorded, the platform wheel
// installed offline, verify_runtime() and the console dsh answering.
const cpoCleanPy = `import hashlib, os, shutil, subprocess, sys, venv
rel, record = sys.argv[1], sys.argv[2]
assert shutil.which("go") is None, "go is reachable on the clean machine"
sums = {}
for l in open(os.path.join(rel, "SHA256SUMS")):
    h, n = l.split()
    sums[n.lstrip("*./")] = h
with open(record, "a") as rec:
    for n, h in sorted(sums.items()):
        got = hashlib.sha256(open(os.path.join(rel, n), "rb").read()).hexdigest()
        assert got == h, "%s: %s != SHA256SUMS %s" % (n, got, h)
        rec.write("e2e-%s clean-standin %s %s\n" % (sys.argv[3], n, got))
env_dir = os.path.join(rel, "venv")
venv.create(env_dir, with_pip=True)
bindir = os.path.join(env_dir, "Scripts" if os.name == "nt" else "bin")
py = os.path.join(bindir, "python")
wheel = [n for n in sums if not n.endswith("-any.whl")][0]
subprocess.check_call([py, "-m", "pip", "install", "-q", "--no-index", "--no-deps", os.path.join(rel, wheel)])
print(subprocess.check_output([py, "-c", "import dsh_sdk; rt = dsh_sdk.verify_runtime(); print(rt.version, rt.bundled)"], text=True).strip())
print(subprocess.check_output([os.path.join(bindir, "dsh"), "--version"], text=True).strip())
`

func (s *cpoState) cleanMachineStandIn() error {
	py, err := exec.LookPath(cpoPython())
	if err != nil {
		return fmt.Errorf("service:python-runtime preflight: %w", err)
	}
	script := filepath.Join(cpoTmp, "clean.py")
	if err := os.WriteFile(script, []byte(cpoCleanPy), 0o644); err != nil {
		return err
	}
	var env []string
	for _, kv := range cpoStripInputs(cpoChildEnv()) {
		k, v, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(k) {
		case "GOROOT", "GOPATH", "GOBIN", "PYTHONPATH", "VIRTUAL_ENV":
			continue
		case "PATH":
			var keep []string
			for _, d := range filepath.SplitList(v) {
				if _, err := os.Stat(filepath.Join(d, cpoExe("go"))); err != nil {
					keep = append(keep, d)
				}
			}
			kv = k + "=" + strings.Join(keep, string(os.PathListSeparator))
		}
		env = append(env, kv)
	}
	cmd := exec.Command(py, script, filepath.Dir(s.record), s.record, cpoVersion)
	cmd.Env = append(env, "PIP_DISABLE_PIP_VERSION_CHECK=1", "PYTHONDONTWRITEBYTECODE=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("clean-machine stand-in: %v\n%s", err, out)
	}
	want := strings.TrimPrefix(cpoVersion, "v") + " True"
	if !strings.Contains(string(out), want) || !strings.Contains(string(out), "dsh "+cpoVersion+" (") {
		return fmt.Errorf("clean-machine stand-in printed %q, want verify_runtime %q and the console dsh %s", out, want, cpoVersion)
	}
	return nil
}

// cpoACPPy is an ACP client independent of the repository's Go wrapper.
const cpoACPPy = `import json, subprocess, sys
dsh, home, ws = sys.argv[1:4]
p = subprocess.Popen([dsh, "--home", home, "acp"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, cwd=ws)
n = 0
def call(method, params):
    global n
    n += 1
    p.stdin.write((json.dumps({"jsonrpc": "2.0", "id": n, "method": method, "params": params}) + "\n").encode()); p.stdin.flush()
    while True:
        line = p.stdout.readline()
        if not line:
            raise SystemExit("dsh closed stdout during " + method)
        m = json.loads(line)
        if m.get("id") == n and "method" not in m:
            if "error" in m:
                raise SystemExit("%s: %s" % (method, m["error"]))
            return m["result"]
out = {"init": call("initialize", {"protocolVersion": 1, "clientCapabilities": {}})}
if len(sys.argv) < 5:
    sid = call("session/new", {"cwd": ws, "mcpServers": []})["sessionId"]
    out["listed"] = any(s["sessionId"] == sid for s in call("session/list", {})["sessions"])
    call("session/close", {"sessionId": sid})
p.stdin.close()
out["exit"] = p.wait(60)
print(json.dumps(out))
`

// cpoACPRoundTrip launches dsh acp as a DH-S-39 acceptance candidate and drives
// it with the independent client; initOnly stops after initialize (preflight).
func cpoACPRoundTrip(initOnly bool) error {
	dsh, err := cpoBuildDsh()
	if err != nil {
		return err
	}
	base, err := os.MkdirTemp(cpoTmp, "acp-")
	if err != nil {
		return err
	}
	home, cache, ws := filepath.Join(base, "home"), filepath.Join(base, "cache"), filepath.Join(base, "ws")
	for _, d := range []string{home, ws, filepath.Join(cache, "dsh", "acceptance")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	ledger, _ := json.Marshal(map[string]string{"run": "e2e", "stage": "DH-S-39", "home": home})
	if err := os.WriteFile(filepath.Join(cache, "dsh", "acceptance", "runs.jsonl"), append(ledger, '\n'), 0o644); err != nil {
		return err
	}
	script := filepath.Join(base, "client.py")
	if err := os.WriteFile(script, []byte(cpoACPPy), 0o644); err != nil {
		return err
	}
	args := []string{script, dsh, home, ws}
	if initOnly {
		args = append(args, "init-only")
	}
	cmd := exec.Command(cpoPython(), args...)
	cmd.Env = append(cpoChildEnv(), "DSH_ACCEPTANCE_RUN=e2e", "LOCALAPPDATA="+cache, "XDG_CACHE_HOME="+cache)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("ACP client: %v\n%s%s", err, out, stderr.String())
	}
	var got struct {
		Init struct {
			ProtocolVersion int               `json:"protocolVersion"`
			Meta            map[string]string `json:"_meta"`
		} `json:"init"`
		Listed bool `json:"listed"`
		Exit   int  `json:"exit"`
	}
	// The client's result is its last line; a Python launcher may print before it.
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &got); err != nil {
		return fmt.Errorf("ACP client printed %q: %v", out, err)
	}
	if got.Init.ProtocolVersion != 1 || got.Init.Meta["dsh/status"] != "acceptance-candidate" || got.Exit != 0 || (!initOnly && !got.Listed) {
		return fmt.Errorf("ACP round trip = %+v, want protocol 1, the acceptance-candidate status, the new session listed and exit 0", got)
	}
	return nil
}

func (s *cpoState) acpClient() error {
	s.use("acp")
	if s.live {
		if err := cpoACPRoundTrip(true); err != nil {
			s.failAll("preflight: acp-client: initialize: " + err.Error())
		}
		return nil
	}
	return cpoACPRoundTrip(false)
}

// ---- When: run the rows ----

func (s *cpoState) runRows() error {
	if err := cpoWiring(s.svc.rows); err != nil {
		return fmt.Errorf("wiring: %w", err)
	}
	if len(s.results) > 0 {
		return nil // preflight failed; the rows already record why
	}
	rows := s.svc.rows
	if s.live && s.svc.onOS != nil {
		rows = s.svc.onOS[runtime.GOOS]
	}
	var runners []string
	for _, r := range rows {
		runners = append(runners, cpoRunners[r])
	}
	if s.live {
		got, out, _ := cpoGoTest(cpoChildEnv(), runners, rows)
		for _, r := range rows {
			s.results[r] = "missing from the report:\n" + out
		}
		for _, row := range got {
			if _, ok := s.results[row.ID]; ok {
				s.results[row.ID] = map[string]string{"passed": "pass", "failed": "fail: ", "skipped": "skip: "}[string(row.Result)] + row.Reason
			}
		}
		return nil
	}
	if len(s.svc.units) > 0 {
		if _, out, err := cpoGoTest(cpoStripInputs(cpoChildEnv()), s.svc.units, nil); err != nil {
			return fmt.Errorf("impl unit tests %v: %v\n%s", s.svc.units, err, out)
		}
	}
	got, out, err := cpoGoTest(cpoStripInputs(cpoChildEnv()), runners, rows)
	if err == nil {
		return fmt.Errorf("required rows without inputs passed the child go test:\n%s", out)
	}
	seen := map[string]scenario.Row{}
	for _, row := range got {
		seen[row.ID] = row
	}
	for _, r := range rows {
		row, ok := seen[r]
		if !ok || string(row.Result) != "failed" || row.Reason == "" || !strings.Contains(out, "required scenario skipped") {
			return fmt.Errorf("%s without its inputs = %+v, want a required failure, never a skip:\n%s", r, row, out)
		}
	}
	if s.svc.name == "clean-vm" {
		if err := s.cleanMachineStandIn(); err != nil {
			return err
		}
	}
	for _, r := range rows {
		s.results[r] = cpoStandInPass + s.svc.name + ")"
	}
	return nil
}

// ---- Thens ----

func (s *cpoState) rowsRecord(list, want string) error {
	ran := 0
	for _, r := range strings.Split(list, ",") {
		r = strings.TrimSpace(r)
		got, ok := s.results[r]
		if !ok && s.live && s.svc.onOS != nil {
			continue // the other lane's row
		}
		ran++
		if got == want || (!s.live && strings.HasPrefix(got, cpoStandInPass)) {
			continue
		}
		return fmt.Errorf("%s records %q on %s, want %q", r, got, runtime.GOOS, want)
	}
	if ran == 0 {
		return fmt.Errorf("none of %s ran on %s", list, runtime.GOOS)
	}
	return nil
}

func (s *cpoState) noSoffice(ctx context.Context) error {
	if !s.live {
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		for _, pid := range s.pids {
			if procwait.Poll(c, func() bool { return !subprocesstest.Alive(pid) }) != nil {
				return fmt.Errorf("stand-in soffice %d outlived its call", pid)
			}
		}
		return nil
	}
	var out []byte
	if runtime.GOOS == "windows" {
		out, _ = exec.Command("tasklist", "/FO", "CSV", "/NH").Output()
	} else {
		out, _ = exec.Command("ps", "-eo", "comm").Output()
	}
	if regexp.MustCompile(`(?im)^"?soffice(\.bin|\.exe)?"?(,|$)`).Match(out) {
		return fmt.Errorf("a soffice process remains after 39.18")
	}
	return nil
}

func (s *cpoState) recordListsSHA() error {
	data, err := os.ReadFile(s.record)
	if err != nil {
		return fmt.Errorf("wheel record %q: %w", s.record, err)
	}
	lines := regexp.MustCompile(`(?m)^\S+ \S+ (\S+\.whl) ([0-9a-f]{64})\s*$`).FindAllStringSubmatch(string(data), -1)
	if len(lines) == 0 {
		return fmt.Errorf("the record lists no \"<tag> <machine> <wheel> <sha256>\" line:\n%s", data)
	}
	listed := map[string]string{}
	for _, l := range lines {
		listed[l[1]] = l[2]
	}
	for _, w := range s.wheels {
		b, err := os.ReadFile(w)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		if got := listed[filepath.Base(w)]; got != hex.EncodeToString(sum[:]) {
			return fmt.Errorf("the record lists %s as %q, want %x", filepath.Base(w), got, sum)
		}
	}
	return nil
}

func InitializeScenario_platform_acceptance_on_real_systems_connector_plugin_office_acp_and_python_scenarios(ctx *godog.ScenarioContext) {
	s := &cpoState{}
	ctx.Step(`^operator MCP servers and the test plugin$`, s.mcpAndPlugin)
	ctx.Step(`^LibreOffice at or above the minimum version$`, s.libreOffice)
	ctx.Step(`^the acceptance wheel on the draft release$`, s.wheelOnRelease)
	ctx.Step(`^an ACP-speaking client of E7$`, s.acpClient)
	ctx.Step(`^steps "[^"]+" and "[^"]+" run$`, s.runRows)
	ctx.Step(`^step "[^"]+" runs$`, s.runRows)
	ctx.Step(`^step "[^"]+" installs it on a clean machine and runs PYSDK-1\.\.3$`, s.runRows)
	ctx.Step(`^the rows "([^"]+)" record "([^"]+)" on this lane$`, s.rowsRecord)
	ctx.Step(`^no soffice process remains$`, s.noSoffice)
	ctx.Step(`^the record lists each wheel's SHA-256$`, s.recordListsSHA)
}

func TestE2E_platform_acceptance_on_real_systems_connector_plugin_office_acp_and_python_scenarios(t *testing.T) {
	cpoTmp = t.TempDir()
	suite := godog.TestSuite{
		Name:                "platform_acceptance_on_real_systems_connector_plugin_office_acp_and_python_scenarios",
		ScenarioInitializer: InitializeScenario_platform_acceptance_on_real_systems_connector_plugin_office_acp_and_python_scenarios,
		Options:             &godog.Options{Format: "pretty", Paths: []string{"platform_acceptance_on_real_systems_connector_plugin_office_acp_and_python_scenarios.feature"}, TestingT: t},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}

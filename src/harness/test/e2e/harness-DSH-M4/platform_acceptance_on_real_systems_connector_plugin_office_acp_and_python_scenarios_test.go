//go:build e2e

package e2e

// Stage 7.4 (DH-S-39 steps 39.16-39.20): the connector, plugin, Office, ACP and
// Python wheel rows. Each Given is the service's TEC-3 preflight
// (evidence/DH-S-39.md, "Preflight"); each When runs the impl's row runners
// (internal/testkit/scenarios, tag scenario) in a child go test under
// DSH_REQUIRE_SCENARIOS and reads the rows they report; each Then asserts the
// rows record pass. A service the operator does not provide is provisioned
// ephemerally where it can be stood up locally (mcp-servers: stdlib-Python stdio
// servers and the EXT inputs over the runners' scripted endpoint); the row
// bodies then run against it and the real dsh. A service that fails its
// preflight records its rows `fail (preflight: <service>)` and starts no
// scenario body, exactly as the acceptance runner does: there is no stand-in.

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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
	"unicode"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

const (
	cpoScenariosPkg = "./internal/testkit/scenarios/"
	cpoVersion      = "v0.4.0-rc.1"
	cpoGrace        = 5 * time.Second
	cpoProbeTimeout = 2 * time.Minute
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

// cpoRowOS is the lanes of a row that does not run on every one (its runner's
// scenario.Needs.OS); a row of another lane is that lane's evidence.
var cpoRowOS = map[string][]string{
	"DH-E-MEDIA-1": {"linux"}, "DH-E-MEDIA-2": {"windows"}, "DH-E-MEDIA-3": {"linux", "windows"},
	"DH-E-PYSDK-1": {"linux", "windows"}, "DH-E-PYSDK-2": {"linux", "windows"}, "DH-E-PYSDK-3": {"linux", "windows"},
}

func cpoOnLane(row string) bool {
	lanes, ok := cpoRowOS[row]
	return !ok || slices.Contains(lanes, runtime.GOOS)
}

var cpoServices = map[string]struct {
	name string
	rows []string
}{
	"mcp":    {"mcp-servers", []string{"DH-E-CONNECT-1", "DH-E-CONNECT-5", "DH-E-CONNECT-6", "DH-E-CONNECT-7", "DH-E-EXT-1", "DH-E-EXT-2", "DH-E-EXT-4"}},
	"office": {"libreoffice", []string{"DH-E-MEDIA-1", "DH-E-MEDIA-2", "DH-E-MEDIA-3"}},
	"wheel":  {"clean-vm", []string{"DH-E-PYSDK-1", "DH-E-PYSDK-2", "DH-E-PYSDK-3"}},
	"acp":    {"acp-client", []string{"DH-E-SDK-3", "DH-E-ACPSDK-1"}},
}

// cpoMCPServerPy is the ephemeral mcp-servers instance (no operator E5): a
// stdlib-only stdio MCP server whose echo tool answers locally and whose fetch
// tool connects out, reporting "fetch error" when the connection fails.
const cpoMCPServerPy = `import json, sys, urllib.request
NAME = sys.argv[1] if len(sys.argv) > 1 else "cpo"
TOOLS = [{"name": "echo", "description": "Echoes text.", "inputSchema": {"type": "object", "properties": {"text": {"type": "string"}}}},
         {"name": "fetch", "description": "Fetches a URL.", "inputSchema": {"type": "object", "properties": {"url": {"type": "string"}}, "required": ["url"]}}]
def call(name, args):
    if name == "echo":
        return NAME + ": " + str(args.get("text", ""))
    try:
        with urllib.request.urlopen(args.get("url", ""), timeout=10) as r:
            return "fetched %d bytes" % len(r.read())
    except Exception as e:
        return "fetch error: %s" % e
for line in sys.stdin:
    try:
        msg = json.loads(line)
    except ValueError:
        continue
    if "id" not in msg:
        continue
    m, p, res = msg.get("method"), msg.get("params") or {}, None
    if m == "initialize":
        res = {"protocolVersion": p.get("protocolVersion", "2025-06-18"), "capabilities": {"tools": {}}, "serverInfo": {"name": NAME, "version": "1"}}
    elif m == "tools/list":
        res = {"tools": TOOLS}
    elif m == "tools/call":
        res = {"content": [{"type": "text", "text": call(p.get("name"), p.get("arguments") or {})}]}
    elif m == "ping":
        res = {}
    out = {"jsonrpc": "2.0", "id": msg["id"]}
    if res is None:
        out["error"] = {"code": -32601, "message": "method not found"}
    else:
        out["result"] = res
    sys.stdout.write(json.dumps(out) + "\n")
    sys.stdout.flush()
`

// cpoMCPServerGo is cpoMCPServerPy as a native program, which DH-E-EXT-4's
// plugin runs: on Windows a confined plugin starts under the write-restricted
// token, where CPython cannot initialise (winacl.RestrictedToken: bcrypt.dll
// needs \Device\CNG, writable only by Everyone, which is kept out of the
// token), while a Go program starts.
const cpoMCPServerGo = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"
)

func main() {
	name := "cpo"
	if len(os.Args) > 1 {
		name = os.Args[1]
	}
	obj := func(props map[string]any, req ...string) map[string]any {
		s := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			s["required"] = req
		}
		return s
	}
	str := map[string]any{"type": "string"}
	tools := []map[string]any{
		{"name": "echo", "description": "Echoes text.", "inputSchema": obj(map[string]any{"text": str})},
		{"name": "fetch", "description": "Fetches a URL.", "inputSchema": obj(map[string]any{"url": str}, "url")},
	}
	call := func(tool string, args map[string]any) string {
		if tool == "echo" {
			return fmt.Sprintf("%s: %v", name, args["text"])
		}
		u, _ := args["url"].(string)
		r, err := (&http.Client{Timeout: 10 * time.Second}).Get(u)
		if err != nil {
			return "fetch error: " + err.Error()
		}
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return "fetch error: " + err.Error()
		}
		return fmt.Sprintf("fetched %d bytes", len(b))
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 1<<24)
	for in.Scan() {
		var msg struct {
			ID     json.RawMessage
			Method string
			Params struct {
				ProtocolVersion string
				Name            string
				Arguments       map[string]any
			}
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil || msg.ID == nil {
			continue
		}
		var res any
		switch msg.Method {
		case "initialize":
			v := msg.Params.ProtocolVersion
			if v == "" {
				v = "2025-06-18"
			}
			res = map[string]any{"protocolVersion": v, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": name, "version": "1"}}
		case "tools/list":
			res = map[string]any{"tools": tools}
		case "tools/call":
			res = map[string]any{"content": []map[string]any{{"type": "text", "text": call(msg.Params.Name, msg.Params.Arguments)}}}
		case "ping":
			res = map[string]any{}
		}
		out := map[string]any{"jsonrpc": "2.0", "id": msg.ID}
		if res == nil {
			out["error"] = map[string]any{"code": -32601, "message": "method not found"}
		} else {
			out["result"] = res
		}
		b, _ := json.Marshal(out)
		os.Stdout.Write(append(b, '\n'))
	}
}
`

// cpoExtLayer registers the EXT route on the runners' scripted endpoint
// ({endpoint}) with a scenario-local key reference. The web profile mounts
// human.secrets, which reads SCENARIO_EXTAUTH from the launch environment after
// its store; a *KEY* name would be removed by the runners' environment filter.
const cpoExtLayer = `- insert:
    - {id: ds, name: llm.deepseek, config: {baseURL: "{endpoint}", key: "secret://scenario/extauth"}}
- id: sharing
  name: host.sharing
  merge: {kinds: {model-request: {enabled: true, endpoint: "{endpoint}"}}}
- id: host.conversation
  name: host.conversation
  merge: {route: deepseek-official, models: [deepseek-chat]}
`

// cpoMediaLayer is the MEDIA layer template over the sdk profile, which mounts
// no secret store or permission table: the EXT route on {endpoint}, both
// inserted, the soffice path ("" discovers), office.service's run timeout and
// the slots ("0s" and "0" leave the defaults). The kernel's standard preset
// holds no tool (core.yml), so the layer gives it the skill tool and the Office
// tools, which office.active declares once the office skill loads. The runners
// create sessions with a permissionMode, so the layer opts wire.sdk into presets.
// office_render returns page images, so the route must accept image input and
// an attachment store must keep the pages: the
// route follows the endpoint's model listing (which declares the model's image
// input) and the catalogue gives the route's entry an image budget. fs.changes
// is optional (bundles/optional.yml), so the layer inserts it: MEDIA-2 reads
// each turn's written files from its workspace/changes events.
const cpoMediaLayer = `- insert:
    - {id: ds, name: llm.deepseek, config: {baseURL: "{endpoint}", key: "secret://scenario/extauth", listing: follow}}
    - {id: secrets, name: human.secrets}
    - {id: permissions, name: permission.presets}
    - {id: attachments, name: storage.attachments}
    - {id: changes, name: fs.changes}
    - id: catalogue
      name: llm.catalogue
      config:
        default: deepseek-official
        entries:
          - {id: deepseek-official, route: deepseek-official, model: deepseek-chat, wire: anthropic-messages, displayName: DeepSeek scripted, contextWindow: 128000, images: {maxImages: 8, maxBytes: 8388608, maxEdge: 4096}}
- id: wire.sdk
  name: wire.sdk
  merge: {permissionPresets: true}
- id: sharing
  name: host.sharing
  merge: {kinds: {model-request: {enabled: true, endpoint: "{endpoint}"}}}
- id: office.libreoffice
  name: office.libreoffice
  merge: {path: '{soffice}'}
- id: office.service
  name: office.service
  merge: {maxConcurrent: {slots}, timeout: '{timeout}'}
- id: preset.standard
  name: agent.preset
  merge: {children: {skill.tool: {}, office.tools: {}}}
`

// cpoDeckFODP is the two-slide deck DH-E-MEDIA-2 reads, converted to .pptx by
// the provisioned LibreOffice.
const cpoDeckFODP = `<?xml version="1.0" encoding="UTF-8"?>
<office:document xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:draw="urn:oasis:names:tc:opendocument:xmlns:drawing:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" xmlns:svg="urn:oasis:names:tc:opendocument:xmlns:svg-compatible:1.0" xmlns:style="urn:oasis:names:tc:opendocument:xmlns:style:1.0" office:version="1.3" office:mimetype="application/vnd.oasis.opendocument.presentation">
 <office:master-styles><style:master-page style:name="Default"/></office:master-styles>
 <office:body><office:presentation>
  <draw:page draw:name="one" draw:master-page-name="Default"><draw:frame svg:x="2cm" svg:y="2cm" svg:width="20cm" svg:height="3cm"><draw:text-box><text:p>Stage 7.4 slide one</text:p></draw:text-box></draw:frame></draw:page>
  <draw:page draw:name="two" draw:master-page-name="Default"><draw:frame svg:x="2cm" svg:y="2cm" svg:width="20cm" svg:height="3cm"><draw:text-box><text:p>Stage 7.4 slide two</text:p></draw:text-box></draw:frame></draw:page>
 </office:presentation></office:body>
</office:document>
`

// cpoLOVersion is the LibreOffice release provisioned when E4 names none.
const cpoLOVersion = "26.8.3"

var (
	cpoTmp      string
	cpoDeadline time.Time // the e2e test binary's deadline; zero when none
	cpoDshOnce  sync.Once
	cpoDsh      string
	cpoDshErr   error
)

func cpoHarnessDir() string { d, _ := filepath.Abs(filepath.Join("..", "..", "..")); return d }

func cpoExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// cpoChildEnv is this environment without the knobs that would change what a
// child go test builds, requires or where it reports. Children build without
// VCS stamping: a worktree's .git names a Windows path that git under WSL
// cannot open (VCS status exit 128), and no row reads the stamp.
func cpoChildEnv() []string {
	env := []string{"GOFLAGS=-buildvcs=false"}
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

// cpoWithoutInputs is env without any operator input, so no scenario body can start.
func cpoWithoutInputs(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return strings.HasPrefix(k, "DSH_SCENARIO_") || strings.HasPrefix(k, "DSH_CLEAN_VM_") || k == "DSH_OWNER_RUNTIME_KEY"
	})
}

// cpoGoBuild builds pkg in dir into out.
func cpoGoBuild(dir, pkg, out string, extra ...string) error {
	cmd := exec.Command("go", append(append([]string{"build", "-trimpath", "-o", out}, extra...), pkg)...)
	cmd.Dir = dir
	cmd.Env = append(cpoChildEnv(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build %s: %v\n%s", pkg, err, b)
	}
	return nil
}

// cpoBuildDsh builds dsh at a stable path: go build leaves an up-to-date binary
// untouched, so the child go test's cache, which keys on DSH_BIN and the file it
// names, stays valid between runs of an unchanged tree.
func cpoBuildDsh() (string, error) {
	cpoDshOnce.Do(func() {
		cpoDsh = filepath.Join(os.TempDir(), "dsh-e2e-stage74", cpoExe("dsh"))
		cpoDshErr = cpoGoBuild(cpoHarnessDir(), "./cmd/dsh", cpoDsh, "-ldflags", "-s -w -X main.version="+cpoVersion)
	})
	return cpoDsh, cpoDshErr
}

var cpoReportLine = regexp.MustCompile(`(?m)scenario report .*?: (\{"kind":"scenario".*\})\s*$`)

// cpoGoTest runs the runners under DSH_REQUIRE_SCENARIOS=required, without
// -count=1 (the policy's test-cache workflow). The rows are read from the
// verbose output, which a cached run replays, so a cache hit reports the same
// rows as the run it replays.
func cpoGoTest(env, tests, required []string) (map[string]scenario.Row, string, error) {
	dsh, err := cpoBuildDsh()
	if err != nil {
		return nil, "", err
	}
	// The child must end before this binary's deadline, or a timeout panic here
	// would drop every sibling stage's result in the shared e2e package. Whole
	// minutes keep the flag, and so the child's cache key, stable between runs.
	timeout := 4 * time.Hour
	if !cpoDeadline.IsZero() {
		timeout = min(timeout, (time.Until(cpoDeadline) - 90*time.Second).Truncate(time.Minute))
		if timeout < time.Minute {
			return nil, "", fmt.Errorf("under a minute is left before the e2e test's deadline (%s)", cpoDeadline.Format(time.TimeOnly))
		}
	}
	cmd := exec.Command("go", "test", "-tags", "scenario", "-v", "-timeout", timeout.String(), "-run", "^("+strings.Join(tests, "|")+")$", cpoScenariosPkg)
	cmd.Dir = cpoHarnessDir()
	cmd.Env = append(env, "DSH_BIN="+dsh, "DSH_REQUIRE_SCENARIOS="+strings.Join(required, ","))
	b, runErr := cmd.CombinedOutput()
	out := string(b)
	rows := map[string]scenario.Row{}
	for _, m := range cpoReportLine.FindAllStringSubmatch(out, -1) {
		var r scenario.Row
		if err := json.Unmarshal([]byte(m[1]), &r); err != nil {
			return nil, out, fmt.Errorf("report line %s: %w", m[1], err)
		}
		rows[r.ID] = r
	}
	return rows, out, runErr
}

// cpoFailure is the runner's own log in out, from its "=== RUN" line to its
// "--- FAIL" line, bounded.
func cpoFailure(out, runner string) string {
	i := strings.Index(out, "=== RUN   "+runner+"\n")
	if i < 0 {
		return "no failure output"
	}
	s := out[i:]
	if j := strings.Index(s, "--- FAIL: "+runner+" "); j > 0 {
		s = s[:j]
	}
	if len(s) > 2000 {
		s = s[:2000] + "..."
	}
	return strings.TrimSpace(s)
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
		if want := "//dsh:scenario " + row + "\nfunc " + cpoRunners[row] + "(t *testing.T) {"; !strings.Contains(src.String(), want) {
			return fmt.Errorf("%s: no %q in the scenario package", row, want)
		}
		if !strings.Contains(section, "    - id: "+row+"\n") {
			return fmt.Errorf("%s is not indexed under DH-S-39", row)
		}
	}
	return nil
}

// ---- stdio preflight helpers (acceptance.SplitCommandLines / StartStdio) ----

// cpoSplit splits ";"-separated command lines; double quotes keep an argument whole.
func cpoSplit(s string) ([][]string, error) {
	var out [][]string
	var cur []string
	var b strings.Builder
	inQ, has := false, false
	flush := func() {
		if has {
			cur, has = append(cur, b.String()), false
			b.Reset()
		}
	}
	for _, r := range s {
		switch {
		case r == '"':
			inQ, has = !inQ, true
		case inQ:
			b.WriteRune(r)
		case r == ';':
			flush()
			if len(cur) > 0 {
				out, cur = append(out, cur), nil
			}
		case unicode.IsSpace(r):
			flush()
		default:
			b.WriteRune(r)
			has = true
		}
	}
	if inQ {
		return nil, errors.New("an unclosed double quote")
	}
	if flush(); len(cur) > 0 {
		out = append(out, cur)
	}
	return out, nil
}

type cpoProc struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	lines chan string
}

func cpoStart(argv []string) (*cpoProc, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &cpoProc{cmd: cmd, in: in, lines: make(chan string, 64)}
	go func() {
		defer close(p.lines)
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64<<10), 16<<20)
		for sc.Scan() {
			p.lines <- sc.Text()
		}
	}()
	return p, nil
}

func (p *cpoProc) send(line string) error { _, err := io.WriteString(p.in, line+"\n"); return err }

// result is the result of the response to request id.
func (p *cpoProc) result(id int, d time.Duration) (map[string]any, error) {
	timeout := time.After(d)
	for {
		select {
		case l, ok := <-p.lines:
			if !ok {
				return nil, fmt.Errorf("closed its output before answering request %d", id)
			}
			var m struct {
				ID     json.RawMessage `json:"id"`
				Result map[string]any  `json:"result"`
				Error  any             `json:"error"`
			}
			if json.Unmarshal([]byte(l), &m) != nil || string(m.ID) != strconv.Itoa(id) {
				continue
			}
			if m.Error != nil {
				return nil, fmt.Errorf("request %d answered an error: %v", id, m.Error)
			}
			return m.Result, nil
		case <-timeout:
			return nil, fmt.Errorf("no response to request %d within %s", id, d)
		}
	}
}

// close closes the input and needs exit 0 within grace; the process is reaped
// on every path.
func (p *cpoProc) close(grace time.Duration) error {
	_ = p.in.Close()
	timer := time.NewTimer(grace)
	defer timer.Stop()
	for open := true; open; {
		select {
		case _, open = <-p.lines:
		case <-timer.C:
			_ = p.cmd.Process.Kill()
			_ = p.cmd.Wait()
			return fmt.Errorf("did not exit within %s of its input closing", grace)
		}
	}
	errc := make(chan error, 1)
	go func() { errc <- p.cmd.Wait() }()
	select {
	case err := <-errc:
		return err
	case <-timer.C:
		_ = p.cmd.Process.Kill()
		return fmt.Errorf("did not exit within %s of its input closing: %v", grace, <-errc)
	}
}

// ---- Givens: the TEC-3 preflights ----

type cpoState struct {
	key     string
	pre     string // the service's failed preflight; empty when it passed
	results map[string]string
	soffice map[int]bool      // soffice processes before the scenario
	tag     string            // the draft release's tag
	wheels  map[string]string // wheel file -> SHA-256 verified against SHA256SUMS
	env     []string          // inputs of the ephemeral service provisioned for the rows
}

func (s *cpoState) use(key string, preflight func() error) {
	s.key, s.results = key, map[string]string{}
	if err := preflight(); err != nil {
		s.pre = "preflight: " + cpoServices[key].name + ": " + err.Error()
	}
}

// getenv is k from the provisioned inputs, else from the operator's environment.
func (s *cpoState) getenv(k string) string {
	for _, kv := range slices.Backward(s.env) {
		if v, ok := strings.CutPrefix(kv, k+"="); ok {
			return v
		}
	}
	return os.Getenv(k)
}

// cpoPython is the python-runtime preflight: python3 (else python) -m pip
// --version; it returns the program name that answered.
func cpoPython() (string, error) {
	for _, py := range []string{"python3", "python"} {
		if _, err := exec.LookPath(py); err != nil {
			continue
		}
		out, err := exec.Command(py, "-m", "pip", "--version").Output()
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if err == nil && strings.HasPrefix(strings.TrimSpace(lines[len(lines)-1]), "pip ") {
			return py, nil
		}
	}
	return "", errors.New("python-runtime: neither python3 nor python answers `-m pip --version`")
}

func cpoPip() error { _, err := cpoPython(); return err }

// cpoInterpreter is the runtime the MCP server and the EXT test plugin run on:
// python3 (else python) that runs its standard library. They import nothing
// else, so pip is not required.
func cpoInterpreter() (string, error) {
	for _, py := range []string{"python3", "python"} {
		if _, err := exec.LookPath(py); err != nil {
			continue
		}
		if out, err := exec.Command(py, "-c", "import json, sys; print(sys.executable)").Output(); err == nil && strings.TrimSpace(string(out)) != "" {
			return py, nil
		}
	}
	return "", errors.New("python-runtime: neither python3 nor python runs `-c 'import json, sys'`")
}

// provisionMCP stands up the mcp-servers service when the operator names no
// server (E5 unset): two instances of cpoMCPServerPy and the EXT inputs over
// the runners' scripted endpoint, so the row bodies run against real stdio
// servers and the real dsh. Inputs the operator set are kept. CONNECT-1/5/6/7
// read per-row inputs (the operator's servers, a public page, a vendor key)
// that are not provisioned: those runners report their rows failed.
func (s *cpoState) provisionMCP() error {
	py, err := cpoInterpreter()
	if err != nil {
		return err
	}
	dir := filepath.Join(cpoTmp, "mcp")
	server, layer := filepath.Join(dir, "cpo_mcp.py"), filepath.Join(dir, "ext-layer.yml")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := errors.Join(os.WriteFile(server, []byte(cpoMCPServerPy), 0o644), os.WriteFile(layer, []byte(cpoExtLayer), 0o644)); err != nil {
		return err
	}
	native := filepath.Join(dir, cpoExe("cpo-mcp"))
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module cpomcp\n\ngo 1.22\n"), 0o644),
		os.WriteFile(filepath.Join(dir, "main.go"), []byte(cpoMCPServerGo), 0o644)); err != nil {
		return err
	}
	if err := cpoGoBuild(dir, ".", native); err != nil {
		return err
	}
	// A manifest's command is a program name, found on the host's PATH. It is
	// the file's own name: the host starts the resolved path, and the runner finds
	// the process by the command's base name followed by its arguments. The
	// interpreter's own directory goes first: on Windows "python" otherwise
	// resolves to the Store alias (WindowsApps), a packaged-app activation that
	// leaves the host's job object, so the host can never stop a plugin's tree
	// (EXT-2: stopping-unconfirmed, no restart, its code directory held).
	path := dir
	if real, err := exec.Command(py, "-c", "import sys; print(sys.executable)").Output(); err == nil && strings.TrimSpace(string(real)) != "" {
		py = strings.TrimSpace(string(real))
		path += string(os.PathListSeparator) + filepath.Dir(py)
	}
	s.env = append(s.env, "PATH="+path+string(os.PathListSeparator)+s.getenv("PATH"))
	ext4, _ := json.Marshal(map[string]any{"command": filepath.Base(native), "args": []string{"ext4"}, "tool": "echo", "arguments": map[string]any{"text": "ext4"},
		"netTool": "fetch", "netArguments": map[string]any{"url": "http://example.com/"}, "netFails": "fetch error"})
	for _, kv := range [][2]string{
		{"DSH_MCP_SERVERS", fmt.Sprintf(`%s "%s" e2e-a; %s "%s" e2e-b`, py, server, py, server)},
		{"DSH_SCENARIO_EXT_LAYER", layer},
		{"DSH_SCENARIO_EXT_ROUTE", "deepseek-official"},
		{"DSH_SCENARIO_EXT_MODEL", "deepseek-chat"},
		{"DSH_SCENARIO_EXT4_MCP", string(ext4)},
		{"SCENARIO_EXTAUTH", "e2e-scripted-endpoint"}, // the scripted endpoint accepts any value; *KEY* names never reach dsh
	} {
		if os.Getenv(kv[0]) == "" {
			s.env = append(s.env, kv[0]+"="+kv[1])
		}
	}
	return nil
}

// mcpServers: each DSH_MCP_SERVERS command line (the operator's, else the
// provisioned ones) answers initialize, takes notifications/initialized, lists
// at least one tool and exits 0 once its input closes; EXT also needs the
// python runtime its test plugin runs on.
func (s *cpoState) mcpServers() error {
	s.use("mcp", func() error {
		if os.Getenv("DSH_MCP_SERVERS") == "" {
			if err := s.provisionMCP(); err != nil {
				return fmt.Errorf("provisioning an ephemeral MCP server: %w", err)
			}
		}
		lines, err := cpoSplit(s.getenv("DSH_MCP_SERVERS"))
		if err != nil {
			return fmt.Errorf("DSH_MCP_SERVERS: %v", err)
		}
		if len(lines) == 0 {
			return errors.New("DSH_MCP_SERVERS lists no MCP server: E5 lists the installed servers' stdio command lines")
		}
		for _, argv := range lines {
			if err := cpoMCPServer(argv); err != nil {
				return fmt.Errorf("MCP server %s: %v", argv[0], err)
			}
		}
		_, err = cpoInterpreter()
		return err
	})
	return nil
}

func cpoMCPServer(argv []string) error {
	p, err := cpoStart(argv)
	if err != nil {
		return fmt.Errorf("did not start: %v", err)
	}
	defer func() { _ = p.cmd.Process.Kill() }()
	if err := p.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"dsh-e2e-preflight","version":"1"}}}`); err != nil {
		return err
	}
	init, err := p.result(1, cpoProbeTimeout)
	if err != nil {
		return fmt.Errorf("initialize: %v", err)
	}
	if _, ok := init["protocolVersion"]; !ok {
		return errors.New("initialize answered no protocolVersion")
	}
	if err := p.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`); err != nil {
		return err
	}
	if err := p.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`); err != nil {
		return err
	}
	list, err := p.result(2, cpoProbeTimeout)
	if err != nil {
		return fmt.Errorf("tools/list: %v", err)
	}
	if tools, _ := list["tools"].([]any); len(tools) == 0 {
		return errors.New("listed no tools")
	}
	return p.close(cpoGrace)
}

// libreOffice: `soffice --version` (DSH_SOFFICE, else MEDIA-2's input, else
// PATH) prints a LibreOffice release at or above the product's minimum. With
// none named, the libreoffice service is provisioned: the official
// cpoLOVersion package, verified against its published SHA-256 and unpacked
// without installing, put first on the rows' PATH so discovery finds it. The
// MEDIA inputs the operator left unset are supplied: the deck (converted by
// that soffice), cpoMediaLayer and the EXT route. The soffice baseline is taken
// before any of it, and provisioning must leave no soffice behind.
func (s *cpoState) libreOffice() error {
	s.use("office", func() error {
		pre, err := cpoSofficePIDs()
		if err != nil {
			return fmt.Errorf("the soffice baseline: %w", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		path := cmp.Or(os.Getenv("DSH_SOFFICE"), os.Getenv("DSH_SCENARIO_MEDIA2_SOFFICE"))
		if path == "" {
			path, _ = exec.LookPath("soffice")
		}
		if path == "" {
			if path, err = cpoLibreOffice(ctx); err != nil {
				return fmt.Errorf("provisioning LibreOffice %s: %w", cpoLOVersion, err)
			}
			s.env = append(s.env, "PATH="+filepath.Dir(path)+string(os.PathListSeparator)+os.Getenv("PATH"))
			if runtime.GOOS == "windows" {
				s.env = append(s.env, "DSH_SCENARIO_MEDIA2_SOFFICE="+path)
			}
		}
		probe, stop := context.WithTimeout(ctx, cpoProbeTimeout)
		defer stop()
		out, err := exec.CommandContext(probe, cpoConsole(path), "--version").CombinedOutput()
		if err != nil {
			return fmt.Errorf("`%s --version`: %v", path, err)
		}
		got, err := cpoLORelease(string(out))
		if err != nil {
			return err
		}
		if slices.Compare(got[:], cpoLOMin[:]) < 0 {
			return fmt.Errorf("LibreOffice %d.%d.%d is below the minimum %d.%d.%d", got[0], got[1], got[2], cpoLOMin[0], cpoLOMin[1], cpoLOMin[2])
		}
		inputs := [][2]string{
			{"DSH_SCENARIO_MEDIA_LAYER", cpoMediaLayer},
			{"DSH_SCENARIO_MEDIA_ROUTE", "deepseek-official"},
			{"DSH_SCENARIO_MEDIA_MODEL", "deepseek-chat"},
			{"SCENARIO_EXTAUTH", "e2e-scripted-endpoint"}, // the scripted endpoint accepts any value; *KEY* names never reach dsh
		}
		if os.Getenv("DSH_SCENARIO_MEDIA_PPTX") == "" {
			deck, err := cpoDeck(probe, path)
			if err != nil {
				return fmt.Errorf("making MEDIA-2's deck: %w", err)
			}
			inputs = append(inputs, [2]string{"DSH_SCENARIO_MEDIA_PPTX", deck})
		}
		for _, kv := range inputs {
			if os.Getenv(kv[0]) == "" {
				s.env = append(s.env, kv[0]+"="+kv[1])
			}
		}
		if !cpoUntil(cpoProbeTimeout, time.Second, func() bool { return !cpoStray(pre) }) {
			return errors.New("provisioning left a soffice process running")
		}
		s.soffice = pre
		return nil
	})
	return nil
}

// cpoStray reports a soffice process outside pre, or a failed enumeration.
// cpoLOMin is the oldest LibreOffice the product accepts (soffice's
// DefaultMinVersion); a scenario imports no internal package (DH-D-UTIL-8).
var cpoLOMin = [3]int{7, 0, 0}

// cpoLOPattern finds the release in `soffice --version` output, as the product
// does: "LibreOffice 24.2.0.3 420(Build:3)" or "LibreOfficeDev 7.6.1.0.0".
var cpoLOPattern = regexp.MustCompile(`LibreOffice(?:Dev)?\s+(\d+)\.(\d+)(?:\.(\d+))?`)

// cpoLORelease is the major, minor and patch release in `soffice --version`
// output; a missing patch is 0.
func cpoLORelease(out string) ([3]int, error) {
	m := cpoLOPattern.FindStringSubmatch(out)
	if m == nil {
		line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
		return [3]int{}, fmt.Errorf("no LibreOffice release in %q", line)
	}
	var r [3]int
	for i, part := range m[1:] {
		if part == "" {
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return [3]int{}, fmt.Errorf("LibreOffice release %q: %w", m[0], err)
		}
		r[i] = n
	}
	return r, nil
}

// cpoUntil checks ok now and then every period until it holds or within
// passes; it reports whether ok held.
func cpoUntil(within, every time.Duration, ok func() bool) bool {
	tick := time.NewTicker(every)
	defer tick.Stop()
	deadline := time.After(within)
	for !ok() {
		select {
		case <-deadline:
			return ok()
		case <-tick.C:
		}
	}
	return true
}

func cpoStray(pre map[int]bool) bool {
	now, err := cpoSofficePIDs()
	if err != nil {
		return true
	}
	for pid := range now {
		if !pre[pid] {
			return true
		}
	}
	return false
}

// cpoLibreOffice returns the soffice of LibreOffice cpoLOVersion in the user
// cache, first downloading the official package (DSH_E2E_LIBREOFFICE_BASE
// overrides the release directory), checking it against the published SHA-256
// and unpacking it with no install and no administrator: an MSI administrative
// image on Windows, the deb payloads on Linux.
func cpoLibreOffice(ctx context.Context) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "dsh-e2e-stage74", "libreoffice-"+cpoLOVersion)
	x := filepath.Join(dir, "x")
	pattern := filepath.Join(x, "opt", "libreoffice*", "program", "soffice")
	if runtime.GOOS == "windows" {
		pattern = filepath.Join(x, "program", "soffice.exe")
	}
	if m, _ := filepath.Glob(pattern); len(m) > 0 {
		return m[0], cpoNSS(ctx, filepath.Dir(m[0]))
	}
	var sub, file string
	switch runtime.GOOS {
	case "windows":
		sub, file = "win/x86_64", "LibreOffice_"+cpoLOVersion+"_Win_x86-64.msi"
	case "linux":
		sub, file = "deb/x86_64", "LibreOffice_"+cpoLOVersion+"_Linux_x86-64_deb.tar.gz"
	default:
		return "", fmt.Errorf("no LibreOffice package for %s", runtime.GOOS)
	}
	url := cmp.Or(os.Getenv("DSH_E2E_LIBREOFFICE_BASE"), "https://download.documentfoundation.org/libreoffice/stable/"+cpoLOVersion) + "/" + sub + "/" + file
	pkg, staged := filepath.Join(dir, file), x+".partial"
	if err := errors.Join(os.RemoveAll(staged), os.MkdirAll(staged, 0o755)); err != nil {
		return "", err
	}
	defer func() { _ = errors.Join(os.Remove(pkg), os.Remove(pkg+".sha256"), os.RemoveAll(staged)) }()
	if _, err := cpoDownload(ctx, url+".sha256", pkg+".sha256"); err != nil {
		return "", err
	}
	published, _ := os.ReadFile(pkg + ".sha256")
	want, _, _ := strings.Cut(strings.TrimSpace(string(published)), " ")
	got, err := cpoDownload(ctx, url, pkg)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(got, want) {
		return "", fmt.Errorf("%s has SHA-256 %s; %s.sha256 publishes %q", file, got, url, want)
	}
	if runtime.GOOS == "windows" {
		err = cpoRun(ctx, "msiexec", "/a", pkg, "/qn", "TARGETDIR="+staged)
	} else if err = cpoRun(ctx, "tar", "-xzf", pkg, "-C", staged); err == nil {
		debs, _ := filepath.Glob(filepath.Join(staged, "*", "DEBS", "*.deb"))
		if len(debs) == 0 {
			err = errors.New("the package holds no DEBS/*.deb")
		}
		for _, deb := range debs {
			if err == nil {
				err = cpoRun(ctx, "dpkg-deb", "-x", deb, staged)
			}
		}
	}
	if err != nil {
		return "", err
	}
	if err := os.Rename(staged, x); err != nil {
		return "", err
	}
	if m, _ := filepath.Glob(pattern); len(m) > 0 {
		return m[0], cpoNSS(ctx, filepath.Dir(m[0]))
	}
	return "", fmt.Errorf("unpacking %s left no %s", file, pattern)
}

// cpoNSS supplies the NSS and NSPR libraries the official Linux packages link
// against but do not ship (libssl3.so, libnss3.so, libnspr4.so, ...) when the
// system has none: the distribution's libnss3 and libnspr4 packages are fetched
// with `apt-get download` (no root) and their libraries copied into program,
// which soffice.bin's RUNPATH ($ORIGIN) searches.
func cpoNSS(ctx context.Context, program string) error {
	if runtime.GOOS != "linux" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(program, "libssl3.so")); err == nil {
		return nil
	}
	if out, err := exec.CommandContext(ctx, "ldconfig", "-p").Output(); err == nil && strings.Contains(string(out), "libssl3.so ") {
		return nil
	}
	tmp, err := os.MkdirTemp("", "cpo-nss")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	get := exec.CommandContext(ctx, "apt-get", "download", "libnss3", "libnspr4")
	get.Dir = tmp
	if out, err := get.CombinedOutput(); err != nil {
		return fmt.Errorf("LibreOffice needs NSS (libssl3.so): apt-get download libnss3 libnspr4: %v\n%s", err, out)
	}
	debs, _ := filepath.Glob(filepath.Join(tmp, "*.deb"))
	root := filepath.Join(tmp, "x")
	for _, deb := range debs {
		if err := cpoRun(ctx, "dpkg-deb", "-x", deb, root); err != nil {
			return err
		}
	}
	libs, _ := filepath.Glob(filepath.Join(root, "usr", "lib", "*", "lib*.so"))
	if len(libs) == 0 {
		return errors.New("libnss3 and libnspr4 hold no libraries")
	}
	for _, lib := range libs {
		b, err := os.ReadFile(lib)
		if err == nil {
			err = os.WriteFile(filepath.Join(program, filepath.Base(lib)), b, 0o755)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// cpoDownload writes url to path and returns its SHA-256.
func cpoDownload(ctx context.Context, url, path string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), resp.Body)
	if err = errors.Join(err, f.Close()); err != nil {
		return "", fmt.Errorf("GET %s: %w", url, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func cpoRun(ctx context.Context, name string, args ...string) error {
	if out, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return nil
}

// cpoConsole is soffice's console program: on Windows soffice.exe answers
// --version in a message box that blocks until closed, while its soffice.com
// sibling writes to the console and waits for the work to finish.
func cpoConsole(path string) string {
	if com := strings.TrimSuffix(path, ".exe") + ".com"; runtime.GOOS == "windows" {
		if _, err := os.Stat(com); err == nil {
			return com
		}
	}
	return path
}

// cpoDeck converts cpoDeckFODP to a .pptx with soffice on a profile of its own.
func cpoDeck(ctx context.Context, path string) (string, error) {
	dir := filepath.Join(cpoTmp, "office")
	src := filepath.Join(dir, "deck.fodp")
	if err := errors.Join(os.MkdirAll(dir, 0o755), os.WriteFile(src, []byte(cpoDeckFODP), 0o644)); err != nil {
		return "", err
	}
	profile := "file:///" + strings.TrimPrefix(filepath.ToSlash(filepath.Join(dir, "profile")), "/")
	if err := cpoRun(ctx, cpoConsole(path), "--headless", "-env:UserInstallation="+profile, "--convert-to", "pptx", "--outdir", dir, src); err != nil {
		return "", err
	}
	deck := filepath.Join(dir, "deck.pptx")
	if fi, err := os.Stat(deck); err != nil || fi.Size() == 0 {
		return "", fmt.Errorf("the conversion wrote no %s: %v", deck, err)
	}
	return deck, nil
}

// cpoSofficePIDs lists the running soffice processes; a failed enumeration is
// an error, never an empty list.
func cpoSofficePIDs() (map[int]bool, error) {
	pids := map[int]bool{}
	if runtime.GOOS == "windows" {
		out, err := exec.Command("tasklist", "/FO", "CSV", "/NH").Output()
		if err != nil || !strings.Contains(string(out), `"`) {
			return nil, fmt.Errorf("tasklist listed no process: %v", err)
		}
		for _, m := range regexp.MustCompile(`(?im)^"soffice(?:\.bin|\.exe|\.com)?","(\d+)"`).FindAllStringSubmatch(string(out), -1) {
			pid, _ := strconv.Atoi(m[1])
			pids[pid] = true
		}
		return pids, nil
	}
	out, err := exec.Command("ps", "-eo", "pid=,comm=").Output()
	if err != nil || strings.TrimSpace(string(out)) == "" {
		return nil, fmt.Errorf("ps listed no process: %v", err)
	}
	for _, m := range regexp.MustCompile(`(?m)^\s*(\d+)\s+soffice(?:\.bin)?\s*$`).FindAllStringSubmatch(string(out), -1) {
		pid, _ := strconv.Atoi(m[1])
		pids[pid] = true
	}
	return pids, nil
}

// wheelOnRelease: python-runtime and clean-vm preflights, then the draft
// release's wheels and SHA256SUMS fetched and every wheel verified.
func (s *cpoState) wheelOnRelease(ctx context.Context) error {
	s.use("wheel", func() error {
		if err := cpoPip(); err != nil {
			return err
		}
		if err := cpoCleanVM(ctx); err != nil {
			return err
		}
		return s.fetchRelease(ctx)
	})
	return nil
}

// cpoCleanVM reaches this lane's clean VM over SSH: python answers
// `-m pip --version` and its shell finds no go (acceptance.goOnVM).
func cpoCleanVM(ctx context.Context) error {
	env := map[string]string{"linux": "DSH_CLEAN_VM_WSL", "windows": "DSH_CLEAN_VM_WIN"}[runtime.GOOS]
	alias := strings.TrimSpace(os.Getenv(env))
	if env == "" || alias == "" {
		return fmt.Errorf("%s is not set: E7 names this lane's clean VM's OpenSSH alias", cmp.Or(env, "the clean VM of "+runtime.GOOS))
	}
	for _, p := range []string{"gh", "ssh", "scp"} {
		if _, err := exec.LookPath(p); err != nil {
			return fmt.Errorf("%s is not on PATH", p)
		}
	}
	remote := func(args ...string) (string, int, error) {
		c, cancel := context.WithTimeout(ctx, cpoProbeTimeout)
		defer cancel()
		out, err := exec.CommandContext(c, "ssh", append([]string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", alias}, args...)...).Output()
		code := 0
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
			code, err = ee.ExitCode(), nil
		}
		if err == nil && code == 255 {
			err = fmt.Errorf("ssh to %s failed", alias)
		}
		return strings.TrimSpace(string(out)), code, err
	}
	pip := false
	for _, py := range []string{"python3", "python"} {
		out, code, err := remote(py, "-m", "pip", "--version")
		if err != nil {
			return err
		}
		if pip = code == 0 && strings.HasPrefix(out, "pip "); pip {
			break
		}
	}
	if !pip {
		return fmt.Errorf("clean VM %s: neither python3 nor python answers `-m pip --version`", alias)
	}
	if runtime.GOOS == "windows" {
		out, code, err := remote("where.exe", "go")
		if err == nil && code != 1 {
			err = fmt.Errorf("clean VM %s: `where.exe go` exited %d (%s): go is reachable or the search failed", alias, code, out)
		}
		return err
	}
	out, code, err := remote("command", "-v", "go")
	if err == nil && !((code == 1 || code == 127) && out == "") {
		err = fmt.Errorf("clean VM %s: `command -v go` exited %d (%s): go is reachable or the search failed", alias, code, out)
	}
	return err
}

func cpoSHA(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// fetchRelease downloads the wheels and SHA256SUMS of DSH_SCENARIO_PYSDK_RELEASE
// and keeps each wheel's verified SHA-256 for the record check.
func (s *cpoState) fetchRelease(ctx context.Context) error {
	var rel struct{ Repo, Tag string }
	if err := json.Unmarshal([]byte(os.Getenv("DSH_SCENARIO_PYSDK_RELEASE")), &rel); err != nil || rel.Repo == "" || rel.Tag == "" {
		return fmt.Errorf("DSH_SCENARIO_PYSDK_RELEASE is not {repo, tag}: %v", err)
	}
	dir := filepath.Join(cpoTmp, "release")
	out, err := exec.CommandContext(ctx, "gh", "release", "download", rel.Tag, "--repo", rel.Repo, "--pattern", "*.whl", "--pattern", "SHA256SUMS", "--dir", dir, "--clobber").CombinedOutput()
	if err != nil {
		return fmt.Errorf("gh release download %s %s: %v\n%s", rel.Repo, rel.Tag, err, out)
	}
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		return fmt.Errorf("the draft release has no SHA256SUMS: %v", err)
	}
	want := map[string]string{}
	for _, l := range strings.Split(string(sums), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			want[strings.TrimLeft(f[1], "*./")] = strings.ToLower(f[0])
		}
	}
	wheels, _ := filepath.Glob(filepath.Join(dir, "*.whl"))
	if len(wheels) == 0 {
		return fmt.Errorf("the draft release %s carries no wheel", rel.Tag)
	}
	s.tag, s.wheels = rel.Tag, map[string]string{}
	for _, w := range wheels {
		sum, err := cpoSHA(w)
		if err != nil {
			return err
		}
		if name := filepath.Base(w); want[name] != sum {
			return fmt.Errorf("%s has SHA-256 %s, SHA256SUMS says %q", name, sum, want[name])
		}
		s.wheels[filepath.Base(w)] = sum
	}
	return nil
}

// acpClient: the DSH_ACP_CLIENT command line, with harness-gate's probe agent
// in place of {agent}, sends initialize, which the agent answers; exit 0.
func (s *cpoState) acpClient() error {
	s.use("acp", func() error {
		lines, err := cpoSplit(os.Getenv("DSH_ACP_CLIENT"))
		if err != nil {
			return fmt.Errorf("DSH_ACP_CLIENT (E7: the provided ACP client): %w", err)
		}
		if len(lines) != 1 || !slices.Contains(lines[0], "{agent}") {
			return errors.New("DSH_ACP_CLIENT is not one command line with an {agent} argument (E7: the provided ACP client)")
		}
		gate := filepath.Join(cpoTmp, "bin", cpoExe("harness-gate"))
		if err := cpoGoBuild(filepath.Join(cpoHarnessDir(), "..", "..", "tools", "harness-gate"), ".", gate); err != nil {
			return err
		}
		report := filepath.Join(cpoTmp, "acp-probe.txt")
		var argv []string
		for _, a := range lines[0] {
			if a == "{agent}" {
				argv = append(argv, gate, "acp-probe-agent", "--report", report)
			} else {
				argv = append(argv, a)
			}
		}
		p, err := cpoStart(argv)
		if err != nil {
			return fmt.Errorf("the ACP client did not start: %v", err)
		}
		exitErr := p.close(cpoProbeTimeout)
		if got, _ := os.ReadFile(report); !strings.Contains(string(got), "initialize answered") {
			return fmt.Errorf("the ACP client sent the probe agent no initialize (client: %v)", exitErr)
		}
		return exitErr
	})
	return nil
}

// ---- When: the rows run ----

// runRows runs this lane's rows of the scenario's service. A failed preflight
// starts no body (the acceptance runner's rule): the runners then run with no
// operator input, and each must still report its required row failed, never
// skipped, while the row records the preflight failure.
func (s *cpoState) runRows() error {
	svc := cpoServices[s.key]
	if err := cpoWiring(svc.rows); err != nil {
		return fmt.Errorf("wiring: %w", err)
	}
	var rows, runners []string
	for _, r := range svc.rows {
		if cpoOnLane(r) {
			rows, runners = append(rows, r), append(runners, cpoRunners[r])
		}
	}
	env := cpoChildEnv()
	if s.pre != "" {
		env = cpoWithoutInputs(env)
	} else {
		env = append(env, s.env...)
	}
	got, out, runErr := cpoGoTest(env, runners, rows)
	for _, r := range rows {
		row, ok := got[r]
		var res string
		switch {
		case !ok:
			res = fmt.Sprintf("fail (no row reported; child go test: %v)\n%s", runErr, cpoFailure(out, cpoRunners[r]))
		case row.Result == scenario.Skipped:
			res = "skip (" + row.Reason + "): a required row may never skip"
		case row.Result != scenario.Passed:
			res = "fail (" + cmp.Or(row.Reason, cpoFailure(out, cpoRunners[r])) + ")"
		case runErr != nil:
			res = fmt.Sprintf("fail (reported passed, but the child go test failed: %v)\n%s", runErr, cpoFailure(out, cpoRunners[r]))
		default:
			res = "pass"
		}
		if s.pre != "" {
			if row.Result != scenario.Failed || !strings.Contains(out, r+": required scenario skipped") {
				res = "fail (" + s.pre + "); without its inputs the runner did not fail as required: " + res
			} else {
				res = "fail (" + s.pre + ")"
			}
		}
		s.results[r] = res
	}
	return nil
}

// ---- Thens ----

func (s *cpoState) rowsRecord(list, want string) error {
	var bad []string
	ran := 0
	for _, r := range strings.Split(list, ",") {
		r = strings.TrimSpace(r)
		if !cpoOnLane(r) {
			continue // the other lane's evidence
		}
		ran++
		if got := s.results[r]; got != want {
			bad = append(bad, fmt.Sprintf("%s records %q on %s, want %q", r, cmp.Or(got, "nothing"), runtime.GOOS, want))
		}
	}
	if ran == 0 {
		return fmt.Errorf("none of %s runs on %s", list, runtime.GOOS)
	}
	if len(bad) > 0 {
		return errors.New(strings.Join(bad, "\n"))
	}
	return nil
}

func (s *cpoState) noSoffice() error {
	if s.soffice == nil {
		return fmt.Errorf("no soffice baseline was taken (%s)", cmp.Or(s.pre, "no preflight ran"))
	}
	now, err := cpoSofficePIDs()
	if err != nil {
		return err
	}
	var left []int
	for pid := range now {
		if !s.soffice[pid] {
			left = append(left, pid)
		}
	}
	if len(left) > 0 {
		slices.Sort(left)
		return fmt.Errorf("soffice processes %v remain after 39.18", left)
	}
	return nil
}

// recordListsSHA: DSH_SCENARIO_PYSDK_RECORD ("<tag> <machine> <file> <sha256>"
// lines) lists every wheel of the draft release with the SHA-256 verified
// against its SHA256SUMS.
func (s *cpoState) recordListsSHA() error {
	if len(s.wheels) == 0 {
		return fmt.Errorf("no wheel of the draft release was fetched and verified (%s)", cmp.Or(s.pre, "no preflight ran"))
	}
	path := os.Getenv("DSH_SCENARIO_PYSDK_RECORD")
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("wheel record %q: %w", path, err)
	}
	listed := map[string]bool{}
	for _, l := range regexp.MustCompile(`(?m)^(\S+) \S+ (\S+\.whl) ([0-9a-f]{64})\s*$`).FindAllStringSubmatch(string(data), -1) {
		if l[1] == s.tag {
			listed[l[2]+" "+l[3]] = true
		}
	}
	for name, sum := range s.wheels {
		if !listed[name+" "+sum] {
			return fmt.Errorf("the record lists no %s %s %s line", s.tag, name, sum)
		}
	}
	return nil
}

func InitializeScenario_platform_acceptance_on_real_systems_connector_plugin_office_acp_and_python_scenarios(ctx *godog.ScenarioContext) {
	s := &cpoState{}
	ctx.Step(`^operator MCP servers and the test plugin$`, s.mcpServers)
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
	// On Linux a workspace-write sandbox mounts a private /tmp: the provisioned
	// MCP servers a plugin entry starts must live where a confined process sees
	// them, so the suite's files go to the user cache there.
	if runtime.GOOS == "linux" {
		cache, err := os.UserCacheDir()
		if err == nil {
			err = os.MkdirAll(cache, 0o755)
		}
		if err == nil {
			cpoTmp, err = os.MkdirTemp(cache, "dsh-e2e-cpo-")
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(cpoTmp) })
	}
	cpoDeadline, _ = t.Deadline()
	suite := godog.TestSuite{
		Name:                "platform_acceptance_on_real_systems_connector_plugin_office_acp_and_python_scenarios",
		ScenarioInitializer: InitializeScenario_platform_acceptance_on_real_systems_connector_plugin_office_acp_and_python_scenarios,
		Options:             &godog.Options{Format: "pretty", Paths: []string{"platform_acceptance_on_real_systems_connector_plugin_office_acp_and_python_scenarios.feature"}, TestingT: t},
	}
	if suite.Run() != 0 {
		t.Fatal("godog scenarios failed")
	}
}

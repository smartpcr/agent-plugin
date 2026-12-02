//go:build e2e

package e2e

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cucumber/godog"
)

// ussImplSubject names the stage's implementation commit; its first parent is the
// pre-swap commit.
const ussImplSubject = "[impl] UI and search typeassert with claudestandin spawn"

const (
	ussGoldenBaseline = "testdata/exceptions_baseline.golden"
	ussGoldenAfter    = "testdata/exceptions_after_s2.golden"
	ussStandinPkg     = "internal/testkit/claudestandin"
	ussRecordEnv      = "CLAUDESTANDIN_TEST_RECORD"
	ussURLEnv         = "CLAUDESTANDIN_URL"
)

// ussTmp is the suite's temp dir: the gate binary and the built programs live there.
var ussTmp string

func ussRepoRoot() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(root, "tools", "harness-gate", "go.mod")); err != nil {
		return "", fmt.Errorf("%s is not the repository root: %w", root, err)
	}
	return root, nil
}

func ussModuleRoot() (string, error) {
	root, err := ussRepoRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "src", "harness"), nil
}

func ussExe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// ussTool is name from this test's GOROOT, or from PATH; a missing tool fails the
// scenario, never skips it.
func ussTool(name string) (string, error) {
	if root := runtime.GOROOT(); root != "" {
		p := filepath.Join(root, "bin", ussExe(name))
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("fail (preflight: go-toolchain): no %s in GOROOT or on PATH", name)
}

// ussEnv is the parent environment with the workspace off and kv set.
func ussEnv(kv ...string) []string {
	set := append([]string{"GOWORK=off"}, kv...)
	keys := make([]string, 0, len(set))
	for _, s := range set {
		k, _, _ := strings.Cut(s, "=")
		keys = append(keys, strings.ToUpper(k))
	}
	var env []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if !slices.Contains(keys, strings.ToUpper(k)) {
			env = append(env, e)
		}
	}
	return append(env, set...)
}

// ussResult is one finished program: its exit code and outputs.
type ussResult struct {
	code           int
	stdout, stderr string
}

// ussExec runs prog in dir with env and stdin; err is only a failure to start.
func ussExec(dir string, env []string, stdin string, prog string, args ...string) (ussResult, error) {
	cmd := exec.Command(prog, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	res := ussResult{stdout: out.String(), stderr: errb.String()}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		res.code = exit.ExitCode()
		return res, nil
	case err != nil:
		res.code = -1
		return res, err
	}
	return res, nil
}

// ussRun runs prog with combined output.
func ussRun(dir string, env []string, prog string, args ...string) (string, int, error) {
	r, err := ussExec(dir, env, "", prog, args...)
	return r.stdout + r.stderr, r.code, err
}

func ussGo(dir string, env []string, args ...string) (string, int, error) {
	tool, err := ussTool("go")
	if err != nil {
		return "", -1, err
	}
	return ussRun(dir, env, tool, args...)
}

func ussGit(dir string, args ...string) (string, int, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return "", -1, fmt.Errorf("fail (preflight: git): %w", err)
	}
	return ussRun(dir, ussEnv(), git, args...)
}

// ussImplCommit is the stage's implementation commit on HEAD.
func ussImplCommit(root string) (string, error) {
	out, code, err := ussGit(root, "log", "-1", "--format=%H", "--fixed-strings", "--grep="+ussImplSubject, "HEAD")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if code != 0 || sha == "" {
		return "", fmt.Errorf("no commit %q on HEAD (git exit %d): %s", ussImplSubject, code, out)
	}
	return sha, nil
}

// ---------------------------------------------------------------- gate run

type ussFinding struct {
	file, msg string // file relative to the module, slash separated
	line      int
}

type ussVetStep struct {
	module   string
	tags     string
	vettool  bool
	ok       bool
	findings []ussFinding
}

type ussGateRun struct {
	output      string
	exit        int
	gofmtPassed bool
	exceptions  string
	steps       []ussVetStep
	err         error
}

var (
	ussBuildOnce sync.Once
	ussGateBin   string
	ussBuildErr  error
	ussGateOnce  sync.Once
	ussGateRes   ussGateRun

	ussStepRe    = regexp.MustCompile(`^(ok|FAIL) +([^:]+): go vet (-tags=\S*)( -vettool=\S+)? \./\.\.\.$`)
	ussFindingRe = regexp.MustCompile(`^(.+?\.go):(\d+):\d+: (.*)$`)
)

func ussBuildGate() (string, error) {
	ussBuildOnce.Do(func() {
		root, err := ussRepoRoot()
		if err != nil {
			ussBuildErr = err
			return
		}
		bin := filepath.Join(ussTmp, "hg.exe")
		out, code, err := ussGo(root, ussEnv(), "-C", filepath.Join(root, "tools", "harness-gate"), "build", "-o", bin, ".")
		switch {
		case err != nil:
			ussBuildErr = err
		case code != 0:
			ussBuildErr = fmt.Errorf("GOWORK=off go -C tools/harness-gate build exited %d:\n%s", code, out)
		default:
			ussGateBin = bin
		}
	})
	return ussGateBin, ussBuildErr
}

// ussRelToModule makes a finding's file relative to its module, slash separated,
// whether the gate printed it relative or absolute.
func ussRelToModule(module, file string) string {
	f := strings.TrimPrefix(filepath.ToSlash(file), "./")
	mod := "/" + strings.Trim(filepath.ToSlash(module), "/") + "/"
	if i := strings.LastIndex(f, mod); i >= 0 {
		return f[i+len(mod):]
	}
	return f
}

// ussGate runs gates 1 and 2 of the harness gate (hg.exe --through vet) once for
// the suite. It is never the full gate.
func ussGate() *ussGateRun {
	ussGateOnce.Do(func() {
		r := &ussGateRes
		bin, err := ussBuildGate()
		if err != nil {
			r.err = err
			return
		}
		root, err := ussRepoRoot()
		if err != nil {
			r.err = err
			return
		}
		r.output, r.exit, r.err = ussRun(root, ussEnv(), bin, "--root", root, "--through", "vet")
		if r.err != nil {
			return
		}
		var cur *ussVetStep
		sc := bufio.NewScanner(strings.NewReader(r.output))
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			line := strings.TrimRight(sc.Text(), "\r")
			switch {
			case line == "harness-gate: PASS gofmt" || strings.HasPrefix(line, "harness-gate: PASS gofmt "):
				r.gofmtPassed = true
				cur = nil
			case strings.HasPrefix(line, "exceptions: "):
				r.exceptions = line
				cur = nil
			case strings.HasPrefix(line, "harness-gate: "):
				cur = nil
			default:
				if m := ussStepRe.FindStringSubmatch(line); m != nil {
					r.steps = append(r.steps, ussVetStep{module: m[2], tags: m[3], vettool: m[4] != "", ok: m[1] == "ok"})
					cur = &r.steps[len(r.steps)-1]
					continue
				}
				if m := ussFindingRe.FindStringSubmatch(line); m != nil && cur != nil {
					n, _ := strconv.Atoi(m[2])
					cur.findings = append(cur.findings, ussFinding{file: ussRelToModule(cur.module, m[1]), line: n, msg: m[3]})
				}
			}
		}
	})
	return &ussGateRes
}

// ---------------------------------------------------------------- built programs

// ussStubMCPSource is the stub listing MCP server: it answers initialize and
// tools/list with the tools alpha and beta, recording its start and its end of
// input, as the claudestandin package's mcp test role does.
const ussStubMCPSource = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func record(s string) {
	f, err := os.OpenFile(os.Getenv("` + ussRecordEnv + `"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(s + "\n")
	_ = f.Close()
}

func main() {
	record("started")
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var req struct {
			ID     *int   ` + "`json:\"id\"`" + `
			Method string ` + "`json:\"method\"`" + `
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || req.ID == nil {
			continue
		}
		switch req.Method {
		case "tools/list":
			fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"tools\":[{\"name\":\"alpha\"},{\"name\":\"beta\"}]}}\n", *req.ID)
		default:
			fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{}}\n", *req.ID)
		}
	}
	record("exited")
}
`

// ussPrograms are the three programs the claudestandin scenarios run.
type ussPrograms struct {
	stub, pre, post string
}

var (
	ussProgOnce sync.Once
	ussProg     ussPrograms
	ussProgErr  error
)

// ussBuildStandalone builds the single stdlib-only file src as a program in dir.
func ussBuildStandalone(dir, src, name string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		return "", err
	}
	bin := filepath.Join(dir, ussExe(name))
	out, code, err := ussGo(dir, ussEnv("GO111MODULE=on", "GOFLAGS="), "build", "-o", bin, "main.go")
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("go build %s exited %d:\n%s", name, code, out)
	}
	return bin, nil
}

// ussBuildPrograms builds the stub MCP server, the pre-swap claudestandin (its
// main.go at the stage commit's parent, which imported only the standard library)
// and the post-swap claudestandin from this tree.
func ussBuildPrograms() (ussPrograms, error) {
	ussProgOnce.Do(func() {
		root, err := ussRepoRoot()
		if err != nil {
			ussProgErr = err
			return
		}
		mod := filepath.Join(root, "src", "harness")
		if ussProg.stub, err = ussBuildStandalone(filepath.Join(ussTmp, "stubmcp"), ussStubMCPSource, "stubmcp"); err != nil {
			ussProgErr = err
			return
		}
		impl, err := ussImplCommit(root)
		if err != nil {
			ussProgErr = err
			return
		}
		pre, code, err := ussGit(root, "show", impl+"^1:src/harness/"+ussStandinPkg+"/main.go")
		if err != nil || code != 0 {
			ussProgErr = fmt.Errorf("git show of the pre-swap main.go exited %d (%v): %s", code, err, pre)
			return
		}
		if !strings.Contains(pre, `"os/exec"`) || strings.Contains(pre, "github.com/smartpcr/") {
			ussProgErr = errors.New("the pre-swap claudestandin main.go is not the stdlib-only os/exec version")
			return
		}
		post, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(ussStandinPkg), "main.go"))
		if err != nil {
			ussProgErr = err
			return
		}
		if bytes.Contains(post, []byte(`"os/exec"`)) || !bytes.Contains(post, []byte("subprocess.Start(")) {
			ussProgErr = errors.New("the post-swap claudestandin main.go still imports os/exec or does not start through subprocess.Start")
			return
		}
		if ussProg.pre, err = ussBuildStandalone(filepath.Join(ussTmp, "standin-pre"), pre, "claudestandin"); err != nil {
			ussProgErr = err
			return
		}
		bin := filepath.Join(ussTmp, "standin-post", ussExe("claudestandin"))
		out, code, err := ussGo(mod, ussEnv(), "build", "-o", bin, "./"+ussStandinPkg)
		if err != nil || code != 0 {
			ussProgErr = fmt.Errorf("go build ./%s exited %d (%v):\n%s", ussStandinPkg, code, err, out)
			return
		}
		ussProg.post = bin
	})
	return ussProg, ussProgErr
}

// ussRunRec is one posted run as the response server decoded it.
type ussRunRec struct {
	Args  []string `json:"args"`
	Stdin string   `json:"stdin"`
	Tools []string `json:"tools"`
}

// ussStream is the canned answer, the same the package's unit test serves.
const ussStream = `{"type":"system","subtype":"init","session_id":"{{session_id}}","cwd":"{{cwd}}","tools":"{{tools}}","mcp_servers":"{{mcp_servers}}","claude_code_version":"{{version}}"}
{"type":"assistant","session_id":"{{session_id}}","message":{"role":"assistant","content":[{"type":"text","text":"hi"}]}}
{"type":"result","subtype":"success","session_id":"{{session_id}}","result":"hi"}
`

type ussAnswers struct {
	mu   sync.Mutex
	runs []ussRunRec
}

func (a *ussAnswers) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var got ussRunRec
	if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	a.mu.Lock()
	a.runs = append(a.runs, got)
	a.mu.Unlock()
	_, _ = w.Write([]byte(ussStream))
}

func (a *ussAnswers) seen() []ussRunRec {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.runs)
}

// ussStandinRun is one run of a claudestandin build.
type ussStandinRun struct {
	name   string // pre-swap or post-swap
	dir    string
	record string
	res    ussResult
}

// ---------------------------------------------------------------- state

type ussState struct {
	root string
	gate *ussGateRun

	// renderer
	renderTest string
	renderOut  string

	// claudestandin
	prog    ussPrograms
	answers *ussAnswers
	srv     *httptest.Server
	url     string
	cfgCmd  string // the command the config names; "" means the stub
	runs    []ussStandinRun
	scratch string

	// race
	cmdOut  string
	cmdCode int

	// ledger
	baseline string
	growth   int // unsafe directives the stage commit added
}

func (s *ussState) close() {
	if s.srv != nil {
		s.srv.Close()
	}
}

// ---------------------------------------------------------------- S2 vet

func (s *ussState) windowsBranchWithHg() error {
	if runtime.GOOS != "windows" {
		return fmt.Errorf("fail (preflight: windows-host): Stage 1.2's slice includes _windows.go files that compile only on Windows; this host is %s", runtime.GOOS)
	}
	root, err := ussRepoRoot()
	if err != nil {
		return err
	}
	s.root = root
	impl, err := ussImplCommit(root)
	if err != nil {
		return err
	}
	if _, code, err := ussGit(root, "merge-base", "--is-ancestor", impl, "HEAD"); err != nil || code != 0 {
		return fmt.Errorf("the stage commit %s is not on HEAD (exit %d, %v)", impl, code, err)
	}
	_, err = ussBuildGate()
	return err
}

func (s *ussState) eighteenVetRuns() error {
	s.gate = ussGate()
	if s.gate.err != nil {
		return s.gate.err
	}
	if !s.gate.gofmtPassed {
		return fmt.Errorf("gate 1 (gofmt) did not pass, so gate 2 never ran:\n%s", s.gate.output)
	}
	got := map[string]bool{}
	for _, st := range s.gate.steps {
		got[fmt.Sprintf("%s %s %t", filepath.ToSlash(st.module), st.tags, st.vettool)] = true
	}
	if len(s.gate.steps) != 18 || len(got) != 18 {
		return fmt.Errorf("the vet gate ran %d vet steps (%d distinct), want 18:\n%s", len(s.gate.steps), len(got), s.gate.output)
	}
	for _, mod := range []string{"src/go", "src/sdk", "src/harness"} {
		for _, tags := range []string{"-tags=", "-tags=replay,scenario,bench", "-tags=e2e"} {
			for _, tool := range []bool{false, true} {
				if k := fmt.Sprintf("%s %s %t", mod, tags, tool); !got[k] {
					return fmt.Errorf("the vet gate did not run %q:\n%s", k, s.gate.output)
				}
			}
		}
	}
	return nil
}

func (s *ussState) nineStandardRunsPass() error {
	n := 0
	for _, st := range s.gate.steps {
		if st.vettool {
			continue
		}
		n++
		if !st.ok {
			return fmt.Errorf("standard go vet %s in %s failed: %v", st.tags, st.module, st.findings)
		}
	}
	if n != 9 {
		return fmt.Errorf("%d standard runs, want 9", n)
	}
	return nil
}

// ussInS2 is the S2 predicate over a file relative to src/harness.
func ussInS2(f string) bool {
	test := strings.HasSuffix(f, "_test.go")
	switch {
	case strings.HasPrefix(f, "internal/ui/"):
		return !test
	case strings.HasPrefix(f, "internal/util/search/") && !strings.Contains(strings.TrimPrefix(f, "internal/util/search/"), "/"):
		return !test
	case strings.HasPrefix(f, ussStandinPkg+"/"):
		return true
	case strings.HasPrefix(f, "test/e2e/") && strings.HasSuffix(f, "/s510_capture_windows_test.go"):
		return true
	}
	return false
}

func (s *ussState) harnessToolFindings(keep func(ussFinding) bool) ([]string, int) {
	var bad []string
	tool := 0
	for _, st := range s.gate.steps {
		if !st.vettool {
			continue
		}
		tool++
		if filepath.ToSlash(st.module) != "src/harness" {
			continue
		}
		for _, f := range st.findings {
			if keep(f) {
				bad = append(bad, fmt.Sprintf("src/harness/%s:%d (%s): %s", f.file, f.line, st.tags, f.msg))
			}
		}
	}
	return bad, tool
}

func (s *ussState) noS2Finding() error {
	bad, tool := s.harnessToolFindings(func(f ussFinding) bool {
		return ussInS2(f.file) && (strings.Contains(f.msg, "DH-ADR-TOOLCHAIN-8") || strings.Contains(f.msg, "SP-12"))
	})
	if tool != 9 {
		return fmt.Errorf("%d vettool runs, want 9", tool)
	}
	if len(bad) > 0 {
		return fmt.Errorf("DH-ADR-TOOLCHAIN-8 or SP-12 findings remain in the S2 slice:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ussUnsafeFiles are the two unsafe imports of the slice and the Windows API each
// directive must name.
var ussUnsafeFiles = map[string][]string{
	"internal/util/search/source_windows.go":               {"NtCreateFile", "GetFileInformationByHandleEx"},
	"test/e2e/harness-DSH-M3/s510_capture_windows_test.go": {"CreateToolhelp32Snapshot", "GetExtendedTcpTable"},
}

func (s *ussState) unsafeFilesClean() error {
	bad, _ := s.harnessToolFindings(func(f ussFinding) bool {
		_, ok := ussUnsafeFiles[f.file]
		return ok
	})
	if len(bad) > 0 {
		return fmt.Errorf("the unsafe-import files still carry findings:\n%s", strings.Join(bad, "\n"))
	}
	mod := filepath.Join(s.root, "src", "harness")
	for rel, apis := range ussUnsafeFiles {
		if err := ussCheckUnsafeDirective(mod, rel, apis); err != nil {
			return err
		}
	}
	return nil
}

// ussCheckUnsafeDirective requires the "unsafe" import of rel to sit directly under
// a //lint:ignore typeassert directive whose reason names each of apis.
func ussCheckUnsafeDirective(mod, rel string, apis []string) error {
	b, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != `"unsafe"` {
			continue
		}
		if i == 0 || !strings.HasPrefix(strings.TrimSpace(lines[i-1]), "//lint:ignore typeassert ") {
			return fmt.Errorf("%s:%d: the unsafe import has no //lint:ignore typeassert directive above it", rel, i+1)
		}
		for _, api := range apis {
			if !strings.Contains(lines[i-1], api) {
				return fmt.Errorf("%s:%d: the directive's reason does not name %s: %q", rel, i, api, lines[i-1])
			}
		}
		return nil
	}
	return fmt.Errorf("%s has no \"unsafe\" import", rel)
}

// ---------------------------------------------------------------- renderer

var (
	ussRenderOnce sync.Once
	ussRenderOut  string
	ussRenderCode int
	ussRenderErr  error
)

// ussRenderTests are the internal tests of the renderer's node-kind checks; they
// reach the unexported (*nodes) funcs and (*Renderer).html, which this package cannot.
var ussRenderTests = []string{"TestRendererFuncRejectsWrongNode", "TestHTMLPropagatesRendererError", "TestMarkdownFallsBackToEscapedText"}

func ussRender() (string, int, error) {
	ussRenderOnce.Do(func() {
		mod, err := ussModuleRoot()
		if err != nil {
			ussRenderErr = err
			return
		}
		ussRenderOut, ussRenderCode, ussRenderErr = ussGo(mod, ussEnv(), "test", "-v",
			"-run", "^("+strings.Join(ussRenderTests, "|")+")$", "./internal/ui/render/")
	})
	return ussRenderOut, ussRenderCode, ussRenderErr
}

func (s *ussState) headingWithNonHeading() error {
	return s.renderSource(`return ast.WalkStop, errUnexpectedNode(n)`, `h, ok := n.(*ast.Heading)`)
}

func (s *ussState) misdispatchingRenderer() error {
	mod, err := ussModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(mod, "internal", "ui", "render", "markdown_internal_test.go"))
	if err != nil {
		return err
	}
	if !bytes.Contains(b, []byte("reg.Register(ast.KindParagraph, m.n.heading)")) {
		return errors.New("markdown_internal_test.go does not map ast.KindParagraph to (*nodes).heading")
	}
	return s.renderSource(`return ast.WalkStop, errUnexpectedNode(n)`)
}

// renderSource requires markdown.go to carry each needle and no unchecked node
// assertion of the renderer funcs.
func (s *ussState) renderSource(needles ...string) error {
	mod, err := ussModuleRoot()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join(mod, "internal", "ui", "render", "markdown.go"))
	if err != nil {
		return err
	}
	for _, n := range append([]string{`var errNodeKind = errors.New(`}, needles...) {
		if !bytes.Contains(b, []byte(n)) {
			return fmt.Errorf("internal/ui/render/markdown.go lacks %q", n)
		}
	}
	for _, old := range []string{"n.(*ast.Heading).Level", "n.(*ast.RawHTML).Segments", "n.(*ast.Link).Destination"} {
		if bytes.Contains(b, []byte(old)) {
			return fmt.Errorf("internal/ui/render/markdown.go still asserts %q unchecked", old)
		}
	}
	return nil
}

func (s *ussState) renderTestRuns(name string) error {
	if !slices.Contains(ussRenderTests, name) {
		return fmt.Errorf("%s is not one of the stage's renderer tests %v", name, ussRenderTests)
	}
	s.renderTest = name
	out, _, err := ussRender()
	s.renderOut = out
	return err
}

func (s *ussState) renderTestPasses() error {
	if !regexp.MustCompile(`(?m)^--- PASS: ` + regexp.QuoteMeta(s.renderTest) + ` `).MatchString(s.renderOut) {
		return fmt.Errorf("%s did not pass:\n%s", s.renderTest, s.renderOut)
	}
	if regexp.MustCompile(`(?m)^--- (FAIL|SKIP): ` + regexp.QuoteMeta(s.renderTest) + ` `).MatchString(s.renderOut) {
		return fmt.Errorf("%s failed or skipped:\n%s", s.renderTest, s.renderOut)
	}
	return nil
}

// ---------------------------------------------------------------- claudestandin

func (s *ussState) startServer() error {
	prog, err := ussBuildPrograms()
	if err != nil {
		return err
	}
	s.prog = prog
	s.answers = &ussAnswers{}
	s.srv = httptest.NewServer(s.answers)
	s.url = s.srv.URL
	s.scratch, err = os.MkdirTemp(ussTmp, "scenario-")
	return err
}

func (s *ussState) stubAndServer() error {
	s.cfgCmd = ""
	return s.startServer()
}

func (s *ussState) missingCommandAndServer() error {
	if err := s.startServer(); err != nil {
		return err
	}
	s.cfgCmd = filepath.Join(s.scratch, ussExe("missing"))
	if _, err := os.Stat(s.cfgCmd); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s exists", s.cfgCmd)
	}
	return nil
}

// mcpConfig writes an --mcp-config whose stdio server dsh is the stub (or the
// scenario's command), recording to record.
func (s *ussState) mcpConfig(name, record string) (string, error) {
	cmd := s.cfgCmd
	if cmd == "" {
		cmd = s.prog.stub
	}
	b, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"dsh": map[string]any{
		"type": "stdio", "command": cmd, "args": []string{},
		"env": map[string]string{ussRecordEnv: record},
	}}})
	if err != nil {
		return "", err
	}
	p := filepath.Join(s.scratch, name+"-mcp.json")
	return p, os.WriteFile(p, b, 0o600)
}

func (s *ussState) runStandin(name, bin string, args ...string) error {
	dir := filepath.Join(s.scratch, name+"-cwd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	res, err := ussExec(dir, ussEnv(ussURLEnv+"="+s.url), "hello", bin, args...)
	if err != nil {
		return fmt.Errorf("%s claudestandin did not start: %w", name, err)
	}
	s.runs = append(s.runs, ussStandinRun{name: name, dir: dir, record: filepath.Join(s.scratch, name+"-record"), res: res})
	return nil
}

func (s *ussState) runBothWithConfig() error {
	for _, b := range []struct{ name, bin string }{{"pre-swap", s.prog.pre}, {"post-swap", s.prog.post}} {
		cfg, err := s.mcpConfig(b.name, filepath.Join(s.scratch, b.name+"-record"))
		if err != nil {
			return err
		}
		args := []string{"--mcp-config", cfg, "-p"}
		if s.cfgCmd == "" {
			args = []string{"--mcp-config", cfg, "--session-id", "s-1", "-p"}
		}
		if err := s.runStandin(b.name, b.bin, args...); err != nil {
			return err
		}
	}
	return nil
}

func (s *ussState) eachExits0AndServerSawRun() error {
	if len(s.runs) != 2 {
		return fmt.Errorf("%d runs, want the pre-swap and post-swap runs", len(s.runs))
	}
	for _, r := range s.runs {
		if r.res.code != 0 {
			return fmt.Errorf("%s exit %d, stderr %q", r.name, r.res.code, r.res.stderr)
		}
	}
	seen := s.answers.seen()
	if len(seen) != 2 {
		return fmt.Errorf("the server saw %d runs, want 2: %+v", len(seen), seen)
	}
	wantTools := []string{"mcp__dsh__alpha", "mcp__dsh__beta"}
	for i, got := range seen {
		cfg := filepath.Join(s.scratch, s.runs[i].name+"-mcp.json")
		wantArgs := []string{"--mcp-config", cfg, "--session-id", "s-1", "-p"}
		if !slices.Equal(got.Args, wantArgs) || got.Stdin != "hello" || !slices.Equal(got.Tools, wantTools) {
			return fmt.Errorf("%s: the server saw %+v, want Run{Args: %v, Stdin: \"hello\", Tools: %v}", s.runs[i].name, got, wantArgs, wantTools)
		}
	}
	return nil
}

func ussGoldenFile(name string) (string, error) {
	mod, err := ussModuleRoot()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(ussStandinPkg), "testdata", name))
	if err != nil {
		return "", err
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n"), nil
}

func (s *ussState) stdoutEqualsGolden() error {
	want, err := ussGoldenFile("stream.golden.jsonl")
	if err != nil {
		return err
	}
	var outs []string
	for _, r := range s.runs {
		cwd, err := json.Marshal(r.dir)
		if err != nil {
			return err
		}
		got := strings.ReplaceAll(r.res.stdout, string(cwd), `"<CWD>"`)
		if got != want {
			return fmt.Errorf("%s stdout:\n%s\nwant testdata/stream.golden.jsonl:\n%s", r.name, got, want)
		}
		outs = append(outs, got)
	}
	if outs[0] != outs[1] {
		return errors.New("the pre-swap and post-swap streams differ")
	}
	return nil
}

func (s *ussState) recordStartedExited() error {
	for _, r := range s.runs {
		rec, err := os.ReadFile(r.record)
		if err != nil {
			return fmt.Errorf("%s: %w", r.name, err)
		}
		if got := strings.ReplaceAll(string(rec), "\r\n", "\n"); got != "started\nexited\n" {
			return fmt.Errorf("%s listing server record = %q, want started then exited", r.name, got)
		}
	}
	return nil
}

func (s *ussState) eachStartFailure() error {
	if len(s.runs) != 2 {
		return fmt.Errorf("%d runs, want the pre-swap and post-swap runs", len(s.runs))
	}
	golden, err := ussGoldenFile("start_failure.golden.txt")
	if err != nil {
		return err
	}
	prefix := strings.TrimSuffix(golden, "\n")
	if prefix != "claudestandin: listing server:" {
		return fmt.Errorf("testdata/start_failure.golden.txt is %q", golden)
	}
	for _, r := range s.runs {
		stderr := strings.TrimRight(strings.ReplaceAll(r.res.stderr, "\r\n", "\n"), "\n")
		if r.res.code != 1 || r.res.stdout != "" || !strings.HasPrefix(stderr, prefix) || strings.Contains(stderr, "\n") {
			return fmt.Errorf("%s: exit %d, stdout %q, stderr %q; want 1, none and one line starting %q", r.name, r.res.code, r.res.stdout, r.res.stderr, prefix)
		}
		if _, err := os.Stat(r.record); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s: a listing server ran (record file %s exists)", r.name, r.record)
		}
	}
	return nil
}

func (s *ussState) serverNeverCalled() error {
	if seen := s.answers.seen(); len(seen) != 0 {
		return fmt.Errorf("the response server was called: %+v", seen)
	}
	return nil
}

func (s *ussState) closedListener() error {
	prog, err := ussBuildPrograms()
	if err != nil {
		return err
	}
	s.prog = prog
	if s.scratch, err = os.MkdirTemp(ussTmp, "scenario-"); err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	s.url = "http://" + ln.Addr().String()
	return ln.Close()
}

func (s *ussState) runPostWithP() error {
	return s.runStandin("post-swap", s.prog.post, "-p")
}

func (s *ussState) postFailure() error {
	r := s.runs[len(s.runs)-1]
	if r.res.code != 1 || !strings.HasPrefix(r.res.stderr, "claudestandin:") {
		return fmt.Errorf("exit %d, stderr %q; want 1 and claudestandin:", r.res.code, r.res.stderr)
	}
	return nil
}

// ---------------------------------------------------------------- race

// ussRacePkgs is the stage's -race set (the Setup's Stage 1.2 command).
var ussRacePkgs = []string{
	"internal/ui",
	"internal/ui/composer",
	"internal/ui/interaction",
	"internal/ui/keys",
	"internal/ui/render",
	"internal/ui/theme",
	"internal/ui/transcript",
	"internal/util/search",
	"internal/testkit/claudestandin",
}

var (
	ussRaceOnce sync.Once
	ussRaceOut  string
	ussRaceCode int
	ussRaceErr  error
)

// ussRace runs the stage's -race set once, fresh (-count=1, never the test
// cache), and only after the gate's vet runs have finished so wall-clock-bounded
// tests in the race set do not compete with the gate's go vet processes.
func ussRace() (string, int, error) {
	ussRaceOnce.Do(func() {
		ussGate()
		mod, err := ussModuleRoot()
		if err != nil {
			ussRaceErr = err
			return
		}
		args := []string{"test", "-race", "-count=1"}
		for _, p := range ussRacePkgs {
			args = append(args, "./"+p)
		}
		ussRaceOut, ussRaceCode, ussRaceErr = ussGo(mod, ussEnv("CGO_ENABLED=1"), args...)
	})
	return ussRaceOut, ussRaceCode, ussRaceErr
}

// ussCCompiler is the cCompilerPreflight: -race needs cgo's C compiler; a missing
// one fails the scenario, never skips it.
func ussCCompiler(mod string) error {
	out, code, err := ussGo(mod, ussEnv("CGO_ENABLED=1"), "env", "CC")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("go env CC exited %d: %s", code, out)
	}
	cc := strings.TrimSpace(out)
	if f := strings.Fields(cc); len(f) > 0 {
		cc = f[0]
	}
	if _, err := exec.LookPath(cc); err != nil {
		return fmt.Errorf("fail (preflight: c-compiler): no C compiler %q on PATH for -race: %w", cc, err)
	}
	return nil
}

func (s *ussState) convertedCode() error {
	mod, err := ussModuleRoot()
	if err != nil {
		return err
	}
	for rel, needle := range map[string]string{
		"internal/ui/composer/routes.go":            "web.FormAs[",
		"internal/ui/interaction/questionroutes.go": "web.FormAs[",
		"internal/ui/keys/route.go":                 "web.FormAs[",
		"internal/ui/theme/theme.go":                "web.FormAs[",
		"internal/ui/transcript/service.go":         "map[string]*sync.Mutex",
		"internal/ui/view.go":                       "map[string]*template.Template",
		"internal/util/search/handlecache.go":       "prev, next *dirHandle",
	} {
		b, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		if !bytes.Contains(b, []byte(needle)) {
			return fmt.Errorf("%s lacks %q: the converted code is not on this tree", rel, needle)
		}
	}
	return ussCCompiler(mod)
}

func (s *ussState) raceRuns() error {
	var err error
	s.cmdOut, s.cmdCode, err = ussRace()
	return err
}

func (s *ussState) everyPackagePasses() error {
	if strings.Contains(s.cmdOut, "WARNING: DATA RACE") {
		return fmt.Errorf("data race:\n%s", s.cmdOut)
	}
	if s.cmdCode != 0 {
		return fmt.Errorf("go test -race exited %d:\n%s", s.cmdCode, s.cmdOut)
	}
	for _, p := range ussRacePkgs {
		if !regexp.MustCompile(`(?m)^ok\s+\S+/src/harness/` + regexp.QuoteMeta(p) + `\s`).MatchString(s.cmdOut) {
			return fmt.Errorf("package %s did not report ok:\n%s", p, s.cmdOut)
		}
	}
	return nil
}

// ---------------------------------------------------------------- ledger

// ussBuckets parses "exceptions: N (a 1, b 2)" into its total and buckets.
func ussBuckets(line string) (int, map[string]int, []string, error) {
	m := regexp.MustCompile(`^exceptions: (\d+) \((.*)\)$`).FindStringSubmatch(line)
	if m == nil {
		return 0, nil, nil, fmt.Errorf("%q is not an exceptions: line", line)
	}
	total, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, nil, nil, err
	}
	buckets := map[string]int{}
	var order []string
	for _, b := range strings.Split(m[2], ", ") {
		name, n, ok := strings.Cut(b, " ")
		v, err := strconv.Atoi(n)
		if !ok || err != nil {
			return 0, nil, nil, fmt.Errorf("bucket %q in %q", b, line)
		}
		buckets[name] = v
		order = append(order, name)
	}
	return total, buckets, order, nil
}

func (s *ussState) baselineIs101() error {
	b, err := os.ReadFile(ussGoldenBaseline)
	if err != nil {
		return err
	}
	s.baseline = strings.TrimRight(string(b), "\r\n")
	total, buckets, _, err := ussBuckets(s.baseline)
	if err != nil {
		return err
	}
	sum := 0
	for _, v := range buckets {
		sum += v
	}
	if total != 101 || sum != 101 || buckets["typeassert"] != 53 {
		return fmt.Errorf("baseline %q: want total 101 = sum of buckets, typeassert 53", s.baseline)
	}
	return nil
}

func (s *ussState) gatePrintsExceptions() error {
	g := ussGate()
	if g.err != nil {
		return g.err
	}
	if g.exceptions == "" {
		return fmt.Errorf("the gate printed no exceptions: line:\n%s", g.output)
	}
	s.gate = g
	return nil
}

// ussAddedUnsafeDirectives lists the //lint:ignore typeassert directives the stage
// commit added, each of which must sit directly above an "unsafe" import.
func ussAddedUnsafeDirectives(root string) ([]string, error) {
	impl, err := ussImplCommit(root)
	if err != nil {
		return nil, err
	}
	out, code, err := ussGit(root, "diff", "--unified=1", impl+"^1", impl, "--", "src")
	if err != nil || code != 0 {
		return nil, fmt.Errorf("git diff of the stage commit exited %d (%v): %s", code, err, out)
	}
	var dirs []string
	file := ""
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "+++ b/") {
			file = strings.TrimPrefix(l, "+++ b/")
			continue
		}
		if !strings.HasPrefix(l, "+") || !strings.Contains(l, "//lint:ignore typeassert") {
			continue
		}
		if i+1 >= len(lines) || strings.TrimSpace(strings.TrimPrefix(lines[i+1], " ")) != `"unsafe"` {
			return nil, fmt.Errorf("%s: an added typeassert directive is not on an unsafe import: %s", file, l)
		}
		dirs = append(dirs, file)
	}
	return dirs, nil
}

// ussProbeSource is the C2 probe: the Go files of the three modules as the vet
// gate walks them, then analyzers.Exceptions, printed as the gate prints it. It
// is written to the suite's temp dir and run in tools/harness-gate's module; it
// is never committed.
const ussProbeSource = `package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/analyzers"
)

func isFile(p string) bool { st, err := os.Stat(p); return err == nil && !st.IsDir() }

func main() {
	var files []string
	for _, mod := range os.Args[1:] {
		err := filepath.WalkDir(mod, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				name := d.Name()
				if p != mod && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || isFile(filepath.Join(p, "go.mod"))) {
					return filepath.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(p, ".go") {
				files = append(files, p)
			}
			return nil
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	totals, err := analyzers.Exceptions(files)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("exceptions: %s\n", totals)
}
`

// ussBaselineCommit is the commit tech-spec.md sec. 7 records the 101 baseline at.
const ussBaselineCommit = "8caba586"

var (
	ussProbeMu   sync.Mutex
	ussProbeMemo = map[string]string{}
)

// ussProbe runs the C2 probe over src/go, src/sdk and src/harness under tree,
// writing the probe source under tmp.
func ussProbe(tmp, repo, tree string) (string, error) {
	dir := filepath.Join(tmp, "probe")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	probe := filepath.Join(dir, "probe.go")
	if err := os.WriteFile(probe, []byte(ussProbeSource), 0o644); err != nil {
		return "", err
	}
	args := []string{"run", probe}
	for _, m := range []string{"go", "sdk", "harness"} {
		args = append(args, filepath.Join(tree, "src", m))
	}
	out, code, err := ussGo(filepath.Join(repo, "tools", "harness-gate"), ussEnv(), args...)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("the C2 probe over %s exited %d:\n%s", tree, code, out)
	}
	return strings.TrimRight(out, "\r\n"), nil
}

// ussProbeAt extracts the Go files and go.mod files of the three modules at
// commit with git archive under tmp and runs the C2 probe over them. The Stage 1.1
// suite in this package reuses it with its own temp dir to scope its ledger
// assertion to its own stage commit.
func ussProbeAt(tmp, repo, commit string) (string, error) {
	ussProbeMu.Lock()
	defer ussProbeMu.Unlock()
	if line, ok := ussProbeMemo[commit]; ok {
		return line, nil
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return "", fmt.Errorf("fail (preflight: git): %w", err)
	}
	tree, err := os.MkdirTemp(tmp, "tree-")
	if err != nil {
		return "", err
	}
	cmd := exec.Command(git, "archive", "--format=tar", commit, "src/go", "src/sdk", "src/harness")
	cmd.Dir = repo
	cmd.Env = ussEnv()
	var errb bytes.Buffer
	cmd.Stderr = &errb
	raw, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git archive %s: %w: %s", commit, err, errb.String())
	}
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", fmt.Errorf("git archive %s: %w", commit, err)
		}
		name := h.Name
		if h.Typeflag != tar.TypeReg || !(strings.HasSuffix(name, ".go") || path.Base(name) == "go.mod") {
			continue
		}
		if !filepath.IsLocal(filepath.FromSlash(name)) {
			return "", fmt.Errorf("git archive %s: entry %q leaves the tree", commit, name)
		}
		dst := filepath.Join(tree, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", err
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			return "", err
		}
	}
	line, err := ussProbe(tmp, repo, tree)
	if err != nil {
		return "", err
	}
	ussProbeMemo[commit] = line
	return line, nil
}

// ussFormat writes buckets in order as the gate prints its exceptions: line.
func ussFormat(total int, buckets map[string]int, order []string) string {
	parts := make([]string, 0, len(order))
	for _, name := range order {
		parts = append(parts, fmt.Sprintf("%s %d", name, buckets[name]))
	}
	return fmt.Sprintf("exceptions: %d (%s)", total, strings.Join(parts, ", "))
}

func (s *ussState) gateEqualsProbe() error {
	root := s.gateRoot()
	line, err := ussProbe(ussTmp, root, root)
	if err != nil {
		return err
	}
	if line != s.gate.exceptions {
		return fmt.Errorf("C2 probe line %q, gate line %q", line, s.gate.exceptions)
	}
	return nil
}

func (s *ussState) baselineCommitProbe() error {
	line, err := ussProbeAt(ussTmp, s.gateRoot(), ussBaselineCommit)
	if err != nil {
		return err
	}
	if line != s.baseline {
		return fmt.Errorf("C2 probe at %s reads %q, want the baseline %q", ussBaselineCommit, line, s.baseline)
	}
	return nil
}

// stageGrowth compares the probe at the stage commit's parent (exceptionsBefore)
// with the probe at the stage commit: only typeassert grows, by exactly the unsafe
// directives the stage added.
func (s *ussState) stageGrowth() error {
	root := s.gateRoot()
	dirs, err := ussAddedUnsafeDirectives(root)
	if err != nil {
		return err
	}
	for _, want := range []string{"src/harness/internal/util/search/source_windows.go", "src/harness/test/e2e/harness-DSH-M3/s510_capture_windows_test.go"} {
		if !slices.Contains(dirs, want) {
			return fmt.Errorf("the stage added no unsafe directive in %s (added: %v)", want, dirs)
		}
	}
	impl, err := ussImplCommit(root)
	if err != nil {
		return err
	}
	before, err := ussProbeAt(ussTmp, root, impl+"^1")
	if err != nil {
		return err
	}
	after, err := ussProbeAt(ussTmp, root, impl)
	if err != nil {
		return err
	}
	k := len(dirs)
	bt, bb, order, err := ussBuckets(before)
	if err != nil {
		return err
	}
	if bb["typeassert"] == 0 {
		order = append(order, "typeassert")
	}
	bb["typeassert"] += k
	if want := ussFormat(bt+k, bb, order); after != want {
		return fmt.Errorf("across the stage commit the ledger went %q -> %q; want %q (typeassert + %d unsafe directives, all else unchanged)", before, after, want, k)
	}
	s.growth = k
	return nil
}

// headLineIsGolden asserts the exceptions: line the gate itself printed on the
// stage head, byte for byte, against the committed target golden. No arithmetic:
// any bucket that moved on this branch (from this stage or an earlier merge)
// fails here and is named in the error.
//
// Only the latest stage's suite asserts the moving HEAD line; earlier stages'
// ledger scenarios (Stage 1.1's equalsBaseline) probe their own stage commit
// and its parent, so the package's suites can pass together.
func (s *ussState) headLineIsGolden() error {
	b, err := os.ReadFile(ussGoldenAfter)
	if err != nil {
		return err
	}
	want := strings.TrimRight(string(b), "\r\n")
	got := s.gate.exceptions
	if got == want {
		return nil
	}
	wt, wb, _, err := ussBuckets(want)
	if err != nil {
		return err
	}
	gt, gb, order, err := ussBuckets(got)
	if err != nil {
		return fmt.Errorf("gate line %q: %w", got, err)
	}
	for k := range wb {
		if _, ok := gb[k]; !ok {
			order = append(order, k)
		}
	}
	var diffs []string
	for _, k := range order {
		if gb[k] != wb[k] {
			diffs = append(diffs, fmt.Sprintf("%s %d (want %d)", k, gb[k], wb[k]))
		}
	}
	return fmt.Errorf("the gate printed %q on the stage head, want the target golden %q: total %d (want %d); differing buckets: %s",
		got, want, gt, wt, strings.Join(diffs, ", "))
}

func (s *ussState) gateRoot() string {
	if s.root != "" {
		return s.root
	}
	root, _ := ussRepoRoot()
	return root
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_non_test_source_repair_ui_and_search_typeassert_with_claudestandin_spawn(ctx *godog.ScenarioContext) {
	s := &ussState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.close()
		return c, nil
	})

	ctx.Step(`^the stage branch on a Windows host with hg\.exe built from the tree$`, s.windowsBranchWithHg)
	ctx.Step(`^the 18 vet runs execute from src/go, src/sdk and src/harness$`, s.eighteenVetRuns)
	ctx.Step(`^all 9 standard vet runs exit 0$`, s.nineStandardRunsPass)
	ctx.Step(`^no vettool run reports a DH-ADR-TOOLCHAIN-8 or SP-12 finding in the S2 slice$`, s.noS2Finding)
	ctx.Step(`^source_windows\.go:13 and s510_capture_windows_test\.go:9 carry no finding$`, s.unsafeFilesClean)

	ctx.Step(`^\(\*nodes\)\.heading called directly with a non-heading node$`, s.headingWithNonHeading)
	ctx.Step(`^a \*Renderer whose goldmark instance maps ast\.KindParagraph to \(\*nodes\)\.heading$`, s.misdispatchingRenderer)
	ctx.Step(`^the renderer internal test "([^"]+)" runs$`, s.renderTestRuns)
	ctx.Step(`^it passes, proving WalkStop and an error wrapping errNodeKind$`, s.renderTestPasses)
	ctx.Step(`^it passes, proving nil output and that error with no fallback in html$`, s.renderTestPasses)
	ctx.Step(`^it passes, proving the sanitized escaped pre fallback with no truncation notice$`, s.renderTestPasses)

	ctx.Step(`^the stub MCP child and the loopback response server$`, s.stubAndServer)
	ctx.Step(`^the pre-swap and post-swap claudestandin each run with --mcp-config, --session-id s-1, -p and stdin "hello"$`, s.runBothWithConfig)
	ctx.Step(`^each exits 0 and the server saw the run with stdin "hello" and tools mcp__dsh__alpha, mcp__dsh__beta$`, s.eachExits0AndServerSawRun)
	ctx.Step(`^each stdout with the cwd normalised equals testdata/stream\.golden\.jsonl$`, s.stdoutEqualsGolden)
	ctx.Step(`^each record file reads started then exited$`, s.recordStartedExited)

	ctx.Step(`^an --mcp-config naming a nonexistent command and the loopback response server$`, s.missingCommandAndServer)
	ctx.Step(`^the pre-swap and post-swap claudestandin each run with that config$`, s.runBothWithConfig)
	ctx.Step(`^each exits 1 with empty stdout and stderr starting with the start_failure golden$`, s.eachStartFailure)
	ctx.Step(`^the response server was never called$`, s.serverNeverCalled)

	ctx.Step(`^CLAUDESTANDIN_URL pointing at a loopback listener opened and closed in the test$`, s.closedListener)
	ctx.Step(`^the post-swap claudestandin runs with -p$`, s.runPostWithP)
	ctx.Step(`^it exits 1 and stderr starts with "claudestandin:"$`, s.postFailure)

	ctx.Step(`^the typed holders, intrusive LRU and FormAs callers on this tree$`, s.convertedCode)
	ctx.Step(`^go test -race runs over the stage's UI, search and claudestandin packages$`, s.raceRuns)
	ctx.Step(`^every listed package passes with no data race$`, s.everyPackagePasses)

	ctx.Step(`^exceptionsBefore equal to the 101 baseline$`, s.baselineIs101)
	ctx.Step(`^the gate prints its exceptions: line on the stage head$`, s.gatePrintsExceptions)
	ctx.Step(`^the gate's line equals the C2 probe's line on this tree$`, s.gateEqualsProbe)
	ctx.Step(`^the C2 probe's line at the baseline commit 8caba586 equals the 101 baseline$`, s.baselineCommitProbe)
	ctx.Step(`^across the stage commit typeassert grew by exactly its unsafe directives and every other bucket is unchanged$`, s.stageGrowth)
	ctx.Step(`^the gate's line on the stage head reads exactly the committed 103 target golden$`, s.headLineIsGolden)
}

func TestE2E_non_test_source_repair_ui_and_search_typeassert_with_claudestandin_spawn(t *testing.T) {
	ussTmp = t.TempDir()
	// The gate's vet runs and the -race run are the long runs; start them now so
	// they overlap the other scenarios, but in sequence: the race run starts only
	// after the gate finishes so its timing-bounded tests are not CPU-starved.
	// Steps read their memoized results.
	var wg sync.WaitGroup
	wg.Add(1)
	t.Cleanup(wg.Wait)
	go func() { defer wg.Done(); ussGate(); ussRace() }()

	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_non_test_source_repair_ui_and_search_typeassert_with_claudestandin_spawn,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"non_test_source_repair_ui_and_search_typeassert_with_claudestandin_spawn.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}

//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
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

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
)

// htaTmp (below) is the suite's temp dir: the gate binary and the C2 probe live
// there.

// htaImplSubject names the stage's implementation commit; its first parent is the
// stage base commit.
const htaImplSubject = "[impl] Host typeassert and FormAs accessor"

// htaGoldenBaseline is the committed golden of the exception ledger baseline
// (architecture.md A-8, tech-spec.md sec. 7).
const htaGoldenBaseline = "testdata/exceptions_baseline.golden"

// htaRepoRoot is the repository root, five levels above this package.
func htaRepoRoot() (string, error) {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", "..", ".."))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(root, "tools", "harness-gate", "go.mod")); err != nil {
		return "", fmt.Errorf("%s is not the repository root: %w", root, err)
	}
	return root, nil
}

func htaModuleRoot() (string, error) {
	root, err := htaRepoRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "src", "harness"), nil
}

// htaTool is name from this test's GOROOT, or from PATH; a missing tool fails the
// scenario, never skips it.
func htaTool(name string) (string, error) {
	exe := name
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	if root := runtime.GOROOT(); root != "" {
		if p := filepath.Join(root, "bin", exe); htaIsFile(p) {
			return p, nil
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("fail (preflight: go-toolchain): no %s in GOROOT or on PATH", name)
}

func htaIsFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// htaEnv is the parent environment with the workspace off and kv set.
func htaEnv(kv ...string) []string {
	set := append([]string{"GOWORK=off"}, kv...)
	var env []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if !slices.ContainsFunc(set, func(s string) bool { return strings.EqualFold(strings.SplitN(s, "=", 2)[0], k) }) {
			env = append(env, e)
		}
	}
	return append(env, set...)
}

// htaRun runs prog in dir and answers its combined output and exit code; err is
// only a failure to start or wait.
func htaRun(dir string, env []string, prog string, args ...string) (string, int, error) {
	cmd := exec.Command(prog, args...)
	cmd.Dir = dir
	cmd.Env = env
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return out.String(), exit.ExitCode(), nil
	}
	if err != nil {
		return out.String(), -1, err
	}
	return out.String(), 0, nil
}

func htaGo(dir string, env []string, args ...string) (string, int, error) {
	tool, err := htaTool("go")
	if err != nil {
		return "", -1, err
	}
	return htaRun(dir, env, tool, args...)
}

func htaGit(dir string, args ...string) (string, int, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return "", -1, fmt.Errorf("fail (preflight: git): %w", err)
	}
	return htaRun(dir, htaEnv(), git, args...)
}

// htaVetStep is one go vet run of the gate's vet gate.
type htaVetStep struct {
	module   string
	tags     string
	vettool  bool
	ok       bool
	findings []htaFinding
}

// htaFinding is one file:line:col: message line of a vet run, its file relative to
// the module with forward slashes.
type htaFinding struct {
	file, msg string
	line      int
}

// htaGateRun is the one --through vet run of the gate binary the suite shares.
type htaGateRun struct {
	output      string
	exit        int
	gofmtPassed bool
	exceptions  string // the whole "exceptions: ..." line
	steps       []htaVetStep
	err         error
}

var (
	htaGateOnce   sync.Once
	htaGateResult htaGateRun
	htaBuildOnce  sync.Once
	htaGateBin    string
	htaBuildErr   error
	htaTmp        string // the suite's temp dir, created before any long run starts
)

var (
	htaStepRe    = regexp.MustCompile(`^(ok|FAIL) +([^:]+): go vet (-tags=\S*)( -vettool=\S+)? \./\.\.\.$`)
	htaFindingRe = regexp.MustCompile(`^(.+?\.go):(\d+):\d+: (.*)$`)
)

// htaBuildGate builds hg.exe from tools/harness-gate into the suite's temp dir.
func htaBuildGate() (string, error) {
	htaBuildOnce.Do(func() {
		root, err := htaRepoRoot()
		if err != nil {
			htaBuildErr = err
			return
		}
		bin := filepath.Join(htaTmp, "hg.exe")
		out, code, err := htaGo(root, htaEnv(), "-C", filepath.Join(root, "tools", "harness-gate"), "build", "-o", bin, ".")
		switch {
		case err != nil:
			htaBuildErr = err
		case code != 0:
			htaBuildErr = fmt.Errorf("GOWORK=off go -C tools/harness-gate build exited %d:\n%s", code, out)
		default:
			htaGateBin = bin
		}
	})
	return htaGateBin, htaBuildErr
}

// htaGate runs gates 1 and 2 of the harness gate (hg.exe --through vet) once for the
// suite: gofmt, the 18 vet runs and the gate's own exceptions: line. It is never the
// full gate.
func htaGate() *htaGateRun {
	htaGateOnce.Do(func() {
		r := &htaGateResult
		bin, err := htaBuildGate()
		if err != nil {
			r.err = err
			return
		}
		root, err := htaRepoRoot()
		if err != nil {
			r.err = err
			return
		}
		r.output, r.exit, r.err = htaRun(root, htaEnv(), bin, "--root", root, "--through", "vet")
		if r.err != nil {
			return
		}
		var cur *htaVetStep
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
				if m := htaStepRe.FindStringSubmatch(line); m != nil {
					r.steps = append(r.steps, htaVetStep{module: m[2], tags: m[3], vettool: m[4] != "", ok: m[1] == "ok"})
					cur = &r.steps[len(r.steps)-1]
					continue
				}
				if m := htaFindingRe.FindStringSubmatch(line); m != nil && cur != nil {
					n, _ := strconv.Atoi(m[2])
					cur.findings = append(cur.findings, htaFinding{file: filepath.ToSlash(m[1]), line: n, msg: m[3]})
				}
			}
		}
	})
	return &htaGateResult
}

// htaState is one scenario's state.
type htaState struct {
	root string

	// vet
	gate *htaGateRun

	// gofmt
	gofmtOut  string
	gofmtCode int

	// FormAs
	routes    *web.Routes
	fibers    []*cordis.Fiber
	formPath  string
	rec       *httptest.ResponseRecorder
	gotValue  *createForm
	decoded   any
	problem   *web.Problem
	rqID      string
	panicked  any
	handlerIn bool

	// dirbrowse
	names []string
	fsys  *htaShuffledFS
	pages []htaPage

	// newHub, race
	cmdOut  string
	cmdCode int

	// ledger
	baseline string
	probe    string

	// gate untouched
	base     string
	diffCode int
	diffOut  string
}

// ---------------------------------------------------------------- S1 vet

func (s *htaState) branchWithHgBuilt() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	s.root = root
	impl, err := htaImplCommit(root)
	if err != nil {
		return err
	}
	if _, code, err := htaGit(root, "merge-base", "--is-ancestor", impl, "HEAD"); err != nil || code != 0 {
		return fmt.Errorf("the stage commit %s is not on HEAD (exit %d, %v)", impl, code, err)
	}
	_, err = htaBuildGate()
	return err
}

func (s *htaState) eighteenVetRuns() error {
	s.gate = htaGate()
	if s.gate.err != nil {
		return s.gate.err
	}
	if !s.gate.gofmtPassed {
		return fmt.Errorf("gate 1 (gofmt) did not pass, so gate 2 never ran:\n%s", s.gate.output)
	}
	want := map[string]bool{}
	for _, mod := range []string{"src/go", "src/sdk", "src/harness"} {
		for _, tags := range []string{"-tags=", "-tags=replay,scenario,bench", "-tags=e2e"} {
			for _, tool := range []bool{false, true} {
				want[fmt.Sprintf("%s %s %t", mod, tags, tool)] = true
			}
		}
	}
	got := map[string]bool{}
	for _, st := range s.gate.steps {
		got[fmt.Sprintf("%s %s %t", filepath.ToSlash(st.module), st.tags, st.vettool)] = true
	}
	if len(s.gate.steps) != 18 || len(got) != 18 {
		return fmt.Errorf("the vet gate ran %d vet steps (%d distinct), want 18:\n%s", len(s.gate.steps), len(got), s.gate.output)
	}
	for k := range want {
		if !got[k] {
			return fmt.Errorf("the vet gate did not run %q:\n%s", k, s.gate.output)
		}
	}
	return nil
}

func (s *htaState) nineStandardRunsPass() error {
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

func (s *htaState) noHostTypeassertFinding() error {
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
			if strings.HasPrefix(f.file, "internal/host/") && !strings.HasSuffix(f.file, "_test.go") && strings.Contains(f.msg, "DH-ADR-TOOLCHAIN-8") {
				bad = append(bad, fmt.Sprintf("src/harness/%s:%d (%s): %s", f.file, f.line, st.tags, f.msg))
			}
		}
	}
	if tool != 9 {
		return fmt.Errorf("%d vettool runs, want 9", tool)
	}
	if len(bad) > 0 {
		return fmt.Errorf("DH-ADR-TOOLCHAIN-8 findings remain in the S1 slice:\n%s", strings.Join(bad, "\n"))
	}
	return nil
}

// ---------------------------------------------------------------- gofmt

func (s *htaState) finalNewlineEdits() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	s.root = root
	for _, rel := range []string{"src/harness/internal/delegate/steer/steer.go", "src/harness/internal/util/egress/sysproxy_other.go"} {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		if len(b) == 0 || b[len(b)-1] != '\n' {
			return fmt.Errorf("%s has no final newline", rel)
		}
	}
	return nil
}

func (s *htaState) gofmtRuns() error {
	gofmt, err := htaTool("gofmt")
	if err != nil {
		return err
	}
	s.gofmtOut, s.gofmtCode, err = htaRun(s.root, htaEnv(), gofmt, "-l", filepath.Join("src", "go"), filepath.Join("src", "sdk"), filepath.Join("src", "harness"))
	return err
}

func (s *htaState) gofmtPrintsNothing() error {
	if s.gofmtCode != 0 || strings.TrimSpace(s.gofmtOut) != "" {
		return fmt.Errorf("gofmt -l exited %d and printed:\n%s", s.gofmtCode, s.gofmtOut)
	}
	return nil
}

func (s *htaState) gatePassesGate1AndPrintsExceptions() error {
	g := htaGate()
	if g.err != nil {
		return g.err
	}
	if !g.gofmtPassed {
		return fmt.Errorf("the gate did not pass gate 1:\n%s", g.output)
	}
	if !regexp.MustCompile(`^exceptions: \d+ \(.*\)$`).MatchString(g.exceptions) {
		return fmt.Errorf("the gate printed no exceptions: line (got %q):\n%s", g.exceptions, g.output)
	}
	return nil
}

// ---------------------------------------------------------------- FormAs

type createForm struct {
	Title string `json:"title"`
}

type otherForm struct {
	Seq int `json:"seq"`
}

const htaOrigin = "http://127.0.0.1:8080"

type htaPeer string

func (p htaPeer) ID() string                { return string(p) }
func (htaPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (htaPeer) Context() context.Context    { return context.Background() }
func (p htaPeer) FormToken() string         { return "form-" + string(p) }

// htaTable registers on a fresh in-process web table an owner Action at path
// whose declared Form is form and whose handler reads it through
// web.FormAs[*createForm], recording what FormAs answered.
func (s *htaState) htaTable(path string, form any) error {
	s.routes = web.New(web.Config{MaxFormBytes: 4096}, web.Options{
		Origin: func() string { return htaOrigin },
		Peer:   func(*http.Request) (listen.Peer, bool) { return htaPeer("p1"), true },
	})
	s.formPath = path
	rt := web.Route{Name: "e2e.formas", Method: http.MethodPost, Pattern: path, Access: access.Owner(), Kind: web.Action, Form: form}
	rt.Handle = func(rq *web.Request) (resp web.Response) {
		s.handlerIn = true
		defer func() {
			if p := recover(); p != nil {
				s.panicked = p
				resp = web.NoContent()
			}
		}()
		s.decoded = rq.Form()
		s.rqID = rq.RequestID()
		got, bad := web.FormAs[*createForm](rq)
		s.gotValue, s.problem = got, bad
		if bad != nil {
			return bad
		}
		return web.NoContent()
	}
	r := cordis.New()
	r.Loggers().ClearExporters()
	f, err := r.Apply("routes e2e.formas", func(ctx *cordis.Context) error {
		_, err := s.routes.Handle(ctx, rt)
		return err
	})
	if err != nil {
		return err
	}
	s.fibers = append(s.fibers, f)
	return f.Wait()
}

func (s *htaState) requestWithCreateForm() error {
	return s.htaTable("/formas/create", &createForm{})
}

func (s *htaState) requestWithOtherForm() error {
	return s.htaTable("/formas/other", &otherForm{})
}

func (s *htaState) formAsCalled() error {
	fields := url.Values{web.TokenField: {"form-p1"}}
	if s.formPath == "/formas/create" {
		fields.Set("title", "t")
	} else {
		fields.Set("seq", "1")
	}
	req := httptest.NewRequest(http.MethodPost, s.formPath, strings.NewReader(fields.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", htaOrigin)
	req.Header.Set("Accept", "application/json")
	s.rec = httptest.NewRecorder()
	s.routes.ServeHTTP(s.rec, req)
	if !s.handlerIn {
		return fmt.Errorf("the handler never ran: %d %s", s.rec.Code, s.rec.Body)
	}
	return nil
}

func (s *htaState) samePointerNilProblem() error {
	if s.panicked != nil {
		return fmt.Errorf("FormAs panicked: %v", s.panicked)
	}
	if s.problem != nil {
		return fmt.Errorf("FormAs answered a problem %+v, want nil", s.problem)
	}
	want, ok := s.decoded.(*createForm)
	if !ok || want == nil {
		return fmt.Errorf("the decoded form is %T, want *createForm", s.decoded)
	}
	if s.gotValue != want {
		return fmt.Errorf("FormAs = %p, want the decoded form %p", s.gotValue, want)
	}
	if s.gotValue.Title != "t" {
		return fmt.Errorf("FormAs value %+v, want the posted title", s.gotValue)
	}
	if s.rec.Code != http.StatusNoContent {
		return fmt.Errorf("response %d %s, want 204", s.rec.Code, s.rec.Body)
	}
	return nil
}

func (s *htaState) zeroValueAndInternalProblem() error {
	if s.gotValue != nil {
		return fmt.Errorf("FormAs value = %+v, want the zero value", s.gotValue)
	}
	if _, ok := s.decoded.(*otherForm); !ok {
		return fmt.Errorf("the decoded form is %T, want *otherForm", s.decoded)
	}
	p := s.problem
	if p == nil {
		return errors.New("FormAs answered no problem for a mismatched form")
	}
	if p.Status != http.StatusInternalServerError || p.Code != web.CodeInternal || p.RequestID == "" || p.RequestID != s.rqID {
		return fmt.Errorf("FormAs problem = %+v, want status 500, code %q, request id %q", p, web.CodeInternal, s.rqID)
	}
	if h := s.rec.Header().Get(web.HeaderRequestID); h != s.rqID {
		return fmt.Errorf("response request id header %q, want %q", h, s.rqID)
	}
	if s.rec.Code != http.StatusInternalServerError {
		return fmt.Errorf("response %d %s, want 500", s.rec.Code, s.rec.Body)
	}
	return nil
}

func (s *htaState) nothingPanics() error {
	if s.panicked != nil {
		return fmt.Errorf("FormAs panicked: %v", s.panicked)
	}
	return nil
}

// ---------------------------------------------------------------- dirbrowse

// htaShuffledFS is a single directory "." whose ReadDir answers its subdirectories
// in a fixed shuffled order, a few at a time, as a real directory may.
type htaShuffledFS struct{ names []string }

type htaDirInfo string

func (n htaDirInfo) Name() string     { return string(n) }
func (htaDirInfo) Size() int64        { return 0 }
func (htaDirInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o755 }
func (htaDirInfo) ModTime() time.Time { return time.Time{} }
func (htaDirInfo) IsDir() bool        { return true }
func (htaDirInfo) Sys() any           { return nil }

type htaDirFile struct {
	names []string
	next  int
}

func (f *htaDirFile) Stat() (fs.FileInfo, error) { return htaDirInfo("."), nil }
func (f *htaDirFile) Read([]byte) (int, error)   { return 0, errors.New("is a directory") }
func (f *htaDirFile) Close() error               { return nil }
func (f *htaDirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	rest := len(f.names) - f.next
	if rest == 0 {
		if n > 0 {
			return nil, io.EOF
		}
		return nil, nil
	}
	if n <= 0 || n > rest {
		n = rest
	}
	out := make([]fs.DirEntry, 0, n)
	for _, name := range f.names[f.next : f.next+n] {
		out = append(out, fs.FileInfoToDirEntry(htaDirInfo(name)))
	}
	f.next += n
	return out, nil
}

func (s *htaShuffledFS) Open(name string) (fs.File, error) {
	if name != "." {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &htaDirFile{names: slices.Clone(s.names)}, nil
}

type htaPage struct {
	w       dirbrowse.Window
	entries []dirbrowse.Entry
	more    bool
}

func (s *htaState) shuffledCandidates() error {
	// More than one ReadDir chunk (256), mixed case so byte order is not the
	// window's case-folded order.
	for i := range 600 {
		name := fmt.Sprintf("Dir%03d", i)
		if i%3 == 0 {
			name = fmt.Sprintf("dir%03d", i)
		}
		s.names = append(s.names, name)
	}
	in := slices.Clone(s.names)
	r := rand.New(rand.NewPCG(0x5eed, 1))
	r.Shuffle(len(in), func(i, j int) { in[i], in[j] = in[j], in[i] })
	if slices.Equal(in, s.names) {
		return errors.New("the shuffle left the names in order")
	}
	s.fsys = &htaShuffledFS{names: in}
	return nil
}

func (s *htaState) scanLoopPushFixTop() error {
	for _, w := range []dirbrowse.Window{
		{Offset: 0, Limit: 1}, {Offset: 0, Limit: 7}, {Offset: 3, Limit: 61},
		{Offset: 250, Limit: 40}, {Offset: 0, Limit: 599}, {Offset: 590, Limit: 50},
		{Offset: 0, Limit: 600}, {Offset: 599, Limit: 1},
	} {
		entries, more, err := dirbrowse.Scan(context.Background(), s.fsys, ".", w)
		if err != nil {
			return fmt.Errorf("Scan %+v: %w", w, err)
		}
		s.pages = append(s.pages, htaPage{w: w, entries: entries, more: more})
	}
	return nil
}

func (s *htaState) keptEqualsSortedFirstKeep() error {
	sorted := slices.Clone(s.names)
	slices.SortFunc(sorted, func(a, b string) int {
		if c := strings.Compare(dirbrowse.FoldKey(a), dirbrowse.FoldKey(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	for _, p := range s.pages {
		end := min(p.w.End(), len(sorted))
		want := sorted[p.w.Offset:end]
		got := make([]string, 0, len(p.entries))
		for _, e := range p.entries {
			got = append(got, e.Name)
		}
		if !slices.Equal(got, want) {
			return fmt.Errorf("window %+v kept %v, want the sorted slice %v", p.w, got, want)
		}
		if wantMore := len(sorted) > p.w.End(); p.more != wantMore {
			return fmt.Errorf("window %+v more = %t, want %t", p.w, p.more, wantMore)
		}
	}
	return nil
}

// ---------------------------------------------------------------- newHub

func (s *htaState) newHubOptions() error {
	mod, err := htaModuleRoot()
	if err != nil {
		return err
	}
	s.root = mod
	exp, err := os.ReadFile(filepath.Join(mod, "internal", "host", "stream", "export_test.go"))
	if err != nil {
		return err
	}
	if !bytes.Contains(exp, []byte("func NewHubOptions(o Options) Options { return newHub(o).opts }")) {
		return errors.New("internal/host/stream/export_test.go has no NewHubOptions alias over newHub")
	}
	src, err := os.ReadFile(filepath.Join(mod, "internal", "host", "stream", "stream.go"))
	if err != nil {
		return err
	}
	if !bytes.Contains(src, []byte("return newHub(o)")) || bytes.Contains(src, []byte(".(*hub)")) {
		return errors.New("stream.New does not build its hub through newHub, or a *hub assertion remains")
	}
	return nil
}

func (s *htaState) readThroughAlias() error {
	var err error
	s.cmdOut, s.cmdCode, err = htaGo(s.root, htaEnv(), "test", "-count=1", "-v", "-run", "^TestNewHubDefaultsNowLogAndAccess$", "./internal/host/stream/")
	return err
}

func (s *htaState) nowLogAccessNonNil() error {
	if s.cmdCode != 0 || !strings.Contains(s.cmdOut, "--- PASS: TestNewHubDefaultsNowLogAndAccess") {
		return fmt.Errorf("TestNewHubDefaultsNowLogAndAccess exited %d:\n%s", s.cmdCode, s.cmdOut)
	}
	return nil
}

// ---------------------------------------------------------------- race

func (s *htaState) convertedCode() error {
	mod, err := htaModuleRoot()
	if err != nil {
		return err
	}
	s.root = mod
	for rel, needle := range map[string]string{
		"internal/host/routes/workspaces/routes.go": "web.FormAs[",
		"internal/host/routes/sessions/routes.go":   "web.FormAs[",
		"internal/host/dirbrowse/scan.go":           "func (h *largest) fixTop()",
		"internal/host/stream/stream.go":            "func newHub(o Options) *hub",
	} {
		b, err := os.ReadFile(filepath.Join(mod, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		if !bytes.Contains(b, []byte(needle)) {
			return fmt.Errorf("%s lacks %q: the converted code is not on this tree", rel, needle)
		}
	}
	return htaCCompiler(mod)
}

// htaCCompiler is the cCompilerPreflight: -race needs cgo's C compiler; a missing
// one fails the scenario, never skips it.
func htaCCompiler(mod string) error {
	out, code, err := htaGo(mod, htaEnv("CGO_ENABLED=1"), "env", "CC")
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

// htaRacePkgs is the stage's -race set: exactly the packages Stage 1.1 touched.
// The wider ./internal/host/... is deliberately excluded because it pulls in
// internal/host/diag, whose TestGoWithoutAnAppExitsFatal fails on Windows
// (exit status 2, want 70) independent of -race and of this stage; that is a
// known open item tracked outside this scenario.
var htaRacePkgs = []string{
	"internal/host/web",
	"internal/host/dirbrowse",
	"internal/host/stream",
	"internal/host/conversation",
	"internal/host/routes/sessions",
	"internal/host/routes/workspaces",
	"internal/delegate/steer",
	"internal/util/egress",
}

var (
	htaRaceOnce sync.Once
	htaRaceOut  string
	htaRaceCode int
	htaRaceErr  error
)

// htaRace runs the stage's -race package set once for the suite.
func htaRace() (string, int, error) {
	htaRaceOnce.Do(func() {
		mod, err := htaModuleRoot()
		if err != nil {
			htaRaceErr = err
			return
		}
		args := []string{"test", "-race", "-count=1"}
		for _, p := range htaRacePkgs {
			args = append(args, "./"+p)
		}
		htaRaceOut, htaRaceCode, htaRaceErr = htaGo(mod, htaEnv("CGO_ENABLED=1"), args...)
	})
	return htaRaceOut, htaRaceCode, htaRaceErr
}

func (s *htaState) raceRuns() error {
	var err error
	s.cmdOut, s.cmdCode, err = htaRace()
	return err
}

func (s *htaState) everyPackagePasses() error {
	if strings.Contains(s.cmdOut, "WARNING: DATA RACE") {
		return fmt.Errorf("data race:\n%s", s.cmdOut)
	}
	if s.cmdCode != 0 {
		var failed []string
		for _, line := range strings.Split(s.cmdOut, "\n") {
			if l := strings.TrimSpace(line); strings.HasPrefix(l, "--- FAIL") || strings.HasPrefix(l, "FAIL\t") {
				failed = append(failed, l)
			}
		}
		return fmt.Errorf("go test -race exited %d; failing: %s\n%s", s.cmdCode, strings.Join(failed, "; "), s.cmdOut)
	}
	pkgs := 0
	for _, line := range strings.Split(s.cmdOut, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "FAIL"):
			return fmt.Errorf("a package failed: %s\n%s", line, s.cmdOut)
		case strings.HasPrefix(line, "ok "), strings.HasPrefix(line, "ok\t"):
			pkgs++
		}
	}
	for _, p := range htaRacePkgs {
		if !regexp.MustCompile(`(?m)^ok\s+\S+/` + regexp.QuoteMeta(p) + `\s`).MatchString(s.cmdOut) {
			return fmt.Errorf("package %s did not report ok:\n%s", p, s.cmdOut)
		}
	}
	if pkgs == 0 {
		return fmt.Errorf("no package passed:\n%s", s.cmdOut)
	}
	return nil
}

// ---------------------------------------------------------------- ledger

var htaBaselineRe = regexp.MustCompile(`exceptions: 101 \([^)]*\)`)

func (s *htaState) baselineIs101() error {
	b, err := os.ReadFile(htaGoldenBaseline)
	if err != nil {
		return err
	}
	s.baseline = strings.TrimRight(string(b), "\r\n")
	if !htaBaselineRe.MatchString(s.baseline) || htaBaselineRe.FindString(s.baseline) != s.baseline {
		return fmt.Errorf("golden %s is %q, want the 101 baseline line", htaGoldenBaseline, s.baseline)
	}
	// The buckets add up to the total.
	inner := strings.TrimSuffix(strings.TrimPrefix(s.baseline, "exceptions: 101 ("), ")")
	sum := 0
	for _, bucket := range strings.Split(inner, ", ") {
		f := strings.Fields(bucket)
		n, err := strconv.Atoi(f[len(f)-1])
		if err != nil {
			return fmt.Errorf("bucket %q: %w", bucket, err)
		}
		sum += n
	}
	if sum != 101 {
		return fmt.Errorf("baseline buckets add to %d, want 101", sum)
	}
	// The golden is the line architecture.md A-8 records.
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	arch, err := os.ReadFile(filepath.Join(root, "docs", "stories", "harness-DSH-VET-BASE", "architecture.md"))
	if err != nil {
		return err
	}
	if !bytes.Contains(arch, []byte(s.baseline)) {
		return fmt.Errorf("architecture.md does not record the golden baseline %q", s.baseline)
	}
	return nil
}

func (s *htaState) gatePrintsExceptions() error {
	g := htaGate()
	if g.err != nil {
		return g.err
	}
	if g.exceptions == "" {
		return fmt.Errorf("the gate printed no exceptions: line:\n%s", g.output)
	}
	s.gate = g
	return nil
}

func (s *htaState) equalsBaseline() error {
	if s.gate.exceptions == s.baseline {
		return nil
	}
	// Later stages merged onto main may legitimately add directives (pin 2); the
	// stage head is then Stage 1.1's own commit, read by the C2 probe.
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	impl, err := htaImplCommit(root)
	if err != nil {
		return err
	}
	tree, err := husTree(impl)
	if err != nil {
		return err
	}
	line, err := husProbe(tree)
	if err != nil {
		return err
	}
	if line != s.baseline {
		return fmt.Errorf("line %q on the stage commit %s (gate on HEAD %q), want the baseline %q byte for byte", line, impl, s.gate.exceptions, s.baseline)
	}
	return nil
}

// htaProbeSource is the C2 scratch probe: goFiles of the three modules, then
// analyzers.Exceptions, printed as the vet gate prints it. It is written to a temp
// dir and run against tools/harness-gate's module; it is never committed.
const htaProbeSource = `package main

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

func (s *htaState) equalsProbe() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	probe := filepath.Join(htaTmp, "probe.go")
	if err := os.WriteFile(probe, []byte(htaProbeSource), 0o644); err != nil {
		return err
	}
	args := []string{"run", probe}
	for _, m := range []string{"go", "sdk", "harness"} {
		args = append(args, filepath.Join(root, "src", m))
	}
	out, code, err := htaGo(filepath.Join(root, "tools", "harness-gate"), htaEnv(), args...)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the C2 probe exited %d:\n%s", code, out)
	}
	s.probe = strings.TrimRight(out, "\r\n")
	if s.probe != s.gate.exceptions {
		return fmt.Errorf("C2 probe line %q, gate line %q", s.probe, s.gate.exceptions)
	}
	return nil
}

// ---------------------------------------------------------------- gate untouched

// htaImplCommit is the stage's implementation commit on HEAD.
func htaImplCommit(root string) (string, error) {
	out, code, err := htaGit(root, "log", "-1", "--format=%H", "--fixed-strings", "--grep="+htaImplSubject, "HEAD")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(out)
	if code != 0 || sha == "" {
		return "", fmt.Errorf("no commit %q on HEAD (git exit %d): %s", htaImplSubject, code, out)
	}
	return sha, nil
}

func (s *htaState) stageBase() error {
	root, err := htaRepoRoot()
	if err != nil {
		return err
	}
	s.root = root
	impl, err := htaImplCommit(root)
	if err != nil {
		return err
	}
	out, code, err := htaGit(root, "rev-parse", "--verify", impl+"^1")
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the stage commit %s has no parent: %s", impl, out)
	}
	s.base = strings.TrimSpace(out)
	return nil
}

func (s *htaState) gitDiffGate() error {
	var err error
	s.diffOut, s.diffCode, err = htaGit(s.root, "diff", "--quiet", s.base, "--", "tools/harness-gate")
	return err
}

func (s *htaState) exitsZero() error {
	if s.diffCode != 0 {
		names, _, _ := htaGit(s.root, "diff", "--name-only", s.base, "--", "tools/harness-gate")
		return fmt.Errorf("git diff --quiet %s -- tools/harness-gate exited %d; changed:\n%s%s", s.base, s.diffCode, names, s.diffOut)
	}
	return nil
}

// ---------------------------------------------------------------- wiring

func InitializeScenario_non_test_source_repair_host_typeassert_and_formas_accessor(ctx *godog.ScenarioContext) {
	s := &htaState{}
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		for _, f := range s.fibers {
			f.Dispose()
		}
		return c, nil
	})

	ctx.Step(`^the stage branch rebased on current main and hg\.exe built from the tree$`, s.branchWithHgBuilt)
	ctx.Step(`^the 18 vet runs execute from src/go, src/sdk and src/harness$`, s.eighteenVetRuns)
	ctx.Step(`^all 9 standard runs exit 0$`, s.nineStandardRunsPass)
	ctx.Step(`^no vettool run reports a DH-ADR-TOOLCHAIN-8 finding in a non-test file under src/harness/internal/host/$`, s.noHostTypeassertFinding)

	ctx.Step(`^the two final-newline edits$`, s.finalNewlineEdits)
	ctx.Step(`^gofmt -l src/go src/sdk src/harness runs$`, s.gofmtRuns)
	ctx.Step(`^it prints nothing$`, s.gofmtPrintsNothing)
	ctx.Step(`^the gate passes gate 1 and prints its own exceptions: line$`, s.gatePassesGate1AndPrintsExceptions)

	ctx.Step(`^a web\.Request whose decoded form is a \*createForm$`, s.requestWithCreateForm)
	ctx.Step(`^a web\.Request whose decoded form is a different type$`, s.requestWithOtherForm)
	ctx.Step(`^web\.FormAs\[\*createForm\]\(rq\) is called$`, s.formAsCalled)
	ctx.Step(`^it returns that same pointer and a nil \*Problem$`, s.samePointerNilProblem)
	ctx.Step(`^it returns the zero value and a \*Problem with status 500, code CodeInternal and the request's id$`, s.zeroValueAndInternalProblem)
	ctx.Step(`^nothing panics$`, s.nothingPanics)

	ctx.Step(`^more than keep candidates in shuffled order$`, s.shuffledCandidates)
	ctx.Step(`^they pass through push and fixTop exactly as the scan loop does$`, s.scanLoopPushFixTop)
	ctx.Step(`^the kept set equals the sorted first-keep slice$`, s.keptEqualsSortedFirstKeep)

	ctx.Step(`^newHub\(Options\{\}\)$`, s.newHubOptions)
	ctx.Step(`^its options are read through the export_test\.go alias$`, s.readThroughAlias)
	ctx.Step(`^Now, Log and Access are all non-nil$`, s.nowLogAccessNonNil)

	ctx.Step(`^the converted routes, conversation, stream and dirbrowse code$`, s.convertedCode)
	ctx.Step(`^go test -race -count=1 runs over the stage-touched packages web, dirbrowse, stream, conversation, routes/sessions, routes/workspaces, steer and egress$`, s.raceRuns)
	ctx.Step(`^every package passes with no data race$`, s.everyPackagePasses)

	ctx.Step(`^exceptionsBefore equal to the 101 baseline$`, s.baselineIs101)
	ctx.Step(`^the gate prints its exceptions: line on the stage head$`, s.gatePrintsExceptions)
	ctx.Step(`^the line equals the baseline byte for byte with no typeassert growth$`, s.equalsBaseline)
	ctx.Step(`^it equals the C2 probe's line$`, s.equalsProbe)

	ctx.Step(`^the stage base commit$`, s.stageBase)
	ctx.Step(`^git diff --quiet <base> -- tools/harness-gate runs$`, s.gitDiffGate)
	ctx.Step(`^it exits 0$`, s.exitsZero)
}

func TestE2E_non_test_source_repair_host_typeassert_and_formas_accessor(t *testing.T) {
	htaTmp = t.TempDir()
	// The gate's vet runs and the -race run are the two long runs; start both now
	// so they overlap the in-process scenarios. Steps read their memoized results.
	var wg sync.WaitGroup
	wg.Add(2)
	t.Cleanup(wg.Wait)
	go func() { defer wg.Done(); htaGate() }()
	go func() { defer wg.Done(); htaRace() }()
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_non_test_source_repair_host_typeassert_and_formas_accessor,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"non_test_source_repair_host_typeassert_and_formas_accessor.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}

//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	fslocal "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

// The swap classifier (classifyWith, attemptRec, mutate's budget) is internal
// to package fs/local, so these steps drive the stage's own fs/local tests in a
// child `go test -json` and assert every named test (and each subtest) passed
// and none skipped. The overlapping-root move is also driven here through the
// public fs/local seam on Windows; elsewhere the Windows half is vetted.

const wsrPkg = "./internal/world/fs/local"

// wsrEvent is one line of `go test -json`.
type wsrEvent struct {
	Action string
	Test   string
	Output string
}

type wsrState struct {
	mod     string
	results map[string]string // test (or test/subtest) -> last action
	output  map[string]*strings.Builder
}

// wsrModuleRoot walks up from the working directory to the harness go.mod.
func wsrModuleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil {
			first, _, _ := strings.Cut(string(b), "\n")
			if strings.TrimSpace(first) == "module github.com/smartpcr/agent-plugin/src/harness" {
				return dir, nil
			}
		}
		up := filepath.Dir(dir)
		if up == dir {
			return "", errors.New("the harness go.mod was not found above the working directory")
		}
		dir = up
	}
}

func (s *wsrState) goCmd(ctx context.Context, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = s.mod
	cmd.Env = append(append(os.Environ(), "GOWORK=off", "GOFLAGS="), env...)
	return cmd
}

// runTests runs `go test -json` on fs/local with run as the -run pattern
// (empty: the whole package) and records every test's final action.
func (s *wsrState) runTests(run string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	args := []string{"test", "-json", "-timeout", "15m"}
	if run != "" {
		args = append(args, "-run", run)
	}
	args = append(args, wsrPkg)
	cmd := s.goCmd(ctx, nil, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, runErr := cmd.Output()
	s.results = map[string]string{}
	s.output = map[string]*strings.Builder{}
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var ev wsrEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Test == "" {
			continue
		}
		if s.output[ev.Test] == nil {
			s.output[ev.Test] = &strings.Builder{}
		}
		s.output[ev.Test].WriteString(ev.Output)
		switch ev.Action {
		case "pass", "fail", "skip":
			s.results[ev.Test] = ev.Action
		}
	}
	if runErr != nil {
		var failed []string
		for t, a := range s.results {
			if a == "fail" {
				failed = append(failed, t+":\n"+s.output[t].String())
			}
		}
		return fmt.Errorf("go test %s failed: %v\n%s\n%s", strings.Join(args, " "), runErr, stderr.String(), strings.Join(failed, "\n"))
	}
	return nil
}

// assertPassed checks each named top-level test and all its subtests passed.
func (s *wsrState) assertPassed(names []string) error {
	for _, n := range names {
		switch a := s.results[n]; a {
		case "pass":
		case "":
			return fmt.Errorf("%s did not run (no such test in %s on %s)", n, wsrPkg, runtime.GOOS)
		default:
			return fmt.Errorf("%s ended %q, want pass:\n%s", n, a, s.output[n])
		}
		for t, a := range s.results {
			if strings.HasPrefix(t, n+"/") && a != "pass" {
				return fmt.Errorf("subtest %s ended %q, want pass:\n%s", t, a, s.output[t])
			}
		}
	}
	return nil
}

func wsrSplit(list string) []string {
	var out []string
	for _, n := range strings.Split(list, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

func (s *wsrState) namedTestsPass(list string) error {
	names := wsrSplit(list)
	if err := s.runTests("^(" + strings.Join(names, "|") + ")$"); err != nil {
		return err
	}
	return s.assertPassed(names)
}

func (s *wsrState) windowsTestsPass(list string) error {
	if runtime.GOOS != "windows" {
		return nil // the "elsewhere" step vets the Windows half
	}
	return s.namedTestsPass(list)
}

// casesExpect parses swap_test.go's TestClassifyWithMapsSwappedPathsIntoTheAllowedSet
// case table and checks each named case expects the given code, then that the
// case ran as a passing subtest.
func (s *wsrState) casesExpect(c1, c2, c3, c4, w1, w2, w3, w4 string) error {
	const test = "TestClassifyWithMapsSwappedPathsIntoTheAllowedSet"
	codes := map[string]string{
		"CodeSandboxDenied": string(fs.CodeSandboxDenied),
		"CodeNotFound":      string(fs.CodeNotFound),
		"CodeNotDirectory":  string(fs.CodeNotDirectory),
		"CodeIO":            string(fs.CodeIO),
		"CodePermission":    string(fs.CodePermission),
	}
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(s.mod, "internal", "world", "fs", "local", "swap_test.go"), nil, 0)
	if err != nil {
		return err
	}
	table := map[string]string{}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != test {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			cl, ok := n.(*ast.CompositeLit)
			if !ok || len(cl.Elts) != 3 {
				return true
			}
			lit, ok1 := cl.Elts[0].(*ast.BasicLit)
			sel, ok2 := cl.Elts[2].(*ast.SelectorExpr)
			if ok1 && ok2 && lit.Kind == token.STRING {
				name, _ := strconv.Unquote(lit.Value)
				table[name] = codes[sel.Sel.Name]
			}
			return true
		})
	}
	for i, c := range []string{c1, c2, c3, c4} {
		want := []string{w1, w2, w3, w4}[i]
		got, ok := table[c]
		if !ok {
			return fmt.Errorf("%s has no case %q (cases: %v)", test, c, table)
		}
		if got != want {
			return fmt.Errorf("case %q expects %q, want %q", c, got, want)
		}
		if want == string(fs.CodeIO) || want == string(fs.CodePermission) {
			return fmt.Errorf("case %q expects %q, outside the FS-1 allowed set", c, want)
		}
		sub := test + "/" + strings.ReplaceAll(c, " ", "_")
		if a := s.results[sub]; a != "pass" {
			return fmt.Errorf("subtest %s ended %q, want pass", sub, a)
		}
	}
	return nil
}

// heldOpenMove moves W/sub/file to W/other under write roots W and W/sub while
// the source is held open without delete sharing, so every rename fails with
// a real ERROR_SHARING_VIOLATION; nothing was swapped, so the code is mapErr's.
func (s *wsrState) heldOpenMove(want string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	tmp, err := os.MkdirTemp("", "wsr-e2e-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	w := filepath.Join(tmp, "W")
	sub := filepath.Join(w, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		return err
	}
	src, dst := filepath.Join(sub, "file"), filepath.Join(w, "other")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		return err
	}
	h, err := os.Open(src) // Go opens without FILE_SHARE_DELETE on Windows
	if err != nil {
		return err
	}
	pol := sandboxtest.Policy(sandbox.WorkspaceWrite, w, sub)
	_, merr := fslocal.New().Move(context.Background(), fs.Ref{Path: src}, fs.Ref{Path: dst}, fs.MoveOptions{}, pol)
	_ = h.Close()
	if got := string(herr.Kind(merr)); got != want {
		return fmt.Errorf("held-open move under overlapping roots: %v (code %q), want %q", merr, got, want)
	}
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("the source moved although the rename failed: %v", err)
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the destination exists after a refused move: %v", err)
	}
	return nil
}

func (s *wsrState) vetFor(goos string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := s.goCmd(ctx, []string{"GOOS=" + goos, "GOARCH=amd64", "CGO_ENABLED=0"}, "vet", wsrPkg)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("GOOS=%s go vet %s: %v\n%s", goos, wsrPkg, err, out)
	}
	return nil
}

func (s *wsrState) windowsHalfVets() error {
	if runtime.GOOS == "windows" {
		return nil // ran natively above
	}
	return s.vetFor("windows")
}

func (s *wsrState) nonWindowsVets() error {
	return s.vetFor("linux")
}

// wholePackagePasses runs the native fs/local build, so on a Windows host it
// cannot prove non-Windows behaviour: there it records the compile-only
// evidence (GOOS=linux vet) and skips the scenario's behavioural steps, which
// leaves the scenario open until it runs on a non-Windows host.
func (s *wsrState) wholePackagePasses() error {
	if runtime.GOOS == "windows" {
		if err := s.nonWindowsVets(); err != nil {
			return err
		}
		wsrNonWindowsUnverified = "non-Windows behaviour is unverified on a windows gate host: only GOOS=linux go vet (compile-only) ran; rerun this scenario on a non-Windows host"
		fmt.Fprintln(os.Stderr, "SKIP:", wsrNonWindowsUnverified)
		return fmt.Errorf("%w: %s", godog.ErrSkip, wsrNonWindowsUnverified)
	}
	if err := s.runTests(""); err != nil {
		return err
	}
	if len(s.results) == 0 {
		return errors.New("no fs/local test ran")
	}
	return nil
}

// wsrNonWindowsUnverified holds the reason the non-Windows behaviour steps
// were skipped; godog counts a scenario with skipped steps as passed, so the
// test re-reports it as an explicit skipped subtest.
var wsrNonWindowsUnverified string

func wsrNoop() error { return nil }

func InitializeScenario_independent_product_fixes_windows_swap_refusal_codes(ctx *godog.ScenarioContext) {
	s := &wsrState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		mod, err := wsrModuleRoot()
		s.mod = mod
		s.results, s.output = nil, nil
		return c, err
	})

	ctx.Step(`^the fs/local classifyWith seam with an injected errno 32$`, wsrNoop)
	ctx.Step(`^it classifies re-resolutions that escape the root, miss a component, hit a non-directory parent and change the target ID$`, wsrNoop)
	ctx.Step(`^the fs/local classifyWith seam with an unchanged identity, a non-reparse errno 5 and an unrecorded attempt$`, wsrNoop)
	ctx.Step(`^classifyWith runs on each$`, wsrNoop)
	ctx.Step(`^an attempt that returns changed errno 32 on every one of its 64 tries$`, wsrNoop)
	ctx.Step(`^mutate ends$`, wsrNoop)
	ctx.Step(`^write roots W and W/sub on the gate host's temp dir$`, wsrNoop)
	ctx.Step(`^a move of W/sub/file to W/other meets a sharing violation with and without a junction swap$`, wsrNoop)
	ctx.Step(`^the existing fs/local swap stress test on the gate host's temp dir$`, wsrNoop)
	ctx.Step(`^writes race a link swap for its configured iterations$`, wsrNoop)
	ctx.Step(`^the non-Windows build of fs/local$`, wsrNoop)
	ctx.Step(`^the existing fs/local tests run$`, wsrNoop)

	ctx.Step(`^the fs/local tests "([^"]*)" pass without skipping$`, s.namedTestsPass)
	ctx.Step(`^its passing cases "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)" expect "([^"]*)", "([^"]*)", "([^"]*)" and "([^"]*)"$`, s.casesExpect)
	ctx.Step(`^on Windows the fs/local tests "([^"]*)" pass without skipping$`, s.windowsTestsPass)
	ctx.Step(`^on Windows a public Move of a held-open source under overlapping roots is refused with "([^"]*)"$`, s.heldOpenMove)
	ctx.Step(`^elsewhere the Windows half of fs/local compiles under vet$`, s.windowsHalfVets)
	ctx.Step(`^the whole fs/local package passes$`, s.wholePackagePasses)
	ctx.Step(`^the non-Windows build of fs/local compiles under vet$`, s.nonWindowsVets)
}

func TestE2E_independent_product_fixes_windows_swap_refusal_codes(t *testing.T) {
	wsrNonWindowsUnverified = ""
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_independent_product_fixes_windows_swap_refusal_codes,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"independent_product_fixes_windows_swap_refusal_codes.feature"},
			TestingT: t,
		},
	}
	failed := suite.Run() != 0
	if r := wsrNonWindowsUnverified; r != "" {
		t.Run("non-Windows behaviour unchanged (behavioural assertions)", func(t *testing.T) { t.Skip(r) })
	}
	if failed {
		t.Fatal("windows swap refusal codes e2e scenarios failed")
	}
}

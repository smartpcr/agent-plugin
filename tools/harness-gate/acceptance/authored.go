package acceptance

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ScenarioTestsDir is the directory of the product's scenario tests, relative to the
// repository root, that MissingScenarioTests scans (M5-W-5).
const ScenarioTestsDir = "src/harness/internal/testkit/scenarios"

// Reasons an indexed M5 scenario is not authored.
const (
	NoScenarioTest   = "no scenario test"
	MissingPreflight = "missing preflight"
	MissingCleanup   = "missing cleanup"
)

// Unauthored is an indexed M5 scenario with no authored test, or whose test reaches
// no preflight or no cleanup call; Reason holds each that applies, in that order.
type Unauthored struct {
	ID     string
	Stage  string // the index key that runs it
	Test   string // "file: TestXxx", "" when there is none
	Reason []string
}

func (u Unauthored) String() string {
	s := u.ID + ": " + strings.Join(u.Reason, ", ")
	if u.Test != "" {
		s += " (" + u.Test + ")"
	}
	return s
}

// MissingScenarioTests is the M5 authoring check (M5-W-5, implementation-plan Stage
// 1.2): every scenario x indexes under an M5 key (DH-S-49..DH-S-59) has a
// "//dsh:scenario <id>" TestXxx in a *_scenario_test.go file below dir under
// "//go:build scenario", and that test reaches a preflight (a function or method whose
// name contains "preflight") and a cleanup (one whose name contains "cleanup", such as
// t.Cleanup), case-insensitively. It reaches one when its body calls it, or calls by
// plain name a function of its own package that reaches it, in any test file of the
// directory and to any depth (reachCalls, P-285 (4)). It returns the scenarios that
// fail, in index order. Entries under earlier keys keep the scenario-index gate's rules.
// A missing dir authors nothing; a scenario file that lacks the exact build constraint,
// or a test file beside one that does not parse, is an error.
func MissingScenarioTests(x *Index, dir string) ([]Unauthored, error) {
	tests, err := scanAuthored(dir)
	if err != nil {
		return nil, err
	}
	var out []Unauthored
	for _, s := range x.Stages {
		if !m5IndexStage(s.ID) {
			continue
		}
		for _, e := range s.Scenarios {
			t, ok := tests[e.ID]
			if !ok {
				out = append(out, Unauthored{ID: e.ID, Stage: s.ID, Reason: []string{NoScenarioTest}})
				continue
			}
			u := Unauthored{ID: e.ID, Stage: s.ID, Test: t.where}
			if !t.preflight {
				u.Reason = append(u.Reason, MissingPreflight)
			}
			if !t.cleanup {
				u.Reason = append(u.Reason, MissingCleanup)
			}
			if len(u.Reason) > 0 {
				out = append(out, u)
			}
		}
	}
	return out, nil
}

// authoredTest is what MissingScenarioTests reads of one scenario test.
type authoredTest struct {
	where              string
	preflight, cleanup bool
}

// scanAuthored reads the scenario tests of the *_scenario_test.go files below dir, by
// scenario ID, walking the tree as the scenario-index gate's scan does (testdata,
// vendor, hidden directories and nested modules skipped), so a scenario in a
// subpackage that the gate indexes and "go test ./.../scenarios/..." runs is authored
// here too. Each file must pass ParseScenarioFile, the scenario-index gate's own
// check (the exact build constraint, at least one directive, every directive on a
// top-level TestXxx function), and every test it names must be one go test runs
// (isGoTest): a directive on a helper, a method or a function go test skips is an
// error, never an authored scenario.
func scanAuthored(dir string) (map[string]authoredTest, error) {
	out := map[string]authoredTest{}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	var names []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if p != dir && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || isFile(filepath.Join(p, "go.mod"))) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), FileSuffix) {
			names = append(names, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	var errs []error
	packages := map[string]map[string]map[string][]*testFunc{} // by directory, package and function name
	for _, p := range names {
		src, err := os.ReadFile(p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		name := filepath.ToSlash(rel)
		scenarios, err := ParseScenarioFile(name, src)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		funcs := map[string]*ast.FuncDecl{}
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
				funcs[fn.Name.Name] = fn
			}
		}
		sub := filepath.Dir(p)
		if _, ok := packages[sub]; !ok {
			if packages[sub], err = readTestFuncs(sub); err != nil {
				errs = append(errs, err)
			}
		}
		testing := testingName(f)
		for _, s := range scenarios {
			fn := funcs[s.Test]
			if fn == nil || !isGoTest(fn, testing) {
				errs = append(errs, fmt.Errorf("%s: %s %s is on %s, which is not a test go test runs (func TestXxx(t *testing.T) with a body)", name, Directive, s.ID, s.Test))
				continue
			}
			reach := newTestFunc(fn)
			reach.follow(packages[sub][f.Name.Name])
			out[s.ID] = authoredTest{where: name + ": " + fn.Name.Name, preflight: reach.preflight, cleanup: reach.cleanup}
		}
	}
	return out, errors.Join(errs...)
}

// testFunc is one function declaration of a package's test files: whether it reaches a
// preflight and a cleanup, and the functions its body calls by plain name.
type testFunc struct {
	preflight, cleanup bool
	calls              []string
}

// newTestFunc reads what fn's body calls itself, closures included.
func newTestFunc(fn *ast.FuncDecl) *testFunc {
	out := &testFunc{}
	if fn.Body == nil {
		return out
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := strings.ToLower(callName(call.Fun))
		out.preflight = out.preflight || strings.Contains(name, "preflight")
		out.cleanup = out.cleanup || strings.Contains(name, "cleanup")
		if name := calledFunc(call.Fun); name != "" {
			out.calls = append(out.calls, name)
		}
		return true
	})
	return out
}

// follow adds to f what each function it calls reaches, as funcs holds it, and reports
// whether that changed f. A name with several declarations, one for each build tag,
// reaches only what every one of them does.
func (f *testFunc) follow(funcs map[string][]*testFunc) bool {
	before := *f
	for _, name := range f.calls {
		decls := funcs[name]
		if len(decls) == 0 {
			continue
		}
		preflight, cleanup := true, true
		for _, d := range decls {
			preflight = preflight && d.preflight
			cleanup = cleanup && d.cleanup
		}
		f.preflight = f.preflight || preflight
		f.cleanup = f.cleanup || cleanup
	}
	return f.preflight != before.preflight || f.cleanup != before.cleanup
}

// reachCalls follows the calls between funcs until nothing changes. A function starts
// with its own calls and only gains, so functions that call each other end, and reach
// nothing that none of them calls.
func reachCalls(funcs map[string][]*testFunc) {
	for changed := true; changed; {
		changed = false
		for _, decls := range funcs {
			for _, d := range decls {
				changed = d.follow(funcs) || changed
			}
		}
	}
}

// readTestFuncs reads the top-level functions of dir's *_test.go files, by package name
// and function name, with what each reaches. Methods are left out: a call of one is
// judged by its name alone.
func readTestFuncs(dir string) (map[string]map[string][]*testFunc, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string][]*testFunc{}
	var errs []error
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, e.Name()), nil, 0)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		funcs := out[f.Name.Name]
		if funcs == nil {
			funcs = map[string][]*testFunc{}
			out[f.Name.Name] = funcs
		}
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
				funcs[fn.Name.Name] = append(funcs[fn.Name.Name], newTestFunc(fn))
			}
		}
	}
	for _, funcs := range out {
		reachCalls(funcs)
	}
	return out, errors.Join(errs...)
}

// testingName is the name f imports package testing under, "" when it does not.
func testingName(f *ast.File) string {
	for _, imp := range f.Imports {
		if imp.Path.Value != `"testing"` {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		return "testing"
	}
	return ""
}

// isGoTest reports whether fn is a function go test runs as a test: a top-level,
// non-generic func TestXxx(t *testing.T) with a body and no results, where Xxx does
// not start with a lower-case letter; testing is the file's name for package testing.
func isGoTest(fn *ast.FuncDecl, testing string) bool {
	rest, ok := strings.CutPrefix(fn.Name.Name, "Test")
	if !ok || fn.Recv != nil || fn.Body == nil || testing == "" || testing == "_" || testing == "." {
		return false
	}
	if r, _ := utf8.DecodeRuneInString(rest); rest != "" && unicode.IsLower(r) {
		return false
	}
	typ := fn.Type
	if typ.TypeParams != nil || typ.Results != nil || typ.Params == nil || len(typ.Params.List) != 1 || len(typ.Params.List[0].Names) > 1 {
		return false
	}
	star, ok := typ.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "T" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == testing
}

// callName is the name a call expression calls: f of f(...), Sel of x.Sel(...), and
// the same through a generic instantiation.
func callName(fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.IndexExpr:
		return callName(f.X)
	case *ast.IndexListExpr:
		return callName(f.X)
	}
	return ""
}

// calledFunc is the package's function that a call expression calls by plain name, "" for
// a method, a function of another package and a local variable or parameter that has a
// function's name.
func calledFunc(fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.Ident:
		if f.Obj != nil && f.Obj.Kind != ast.Fun {
			return ""
		}
		return f.Name
	case *ast.IndexExpr:
		return calledFunc(f.X)
	case *ast.IndexListExpr:
		return calledFunc(f.X)
	}
	return ""
}

// RequireAuthored is the authoring check of "harness-gate require --stage <stage>" for
// the repository at root: the scenarios of stage that MissingScenarioTests reports,
// as one error naming each, or nil.
func RequireAuthored(root string, x *Index, stage string) error {
	if !m5IndexStage(stage) {
		return nil
	}
	missing, err := MissingScenarioTests(x, filepath.Join(root, filepath.FromSlash(ScenarioTestsDir)))
	if err != nil {
		return err
	}
	var lines []string
	for _, u := range missing {
		if u.Stage == stage {
			lines = append(lines, "  "+u.String())
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return fmt.Errorf("%s: %d indexed scenarios are not authored in %s (M5-W-5; a //dsh:scenario test under //go:build scenario with a preflight and a cleanup call):\n%s",
		stage, len(lines), ScenarioTestsDir, strings.Join(lines, "\n"))
}

package acceptance

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// Unauthored is an indexed M5 scenario with no authored test, or whose test lacks
// a preflight or a cleanup call; Reason holds each that applies, in that order.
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
// "//dsh:scenario <id>" TestXxx in a *_scenario_test.go file of dir under
// "//go:build scenario", and that test's body calls a preflight (a function or method
// whose name contains "preflight") and a cleanup (one whose name contains "cleanup",
// such as t.Cleanup), case-insensitively. It returns the scenarios that fail, in index
// order. Entries under earlier keys keep the scenario-index gate's rules. A missing dir
// authors nothing; a scenario file that does not parse, or lacks the exact build
// constraint, is an error.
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

// scanAuthored reads the scenario tests of the *_scenario_test.go files directly in
// dir, by scenario ID.
func scanAuthored(dir string) (map[string]authoredTest, error) {
	out := map[string]authoredTest{}
	names, err := filepath.Glob(filepath.Join(dir, "*"+FileSuffix))
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	var errs []error
	for _, p := range names {
		src, err := os.ReadFile(p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		name := filepath.ToSlash(filepath.Base(p))
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, parser.ParseComments)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := checkConstraint(name, f); err != nil {
			errs = append(errs, err)
			continue
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Doc == nil || fn.Body == nil {
				continue
			}
			for _, c := range fn.Doc.List {
				id, d, ok := directiveID(c.Text)
				if !ok || d != Directive {
					continue
				}
				t := authoredTest{where: name + ": " + fn.Name.Name}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						name := strings.ToLower(callName(call.Fun))
						t.preflight = t.preflight || strings.Contains(name, "preflight")
						t.cleanup = t.cleanup || strings.Contains(name, "cleanup")
					}
					return true
				})
				out[id] = t
			}
		}
	}
	return out, errors.Join(errs...)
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

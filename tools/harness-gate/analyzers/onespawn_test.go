package analyzers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// TestDetachAllowedIsTheArchtestList keeps DetachAllowed equal, in order, to
// archtest.DetachAllowed (C242 rule 7, INV-M5-17), read from its source because
// the gate module does not import the harness module. Without it one check could
// allow a detached start the other refuses.
func TestDetachAllowedIsTheArchtestList(t *testing.T) {
	src := filepath.FromSlash("../../../src/harness/internal/archtest/spawn.go")
	f, err := parser.ParseFile(token.NewFileSet(), src, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "DetachAllowed" || len(vs.Values) != 1 {
			return true
		}
		lit, ok := vs.Values[0].(*ast.CompositeLit)
		if !ok {
			t.Fatalf("%s: DetachAllowed is not a literal", src)
		}
		found = true
		for _, e := range lit.Elts {
			bl, ok := e.(*ast.BasicLit)
			if !ok || bl.Kind != token.STRING {
				t.Fatalf("%s: DetachAllowed element %T is not a string literal", src, e)
			}
			v, err := strconv.Unquote(bl.Value)
			if err != nil {
				t.Fatal(err)
			}
			dirs = append(dirs, v)
		}
		return false
	})
	if !found {
		t.Fatalf("%s declares no DetachAllowed", src)
	}
	if !slices.Equal(dirs, DetachAllowed) {
		t.Fatalf("archtest.DetachAllowed = %q, analyzers.DetachAllowed = %q", dirs, DetachAllowed)
	}
}

package plugin

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestReasonsListsEveryReasonConstant guards the hand-maintained Reasons table
// that PluginProtocol.describe serves as `errors`: every exported Reason* string
// constant of the plugin/ namespace declared in this package must appear in it
// exactly once, and it must hold nothing else.
func TestReasonsListsEveryReasonConstant(t *testing.T) {
	declared := declaredReasonConstants(t)
	if len(declared) == 0 {
		t.Fatal("found no Reason* constants; the AST scan is broken")
	}

	byValue := map[string]string{}
	for name, value := range declared {
		if other, dup := byValue[value]; dup {
			t.Errorf("constants %s and %s share the reason %q", other, name, value)
		}
		byValue[value] = name
	}

	listed := map[string]bool{}
	for _, reason := range Reasons {
		if listed[reason] {
			t.Errorf("Reasons lists %q more than once", reason)
		}
		listed[reason] = true
		if _, ok := byValue[reason]; !ok {
			t.Errorf("Reasons lists %q, which no Reason* constant declares", reason)
		}
	}

	var missing []string
	for value, name := range byValue {
		if !listed[value] {
			missing = append(missing, name+" ("+value+")")
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("Reasons omits %s", m)
	}
}

// declaredReasonConstants parses the package's non-test sources and returns the
// exported Reason* constants whose value is a plugin/ string literal.
func declaredReasonConstants(t *testing.T) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string]string{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, id := range vs.Names {
					if !id.IsExported() || !strings.HasPrefix(id.Name, "Reason") || i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					value, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatalf("%s: unquote %s: %v", name, id.Name, err)
					}
					if !strings.HasPrefix(value, "plugin/") {
						continue
					}
					if prev, dup := out[id.Name]; dup {
						t.Fatalf("%s declared twice (%q, %q)", id.Name, prev, value)
					}
					out[id.Name] = value
				}
			}
		}
	}
	return out
}

package archtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
)

// UIOwner is the directory, relative to the harness module root, of the only
// package that turns text into trusted HTML (architecture.md §3.4 rule 2).
const UIOwner = "internal/ui"

// SanitizerOwner is the directory, relative to the harness module root, of the
// only package that may call ui.FromSanitizer (architecture.md §3.4 rule 1).
const SanitizerOwner = "internal/ui/render"

// uiPath and templatePath are the import paths of the types rule 2 guards.
const (
	uiPath       = "github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	templatePath = "html/template"
)

// trustedTypes are html/template's string types that bypass its escaping.
var trustedTypes = []string{"HTML", "HTMLAttr", "JS", "JSStr", "CSS", "URL", "Srcset"}

// Loaded is the part of one `go list -export -deps -json` record rule 2 type-checks.
type Loaded struct {
	ImportPath string
	Dir        string
	DepOnly    bool
	GoFiles    []string
	Export     string
	ImportMap  map[string]string
}

// ParseLoaded reads the stream of JSON objects `go list -export -deps -json` prints.
func ParseLoaded(r io.Reader) ([]Loaded, error) {
	var pkgs []Loaded
	dec := json.NewDecoder(r)
	for {
		var p Loaded
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			return pkgs, nil
		} else if err != nil {
			return nil, err
		}
		pkgs = append(pkgs, p)
	}
}

// SafeHTMLForgeries is archtest rule 2 (DH-D-UICORE-1, TC-10s). It type-checks
// the non-test files of every listed package (not DepOnly) against the export
// data of its dependencies and names each conversion whose target type is one
// of html/template's trusted types or ui.SafeHTML, each constant expression
// that takes one of those types implicitly (an untyped constant assigned,
// returned, stored or passed as one), and each instantiation of a generic
// function or type at one, outside the package whose directory is
// UIOwner below base. Resolving by type, not by spelling, catches renamed and
// dot imports and type aliases. Positions are relative to base. Only a
// registered view, Join and FromSanitizer make trusted HTML; a subpackage of
// internal/ui is not exempt. It also names each use of ui.FromSanitizer, called
// or taken as a value, outside SanitizerOwner (rule 1), internal/ui itself included: only the sanitizer mints
// SafeHTML from model text. Nothing listed is an error, so a wrong root cannot pass.
func SafeHTMLForgeries(base string, pkgs []Loaded) ([]string, error) {
	base, err := filepath.Abs(base)
	if err != nil {
		return nil, err
	}
	exports := map[string]string{}
	for _, p := range pkgs {
		if p.Export != "" {
			exports[p.ImportPath] = p.Export
		}
	}
	// sanitizers are the import paths whose FromSanitizer rule 1 guards: the real
	// internal/ui and the package at UIOwner below base, so a seeded tree's own
	// ui package is guarded the same way.
	sanitizers := []string{uiPath}
	for _, p := range pkgs {
		if rel, err := filepath.Rel(base, p.Dir); err == nil && !p.DepOnly && filepath.ToSlash(rel) == UIOwner {
			sanitizers = append(sanitizers, p.ImportPath)
		}
	}
	var todo []Loaded
	for _, p := range pkgs {
		if !p.DepOnly && len(p.GoFiles) > 0 {
			todo = append(todo, p)
		}
	}
	if len(todo) == 0 {
		return nil, fmt.Errorf("archtest: no Go package to check")
	}
	// Each package is type-checked on its own, against export data only, so the
	// packages are checked side by side. The first error in package order is
	// returned, as a one-by-one walk would.
	type result struct {
		found []string
		err   error
	}
	fset := token.NewFileSet()
	results := make([]result, len(todo))
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(todo)) {
		wg.Go(func() {
			for i := range next {
				found, err := forgeriesIn(base, fset, todo[i], exports, sanitizers)
				results[i] = result{found, err}
			}
		})
	}
	for i := range todo {
		next <- i
	}
	close(next)
	wg.Wait()
	var found []string
	for _, r := range results {
		if r.err != nil {
			return nil, r.err
		}
		found = append(found, r.found...)
	}
	slices.Sort(found)
	return found, nil
}

// forgeriesIn is SafeHTMLForgeries over one listed package: it type-checks p's
// non-test files and names each finding in them.
func forgeriesIn(base string, fset *token.FileSet, p Loaded, exports map[string]string, sanitizers []string) ([]string, error) {
	rel, err := filepath.Rel(base, p.Dir)
	if err != nil {
		return nil, err
	}
	var found []string
	// internal/ui may make trusted HTML, but it is not exempt from rule 1:
	// it is type-checked for FromSanitizer uses only.
	owner := filepath.ToSlash(rel) == UIOwner
	files := make([]*ast.File, 0, len(p.GoFiles))
	for _, name := range p.GoFiles {
		f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		if m, ok := p.ImportMap[path]; ok {
			path = m
		}
		file, ok := exports[path]
		if !ok {
			return nil, fmt.Errorf("archtest: no export data for %s", path)
		}
		return os.Open(file)
	})
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Instances: map[*ast.Ident]types.Instance{}, Uses: map[*ast.Ident]types.Object{}}
	if _, err := (&types.Config{Importer: imp}).Check(p.ImportPath, fset, files, info); err != nil {
		return nil, fmt.Errorf("archtest: type-check %s: %w", p.ImportPath, err)
	}
	where := func(pos token.Pos) string {
		at := fset.Position(pos)
		if r, err := filepath.Rel(base, at.Filename); err == nil {
			at.Filename = filepath.ToSlash(r)
		}
		return at.String()
	}
	for _, f := range files {
		if owner {
			break
		}
		ast.Inspect(f, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			if call, ok := e.(*ast.CallExpr); ok && len(call.Args) == 1 {
				if tv, ok := info.Types[call.Fun]; ok && tv.IsType() {
					if name, bad := guarded(tv.Type); bad {
						found = append(found, fmt.Sprintf("%s: a conversion to %s is made only in %s", where(call.Pos()), name, UIOwner))
						return false
					}
				}
			}
			// An untyped constant takes a guarded type by assignment alone
			// (var, return, field, argument, operand): no conversion is spelled.
			if tv, ok := info.Types[e]; ok && tv.Value != nil {
				if name, bad := guarded(tv.Type); bad && !typedConst(info, e) {
					found = append(found, fmt.Sprintf("%s: a constant of type %s is made only in %s", where(e.Pos()), name, UIOwner))
					return false
				}
			}
			return true
		})
	}
	if filepath.ToSlash(rel) != SanitizerOwner {
		for id, obj := range info.Uses {
			if fn, ok := obj.(*types.Func); ok && fn.Pkg() != nil && slices.Contains(sanitizers, fn.Pkg().Path()) && fn.Name() == "FromSanitizer" {
				found = append(found, fmt.Sprintf("%s: ui.FromSanitizer is called only from %s", where(id.Pos()), SanitizerOwner))
			}
		}
	}
	for id, inst := range info.Instances {
		if owner {
			break
		}
		for i := 0; i < inst.TypeArgs.Len(); i++ {
			if name, bad := guarded(inst.TypeArgs.At(i)); bad {
				found = append(found, fmt.Sprintf("%s: %s instantiated at %s may convert to it outside %s", where(id.Pos()), id.Name, name, UIOwner))
			}
		}
	}
	return found, nil
}

// typedConst reports whether e names a constant declared with a guarded type:
// that constant is made, and checked, where it is declared.
func typedConst(info *types.Info, e ast.Expr) bool {
	var id *ast.Ident
	switch x := ast.Unparen(e).(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	default:
		return false
	}
	c, ok := info.Uses[id].(*types.Const)
	if !ok {
		return false
	}
	_, bad := guarded(c.Type())
	return bad
}

// guarded reports whether t, through any alias, is a type rule 2 guards.
func guarded(t types.Type) (string, bool) {
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return "", false
	}
	pkg, name := n.Obj().Pkg().Path(), n.Obj().Name()
	if (pkg == templatePath && slices.Contains(trustedTypes, name)) || (pkg == uiPath && name == "SafeHTML") {
		return pkg + "." + name, true
	}
	return "", false
}

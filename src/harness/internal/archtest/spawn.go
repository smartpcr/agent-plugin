package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
)

// SpawnOwner is the directory, relative to the harness module root, below which
// non-test code may start a program (DH-D-EXEC-1).
const SpawnOwner = "internal/world/subprocess"

// DetachAllowed are the directories, relative to the harness module root, whose
// non-test files may set subprocess.Spec.Detach (C242 rule 7, INV-M5-17): the
// browser opener, the "open in" launcher and the two test packages. Every other
// start is owned: tree owner, Registry and stop ladder.
var DetachAllowed = []string{
	"internal/host/launch",
	"internal/host/openpath",
	"internal/world/subprocess/subprocesstest",
	"internal/testkit/scenariodriver",
}

// spawnCalls are the functions that start a program without os/exec, by import
// path; an empty list means every function of the package.
var spawnCalls = map[string][]string{
	"os":                       {"StartProcess"},
	"syscall":                  {"StartProcess", "ForkExec", "Exec", "CreateProcess", "CreateProcessAsUser"},
	"golang.org/x/sys/unix":    {"Exec", "ForkExec"},
	"golang.org/x/sys/windows": {"CreateProcess", "CreateProcessAsUser", "ShellExecute", "ShellExecuteEx"},
	"os/exec":                  nil,
}

// Spawns is the source half of the onespawn rule: it parses every non-test Go file
// of fsys (the harness module tree) outside SpawnOwner and testdata directories,
// and names each call that starts a program. The import half is the os/exec
// rule in Rules.
func Spawns(fsys fs.FS) ([]string, error) {
	var found []string
	err := eachSource(fsys, []string{SpawnOwner}, func(fset *token.FileSet, _ string, f *ast.File) {
		found = append(found, spawnsIn(fset, f)...)
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(found)
	return found, nil
}

// parseFile parses one Go file of fsys.
func parseFile(fsys fs.FS, fset *token.FileSet, p string) (*ast.File, error) {
	src, err := fs.ReadFile(fsys, p)
	if err != nil {
		return nil, err
	}
	return parser.ParseFile(fset, p, src, parser.SkipObjectResolution)
}

func spawnsIn(fset *token.FileSet, f *ast.File) []string {
	local := map[string]string{} // local name -> import path
	var found []string
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if _, ok := spawnCalls[p]; !ok {
			continue
		}
		name := path.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		switch name {
		case "_":
		case ".":
			found = append(found, fmt.Sprintf("%s: dot import of %s hides its calls from the onespawn check", fset.Position(imp.Pos()), p))
		default:
			local[name] = p
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		p, ok := local[id.Name]
		if !ok {
			return true
		}
		if names := spawnCalls[p]; names == nil || slices.Contains(names, sel.Sel.Name) {
			found = append(found, fmt.Sprintf("%s: %s.%s starts a program outside %s", fset.Position(sel.Pos()), p, sel.Sel.Name, SpawnOwner))
		}
		return true
	})
	return found
}

// Detaches is rule 7 of C242 (INV-M5-17): it parses every non-test Go file of
// fsys (the harness module tree) outside testdata directories and names each
// package directory that sets subprocess.Spec.Detach -- a Spec literal keyed
// Detach with any value but false, or an assignment to a Detach field in a file
// of or importing the spawn package -- unless the directory is one of
// DetachAllowed. One violation is reported per directory, with the first place.
func Detaches(fsys fs.FS) ([]string, error) {
	first := map[string]string{}
	err := eachSource(fsys, nil, func(fset *token.FileSet, file string, f *ast.File) {
		dir := path.Dir(file)
		if _, seen := first[dir]; seen || slices.Contains(DetachAllowed, dir) {
			return
		}
		if pos, ok := detachIn(dir, f); ok {
			first[dir] = fset.Position(pos).String()
		}
	})
	if err != nil {
		return nil, err
	}
	found := make([]string, 0, len(first))
	for dir, at := range first {
		found = append(found, fmt.Sprintf("%s sets subprocess.Spec.Detach (%s); only %s may start a detached process (C242 rule 7, INV-M5-17)", dir, at, strings.Join(DetachAllowed, ", ")))
	}
	slices.Sort(found)
	return found, nil
}

// detachIn returns the first place f sets a Spec's Detach.
func detachIn(dir string, f *ast.File) (token.Pos, bool) {
	inside := dir == SpawnOwner
	spec := map[string]bool{} // local names of the spawn package
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil && p == SubprocessPackage {
			name := path.Base(p)
			if imp.Name != nil {
				name = imp.Name.Name
			}
			spec[name] = true
		}
	}
	if !inside && len(spec) == 0 {
		return token.NoPos, false
	}
	isSpec := func(t ast.Expr) bool {
		switch t := t.(type) {
		case *ast.SelectorExpr:
			x, ok := t.X.(*ast.Ident)
			return ok && spec[x.Name] && t.Sel.Name == "Spec"
		case *ast.Ident:
			return inside && t.Name == "Spec"
		}
		return false
	}
	isFalse := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && id.Name == "false"
	}
	var at token.Pos
	ast.Inspect(f, func(n ast.Node) bool {
		if at.IsValid() {
			return false
		}
		switch n := n.(type) {
		case *ast.CompositeLit:
			if n.Type == nil || !isSpec(n.Type) {
				return true
			}
			for _, e := range n.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Detach" && !isFalse(kv.Value) {
						at = kv.Pos()
					}
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Detach" && (len(n.Rhs) != len(n.Lhs) || !isFalse(n.Rhs[i])) {
					at = sel.Pos()
				}
			}
		}
		return true
	})
	return at, at.IsValid()
}

package analyzers

import (
	"go/ast"
	"go/types"
	"path"
	"strconv"
	"strings"
)

// OneSpawn reports an os/exec import outside internal/world/subprocess: every
// program is started through that one package (SP-12). It also reports a
// subprocess.Spec literal that sets no Launch: every start carries a launch plan,
// which the one starter executes (DH-D-EXEC-4, C38); and a Spec whose Detach is
// set outside DetachAllowed (C242 rule 7, INV-M5-17).
var OneSpawn = newAnalyzer("onespawn",
	"forbid importing os/exec outside internal/world/subprocess (SP-12), a subprocess.Spec literal without Launch (DH-D-EXEC-4) and Spec.Detach outside its allow-list (INV-M5-17)",
	OneSpawnFindings)

// SpawnPackage is the only package directory that may import os/exec.
const SpawnPackage = "internal/world/subprocess"

// DetachAllowed are the package directories whose non-test files may set
// subprocess.Spec.Detach (C242 rule 7, INV-M5-17): the browser opener, the "open
// in" launcher and the two test packages. Every other start is owned. It must
// equal archtest.DetachAllowed (src/harness/internal/archtest/spawn.go), which
// feeds the rule 7 detector; TestDetachAllowedIsTheArchtestList enforces that.
var DetachAllowed = []string{
	"internal/host/launch",
	"internal/host/openpath",
	"internal/world/subprocess/subprocesstest",
	"internal/testkit/scenariodriver",
}

// OneSpawnFindings is the onespawn predicate. Test files are not checked: SP-12 and
// the required plan are rules of the product's spawn path, a test may launch the
// toolchain itself, and a test proves the starter refuses a Spec without Launch.
func OneSpawnFindings(filename string, file *ast.File, info *types.Info) []Finding {
	if isTestFile(filename) {
		return nil
	}
	// Both separators are accepted on every host, so the verdict for a path does
	// not depend on the platform the analyzer runs on.
	dir := "/" + strings.Trim(path.Dir(strings.ReplaceAll(filename, `\`, "/")), "/") + "/"
	inside := strings.HasSuffix(dir, "/"+SpawnPackage+"/")
	detachOK := false
	for _, d := range DetachAllowed {
		detachOK = detachOK || strings.HasSuffix(dir, "/"+d+"/")
	}
	var out []Finding
	detached := func(pos ast.Node) {
		if !detachOK {
			out = append(out, Finding{Pos: pos.Pos(), Message: "subprocess.Spec.Detach set outside " + strings.Join(DetachAllowed, ", ") + ": every other start is owned (INV-M5-17)"})
		}
	}
	if !inside {
		for _, imp := range file.Imports {
			if imp.Path.Value == `"os/exec"` {
				out = append(out, Finding{Pos: imp.Pos(), Message: "os/exec imported outside " + SpawnPackage + ": start programs through " + SpawnPackage + " (SP-12)"})
			}
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			if !isSpawnSpec(file, info, n, inside) {
				return true
			}
			if !setsLaunch(n) {
				out = append(out, Finding{Pos: n.Pos(), Message: "subprocess.Spec without Launch: every start carries a launch plan (DH-D-EXEC-4)"})
			}
			if kv := keyed(n, "Detach"); kv != nil && !isFalse(kv.Value) {
				detached(kv)
			}
		case *ast.AssignStmt:
			for i, lhs := range n.Lhs {
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Detach" || !isSpecValue(file, info, sel.X, inside) {
					continue
				}
				if len(n.Rhs) != len(n.Lhs) || !isFalse(n.Rhs[i]) {
					detached(sel)
				}
			}
		}
		return true
	})
	return out
}

// keyed returns the element of lit keyed name, or nil.
func keyed(lit *ast.CompositeLit, name string) *ast.KeyValueExpr {
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok && k.Name == name {
				return kv
			}
		}
	}
	return nil
}

// isFalse reports whether e is the constant false: the one Detach value that
// starts an owned child.
func isFalse(e ast.Expr) bool {
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && id.Name == "false"
}

// isSpecValue reports whether x, the operand of a field assignment, is a
// subprocess.Spec or a pointer to one. With type information its type decides;
// without it, any operand in a file of or importing the spawn package counts,
// since a Detach field there is the Spec's.
func isSpecValue(file *ast.File, info *types.Info, x ast.Expr, inside bool) bool {
	if info != nil {
		if t := info.TypeOf(x); t != nil {
			if p, ok := types.Unalias(t).(*types.Pointer); ok {
				t = p.Elem()
			}
			named, ok := types.Unalias(t).(*types.Named)
			if !ok {
				return false
			}
			obj := named.Obj()
			return obj.Name() == "Spec" && obj.Pkg() != nil && isSpawnPath(obj.Pkg().Path())
		}
	}
	if inside {
		return true
	}
	for _, imp := range file.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil && isSpawnPath(p) {
			return true
		}
	}
	return false
}

// isSpawnPath reports whether p is the import path of the spawn package.
func isSpawnPath(p string) bool {
	return p == SpawnPackage || strings.HasSuffix(p, "/"+SpawnPackage)
}

// isSpawnSpec reports whether lit is a literal of the spawn package's Spec. With
// type information the literal's type decides, so an elided element type
// ([]subprocess.Spec{{...}}) counts too; without it the literal must name
// subprocess.Spec, or Spec inside the spawn package itself.
func isSpawnSpec(file *ast.File, info *types.Info, lit *ast.CompositeLit, inside bool) bool {
	if info != nil {
		if t := info.TypeOf(lit); t != nil {
			// An alias (type CommandSpec = subprocess.Spec) names the same type.
			named, ok := types.Unalias(t).(*types.Named)
			if !ok {
				return false
			}
			obj := named.Obj()
			return obj.Name() == "Spec" && obj.Pkg() != nil && isSpawnPath(obj.Pkg().Path())
		}
	}
	switch t := lit.Type.(type) {
	case *ast.SelectorExpr:
		x, ok := t.X.(*ast.Ident)
		if !ok || t.Sel.Name != "Spec" {
			return false
		}
		for _, imp := range file.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil || !isSpawnPath(p) {
				continue
			}
			if name, ok := importName(file, p); ok && name == x.Name {
				return true
			}
		}
	case *ast.Ident:
		return inside && t.Name == "Spec"
	}
	return false
}

// setsLaunch reports whether lit gives Launch: a keyed Launch element, or the
// positional form, which lists every field.
func setsLaunch(lit *ast.CompositeLit) bool {
	if len(lit.Elts) == 0 {
		return false
	}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Launch" {
			return true
		}
	}
	return false
}

package archtest

import (
	"fmt"
	"go/ast"
	"go/token"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
)

// WebOwner is the directory, relative to the harness module root, of the only
// package that writes the security headers (architecture.md §3.4 rule 3).
const WebOwner = "internal/host/web"

// archtestDir holds the rules themselves, which list the names they refuse.
const archtestDir = "internal/archtest"

// webPath is the import path of host/web.
const webPath = "github.com/smartpcr/agent-plugin/src/harness/internal/host/web"

// securityHeaders are the six header names host/web alone writes.
var securityHeaders = []string{"Content-Security-Policy", "X-Content-Type-Options", "Referrer-Policy",
	"Cross-Origin-Opener-Policy", "Cross-Origin-Resource-Policy", "Permissions-Policy"}

// webHeaderNames are host/web's exported names that carry the six headers.
var webHeaderNames = []string{"HeaderCSP", "HeaderContentTypeOptions", "HeaderReferrerPolicy",
	"HeaderOpenerPolicy", "HeaderResourcePolicy", "HeaderPermissionsPolicy", "SecurityHeaders"}

// SecurityHeaderWrites is archtest rule 3 (DH-T-API-2, TC-10s): it parses every
// non-test Go file of fsys outside WebOwner, this package and testdata directories and names
// each string literal equal, in any case, to one of the six security header names,
// and each use of host/web's names for them. A package that can name a header can
// set it; only host/web composes the set, so a second writer is refused here.
func SecurityHeaderWrites(fsys fs.FS) ([]string, error) {
	var found []string
	err := eachSource(fsys, []string{WebOwner, archtestDir}, func(fset *token.FileSet, _ string, f *ast.File) {
		local := importName(f, webPath)
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BasicLit:
				if n.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(n.Value)
				if err != nil {
					return true
				}
				if i := slices.IndexFunc(securityHeaders, func(h string) bool { return strings.EqualFold(h, s) }); i >= 0 {
					found = append(found, fmt.Sprintf("%s: the %s header is written only by %s", fset.Position(n.Pos()), securityHeaders[i], WebOwner))
				}
			case *ast.SelectorExpr:
				if id, ok := n.X.(*ast.Ident); ok && local != "" && id.Name == local && slices.Contains(webHeaderNames, n.Sel.Name) {
					found = append(found, fmt.Sprintf("%s: %s.%s names a security header only %s writes", fset.Position(n.Pos()), webPath, n.Sel.Name, WebOwner))
				}
			}
			return true
		})
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(found)
	return found, nil
}

// RoutesWithoutAccess is archtest rule 4 (DH-T-API-1): it parses every non-test Go
// file of fsys outside testdata directories and names each host/web Route literal
// with keyed fields and no Access, including elements of a []Route literal whose
// type is elided. Registration refuses such a route at run time; this refuses the
// source before it runs.
func RoutesWithoutAccess(fsys fs.FS) ([]string, error) {
	var found []string
	err := eachSource(fsys, nil, func(fset *token.FileSet, file string, f *ast.File) {
		local := importName(f, webPath)
		inWeb := path.Dir(file) == WebOwner
		isRoute := func(e ast.Expr) bool {
			switch e := e.(type) {
			case *ast.Ident:
				return inWeb && e.Name == "Route"
			case *ast.SelectorExpr:
				id, ok := e.X.(*ast.Ident)
				return ok && local != "" && id.Name == local && e.Sel.Name == "Route"
			}
			return false
		}
		check := func(lit *ast.CompositeLit) {
			for _, el := range lit.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					return // positional: every field, Access among them, is given
				}
				if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Access" {
					return
				}
			}
			found = append(found, fmt.Sprintf("%s: a web.Route literal without Access cannot register", fset.Position(lit.Pos())))
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if isRoute(lit.Type) {
				check(lit)
				return true
			}
			var elt ast.Expr
			switch t := lit.Type.(type) {
			case *ast.ArrayType:
				elt = t.Elt
			case *ast.MapType:
				elt = t.Value
			}
			if elt != nil && isRoute(elt) {
				for _, el := range lit.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						el = kv.Value
					}
					if c, ok := el.(*ast.CompositeLit); ok && c.Type == nil {
						check(c)
					}
				}
			}
			return true
		})
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(found)
	return found, nil
}

// importName is the local name f gives the import path p, or "" when f does not
// import it (or imports it blank or dot).
func importName(f *ast.File, p string) string {
	for _, imp := range f.Imports {
		if q, err := strconv.Unquote(imp.Path.Value); err != nil || q != p {
			continue
		}
		if imp.Name == nil {
			return path.Base(p)
		}
		if imp.Name.Name != "_" && imp.Name.Name != "." {
			return imp.Name.Name
		}
	}
	return ""
}

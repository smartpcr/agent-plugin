package archtest

import (
	"fmt"
	"go/ast"
	"go/token"
	"io/fs"
	"path"
	"slices"
)

// UIOwner is the directory, relative to the harness module root, of the only
// package that turns text into trusted HTML (architecture.md §3.4 rule 2).
const UIOwner = "internal/ui"

// uiPath and templatePath are the import paths rule 2 watches.
const (
	uiPath       = "github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	templatePath = "html/template"
)

// trustedTypes are html/template's string types that bypass its escaping.
var trustedTypes = []string{"HTML", "HTMLAttr", "JS", "JSStr", "CSS", "URL", "Srcset"}

// SafeHTMLForgeries is archtest rule 2 (DH-D-UICORE-1, TC-10s): it parses every
// non-test Go file of fsys outside UIOwner itself, this package and testdata
// directories and names each conversion to one of html/template's trusted types
// (template.HTML(s) and its kin), each conversion to ui.SafeHTML and each
// ui.SafeHTML literal with fields. Only a registered view, Join and
// FromSanitizer make trusted HTML; a subpackage of internal/ui is not exempt.
func SafeHTMLForgeries(fsys fs.FS) ([]string, error) {
	var found []string
	err := eachSource(fsys, []string{archtestDir}, func(fset *token.FileSet, file string, f *ast.File) {
		if path.Dir(file) == UIOwner {
			return
		}
		tmpl, ui := importName(f, templatePath), importName(f, uiPath)
		is := func(e ast.Expr, local string, names ...string) (string, bool) {
			sel, ok := e.(*ast.SelectorExpr)
			if !ok || local == "" {
				return "", false
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || id.Name != local || !slices.Contains(names, sel.Sel.Name) {
				return "", false
			}
			return sel.Sel.Name, true
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if name, ok := is(n.Fun, tmpl, trustedTypes...); ok {
					found = append(found, fmt.Sprintf("%s: a conversion to %s.%s is made only in %s", fset.Position(n.Pos()), templatePath, name, UIOwner))
				}
				if _, ok := is(n.Fun, ui, "SafeHTML"); ok {
					found = append(found, fmt.Sprintf("%s: a conversion to ui.SafeHTML is made only in %s", fset.Position(n.Pos()), UIOwner))
				}
			case *ast.CompositeLit:
				if _, ok := is(n.Type, ui, "SafeHTML"); ok && len(n.Elts) > 0 {
					found = append(found, fmt.Sprintf("%s: a ui.SafeHTML with content is built only in %s", fset.Position(n.Pos()), UIOwner))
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

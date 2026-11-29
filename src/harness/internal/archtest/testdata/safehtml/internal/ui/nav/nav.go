// Package nav is a subpackage of internal/ui: rule 2 does not exempt it.
package nav

import "html/template"

func Link(s string) template.HTML {
	return template.HTML("<a>" + s + "</a>") // seeded: a template.HTML conversion in internal/ui/nav
}

package page

import (
	tpl "html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

var (
	script = tpl.JS("alert(1)")    // seeded: a renamed html/template import
	forged = ui.SafeHTML{s: "<b>"} // seeded: a SafeHTML literal with content
	empty  = ui.SafeHTML{}
	text   = tpl.HTMLEscapeString("<b>")
)

package page

import (
	tpl "html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
)

var (
	script = tpl.JS("alert(1)") // seeded: a renamed html/template import
	empty  = ui.SafeHTML{}
	text   = tpl.HTMLEscapeString("<b>")
)

// as converts to any string type; instantiating it at a trusted type is a forgery.
func as[T ~string](s string) T { return T(s) }

var viaGeneric = as[tpl.HTML]("<b>") // seeded: a generic conversion instantiated at template.HTML

var plain = as[string]("<b>")

var _, _, _, _, _ = script, empty, text, viaGeneric, plain

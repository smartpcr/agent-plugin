package alias

import "html/template"

type trusted = template.HTML

var H = trusted("<b>") // seeded: a conversion through a type alias

type own template.HTML

var O = own("<b>") // a new named type is not template.HTML: escaped like any string

var Wrapped = func(s string) template.HTML { return template.HTML(s) } // seeded: a conversion captured in a function value

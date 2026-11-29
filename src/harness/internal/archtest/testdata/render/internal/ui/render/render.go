// Package render is the one package rule 1 lets import goldmark and bluemonday.
package render

import (
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
)

// Pipeline is the allowed use.
const Pipeline = goldmark.Parser + bluemonday.Policy

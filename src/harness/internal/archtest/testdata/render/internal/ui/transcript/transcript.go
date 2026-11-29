// Package transcript is the seeded violation of rule 1: a feature package
// rendering Markdown itself instead of through internal/ui/render.
package transcript

import "github.com/yuin/goldmark"

// Parser leaks the Markdown parser into a feature package.
const Parser = goldmark.Parser

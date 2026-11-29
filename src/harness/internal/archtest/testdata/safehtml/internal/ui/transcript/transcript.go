// Package transcript is a subpackage of internal/ui: rule 1 lets only
// internal/ui/render call ui.FromSanitizer.
package transcript

import "github.com/smartpcr/agent-plugin/src/harness/internal/ui"

func Body(s string) ui.SafeHTML {
	return ui.FromSanitizer([]byte(s)) // seeded: a FromSanitizer call outside internal/ui/render
}

var mint = ui.FromSanitizer // seeded: FromSanitizer taken as a value outside internal/ui/render

var _ = mint

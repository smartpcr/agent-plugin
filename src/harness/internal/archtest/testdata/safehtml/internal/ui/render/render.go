// Package render is the one package rule 1 lets call ui.FromSanitizer.
package render

import "github.com/smartpcr/agent-plugin/src/harness/internal/ui"

func Markdown(s string) ui.SafeHTML { return ui.FromSanitizer([]byte(s)) }

// Package stream is the seeded violation of rule 6: the hub imports a feature
// package beside the root contract.
package stream

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

// Draw draws through the feature package instead of the renderer.
func Draw() ui.SafeHTML { return shell.Page() }

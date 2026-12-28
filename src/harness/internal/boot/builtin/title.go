package builtin

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title/allprompts"
)

// Title is the title family's items (X6, DH-D-XMISC-4, C232): the all-prompts
// title provider. No shipped profile mounts it (M5-TC-44): a layer that sets
// session.title's provider to all-prompts inserts its entry.
func Title() []catalog.Item {
	return []catalog.Item{
		{Name: allprompts.Name, Component: allprompts.Component},
	}
}

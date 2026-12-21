package builtin

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title/allprompts"
)

// Title is the title family's items (X6, DH-D-XMISC-4, C232): the all-prompts
// title provider, an ordinary entry of base that costs nothing until
// session.title's Provider selects all-prompts (x-recommendations-misc.md §6.2).
func Title() []catalog.Item {
	return []catalog.Item{
		{Name: allprompts.Name, Component: allprompts.Component},
	}
}

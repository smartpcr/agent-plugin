package builtin

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/termtools"
)

// terminalTools is x.terminal.tools' item (DH-D-XHOOKS-8, C220), which X lists.
func terminalTools() catalog.Item { return termtools.Item() }

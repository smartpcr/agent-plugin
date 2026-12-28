package builtin

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/oar"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/ralph"
)

// loops is the items of x.ralph (DH-D-XHOOKS-6, C218) and x.oar (DH-D-XHOOKS-7,
// C219), which X lists.
func loops() []catalog.Item { return []catalog.Item{ralph.Item(), oar.Item()} }

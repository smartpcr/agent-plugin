package shell

import (
	"context"

	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/chat/fileactions"
)

// FiledragIsland is the gallery's <dsh-filedrag> island (DH-D-UICHAT-9):
// unframed, its module the assets' filedrag.js. The gallery draws the element
// around complete markup that works without script, so the island drawn bare
// holds nothing.
func FiledragIsland() Island {
	return Island{Tag: fileactions.Tag, Module: AssetModule(assets.Filedrag),
		Fallback: func(context.Context, ui.Req, Scope) (ui.SafeHTML, error) { return ui.SafeHTML{}, nil }}
}

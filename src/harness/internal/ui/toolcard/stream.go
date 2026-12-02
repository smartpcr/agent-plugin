package toolcard

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript/live"
)

// preparing draws a call the in-flight attempt is still streaming as a
// Preparing card (ui-conversation.md sec. 6.2, DH-D-UTIL-12): its arguments are
// the fields the live tail's retained reader found complete so far, never a
// half value. It is the definition's transcript.NodeDef.Preparing.
func preparing(c live.Call, env ui.Req) (ui.SafeHTML, error) {
	return HTML(env, Facts{Call: c.ID, Name: c.Name, Args: c.Args, State: Preparing})
}

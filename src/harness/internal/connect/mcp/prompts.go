package mcp

import (
	"errors"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
)

// errListing marks a failed prompt listing, which keeps the commands a server
// has and is retried.
var errListing = errors.New("listing prompts")

// CommandName is the human command of a server's prompt template
// (DH-D-CONNECT-10): /mcp:<server>:<prompt>; it is fleet.CommandName.
func CommandName(server, prompt string) string { return fleet.CommandName(server, prompt) }

// command is p as the owner's command, built by the prompt bridge in
// fleet/prompts.go over the fleet's current session of server.
func (b *Bridge) command(server string, p conn.Prompt) (command.Command, error) {
	return fleet.PromptCommand(server, p, b.o.Fleet.Session)
}

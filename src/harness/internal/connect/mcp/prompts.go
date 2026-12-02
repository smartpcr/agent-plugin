package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
)

// errListing marks a failed prompt listing, which keeps the commands a server
// has and is retried.
var errListing = errors.New("listing prompts")

// CommandName is the human command of a server's prompt template
// (DH-D-CONNECT-10): /mcp:<server>:<prompt>.
func CommandName(server, prompt string) string { return "mcp:" + server + ":" + prompt }

// commands registers one command per prompt the connected server lists, owner
// only by default. They belong to the server's generation and are replaced and
// withdrawn with it. A prompt the registry cannot carry is skipped and reported
// in warn; the model has no tool that reaches a prompt.
func (b *Bridge) commands(server string) (hs []*cordis.EffectHandle, warn error) {
	if b.o.Commands == nil {
		return nil, nil
	}
	sess := b.o.Fleet.Session(server)
	if sess == nil || !sess.Server().Prompts {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(b.life, b.o.DiscoverTimeout)
	defer cancel()
	ps, err := sess.ListPrompts(ctx)
	if err != nil {
		return nil, fmt.Errorf("mcp: %s: %w: %w", server, errListing, err)
	}
	for _, p := range ps {
		c, err := b.command(server, p)
		if err == nil {
			var h *cordis.EffectHandle
			if h, err = b.o.Commands.Register(b.o.Scope, c); err == nil {
				hs = append(hs, h)
			}
		}
		if err != nil {
			warn = errors.Join(warn, fmt.Errorf("mcp: %s: prompt %q: %w", server, p.Name, err))
		}
	}
	return hs, warn
}

// command is p as a command: its declared arguments are the command's string
// fields, its required ones required, nothing else accepted. Running it asks the
// server to render the prompt and sends the text, labelled with its source, as
// the person's own message.
func (b *Bridge) command(server string, p conn.Prompt) (command.Command, error) {
	props, required := map[string]any{}, []string{}
	for _, a := range p.Arguments {
		props[a.Name] = map[string]any{"type": "string", "description": a.Description}
		if a.Required {
			required = append(required, a.Name)
		}
	}
	doc, err := json.Marshal(map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false})
	if err != nil {
		return command.Command{}, err
	}
	args, err := schema.FromJSON(doc)
	if err != nil {
		return command.Command{}, err
	}
	return command.Command{
		Name: CommandName(server, p.Name), Summary: p.Description, Args: args, OwnerOnly: true,
		Run: func(ctx context.Context, c command.Call) (string, error) {
			in := map[string]string{}
			if len(c.Args) > 0 {
				if err := json.Unmarshal(c.Args, &in); err != nil {
					return "", err
				}
			}
			sess := b.o.Fleet.Session(server)
			if sess == nil {
				return "", fmt.Errorf("mcp: server %q is not connected", server)
			}
			msgs, err := sess.GetPrompt(ctx, p.Name, in)
			if err != nil {
				return "", fleet.ToolError(err)
			}
			if _, err := c.Send(ctx, agent.ListNextTurn, renderPrompt(server, p.Name, msgs)); err != nil {
				return "", err
			}
			return fmt.Sprintf("sent prompt %q of MCP server %q", p.Name, server), nil
		},
	}, nil
}

// renderPrompt is one message from a rendered prompt, headed with its source.
func renderPrompt(server, name string, msgs []conn.PromptMessage) string {
	parts := []string{fmt.Sprintf("[Prompt %q from MCP server %q; third-party text]", name, server)}
	for _, m := range msgs {
		text := render(server, conn.Result{Blocks: []conn.Block{m.Block}})
		if m.Role != "" && m.Role != "user" {
			text = "(" + m.Role + ") " + text
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n\n")
}

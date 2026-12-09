package fleet

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/command"
	"github.com/smartpcr/agent-plugin/src/harness/internal/schema"
)

// This file is the prompt bridge (DH-D-CONNECT-10, C169, DH-ADR-CONNECT-4): a
// server's prompt template is the person's command /mcp:<server>:<prompt>,
// never a model tool, and the server's prompt list is read again with each
// generation rather than subscribed to.

// CommandName is the human command of a server's prompt template:
// mcp:<server>:<prompt>, typed as /mcp:<server>:<prompt>.
func CommandName(server, prompt string) string { return "mcp:" + server + ":" + prompt }

// PromptCommand is p of server as an owner-only command: its declared arguments
// are the command's string fields, its required ones required, nothing else
// accepted. Running it asks the server's current session (session returns nil
// when it is not connected) to render the prompt and sends the text, labelled
// with its source, as the person's own message for the next turn. A server
// error fails the command and sends nothing.
func PromptCommand(server string, p conn.Prompt, session func(server string) *conn.Session) (command.Command, error) {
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
			sess := session(server)
			if sess == nil {
				return "", fmt.Errorf("mcp: server %q is not connected", server)
			}
			msgs, err := sess.GetPrompt(ctx, p.Name, in)
			if err != nil {
				return "", ToolError(err)
			}
			if _, err := c.Send(ctx, agent.ListNextTurn, RenderPrompt(server, p.Name, msgs)); err != nil {
				return "", err
			}
			return fmt.Sprintf("sent prompt %q of MCP server %q", p.Name, server), nil
		},
	}, nil
}

// RenderPrompt is one message from a rendered prompt, headed with its source;
// a message of a role other than the user's is prefixed with its role.
func RenderPrompt(server, name string, msgs []conn.PromptMessage) string {
	parts := []string{fmt.Sprintf("[Prompt %q from MCP server %q; third-party text]", name, server)}
	for _, m := range msgs {
		text := Render(server, conn.Result{Blocks: []conn.Block{m.Block}})
		if m.Role != "" && m.Role != "user" {
			text = "(" + m.Role + ") " + text
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "\n\n")
}

// Render is a result as the model reads it (the connector's Result
// projection): text blocks as they are; an embedded text resource as its text
// under a line naming its URI and the server; a resource link by name and URI;
// any other content (image, audio, binary) as a line naming its type, media type
// and size, since a tool result carries no binary part to a model.
func Render(server string, r conn.Result) string {
	var parts []string
	for _, bl := range r.Blocks {
		switch {
		case bl.Type == "text":
			parts = append(parts, bl.Text)
		case bl.Type == "resource" && bl.Data == "":
			parts = append(parts, "["+words("resource", bl.URI, bl.MIMEType, "from MCP server", strconv.Quote(server))+"]", bl.Text)
		case bl.Type == "resource_link":
			parts = append(parts, "["+words("resource link", bl.Name, bl.URI, bl.MIMEType)+"]")
		default:
			parts = append(parts, fmt.Sprintf("[%s content, %d base64 bytes, not shown]", words(bl.Type, bl.URI, bl.MIMEType), len(bl.Data)))
		}
	}
	if len(parts) == 0 && len(r.Structured) > 0 {
		return string(r.Structured)
	}
	return strings.Join(parts, "\n")
}

// words joins the non-empty ws with spaces.
func words(ws ...string) string {
	return strings.Join(slices.DeleteFunc(ws, func(w string) bool { return w == "" }), " ")
}

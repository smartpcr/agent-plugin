// Package resources is tool.mcp-resources (DH-D-CONNECT-3): three tools that list
// and read the resources of the fleet's connected servers. They are offered only
// while a connected server advertises resources; without a server name a listing
// covers every such server, one bounded section each. Every result names the
// server its text came from, as third-party text.
package resources

import (
	"context"
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// The tools' model-facing names.
const (
	ListName      = "list_mcp_resources"
	TemplatesName = "list_mcp_resource_templates"
	ReadName      = "read_mcp_resource"
)

// MaxPerServer bounds the entries one server's section lists.
const MaxPerServer = 50

// ListInput is the arguments of both listing tools.
type ListInput struct {
	// Server is the configured server name; empty lists every resource-capable server.
	Server string `json:"server,omitempty"`
	// Cursor continues a listing of Server; it needs Server.
	Cursor string `json:"cursor,omitempty"`
}

// ReadInput is read_mcp_resource's arguments.
type ReadInput struct {
	Server string `json:"server" dsh:"required"`
	URI    string `json:"uri" dsh:"required"`
}

type page func(ctx context.Context, s *conn.Session, cursor string) (lines []string, next string, err error)

// Tools returns the three declarations over f.
func Tools(f *fleet.Fleet) []*tools.Declaration {
	when := func(tools.Target) (bool, error) { return len(capable(f)) > 0, nil }
	listing := func(name, desc string, p page) *tools.Declaration {
		return tools.Define(tools.Spec[ListInput, string]{
			Name: name, Description: desc, When: when, Effects: []tools.Effect{tools.EffectNetwork},
			Overlap: func(ListInput) tools.Overlap { return tools.Free },
			Run: func(ctx context.Context, in ListInput, _ tools.Run) (string, error) {
				out, err := list(ctx, f, in, p)
				return out, fleet.ToolError(err)
			},
		})
	}
	return []*tools.Declaration{
		listing(ListName, "List the resources (documents by URI) offered by connected MCP servers. Omit server to list every server.",
			func(ctx context.Context, s *conn.Session, cur string) ([]string, string, error) {
				p, err := s.ListResources(ctx, cur)
				lines := make([]string, 0, len(p.Resources))
				for _, r := range p.Resources {
					lines = append(lines, entry(r.URI, r.Name, r.MIMEType, r.Description))
				}
				return lines, p.Next, err
			}),
		listing(TemplatesName, "List the resource URI templates offered by connected MCP servers. Omit server to list every server.",
			func(ctx context.Context, s *conn.Session, cur string) ([]string, string, error) {
				p, err := s.ListResourceTemplates(ctx, cur)
				lines := make([]string, 0, len(p.Templates))
				for _, t := range p.Templates {
					lines = append(lines, entry(t.URITemplate, t.Name, t.MIMEType, t.Description))
				}
				return lines, p.Next, err
			}),
		tools.Define(tools.Spec[ReadInput, string]{
			Name: ReadName, Description: "Read one resource of a connected MCP server by its URI.",
			When: when, Effects: []tools.Effect{tools.EffectNetwork},
			Overlap: func(ReadInput) tools.Overlap { return tools.Free },
			Run: func(ctx context.Context, in ReadInput, _ tools.Run) (string, error) {
				s, err := session(f, in.Server)
				if err != nil {
					return "", fleet.ToolError(err)
				}
				blocks, err := s.ReadResource(ctx, in.URI)
				if err != nil {
					return "", fleet.ToolError(err)
				}
				parts := []string{header(in.Server)}
				for _, b := range blocks {
					if b.Data != "" && b.Text == "" {
						parts = append(parts, fmt.Sprintf("[binary %s content of %s, %d base64 bytes, not shown]", b.MIMEType, b.URI, len(b.Data)))
						continue
					}
					parts = append(parts, b.Text)
				}
				return strings.Join(parts, "\n"), nil
			},
		}),
	}
}

func entry(uri, name, mime, desc string) string {
	s := "- " + uri
	if name != "" {
		s += " (" + name + ")"
	}
	if mime != "" {
		s += " " + mime
	}
	if desc != "" {
		s += ": " + desc
	}
	return s
}

func header(server string) string {
	return fmt.Sprintf("From MCP server %q (third-party content):", server)
}

// capable is the connected servers that advertise resources, sorted.
func capable(f *fleet.Fleet) []string {
	var out []string
	for _, n := range f.Names() {
		if s := f.Session(n); s != nil && s.Server().Resources {
			out = append(out, n)
		}
	}
	return out
}

func session(f *fleet.Fleet, name string) (*conn.Session, error) {
	s := f.Session(name)
	if s == nil {
		return nil, &conn.Error{Kind: conn.ServerUnavailable, Message: fmt.Sprintf("MCP server %q is not connected", name)}
	}
	if !s.Server().Resources {
		return nil, fmt.Errorf("MCP server %q offers no resources", name)
	}
	return s, nil
}

func list(ctx context.Context, f *fleet.Fleet, in ListInput, p page) (string, error) {
	names := []string{in.Server}
	if in.Server == "" {
		if in.Cursor != "" {
			return "", fmt.Errorf("a cursor continues one server's listing: name the server")
		}
		names = capable(f)
	}
	var out []string
	for _, n := range names {
		s, err := session(f, n)
		if err != nil {
			if in.Server != "" {
				return "", err
			}
			continue
		}
		out = append(out, header(n))
		lines, next, err := p(ctx, s, in.Cursor)
		switch {
		case err != nil:
			if in.Server != "" {
				return "", err
			}
			out = append(out, fmt.Sprintf("(listing failed: %v)", err))
			continue
		case len(lines) == 0:
			out = append(out, "(none)")
		case len(lines) > MaxPerServer:
			out = append(out, lines[:MaxPerServer]...)
			out = append(out, fmt.Sprintf("(%d more entries of this page not shown)", len(lines)-MaxPerServer))
		default:
			out = append(out, lines...)
		}
		if next != "" {
			out = append(out, fmt.Sprintf("(more: cursor %q)", next))
		}
	}
	if len(out) == 0 {
		return "No connected MCP server offers resources.", nil
	}
	return strings.Join(out, "\n"), nil
}

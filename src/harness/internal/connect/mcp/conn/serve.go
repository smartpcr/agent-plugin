package conn

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// ToolHandler runs one served tool. A Result with IsError reaches the client as a
// tool error; a returned error reaches it as a JSON-RPC error.
type ToolHandler func(ctx context.Context, args json.RawMessage) (Result, error)

// PromptHandler expands one served prompt.
type PromptHandler func(ctx context.Context, args map[string]string) ([]PromptMessage, error)

// ResourceHandler reads one served resource.
type ResourceHandler func(ctx context.Context, uri string) ([]Block, error)

// Server is an MCP server built from harness types (the serving command of area
// A20 and the testkit's stub server). Tools may be added and removed while it
// serves; connected clients get a tool-list-changed notification.
type Server struct{ s *server.MCPServer }

// NewServer builds an empty server that declares tools, prompts and resources.
func NewServer(name, version, instructions string) *Server {
	opts := []server.ServerOption{
		server.WithToolCapabilities(true),
		server.WithPromptCapabilities(false),
		server.WithResourceCapabilities(false, false),
		server.WithRecovery(),
	}
	if instructions != "" {
		opts = append(opts, server.WithInstructions(instructions))
	}
	return &Server{s: server.NewMCPServer(name, version, opts...)}
}

// AddTool adds or replaces one tool. An empty InputSchema is an open object.
func (s *Server) AddTool(t Tool, h ToolHandler) {
	schema := t.InputSchema
	if len(schema) == 0 {
		schema = json.RawMessage(`{"type":"object"}`)
	}
	tool := mcp.NewToolWithRawSchema(t.Name, t.Description, schema)
	if t.TaskRequired {
		tool.Execution = &mcp.ToolExecution{TaskSupport: mcp.TaskSupportRequired}
	}
	s.s.AddTool(tool, func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var raw json.RawMessage
		switch a := req.GetRawArguments().(type) {
		case json.RawMessage:
			raw = a
		case nil:
		default:
			b, err := json.Marshal(a)
			if err != nil {
				return nil, err
			}
			raw = b
		}
		res, err := h(ctx, raw)
		if err != nil {
			return nil, err
		}
		out := &mcp.CallToolResult{IsError: res.IsError, Content: []mcp.Content{}}
		for _, b := range res.Blocks {
			out.Content = append(out.Content, content(b))
		}
		if len(res.Structured) > 0 {
			out.StructuredContent = res.Structured
		}
		return out, nil
	})
}

// RemoveTools removes tools by name.
func (s *Server) RemoveTools(names ...string) { s.s.DeleteTools(names...) }

// AddPrompt adds one prompt.
func (s *Server) AddPrompt(p Prompt, h PromptHandler) {
	pr := mcp.Prompt{Name: p.Name, Description: p.Description}
	for _, a := range p.Arguments {
		pr.Arguments = append(pr.Arguments, mcp.PromptArgument{Name: a.Name, Description: a.Description, Required: a.Required})
	}
	s.s.AddPrompt(pr, func(ctx context.Context, req mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
		msgs, err := h(ctx, req.Params.Arguments)
		if err != nil {
			return nil, err
		}
		out := &mcp.GetPromptResult{Description: p.Description}
		for _, m := range msgs {
			out.Messages = append(out.Messages, mcp.PromptMessage{Role: mcp.Role(m.Role), Content: content(m.Block)})
		}
		return out, nil
	})
}

// AddResource adds one resource.
func (s *Server) AddResource(r Resource, h ResourceHandler) {
	res := mcp.NewResource(r.URI, r.Name, mcp.WithResourceDescription(r.Description), mcp.WithMIMEType(r.MIMEType))
	s.s.AddResource(res, func(ctx context.Context, req mcp.ReadResourceRequest) ([]mcp.ResourceContents, error) {
		blocks, err := h(ctx, req.Params.URI)
		if err != nil {
			return nil, err
		}
		out := make([]mcp.ResourceContents, 0, len(blocks))
		for _, b := range blocks {
			out = append(out, resourceContents(b))
		}
		return out, nil
	})
}

// Serve runs the server on byte streams (the stdio of a program that started dsh
// to serve MCP, or a test pipe) until in ends or ctx is cancelled.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	st := server.NewStdioServer(s.s)
	st.SetErrorLogger(log.New(io.Discard, "", 0))
	return st.Listen(ctx, in, out)
}

// HTTPHandler exposes the server as a streamable-HTTP endpoint.
func (s *Server) HTTPHandler() http.Handler { return server.NewStreamableHTTPServer(s.s) }

func content(b Block) mcp.Content {
	switch b.Type {
	case "image":
		return mcp.NewImageContent(b.Data, b.MIMEType)
	case "audio":
		return mcp.NewAudioContent(b.Data, b.MIMEType)
	case "resource_link":
		return mcp.NewResourceLink(b.URI, b.Name, "", b.MIMEType)
	case "resource":
		return mcp.NewEmbeddedResource(resourceContents(b))
	default:
		return mcp.NewTextContent(b.Text)
	}
}

func resourceContents(b Block) mcp.ResourceContents {
	if b.Type == "blob" || (b.Data != "" && b.Text == "") {
		return mcp.BlobResourceContents{URI: b.URI, MIMEType: b.MIMEType, Blob: b.Data}
	}
	return mcp.TextResourceContents{URI: b.URI, MIMEType: b.MIMEType, Text: b.Text}
}

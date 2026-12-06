package conn

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
)

// DefaultMaxPages caps every cursor loop when Spec.MaxPages is zero.
const DefaultMaxPages = 64

// ClientName is the implementation name the harness announces to servers.
const ClientName = "dsh"

// Spec says how to reach one server. Exactly one of Stdio and HTTP is set.
type Spec struct {
	Stdio    *Stdio
	HTTP     *HTTP
	Revision string // empty: the newest revision both sides support; set: pinned, starts with initialize
	MaxPages int    // cursor loop cap; zero is DefaultMaxPages
	Version  string // the harness version announced in clientInfo
}

// Stdio carries the pipes of a child the process service already started
// (DH-ADR-MCP-3): In is the child's stdout, Out its stdin. Dial spawns nothing.
type Stdio struct {
	In  io.Reader
	Out io.WriteCloser
}

// HTTP is a streamable-HTTP endpoint reached with a supplied client.
type HTTP struct {
	URL     string
	Headers map[string]string
	Client  *http.Client // required; Dial refuses nil
}

// ServerInfo is what the handshake told about the server.
type ServerInfo struct {
	Name, Version, Revision, Instructions string
	Tools, Resources, Prompts             bool // the capabilities the server declared
}

// Tool is one tool a server lists, in harness terms.
type Tool struct {
	Name, Description string
	InputSchema       json.RawMessage
	TaskRequired      bool // the tool can only run as a task; the harness cannot call it
}

// Block is one content block of a result, a prompt message or a resource read.
type Block struct {
	Type     string // text, image, audio, resource_link, resource
	Text     string
	Data     string // base64, for image, audio and blob resources
	MIMEType string
	URI      string
	Name     string
}

// Result is the answer to a tool call. IsError means the tool ran and failed;
// CallTool then also returns an *Error of Kind ToolError carrying this result.
type Result struct {
	Blocks     []Block
	Structured json.RawMessage
	IsError    bool
}

// Resource and Template are listing entries; Page cursors are opaque.
type Resource struct{ URI, Name, Description, MIMEType string }
type Template struct{ URITemplate, Name, Description, MIMEType string }
type ResourcePage struct {
	Resources []Resource
	Next      string
}
type TemplatePage struct {
	Templates []Template
	Next      string
}

// Prompt is a server prompt; the bridge offers it as a command.
type Prompt struct {
	Name, Description string
	Arguments         []PromptArgument
}
type PromptArgument struct {
	Name, Description string
	Required          bool
}

// PromptMessage is one message of an expanded prompt.
type PromptMessage struct {
	Role  string
	Block Block
}

// CloseResult says whether the transport was shown to have ended in time.
type CloseResult struct {
	Confirmed  bool
	CleanupErr error
}

// Session is one live connection. It is safe for concurrent use.
type Session struct {
	c        *client.Client
	stdout   *doneReader // the child's stdout; nil over HTTP
	info     ServerInfo
	maxPages int
	done     chan struct{}
	doneOnce sync.Once
	mu       sync.Mutex
	changed  []func()
}

// Dial connects once and completes the handshake. On failure it closes whatever
// it opened; for stdio the child stays with the process service that started it.
func Dial(ctx context.Context, spec Spec) (*Session, error) {
	s := &Session{done: make(chan struct{}), maxPages: spec.MaxPages}
	if s.maxPages <= 0 {
		s.maxPages = DefaultMaxPages
	}
	var tr transport.Interface
	switch {
	case spec.Stdio != nil && spec.HTTP == nil:
		s.stdout = &doneReader{r: spec.Stdio.In, end: s.markDone}
		tr = &trackedStdio{Stdio: transport.NewIO(s.stdout, spec.Stdio.Out, nil), done: s.done}
	case spec.HTTP != nil && spec.Stdio == nil:
		// The harness supplies every transport policy (egress, redirects, proxy):
		// the library's default client is never used (DH-LIB-MCP-R2).
		if spec.HTTP.Client == nil {
			return nil, errors.New("conn: Spec.HTTP.Client is required")
		}
		opts := []transport.StreamableHTTPCOption{
			transport.WithHTTPHeaders(spec.HTTP.Headers),
			transport.WithHTTPBasicClient(spec.HTTP.Client),
		}
		h, err := transport.NewStreamableHTTP(spec.HTTP.URL, opts...)
		if err != nil {
			return nil, &Error{Kind: ServerUnavailable, Message: err.Error(), Err: err}
		}
		tr = &trackedHTTP{StreamableHTTP: h, done: s.done}
	default:
		return nil, errors.New("conn: Spec needs exactly one of Stdio and HTTP")
	}

	// An explicit empty capability set: the library's default advertises roots.
	opts := []client.ClientOption{client.WithClientCapabilities(mcp.ClientCapabilities{})}
	if spec.Revision != "" {
		opts = append(opts, client.WithProtocolVersion(spec.Revision))
		if !mcp.IsModernProtocol(spec.Revision) {
			//lint:ignore SA1019 a server pinned to a revision before 2026-07-28 still needs the initialize handshake, the case the option is kept for
			opts = append(opts, client.WithLegacyProtocolOnly())
		}
	}
	s.c = client.NewClient(tr, opts...)
	s.c.OnConnectionLost(func(error) { s.markDone() })
	s.c.OnNotification(func(n mcp.JSONRPCNotification) {
		if n.Method == string(mcp.MethodNotificationToolsListChanged) {
			s.mu.Lock()
			fns := append([]func(){}, s.changed...)
			s.mu.Unlock()
			for _, fn := range fns {
				fn()
			}
		}
	})

	tctx, t := withTrace(ctx)
	if err := s.c.Start(tctx); err != nil {
		_ = s.c.Close()
		return nil, classify(ctx, t, err)
	}
	req := mcp.InitializeRequest{}
	req.Params.ClientInfo = mcp.Implementation{Name: ClientName, Version: spec.Version}
	req.Params.ProtocolVersion = spec.Revision
	res, err := s.c.Initialize(tctx, req)
	if err != nil {
		_ = s.c.Close()
		s.markDone()
		return nil, classify(ctx, t, err)
	}
	caps := res.Capabilities
	s.info = ServerInfo{
		Name: res.ServerInfo.Name, Version: res.ServerInfo.Version,
		Revision: res.ProtocolVersion, Instructions: res.Instructions,
		Tools: caps.Tools != nil, Resources: caps.Resources != nil, Prompts: caps.Prompts != nil,
	}
	return s, nil
}

func (s *Session) markDone() { s.doneOnce.Do(func() { close(s.done) }) }

// Server reports the handshake's result.
func (s *Session) Server() ServerInfo { return s.info }

// Done is closed when the transport ends for any reason.
func (s *Session) Done() <-chan struct{} { return s.done }

// OnToolsChanged registers fn for the server's tool-list-changed notification.
// fn only signals; the caller serializes re-syncs.
func (s *Session) OnToolsChanged(fn func()) {
	s.mu.Lock()
	s.changed = append(s.changed, fn)
	s.mu.Unlock()
}

// ListTools reads every page of the server's tools; more than MaxPages pages is
// an InvalidResult, so a failed listing never yields a partial set.
func (s *Session) ListTools(ctx context.Context) ([]Tool, error) {
	var out []Tool
	cursor := mcp.Cursor("")
	for page := 0; page < s.maxPages; page++ {
		tctx, t := withTrace(ctx)
		req := mcp.ListToolsRequest{}
		req.Params.Cursor = cursor
		res, err := s.c.ListToolsByPage(tctx, req)
		if err != nil {
			return nil, classify(ctx, t, err)
		}
		for _, tool := range res.Tools {
			schema, err := toolSchema(tool)
			if err != nil {
				return nil, invalid("tool %q: input schema: %v", tool.Name, err)
			}
			out = append(out, Tool{
				Name: tool.Name, Description: tool.Description, InputSchema: schema,
				TaskRequired: tool.Execution != nil && tool.Execution.TaskSupport == mcp.TaskSupportRequired,
			})
		}
		if res.NextCursor == "" {
			return out, nil
		}
		cursor = res.NextCursor
	}
	return nil, invalid("tool list exceeds %d pages", s.maxPages)
}

func toolSchema(t mcp.Tool) (json.RawMessage, error) {
	if len(t.RawInputSchema) > 0 {
		return t.RawInputSchema, nil
	}
	return json.Marshal(t.InputSchema)
}

// CallTool calls one tool. args nil sends an empty object.
func (s *Session) CallTool(ctx context.Context, name string, args json.RawMessage) (Result, error) {
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	tctx, t := withTrace(ctx)
	req := mcp.CallToolRequest{}
	req.Params.Name = name
	req.Params.Arguments = args
	res, err := s.c.CallTool(tctx, req)
	if err != nil {
		return Result{}, classify(ctx, t, err)
	}
	out := Result{IsError: res.IsError}
	for _, c := range res.Content {
		out.Blocks = append(out.Blocks, block(c))
	}
	if len(res.RawStructuredContent) > 0 {
		out.Structured = res.RawStructuredContent
	} else if res.StructuredContent != nil {
		out.Structured, _ = json.Marshal(res.StructuredContent)
	}
	if out.IsError {
		return out, &Error{Kind: ToolError, Message: firstText(out.Blocks)}
	}
	return out, nil
}

func firstText(bs []Block) string {
	for _, b := range bs {
		if b.Type == "text" {
			return b.Text
		}
	}
	return ""
}

func block(c mcp.Content) Block {
	if v, ok := mcp.AsTextContent(c); ok {
		return Block{Type: "text", Text: v.Text}
	}
	if v, ok := mcp.AsImageContent(c); ok {
		return Block{Type: "image", Data: v.Data, MIMEType: v.MIMEType}
	}
	if v, ok := mcp.AsAudioContent(c); ok {
		return Block{Type: "audio", Data: v.Data, MIMEType: v.MIMEType}
	}
	switch v := c.(type) {
	case mcp.ResourceLink:
		return Block{Type: "resource_link", URI: v.URI, Name: v.Name, MIMEType: v.MIMEType}
	case *mcp.ResourceLink:
		return Block{Type: "resource_link", URI: v.URI, Name: v.Name, MIMEType: v.MIMEType}
	}
	if v, ok := mcp.AsEmbeddedResource(c); ok {
		b := resourceBlock(v.Resource)
		b.Type = "resource"
		return b
	}
	return Block{Type: "unknown"}
}

func resourceBlock(rc mcp.ResourceContents) Block {
	if v, ok := mcp.AsTextResourceContents(rc); ok {
		return Block{Type: "text", Text: v.Text, URI: v.URI, MIMEType: v.MIMEType}
	}
	if v, ok := mcp.AsBlobResourceContents(rc); ok {
		return Block{Type: "blob", Data: v.Blob, URI: v.URI, MIMEType: v.MIMEType}
	}
	return Block{Type: "unknown"}
}

// ListResources reads one page of resources. A server that did not declare
// resources gets no request and yields an empty page (DH-LIB-MCP-R7).
func (s *Session) ListResources(ctx context.Context, cursor string) (ResourcePage, error) {
	if !s.info.Resources {
		return ResourcePage{}, nil
	}
	tctx, t := withTrace(ctx)
	req := mcp.ListResourcesRequest{}
	req.Params.Cursor = mcp.Cursor(cursor)
	res, err := s.c.ListResourcesByPage(tctx, req)
	if err != nil {
		return ResourcePage{}, classify(ctx, t, err)
	}
	page := ResourcePage{Next: string(res.NextCursor)}
	for _, r := range res.Resources {
		page.Resources = append(page.Resources, Resource{URI: r.URI, Name: r.Name, Description: r.Description, MIMEType: r.MIMEType})
	}
	return page, nil
}

// ListResourceTemplates reads one page of resource templates; like
// ListResources it sends nothing to a server without resources.
func (s *Session) ListResourceTemplates(ctx context.Context, cursor string) (TemplatePage, error) {
	if !s.info.Resources {
		return TemplatePage{}, nil
	}
	tctx, t := withTrace(ctx)
	req := mcp.ListResourceTemplatesRequest{}
	req.Params.Cursor = mcp.Cursor(cursor)
	res, err := s.c.ListResourceTemplatesByPage(tctx, req)
	if err != nil {
		return TemplatePage{}, classify(ctx, t, err)
	}
	page := TemplatePage{Next: string(res.NextCursor)}
	for _, r := range res.ResourceTemplates {
		tpl := ""
		if r.URITemplate != nil {
			tpl = r.URITemplate.Raw()
		}
		page.Templates = append(page.Templates, Template{URITemplate: tpl, Name: r.Name, Description: r.Description, MIMEType: r.MIMEType})
	}
	return page, nil
}

// ReadResource reads one resource; each content is a text or blob Block.
func (s *Session) ReadResource(ctx context.Context, uri string) ([]Block, error) {
	tctx, t := withTrace(ctx)
	req := mcp.ReadResourceRequest{}
	req.Params.URI = uri
	res, err := s.c.ReadResource(tctx, req)
	if err != nil {
		return nil, classify(ctx, t, err)
	}
	out := make([]Block, 0, len(res.Contents))
	for _, c := range res.Contents {
		out = append(out, resourceBlock(c))
	}
	return out, nil
}

// ListPrompts reads every page of the server's prompts, capped like ListTools.
func (s *Session) ListPrompts(ctx context.Context) ([]Prompt, error) {
	var out []Prompt
	cursor := mcp.Cursor("")
	for page := 0; page < s.maxPages; page++ {
		tctx, t := withTrace(ctx)
		req := mcp.ListPromptsRequest{}
		req.Params.Cursor = cursor
		res, err := s.c.ListPromptsByPage(tctx, req)
		if err != nil {
			return nil, classify(ctx, t, err)
		}
		for _, p := range res.Prompts {
			pr := Prompt{Name: p.Name, Description: p.Description}
			for _, a := range p.Arguments {
				pr.Arguments = append(pr.Arguments, PromptArgument{Name: a.Name, Description: a.Description, Required: a.Required})
			}
			out = append(out, pr)
		}
		if res.NextCursor == "" {
			return out, nil
		}
		cursor = res.NextCursor
	}
	return nil, invalid("prompt list exceeds %d pages", s.maxPages)
}

// GetPrompt expands one prompt with its arguments.
func (s *Session) GetPrompt(ctx context.Context, name string, args map[string]string) ([]PromptMessage, error) {
	tctx, t := withTrace(ctx)
	req := mcp.GetPromptRequest{}
	req.Params.Name = name
	req.Params.Arguments = args
	res, err := s.c.GetPrompt(tctx, req)
	if err != nil {
		return nil, classify(ctx, t, err)
	}
	out := make([]PromptMessage, 0, len(res.Messages))
	for _, m := range res.Messages {
		out = append(out, PromptMessage{Role: string(m.Role), Block: block(m.Content)})
	}
	return out, nil
}

// Close ends the session: in-flight calls fail, the library session closes, and
// for stdio the child's stdin is closed. Confirmed is true when the transport was
// seen to end before ctx ended: for stdio, the child's stdout reached its end.
// Library cleanup that blocks (a stdin writer whose Close stalls, an HTTP session
// delete) is left running and never outlasts ctx here; so is the read of a stdout
// that does not end. Stopping a stdio child is the process service's job.
func (s *Session) Close(ctx context.Context) CloseResult {
	closed := make(chan error, 1)
	go func() {
		err := s.c.Close()
		if _, ok := s.c.GetTransport().(*trackedHTTP); ok {
			s.markDone()
		}
		if s.stdout != nil {
			// The library's reader checks for Close only between lines and then stops
			// without reading on, so a Close that lands between two lines would leave
			// the child's stdout unread and its end unseen. Read it to the end here.
			select {
			case <-s.done:
			default:
				go s.stdout.drain()
			}
		}
		closed <- err
	}()
	var err error
	select {
	case err = <-closed:
	case <-ctx.Done():
		return CloseResult{Confirmed: false, CleanupErr: ctx.Err()}
	}
	select {
	case <-s.done:
		return CloseResult{Confirmed: true, CleanupErr: err}
	case <-ctx.Done():
		return CloseResult{Confirmed: false, CleanupErr: errors.Join(err, ctx.Err())}
	}
}

// doneReader closes the session's done channel when the child's stdout ends.
// Reads are serialized: the library's reader and Close's drain may overlap.
type doneReader struct {
	mu  sync.Mutex
	r   io.Reader
	end func()
}

func (d *doneReader) Read(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n, err := d.r.Read(p)
	if err != nil {
		d.end()
	}
	return n, err
}

// drain discards what the child still writes after Close, until its stdout ends;
// the session is closed, so no caller waits for any of it.
func (d *doneReader) drain() { _, _ = io.Copy(io.Discard, d) }

// trackedStdio and trackedHTTP embed the library transport, so every optional
// interface it implements stays visible to the client, and record per request
// whether it went out and whether an answer came back (see classify).
type trackedStdio struct {
	*transport.Stdio
	done <-chan struct{}
}

func (t *trackedStdio) SendRequest(ctx context.Context, r transport.JSONRPCRequest) (*transport.JSONRPCResponse, error) {
	return track(ctx, t.done, r, t.Stdio.SendRequest)
}

type trackedHTTP struct {
	*transport.StreamableHTTP
	done <-chan struct{}
}

func (t *trackedHTTP) SendRequest(ctx context.Context, r transport.JSONRPCRequest) (*transport.JSONRPCResponse, error) {
	return track(ctx, t.done, r, t.StreamableHTTP.SendRequest)
}

func track(ctx context.Context, done <-chan struct{}, r transport.JSONRPCRequest,
	send func(context.Context, transport.JSONRPCRequest) (*transport.JSONRPCResponse, error),
) (*transport.JSONRPCResponse, error) {
	t := traceOf(ctx)
	select {
	case <-done:
		if t != nil {
			t.notSent = true
		}
		return nil, transport.ErrTransportClosed
	default:
	}
	resp, err := send(ctx, r)
	if t != nil && resp != nil {
		t.answered = true
		t.rpcErr = resp.Error
	}
	return resp, err
}

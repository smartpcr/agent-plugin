package acpwire

import (
	"context"
	"fmt"
	"io"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

// Initialized is what an agent answered to initialize.
type Initialized struct {
	ProtocolVersion int
	Name, Version   string
	// LoadSession, Close, List, Resume and Status are the session capabilities
	// the agent advertised.
	LoadSession, Close, List, Resume, Status bool
	// Label is the agent launch's admission label (StatusMeta), "" for none.
	Label string
}

// Client is the client side of one ACP connection: dsh driving an ACP agent, or
// a test driving dsh. OnUpdate, when set, sees each session/update the agent
// streams before the prompt's response, in dsh's Update; an update of a kind
// Update does not carry fails the notification instead of being dropped.
type Client struct {
	conn *acp.ClientSideConnection
}

// Dial opens the client side over r (the agent's output) and w (its input).
func Dial(r io.Reader, w io.Writer, onUpdate func(session string, u Update)) *Client {
	return &Client{conn: acp.NewClientSideConnection(&client{onUpdate: onUpdate}, w, r)}
}

// Done closes when the agent disconnects.
func (c *Client) Done() <-chan struct{} { return c.conn.Done() }

// Initialize negotiates ProtocolVersion.
func (c *Client) Initialize(ctx context.Context) (Initialized, error) {
	r, err := c.conn.Initialize(ctx, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber})
	if err != nil {
		return Initialized{}, err
	}
	caps := r.AgentCapabilities.SessionCapabilities
	out := Initialized{
		ProtocolVersion: int(r.ProtocolVersion),
		LoadSession:     r.AgentCapabilities.LoadSession,
		Close:           caps.Close != nil, List: caps.List != nil, Resume: caps.Resume != nil, Status: caps.Status != nil,
		Label: metaString(r.Meta, StatusMeta),
	}
	if r.AgentInfo != nil {
		out.Name, out.Version = r.AgentInfo.Name, r.AgentInfo.Version
	}
	return out, nil
}

// NewSession opens a session in cwd with no MCP servers.
func (c *Client) NewSession(ctx context.Context, cwd string) (string, error) {
	return c.NewSessionWith(ctx, cwd, nil)
}

// NewSessionWith opens a session in cwd with the stdio MCP servers servers.
func (c *Client) NewSessionWith(ctx context.Context, cwd string, servers []MCPServer) (string, error) {
	list := make([]acp.McpServer, 0, len(servers))
	for _, s := range servers {
		env := make([]acp.EnvVariable, 0, len(s.Env))
		for _, kv := range s.Env {
			k, v, _ := strings.Cut(kv, "=")
			env = append(env, acp.EnvVariable{Name: k, Value: v})
		}
		list = append(list, acp.McpServer{Stdio: &acp.McpServerStdio{Name: s.Name, Command: s.Command, Args: append([]string{}, s.Args...), Env: env}})
	}
	r, err := c.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: list})
	return string(r.SessionId), err
}

// LoadSession asks for session/load, which dsh does not offer.
func (c *Client) LoadSession(ctx context.Context, id, cwd string) error {
	_, err := c.conn.LoadSession(ctx, acp.LoadSessionRequest{SessionId: acp.SessionId(id), Cwd: cwd, McpServers: []acp.McpServer{}})
	return err
}

// Prompt sends text to session id and returns the turn's stop reason.
func (c *Client) Prompt(ctx context.Context, id, text string) (StopReason, error) {
	r, err := c.conn.Prompt(ctx, acp.PromptRequest{SessionId: acp.SessionId(id), Prompt: []acp.ContentBlock{acp.TextBlock(text)}})
	return StopReason(r.StopReason), err
}

// Cancel sends session/cancel for id.
func (c *Client) Cancel(ctx context.Context, id string) error {
	return c.conn.Cancel(ctx, acp.CancelNotification{SessionId: acp.SessionId(id)})
}

// CloseSession sends session/close for id.
func (c *Client) CloseSession(ctx context.Context, id string) error {
	_, err := c.conn.CloseSession(ctx, acp.CloseSessionRequest{SessionId: acp.SessionId(id)})
	return err
}

// ListSessions sends session/list, following nextCursor until the last page, so
// every listed session is returned. A server that repeats a cursor is an error,
// not an endless loop.
func (c *Client) ListSessions(ctx context.Context, cwd string) ([]Session, error) {
	req := acp.ListSessionsRequest{}
	if cwd != "" {
		req.Cwd = &cwd
	}
	var out []Session
	seen := map[string]bool{}
	for {
		r, err := c.conn.ListSessions(ctx, req)
		if err != nil {
			return out, err
		}
		for _, s := range r.Sessions {
			x := Session{ID: string(s.SessionId), Cwd: s.Cwd}
			if s.Title != nil {
				x.Title = *s.Title
			}
			out = append(out, x)
		}
		if r.NextCursor == nil || *r.NextCursor == "" {
			return out, nil
		}
		if seen[*r.NextCursor] {
			return out, fmt.Errorf("acpwire: session/list repeated cursor %q", *r.NextCursor)
		}
		seen[*r.NextCursor] = true
		req.Cursor = r.NextCursor
	}
}

// SessionStatus sends session/status for id.
func (c *Client) SessionStatus(ctx context.Context, id string) (SessionStatus, error) {
	r, err := c.conn.UnstableSessionStatus(ctx, acp.UnstableSessionStatusRequest{SessionId: acp.SessionId(id)})
	return SessionStatus{Open: r.Status == acp.UnstableSessionStatusOpen, Label: metaString(r.Meta, StatusMeta)}, err
}

// client answers the agent's requests: it streams session/update to onUpdate
// and offers no file system, terminal, permission or elicitation service.
type client struct {
	onUpdate func(session string, u Update)
}

var _ acp.Client = (*client)(nil)

func (c *client) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	if c.onUpdate == nil {
		return nil
	}
	u, err := fromUpdate(n.Update)
	if err != nil {
		return err
	}
	c.onUpdate(string(n.SessionId), u)
	return nil
}

// fromUpdate is the inverse of toUpdate.
func fromUpdate(up acp.SessionUpdate) (Update, error) {
	switch {
	case up.AgentMessageChunk != nil && up.AgentMessageChunk.Content.Text != nil:
		return Update{Kind: UpdateText, Text: up.AgentMessageChunk.Content.Text.Text}, nil
	case up.AgentThoughtChunk != nil && up.AgentThoughtChunk.Content.Text != nil:
		return Update{Kind: UpdateThought, Text: up.AgentThoughtChunk.Content.Text.Text}, nil
	case up.ToolCall != nil:
		u := Update{Kind: UpdateToolCall, ToolCallID: string(up.ToolCall.ToolCallId), ToolName: up.ToolCall.Title, Text: string(up.ToolCall.RawInput)}
		if up.ToolCall.Name != nil {
			u.ToolName = *up.ToolCall.Name
		}
		return u, nil
	case up.ToolCallUpdate != nil:
		u := Update{Kind: UpdateToolResult, ToolCallID: string(up.ToolCallUpdate.ToolCallId)}
		if st, ok := up.ToolCallUpdate.Status.Value(); ok {
			u.Failed = st == acp.ToolCallStatusFailed
		}
		content, _ := up.ToolCallUpdate.Content.Value()
		for _, tc := range content {
			if tc.Content != nil && tc.Content.Content.Text != nil {
				u.Text += tc.Content.Content.Text.Text
			}
		}
		return u, nil
	case up.UsageUpdate != nil:
		return Update{Kind: UpdateUsage, Used: up.UsageUpdate.Used, Size: up.UsageUpdate.Size}, nil
	}
	return Update{}, acp.NewInvalidParams(map[string]string{"update": "a kind acpwire does not carry"})
}

func (c *client) RequestPermission(context.Context, acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound("session/request_permission")
}

func (c *client) CompleteElicitation(context.Context, acp.CompleteElicitationNotification) error {
	return nil
}

func (c *client) CreateElicitation(context.Context, acp.CreateElicitationRequest) (acp.CreateElicitationResponse, error) {
	return acp.CreateElicitationResponse{}, acp.NewMethodNotFound("elicitation/create")
}

func (c *client) ReadTextFile(context.Context, acp.ReadTextFileRequest) (acp.ReadTextFileResponse, error) {
	return acp.ReadTextFileResponse{}, acp.NewMethodNotFound("fs/read_text_file")
}

func (c *client) WriteTextFile(context.Context, acp.WriteTextFileRequest) (acp.WriteTextFileResponse, error) {
	return acp.WriteTextFileResponse{}, acp.NewMethodNotFound("fs/write_text_file")
}

func (c *client) CreateTerminal(context.Context, acp.CreateTerminalRequest) (acp.CreateTerminalResponse, error) {
	return acp.CreateTerminalResponse{}, acp.NewMethodNotFound("terminal/create")
}

func (c *client) KillTerminal(context.Context, acp.KillTerminalRequest) (acp.KillTerminalResponse, error) {
	return acp.KillTerminalResponse{}, acp.NewMethodNotFound("terminal/kill")
}

func (c *client) TerminalOutput(context.Context, acp.TerminalOutputRequest) (acp.TerminalOutputResponse, error) {
	return acp.TerminalOutputResponse{}, acp.NewMethodNotFound("terminal/output")
}

func (c *client) ReleaseTerminal(context.Context, acp.ReleaseTerminalRequest) (acp.ReleaseTerminalResponse, error) {
	return acp.ReleaseTerminalResponse{}, acp.NewMethodNotFound("terminal/release")
}

func (c *client) WaitForTerminalExit(context.Context, acp.WaitForTerminalExitRequest) (acp.WaitForTerminalExitResponse, error) {
	return acp.WaitForTerminalExitResponse{}, acp.NewMethodNotFound("terminal/wait_for_exit")
}

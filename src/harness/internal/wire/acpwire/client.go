package acpwire

import (
	"context"
	"io"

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
// a test driving dsh. OnUpdate, when set, sees each agent text chunk the agent
// streams with session/update before the prompt's response.
type Client struct {
	conn *acp.ClientSideConnection
}

// Dial opens the client side over r (the agent's output) and w (its input).
func Dial(r io.Reader, w io.Writer, onUpdate func(session, text string)) *Client {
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
	r, err := c.conn.NewSession(ctx, acp.NewSessionRequest{Cwd: cwd, McpServers: []acp.McpServer{}})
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

// ListSessions sends session/list.
func (c *Client) ListSessions(ctx context.Context) ([]Session, error) {
	r, err := c.conn.ListSessions(ctx, acp.ListSessionsRequest{})
	out := make([]Session, 0, len(r.Sessions))
	for _, s := range r.Sessions {
		x := Session{ID: string(s.SessionId), Cwd: s.Cwd}
		if s.Title != nil {
			x.Title = *s.Title
		}
		out = append(out, x)
	}
	return out, err
}

// SessionStatus sends session/status for id.
func (c *Client) SessionStatus(ctx context.Context, id string) (SessionStatus, error) {
	r, err := c.conn.UnstableSessionStatus(ctx, acp.UnstableSessionStatusRequest{SessionId: acp.SessionId(id)})
	return SessionStatus{Open: r.Status == acp.UnstableSessionStatusOpen, Label: metaString(r.Meta, StatusMeta)}, err
}

// client answers the agent's requests: it streams session/update to onUpdate
// and offers no file system, terminal, permission or elicitation service.
type client struct {
	onUpdate func(session, text string)
}

var _ acp.Client = (*client)(nil)

func (c *client) SessionUpdate(_ context.Context, n acp.SessionNotification) error {
	if ch := n.Update.AgentMessageChunk; ch != nil && ch.Content.Text != nil && c.onUpdate != nil {
		c.onUpdate(string(n.SessionId), ch.Content.Text.Text)
	}
	return nil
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

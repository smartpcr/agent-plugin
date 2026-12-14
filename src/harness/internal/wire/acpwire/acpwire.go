// Package acpwire is the Agent Client Protocol over a byte stream (DH-D-SDK-9,
// C143): the one importer of github.com/coder/acp-go-sdk (archtest M4 rule 1). It
// carries ACP in both directions in dsh's own types: Serve answers a client as
// the agent side, Dial drives an agent as the client side. Nothing of the SDK
// crosses its API, so the SDK can move without touching wire/acpserver.
package acpwire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	acp "github.com/coder/acp-go-sdk"
)

// ProtocolVersion is the ACP version both sides speak.
const ProtocolVersion = acp.ProtocolVersionNumber

// StopReason is why a prompt turn ended, in ACP's vocabulary.
type StopReason string

// The ACP stop reasons.
const (
	EndTurn         StopReason = StopReason(acp.StopReasonEndTurn)
	MaxTokens       StopReason = StopReason(acp.StopReasonMaxTokens)
	MaxTurnRequests StopReason = StopReason(acp.StopReasonMaxTurnRequests)
	Refusal         StopReason = StopReason(acp.StopReasonRefusal)
	Cancelled       StopReason = StopReason(acp.StopReasonCancelled)
)

// StatusMeta is the _meta key under which initialize and session/status carry
// the launch's admission ("enabled" or "acceptance-candidate").
const StatusMeta = "dsh/status"

// CodeMethodNotFound is JSON-RPC's method-not-found code.
const CodeMethodNotFound = -32601

// CodeResourceNotFound is ACP's code for an unknown session.
const CodeResourceNotFound = -32002

// reasoned is an error naming its owner's "<domain>/<reason>" (herr.Error).
type reasoned interface {
	error
	Reason() string
}

// CodeApplication is the code of every application failure; data.code names it.
const CodeApplication = -32000

// Session is one entry of session/list.
type Session struct {
	ID, Cwd, Title string
}

// SessionStatus is session/status: whether the session is open on this
// connection or only saved, and the launch's admission label.
type SessionStatus struct {
	Open  bool
	Label string
}

// Errors an Agent returns that map onto ACP error codes. Any other error is an
// internal error.
var (
	// ErrUnknownSession is a session id the agent does not know (-32002).
	ErrUnknownSession = errors.New("acpwire: unknown session")
	// ErrInvalidParams is a request the agent refuses as malformed (-32602).
	ErrInvalidParams = errors.New("acpwire: invalid params")
)

// UpdateKind is the kind of one session/update.
type UpdateKind string

// The session/update kinds an Agent emits (sdk-acp-typert.md §6.2).
const (
	// UpdateText is a committed block of assistant text (agent_message_chunk).
	UpdateText UpdateKind = "agent_message_chunk"
	// UpdateThought is a committed reasoning block (agent_thought_chunk).
	UpdateThought UpdateKind = "agent_thought_chunk"
	// UpdateToolCall is a tool call the model asked for (tool_call, pending).
	UpdateToolCall UpdateKind = "tool_call"
	// UpdateToolResult is a tool call's result (tool_call_update, completed
	// or failed).
	UpdateToolResult UpdateKind = "tool_call_update"
	// UpdateUsage is the context use after a model reply (usage_update).
	UpdateUsage UpdateKind = "usage_update"
)

// Update is one session/update, in dsh's types. Text is the block's text, a
// tool's arguments (UpdateToolCall) or its output (UpdateToolResult).
type Update struct {
	Kind UpdateKind
	Text string
	// ToolCallID and ToolName name the tool call of a tool update; Failed marks
	// a result that is an error.
	ToolCallID, ToolName string
	Failed               bool
	// Used and Size are a usage update's tokens in context and the context
	// window, Size 0 when the model's window is unknown.
	Used, Size int64
}

// Agent is what Serve answers with. Prompt calls emit for each session/update
// it streams, in order, before returning the stop reason; Cancel ends the
// session's prompt in flight with Cancelled.
type Agent interface {
	// NewSession opens a session in cwd whose agent has the client's MCP servers
	// mounted, all connected before the session is published, or none.
	NewSession(ctx context.Context, cwd string, mcp []MCPServer) (string, error)
	// ListSessions is one page of sessions, those in cwd when cwd is not "", from
	// cursor ("" for the first); next is "" on the last page.
	ListSessions(ctx context.Context, cwd, cursor string) (list []Session, next string, err error)
	ResumeSession(ctx context.Context, id, cwd string, mcp []MCPServer) error
	Prompt(ctx context.Context, id, text string, emit func(Update) error) (StopReason, error)
	Cancel(ctx context.Context, id string) error
	CloseSession(ctx context.Context, id string) error
	Status(ctx context.Context, id string) (SessionStatus, error)
}

// MCPServer is one client MCP server of session/new or session/resume. Only the
// stdio transport is taken (the one every ACP agent must support); http, sse and
// acp servers are refused with invalid params.
type MCPServer struct {
	Name string
	// Command is the absolute path of the server's program; Args its arguments.
	Command string
	Args    []string
	// Env is the server's added environment, NAME=value.
	Env []string
}

// mcpServers converts the mcpServers of a request, refusing a non-stdio one.
func mcpServers(list []acp.McpServer) ([]MCPServer, error) {
	out := make([]MCPServer, 0, len(list))
	for i, m := range list {
		if m.Stdio == nil {
			return nil, acp.NewInvalidParams(map[string]string{"mcpServers": fmt.Sprintf("server %d: only stdio MCP servers are supported", i)})
		}
		s := MCPServer{Name: m.Stdio.Name, Command: m.Stdio.Command, Args: m.Stdio.Args}
		for _, e := range m.Stdio.Env {
			s.Env = append(s.Env, e.Name+"="+e.Value)
		}
		out = append(out, s)
	}
	return out, nil
}

// Info names the agent in initialize.
type Info struct {
	Name, Version string
	// Status is the launch's admission label, sent in initialize's _meta.
	Status string
}

// Serve answers one ACP client on r/w with a until the client disconnects or ctx
// ends. initialize, authenticate, session/new, list, resume, close, status,
// prompt and cancel are offered; session/load is not (the owner's default), nor
// logout, delete or modes: each answers method-not-found.
//
// Serve owns the transport: when ctx ends it closes the reader it hands the SDK,
// which ends the SDK's reader and cancels every request in flight; Serve then
// refuses new requests and waits for the handlers still running before it
// returns, so a caller may dispose the sessions behind a once Serve is back.
// When r is an io.Closer, Serve also closes r, which ends a read of r already
// blocked, and joins the goroutine reading r before it returns. A reader that
// cannot be closed (the process's standard input, owned by wire.stdio) is left
// to finish its read on its own; what it reads is dropped.
func Serve(ctx context.Context, a Agent, info Info, r io.Reader, w io.Writer) error {
	in, start, stop := closable(r)
	s := &server{a: a, info: info}
	s.conn = acp.NewAgentSideConnection(s, w, in)
	// The SDK's reader dispatches requests that read the connection's fields, so
	// nothing is fed to it until its constructor has returned.
	start()
	var err error
	select {
	case <-s.conn.Done():
	case <-ctx.Done():
		err = ctx.Err()
	}
	stop()
	<-s.conn.Done()
	s.quiesce()
	return err
}

// errStopped is what the SDK's reader reads once Serve has stopped.
var errStopped = errors.New("acpwire: serving stopped")

// closable is r behind a pipe Serve can close: once started, a pump copies r
// into the pipe until r ends or the pipe is closed. stop closes the pipe's
// reader; when r is an io.Closer it closes r too, so a pump blocked reading r
// ends, and waits for the pump to return.
func closable(r io.Reader) (in io.Reader, start, stop func()) {
	pr, pw := io.Pipe()
	var pumped chan struct{} // set by start; start and stop run on Serve's goroutine
	start = func() {
		pumped = make(chan struct{})
		go func() {
			defer close(pumped)
			_, err := io.Copy(pw, r)
			_ = pw.CloseWithError(err)
		}()
	}
	stop = func() {
		_ = pr.CloseWithError(errStopped)
		c, ok := r.(io.Closer)
		if !ok {
			return
		}
		_ = c.Close()
		if pumped != nil {
			<-pumped
		}
	}
	return pr, start, stop
}

// server adapts Agent to the SDK's agent interfaces. It implements no
// acp.AgentLoader, so session/load is method-not-found. Every handler enters
// through enter, so Serve can wait for the handlers still running.
type server struct {
	a    Agent
	info Info
	conn *acp.AgentSideConnection

	mu      sync.Mutex
	stopped bool
	running sync.WaitGroup
}

// enter admits one handler; it fails once Serve has stopped.
func (s *server) enter() (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil, acp.NewInternalError(map[string]string{"error": errStopped.Error()})
	}
	s.running.Add(1)
	return s.running.Done, nil
}

// quiesce refuses every later handler and waits for those running.
func (s *server) quiesce() {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	s.running.Wait()
}

var (
	_ acp.Agent                      = (*server)(nil)
	_ acp.AgentUnstableSessionStatus = (*server)(nil)
)

func (s *server) Initialize(context.Context, acp.InitializeRequest) (acp.InitializeResponse, error) {
	meta, err := statusMeta(s.info.Status)
	if err != nil {
		return acp.InitializeResponse{}, err
	}
	return acp.InitializeResponse{
		Meta:            meta,
		ProtocolVersion: acp.ProtocolVersionNumber,
		AgentInfo:       &acp.Implementation{Name: s.info.Name, Version: s.info.Version},
		AuthMethods:     []acp.AuthMethod{},
		AgentCapabilities: acp.AgentCapabilities{SessionCapabilities: acp.SessionCapabilities{
			Close:  &acp.SessionCloseCapabilities{},
			List:   &acp.SessionListCapabilities{},
			Resume: &acp.SessionResumeCapabilities{},
			Status: &acp.SessionStatusCapabilities{},
		}},
	}, nil
}

// Authenticate succeeds: dsh advertises no auth methods; its model credentials
// are its own, never the client's.
func (s *server) Authenticate(context.Context, acp.AuthenticateRequest) (acp.AuthenticateResponse, error) {
	return acp.AuthenticateResponse{}, nil
}

func (s *server) NewSession(ctx context.Context, p acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	leave, err := s.enter()
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	defer leave()
	if err := unsupported(len(p.AdditionalDirectories) > 0, len(p.ConfigOptions) > 0, p.SystemPrompt != nil); err != nil {
		return acp.NewSessionResponse{}, err
	}
	servers, err := mcpServers(p.McpServers)
	if err != nil {
		return acp.NewSessionResponse{}, err
	}
	id, err := s.a.NewSession(ctx, p.Cwd, servers)
	if err != nil {
		return acp.NewSessionResponse{}, toACP(err)
	}
	return acp.NewSessionResponse{SessionId: acp.SessionId(id)}, nil
}

// unsupported refuses a session/new or session/resume that asks for what dsh
// does not take from a client yet, additional directories, initial config options
// or a system prompt, rather than dropping it unseen.
func unsupported(dirs, config, system bool) error {
	refused := map[string]string{}
	for _, f := range []struct {
		set  bool
		name string
	}{{dirs, "additionalDirectories"}, {config, "configOptions"}, {system, "systemPrompt"}} {
		if f.set {
			refused[f.name] = "not supported by dsh's ACP agent"
		}
	}
	if len(refused) == 0 {
		return nil
	}
	return acp.NewInvalidParams(refused)
}

func (s *server) ListSessions(ctx context.Context, p acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	leave, err := s.enter()
	if err != nil {
		return acp.ListSessionsResponse{}, err
	}
	defer leave()
	var cwd string
	if p.Cwd != nil {
		cwd = *p.Cwd
	}
	var cursor string
	if p.Cursor != nil {
		cursor = *p.Cursor
	}
	list, next, err := s.a.ListSessions(ctx, cwd, cursor)
	if err != nil {
		return acp.ListSessionsResponse{}, toACP(err)
	}
	out := acp.ListSessionsResponse{Sessions: make([]acp.SessionInfo, 0, len(list))}
	if next != "" {
		out.NextCursor = &next
	}
	for _, x := range list {
		info := acp.SessionInfo{SessionId: acp.SessionId(x.ID), Cwd: x.Cwd}
		if x.Title != "" {
			info.Title = &x.Title
		}
		out.Sessions = append(out.Sessions, info)
	}
	return out, nil
}

func (s *server) ResumeSession(ctx context.Context, p acp.ResumeSessionRequest) (acp.ResumeSessionResponse, error) {
	leave, err := s.enter()
	if err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	defer leave()
	if err := unsupported(len(p.AdditionalDirectories) > 0, len(p.ConfigOptions) > 0, false); err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	servers, err := mcpServers(p.McpServers)
	if err != nil {
		return acp.ResumeSessionResponse{}, err
	}
	return acp.ResumeSessionResponse{}, toACP(s.a.ResumeSession(ctx, string(p.SessionId), p.Cwd, servers))
}

func (s *server) CloseSession(ctx context.Context, p acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	leave, err := s.enter()
	if err != nil {
		return acp.CloseSessionResponse{}, err
	}
	defer leave()
	return acp.CloseSessionResponse{}, toACP(s.a.CloseSession(ctx, string(p.SessionId)))
}

func (s *server) Cancel(ctx context.Context, p acp.CancelNotification) error {
	leave, err := s.enter()
	if err != nil {
		return err
	}
	defer leave()
	return s.a.Cancel(ctx, string(p.SessionId))
}

func (s *server) Prompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	leave, err := s.enter()
	if err != nil {
		return acp.PromptResponse{}, err
	}
	defer leave()
	var text string
	for _, b := range p.Prompt {
		if b.Text == nil {
			return acp.PromptResponse{}, acp.NewInvalidParams(map[string]string{"prompt": "only text content is accepted"})
		}
		text += b.Text.Text
	}
	id := p.SessionId
	// session/cancel cancels ctx, but the turn's committed events (a cancelled
	// tool's result, the turn's end) are still delivered before the prompt answers
	// cancelled: updates live as long as the connection, not the prompt.
	deliver, undeliver := context.WithCancel(context.WithoutCancel(ctx))
	defer undeliver()
	go func() {
		select {
		case <-s.conn.Done():
			undeliver()
		case <-deliver.Done():
		}
	}()
	emit := func(u Update) error {
		up, err := toUpdate(u)
		if err != nil {
			return err
		}
		return s.conn.SessionUpdate(deliver, acp.SessionNotification{SessionId: id, Update: up})
	}
	// The prompt's handler may ask its client for permission (RequestPermission).
	ctx = context.WithValue(ctx, askerKey{}, asker{conn: s.conn, session: id})
	stop, err := s.a.Prompt(ctx, string(id), text, emit)
	if err != nil {
		return acp.PromptResponse{}, toACP(err)
	}
	return acp.PromptResponse{StopReason: acp.StopReason(stop)}, nil
}

// toUpdate is u as the SDK's session update.
func toUpdate(u Update) (acp.SessionUpdate, error) {
	switch u.Kind {
	case UpdateText:
		return acp.UpdateAgentMessageText(u.Text), nil
	case UpdateThought:
		return acp.UpdateAgentThoughtText(u.Text), nil
	case UpdateToolCall:
		return acp.StartToolCall(acp.ToolCallId(u.ToolCallID), u.ToolName,
			acp.WithStartName(u.ToolName), acp.WithStartKind(acp.ToolKindOther),
			acp.WithStartStatus(acp.ToolCallStatusPending), acp.WithStartRawInput(rawJSON(u.Text))), nil
	case UpdateToolResult:
		status := acp.ToolCallStatusCompleted
		if u.Failed {
			status = acp.ToolCallStatusFailed
		}
		return acp.UpdateToolCall(acp.ToolCallId(u.ToolCallID), acp.WithUpdateStatus(status),
			acp.WithUpdateContent([]acp.ToolCallContent{acp.ToolContent(acp.TextBlock(u.Text))})), nil
	case UpdateUsage:
		return acp.SessionUpdate{UsageUpdate: &acp.SessionUsageUpdate{SessionUpdate: string(UpdateUsage), Used: u.Used, Size: u.Size}}, nil
	}
	return acp.SessionUpdate{}, fmt.Errorf("acpwire: unknown update kind %q", u.Kind)
}

// rawJSON is s as raw JSON when it is valid JSON, else as a JSON string.
func rawJSON(s string) any {
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	return s
}

func (s *server) UnstableSessionStatus(ctx context.Context, p acp.UnstableSessionStatusRequest) (acp.UnstableSessionStatusResponse, error) {
	leave, err := s.enter()
	if err != nil {
		return acp.UnstableSessionStatusResponse{}, err
	}
	defer leave()
	st, err := s.a.Status(ctx, string(p.SessionId))
	if err != nil {
		return acp.UnstableSessionStatusResponse{}, toACP(err)
	}
	meta, err := statusMeta(st.Label)
	if err != nil {
		return acp.UnstableSessionStatusResponse{}, err
	}
	out := acp.UnstableSessionStatusResponse{Meta: meta, Status: acp.UnstableSessionStatusSaved}
	if st.Open {
		out.Status = acp.UnstableSessionStatusOpen
	}
	return out, nil
}

func (s *server) SetSessionConfigOption(context.Context, acp.SetSessionConfigOptionRequest) (acp.SetSessionConfigOptionResponse, error) {
	// No session advertises a config option, so every option id is unknown.
	return acp.SetSessionConfigOptionResponse{}, acp.NewInvalidParams(map[string]string{"configId": "unknown config option"})
}

func (s *server) Logout(context.Context, acp.LogoutRequest) (acp.LogoutResponse, error) {
	return acp.LogoutResponse{}, acp.NewMethodNotFound("logout")
}

func (s *server) DeleteSession(context.Context, acp.DeleteSessionRequest) (acp.DeleteSessionResponse, error) {
	return acp.DeleteSessionResponse{}, acp.NewMethodNotFound("session/delete")
}

func (s *server) SetSessionMode(context.Context, acp.SetSessionModeRequest) (acp.SetSessionModeResponse, error) {
	return acp.SetSessionModeResponse{}, acp.NewMethodNotFound("session/set_mode")
}

func statusMeta(label string) (acp.Meta, error) {
	if label == "" {
		return nil, nil
	}
	return acp.NewMeta(map[string]any{StatusMeta: label})
}

// toACP maps an Agent error onto its ACP request error.
func toACP(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrUnknownSession):
		return acp.NewRequestError(CodeResourceNotFound, "Resource not found", map[string]string{"error": err.Error()})
	case errors.Is(err, ErrInvalidParams):
		return acp.NewInvalidParams(map[string]string{"error": err.Error()})
	}
	// An application failure is -32000, told apart by data.code: the owner's
	// "<domain>/<reason>" (sdk-acp-typert.md §6.2 errors table), never its text.
	if r, ok := errors.AsType[reasoned](err); ok && r.Reason() != "" {
		return acp.NewRequestError(CodeApplication, err.Error(), map[string]string{"code": r.Reason()})
	}
	return acp.NewInternalError(map[string]string{"error": err.Error()})
}

// Code is the ACP error code of err, a request error from the peer; 0 when err
// is not one.
func Code(err error) int {
	if re, ok := errors.AsType[*acp.RequestError](err); ok {
		return re.Code
	}
	return 0
}

// DataCode is the data.code of err, a request error from the peer: the
// owner's reason of an application failure; "" when it has none.
func DataCode(err error) string {
	re, ok := errors.AsType[*acp.RequestError](err)
	if !ok || len(re.Data) == 0 {
		return ""
	}
	var d struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(re.Data, &d) != nil {
		return ""
	}
	return d.Code
}

// metaString reads key from m as a string, "" when absent.
func metaString(m acp.Meta, key string) string {
	var s string
	if raw, ok := m[key]; !ok || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

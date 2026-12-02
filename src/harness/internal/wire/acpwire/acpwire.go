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
	"io"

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

// Agent is what Serve answers with. Prompt calls emit for each chunk of agent
// text it streams as session/update before returning the stop reason; Cancel
// ends the session's prompt in flight with Cancelled.
type Agent interface {
	NewSession(ctx context.Context, cwd string) (string, error)
	ListSessions(ctx context.Context, cwd string) ([]Session, error)
	ResumeSession(ctx context.Context, id, cwd string) error
	Prompt(ctx context.Context, id, text string, emit func(text string) error) (StopReason, error)
	Cancel(ctx context.Context, id string) error
	CloseSession(ctx context.Context, id string) error
	Status(ctx context.Context, id string) (SessionStatus, error)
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
func Serve(ctx context.Context, a Agent, info Info, r io.Reader, w io.Writer) error {
	s := &server{a: a, info: info}
	s.conn = acp.NewAgentSideConnection(s, w, r)
	select {
	case <-s.conn.Done():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// server adapts Agent to the SDK's agent interfaces. It implements no
// acp.AgentLoader, so session/load is method-not-found.
type server struct {
	a    Agent
	info Info
	conn *acp.AgentSideConnection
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
	id, err := s.a.NewSession(ctx, p.Cwd)
	if err != nil {
		return acp.NewSessionResponse{}, toACP(err)
	}
	return acp.NewSessionResponse{SessionId: acp.SessionId(id)}, nil
}

func (s *server) ListSessions(ctx context.Context, p acp.ListSessionsRequest) (acp.ListSessionsResponse, error) {
	var cwd string
	if p.Cwd != nil {
		cwd = *p.Cwd
	}
	list, err := s.a.ListSessions(ctx, cwd)
	if err != nil {
		return acp.ListSessionsResponse{}, toACP(err)
	}
	out := acp.ListSessionsResponse{Sessions: make([]acp.SessionInfo, 0, len(list))}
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
	return acp.ResumeSessionResponse{}, toACP(s.a.ResumeSession(ctx, string(p.SessionId), p.Cwd))
}

func (s *server) CloseSession(ctx context.Context, p acp.CloseSessionRequest) (acp.CloseSessionResponse, error) {
	return acp.CloseSessionResponse{}, toACP(s.a.CloseSession(ctx, string(p.SessionId)))
}

func (s *server) Cancel(ctx context.Context, p acp.CancelNotification) error {
	return s.a.Cancel(ctx, string(p.SessionId))
}

func (s *server) Prompt(ctx context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	var text string
	for _, b := range p.Prompt {
		if b.Text == nil {
			return acp.PromptResponse{}, acp.NewInvalidParams(map[string]string{"prompt": "only text content is accepted"})
		}
		text += b.Text.Text
	}
	id := p.SessionId
	emit := func(chunk string) error {
		return s.conn.SessionUpdate(ctx, acp.SessionNotification{SessionId: id, Update: acp.UpdateAgentMessageText(chunk)})
	}
	stop, err := s.a.Prompt(ctx, string(id), text, emit)
	if err != nil {
		return acp.PromptResponse{}, toACP(err)
	}
	return acp.PromptResponse{StopReason: acp.StopReason(stop)}, nil
}

func (s *server) UnstableSessionStatus(ctx context.Context, p acp.UnstableSessionStatusRequest) (acp.UnstableSessionStatusResponse, error) {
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

// metaString reads key from m as a string, "" when absent.
func metaString(m acp.Meta, key string) string {
	var s string
	if raw, ok := m[key]; !ok || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

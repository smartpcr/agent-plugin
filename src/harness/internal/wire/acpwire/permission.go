package acpwire

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	acp "github.com/coder/acp-go-sdk"
)

// PermissionKind is how an option answers a permission request.
type PermissionKind string

const (
	AllowOnce    PermissionKind = "allow_once"
	AllowAlways  PermissionKind = "allow_always"
	RejectOnce   PermissionKind = "reject_once"
	RejectAlways PermissionKind = "reject_always"
)

// PermissionOption is one answer the agent offers.
type PermissionOption struct {
	ID, Name string
	Kind     PermissionKind
}

// Permission is one session/request_permission: the agent asks its client
// whether the tool call ToolCallID (titled Title) may run, offering Options.
type Permission struct {
	ToolCallID, Title string
	Options           []PermissionOption
}

// option is the option of p with id, if any.
func (p Permission) option(id string) (PermissionOption, bool) {
	i := slices.IndexFunc(p.Options, func(o PermissionOption) bool { return o.ID == id })
	if i < 0 {
		return PermissionOption{}, false
	}
	return p.Options[i], true
}

// PermissionFunc answers a permission request of session: the id of the
// option chosen, or "" for none (the request is answered cancelled).
type PermissionFunc func(ctx context.Context, session string, p Permission) (string, error)

// ErrPermissionCancelled is a permission request answered cancelled: the
// client chose no option, or the prompt was cancelled first.
var ErrPermissionCancelled = errors.New("acpwire: the permission request was cancelled")

type askerKey struct{}

// asker is the connection and session of the prompt a handler runs in.
type asker struct {
	conn    *acp.AgentSideConnection
	session acp.SessionId
}

// RequestPermission asks the client of the prompt ctx belongs to (ctx is the
// one Serve hands Agent.Prompt) for permission p, and returns the option the
// client chose; it is always one of p.Options. A cancelled answer is
// ErrPermissionCancelled.
func RequestPermission(ctx context.Context, p Permission) (PermissionOption, error) {
	a, ok := ctx.Value(askerKey{}).(asker)
	if !ok {
		return PermissionOption{}, errors.New("acpwire: a permission is requested outside a prompt")
	}
	req := acp.RequestPermissionRequest{SessionId: a.session, ToolCall: acp.ToolCallUpdate{
		ToolCallId: acp.ToolCallId(p.ToolCallID), Title: acp.PatchSet(p.Title)}}
	for _, o := range p.Options {
		req.Options = append(req.Options, acp.PermissionOption{OptionId: acp.PermissionOptionId(o.ID), Name: o.Name, Kind: acp.PermissionOptionKind(o.Kind)})
	}
	r, err := a.conn.RequestPermission(ctx, req)
	switch {
	case err != nil:
		return PermissionOption{}, err
	case r.Outcome.Selected == nil:
		return PermissionOption{}, ErrPermissionCancelled
	}
	// The client's choice is checked against what was offered: an id the
	// agent never offered grants nothing.
	o, ok := p.option(string(r.Outcome.Selected.OptionId))
	if !ok {
		return PermissionOption{}, fmt.Errorf("acpwire: the client chose option %q, which was not offered", r.Outcome.Selected.OptionId)
	}
	return o, nil
}

// Handlers are the client side's answers to the agent's notifications and
// requests. OnUpdate is as for Dial; OnPermission answers
// session/request_permission, which is method-not-found when it is nil.
type Handlers struct {
	OnUpdate     func(session string, u Update)
	OnPermission PermissionFunc
}

// DialWith is Dial with the client's handlers.
func DialWith(r io.Reader, w io.Writer, h Handlers) *Client {
	return &Client{conn: acp.NewClientSideConnection(&client{onUpdate: h.OnUpdate, onPermission: h.OnPermission}, w, r)}
}

func (c *client) RequestPermission(ctx context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	if c.onPermission == nil {
		return acp.RequestPermissionResponse{}, acp.NewMethodNotFound("session/request_permission")
	}
	p := Permission{ToolCallID: string(req.ToolCall.ToolCallId)}
	if t, ok := req.ToolCall.Title.Value(); ok {
		p.Title = t
	}
	for _, o := range req.Options {
		p.Options = append(p.Options, PermissionOption{ID: string(o.OptionId), Name: o.Name, Kind: PermissionKind(o.Kind)})
	}
	id, err := c.onPermission(ctx, string(req.SessionId), p)
	switch {
	case err != nil:
		return acp.RequestPermissionResponse{}, toACP(err)
	case id == "":
		return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeCancelled()}, nil
	}
	if _, ok := p.option(id); !ok {
		return acp.RequestPermissionResponse{}, acp.NewInvalidParams(map[string]string{"optionId": "not one of the options offered"})
	}
	return acp.RequestPermissionResponse{Outcome: acp.NewRequestPermissionOutcomeSelected(acp.PermissionOptionId(id))}, nil
}

package conn

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Kind is the closed set of MCP failure kinds (area doc §6.2, outcome codes
// `mcp/*`). Each kind says whether the request's outcome on the server is known.
type Kind string

const (
	// ToolError: the server answered with isError; the tool ran and failed.
	ToolError Kind = "mcp/tool-error"
	// ConnectionClosed: the request may have been sent; its outcome is unknown.
	ConnectionClosed Kind = "mcp/connection-closed"
	// ServerUnavailable: nothing was sent; safe to retry later.
	ServerUnavailable Kind = "mcp/server-unavailable"
	// InvalidResult: a result arrived and was refused.
	InvalidResult Kind = "mcp/invalid-result"
	// RequestFailed: the server answered with a JSON-RPC error object.
	RequestFailed Kind = "mcp/request-failed"
	// AuthorizationRequired: HTTP 401 or an insufficient-scope challenge.
	AuthorizationRequired Kind = "mcp/authorization-required"
	// ServerRestarted: the server process ended during the request and the fleet
	// started a new one; like ConnectionClosed, the outcome is unknown. Only the
	// fleet returns it; Dial and Session never do.
	ServerRestarted Kind = "mcp/server-restarted"
)

// OutcomeKnown reports whether a failure of this kind says for certain whether the
// request took effect on the server.
func (k Kind) OutcomeKnown() bool { return k != ConnectionClosed && k != ServerRestarted }

// Error is every failure Dial and Session return, except the caller's own context
// ending, which is returned as ctx.Err() unchanged (libs doc §6 mapping table).
type Error struct {
	Kind    Kind
	Code    int    // the JSON-RPC error code, for RequestFailed
	Message string // human text, never a credential
	Err     error  // the library error, for diagnostics only
}

func (e *Error) Error() string {
	if e.Message == "" {
		return string(e.Kind)
	}
	return string(e.Kind) + ": " + e.Message
}

func (e *Error) Unwrap() error { return e.Err }

// KindOf returns the Kind of err, or "" when err is not an *Error.
func KindOf(err error) Kind {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

// trace records, for one request, what the transport observed; classify turns it
// into a Kind. The harness reads its own transport instead of library error text.
type trace struct {
	notSent  bool // the session was already done before the request went out
	answered bool // a response arrived
	rpcErr   *mcp.JSONRPCErrorDetails
}

type traceKey struct{}

func withTrace(ctx context.Context) (context.Context, *trace) {
	t := &trace{}
	return context.WithValue(ctx, traceKey{}, t), t
}

func traceOf(ctx context.Context) *trace {
	t, _ := ctx.Value(traceKey{}).(*trace)
	return t
}

// classify maps one failed request to an *Error. The caller's own cancellation and
// deadline are returned as ctx.Err(): the harness made that context and tells
// cancellation from deadline itself.
func classify(ctx context.Context, t *trace, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch {
	case errors.Is(err, transport.ErrAuthorizationRequired),
		errors.Is(err, transport.ErrOAuthAuthorizationRequired),
		errors.Is(err, transport.ErrUnauthorized):
		return &Error{Kind: AuthorizationRequired, Message: err.Error(), Err: err}
	case herr.Has(err, herr.Reason(AuthorizationRequired)):
		return &Error{Kind: AuthorizationRequired, Message: unsent(err), Err: err}
	case t.rpcErr != nil:
		return &Error{Kind: RequestFailed, Code: t.rpcErr.Code, Message: t.rpcErr.Message, Err: err}
	case t.answered:
		return &Error{Kind: InvalidResult, Message: err.Error(), Err: err}
	case t.notSent:
		return &Error{Kind: ServerUnavailable, Message: "the connection was closed before the request was sent", Err: err}
	default:
		return &Error{Kind: ConnectionClosed, Message: "the connection closed during the request; whether it took effect is unknown", Err: err}
	}
}

// unsent is the text of the account's own refusal in err, without the reason
// (Error adds it) and without the request's address, which http.Client puts
// around it.
func unsent(err error) string {
	var own *herr.Error
	if !errors.As(err, &own) {
		return ""
	}
	return strings.TrimPrefix(own.Error(), string(AuthorizationRequired)+": ")
}

func invalid(format string, args ...any) error {
	return &Error{Kind: InvalidResult, Message: fmt.Sprintf(format, args...)}
}

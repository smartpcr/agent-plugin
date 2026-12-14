package tools

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// ScriptHosting says whether a tool's body starts scripts that may call tools
// back through the tool endpoint (DH-ADR-TOOLS-6).
type ScriptHosting string

// The hosting kinds; the zero value hosts no scripts. HostsCall's token dies
// with its call. HostsJob's token may be handed to a registered job
// (Run.HandOverScriptEnv), which then owns it until the job settles or is
// stopped (DH-ADR-29, INV-M5-8); a call that does not hand it over is HostsCall.
const (
	HostsNone ScriptHosting = ""
	HostsCall ScriptHosting = "call"
	HostsJob  ScriptHosting = "job"
)

// The script environment's two variables (DH-ADR-TOOLS-6 item 1).
const (
	EnvEndpoint = "DSH_TOOL_ENDPOINT"
	EnvToken    = "DSH_TOOL_TOKEN"
)

// ScriptLimits is the tool endpoint's bounds per outer call and per host
// (areas/tools.md sec. 6.2); Service.ScriptLimits reports the ones in force.
type ScriptLimits struct {
	NestedCallsPerMinute int           `json:"nestedCallsPerMinute"`
	MaxNestedCalls       int           `json:"maxNestedCalls"`
	MaxPending           int           `json:"maxPending"`
	MaxParallelNested    int           `json:"maxParallelNested"`
	MaxNestedValueBytes  int           `json:"maxNestedValueBytes"`
	MaxConnections       int           `json:"maxConnections"`
	RequestTimeout       time.Duration `json:"requestTimeout"`
}

// ScriptGrant is what a token is bound to: the outer call that owns it, its
// agent, its step view and log, and its context (DH-ADR-TOOLS-6 item 3).
type ScriptGrant struct {
	// Ctx is the outer call's context: a nested call runs under it.
	Ctx    context.Context
	CallID string
	Tool   string
	Agent  agent.Ref
	View   StepView
	Log    Log
	// ForceExclusive are the tools the operator forced exclusive: the endpoint
	// schedules them as Exclusive across nested calls, as a batch does.
	ForceExclusive []string
	// Hosting is the tool's declared hosting kind; only a HostsJob grant's
	// token may be handed over.
	Hosting ScriptHosting
}

// ScriptJobLease is a ScriptLease a job may own: Detach cuts it loose from the
// outer call, so it lives until Revoke rather than until the call's context
// ends, and gives it a step view of its own, the call's being released at step
// end. Detach fails when the lease cannot outlive its call.
type ScriptJobLease interface {
	ScriptLease
	Detach() error
}

// ScriptLease is one minted token. Env is the script environment that carries
// it; Revoke deletes the token, refuses calls not yet admitted and waits for the
// admitted ones to settle. Revoke is idempotent.
type ScriptLease interface {
	Env() []string
	Revoke()
}

// ScriptHost is the tool endpoint's seat in the registry: it mints a token for
// a grant. Only the tools.endpoint component fills it.
type ScriptHost interface {
	Open(g ScriptGrant) (ScriptLease, error)
	Limits() ScriptLimits
	Dir() string
}

// ScriptCaller is the part of a Service that turns script calling on: the
// endpoint's seat, the hosting tools a scope admits, and what they report.
type ScriptCaller interface {
	// AllowScriptCalls lets the named hosting tools mint a token for calls of
	// agents whose scope chain holds ctx's layer.
	AllowScriptCalls(ctx *cordis.Context, tools ...string) (*cordis.EffectHandle, error)
	// SetScriptHost files the endpoint seat, one per layer, like SetSpill.
	SetScriptHost(ctx *cordis.Context, id string, h ScriptHost) (*cordis.EffectHandle, error)
	// ScriptLimits is the bounds of the global endpoint; zero when none is mounted.
	ScriptLimits() ScriptLimits
	// EndpointDir is the one directory a sandbox must admit for a script to
	// reach the endpoint; "" when none is mounted.
	EndpointDir() string
}

// scriptSeat is the shared state of one call's script environment: every copy
// of the call's Run reaches the same seat.
type scriptSeat struct {
	mu      sync.Mutex
	host    ScriptHost
	grant   ScriptGrant
	lease   ScriptLease
	revoked bool
	handed  bool
}

// errNoScripts is ScriptEnv for a call that cannot host scripts.
var errNoScripts = &Error{Code: CodeEndpointUnavailable, Msg: "this call cannot host scripts: its tool does not declare HostsScripts, script calling is not allowed for it here, it is a nested call, or no tool endpoint is mounted"}

// WithScripts is r able to mint a token of host h for grant g. Only the
// pipeline calls it, for a root call of a hosting tool that AllowScriptCalls
// names; it revokes the token when the call leaves its body.
func (r Run) WithScripts(h ScriptHost, g ScriptGrant) Run {
	if h != nil {
		r.scripts = &scriptSeat{host: h, grant: g}
	}
	return r
}

// ScriptEnv is the script environment of the call: exactly DSH_TOOL_ENDPOINT
// and DSH_TOOL_TOKEN as NAME=value, minting the call's one token on first use.
// It fails with tools/endpoint-unavailable when the call cannot host scripts and
// with tools/token-rejected once the token was revoked.
func (r Run) ScriptEnv() ([]string, error) {
	s := r.scripts
	if s == nil {
		return nil, errNoScripts
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.openLocked(); err != nil {
		return nil, err
	}
	return slices.Clone(s.lease.Env()), nil
}

// openLocked mints the seat's token unless it holds one; callers hold mu.
func (s *scriptSeat) openLocked() error {
	if s.handed {
		return &Error{Code: CodeTokenRejected, Tool: s.grant.Tool, Msg: "the call's script token was handed to a job"}
	}
	if s.revoked {
		return &Error{Code: CodeTokenRejected, Tool: s.grant.Tool, Msg: "the call's script token was revoked"}
	}
	if s.lease != nil {
		return nil
	}
	l, err := s.host.Open(s.grant)
	if err != nil {
		var te *Error
		if errors.As(err, &te) {
			return err
		}
		return &Error{Code: CodeEndpointUnavailable, Tool: s.grant.Tool, Msg: err.Error()}
	}
	s.lease = l
	return nil
}

// HandOverScriptEnv gives the call's token, minting it if need be, to a job
// (DH-ADR-29): it returns the script environment and the revoke that the job
// now owns and must call when it settles or is stopped. The token outlives the
// call; the call's own RevokeScriptEnv no longer reaches it and its ScriptEnv
// fails with tools/token-rejected. Only a HostsJob tool's call may hand its
// token over, and only once; it fails with tools/endpoint-unavailable when the
// call cannot host scripts or the endpoint cannot detach a token from its call.
func (r Run) HandOverScriptEnv() (env []string, revoke func(), err error) {
	s := r.scripts
	if s == nil {
		return nil, nil, errNoScripts
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.grant.Hosting != HostsJob {
		return nil, nil, &Error{Code: CodeEndpointUnavailable, Tool: s.grant.Tool, Msg: "only a tool that declares the job form may hand its script token to a job"}
	}
	if err := s.openLocked(); err != nil {
		return nil, nil, err
	}
	jl, ok := s.lease.(ScriptJobLease)
	if !ok {
		return nil, nil, &Error{Code: CodeEndpointUnavailable, Tool: s.grant.Tool, Msg: "the tool endpoint cannot hand a token to a job"}
	}
	if err := jl.Detach(); err != nil {
		var te *Error
		if errors.As(err, &te) {
			return nil, nil, err
		}
		return nil, nil, &Error{Code: CodeEndpointUnavailable, Tool: s.grant.Tool, Msg: err.Error()}
	}
	s.handed, s.lease = true, nil
	return slices.Clone(jl.Env()), sync.OnceFunc(jl.Revoke), nil
}

// RevokeScriptEnv deletes the call's token now: a script still running can call
// no more tools, and ScriptEnv fails from here on. It is idempotent and a no-op
// for a call that hosts no scripts, and for a token handed to a job.
func (r Run) RevokeScriptEnv() {
	s := r.scripts
	if s == nil {
		return
	}
	s.mu.Lock()
	l := s.lease
	s.revoked, s.lease = true, nil
	s.mu.Unlock()
	if l != nil {
		l.Revoke()
	}
}

// ScriptDir is the directory of the endpoint the call's script environment
// names (ScriptHost.Dir, tools.Service.EndpointDir): the one directory a
// sandbox must admit for the call's command to call tools back. "" for a call
// that hosts no scripts.
func (r Run) ScriptDir() string {
	if r.scripts == nil {
		return ""
	}
	return r.scripts.host.Dir()
}

// EndpointCall is tool/endpoint-call: a nested call that arrived through the
// tool endpoint, appended once it settled. It never names the token (INV-2).
type EndpointCall struct {
	CallID  string `json:"call_id"`
	Parent  string `json:"parent"`
	Tool    string `json:"tool"`
	Outcome string `json:"outcome"`
	Code    Code   `json:"code,omitempty"`
}

// NestedCall is tool/nested-call: the start of a call a script made through the
// endpoint. It takes the place of tool/call, which is the model's call and
// brackets a tool_use block; a nested call has none, so it is log-only.
type NestedCall struct {
	CallID    string `json:"call_id"`
	Parent    string `json:"parent"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// NestedCallType is the tool/nested-call event type.
var NestedCallType = event.MustDefine(event.Default(), event.Spec[NestedCall]{Name: "tool/nested-call", Version: 1,
	Validate: func(c NestedCall) error {
		if c.CallID == "" || c.Parent == "" || c.Name == "" {
			return errors.New("tool/nested-call: call_id, parent and name are required")
		}
		return nil
	}})

// NestedResult is tool/nested-result: a nested call's settled result. It is
// tool/result's payload plus the parent, but log-only: what a script reads is
// the script's own business, and only the hosting call's result reaches the
// model's history.
type NestedResult struct {
	Message vocab.Message `json:"message"`
	CallID  string        `json:"call_id"`
	Parent  string        `json:"parent"`
	IsError bool          `json:"is_error,omitempty"`
	Spill   *event.Spill  `json:"spill,omitempty"`
}

// BlobRefs cites the spill file, as tool/result's does.
func (p NestedResult) BlobRefs() []string {
	return event.ToolResultPayload{Spill: p.Spill}.BlobRefs()
}

// NestedResultType is the tool/nested-result event type.
var NestedResultType = event.MustDefine(event.Default(), event.Spec[NestedResult]{Name: "tool/nested-result", Version: 1,
	Validate: func(r NestedResult) error {
		if r.CallID == "" || r.Parent == "" || r.Message.IsZero() {
			return errors.New("tool/nested-result: call_id, parent and message are required")
		}
		return nil
	}})

// EndpointCallType is the tool/endpoint-call event type.
var EndpointCallType = event.MustDefine(event.Default(), event.Spec[EndpointCall]{Name: "tool/endpoint-call", Version: 1,
	Validate: func(c EndpointCall) error {
		if c.CallID == "" || c.Parent == "" || c.Tool == "" || c.Outcome == "" {
			return errors.New("tool/endpoint-call: call_id, parent, tool and outcome are required")
		}
		return nil
	}})

// Package acp is the acp subagent provider (DH-D-SUBAGENT-7): one configured
// ACP agent per run, started through package external and driven over
// wire/acpwire as its client. Its children are single-run: no resume, preset
// or model. A session/request_permission of the child is answered by the
// configured policy: reject (the default) and allow answer it at once, ask
// forwards it through RunRequest.Ask to the answerer of the child's tree root.
package acp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Permission is how the child's permission requests are answered.
type Permission string

// The permission policies.
const (
	PermissionReject Permission = "reject"
	PermissionAllow  Permission = "allow"
	PermissionAsk    Permission = "ask"
)

// Config is one configured ACP agent.
type Config struct {
	// Name is the provider name in subagent/started; "acp" when empty.
	Name string `json:"name,omitempty"`
	// Command is the agent's program, required; Args its arguments.
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	// Permission is reject when empty.
	Permission Permission `json:"permission,omitempty"`
	// Env are KEY=VALUE entries added to the child's environment: the host's,
	// less its DSH_* and secret names (subprocess.BuildEnv).
	Env []string `json:"env,omitempty"`
	// MaxDuration and StopGrace are the lifecycle's (external.Config).
	MaxDuration time.Duration `json:"maxDuration,omitempty"`
	StopGrace   time.Duration `json:"stopGrace,omitempty"`
}

// Options are a Runner's configuration and the host seams it starts through.
type Options struct {
	Config Config
	// Prepare plans argv of a run under the host's sandbox: the creator's
	// session at the run's RunRequest.Sandbox (its creator's ceiling for a
	// child of an agent; "" for the host's default); required.
	Prepare external.Prepare
	// Registry holds every child's tree while it runs; nil for none.
	Registry *subprocess.Registry
	// Secrets names the host's secret variables, which no child inherits; nil
	// leaves the default deny patterns only.
	Secrets subprocess.SecretNames
}

// Runner is the acp provider, a subagent.Runner.
type Runner struct{ o Options }

var _ subagent.Runner = (*Runner)(nil)

// New is the Runner of o.
func New(o Options) (*Runner, error) {
	c := &o.Config
	if c.Name == "" {
		c.Name = "acp"
	}
	if c.Permission == "" {
		c.Permission = PermissionReject
	}
	switch {
	case strings.TrimSpace(c.Command) == "":
		return nil, errors.New("acp: a command is required")
	case c.Permission != PermissionReject && c.Permission != PermissionAllow && c.Permission != PermissionAsk:
		return nil, fmt.Errorf("acp: permission %q is not reject, allow or ask", c.Permission)
	case o.Prepare == nil:
		return nil, errors.New("acp: no sandbox seam to plan the agent")
	}
	return &Runner{o: o}, nil
}

// Provider is the configured name.
func (r *Runner) Provider() string { return r.o.Config.Name }

// Capabilities: single-run; it can ask a person only under the ask policy.
func (r *Runner) Capabilities() subagent.Capabilities {
	return subagent.Capabilities{CanAsk: r.o.Config.Permission == PermissionAsk}
}

// Start starts the agent and hands it the task in a new session in the
// creator's working directory.
func (r *Runner) Start(ctx context.Context, req subagent.RunRequest) (subagent.Running, error) {
	c := r.o.Config
	argv := append([]string{c.Command}, c.Args...)
	launch, err := r.o.Prepare(ctx, req, argv)
	if err != nil {
		return nil, fmt.Errorf("acp: sandbox: %w", err)
	}
	// ACP needs a session's directory: the creator's, else the host's.
	if req.Cwd == "" {
		if req.Cwd, err = os.Getwd(); err != nil {
			return nil, fmt.Errorf("acp: the working directory: %w", err)
		}
	}
	spec := subprocess.Spec{Argv: argv, Dir: req.Cwd, Launch: launch,
		Env: subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Secrets: r.o.Secrets, Entries: c.Env})}
	return external.Start(ctx, external.Options{Spec: spec, Registry: r.o.Registry,
		Config: external.Config{MaxDuration: c.MaxDuration, StopGrace: c.StopGrace}}, r.drive(req))
}

// drive runs one prompt: the run's answer is the text the agent streamed in
// it. A turn that ends other than end_turn, or a protocol failure, is the
// child breaking its protocol.
func (r *Runner) drive(req subagent.RunRequest) external.Drive {
	return func(ctx context.Context, c external.Conn) (string, error) {
		var mu sync.Mutex
		var text strings.Builder
		cl := acpwire.DialWith(c.Out, c.In, acpwire.Handlers{
			OnUpdate: func(_ string, u acpwire.Update) {
				if u.Kind == acpwire.UpdateText {
					mu.Lock()
					text.WriteString(u.Text)
					mu.Unlock()
				}
			},
			OnPermission: func(ctx context.Context, _ string, p acpwire.Permission) (string, error) {
				return r.permit(ctx, req, p), nil
			},
		})
		if _, err := cl.Initialize(ctx); err != nil {
			return "", fmt.Errorf("%w: initialize: %w", external.ErrProtocol, err)
		}
		id, err := cl.NewSession(ctx, req.Cwd)
		if err != nil {
			return "", fmt.Errorf("%w: session/new: %w", external.ErrProtocol, err)
		}
		c.OnStop(func(ctx context.Context) error { return cl.Cancel(ctx, id) })
		stop, err := cl.Prompt(ctx, id, req.Prompt)
		if err != nil {
			return "", fmt.Errorf("%w: session/prompt: %w", external.ErrProtocol, err)
		}
		if stop != acpwire.EndTurn {
			return "", fmt.Errorf("%w: the turn ended %s", external.ErrProtocol, stop)
		}
		mu.Lock()
		defer mu.Unlock()
		return text.String(), nil
	}
}

// permit is the option the policy chooses for p, "" to answer it cancelled.
// It fails closed: an answer that allows nothing, or a person that cannot be
// reached, rejects.
func (r *Runner) permit(ctx context.Context, req subagent.RunRequest, p acpwire.Permission) string {
	reject := pick(p, acpwire.RejectOnce, acpwire.RejectAlways)
	switch r.o.Config.Permission {
	case PermissionAllow:
		return pick(p, acpwire.AllowOnce, acpwire.AllowAlways)
	case PermissionAsk:
	default:
		return reject
	}
	if req.Ask == nil {
		return reject
	}
	ans, err := req.Ask(ctx, subagent.Question{Kind: human.KindApproval, Call: p.ToolCallID,
		Payload: approval.Prompt{Tool: r.o.Config.Name, Call: p.ToolCallID, Origin: "acp",
			Reason: "the ACP child " + string(req.Child) + " asks to run a tool", Display: p.Title}})
	if err != nil {
		return reject
	}
	// An answer is never widened: a one-time allow takes only an allow_once
	// option, and an agent offering none is rejected.
	switch ans.Outcome {
	case human.OutcomeAllowedOnce:
		if id := pick(p, acpwire.AllowOnce); id != "" {
			return id
		}
	case human.OutcomeAllowedSession:
		return pick(p, acpwire.AllowAlways, acpwire.AllowOnce)
	}
	return reject
}

// pick is the id of p's first option of the first of kinds it offers; ""
// for none.
func pick(p acpwire.Permission, kinds ...acpwire.PermissionKind) string {
	for _, k := range kinds {
		for _, o := range p.Options {
			if o.Kind == k {
				return o.ID
			}
		}
	}
	return ""
}

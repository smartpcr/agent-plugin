// Package codex is the codex subagent provider (DH-D-SUBAGENT-8,
// DH-ADR-CODEX-1): one run of the user's installed `codex app-server`,
// started through package external and driven over the app-server's
// line-delimited JSON-RPC with exactly five outgoing calls (initialize,
// initialized, thread/start, turn/start, turn/interrupt). Each run is one
// ephemeral thread and one turn: no resume, preset or model choice per call.
// The usage Codex reports is copied into subagent/settled. Codex's approval
// requests are declined, except in the ask mode, which forwards them through
// RunRequest.Ask to the person answering for the child's tree.
package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/clientroute"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Mode is how Codex's own approval requests are handled, fixed per provider.
type Mode string

// The permission modes (subagent-team.md, the provider table).
const (
	// ModeNever: Codex never asks; a request it still sends is declined.
	ModeNever Mode = "never"
	// ModeApproveForMe: Codex's automatic reviewer decides on request.
	ModeApproveForMe Mode = "approve-for-me"
	// ModeAsk: Codex asks on request and the person answers through Ask.
	ModeAsk Mode = "ask"
)

// Floor is the oldest Codex the provider drives, the one upstream verified.
var Floor = clientroute.Version{Major: 0, Minor: 153, Patch: 4}

var versionLine = regexp.MustCompile(`^codex-cli (\d+)\.(\d+)\.(\d+)\S*$`)

// Config is one configured Codex provider (UP-CFG-dsh-subagent-codex).
type Config struct {
	// Name is the provider name in subagent/started; "codex" when empty.
	Name string `json:"name,omitempty"`
	// Command is the absolute path of the codex executable; "" finds codex
	// on the PATH of the child's environment.
	Command string `json:"command,omitempty"`
	// Model is sent in thread/start only when set.
	Model string `json:"model,omitempty"`
	// Mode is never when empty.
	Mode Mode `json:"mode,omitempty"`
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
	// Prepare plans argv of a run under the host's sandbox at the run's
	// RunRequest.Sandbox; required.
	Prepare external.Prepare
	// Registry holds every child's tree while it runs; nil for none.
	Registry *subprocess.Registry
	// Secrets names the host's secret variables, which no child inherits.
	Secrets subprocess.SecretNames
}

// Runner is the codex provider, a subagent.Runner.
type Runner struct{ o Options }

var _ subagent.Runner = (*Runner)(nil)

// New is the Runner of o.
func New(o Options) (*Runner, error) {
	c := &o.Config
	if c.Name == "" {
		c.Name = "codex"
	}
	if c.Mode == "" {
		c.Mode = ModeNever
	}
	switch {
	case c.Mode != ModeNever && c.Mode != ModeApproveForMe && c.Mode != ModeAsk:
		return nil, fmt.Errorf("codex: mode %q is not never, approve-for-me or ask", c.Mode)
	case o.Prepare == nil:
		return nil, errors.New("codex: no sandbox seam to plan the child")
	}
	return &Runner{o: o}, nil
}

// Provider is the configured name.
func (r *Runner) Provider() string { return r.o.Config.Name }

// Capabilities: single-run; it can ask a person only in the ask mode.
func (r *Runner) Capabilities() subagent.Capabilities {
	return subagent.Capabilities{CanAsk: r.o.Config.Mode == ModeAsk}
}

// Start finds Codex and checks its version, both before any task text is
// sent, then starts `codex app-server --stdio` in the child's working
// directory and drives its one turn. It returns once the handshake is done and
// Codex started an unsaved thread; a failure before then is its error, after
// the process tree is gone.
func (r *Runner) Start(ctx context.Context, req subagent.RunRequest) (subagent.Running, error) {
	c := r.o.Config
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Secrets: r.o.Secrets, Entries: c.Env})
	prog, err := clientroute.Locate("codex", c.Command, "codex", env)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", subagent.ErrUnavailable, err)
	}
	if prog.Batch {
		return nil, fmt.Errorf("%w: codex: %s is a batch shim; configure the path of the codex executable itself", subagent.ErrUnavailable, prog.Path)
	}
	if req.Cwd == "" {
		if req.Cwd, err = os.Getwd(); err != nil {
			return nil, fmt.Errorf("codex: the working directory: %w", err)
		}
	}
	probe := []string{prog.Path, "--version"}
	plan, err := r.o.Prepare(ctx, req, probe)
	if err != nil {
		return nil, fmt.Errorf("codex: sandbox: %w", err)
	}
	if _, err := clientroute.Probe(ctx, clientroute.ProbeSpec{Client: "codex", Program: prog, Args: probe[1:], Env: env,
		Dir: req.Cwd, Pattern: versionLine, Floor: Floor, Launch: plan}); err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", subagent.ErrUnavailable, err)
	}
	argv := []string{prog.Path, "app-server", "--stdio"}
	launch, err := r.o.Prepare(ctx, req, argv)
	if err != nil {
		return nil, fmt.Errorf("codex: sandbox: %w", err)
	}
	spec := subprocess.Spec{Argv: argv, Dir: req.Cwd, Env: env, Launch: launch}
	run, err := external.Start(ctx, external.Options{Spec: spec, Registry: r.o.Registry, AwaitReady: true,
		Config: external.Config{MaxDuration: c.MaxDuration, StopGrace: c.StopGrace}}, r.drive(req))
	if err != nil {
		return nil, fmt.Errorf("codex: %w", err)
	}
	return run, nil
}

// threadStart is thread/start's params: an unsaved thread in the child's
// directory, with the mode's approval fields and the model only when set.
func (r *Runner) threadStart(req subagent.RunRequest) obj {
	p := obj{"cwd": req.Cwd, "ephemeral": true}
	if m := r.o.Config.Model; m != "" {
		p["model"] = m
	}
	// Codex's own sandbox names are the host's; "" leaves Codex's default,
	// and the host's sandbox confines the process either way.
	if req.Sandbox != "" {
		p["sandbox"] = string(req.Sandbox)
	}
	switch r.o.Config.Mode {
	case ModeApproveForMe:
		// guardian_subagent is the reviewer's name 0.153.4 knows; newer
		// releases keep it as an alias of auto_review.
		p["approvalPolicy"], p["approvalsReviewer"] = "on-request", "guardian_subagent"
	case ModeAsk:
		p["approvalPolicy"], p["approvalsReviewer"] = "on-request", "user"
	default:
		p["approvalPolicy"] = "never"
	}
	return p
}

// display is a command's text, given as a string or an argument list.
func display(raw []byte) string {
	var s string
	if err := jsonUnmarshal(raw, &s); err == nil {
		return s
	}
	var argv []string
	if err := jsonUnmarshal(raw, &argv); err == nil {
		return strings.Join(argv, " ")
	}
	return ""
}

// Package sdkchild is the dsh-sdk subagent provider (DH-D-SUBAGENT-7): the
// child is another dsh process serving the SDK protocol on its standard
// streams (`dsh --home <home> --profile sdk`), started through package
// external and driven with the Go SDK as its client. It is the one continuable
// external child: its session has the child's id in its own home, so a later
// run resumes it there (U-K1-4). Its approvals and questions are forwarded
// through RunRequest.Ask to the answerer of the child's tree root.
package sdkchild

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// HomeSame is the Home of a child that runs on its host's own home.
const HomeSame = "same"

// Config is one configured dsh-sdk provider.
type Config struct {
	// Name is the provider name in subagent/started; "dsh-sdk" when empty.
	Name string `json:"name,omitempty"`
	// Binary is the dsh program; the running executable when empty.
	Binary string `json:"binary,omitempty"`
	// Profile is the child's profile; "sdk" when empty.
	Profile string `json:"profile,omitempty"`
	// Home is required: HomeSame, or an absolute path.
	Home string `json:"home"`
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
	// HostHome is the host's own home, which HomeSame names.
	HostHome string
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

// Runner is the dsh-sdk provider, a subagent.Runner.
type Runner struct {
	o    Options
	home string
}

var _ subagent.Runner = (*Runner)(nil)

// New is the Runner of o.
func New(o Options) (*Runner, error) {
	c := &o.Config
	if c.Name == "" {
		c.Name = "dsh-sdk"
	}
	if c.Profile == "" {
		c.Profile = "sdk"
	}
	if c.Binary == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("sdkchild: the running executable: %w", err)
		}
		c.Binary = exe
	}
	home := c.Home
	switch {
	case home == HomeSame:
		home = o.HostHome
		if home == "" {
			return nil, errors.New("sdkchild: home is same and the host's home is unknown")
		}
	case home == "":
		return nil, errors.New("sdkchild: a home is required: same or an absolute path")
	case !filepath.IsAbs(home):
		return nil, fmt.Errorf("sdkchild: home %q is not same or an absolute path", home)
	}
	if o.Prepare == nil {
		return nil, errors.New("sdkchild: no sandbox seam to plan the child")
	}
	return &Runner{o: o, home: home}, nil
}

// Provider is the configured name.
func (r *Runner) Provider() string { return r.o.Config.Name }

// Capabilities: the child is a dsh agent, so it has them all but the
// creator's conversation.
func (r *Runner) Capabilities() subagent.Capabilities {
	return subagent.Capabilities{Continuable: true, Preset: true, ModelOptions: true, CanAsk: true}
}

// Start starts the child and hands it the task: in a new session named by
// the child's id, or, to resume, in that stored session.
func (r *Runner) Start(ctx context.Context, req subagent.RunRequest) (subagent.Running, error) {
	c := r.o.Config
	argv := []string{c.Binary, "--home", r.home, "--profile", c.Profile}
	launch, err := r.o.Prepare(ctx, req, argv)
	if err != nil {
		return nil, fmt.Errorf("sdkchild: sandbox: %w", err)
	}
	spec := subprocess.Spec{Argv: argv, Dir: req.Cwd, Launch: launch,
		Env: subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Secrets: r.o.Secrets, Entries: c.Env})}
	return external.Start(ctx, external.Options{Spec: spec, Registry: r.o.Registry,
		Config: external.Config{MaxDuration: c.MaxDuration, StopGrace: c.StopGrace}}, r.drive(req))
}

// drive runs one prompt; the run's answer is its final response.
func (r *Runner) drive(req subagent.RunRequest) external.Drive {
	return func(ctx context.Context, c external.Conn) (string, error) {
		h, err := sdk.Connect(ctx, sdk.Transport{In: c.Out, Out: input{c.In}}, sdk.Options{
			ClientInfo: protocol.Implementation{Name: "dsh-subagent", Version: "1"},
			Handlers: sdk.Handlers{
				Approval: func(ctx context.Context, a protocol.ApprovalRequest) protocol.ApprovalResult {
					return approve(ctx, req, a)
				},
				Question: func(ctx context.Context, q protocol.QuestionRequest) (protocol.QuestionResult, error) {
					return answer(ctx, req, q), nil
				},
			}})
		if err != nil {
			return "", fmt.Errorf("%w: %w", external.ErrProtocol, err)
		}
		var model *protocol.ModelRoute
		if m := req.Model; m != nil {
			model = &protocol.ModelRoute{Provider: string(m.Route), Model: m.Model}
		}
		var s *sdk.Session
		if req.Resume {
			s, err = h.Resume(ctx, string(req.Child), sdk.ResumeOptions{Model: model})
		} else {
			s, err = h.Create(ctx, sdk.CreateOptions{SessionID: string(req.Child), Cwd: req.Cwd, Model: model, AgentPreset: req.Preset})
		}
		if err != nil {
			return "", fmt.Errorf("%w: %w", external.ErrProtocol, err)
		}
		c.OnStop(func(ctx context.Context) error { return s.Cancel(ctx, sdk.CancelOptions{}) })
		res, err := s.Run(ctx, sdk.Input{Text: req.Prompt, MessageID: req.MessageID})
		if err != nil {
			return "", fmt.Errorf("%w: %w", external.ErrProtocol, err)
		}
		if e := finished(res.FinishReason); e != nil {
			return "", e
		}
		return res.FinalResponse, nil
	}
}

// finished is the settlement of a run the child reports ended for reason:
// nil for a turn that completed (or stopped at the model's end, as the ACP
// server reads it too), aborted for one stopped or abandoned before its end,
// an error for any other. The diagnostic names a known reason only, in fixed
// words (DH-ADR-SUBAGENT-9).
func finished(reason string) error {
	switch reason {
	case "completed", "stop":
		return nil
	case "aborted", "interrupted", "cleared", "paused", "discarded":
		return &external.Ended{Stop: subagent.StopAborted, Diagnostic: "stopped: the dsh child's run ended " + reason}
	case "error", "blocked", "budget", "max-tokens", "refusal":
	default:
		reason = "unknown"
	}
	return &external.Ended{Stop: subagent.StopError, Diagnostic: "the dsh child's run ended " + reason}
}

// input is the child's standard input as the SDK's transport: the lifecycle
// closes it, at the stop ladder's ask rung.
type input struct{ io.Writer }

func (input) Close() error { return nil }

// approve forwards an approval of the child; it fails closed: anything but an
// allowing answer rejects.
func approve(ctx context.Context, req subagent.RunRequest, a protocol.ApprovalRequest) protocol.ApprovalResult {
	ans, err := req.Ask(ctx, subagent.Question{Kind: human.KindApproval, Call: a.CallID,
		Payload: approval.Prompt{Tool: a.ToolName, Call: a.CallID, Origin: a.Origin, Reason: a.Reason}})
	switch {
	case err != nil:
		return protocol.ApprovalResult{Outcome: "rejected"}
	case ans.Outcome == human.OutcomeAllowedOnce || ans.Outcome == human.OutcomeAllowedSession:
		return protocol.ApprovalResult{Outcome: "allowed-once"}
	case ans.Outcome == human.OutcomeCancelled:
		return protocol.ApprovalResult{Outcome: "cancelled"}
	}
	return protocol.ApprovalResult{Outcome: "rejected"}
}

// answer forwards each question of the child in turn; one that is not
// answered dismisses them all.
func answer(ctx context.Context, req subagent.RunRequest, q protocol.QuestionRequest) protocol.QuestionResult {
	var out protocol.QuestionResult
	for _, x := range q.Questions {
		choices := make([]string, len(x.Options))
		for i, o := range x.Options {
			choices[i] = o.Label
		}
		ans, err := req.Ask(ctx, subagent.Question{Kind: human.KindQuestion, Payload: question.Prompt{Question: x.Text, Choices: choices}})
		if err != nil || ans.Outcome != human.OutcomeAnswered {
			return protocol.QuestionResult{Dismissed: true}
		}
		a := protocol.Answer{ID: x.ID, Selected: []string{}}
		for _, o := range x.Options {
			if o.Label == ans.Text {
				a.Selected = []string{o.ID}
			}
		}
		if len(a.Selected) == 0 {
			if !x.AllowCustom {
				return protocol.QuestionResult{Dismissed: true}
			}
			a.Custom = ans.Text
		}
		out.Answers = append(out.Answers, a)
	}
	return out
}

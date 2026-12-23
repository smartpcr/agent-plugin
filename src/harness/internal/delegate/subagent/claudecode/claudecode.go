// Package claudecode is the claude-code subagent provider (DH-D-SUBAGENT-8,
// DH-ADR-CLAUDEAGENTSDK-1): one run of the user's installed `claude` in print
// mode, started through package external as an owned child tree. The task is
// written to its standard input; its stream-json output is read for the one
// result message, whose text is the answer and whose usage is copied into
// subagent/settled. The run never waits for a person: the permission mode is
// fixed per provider and always passed, and every prompt is refused
// (`--permission-prompts none`).
package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/external"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/clientroute"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// Mode is Claude Code's permission mode, fixed per provider
// (DH-LIB-CLAUDEAGENTSDK-R4).
type Mode string

// The permission modes; skipping every check is only ever the operator's
// explicit ModeBypass.
const (
	ModeDontAsk     Mode = "dontAsk"
	ModeAcceptEdits Mode = "acceptEdits"
	ModeAuto        Mode = "auto"
	ModePlan        Mode = "plan"
	ModeBypass      Mode = "bypassPermissions"
)

// Floor is the oldest Claude Code the provider drives: the first with
// `--permission-prompts`.
var Floor = clientroute.Version{Major: 2, Minor: 1, Patch: 259}

var versionLine = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+) \(Claude Code\)$`)

// maxLine bounds one stream-json line.
const maxLine = 16 << 20

// Config is one configured Claude Code provider
// (UP-CFG-dsh-subagent-claude-code).
type Config struct {
	// Name is the provider name in subagent/started; "claude-code" when empty.
	Name string `json:"name,omitempty"`
	// Command is the path of the claude executable; "" finds claude on the
	// PATH of the child's environment. A batch shim is refused.
	Command string `json:"command,omitempty"`
	// Model is passed only when set.
	Model string `json:"model,omitempty"`
	// Mode is dontAsk when empty.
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

// Runner is the claude-code provider, a subagent.Runner.
type Runner struct{ o Options }

var _ subagent.Runner = (*Runner)(nil)

// New is the Runner of o.
func New(o Options) (*Runner, error) {
	c := &o.Config
	if c.Name == "" {
		c.Name = "claude-code"
	}
	if c.Mode == "" {
		c.Mode = ModeDontAsk
	}
	switch {
	case c.Mode != ModeDontAsk && c.Mode != ModeAcceptEdits && c.Mode != ModeAuto && c.Mode != ModePlan && c.Mode != ModeBypass:
		return nil, fmt.Errorf("claudecode: mode %q is not dontAsk, acceptEdits, auto, plan or bypassPermissions", c.Mode)
	case o.Prepare == nil:
		return nil, errors.New("claudecode: no sandbox seam to plan the child")
	}
	return &Runner{o: o}, nil
}

// Provider is the configured name.
func (r *Runner) Provider() string { return r.o.Config.Name }

// Capabilities: single-run, and it never asks a person.
func (r *Runner) Capabilities() subagent.Capabilities { return subagent.Capabilities{} }

// Args is the argument list after the program: a pure function of the
// configuration (DH-T-CLAUDEAGENTSDK-2). It selects no settings source: the
// user's own settings and login apply (DH-LIB-CLAUDEAGENTSDK-R8).
func (c Config) Args() []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose",
		"--permission-mode", string(c.Mode), "--permission-prompts", "none",
		"--disallowedTools", "AskUserQuestion"}
	if c.Mode == ModePlan {
		args = append(args, "--disallowedTools", "ExitPlanMode")
	}
	args = append(args, "--no-session-persistence")
	if c.Model != "" {
		args = append(args, "--model", c.Model)
	}
	return args
}

// Start refuses a blank task, finds Claude Code and checks its version, all
// before any task text is sent (DH-LIB-CLAUDEAGENTSDK-R2, -R3), then starts
// it in the child's working directory with the task on its standard input.
func (r *Runner) Start(ctx context.Context, req subagent.RunRequest) (subagent.Running, error) {
	c := r.o.Config
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("claudecode: the task is empty")
	}
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Secrets: r.o.Secrets, Entries: c.Env})
	prog, err := clientroute.Locate("claude-code", c.Command, "claude", env)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", subagent.ErrUnavailable, err)
	}
	if prog.Batch {
		return nil, fmt.Errorf("%w: claudecode: %s is a batch shim; configure the path of claude itself", subagent.ErrUnavailable, prog.Path)
	}
	if req.Cwd == "" {
		if req.Cwd, err = os.Getwd(); err != nil {
			return nil, fmt.Errorf("claudecode: the working directory: %w", err)
		}
	}
	probe := []string{prog.Path, "--version"}
	plan, err := r.o.Prepare(ctx, req, probe)
	if err != nil {
		return nil, fmt.Errorf("claudecode: sandbox: %w", err)
	}
	if _, err := clientroute.Probe(ctx, clientroute.ProbeSpec{Client: "claude-code", Program: prog, Args: probe[1:], Env: env,
		Dir: req.Cwd, Pattern: versionLine, Floor: Floor, Launch: plan}); err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %w", subagent.ErrUnavailable, err)
	}
	argv := append([]string{prog.Path}, c.Args()...)
	launch, err := r.o.Prepare(ctx, req, argv)
	if err != nil {
		return nil, fmt.Errorf("claudecode: sandbox: %w", err)
	}
	spec := subprocess.Spec{Argv: argv, Dir: req.Cwd, Env: env, Launch: launch}
	return external.Start(ctx, external.Options{Spec: spec, Registry: r.o.Registry,
		Config: external.Config{MaxDuration: c.MaxDuration, StopGrace: c.StopGrace}}, drive(req.Prompt))
}

// line is the part of a stream-json message the provider reads; unknown
// types and fields are ignored.
type line struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	// IsError is nil when is_error is missing or null; a success needs an
	// explicit false (DH-LIB-CLAUDEAGENTSDK-R5).
	IsError *bool  `json:"is_error"`
	Result  string `json:"result"`
	Usage   *struct {
		Input      int `json:"input_tokens"`
		CacheWrite int `json:"cache_creation_input_tokens"`
		CacheRead  int `json:"cache_read_input_tokens"`
		Output     int `json:"output_tokens"`
	} `json:"usage"`
	Denials []json.RawMessage `json:"permission_denials"`
}

// DeniedLine is the one fixed line added to an answer when the permission
// mode denied the child something (DH-LIB-CLAUDEAGENTSDK-R6).
const DeniedLine = "[claude-code: the permission mode denied some actions]"

// drive hands over the task and reads the stream to its end; the run is
// completed only by a success result with text, a clean end of the stream and
// exit status 0 (DH-LIB-CLAUDEAGENTSDK-R5).
func drive(prompt string) external.Drive {
	return func(ctx context.Context, c external.Conn) (string, error) {
		_, werr := io.WriteString(c.In, prompt)
		if cl, ok := c.In.(io.Closer); ok {
			_ = cl.Close()
		}
		if werr != nil {
			return "", fmt.Errorf("claudecode: writing the task: %w", werr)
		}
		var res *line
		rd := jsonrpc.NewReader(c.Out, maxLine)
		for {
			raw, err := rd.ReadLine()
			if len(raw) > 0 {
				var m line
				if json.Unmarshal(raw, &m) != nil {
					return "", fmt.Errorf("%w: a line is not one JSON object (invalid-result)", external.ErrProtocol)
				}
				if res != nil {
					return "", fmt.Errorf("%w: a line after the result (invalid-result)", external.ErrProtocol)
				}
				if m.Type == "result" {
					res = &m
					if u := m.Usage; u != nil {
						c.Usage(vocab.Usage{Input: u.Input, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, Output: u.Output,
							Total: u.Input + u.CacheRead + u.CacheWrite + u.Output})
					}
				}
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return "", fmt.Errorf("%w: reading the stream: %w (invalid-result)", external.ErrProtocol, err)
			}
		}
		switch {
		case res == nil:
			return "", fmt.Errorf("%w: the stream ended with no result (invalid-result)", external.ErrProtocol)
		case res.Subtype != "success":
			return "", &external.Ended{Stop: subagent.StopError, Diagnostic: "claude-code: the task failed (" + failureCategory(res.Subtype) + ")"}
		case res.IsError == nil:
			return "", &external.Ended{Stop: subagent.StopError, Diagnostic: "claude-code: the success result does not say is_error false (invalid-result)"}
		case *res.IsError:
			return "", &external.Ended{Stop: subagent.StopError, Diagnostic: "claude-code: the task failed (product-error)"}
		case strings.TrimSpace(res.Result) == "":
			return "", &external.Ended{Stop: subagent.StopError, Diagnostic: "claude-code: the result has no text (invalid-result)"}
		}
		if code, err := c.Exit(ctx); err != nil {
			return "", err
		} else if code != 0 {
			return "", fmt.Errorf("claudecode: the process exited with status %d after its result", code)
		}
		out := res.Result
		if len(res.Denials) > 0 {
			out += "\n\n" + DeniedLine
		}
		return out, nil
	}
}

// failureCategory classifies an unsuccessful result subtype into limit,
// product-error or unknown (DH-LIB-CLAUDEAGENTSDK-R5); a subtype not named
// here, a missing one included, is unknown.
func failureCategory(subtype string) string {
	switch subtype {
	case "error_max_turns", "error_max_budget_usd", "error_max_structured_output_retries":
		return "limit"
	case "error_during_execution":
		return "product-error"
	}
	return "unknown"
}

// Package tools is shellexec.tools (C40, DH-D-EXEC-9, docs/harness/areas/
// execution.md sec. 6.2 "Tools"): the one-shot bash and pwsh tools. Each call
// builds a shellexec.Request from named arguments only -- command, timeout,
// description and the two escalation arguments sandbox_permissions and
// justification; the model can set neither stdin nor the environment, and
// strict decoding refuses any other argument before anything starts. The
// session's sandbox policy (C33) and working directory (C31) are resolved per
// call; a call that sets sandbox_permissions asks Resolver.Escalate
// (DH-D-SANDBOX-1, A17) for a one-call wider policy instead, and runs under it
// only if a person approves. The command runs through the dialect's executor (C39), and the result
// is a structured value whose fields output cannot forge: outcome, exit code,
// stop cause, each stream's tail, size, truncation and spill reference, and the
// confinement the launch plan was confirmed under.
//
// Both tools are always declared; a call whose dialect has no mounted executor
// fails with shellexec/not-found. Background runs and promotion on timeout
// need the job registry (DH-D-JOBS-1), which is not mounted in M2: a command
// runs in the foreground and its timeout ends it.
//
// persistent.go is shellexec.tools-persistent (C115, DH-D-EXEC-10): the
// persistent bash or pwsh tool, a terminal session per agent kept between its
// calls, which run one at a time in arrival order.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Name is the component's catalogue name.
const Name = "shellexec.tools"

// The model-facing tool names.
const (
	BashName = "bash"
	PwshName = "pwsh"
)

// OneShotConfig configures the one-shot tools. It has no fields: each
// stream's tail is bounded by its executor's Limits.TailBytes, the ring its
// collector keeps and past which it spills, and the tool cuts nothing the
// collector kept (stream), so a truncated tail is one the collector spilled
// whole when a spill store is mounted (shellexec.Options.Spill); without one,
// or when the spill fails, the result says so in spill_error or by having no
// spill (bash.Config.TailBytes, pwsh.Config.TailBytes).
type OneShotConfig struct{}

// Deps are what the tools run with.
type Deps struct {
	// Shells are the mounted executors by dialect (shellexec.Key); required.
	Shells *shellexec.Registry
	// Resolver resolves each call's sandbox policy (C33); required.
	Resolver sandbox.Resolver
	// Workdir supplies the session's working directory, the command's
	// directory; nil runs in the host's.
	Workdir workdir.Lookup
}

// In is the input of bash and pwsh: named arguments only.
type In struct {
	// Command is the shell text to run.
	Command string `json:"command" dsh:"required" jsonschema:"the command to run"`
	// Timeout is the run's budget in milliseconds; 0 is the shell's default
	// and a value above its cap is cut to the cap.
	Timeout int64 `json:"timeout,omitempty" dsh:"min=0" jsonschema:"optional timeout in milliseconds"`
	// Description says in a few words what the command does.
	Description string `json:"description,omitempty" jsonschema:"what the command does, in 5 to 10 words"`
	// SandboxPermissions asks for this one call to run under a wider sandbox
	// mode (sandbox.EscalationRequest.Permissions); "" runs under the session's
	// policy.
	SandboxPermissions string `json:"sandbox_permissions,omitempty" dsh:"enum=workspace-write|danger-full-access" jsonschema:"only when the sandbox denied this exact call: the wider mode to retry it under once; a person decides"`
	// Justification tells the approver why the wider mode is needed; required
	// with SandboxPermissions and unused without it.
	Justification string `json:"justification,omitempty" jsonschema:"with sandbox_permissions: why this call needs the wider mode"`
}

// Result is the structured outcome of one command.
type Result struct {
	// Shell and Edition are the dialect and the program's build.
	Shell   string `json:"shell"`
	Edition string `json:"edition,omitempty"`
	// Command and Description are as run.
	Command     string `json:"command"`
	Description string `json:"description,omitempty"`
	// Cwd is the directory the command ran in; "" is the host's.
	Cwd string `json:"cwd,omitempty"`
	// Outcome is exited, timed-out or cancelled.
	Outcome string `json:"outcome"`
	// ExitCode is the shell's status, -1 when it did not exit by itself.
	ExitCode int `json:"exit_code"`
	// Stop is why a timed-out or cancelled command was stopped.
	Stop *Stop `json:"stop,omitempty"`
	// TimeoutMs is the resolved budget; DurationMs how long the run took.
	TimeoutMs  int64 `json:"timeout_ms"`
	DurationMs int64 `json:"duration_ms"`
	// Stdout and Stderr are the streams.
	Stdout Stream `json:"stdout"`
	Stderr Stream `json:"stderr"`
	// Confinement is what the launch plan was confirmed under.
	Confinement Confinement `json:"confinement"`
	// Owner is the tree owner that held the command's tree; the model's text
	// names its kind on the line after the confinement's (ModelText).
	Owner ResultOwner `json:"owner"`
	// Limits is what that owner did with the configured resource caps.
	Limits ResultLimits `json:"limits"`
	// Error is a failure after the command ran (stopping what it left running,
	// removing its private directory).
	Error string `json:"error,omitempty"`
}

// ModelText is the model-facing text of r (htools.ModelTexter): its compact
// JSON, then one line each for the confinement state, the tree owner and the
// limits state, in that order:
//
//	{...}
//	confinement: <state>
//	owner: <kind>
//	limits: <state>
//
// The JSON is the first value of the text, so a reader decoding one JSON value
// from it gets every field.
func (r Result) ModelText() (string, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s\nconfinement: %s\nowner: %s\nlimits: %s", raw, r.Confinement.State, r.Owner.Kind, r.Limits.State), nil
}

// ResultOwner is the tree owner, by the area's names (OwnerKind).
type ResultOwner struct {
	// Kind is job-object, cgroup or process-group.
	Kind string `json:"kind"`
	// Exact is true when every descendant was guaranteed in the owner (job
	// object, control group), false on the best-effort process group.
	Exact bool `json:"exact"`
	// Fallback says why a stronger owner was not used; empty on the first rung.
	Fallback string `json:"fallback,omitempty"`
}

// ResultLimits is the outcome of the configured resource caps.
type ResultLimits struct {
	// State is none, enforced, partial or unavailable.
	State string `json:"state"`
	// Detail names what was applied and why anything was not.
	Detail string `json:"detail,omitempty"`
	// MemoryBytes and Processes are the caps asked for, echoed; 0 is none.
	MemoryBytes int64 `json:"memoryBytes"`
	Processes   int   `json:"processes"`
}

// The owner kinds the result names (execution.md sec. 2, settled
// exec-owner-vocabulary).
const (
	OwnerJobObject    = "job-object"
	OwnerCgroup       = "cgroup"
	OwnerProcessGroup = "process-group"
)

// OwnerKind is the result's name of a subprocess owner kind: control-group is
// cgroup; job-object and process-group keep their names, and any other kind
// is reported as it is.
func OwnerKind(k subprocess.OwnerKind) string {
	switch k {
	case subprocess.JobObject:
		return OwnerJobObject
	case subprocess.ControlGroup:
		return OwnerCgroup
	case subprocess.ProcessGroup:
		return OwnerProcessGroup
	}
	return string(k)
}

// Stop is a stopped command's cause and budget.
type Stop struct {
	// Reason is timeout or cancelled.
	Reason   string `json:"reason"`
	BudgetMs int64  `json:"budget_ms"`
	Cause    string `json:"cause,omitempty"`
}

// Stream is one output stream.
type Stream struct {
	// Tail is the end of the stream, at most the executor's Limits.TailBytes.
	Tail string `json:"tail"`
	// Bytes is the size of the whole stream.
	Bytes int64 `json:"bytes"`
	// Truncated says Tail does not hold the whole stream.
	Truncated bool `json:"truncated,omitempty"`
	// Replaced says the stream held bytes that are not UTF-8, shown as U+FFFD,
	// or as "?" where U+FFFD would not fit the bound; the spill, when there is
	// one, holds the bytes as written.
	Replaced bool `json:"replaced,omitempty"`
	// Spill is the saved whole stream, when it did not fit.
	Spill *SpillRef `json:"spill,omitempty"`
	// SpillError says why the whole stream was not saved.
	SpillError string `json:"spill_error,omitempty"`
}

// SpillRef names a saved stream (storage/spill).
type SpillRef struct {
	ID    string `json:"id"`
	Bytes int64  `json:"bytes"`
}

// Confinement is the policy mode and the confinement the host confirmed.
type Confinement struct {
	Mode    string   `json:"mode"`
	State   string   `json:"state"`
	Backend string   `json:"backend"`
	Missing []string `json:"missing,omitempty"`
	// Denied is the typed denial report (DH-D-SANDBOX-7): `<effect>-denied` for
	// each promised effect the sandbox governs, e.g. network-denied when no
	// connection but the tool endpoint's leaves the command.
	Denied  []string `json:"denied,omitempty"`
	Exposed []string `json:"exposed,omitempty"`
}

// The stop reasons.
const (
	StopTimeout   = "timeout"
	StopCancelled = "cancelled"
)

// shell is one tool: its dialect over the shared dependencies.
type shell struct {
	name    string
	dialect shellexec.Dialect
	deps    Deps
	cfg     OneShotConfig
}

// Declarations are the bash and pwsh tools over deps.
func Declarations(deps Deps, cfg OneShotConfig) ([]*htools.Declaration, error) {
	if deps.Shells == nil {
		return nil, errors.New("shellexec.tools: the shell registry is required")
	}
	if deps.Resolver == nil {
		return nil, errors.New("shellexec.tools: the policy resolver is required")
	}
	ds := []*htools.Declaration{
		(&shell{name: BashName, dialect: shellexec.Bash, deps: deps, cfg: cfg}).declare(),
		(&shell{name: PwshName, dialect: shellexec.Pwsh, deps: deps, cfg: cfg}).declare(),
	}
	for _, d := range ds {
		if err := d.Err(); err != nil {
			return nil, err
		}
	}
	return ds, nil
}

// Mount registers the tools in svc for ctx's scope.
func Mount(ctx *cordis.Context, svc htools.Service, deps Deps, cfg OneShotConfig) (*cordis.EffectHandle, error) {
	ds, err := Declarations(deps, cfg)
	if err != nil {
		return nil, err
	}
	return svc.RegisterSet(ctx, ds)
}

// Component is shellexec.tools: it injects the shell registry, the policy
// resolver, the working directory and the tool registry.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg OneShotConfig) error {
	shells, err := shellexec.Key.Get(ctx)
	if err != nil {
		return err
	}
	resolver, err := sandbox.ResolverKey.Get(ctx)
	if err != nil {
		return err
	}
	wd, err := workdir.Key.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = Mount(ctx, svc, Deps{Shells: shells, Resolver: resolver, Workdir: wd}, cfg)
	return err
}, cordis.WithInject(shellexec.Key.Name(), sandbox.ResolverKey.Name(), workdir.Key.Name(), htools.Key.Name()))

// Item is the shellexec.tools catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[OneShotConfig]()}
}

// limits are the budgets of the mounted executor, else the defaults.
func (s *shell) limits() (shellexec.Limits, *shellexec.Executor) {
	if e, err := s.deps.Shells.Get(s.dialect); err == nil {
		return e.Limits(), e
	}
	return shellexec.Limits{}.WithDefaults(), nil
}

func (s *shell) declare() *htools.Declaration {
	lim, e := s.limits()
	// The command's own timeout and stop ladder end it before the pipeline's
	// budget does, so the structured result, not tools/timeout, reports it.
	ladder := lim.Grace + lim.Drain + 2*time.Second
	return htools.Define(htools.Spec[In, Result]{
		Name:            s.name,
		Description:     s.description(lim, e),
		Run:             s.run,
		Timeout:         lim.MaxTimeout + ladder + 3*time.Second,
		Grace:           min(ladder, htools.MaxGrace),
		BoundsOwnOutput: true,
		Effects:         []htools.Effect{htools.EffectFiles, htools.EffectProcess, htools.EffectNetwork},
		HostsScripts:    htools.HostsCall,
	})
}

func (s *shell) description(lim shellexec.Limits, e *shellexec.Executor) string {
	var b strings.Builder
	what := map[shellexec.Dialect]string{shellexec.Bash: "a bash", shellexec.Pwsh: "a PowerShell"}[s.dialect]
	fmt.Fprintf(&b, "Run %s command once, in the session's working directory, under the session's sandbox policy.", what)
	if e != nil {
		p := e.Program()
		fmt.Fprintf(&b, " Shell: %s (%s).", p.Path, p.Edition)
	}
	fmt.Fprintf(&b, " Nothing carries between calls: the directory and the environment are rebuilt each time, and the command reads no input."+
		" timeout is in milliseconds: default %d, at most %d.", lim.Timeout.Milliseconds(), lim.MaxTimeout.Milliseconds())
	b.WriteString(" The result is JSON (outcome, exit_code, stop, the tail of stdout and stderr with a spill id when cut, the confinement, the process-tree owner and the state of its resource limits), followed by the lines confinement: <state>, owner: <kind> and limits: <state>.")
	b.WriteString(" If the sandbox denied a command you need, retry it once with sandbox_permissions set to a wider mode and a justification; a person decides, and only that call is widened.")
	return b.String()
}

func (s *shell) run(ctx context.Context, in In, run htools.Run) (Result, error) {
	e, err := s.deps.Shells.Get(s.dialect)
	if err != nil {
		return Result{}, err
	}
	sess := run.Agent.Session
	if sess == "" {
		return Result{}, herr.New(sandbox.CodeUnavailable, "a shell command needs a session")
	}
	pol, err := s.policy(ctx, in, run)
	if err != nil {
		return Result{}, err
	}
	if err := pol.Validate(); err != nil {
		return Result{}, err
	}
	var dir string
	if s.deps.Workdir != nil {
		a, err := s.deps.Workdir.Access(sess)
		if err != nil {
			return Result{}, err
		}
		if dir, err = a.Path(); err != nil {
			return Result{}, err
		}
	}
	// The script environment (DSH_TOOL_ENDPOINT, DSH_TOOL_TOKEN) exists only when
	// a mounted program.mode names this shell for a root call; otherwise the
	// command runs without it and `dsh tool` exits 4.
	scriptEnv, _ := run.ScriptEnv()
	if len(scriptEnv) > 0 {
		scriptEnv = withSelfOnPath(scriptEnv)
		// The confined command reaches the endpoint only if its backend admits
		// the endpoint's directory (DH-D-SANDBOX-7).
		if d := run.ScriptDir(); d != "" {
			if pol, err = pol.WithEndpoint(d); err != nil {
				return Result{}, err
			}
		}
	}
	var mask []string
	var revoke func(context.Context) error
	for _, kv := range scriptEnv {
		if v, ok := strings.CutPrefix(kv, htools.EnvToken+"="); ok {
			mask = append(mask, v)
			revoke = func(context.Context) error { run.RevokeScriptEnv(); return nil }
		}
	}
	x, err := e.Start(ctx, shellexec.Request{
		Shell:       s.dialect,
		Command:     in.Command,
		Env:         scriptEnv,
		Mask:        mask,
		Revoke:      revoke,
		Dir:         dir,
		Timeout:     budget(in.Timeout, e.Limits()),
		Description: in.Description,
		Policy:      pol,
		Owner:       string(sess),
	})
	if err != nil {
		return Result{}, err
	}
	o, err := x.Wait(ctx)
	if err != nil {
		// The call's context ended: Start's watch stops the command; wait for
		// its stop ladder so nothing it started outlives the call.
		lim := e.Limits()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lim.Grace+lim.Drain+time.Second)
		defer cancel()
		if o, err = x.Stop(sctx, context.Cause(ctx)); err != nil {
			return Result{}, err
		}
	}
	if o.Kind == shellexec.Failed {
		return Result{}, o.Err
	}
	return s.result(x.Request(), x.Program(), pol, o, e.Limits().TailBytes), nil
}

// withSelfOnPath adds to a hosting command's script environment a PATH whose
// first entry is the running dsh binary's directory, so the script's `dsh
// tool` runs this dsh even where dsh is not otherwise on PATH (DH-D-TOOLS-4,
// DH-D-EXEC-4). It is an entry like the others, so the environment builder
// still drops any secret name; when the executable cannot be found, env is
// returned unchanged.
func withSelfOnPath(env []string) []string {
	exe, err := os.Executable()
	if err != nil {
		return env
	}
	path := filepath.Dir(exe)
	if host := os.Getenv("PATH"); host != "" {
		path += string(os.PathListSeparator) + host
	}
	return append(slices.Clone(env), "PATH="+path)
}

// policy is the call's sandbox policy: the session's, or, when the call sets
// sandbox_permissions, the one-call wider policy Escalate returns once
// approved. A refused escalation fails the call before anything starts.
func (s *shell) policy(ctx context.Context, in In, run htools.Run) (sandbox.Policy, error) {
	sess := run.Agent.Session
	if strings.TrimSpace(in.SandboxPermissions) == "" {
		return s.deps.Resolver.Resolve(ctx, sandbox.Request{Session: sess})
	}
	return s.deps.Resolver.Escalate(ctx, sandbox.EscalationRequest{
		Session:       sess,
		Permissions:   in.SandboxPermissions,
		Justification: in.Justification,
		Tool:          s.name,
		Call:          run.CallID,
	})
}

// budget is the timeout argument as a duration, cut to lim.MaxTimeout before
// converting so a large value cannot overflow into a short or negative one.
// 0 is the shell's default; a negative value stays negative for Resolve to
// refuse.
func budget(ms int64, lim shellexec.Limits) time.Duration {
	switch {
	case ms < 0:
		return -1
	case ms > lim.MaxTimeout.Milliseconds():
		return lim.MaxTimeout
	}
	return time.Duration(ms) * time.Millisecond
}

// result is the structured form of a run that started.
func (s *shell) result(req shellexec.Request, prog shellexec.Program, pol sandbox.Policy, o shellexec.Outcome, tail int) Result {
	r := Result{
		Shell:       string(req.Shell),
		Edition:     prog.Edition,
		Command:     req.Command,
		Description: req.Description,
		Cwd:         req.Dir,
		Outcome:     string(o.Kind),
		ExitCode:    o.ExitCode,
		TimeoutMs:   o.Timeout.Milliseconds(),
		DurationMs:  o.Duration.Milliseconds(),
		Stdout:      stream(o.Stdout, tail),
		Stderr:      stream(o.Stderr, tail),
		Confinement: confinement(pol, o.Confinement),
		Owner:       ResultOwner{Kind: OwnerKind(o.Owner.Kind), Exact: o.Owner.Exact, Fallback: o.Owner.Fallback},
		Limits: ResultLimits{
			State:       string(o.Limits.State),
			Detail:      o.Limits.Detail,
			MemoryBytes: o.Resources.MemoryBytes,
			Processes:   o.Resources.Processes,
		},
		Error: errText(o.Err),
	}
	switch o.Kind {
	case shellexec.TimedOut:
		r.Stop = &Stop{Reason: StopTimeout, BudgetMs: o.Timeout.Milliseconds(), Cause: errText(o.Cause)}
	case shellexec.Cancelled:
		r.Stop = &Stop{Reason: StopCancelled, BudgetMs: o.Timeout.Milliseconds(), Cause: errText(o.Cause)}
	}
	return r
}

// stream is c's tail as valid text, never longer than limit bytes and never
// cut shorter than the collector cut it. limit is the collector's ring, so the
// tail is already within it; invalid bytes are replaced by U+FFFD when the
// result still fits, else by "?" (one byte per run of invalid bytes, so the
// text cannot grow). Truncated is then exactly the collector's truncation,
// and a truncated tail is one the collector spilled whole when a spill store
// is mounted. Only a tail longer than limit, which a ring of that size cannot
// give, is cut here, on a whole character.
func stream(c subprocess.Collected, limit int) Stream {
	raw, cut := c.Tail, false
	if len(raw) > limit {
		i := len(raw) - limit
		for i < len(raw) && !utf8.RuneStart(raw[i]) {
			i++
		}
		raw, cut = raw[i:], true
	}
	tail, replaced := string(raw), !utf8.Valid(raw)
	if replaced {
		if tail = strings.ToValidUTF8(string(raw), "\uFFFD"); len(tail) > limit {
			tail = strings.ToValidUTF8(string(raw), "?")
		}
	}
	st := Stream{
		Tail:       tail,
		Bytes:      c.Written,
		Truncated:  c.Truncated || cut,
		Replaced:   replaced,
		SpillError: errText(c.SpillErr),
	}
	if c.Spill != nil {
		st.Spill = &SpillRef{ID: c.Spill.Path, Bytes: c.Spill.Bytes}
	}
	return st
}

func confinement(pol sandbox.Policy, c sandbox.Confinement) Confinement {
	out := Confinement{Mode: string(pol.Mode()), State: string(c.State), Backend: string(c.Backend)}
	for _, m := range c.Missing {
		out.Missing = append(out.Missing, string(m))
	}
	for _, m := range c.Denied {
		out.Denied = append(out.Denied, string(m)+"-denied")
	}
	for _, m := range c.Exposed {
		out.Exposed = append(out.Exposed, string(m))
	}
	return out
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

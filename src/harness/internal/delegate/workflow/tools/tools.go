// Package tools is workflow.tools (ptc-workflow.md sec. 6.2): the `workflow`
// tool, which starts one foreground run on workflow.Service and returns one
// bounded result when it settles. It hosts scripts for its own call: the run's
// script receives the call's script environment, and the token is revoked on
// every way the run ends and when the call leaves execution (INV-11). Where a
// jobs registry is mounted it also has the background form (DH-D-PTC-6,
// background.go): the call's token is handed to a registered job.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow/engine"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// Name is the component's catalogue name.
const Name = "workflow.tools"

// ToolName is the default name of the tool.
const ToolName = "workflow"

// DefaultMaxResultBytes bounds the standard output the result carries.
const DefaultMaxResultBytes = 50_000

// Config is workflow/tools.Config. The background form (DH-D-PTC-6) is offered
// when a jobs registry is mounted, not by configuration.
type Config struct {
	ToolName       string `json:"toolName,omitempty"`
	MaxResultBytes int    `json:"maxResultBytes,omitempty" dsh:"min=0"`
}

// WithDefaults is c with every zero field set.
func (c Config) WithDefaults() Config {
	if c.ToolName == "" {
		c.ToolName = ToolName
	}
	if c.MaxResultBytes <= 0 {
		c.MaxResultBytes = DefaultMaxResultBytes
	}
	return c
}

// MetaIn is the meta argument. Phases is raw JSON because a declared schema
// holds no list type; the body decodes it, and the engine lists every
// violation as workflow/invalid-meta.
type MetaIn struct {
	Name        string          `json:"name,omitempty" jsonschema:"the workflow's name, at most 64 bytes"`
	Description string          `json:"description,omitempty" jsonschema:"what the workflow does"`
	WhenToUse   string          `json:"whenToUse,omitempty" jsonschema:"when to use it again"`
	Phases      json.RawMessage `json:"phases,omitempty" jsonschema:"a list of phases, each {\"title\": text, \"detail\": optional text}"`
}

// In is the tool's arguments. Nothing is required by the schema: a missing
// meta field is workflow/invalid-meta and an empty script
// workflow/invalid-script, as the engine reports them.
type In struct {
	Meta        MetaIn          `json:"meta" jsonschema:"what the workflow is: name, description, optional whenToUse and phases"`
	Script      string          `json:"script" jsonschema:"the orchestration script's text"`
	Interpreter string          `json:"interpreter,omitempty" jsonschema:"the interpreter that runs the script; default the first one the description lists"`
	Args        json.RawMessage `json:"args,omitempty" jsonschema:"any JSON value; the script reads it from the file DSH_WORKFLOW_ARGS names"`
	// TimeoutMinutes and MaxAgents may only lower the configured values.
	TimeoutMinutes int `json:"timeoutMinutes,omitempty" dsh:"min=0" jsonschema:"the run's budget in minutes; may only lower the configured maximum"`
	MaxAgents      int `json:"maxAgents,omitempty" dsh:"min=0" jsonschema:"the most subagents the run may start; may only lower the configured cap"`
}

// Result is the structured result of a run that completed, or of a background
// run that started (JobID set, Stop "running").
type Result struct {
	JobID         string           `json:"jobId,omitempty"`
	RunID         workflow.RunID   `json:"runId"`
	Stop          string           `json:"stop"`
	ExitCode      int              `json:"exitCode"`
	AgentsStarted int              `json:"agentsStarted"`
	Members       map[string]int   `json:"members,omitempty"`
	Value         json.RawMessage  `json:"value,omitempty"`
	Cleanup       workflow.Cleanup `json:"cleanup"`
	Sandbox       workflow.Sandbox `json:"sandbox"`
	Truncated     bool             `json:"truncated,omitempty"`
	Total         int64            `json:"total"`
	text          string
}

// ModelText is the text the model reads.
func (r Result) ModelText() (string, error) { return r.text, nil }

// Deps are what the tool runs with; Workdir may be nil. Jobs, when set, is the
// registry the background form (DH-D-PTC-6) registers its runs in: only then
// does the tool declare the job form and offer run_in_background.
type Deps struct {
	Engine workflow.Service
	// Log is the live session a run's events go to.
	Log      func(session.ID) (workflow.Log, bool)
	Resolver sandbox.Resolver
	Workdir  workdir.Lookup
	Jobs     jobs.Registry
}

type tool struct {
	deps Deps
	cfg  Config
	eng  engine.Config
}

// Declare is the `workflow` tool.
func Declare(deps Deps, cfg Config) *htools.Declaration {
	t := &tool{deps: deps, cfg: cfg.WithDefaults(), eng: engine.Config{}.WithDefaults()}
	if c, ok := deps.Engine.(interface{ Config() engine.Config }); ok {
		t.eng = c.Config()
	}
	// The engine's budget and stop ladder end the run before the pipeline's
	// budget does, so the result, not tools/timeout, reports it.
	ladder := t.eng.Grace + t.eng.SettleTimeout + 5*time.Second
	if deps.Jobs != nil {
		return htools.Define(htools.Spec[BackgroundIn, Result]{
			Name:            t.cfg.ToolName,
			Description:     t.description() + backgroundDescription,
			Run:             t.runEither,
			Timeout:         t.eng.MaxRuntime + ladder,
			Grace:           min(ladder, htools.MaxGrace),
			BoundsOwnOutput: true,
			Effects:         []htools.Effect{htools.EffectFiles, htools.EffectProcess, htools.EffectNetwork},
			HostsScripts:    htools.HostsJob,
		})
	}
	return htools.Define(htools.Spec[In, Result]{
		Name:            t.cfg.ToolName,
		Description:     t.description(),
		Run:             t.run,
		Timeout:         t.eng.MaxRuntime + ladder,
		Grace:           min(ladder, htools.MaxGrace),
		BoundsOwnOutput: true,
		Effects:         []htools.Effect{htools.EffectFiles, htools.EffectProcess, htools.EffectNetwork},
		HostsScripts:    htools.HostsCall,
	})
}

func (t *tool) description() string {
	var in []string
	if i, ok := t.deps.Engine.(interface{ Interpreters() []string }); ok {
		in = i.Interpreters()
	}
	names := "none resolved on this machine"
	if len(in) > 0 {
		names = strings.Join(in, ", ")
	}
	return fmt.Sprintf("Run an orchestration script once, in the foreground, under the session's sandbox policy, and wait for it."+
		" Interpreters: %s. The script calls tools with `dsh tool call <name> <json>`; it reads its args from the JSON file"+
		" $%s names, and $%s is the run id. Standard output is the result (the first %d bytes; when it is exactly one JSON"+
		" document it is also returned as value); standard error is narration. The run's budget is %d minutes by default,"+
		" at most %d; a script that exits non-zero, times out or is stopped fails the call. Where delegation is on,"+
		" `dsh tool call %s {\"prompt\": ...}` starts a subagent member and returns its answer; at most $%s members run at once.",
		names, engine.EnvArgs, engine.EnvRun, t.cfg.MaxResultBytes,
		int(t.eng.DefaultRuntime.Minutes()), int(t.eng.MaxRuntime.Minutes()), AgentToolName, engine.EnvMaxParallel)
}

func (t *tool) run(ctx context.Context, in In, run htools.Run) (Result, error) {
	// Whatever happens below, the call's token dies with the call.
	defer run.RevokeScriptEnv()
	req, err := t.prepare(ctx, in, run)
	if err != nil {
		return Result{}, err
	}
	if req.ScriptEnv, err = run.ScriptEnv(); err != nil {
		return Result{}, fail(workflow.CodeUnavailable, "no script environment: "+err.Error())
	}
	req.Revoke = run.RevokeScriptEnv
	r, err := t.deps.Engine.Start(ctx, req)
	if err != nil {
		return Result{}, asFail(err)
	}
	// The engine watches ctx: the call's end stops the run, and Done follows
	// its stop ladder and workflow/run-end.
	<-r.Done()
	return t.result(req.Meta, r.Info().ID, r.Result())
}

// prepare is the request of a run of in, its script environment and revoke
// left to the caller: the hosting session, its launch policy with the
// endpoint's directory admitted, the working directory and the decoded meta.
func (t *tool) prepare(ctx context.Context, in In, run htools.Run) (workflow.Request, error) {
	sess := run.Agent.Session
	if sess == "" || t.deps.Engine == nil || t.deps.Log == nil || t.deps.Resolver == nil {
		return workflow.Request{}, fail(workflow.CodeUnavailable, "a workflow needs a session, the engine and the sandbox policy")
	}
	log, ok := t.deps.Log(sess)
	if !ok {
		return workflow.Request{}, fail(workflow.CodeUnavailable, fmt.Sprintf("session %s is not live here", sess))
	}
	pol, err := t.deps.Resolver.Resolve(ctx, sandbox.Request{Session: sess})
	if err == nil {
		err = pol.Validate()
	}
	if err != nil {
		return workflow.Request{}, fail(workflow.CodeUnavailable, "no launch policy: "+err.Error())
	}
	var dir string
	if t.deps.Workdir != nil {
		a, err := t.deps.Workdir.Access(sess)
		if err == nil {
			dir, err = a.Path()
		}
		if err != nil {
			return workflow.Request{}, fail(workflow.CodeUnavailable, "the working directory: "+err.Error())
		}
	}
	// The confined script reaches the endpoint only if its backend admits the
	// endpoint's directory (DH-D-SANDBOX-7).
	if d := run.ScriptDir(); d != "" {
		if pol, err = pol.WithEndpoint(d); err != nil {
			return workflow.Request{}, fail(workflow.CodeUnavailable, err.Error())
		}
	}
	meta := workflow.Meta{Name: in.Meta.Name, Description: in.Meta.Description, WhenToUse: in.Meta.WhenToUse}
	if len(in.Meta.Phases) > 0 && string(in.Meta.Phases) != "null" {
		if err := json.Unmarshal(in.Meta.Phases, &meta.Phases); err != nil {
			return workflow.Request{}, fail(workflow.CodeInvalidMeta, "meta.phases is not a list of {title, detail}: "+err.Error())
		}
	}
	return workflow.Request{
		Owner: run.Agent, Hosting: run.CallID, Meta: meta,
		Script: workflow.Script{Text: in.Script, Interpreter: in.Interpreter},
		Args:   in.Args, Budget: time.Duration(in.TimeoutMinutes) * time.Minute, MaxAgents: in.MaxAgents,
		Dir: dir, Env: baseEnv(), Policy: pol, Log: log,
	}, nil
}

// baseEnv is the scrubbed host environment with the running dsh first on PATH,
// so the script's `dsh tool` is this dsh (DH-D-TOOLS-4).
func baseEnv() []string {
	var entries []string
	if exe, err := os.Executable(); err == nil {
		path := filepath.Dir(exe)
		if host := os.Getenv("PATH"); host != "" {
			path += string(os.PathListSeparator) + host
		}
		entries = append(entries, "PATH="+path)
	}
	return subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: entries})
}

// result is the bounded result of a settled run; any ending but completed is
// a failure with the run's code, its cause and the tail of its narration.
func (t *tool) result(m workflow.Meta, id workflow.RunID, res workflow.Result) (Result, error) {
	out, cut := res.Stdout, res.Truncated
	if len(out) > t.cfg.MaxResultBytes {
		out, cut = out[:t.cfg.MaxResultBytes], true
	}
	// A run whose end is not durable is not reported as completed: a resumed
	// session would close it as interrupted.
	if res.RecordError != "" && res.Stop == workflow.StopCompleted {
		return Result{}, fail(workflow.CodeRecordFailed, fmt.Sprintf("workflow %q completed (run %s) but its end was not recorded: %s", m.Name, id, res.RecordError))
	}
	if res.Stop != workflow.StopCompleted {
		var b strings.Builder
		fmt.Fprintf(&b, "workflow %q %s (run %s, exit %d, %d agents, cleanup %s)", m.Name, res.Stop, id, res.ExitCode, res.AgentsStarted, res.Cleanup.State)
		if res.Cause != "" {
			fmt.Fprintf(&b, ": %s", res.Cause)
		}
		if res.RecordError != "" {
			fmt.Fprintf(&b, "\nIts end was not recorded: %s", res.RecordError)
		}
		if len(res.StderrTail) > 0 {
			fmt.Fprintf(&b, "\nNarration (last %d lines):\n%s", len(res.StderrTail), strings.Join(res.StderrTail, "\n"))
		}
		if len(out) > 0 {
			fmt.Fprintf(&b, "\nOutput:\n%s", out)
		}
		code := res.Code
		if code == "" {
			code = workflow.CodeFailed
		}
		return Result{}, fail(code, b.String())
	}
	r := Result{RunID: id, Stop: string(res.Stop), ExitCode: res.ExitCode, AgentsStarted: res.AgentsStarted,
		Cleanup: res.Cleanup, Sandbox: res.Sandbox, Truncated: cut, Total: res.Total}
	for _, mb := range res.Members {
		if r.Members == nil {
			r.Members = map[string]int{}
		}
		o := mb.Outcome
		if o == "" {
			o = "running"
		}
		r.Members[o]++
	}
	// Value is the same bounded output the text shows, so it exists only when
	// nothing was cut.
	if doc := strings.TrimSpace(string(out)); !cut && doc != "" && json.Valid([]byte(doc)) {
		r.Value = json.RawMessage(doc)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "workflow %q completed (%d agents).\nResult:\n%s", m.Name, res.AgentsStarted, out)
	if cut {
		fmt.Fprintf(&b, "\n[output cut: %d of %d bytes shown]", len(out), res.Total)
	}
	r.text = b.String()
	return r, nil
}

// fail is a body error the pipeline reports with code c.
func fail(c workflow.Code, msg string) error {
	return &htools.Error{Code: htools.Code(c), Msg: msg}
}

// Component is workflow.tools: it registers the tool and lets its root calls
// mint a script token.
var Component = cordis.Define(Name, func(ctx *cordis.Context, cfg Config) error {
	eng, err := workflow.Key.Get(ctx)
	if err != nil {
		return err
	}
	sessions, err := session.Key.Get(ctx)
	if err != nil {
		return err
	}
	resolver, err := sandbox.ResolverKey.Get(ctx)
	if err != nil {
		return err
	}
	svc, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	deps := Deps{Engine: eng, Resolver: resolver, Log: func(id session.ID) (workflow.Log, bool) {
		s, ok := sessions.Get(id)
		if !ok {
			return nil, false
		}
		return s, true
	}}
	if wd, ok := workdir.Key.Lookup(ctx); ok {
		deps.Workdir = wd
	}
	if jr, ok := jobs.Key.Lookup(ctx); ok && jr != nil {
		if _, err := jr.RegisterKind(ctx, JobKind); err != nil {
			return err
		}
		deps.Jobs = jr
	}
	cfg = cfg.WithDefaults()
	d := Declare(deps, cfg)
	if err := d.Err(); err != nil {
		return err
	}
	if _, err := svc.RegisterSet(ctx, []*htools.Declaration{d}); err != nil {
		return err
	}
	_, err = svc.AllowScriptCalls(ctx, cfg.ToolName)
	return err
}, cordis.WithInject(workflow.Key.Name(), session.Key.Name(), sandbox.ResolverKey.Name(), htools.Key.Name()))

// Item is the workflow.tools catalogue item.
func Item() catalog.Item {
	return catalog.Item{Name: Name, Component: Component, Config: reflect.TypeFor[Config]()}
}

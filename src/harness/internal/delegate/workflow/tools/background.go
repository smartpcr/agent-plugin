package tools

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// JobKind is the jobs-registry kind of a background workflow (DH-D-PTC-6).
const JobKind = "workflow"

const backgroundDescription = " With run_in_background true the call returns at once with the run's job id: the run" +
	" goes on as a background job that owns the call's tool token until it settles or is stopped (job_output reads" +
	" its narration and result, job_kill stops it); the turn ending does not stop it."

// BackgroundIn is In with the job form's flag, the arguments of a `workflow`
// tool that declares the job form.
type BackgroundIn struct {
	Meta            MetaIn          `json:"meta" jsonschema:"what the workflow is: name, description, optional whenToUse and phases"`
	Script          string          `json:"script" jsonschema:"the orchestration script's text"`
	Interpreter     string          `json:"interpreter,omitempty" jsonschema:"the interpreter that runs the script; default the first one the description lists"`
	Args            json.RawMessage `json:"args,omitempty" jsonschema:"any JSON value; the script reads it from the file DSH_WORKFLOW_ARGS names"`
	TimeoutMinutes  int             `json:"timeoutMinutes,omitempty" dsh:"min=0" jsonschema:"the run's budget in minutes; may only lower the configured maximum"`
	MaxAgents       int             `json:"maxAgents,omitempty" dsh:"min=0" jsonschema:"the most subagents the run may start; may only lower the configured cap"`
	RunInBackground bool            `json:"run_in_background,omitempty" jsonschema:"run as a background job and return its id at once"`
}

func (b BackgroundIn) in() In {
	return In{Meta: b.Meta, Script: b.Script, Interpreter: b.Interpreter, Args: b.Args,
		TimeoutMinutes: b.TimeoutMinutes, MaxAgents: b.MaxAgents}
}

// runEither is the body of the job-form tool: the foreground run unless
// run_in_background is set.
func (t *tool) runEither(ctx context.Context, b BackgroundIn, run htools.Run) (Result, error) {
	if !b.RunInBackground {
		return t.run(ctx, b.in(), run)
	}
	return t.runBackground(ctx, b.in(), run)
}

// begun is what the job reports once the engine took or refused its run.
type begun struct {
	run workflow.Run
	err error
}

// runBackground starts in as a background job (DH-D-PTC-6, DH-ADR-29): the
// call's token is handed to the job, which owns it until the run settles or the
// job is stopped; the job's context, not the call's, is the run's, so the turn
// ending does not stop it. The call returns once the engine took the run.
func (t *tool) runBackground(ctx context.Context, in In, run htools.Run) (Result, error) {
	// A refusal before the hand-over leaves the token with the call.
	defer run.RevokeScriptEnv()
	if t.deps.Jobs == nil {
		return Result{}, fail(workflow.CodeUnavailable, "run_in_background needs the jobs registry")
	}
	req, err := t.prepare(ctx, in, run)
	if err != nil {
		return Result{}, err
	}
	// A request the engine would refuse is refused before a job exists, as the
	// foreground form refuses it before a run exists: no job is registered,
	// settled or told to the model for a run that never started.
	if err := t.deps.Engine.Check(req); err != nil {
		return Result{}, asFail(err)
	}
	env, revoke, err := run.HandOverScriptEnv()
	if err != nil {
		return Result{}, fail(workflow.CodeUnavailable, "no script environment for a job: "+err.Error())
	}
	req.ScriptEnv, req.Revoke = env, revoke
	started := make(chan begun, 1)
	id, err := t.deps.Jobs.Start(ctx, jobs.Spec{Kind: JobKind, Label: req.Meta.Name, Owner: run.Agent,
		ToolCall: jobs.ToolCallRef{CallID: run.CallID},
		Run: func(jctx context.Context, h jobs.Handle) jobs.Outcome {
			// Every way the job ends, a stop included, revokes the token it owns.
			defer revoke()
			req := req
			req.JobID = string(h.ID())
			req.Output = func(line string) { h.Append(jobs.Stderr, []byte(line+"\n")) }
			r, err := t.deps.Engine.Start(jctx, req)
			started <- begun{r, err}
			if err != nil {
				return jobs.Outcome{Status: jobs.StatusFailed, Detail: err.Error()}
			}
			<-r.Done()
			res := r.Result()
			code := res.ExitCode
			out, err := t.result(req.Meta, r.Info().ID, res)
			if err != nil {
				return jobs.Outcome{Status: jobs.StatusFailed, ExitCode: &code, Detail: err.Error()}
			}
			h.Append(jobs.Stdout, []byte(out.text))
			return jobs.Outcome{Status: jobs.StatusCompleted, ExitCode: &code}
		}})
	if err != nil {
		revoke()
		return Result{}, fail(workflow.CodeUnavailable, "the background job was refused: "+err.Error())
	}
	select {
	case b := <-started:
		if b.err != nil {
			return Result{}, asFail(b.err)
		}
		rid := b.run.Info().ID
		return Result{JobID: string(id), RunID: rid, Stop: "running",
			text: fmt.Sprintf("workflow %q started in the background as job %s (run %s). Read its output with job_output; stop it with job_kill.",
				req.Meta.Name, id, rid)}, nil
	case <-ctx.Done():
		return Result{}, fail(workflow.CodeCancelled, fmt.Sprintf("the call ended before the run started; job %s carries on", id))
	}
}

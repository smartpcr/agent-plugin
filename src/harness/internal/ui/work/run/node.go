package run

import (
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// Version is the node definition's behaviour version.
const Version = 1

// Types are the four workflow events the node is offered; run-start starts it.
var Types = []string{workflow.RunStartType.Name(), workflow.MemberStartType.Name(),
	workflow.MemberEndType.Name(), workflow.RunEndType.Name()}

// runOf is the run id of one of Types, and whether ev starts the run.
func runOf(ev event.Event) (workflow.RunID, bool, error) {
	switch ev.Type() {
	case workflow.RunStartType.Name():
		p, err := workflow.RunStartType.As(ev)
		return p.RunID, true, err
	case workflow.MemberStartType.Name():
		p, err := workflow.MemberStartType.As(ev)
		return p.RunID, false, err
	case workflow.MemberEndType.Name():
		p, err := workflow.MemberEndType.As(ev)
		return p.RunID, false, err
	case workflow.RunEndType.Name():
		p, err := workflow.RunEndType.As(ev)
		return p.RunID, false, err
	}
	return "", false, fmt.Errorf("ui/work/run: %s is not a workflow event", ev.Type())
}

// Fold folds ev into the node's row prev (nil before the start) with the
// owner's own fold, workflow.ApplyRuns, so the node and the workflow.runs
// projection cannot disagree.
func Fold(prev transcript.State, ev event.Event) (transcript.State, error) {
	var s workflow.Runs
	if prev != nil {
		var r workflow.Row
		if err := json.Unmarshal(prev, &r); err != nil {
			return nil, fmt.Errorf("ui/work/run: state: %w", err)
		}
		s.Rows = []workflow.Row{r}
	}
	s, changed := workflow.ApplyRuns(s, ev)
	if !changed || len(s.Rows) == 0 {
		return prev, nil
	}
	return json.Marshal(s.Rows[len(s.Rows)-1])
}

func row(s transcript.State) workflow.Row {
	var r workflow.Row
	if err := json.Unmarshal(s, &r); err != nil {
		panic(fmt.Sprintf("ui/work/run: state: %v", err))
	}
	return r
}

// Def is the workflow-run node definition (DH-D-UIWORK-6): one node per run,
// in the transcript at its start, redrawn on each member and on the end. The
// node is drawn through Closed, the hook that knows the session: a run in
// flight carries its Stop (ui-work.md §6.2, run.read): "a foreground run ends
// with A19's session.cancel, a background run with job.kill of its job".
func Def() transcript.NodeDef {
	draw := func(s transcript.State, sid string, env ui.Req) transcript.Node {
		n := Build(row(s))
		if sid != "" && !n.Settled {
			n.Stop, n.StopRoute = "/sessions/"+url.PathEscape(sid)+"/cancel", "session.cancel"
			if n.Job != "" {
				n.Stop, n.StopRoute = "/sessions/"+url.PathEscape(sid)+"/jobs/"+url.PathEscape(n.Job)+"/stop", "work.job.stop"
			}
			n.Token = env.FormToken
		}
		h, err := HTML(env, n)
		if err != nil {
			panic(err)
		}
		return transcript.Node{Shell: h}
	}
	return transcript.NodeDef{
		Kind:    Kind,
		Version: Version,
		Types:   Types,
		Match: func(ev event.Event) (string, transcript.Role, bool, bool) {
			id, start, err := runOf(ev)
			if err != nil || id == "" {
				return "", transcript.Update, false, false
			}
			if start {
				return string(id), transcript.Start, false, true
			}
			return string(id), transcript.Update, false, true
		},
		Fold: func(prev transcript.State, ev event.Event) transcript.State {
			s, err := Fold(prev, ev)
			if err != nil {
				panic(err)
			}
			return s
		},
		View: func(s transcript.State, env ui.Req) transcript.Node { return draw(s, "", env) },
		Closed: func(s transcript.State, ref transcript.BodyRef, env ui.Req) (transcript.Node, bool) {
			return draw(s, ref.Session, env), true
		},
	}
}

// Name is the component's catalogue name.
const Name = "ui.workflow-run"

// Component is ui.workflow-run: it registers Def with the tree's transcript
// service (C79), so unloading it removes the kind.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ cordis.None) error {
	svc, err := transcript.Key.Get(ctx)
	if err != nil {
		return err
	}
	return svc.Register(ctx, Def())
}, cordis.WithInject(transcript.Key.Name()))

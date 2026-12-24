// Package run is the workflow-run node (DH-D-UIWORK-6): one model step that
// drives many children, drawn in the conversation as one unit from the
// workflow.runs fold, with its members grouped by phase, each linking to the
// child's own conversation, and how the run and each member ended. A run with
// no end left by a dead host reads interrupted after the resume closers, never
// "running".
//
// A background run (DH-D-PTC-6) names the job that hosts it, the id its row in
// the session panel's Background jobs carries, and its Stop is that job's
// (work.job.stop). A foreground run names no job and stops with its turn
// (session.cancel).
package run

import (
	"html/template"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
)

// Kind is the node kind in the transcript's registry.
const Kind = "workflow-run"

// Member is one member row.
type Member struct {
	Seq      int
	Label    string
	Provider string
	Model    string
	// Outcome is workflow's member outcome, "running" while it runs.
	Outcome    string
	OutcomeKey msg.Key
	Link       string
}

// Phase is the members of one phase, in their start order; Title is "" for
// members that named none.
type Phase struct {
	Title   string
	Members []Member
}

// Node is the run as the conversation draws it.
type Node struct {
	ID          workflow.RunID
	Name        string
	Interpreter string
	// State is the run's state while it is in flight, else its stop reason.
	State    string
	StateKey msg.Key
	Code     workflow.Code
	Settled  bool
	// Job is the registry id of the job hosting a background run; "" is a
	// foreground run.
	Job string
	// Open is the disclosure default: open while running and when the run
	// did not complete.
	Open bool
	// Survivors is how many leftovers an incomplete cleanup named.
	CleanupIncomplete bool
	Survivors         int
	Phases            []Phase
	// Stop is the path that stops the run while it runs, StopRoute its route
	// name (session.cancel, or work.job.stop for a background run) and Token
	// the peer's form token; "" draws no Stop. Build leaves all three empty.
	Stop, StopRoute string
	Token           string
}

var stateKeys = map[string]msg.Key{
	string(workflow.StateStarting):   msg.WorkRunStarting,
	string(workflow.StateRunning):    msg.WorkRunRunning,
	string(workflow.StateStopping):   msg.WorkRunStopping,
	string(workflow.StopCompleted):   msg.WorkRunCompleted,
	string(workflow.StopFailed):      msg.WorkRunFailed,
	string(workflow.StopCancelled):   msg.WorkRunCancelled,
	string(workflow.StopTimeout):     msg.WorkRunTimeout,
	string(workflow.StopInterrupted): msg.WorkRunInterrupted,
}

var outcomeKeys = map[string]msg.Key{
	workflow.MemberCompleted: msg.WorkRunMemberCompleted,
	workflow.MemberFailed:    msg.WorkRunMemberFailed,
	workflow.MemberCancelled: msg.WorkRunMemberCancelled,
	workflow.MemberUnknown:   msg.WorkRunMemberUnknown,
}

// Build is the node of one row of the workflow.runs fold.
func Build(r workflow.Row) Node {
	n := Node{ID: r.ID, Name: r.Name, Interpreter: r.Interpreter, State: string(r.State), Code: r.Code,
		Settled: r.State == workflow.StateSettled}
	if r.Background {
		n.Job = r.JobID
	}
	if n.Settled {
		n.State = string(r.Stop)
		n.CleanupIncomplete = r.Cleanup.State == workflow.CleanupIncomplete
		n.Survivors = len(r.Cleanup.Survivors)
	}
	n.StateKey = stateKeys[n.State]
	n.Open = r.State != workflow.StateSettled || r.Stop != workflow.StopCompleted
	at := map[string]int{}
	for _, m := range r.Members {
		row := Member{Seq: m.Seq, Label: m.Label, Provider: m.Provider, Model: m.Model, Outcome: m.Outcome,
			Link: work.SessionLink(session.ID(m.Child))}
		if row.Label == "" {
			row.Label = m.Child
		}
		if row.Outcome == "" {
			row.Outcome, row.OutcomeKey = string(workflow.StateRunning), msg.WorkRunMemberRunning
		} else {
			row.OutcomeKey = outcomeKeys[row.Outcome]
		}
		i, ok := at[m.Phase]
		if !ok {
			i = len(n.Phases)
			at[m.Phase] = i
			n.Phases = append(n.Phases, Phase{Title: m.Phase})
		}
		n.Phases[i].Members = append(n.Phases[i].Members, row)
	}
	return n
}

var (
	set = template.Must(kit.Template("work/run").Parse(
		`{{define "work/run/node"}}<details class="wr" id="run-{{.ID}}" data-node="` + Kind + `" data-state="{{.State}}"{{if .Open}} open{{end}}>` +
			`<summary class="wr-head"><span class="wr-label">{{t "work.run.title"}}</span> <span class="wr-name">{{.Name}}</span> ` +
			`<span class="wr-state" data-state="{{.State}}">{{if .StateKey}}{{t .StateKey}}{{else}}{{.State}}{{end}}</span>` +
			`{{if .Code}} <code class="wr-code">{{.Code}}</code>{{end}}</summary>` +
			`{{if .Stop}}<form class="wr-stop" method="post" action="{{.Stop}}" data-route="{{.StopRoute}}" hx-post="{{.Stop}}" hx-swap="none">` +
			`<input type="hidden" name="_token" value="{{.Token}}"><button type="submit" id="run-{{.ID}}-stop" class="k-button" data-variant="danger" data-size="sm">` +
			`<span class="k-button-label">{{t "work.run.cancel"}}</span></button></form>{{end}}` +
			`{{if .Job}}<p class="wr-job" data-job="{{.Job}}">{{t "work.run.job"}} <code>{{.Job}}</code></p>{{end}}` +
			`{{if .CleanupIncomplete}}<p class="wr-cleanup">{{t "work.run.cleanup-incomplete" .Survivors}}</p>{{end}}` +
			`{{if .Phases}}<section class="wr-members" aria-label="{{t "work.run.members"}}">{{range .Phases}}<div class="wr-phase">` +
			`<h4 class="wr-phase-title">{{if .Title}}{{.Title}}{{else}}{{t "work.run.phase.none"}}{{end}}</h4><ul>` +
			`{{range .Members}}<li class="wr-member" data-outcome="{{.Outcome}}">` +
			`{{if .Link}}<a href="{{.Link}}">{{.Label}}</a>{{else}}<span>{{.Label}}</span>{{end}}` +
			`{{if .Model}} <span class="wr-model">{{.Model}}</span>{{end}} <span class="wr-outcome">{{if .OutcomeKey}}{{t .OutcomeKey}}{{else}}{{.Outcome}}{{end}}</span></li>{{end}}` +
			`</ul></div>{{end}}</section>{{end}}</details>{{end}}`))
	nodeView = ui.Register[Node]("work/run/node", set)
)

// HTML is n as the transcript draws it.
func HTML(rq ui.Req, n Node) (ui.SafeHTML, error) { return nodeView.HTML(rq, n) }

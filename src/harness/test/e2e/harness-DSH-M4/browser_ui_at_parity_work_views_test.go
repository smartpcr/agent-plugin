//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	jobreg "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/schedule"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/team"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/board"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/run"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/schedules"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/tree"
)

// Stage 8.9 (implementation-plan.md), Work views (DH-S-44):
//
//   - Folds map to view models (in-process, TC-33 gate half): a delegation
//     ledger and a teamBoard fold are folded here from their own events, job
//     registry views and a schedule list are built in memory; tree.Build,
//     board.Build, jobs.Build and schedules.Build must each equal the struct
//     this suite writes out by hand.
//   - Workflow node has no background-run id (golden, H-18): a finished run
//     folded through workflow.ApplyRuns renders through run.HTML; each
//     language must equal the golden the stage committed under
//     internal/ui/work/run/testdata (read in place, so this suite and the
//     unit tests can never drift apart), and neither the HTML nor the node's
//     Go shape names a job.
//   - Cancel a job and a workflow in Chromium (service:chromium, TC-33 browser
//     half): the probe testdata/ui/work/stop_job_and_workflow_probe.go.txt is
//     overlaid into internal/testkit/web (go test -overlay; the source tree is
//     untouched) and drives Chrome on a testhook dsh web. It reports what the
//     views drew; the steps below assert it.
//
// The browser is DSH_BROWSER, else the machine's Chrome; a failed preflight
// fails the scenario, never skips it.

const (
	wveGoldenDir = "internal/ui/work/run/testdata"

	wveStopDir    = "internal/testkit/web"
	wveStopName   = "TestE2EWVEStopJobAndWorkflow"
	wveStopFile   = "zz_e2e_wve_stop_job_and_workflow_test.go"
	wveStopSource = "testdata/ui/work/stop_job_and_workflow_probe.go.txt"
)

type wveRow struct {
	Status  string `json:"status"`
	HasStop bool   `json:"hasStop"`
	Reason  string `json:"reason"`
}

type wveNode struct {
	State      string `json:"state"`
	LabelState string `json:"labelState"`
	HasStop    bool   `json:"hasStop"`
	Count      int    `json:"count"`
	Text       string `json:"text"`
}

type wveStopOut struct {
	Reached       []string `json:"reached"`
	Job           string   `json:"job"`
	JobBefore     wveRow   `json:"jobBefore"`
	JobAfter      wveRow   `json:"jobAfter"`
	RunningAfter  int      `json:"runningAfter"`
	NodeBefore    wveNode  `json:"nodeBefore"`
	NodeAfter     wveNode  `json:"nodeAfter"`
	KeptAfterJob  bool     `json:"keptAfterJob"`
	KeptAfterNode bool     `json:"keptAfterNode"`
	Tripwires     string   `json:"tripwires"`
	Finished      bool     `json:"finished"`
}

type wveState struct {
	// Folds map to view models.
	ledger    subagent.Ledger
	boardFold team.State
	members   []subagent.Member
	jobViews  []jobreg.View
	scheds    []schedule.Schedule
	built     bool
	gotTree   tree.Tree
	gotBoard  board.Board
	gotJobs   jobs.List
	gotScheds schedules.List

	// Workflow node.
	row   workflow.Row
	drawn map[string]string // lang -> node HTML

	// Browser.
	info browser.Info
	stop wveStopOut
}

func wveEvent[T any](seq int, typ *event.Type[T], v T) (event.Event, error) {
	d, err := typ.Draft(v)
	if err != nil {
		return event.Event{}, err
	}
	r, err := d.Stamp(event.Seq(seq), int64(seq))
	if err != nil {
		return event.Event{}, err
	}
	return event.Of(r), nil
}

// --- Folds map to view models --------------------------------------------------------

var wveT0 = time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)

func wveAt(m int) time.Time { return wveT0.Add(time.Duration(m) * time.Minute) }

func (s *wveState) folds() error {
	// The delegation ledger: a lead under the root with a helper under it,
	// and an orphan whose creator the ledger lacks.
	ld := subagent.LedgerView()
	s.ledger = ld.Init(session.Header{})
	start := func(seq int, run, child, creator, name string, depth int) (event.Event, error) {
		return wveEvent(seq, subagent.StartedType, subagent.Started{Run: run, Child: session.ID(child), Creator: session.ID(creator),
			Name: name, Provider: subagent.ProviderLocal, Kind: subagent.KindSpawn, Depth: depth})
	}
	settle := func(seq int, run, child string, stop subagent.StopReason, diag string, c subagent.CleanupState) (event.Event, error) {
		return wveEvent(seq, subagent.SettledType, subagent.Settled{Run: run, Child: session.ID(child), Stop: stop, Diagnostic: diag, Cleanup: c})
	}
	for i, mk := range []func() (event.Event, error){
		func() (event.Event, error) { return start(1, "r1", "s-lead", "root", "lead", 1) },
		func() (event.Event, error) { return start(2, "r2", "s-help", "s-lead", "helper", 2) },
		func() (event.Event, error) {
			return settle(3, "r2", "s-help", subagent.StopCompleted, "", subagent.CleanupOK)
		},
		func() (event.Event, error) { return start(4, "r3", "s-orph", "s-vanished", "orphan", 2) },
		func() (event.Event, error) {
			return settle(5, "r3", "s-orph", subagent.StopAborted, "stopped by the owner", subagent.CleanupFailed)
		},
	} {
		e, err := mk()
		if err != nil {
			return fmt.Errorf("ledger event %d: %w", i+1, err)
		}
		var changed bool
		if s.ledger, changed = ld.Apply(s.ledger, e); !changed {
			return fmt.Errorf("ledger event %d did not change the fold", i+1)
		}
	}

	// The teamBoard fold: teamwork on, one task in progress, one pending task
	// blocked by it, one completed by a member the tree does not name, one
	// deleted.
	bd := team.BoardView()
	s.boardFold = bd.Init(session.Header{})
	actor := team.Actor{Agent: "root"}
	task := func(id string, st team.Status, owner session.ID, blocked ...string) team.Task {
		return team.Task{ID: id, Revision: 1, Subject: "task " + id, Status: st, Owner: owner, BlockedBy: blocked, Actor: actor}
	}
	var evs []event.Event
	for i, mk := range []func(seq int) (event.Event, error){
		func(seq int) (event.Event, error) {
			return wveEvent(seq, team.ModeType, team.Mode{On: true, Actor: actor})
		},
		func(seq int) (event.Event, error) {
			return wveEvent(seq, team.TaskType, task("b1", team.StatusPending, "", "b2"))
		},
		func(seq int) (event.Event, error) {
			return wveEvent(seq, team.TaskType, task("b2", team.StatusInProgress, "s-lead"))
		},
		func(seq int) (event.Event, error) {
			return wveEvent(seq, team.TaskType, task("b3", team.StatusCompleted, "s-unnamed"))
		},
		func(seq int) (event.Event, error) {
			return wveEvent(seq, team.TaskType, team.Task{ID: "b4", Revision: 1, Subject: "dropped", Status: team.StatusPending, Deleted: true, Actor: actor})
		},
	} {
		e, err := mk(i + 1)
		if err != nil {
			return fmt.Errorf("board event %d: %w", i+1, err)
		}
		evs = append(evs, e)
	}
	for i, e := range evs {
		var changed bool
		if s.boardFold, changed = bd.Apply(s.boardFold, e); !changed {
			return fmt.Errorf("board event %d did not change the fold", i+1)
		}
	}
	s.members = []subagent.Member{{Session: "root", Name: "root"}, {Session: "s-lead", Name: "lead", Creator: "root", Depth: 1}}

	// The job registry's views.
	owner := agent.Ref{Session: "s1"}
	one := 1
	s.jobViews = []jobreg.View{
		{ID: "j-run", Kind: "shell", Label: "go test", Owner: owner, Status: jobreg.StatusRunning, Started: wveAt(2), Progress: "pkg 3/9"},
		{ID: "j-kill", Kind: "shell", Label: "sleep", Owner: owner, Status: jobreg.StatusKilled, Started: wveAt(0),
			Settled: &jobreg.Settlement{Status: jobreg.StatusKilled, Cause: jobreg.CauseKilled, Reason: "cancelled by the user", At: wveAt(5)}},
		{ID: "j-lost", Kind: "shell", Label: "watch", Owner: owner, Status: jobreg.StatusRunning, Started: wveAt(1),
			Settled: &jobreg.Settlement{Status: jobreg.StatusFailed, Cause: jobreg.CauseHostExit, Reason: "host exited", ExitCode: &one, At: wveAt(4)}},
		{ID: "j-stop", Kind: "shell", Label: "serve", Owner: owner, Status: jobreg.StatusStopping, Started: wveAt(1)},
	}

	// The schedule list.
	daily := schedule.Timing{Kind: schedule.KindDaily, Clock: "07:30", Zone: "Europe/Paris"}
	s.scheds = []schedule.Schedule{
		{ID: "s-on", Revision: 2, Title: "Standup notes", Timing: daily, NextAt: wveAt(60), Status: schedule.StatusActive,
			Target: schedule.Target{Kind: schedule.TargetSession, Session: "s1"}, Author: schedule.AuthorHuman},
		{ID: "s-done", Revision: 4, Title: "Release check", Timing: schedule.Timing{Kind: schedule.KindAt}, Status: schedule.StatusEnded,
			StatusReason: "fired once", Target: schedule.Target{Kind: schedule.TargetNew}, Author: schedule.AuthorModel},
		{ID: "s-bad", Revision: 1, Title: "Bad zone", Timing: schedule.Timing{Kind: schedule.KindCron, Zone: "Nowhere/Here"}, Status: schedule.StatusInvalid,
			Err: "unknown time zone", Target: schedule.Target{Kind: schedule.TargetNew}, Author: schedule.AuthorModel},
	}
	return nil
}

func (s *wveState) buildViews() error {
	s.gotTree = tree.Build("root", s.ledger)
	s.gotBoard = board.Build("root", s.boardFold, s.members)
	s.gotJobs = jobs.Build(s.jobViews)
	s.gotScheds = schedules.Build(s.scheds, schedules.Filter{})
	s.built = true
	return nil
}

func wveEqual(what string, got, want any) error {
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("%s\n got %+v\nwant %+v", what, got, want)
	}
	return nil
}

func (s *wveState) treeEquals() error {
	if !s.built {
		return fmt.Errorf("the view models were not built")
	}
	return wveEqual("Subagents tree", s.gotTree, tree.Tree{Root: "root", Running: 1, Members: []tree.Node{
		{Session: "s-lead", Name: "lead", Provider: "local", Kind: "spawn", Depth: 1, Runs: 1, State: tree.StateRunning,
			Link: "/sessions/s-lead", Children: []tree.Node{
				{Session: "s-help", Name: "helper", Provider: "local", Kind: "spawn", Depth: 2, Runs: 1, State: tree.StateCompleted, Link: "/sessions/s-help"},
			}},
		{Session: "s-orph", Name: "orphan", Provider: "local", Kind: "spawn", Depth: 2, Runs: 1, State: tree.StateAborted,
			Diagnostic: "stopped by the owner", CleanupFailed: true, Link: "/sessions/s-orph"},
	}})
}

func (s *wveState) boardEquals() error {
	if !s.built {
		return fmt.Errorf("the view models were not built")
	}
	return wveEqual("Shared tasks board", s.gotBoard, board.Board{Root: "root", On: true, Groups: []board.Group{
		{Status: team.StatusInProgress, Cards: []board.Card{
			{ID: "b2", Revision: 1, Subject: "task b2", Status: team.StatusInProgress, Owner: "s-lead", OwnerName: "lead", OwnerLink: "/sessions/s-lead"},
		}},
		{Status: team.StatusPending, Cards: []board.Card{
			{ID: "b1", Revision: 1, Subject: "task b1", Status: team.StatusPending, Blocked: true, BlockedBy: []string{"b2"}},
		}},
		{Status: team.StatusCompleted, Cards: []board.Card{
			{ID: "b3", Revision: 1, Subject: "task b3", Status: team.StatusCompleted, Owner: "s-unnamed", OwnerName: "s-unnamed", OwnerLink: "/sessions/s-unnamed"},
		}},
	}})
}

func (s *wveState) jobsEqual() error {
	if !s.built {
		return fmt.Errorf("the view models were not built")
	}
	one := 1
	return wveEqual("Background jobs list", s.gotJobs, jobs.List{
		Live: []jobs.Row{
			{ID: "j-stop", Kind: "shell", Label: "serve", Owner: "s1", Status: jobreg.StatusStopping, Started: wveAt(1)},
			{ID: "j-run", Kind: "shell", Label: "go test", Owner: "s1", Status: jobreg.StatusRunning, Started: wveAt(2), Progress: "pkg 3/9", CanStop: true},
		},
		Finished: []jobs.Row{
			{ID: "j-kill", Kind: "shell", Label: "sleep", Owner: "s1", Status: jobreg.StatusKilled, Started: wveAt(0), Settled: wveAt(5),
				Cause: jobreg.CauseKilled, Reason: "cancelled by the user"},
			{ID: "j-lost", Kind: "shell", Label: "watch", Owner: "s1", Status: jobreg.StatusFailed, Started: wveAt(1), Settled: wveAt(4),
				Cause: jobreg.CauseHostExit, Reason: "host exited", ExitCode: &one, Unknown: true},
		},
	})
}

func (s *wveState) schedulesEqual() error {
	if !s.built {
		return fmt.Errorf("the view models were not built")
	}
	return wveEqual("Schedules list", s.gotScheds, schedules.List{Ended: 1, Rows: []schedules.Row{
		{ID: "s-on", Revision: 2, Title: "Standup notes", Kind: schedule.KindDaily, Zone: "Europe/Paris", Status: schedule.StatusActive,
			NextAt: wveAt(60), Target: schedule.TargetSession, TargetLink: "/sessions/s1", Author: schedule.AuthorHuman,
			CanEdit: true, CanPause: true, CanRun: true, CanDelete: true},
		{ID: "s-done", Revision: 4, Title: "Release check", Kind: schedule.KindAt, Status: schedule.StatusEnded, Reason: "fired once",
			Target: schedule.TargetNew, Author: schedule.AuthorModel, CanDelete: true},
		{ID: "s-bad", Revision: 1, Title: "Bad zone", Kind: schedule.KindCron, Zone: "Nowhere/Here", Status: schedule.StatusInvalid,
			Err: "unknown time zone", Target: schedule.TargetNew, Author: schedule.AuthorModel, CanDelete: true},
	}})
}

func (s *wveState) emptyFolds() error {
	if t := tree.Build("root", subagent.Ledger{}); len(t.Members) != 0 || t.Running != 0 {
		return fmt.Errorf("an empty ledger built %+v", t)
	}
	if b := board.Build("root", team.State{}, nil); !b.Empty || b.On || len(b.Groups) != 0 {
		return fmt.Errorf("an empty board fold built %+v", b)
	}
	if l := jobs.Build(nil); !l.Absent() {
		return fmt.Errorf("no visible job still draws the section: %+v", l)
	}
	if l := schedules.Build(nil, schedules.Filter{}); len(l.Rows) != 0 || l.Ended != 0 {
		return fmt.Errorf("no schedule built %+v", l)
	}
	return nil
}

// --- Workflow node has no background-run id ----------------------------------------------

// finishedRun folds the run the stage's golden was recorded over: three
// members over two phases, one without a label, completed.
func (s *wveState) finishedRun() error {
	a := workflow.Member{Seq: 1, Label: "api", Phase: "Review", Child: "s-a", Provider: "local", Model: "deepseek-chat"}
	b := workflow.Member{Seq: 2, Label: "ui", Phase: "Review", Child: "s-b", Provider: "local", Model: "deepseek-chat"}
	c := workflow.Member{Seq: 3, Phase: "Merge", Child: "s-c", Provider: "local"}
	ae, be, ce := a, b, c
	ae.Outcome, be.Outcome, ce.Outcome = workflow.MemberCompleted, workflow.MemberFailed, workflow.MemberCompleted
	mk := []func(seq int) (event.Event, error){
		func(seq int) (event.Event, error) {
			return wveEvent(seq, workflow.RunStartType, workflow.RunStart{RunID: "wr1", HostingCall: "c1",
				Meta: workflow.Meta{Name: "review-all", Description: "review every package"}, Interpreter: "node",
				ScriptSHA256: strings.Repeat("0", 64), Limits: workflow.Limits{MaxAgents: 4, MaxConcurrent: 2, BudgetMs: 60000}})
		},
		func(seq int) (event.Event, error) {
			return wveEvent(seq, workflow.MemberStartType, workflow.MemberStart{RunID: "wr1", Member: a})
		},
		func(seq int) (event.Event, error) {
			return wveEvent(seq, workflow.MemberStartType, workflow.MemberStart{RunID: "wr1", Member: b})
		},
		func(seq int) (event.Event, error) {
			return wveEvent(seq, workflow.MemberEndType, workflow.MemberEnd{RunID: "wr1", Member: ae})
		},
		func(seq int) (event.Event, error) {
			return wveEvent(seq, workflow.MemberEndType, workflow.MemberEnd{RunID: "wr1", Member: be})
		},
		func(seq int) (event.Event, error) {
			return wveEvent(seq, workflow.MemberStartType, workflow.MemberStart{RunID: "wr1", Member: c})
		},
		func(seq int) (event.Event, error) {
			return wveEvent(seq, workflow.MemberEndType, workflow.MemberEnd{RunID: "wr1", Member: ce})
		},
		func(seq int) (event.Event, error) {
			return wveEvent(seq, workflow.RunEndType, workflow.RunEnd{RunID: "wr1", Stop: workflow.StopCompleted, AgentsStarted: 3,
				Cleanup: workflow.Cleanup{State: workflow.CleanupComplete}})
		},
	}
	var runs workflow.Runs
	for i, f := range mk {
		e, err := f(i + 1)
		if err != nil {
			return fmt.Errorf("workflow event %d: %w", i+1, err)
		}
		var changed bool
		if runs, changed = workflow.ApplyRuns(runs, e); !changed {
			return fmt.Errorf("workflow event %d did not change the fold", i+1)
		}
	}
	if len(runs.Rows) != 1 {
		return fmt.Errorf("the fold holds %d runs, want one", len(runs.Rows))
	}
	s.row = runs.Rows[0]
	if s.row.State != workflow.StateSettled || s.row.Stop != workflow.StopCompleted {
		return fmt.Errorf("the run is %s/%s, want settled and completed", s.row.State, s.row.Stop)
	}
	return nil
}

func (s *wveState) nodeRenders(l1, l2 string) error {
	if s.row.ID == "" {
		return fmt.Errorf("no finished run was folded")
	}
	n := run.Build(s.row)
	if n.Stop != "" || n.Token != "" {
		return fmt.Errorf("run.Build offered a Stop (%q) on a settled run", n.Stop)
	}
	if n.State != "completed" || n.StateKey != msg.WorkRunCompleted || !n.Settled || n.Open {
		return fmt.Errorf("the completed node is %+v", n)
	}
	s.drawn = map[string]string{}
	for _, lang := range []string{l1, l2} {
		h, err := run.HTML(ui.Req{Lang: lang}, n)
		if err != nil {
			return fmt.Errorf("render in %s: %w", lang, err)
		}
		s.drawn[lang] = string(h.HTML())
	}
	return nil
}

func (s *wveState) nodeEqualsGolden(dir string) error {
	root, err := filepath.Abs(filepath.Join("..", "..", "..", filepath.FromSlash(dir)))
	if err != nil {
		return err
	}
	if len(s.drawn) == 0 {
		return fmt.Errorf("no node was rendered")
	}
	var bad []string
	for lang, got := range s.drawn {
		want, err := os.ReadFile(filepath.Join(root, "node-"+lang+".golden"))
		if err != nil {
			return fmt.Errorf("the committed golden node-%s: %w", lang, err)
		}
		if strings.ReplaceAll(string(want), "\r\n", "\n") != got {
			bad = append(bad, fmt.Sprintf("node-%s:\n got: %s\nwant: %s", lang, got, want))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%d rendered nodes differ from their goldens:\n%s", len(bad), strings.Join(bad, "\n"))
	}
	return nil
}

func (s *wveState) noJobInHTML() error {
	for lang, h := range s.drawn {
		low := strings.ToLower(h)
		for _, bad := range []string{"job", "wj-", "/jobs", "job.cancel"} {
			if strings.Contains(low, bad) {
				return fmt.Errorf("the %s node carries %q:\n%s", lang, bad, h)
			}
		}
		if strings.Contains(h, "/cancel") || strings.Contains(h, "wr-stop") {
			return fmt.Errorf("the finished %s node still offers a Stop:\n%s", lang, h)
		}
	}
	return nil
}

func (s *wveState) noJobField() error {
	for _, typ := range []reflect.Type{reflect.TypeFor[run.Node](), reflect.TypeFor[run.Member](), reflect.TypeFor[run.Phase]()} {
		for i := range typ.NumField() {
			f := typ.Field(i)
			if strings.Contains(strings.ToLower(f.Name), "job") || strings.Contains(strings.ToLower(f.Name), "background") {
				return fmt.Errorf("%s has the field %s: the background-run job id is held open (H-18)", typ, f.Name)
			}
		}
	}
	return nil
}

// --- Cancel a job and a workflow in Chromium ---------------------------------------------

func (s *wveState) preflight() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	info, err := browser.Preflight(ctx)
	if err != nil {
		return fmt.Errorf("the scenario needs Chromium (set %s): %w", browser.EnvBrowser, err)
	}
	s.info = info
	return nil
}

func (s *wveState) laneSession() error {
	if s.info.Path == "" {
		return fmt.Errorf("no browser passed the preflight")
	}
	if _, err := os.Stat(wveStopSource); err != nil {
		return fmt.Errorf("the stop probe: %w", err)
	}
	return nil
}

// wveProbeEnv is the probe's extra environment. On Windows the lane's pwsh
// workflow cannot load BCrypt.dll under the sandbox's restricted token
// (evidence DH-S-27), so when Git for Windows is installed the workflow runs
// its bash instead; the sandbox policy itself is unchanged.
func wveProbeEnv(chrome string) []string {
	env := []string{browser.EnvBrowser + "=" + chrome}
	if runtime.GOOS != "windows" {
		return env
	}
	for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramW6432"), `C:\Program Files`} {
		bin := filepath.Join(root, "Git", "usr", "bin")
		if root != "" {
			if _, err := os.Stat(filepath.Join(bin, "bash.exe")); err == nil {
				return append(env, "WVE_WORKFLOW_INTERPRETER=bash", "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			}
		}
	}
	return env
}

func (s *wveState) userStops() error {
	err := ccfProbe(wveStopSource, wveStopDir, wveStopFile, wveStopName, wveProbeEnv(s.info.Path), &s.stop)
	if err != nil {
		return fmt.Errorf("the stop probe stopped after %v: %w", s.stop.Reached, err)
	}
	if !s.stop.Finished {
		return fmt.Errorf("the stop probe stopped after %v", s.stop.Reached)
	}
	return nil
}

func (s *wveState) jobRanBefore() error {
	if b := s.stop.JobBefore; s.stop.Job == "" || b.Status != "running" || !b.HasStop {
		return fmt.Errorf("before the stop the job %q's row was %+v, want running with a Stop", s.stop.Job, b)
	}
	return nil
}

func (s *wveState) jobCancelled() error {
	a := s.stop.JobAfter
	if a.Status != string(jobreg.StatusKilled) || a.HasStop || !strings.Contains(a.Reason, "cancelled by the user") {
		return fmt.Errorf("after the stop the job's row was %+v, want killed, cancelled by the user, with no Stop", a)
	}
	return nil
}

func (s *wveState) noJobRunning() error {
	if s.stop.RunningAfter != 0 {
		return fmt.Errorf("%d job rows still read running after the stop", s.stop.RunningAfter)
	}
	return nil
}

func (s *wveState) nodeRanBefore() error {
	if b := s.stop.NodeBefore; b.State != "running" || !b.HasStop {
		return fmt.Errorf("before the stop the workflow's node was %+v, want running with a Stop", b)
	}
	return nil
}

func (s *wveState) nodeCancelled() error {
	a := s.stop.NodeAfter
	want := string(workflow.StopCancelled)
	if a.State != want || a.LabelState != want || a.HasStop || a.Count != 1 {
		return fmt.Errorf("after the stop the workflow's node was %+v, want one node reading %s with no Stop", a, want)
	}
	return nil
}

func (s *wveState) notReloaded() error {
	if !s.stop.KeptAfterJob || !s.stop.KeptAfterNode {
		return fmt.Errorf("the page was reloaded or replaced: after the job's stop %v, after the workflow's %v", s.stop.KeptAfterJob, s.stop.KeptAfterNode)
	}
	return nil
}

func (s *wveState) noTripwire() error {
	if !s.stop.Finished {
		return fmt.Errorf("the probe stopped after %v", s.stop.Reached)
	}
	if s.stop.Tripwires != "" {
		return fmt.Errorf("tripwires %s", s.stop.Tripwires)
	}
	return nil
}

func InitializeScenario_browser_ui_at_parity_work_views(ctx *godog.ScenarioContext) {
	s := &wveState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		*s = wveState{}
		return c, nil
	})

	ctx.Step(`^an in-memory delegation ledger, teamBoard fold, job registry views and schedule list$`, s.folds)
	ctx.Step(`^the work view models are built$`, s.buildViews)
	ctx.Step(`^the Subagents tree equals the expected struct$`, s.treeEquals)
	ctx.Step(`^the Shared tasks board equals the expected struct$`, s.boardEquals)
	ctx.Step(`^the Background jobs list equals the expected struct$`, s.jobsEqual)
	ctx.Step(`^the Schedules list equals the expected struct$`, s.schedulesEqual)
	ctx.Step(`^empty folds build an empty tree, an empty board, an absent jobs section and no schedule row$`, s.emptyFolds)

	ctx.Step(`^a finished workflow run folded from its workflow events$`, s.finishedRun)
	ctx.Step(`^the workflow-run node renders in "([^"]*)" and "([^"]*)"$`, s.nodeRenders)
	ctx.Step(`^each rendered node equals its committed golden in "([^"]*)"$`, s.nodeEqualsGolden)
	ctx.Step(`^no rendered node contains a job id field or a job control$`, s.noJobInHTML)
	ctx.Step(`^the node view model has no field naming a job$`, s.noJobField)

	ctx.Step(`^Chromium from DSH_BROWSER, else the machine's Chrome, passes the browser preflight$`, s.preflight)
	ctx.Step(`^the built dsh web replays a session whose model starts a background job and then a long foreground workflow$`, s.laneSession)
	ctx.Step(`^the user stops the running job from its row and the running workflow from its node$`, s.userStops)
	ctx.Step(`^the job's row showed running with a Stop before the stop$`, s.jobRanBefore)
	ctx.Step(`^the job's row ends killed, cancelled by the user, with no Stop$`, s.jobCancelled)
	ctx.Step(`^no job is left running in the Background jobs section$`, s.noJobRunning)
	ctx.Step(`^the workflow's node showed running with a Stop before the stop$`, s.nodeRanBefore)
	ctx.Step(`^the workflow's node ends cancelled with no Stop, as the only workflow node$`, s.nodeCancelled)
	ctx.Step(`^neither stop reloaded the page$`, s.notReloaded)
	ctx.Step(`^the host fired no tripwire$`, s.noTripwire)
}

func TestE2E_browser_ui_at_parity_work_views(t *testing.T) {
	ccfOuterT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_browser_ui_at_parity_work_views,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"browser_ui_at_parity_work_views.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("work views scenarios failed")
	}
}

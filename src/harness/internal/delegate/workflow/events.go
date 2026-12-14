package workflow

import (
	"errors"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
)

// Limits are the limits in force for one run, written to workflow/run-start.
type Limits struct {
	MaxAgents     int   `json:"maxAgents"`
	MaxConcurrent int   `json:"maxConcurrent"`
	BudgetMs      int64 `json:"budgetMs"`
	// Tree is whether the process-tree caps are enforced, partial or
	// unavailable.
	Tree string `json:"tree,omitempty"`
}

// Sandbox is what the launch plan was confirmed under.
type Sandbox struct {
	Mode        string `json:"mode,omitempty"`
	Backend     string `json:"backend,omitempty"`
	Enforcement string `json:"enforcement,omitempty"`
}

// RunStart is workflow/run-start, appended and flushed before the process
// starts.
type RunStart struct {
	RunID        RunID   `json:"runId"`
	HostingCall  string  `json:"hostingCall"`
	Meta         Meta    `json:"meta"`
	Interpreter  string  `json:"interpreter"`
	ScriptSHA256 string  `json:"scriptSha256"`
	ScriptOrigin string  `json:"scriptOrigin,omitempty"`
	Dir          string  `json:"dir,omitempty"`
	Sandbox      Sandbox `json:"sandbox,omitzero"`
	Limits       Limits  `json:"limits"`
	// Background marks a run hosted by a background job (DH-D-PTC-6); JobID is
	// that job's registry id, the key the run node and the jobs list share.
	Background bool   `json:"background"`
	JobID      string `json:"jobId,omitempty"`
}

// MemberStart is workflow/member-start, flushed before the child's first turn.
type MemberStart struct {
	RunID  RunID  `json:"runId"`
	Member Member `json:"member"`
}

// Usage is a member's token usage when the subagent service reports it.
type Usage struct {
	InputTokens  int64 `json:"inputTokens,omitempty"`
	OutputTokens int64 `json:"outputTokens,omitempty"`
}

// MemberEnd is workflow/member-end: the whole member row again with its
// outcome.
type MemberEnd struct {
	RunID  RunID  `json:"runId"`
	Member Member `json:"member"`
	Usage  Usage  `json:"usage,omitzero"`
}

// RunEnd is workflow/run-end, appended after the stop sequence; it never
// carries the result value.
type RunEnd struct {
	RunID         RunID          `json:"runId"`
	Stop          StopReason     `json:"stop"`
	Code          Code           `json:"code,omitempty"`
	Cause         string         `json:"cause,omitempty"`
	ExitCode      int            `json:"exitCode"`
	AgentsStarted int            `json:"agentsStarted"`
	Members       map[string]int `json:"members,omitempty"`
	Cleanup       Cleanup        `json:"cleanup"`
	// Sandbox is the confinement the start was confirmed under.
	Sandbox     Sandbox `json:"sandbox,omitzero"`
	ResultBytes int64   `json:"resultBytes"`
	Truncated   bool    `json:"truncated,omitempty"`
	Spill       string  `json:"spill,omitempty"`
	Usage       Usage   `json:"usage,omitzero"`
}

var stops = []StopReason{StopCompleted, StopFailed, StopCancelled, StopTimeout, StopInterrupted}

var outcomes = []string{MemberCompleted, MemberFailed, MemberCancelled, MemberUnknown}

// The four v1 session events of a run: log-only (ptc-workflow.md sec. 6.2).
var (
	RunStartType = event.MustDefine(event.Default(), event.Spec[RunStart]{Name: "workflow/run-start", Version: 1,
		Validate: func(r RunStart) error {
			if r.RunID == "" || r.HostingCall == "" || r.Interpreter == "" || r.ScriptSHA256 == "" {
				return errors.New("workflow/run-start: runId, hostingCall, interpreter and scriptSha256 are required")
			}
			if r.Background != (r.JobID != "") {
				return errors.New("workflow/run-start: a background run names its job, and only a background run does")
			}
			return nil
		}})
	MemberStartType = event.MustDefine(event.Default(), event.Spec[MemberStart]{Name: "workflow/member-start", Version: 1,
		Validate: func(m MemberStart) error {
			if m.RunID == "" || m.Member.Seq < 1 {
				return errors.New("workflow/member-start: runId and a seq from 1 are required")
			}
			return nil
		}})
	MemberEndType = event.MustDefine(event.Default(), event.Spec[MemberEnd]{Name: "workflow/member-end", Version: 1,
		Validate: func(m MemberEnd) error {
			if m.RunID == "" || m.Member.Seq < 1 || !slices.Contains(outcomes, m.Member.Outcome) {
				return errors.New("workflow/member-end: runId, a seq from 1 and a known outcome are required")
			}
			return nil
		}})
	RunEndType = event.MustDefine(event.Default(), event.Spec[RunEnd]{Name: "workflow/run-end", Version: 1,
		Validate: func(r RunEnd) error {
			if r.RunID == "" || !slices.Contains(stops, r.Stop) {
				return errors.New("workflow/run-end: runId and a known stop reason are required")
			}
			if r.Cleanup.State != CleanupComplete && r.Cleanup.State != CleanupIncomplete {
				return errors.New("workflow/run-end: cleanup state is complete or incomplete")
			}
			return nil
		}})
)

// RunsKey is the key of the workflow.runs fold.
const RunsKey = "workflow.runs"

// Row is one run as the workflow.runs fold has it.
type Row struct {
	ID          RunID      `json:"id"`
	HostingCall string     `json:"hostingCall"`
	Name        string     `json:"name"`
	Interpreter string     `json:"interpreter"`
	Limits      Limits     `json:"limits"`
	Sandbox     Sandbox    `json:"sandbox,omitzero"`
	State       State      `json:"state"`
	Stop        StopReason `json:"stop,omitempty"`
	Code        Code       `json:"code,omitempty"`
	Cleanup     Cleanup    `json:"cleanup,omitzero"`
	Members     []Member   `json:"members,omitempty"`
	// Background and JobID are the run-start's: a background run's job.
	Background bool   `json:"background,omitempty"`
	JobID      string `json:"jobId,omitempty"`
}

// Runs is the workflow.runs fold of a session: one row per run, in start
// order.
type Runs struct {
	Rows []Row `json:"rows,omitempty"`
}

// Run is the row of id.
func (s Runs) Run(id RunID) (Row, bool) {
	i := slices.IndexFunc(s.Rows, func(r Row) bool { return r.ID == id })
	if i < 0 {
		return Row{}, false
	}
	return s.Rows[i], true
}

// Open is every row not settled.
func (s Runs) Open() []Row {
	var out []Row
	for _, r := range s.Rows {
		if r.State != StateSettled {
			out = append(out, r)
		}
	}
	return out
}

func (s Runs) edit(id RunID, f func(*Row)) (Runs, bool) {
	i := slices.IndexFunc(s.Rows, func(r Row) bool { return r.ID == id })
	if i < 0 {
		return s, false
	}
	rows := slices.Clone(s.Rows)
	r := rows[i]
	r.Members = slices.Clone(r.Members)
	f(&r)
	rows[i] = r
	return Runs{Rows: rows}, true
}

func putMember(ms []Member, m Member) []Member {
	if i := slices.IndexFunc(ms, func(o Member) bool { return o.Seq == m.Seq }); i >= 0 {
		ms[i] = m
		return ms
	}
	return append(ms, m)
}

// ApplyRuns folds one event into s; a pure function of its inputs.
func ApplyRuns(s Runs, ev event.Event) (Runs, bool) {
	switch ev.Type() {
	case RunStartType.Name():
		p, err := RunStartType.As(ev)
		if err != nil {
			return s, false
		}
		if _, ok := s.Run(p.RunID); ok {
			return s, false
		}
		row := Row{ID: p.RunID, HostingCall: p.HostingCall, Name: p.Meta.Name, Interpreter: p.Interpreter,
			Limits: p.Limits, Sandbox: p.Sandbox, State: StateRunning, Background: p.Background, JobID: p.JobID}
		return Runs{Rows: append(slices.Clone(s.Rows), row)}, true
	case MemberStartType.Name():
		p, err := MemberStartType.As(ev)
		if err != nil {
			return s, false
		}
		return s.edit(p.RunID, func(r *Row) { r.Members = putMember(r.Members, p.Member) })
	case MemberEndType.Name():
		p, err := MemberEndType.As(ev)
		if err != nil {
			return s, false
		}
		return s.edit(p.RunID, func(r *Row) { r.Members = putMember(r.Members, p.Member) })
	case RunEndType.Name():
		p, err := RunEndType.As(ev)
		if err != nil {
			return s, false
		}
		return s.edit(p.RunID, func(r *Row) {
			r.State, r.Stop, r.Code, r.Cleanup = StateSettled, p.Stop, p.Code, p.Cleanup
			if p.Sandbox != (Sandbox{}) {
				r.Sandbox = p.Sandbox
			}
		})
	}
	return s, false
}

// RunsView is the workflow.runs fold (session-views registration).
func RunsView() views.Definition[Runs] {
	return views.Definition[Runs]{
		Key: RunsKey, Version: 1, Stored: true,
		Types: []string{RunStartType.Name(), MemberStartType.Name(), MemberEndType.Name(), RunEndType.Name()},
		Init:  func(session.Header) Runs { return Runs{} },
		Apply: ApplyRuns,
	}
}

// Closers are the drafts a resuming writer appends for the runs a dead host
// left open: workflow/member-end with unknown for each open member, then
// workflow/run-end with interrupted. Nothing is started again.
func Closers(s Runs) ([]event.Draft, error) {
	var out []event.Draft
	for _, r := range s.Open() {
		counts := map[string]int{}
		for _, m := range r.Members {
			if m.Outcome == "" {
				m.Outcome = MemberUnknown
				d, err := MemberEndType.Draft(MemberEnd{RunID: r.ID, Member: m})
				if err != nil {
					return nil, err
				}
				out = append(out, d)
			}
			counts[m.Outcome]++
		}
		d, err := RunEndType.Draft(RunEnd{RunID: r.ID, Stop: StopInterrupted, Cause: "the host ended during the run",
			ExitCode: -1, AgentsStarted: len(r.Members), Members: counts,
			Cleanup: Cleanup{State: CleanupIncomplete, Survivors: []string{"unknown: the host that held the run ended"}}})
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

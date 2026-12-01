package jobs

import (
	"errors"
	"fmt"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// Registered is job/registered: a job started in its owner's session.
type Registered struct {
	JobID    ID          `json:"jobId"`
	Owner    string      `json:"owner"`
	Kind     string      `json:"kind"`
	Label    string      `json:"label,omitempty"`
	ToolCall ToolCallRef `json:"toolCall"`
}

// Settled is job/settled: the one end of a job.
type Settled struct {
	JobID            ID     `json:"jobId"`
	Status           Status `json:"status"`
	Cause            Cause  `json:"cause,omitempty"`
	Reason           string `json:"reason,omitempty"`
	Detail           string `json:"detail,omitempty"`
	ExitCode         *int   `json:"exitCode,omitempty"`
	ProducerReported bool   `json:"producerReported"`
}

// The job lifecycle events (DH-D-JOBS-2, jobs-schedule-goal-plan.md sec. 7):
// log-only records of a job's start and end. A resume never rebuilds a job
// from them; it only closes the ones left open with host-exit.
var (
	RegisteredType = event.MustDefine(event.Default(), event.Spec[Registered]{Name: "job/registered", Version: 1,
		Validate: func(r Registered) error {
			if r.JobID == "" || r.Kind == "" || r.Owner == "" {
				return errors.New("job/registered: jobId, owner and kind are required")
			}
			return nil
		}})
	SettledType = event.MustDefine(event.Default(), event.Spec[Settled]{Name: "job/settled", Version: 1,
		Validate: func(s Settled) error {
			switch {
			case s.JobID == "":
				return errors.New("job/settled: jobId is required")
			case !s.Status.Terminal():
				return fmt.Errorf("job/settled: status %q is not terminal", s.Status)
			case s.Cause != "" && !slices.Contains([]Cause{CauseKilled, CauseDeadline, CauseTeardown, CauseHostExit}, s.Cause):
				return fmt.Errorf("job/settled: cause %q is not in the closed set", s.Cause)
			}
			return nil
		}})
)

// SettledOf is the persisted form of settlement st of job id.
func SettledOf(id ID, st Settlement) Settled {
	return Settled{JobID: id, Status: st.Status, Cause: st.Cause, Reason: st.Reason, Detail: st.Detail,
		ExitCode: st.ExitCode, ProducerReported: st.ProducerReported}
}

package hooks

import (
	"errors"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// Invoked is hook/invoked: one hook process is about to start. Run pairs it with
// its hook/result, as one handler may run several times at once.
type Invoked struct {
	Run     string `json:"run"`
	Handler string `json:"handler"`
	Source  string `json:"source,omitempty"`
	Point   Point  `json:"point"`
	Dialect string `json:"dialect,omitempty"`
	Matcher string `json:"matcher,omitempty"`
	Turn    int    `json:"turn,omitempty"`
	// Confine is "none" for a hook that runs as the user, "session" for one
	// under the session's sandbox policy.
	Confine string `json:"confine"`
}

// Result is hook/result: what one run decided and how it ended. Decision is the
// effective one, a failure's onFailure applied.
type Result struct {
	Run           string  `json:"run"`
	Handler       string  `json:"handler"`
	Decision      string  `json:"decision"`
	ExitCode      *int    `json:"exitCode,omitempty"`
	Failure       Failure `json:"failure,omitempty"`
	DurationMs    int64   `json:"durationMs"`
	StderrSummary string  `json:"stderrSummary,omitempty"`
	Notice        string  `json:"notice,omitempty"`
	// Halt is a continue:false answer, HaltReason its stopReason.
	Halt       bool   `json:"halt,omitempty"`
	HaltReason string `json:"haltReason,omitempty"`
	// Detail explains a failure, an exit code that does not block, or a part
	// of the answer that was not applied.
	Detail string `json:"detail,omitempty"`
}

// The two log-only audit events, ignorable by a reader that does not declare
// them.
var (
	InvokedType = event.MustDefine(event.Default(), event.Spec[Invoked]{Name: "hook/invoked", Version: 1,
		Ignorable: true, Detached: true, NoSources: true, Validate: func(p Invoked) error {
			if p.Run == "" || p.Handler == "" || p.Point == "" || p.Confine == "" {
				return errors.New("hook/invoked: run, handler, point and confine are required")
			}
			return nil
		}})
	ResultType = event.MustDefine(event.Default(), event.Spec[Result]{Name: "hook/result", Version: 1,
		Ignorable: true, Detached: true, NoSources: true, Validate: func(p Result) error {
			if p.Run == "" || p.Handler == "" || p.Decision == "" {
				return errors.New("hook/result: run, handler and decision are required")
			}
			return nil
		}})
)

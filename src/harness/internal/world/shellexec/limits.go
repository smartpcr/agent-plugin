package shellexec

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// ReasonBadLimits is a negative resource cap (Resources), refused before
// anything runs.
const ReasonBadLimits herr.Reason = "shellexec/bad-limits"

// Resources are the caps a dialect's Config asks the tree owner to apply to
// every command's process tree (subprocess.Spec.Limits): the job object's
// memory and active-process limits on Windows, memory.max and pids.max of a
// delegated control group on Linux, nothing on the process-group rung, which
// reports them unavailable. A zero field is no cap; the zero value asks for
// none, as before resources existed.
type Resources struct {
	// MemoryBytes caps the memory the whole tree commits (Windows) or charges
	// (Linux memory.max).
	MemoryBytes int64 `json:"memoryBytes,omitempty"`
	// Processes caps the members alive at once (on Linux pids.max, which counts
	// threads).
	Processes int `json:"processes,omitempty"`
}

// IsZero reports whether no cap is asked for.
func (r Resources) IsZero() bool { return r.MemoryBytes == 0 && r.Processes == 0 }

// Spec is r as the spawn's subprocess.Limits.
func (r Resources) Spec() subprocess.Limits {
	return subprocess.Limits{MemoryBytes: r.MemoryBytes, Processes: r.Processes}
}

// Validate refuses a negative cap with ReasonBadLimits.
func (r Resources) Validate() error {
	if r.MemoryBytes < 0 || r.Processes < 0 {
		return herr.Newf(ReasonBadLimits, "resource caps must not be negative (memoryBytes %d, processes %d)", r.MemoryBytes, r.Processes)
	}
	return nil
}

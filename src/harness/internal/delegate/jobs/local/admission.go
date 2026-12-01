package local

import (
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
)

// admit runs the admission checks of DH-D-JOBS-1 in their fixed order:
// closed, spec, kind, owner live, controller attached, capacity. A refusal
// leaves no record, no effect and no goroutine behind.
func (r *Registry) admit(s jobs.Spec) (agent.Agent, error) {
	r.mu.Lock()
	closed, kind := r.closed, r.kinds[s.Kind]
	r.mu.Unlock()
	if closed {
		return nil, jobs.Errorf(jobs.CodeClosed, "registry is closed")
	}
	if s.Run == nil || s.Kind == "" || s.Owner.IsZero() || s.Deadline < 0 || s.OutputLimit < 0 {
		return nil, jobs.Errorf(jobs.CodeInvalid, "kind, owner and run are required; deadline and output limit are not negative")
	}
	if !kind {
		return nil, jobs.Errorf(jobs.CodeUnknownKind, "kind %q is not registered", s.Kind)
	}
	a, err := r.agents.Resolve(s.Owner)
	if err != nil || a.State() != agent.StateLive {
		return nil, jobs.Errorf(jobs.CodeOwnerInactive, "owner %s is not live", s.Owner.Session)
	}
	if !r.controlled(a) {
		return nil, jobs.Errorf(jobs.CodeNoController, "no jobs controller serves %s", s.Owner.Session)
	}
	if err := r.refusal(s); err != nil {
		return nil, err
	}
	return a, nil
}

// controlled reports whether a controller is attached on a's scope chain: at
// or above a's scope context, or in a scope a's scope encloses (the preset
// scope tool.jobs is mounted in, which Bind makes the agent's enclosing one).
func (r *Registry) controlled(a agent.Agent) bool {
	sc := a.Scope()
	if sc == nil {
		return false
	}
	reach := scope.Filter(scope.Of(sc))
	r.mu.Lock()
	defer r.mu.Unlock()
	for c := range r.controllers {
		if sc == c || sc.Within(c.Fiber()) {
			return true
		}
		if !scope.Of(c).IsZero() && reach(c) {
			return true
		}
	}
	return false
}

// refusal is the error of a closed registry or a full owner; nil when s fits.
func (r *Registry) refusal(s jobs.Spec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return jobs.Errorf(jobs.CodeClosed, "registry is closed")
	}
	if n := r.liveLocked(s); n >= r.cfg.MaxConcurrentJobsPerOwner {
		return jobs.Errorf(jobs.CodeCapacity, "%s holds %d running or untold jobs, the cap", s.Owner.Session, n)
	}
	return nil
}

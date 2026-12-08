package engine

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
)

// Admit takes a member slot in the live run the call hosting owns. The run is
// found by its hosting call and owner, which the tool endpoint stamped on the
// nested call from its token, so a script can admit members only to its own
// run.
func (e *Engine) Admit(ctx context.Context, by agent.Ref, hosting string, m workflow.MemberSpec) (workflow.Slot, error) {
	e.mu.Lock()
	var r *run
	for _, c := range e.runs {
		if hosting != "" && c.req.Hosting == hosting && c.req.Owner.Session == by.Session && c.slots != nil {
			r = c
			break
		}
	}
	e.mu.Unlock()
	if r == nil {
		return nil, workflow.Errorf(workflow.CodeNoRun, "no live workflow run is hosted by call %q", hosting)
	}
	select {
	case r.slots <- struct{}{}:
	case <-r.stopping:
		return nil, workflow.Errorf(workflow.CodeNoRun, "run %s is stopping", r.info.ID)
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
	r.mu.Lock()
	switch {
	case closed(r.stopping):
		r.mu.Unlock()
		<-r.slots
		return nil, workflow.Errorf(workflow.CodeNoRun, "run %s is stopping", r.info.ID)
	case r.admitted >= r.maxAgents:
		r.mu.Unlock()
		<-r.slots
		return nil, workflow.Errorf(workflow.CodeAgentCap, "run %s may start at most %d agents", r.info.ID, r.maxAgents)
	}
	r.admitted++
	s := &slot{r: r, seq: r.admitted, spec: m, recorded: make(chan struct{})}
	r.open[s.seq] = s
	r.members.Add(1)
	r.mu.Unlock()
	return s, nil
}

// stopAdmitting closes admission, once; the holders of open slots see it.
func (r *run) stopAdmitting() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping != nil && !closed(r.stopping) {
		close(r.stopping)
	}
}

// settleMembers waits, at most the settle timeout, for every open slot to
// end; a slot still open then is ended cancelled and named as left behind. A
// slot already recording its end is waited for, whatever the timeout: its
// member-end goes before run-end and its recording status into the result.
func (r *run) settleMembers(c workflow.Cleanup) workflow.Cleanup {
	r.mu.Lock()
	n := len(r.open)
	r.mu.Unlock()
	if n == 0 {
		return c
	}
	idle := make(chan struct{})
	go func() { r.members.Wait(); close(idle) }()
	select {
	case <-idle:
		return c
	case <-r.e.clk.After(r.e.cfg.SettleTimeout):
	}
	r.mu.Lock()
	left := make([]*slot, 0, len(r.open))
	for _, s := range r.open {
		left = append(left, s)
	}
	r.mu.Unlock()
	slices.SortFunc(left, func(a, b *slot) int { return cmp.Compare(a.seq, b.seq) })
	var named []string
	for _, s := range left {
		r.mu.Lock()
		ending := s.ending
		r.mu.Unlock()
		if ending {
			// Bounded by recordEnd's own deadline.
			<-s.recorded
			continue
		}
		if child, ok, _ := s.end(workflow.MemberCancelled); ok {
			named = append(named, fmt.Sprintf("member %d (child %s) did not settle", s.seq, child))
		}
	}
	if len(named) == 0 {
		return c
	}
	return workflow.Cleanup{State: workflow.CleanupIncomplete, Survivors: append(slices.Clone(c.Survivors), named...)}
}

// slot is one admitted member; r.mu guards its state.
type slot struct {
	r       *run
	seq     int
	spec    workflow.MemberSpec
	child   string
	started bool
	// ending is set when an end begins; the slot stays open, so the run
	// waits for it, until its member-end is recorded.
	ending bool
	ended  bool
	// recorded is closed once the end, recorded or not, is done.
	recorded chan struct{}
}

var _ workflow.Slot = (*slot)(nil)

func (s *slot) Run() workflow.RunID       { return s.r.info.ID }
func (s *slot) Owner() agent.Ref          { return s.r.req.Owner }
func (s *slot) Hosting() string           { return s.r.req.Hosting }
func (s *slot) Seq() int                  { return s.seq }
func (s *slot) Stopping() <-chan struct{} { return s.r.stopping }
func (s *slot) Ended(outcome string) error {
	_, _, err := s.end(outcome)
	return err
}
func (s *slot) row(outcome string) workflow.Member {
	return workflow.Member{Seq: s.seq, Call: s.spec.Call, Label: s.spec.Label, Phase: s.spec.Phase, Child: s.child, Outcome: outcome}
}

// Started records member-start under the run's record lock, so an end that
// races it, such as the settle timeout's, records member-end only after it,
// and none is appended once run-end is written. The append is bounded by the
// settle timeout, as member-end's is, so it cannot hold run-end indefinitely.
func (s *slot) Started(ctx context.Context, child string) error {
	r := s.r
	r.rec.Lock()
	defer r.rec.Unlock()
	r.mu.Lock()
	if s.started || s.ending || s.ended {
		r.mu.Unlock()
		return workflow.Errorf(workflow.CodeNoRun, "member %d already started or ended", s.seq)
	}
	if r.sealed {
		r.mu.Unlock()
		return workflow.Errorf(workflow.CodeRecordFailed, "workflow/member-start of member %d: run-end is already recorded", s.seq)
	}
	s.started, s.child = true, child
	m := s.row("")
	r.info.Members = append(r.info.Members, m)
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, r.e.cfg.SettleTimeout)
	defer cancel()
	d, err := workflow.MemberStartType.Draft(workflow.MemberStart{RunID: r.info.ID, Member: m})
	if err == nil {
		if _, err = r.req.Log.Append(ctx, d); err == nil {
			_, err = r.req.Log.Flush(ctx)
		}
	}
	if err != nil {
		return workflow.Errorf(workflow.CodeRecordFailed, "workflow/member-start: %v", err)
	}
	r.memberLine("member %d started (%s)", m.Seq, m.Child)
	return nil
}

// end records the member's outcome when it started, then frees its slot, so
// run-end cannot overtake member-end. It reports whether this call ended it,
// with its child, and a member-end that was not recorded, which the run's
// result also carries.
func (s *slot) end(outcome string) (string, bool, error) {
	r := s.r
	r.mu.Lock()
	if s.ending || s.ended {
		r.mu.Unlock()
		return "", false, nil
	}
	s.ending = true
	m, started := s.row(outcome), s.started
	if started {
		if i := slices.IndexFunc(r.info.Members, func(x workflow.Member) bool { return x.Seq == s.seq }); i >= 0 {
			r.info.Members[i] = m
		}
	}
	r.mu.Unlock()
	var err error
	if started {
		err = s.recordEnd(m)
		r.memberLine("member %d ended %s (%s)", m.Seq, m.Outcome, m.Child)
	}
	r.mu.Lock()
	s.ended = true
	delete(r.open, s.seq)
	r.mu.Unlock()
	close(s.recorded)
	<-r.slots
	r.members.Done()
	return s.child, true, err
}

// recordEnd appends member-end, detached from the nested call, which may be
// cancelled, and bounded by the settle timeout. It holds the run's record
// lock, so it either finishes, with its error among the run's, before run-end
// is written, or finds run-end written and appends nothing.
func (s *slot) recordEnd(m workflow.Member) error {
	r := s.r
	r.rec.Lock()
	defer r.rec.Unlock()
	if r.sealed {
		return workflow.Errorf(workflow.CodeRecordFailed, "workflow/member-end of member %d: run-end is already recorded", s.seq)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), r.e.cfg.SettleTimeout)
	defer cancel()
	d, err := workflow.MemberEndType.Draft(workflow.MemberEnd{RunID: r.info.ID, Member: m})
	if err == nil {
		_, err = r.req.Log.Append(ctx, d)
	}
	if err != nil {
		err = workflow.Errorf(workflow.CodeRecordFailed, "workflow/member-end of member %d: %v", s.seq, err)
		r.mu.Lock()
		r.memberErrs = append(r.memberErrs, err.Error())
		r.mu.Unlock()
	}
	return err
}

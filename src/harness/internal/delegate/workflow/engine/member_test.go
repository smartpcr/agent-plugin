package engine_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
)

func memberEnds(t *testing.T, l *fakeLog) []workflow.Member {
	t.Helper()
	var out []workflow.Member
	for _, ev := range l.events() {
		if ev.Type() == workflow.MemberEndType.Name() {
			p, err := workflow.MemberEndType.As(ev)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, p.Member)
		}
	}
	return out
}

// Members are admitted only into the run their call's hosting call owns, up
// to its cap, and each start and end is recorded before run-end.
func TestMembersAreAdmittedWithinTheRunsCap(t *testing.T) {
	r := newRig(t)
	req := r.req()
	req.MaxAgents = 2
	run, err := r.e.Start(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := r.e.Admit(ctx, owner, "call-other", workflow.MemberSpec{}); code(err) != workflow.CodeNoRun {
		t.Fatalf("another hosting call: %v", err)
	}
	if _, err := r.e.Admit(ctx, agent.Ref{Session: "s-other", Incarnation: 1}, "call-1", workflow.MemberSpec{}); code(err) != workflow.CodeNoRun {
		t.Fatalf("another session: %v", err)
	}
	s1, err := r.e.Admit(ctx, owner, "call-1", workflow.MemberSpec{Call: "n-1", Label: "a", Phase: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := r.e.Admit(ctx, owner, "call-1", workflow.MemberSpec{Call: "n-2"})
	if err != nil {
		t.Fatal(err)
	}
	if s1.Owner() != owner || s1.Hosting() != "call-1" || s1.Seq() != 1 || s2.Seq() != 2 || s1.Run() != run.Info().ID {
		t.Fatalf("slots %d %d owner %v hosting %s", s1.Seq(), s2.Seq(), s1.Owner(), s1.Hosting())
	}
	if _, err := r.e.Admit(ctx, owner, "call-1", workflow.MemberSpec{}); code(err) != workflow.CodeAgentCap {
		t.Fatalf("past the cap: %v", err)
	}
	if err := s1.Started(ctx, "s-c1"); err != nil {
		t.Fatal(err)
	}
	if err := s2.Started(ctx, "s-c2"); err != nil {
		t.Fatal(err)
	}
	s1.Ended(workflow.MemberCompleted)
	s1.Ended(workflow.MemberFailed)
	if ms := run.Info().Members; len(ms) != 2 || ms[0].Outcome != workflow.MemberCompleted || ms[0].Child != "s-c1" || ms[0].Label != "a" || ms[1].Outcome != "" {
		t.Fatalf("members %+v", ms)
	}
	s2.Ended(workflow.MemberFailed)
	r.tree.exit(0)
	res := settled(t, run)
	if res.Stop != workflow.StopCompleted || res.AgentsStarted != 2 || res.Cleanup.State != workflow.CleanupComplete {
		t.Fatalf("result %+v", res)
	}
	want := []string{"workflow/run-start", "workflow/member-start", "workflow/member-start", "workflow/member-end", "workflow/member-end", "workflow/run-end"}
	if got := r.log.types(); !slices.Equal(got, want) {
		t.Fatalf("events %v", got)
	}
	if ends := memberEnds(t, r.log); ends[0].Outcome != workflow.MemberCompleted || ends[1].Outcome != workflow.MemberFailed {
		t.Fatalf("member ends %+v", ends)
	}
	if _, err := r.e.Admit(ctx, owner, "call-1", workflow.MemberSpec{}); code(err) != workflow.CodeNoRun {
		t.Fatalf("after the run: %v", err)
	}
}

// At most MaxConcurrentAgents members hold a slot; the next waits for one to
// end, and a member that never started is not recorded.
func TestConcurrentMembersAreBounded(t *testing.T) {
	r := newRig(t)
	run, err := r.e.Start(context.Background(), r.req())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var held []workflow.Slot
	for range 3 {
		s, err := r.e.Admit(ctx, owner, "call-1", workflow.MemberSpec{})
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, s)
	}
	got := make(chan error, 1)
	go func() {
		s, err := r.e.Admit(ctx, owner, "call-1", workflow.MemberSpec{})
		if err == nil {
			s.Ended(workflow.MemberCancelled)
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("a fourth member was admitted while three ran: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	held[0].Ended(workflow.MemberCancelled)
	if err := <-got; err != nil {
		t.Fatal(err)
	}
	held[1].Ended(workflow.MemberCancelled)
	held[2].Ended(workflow.MemberCancelled)
	r.tree.exit(0)
	if res := settled(t, run); res.AgentsStarted != 0 {
		t.Fatalf("result %+v", res)
	}
	if got := r.log.types(); !slices.Equal(got, []string{"workflow/run-start", "workflow/run-end"}) {
		t.Fatalf("events %v", got)
	}
}

// A stopping run admits no member, tells the holders, waits for them to end
// and records their endings before run-end.
func TestStoppingRunEndsItsMembersFirst(t *testing.T) {
	r := newRig(t)
	run, err := r.e.Start(context.Background(), r.req())
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.e.Admit(context.Background(), owner, "call-1", workflow.MemberSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Started(context.Background(), "s-c1"); err != nil {
		t.Fatal(err)
	}
	go func() {
		<-s.Stopping()
		s.Ended(workflow.MemberCancelled)
	}()
	run.Cancel(errors.New("operator stop"))
	<-s.Stopping()
	if _, err := r.e.Admit(context.Background(), owner, "call-1", workflow.MemberSpec{}); code(err) != workflow.CodeNoRun {
		t.Fatalf("admitted while stopping: %v", err)
	}
	waitFor(t, "the grace wait", func() bool { return r.clk.waiting(grace) })
	r.clk.Advance(grace)
	res := settled(t, run)
	if res.Stop != workflow.StopCancelled || res.Cleanup.State != workflow.CleanupComplete || len(res.Members) != 1 || res.Members[0].Outcome != workflow.MemberCancelled {
		t.Fatalf("result %+v", res)
	}
	want := []string{"workflow/run-start", "workflow/member-start", "workflow/member-end", "workflow/run-end"}
	if got := r.log.types(); !slices.Equal(got, want) {
		t.Fatalf("events %v", got)
	}
}

// A member that does not end within the settle timeout is ended cancelled,
// named in the cleanup, and its holder's late end records nothing.
func TestMemberThatDoesNotSettleIsNamed(t *testing.T) {
	r := newRig(t)
	run, err := r.e.Start(context.Background(), r.req())
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.e.Admit(context.Background(), owner, "call-1", workflow.MemberSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Started(context.Background(), "s-c1"); err != nil {
		t.Fatal(err)
	}
	run.Cancel(nil)
	waitFor(t, "the run to settle", func() bool {
		r.clk.Advance(30 * time.Second)
		select {
		case <-run.Done():
			return true
		default:
			return false
		}
	})
	res := run.Result()
	if res.Cleanup.State != workflow.CleanupIncomplete || !slices.Contains(res.Cleanup.Survivors, "member 1 (child s-c1) did not settle") {
		t.Fatalf("cleanup %+v", res.Cleanup)
	}
	s.Ended(workflow.MemberCompleted)
	ends := memberEnds(t, r.log)
	if len(ends) != 1 || ends[0].Outcome != workflow.MemberCancelled {
		t.Fatalf("member ends %+v", ends)
	}
	if got := r.log.types(); got[len(got)-1] != "workflow/run-end" {
		t.Fatalf("events %v", got)
	}
}

// The last member's end is recorded before run-end: while its member-end
// append is held, the run waits, within the settle timeout and past it, and
// the result carries how that recording went.
func TestRunEndWaitsForTheLastMemberEnd(t *testing.T) {
	for _, tc := range []struct {
		name         string
		pastTimeout  bool
		fail         bool
		want         []string
		recordErrHas string
	}{
		{name: "within the settle timeout",
			want: []string{"workflow/run-start", "workflow/member-start", "workflow/member-end", "workflow/run-end"}},
		{name: "released after the settle timeout", pastTimeout: true,
			want: []string{"workflow/run-start", "workflow/member-start", "workflow/member-end", "workflow/run-end"}},
		{name: "failed after the settle timeout", pastTimeout: true, fail: true,
			want:         []string{"workflow/run-start", "workflow/member-start", "workflow/run-end"},
			recordErrHas: "workflow/member-end of member 1: log closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			run, err := r.e.Start(context.Background(), r.req())
			if err != nil {
				t.Fatal(err)
			}
			s, err := r.e.Admit(context.Background(), owner, "call-1", workflow.MemberSpec{})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Started(context.Background(), "s-c1"); err != nil {
				t.Fatal(err)
			}
			r.log.mu.Lock()
			r.log.holdType, r.log.held, r.log.release = workflow.MemberEndType.Name(), make(chan struct{}), make(chan struct{})
			if tc.fail {
				r.log.failType = workflow.MemberEndType.Name()
			}
			held, release := r.log.held, r.log.release
			r.log.mu.Unlock()
			ended := make(chan error, 1)
			go func() { ended <- s.Ended(workflow.MemberCompleted) }()
			<-held
			r.tree.exit(0)
			if tc.pastTimeout {
				waitFor(t, "the settle wait", func() bool { return r.clk.waiting(30 * time.Second) })
				r.clk.Advance(time.Hour)
			}
			select {
			case <-run.Done():
				t.Fatalf("the run settled while member-end was being recorded: %v", r.log.types())
			case <-time.After(200 * time.Millisecond):
			}
			close(release)
			err = <-ended
			if (err != nil) != tc.fail {
				t.Fatalf("ended: %v", err)
			}
			res := settled(t, run)
			if tc.recordErrHas == "" && res.RecordError != "" || !strings.Contains(res.RecordError, tc.recordErrHas) {
				t.Fatalf("record error %q", res.RecordError)
			}
			if res.Cleanup.State != workflow.CleanupComplete {
				t.Fatalf("cleanup %+v", res.Cleanup)
			}
			if got := r.log.types(); !slices.Equal(got, tc.want) {
				t.Fatalf("events %v", got)
			}
		})
	}
}

// A member-end that is not recorded is the holder's error and the run's
// record error, though run-end itself is recorded.
func TestMemberEndFailureIsReported(t *testing.T) {
	r := newRig(t)
	run, err := r.e.Start(context.Background(), r.req())
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.e.Admit(context.Background(), owner, "call-1", workflow.MemberSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Started(context.Background(), "s-c1"); err != nil {
		t.Fatal(err)
	}
	r.log.mu.Lock()
	r.log.failType = workflow.MemberEndType.Name()
	r.log.mu.Unlock()
	if err := s.Ended(workflow.MemberCompleted); code(err) != workflow.CodeRecordFailed || !strings.Contains(err.Error(), "member-end of member 1") {
		t.Fatalf("ended: %v", err)
	}
	if err := s.Ended(workflow.MemberCompleted); err != nil {
		t.Fatalf("second end: %v", err)
	}
	r.tree.exit(0)
	res := settled(t, run)
	if !strings.Contains(res.RecordError, "workflow/member-end of member 1: log closed") {
		t.Fatalf("record error %q", res.RecordError)
	}
	if got := r.log.types(); !slices.Equal(got, []string{"workflow/run-start", "workflow/member-start", "workflow/run-end"}) {
		t.Fatalf("events %v", got)
	}
}

// DH-D-PTC-6: a background run's job output gets its narration and a line
// for each member's start and end, and its run-start names the job.
//
//dsh:test DH-T-PTC-13
func TestBackgroundRunOutputsNarrationAndMemberLines(t *testing.T) {
	r := newRig(t)
	q := r.req()
	var mu sync.Mutex
	var lines []string
	q.JobID = "workflow-1"
	q.Output = func(line string) { mu.Lock(); lines = append(lines, line); mu.Unlock() }
	run, err := r.e.Start(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	r.tree.launch.Narrate("phase 1")
	s, err := r.e.Admit(context.Background(), owner, "call-1", workflow.MemberSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Started(context.Background(), "s-c1"); err != nil {
		t.Fatal(err)
	}
	s.Ended(workflow.MemberCompleted)
	r.tree.exit(0)
	settled(t, run)
	mu.Lock()
	got := slices.Clone(lines)
	mu.Unlock()
	want := []string{"phase 1", "member 1 started (s-c1)", "member 1 ended completed (s-c1)"}
	if !slices.Equal(got, want) {
		t.Fatalf("job output %q, want %q", got, want)
	}
	var runs workflow.Runs
	for _, ev := range r.log.events() {
		runs, _ = workflow.ApplyRuns(runs, ev)
	}
	if row, ok := runs.Run(run.Info().ID); !ok || !row.Background || row.JobID != "workflow-1" {
		t.Fatalf("row %+v", row)
	}
}

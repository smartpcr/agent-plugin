package jobtools_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs"
	jobtools "github.com/smartpcr/agent-plugin/src/harness/internal/delegate/jobs/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/steer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// stub is a one-job registry: out is unread output from cursor, settled ends
// the job, and Wait blocks until it does.
type stub struct {
	jobs.Registry
	mu      sync.Mutex
	out     string
	cursor  int
	settled *jobs.Settlement
	done    chan struct{}
	label   string
	killed  string
	// waiting is closed when Wait is first entered, after the steer watch is armed.
	waiting chan struct{}
	once    sync.Once
}

func newStub(out string) *stub {
	return &stub{out: out, done: make(chan struct{}), waiting: make(chan struct{}), label: "make"}
}

func (s *stub) view() jobs.View {
	v := jobs.View{ID: "j1", Kind: "shell", Label: s.label, Status: jobs.StatusRunning, Settled: s.settled,
		Written: int64(len(s.out)), Unread: int64(len(s.out) - s.cursor)}
	if s.settled != nil {
		v.Status = s.settled.Status
	}
	return v
}

func (s *stub) Get(jobs.ID, jobs.Caller) (jobs.View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.view(), nil
}

func (s *stub) List(jobs.Caller) []jobs.View { return []jobs.View{s.view()} }

func (s *stub) Peek(id jobs.ID, _ jobs.Caller) (jobs.Read, jobs.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	from, to := int64(s.cursor), int64(len(s.out))
	return jobs.Read{From: from, To: to, Text: []byte(s.out[from:]), Status: s.view().Status}, jobs.Token{ID: id, From: from, To: to}, nil
}

func (s *stub) Commit(_ jobs.ID, t jobs.Token) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursor = int(t.To)
	return nil
}

func (s *stub) settle(st jobs.Status) {
	s.mu.Lock()
	s.settled = &jobs.Settlement{Status: st}
	s.mu.Unlock()
	close(s.done)
}

func (s *stub) Wait(ctx context.Context, _ jobs.ID, _ jobs.Caller) (jobs.View, error) {
	s.once.Do(func() { close(s.waiting) })
	select {
	case <-s.done:
		return s.Get("", jobs.Caller{})
	case <-ctx.Done():
		return jobs.View{}, ctx.Err()
	}
}

func (s *stub) Kill(_ jobs.ID, _ jobs.Caller, reason string) (jobs.KillResult, error) {
	s.mu.Lock()
	s.killed = reason
	s.mu.Unlock()
	return jobs.KillResult{View: s.view()}, nil
}

func inbox(t *testing.T) *agent.Inbox {
	t.Helper()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	h, err := session.NewService(root, memstore.New(), session.Config{}).
		Create(context.Background(), nil, session.CreateOptions{Header: session.Header{ID: "s-tools"}})
	if err != nil {
		t.Fatal(err)
	}
	in, err := agent.OpenInbox(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

var run = tools.Run{CallID: "c1", Agent: agent.Ref{Session: "s-tools"}}

// The three tools' results and bounds: job_output consumes once and carries
// the result once; job_list runs in parallel and the other two exclusively,
// with labels cut at 120 characters; a wait longer than the cap is clamped.
//
//dsh:test DH-T-JOBS-6
func TestJobTools(t *testing.T) {
	ctx := context.Background()
	reg := newStub("line 1\n")
	set := jobtools.New(reg, jobtools.Config{MaxWaitTimeout: 30 * time.Millisecond}, nil, nil)

	out, err := set.Output(ctx, jobtools.OutputIn{JobID: "j1"}, run)
	if err != nil || out.Output != "line 1\n[status: running]" || out.Result != "" {
		t.Fatalf("first read %+v %v", out, err)
	}
	if out, _ = set.Output(ctx, jobtools.OutputIn{JobID: "j1"}, run); out.Output != "(no new output)\n[status: running]" {
		t.Fatalf("second read %+v", out)
	}
	start := time.Now()
	out, err = set.Output(ctx, jobtools.OutputIn{JobID: "j1", Wait: true, TimeoutMs: 3_600_000}, run)
	if err != nil || !out.TimedOut || time.Since(start) > 5*time.Second {
		t.Fatalf("a wait past the cap %+v %v after %v", out, err, time.Since(start))
	}
	if got := set.WaitFor(jobtools.OutputIn{TimeoutMs: 3_600_000}); got != 30*time.Millisecond {
		t.Fatalf("clamped wait %v", got)
	}
	reg.settle(jobs.StatusCompleted)
	if out, _ = set.Output(ctx, jobtools.OutputIn{JobID: "j1"}, run); out.Result != "completed" || out.Status != "completed" {
		t.Fatalf("first read after settlement %+v", out)
	}
	if out, _ = set.Output(ctx, jobtools.OutputIn{JobID: "j1"}, run); out.Result != "" {
		t.Fatalf("the result came twice: %+v", out)
	}

	reg.label = strings.Repeat("é", 200)
	l, err := set.List(ctx, struct{}{}, run)
	if err != nil || !strings.HasPrefix(l.Jobs, "j1 shell completed ") || len([]rune(l.Jobs)) != len("j1 shell completed ")+jobtools.MaxLabel {
		t.Fatalf("list %q %v", l.Jobs, err)
	}
	if k, err := set.Kill(ctx, jobtools.KillIn{JobID: "j1", Reason: "enough"}, run); err != nil || k.Status != "completed" || reg.killed != "enough" {
		t.Fatalf("kill %+v %v", k, err)
	}

	for _, d := range set.Declarations() {
		if err := d.Err(); err != nil {
			t.Fatalf("%s: %v", d.Name(), err)
		}
		args := map[string]string{jobtools.OutputName: `{"job_id":"j1"}`, jobtools.ListName: `{}`, jobtools.KillName: `{"job_id":"j1"}`}[d.Name()]
		if free := d.Classify([]byte(args)).IsFree(); free != (d.Name() == jobtools.ListName) {
			t.Fatalf("%s free=%v", d.Name(), free)
		}
	}
}

// DH-S-47 step 47.6: job_list, which dsh tool describe prints, states the
// execution limit the known-limits page publishes.
func TestJobListSaysJobsEndWithTheHost(t *testing.T) {
	set := jobtools.New(newStub(""), jobtools.Config{}, nil, nil)
	for _, d := range set.Declarations() {
		if d.Name() == jobtools.ListName {
			if !strings.Contains(d.Description(), "Jobs and terminals end with the host") {
				t.Fatalf("job_list description %q", d.Description())
			}
			return
		}
	}
	t.Fatal("no job_list declaration")
}

// A user message releases a waiting job_output; a job notice does not.
//
//dsh:test DH-T-JOBS-8
func TestJobOutputReleasedByUserSteer(t *testing.T) {
	ctx := context.Background()
	reg := newStub("")
	in := inbox(t)
	var w steer.Watches
	t.Cleanup(w.Close)
	set := jobtools.New(reg, jobtools.Config{}, func(agent.Ref) *agent.Inbox { return in }, &w)
	type res struct {
		out jobtools.OutputOut
		err error
	}
	got := make(chan res, 1)
	go func() {
		out, err := set.Output(ctx, jobtools.OutputIn{JobID: "j1", Wait: true}, run)
		got <- res{out, err}
	}()
	select {
	case <-reg.waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("job_output never waited on the job")
	}
	if _, err := in.Send(ctx, agent.ListNextTurn, agent.InboxMessage{ID: "n1", Source: "job", Text: "other job"}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-got:
		t.Fatalf("a job notice released the wait: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := in.Send(ctx, agent.ListNextTurn, agent.InboxMessage{ID: "u1", Source: agent.SourceUser, Text: "stop"}); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-got:
		if r.err != nil || !r.out.Steered || r.out.TimedOut {
			t.Fatalf("steered read %+v %v", r.out, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a user message did not release the wait")
	}
}

package ralph

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

const (
	goOn    = `{"status":"continue","summary":"part one","evidence":[],"nextSteps":["part two"],"blocker":""}`
	allDone = `{"status":"complete","summary":"all of it","evidence":["tests pass"],"nextSteps":[],"blocker":""}`
	stuck   = `{"status":"blocked","summary":"half","evidence":[],"nextSteps":[],"blocker":"no licence key"}`
)

// scripted is a runtime whose children settle with results in turn, the last one
// for every child after it; a nil result hangs until the child is disposed, and
// then settles with stopped. A disposal takes closing.
type scripted struct {
	subagent.Runtime
	results  []*subagent.Result
	stopped  subagent.Result
	closing  time.Duration
	specs    []subagent.Spec
	disposed int
	open     int
}

func (s *scripted) Start(_ *cordis.Context, sp subagent.Spec) (subagent.Activation, error) {
	if s.open != 0 {
		return nil, errors.New("two children at once")
	}
	s.open++
	s.specs = append(s.specs, sp)
	return &child{s: s, r: s.results[min(len(s.specs), len(s.results))-1], gone: make(chan struct{})}, nil
}

type child struct {
	subagent.Activation
	s    *scripted
	r    *subagent.Result
	gone chan struct{}
}

func (c *child) Child() session.ID { return "ses_child" }

func (c *child) Result(ctx context.Context) (subagent.Result, error) {
	if c.r == nil {
		select {
		case <-c.gone:
			return c.s.stopped, nil
		case <-ctx.Done():
			return subagent.Result{}, ctx.Err()
		}
	}
	return *c.r, nil
}

func (c *child) Dispose(ctx context.Context) error {
	<-time.After(c.s.closing)
	c.s.disposed++
	c.s.open--
	close(c.gone)
	return ctx.Err()
}

func says(out string) *subagent.Result {
	return &subagent.Result{Stop: subagent.StopCompleted, Output: out, Cleanup: subagent.CleanupOK, Usage: &vocab.Usage{Input: 60, Output: 40}}
}

func failed(why string) *subagent.Result {
	return &subagent.Result{Stop: subagent.StopError, Diagnostic: why, Cleanup: subagent.CleanupOK}
}

func loop(t *testing.T, c Config, s *scripted) *Loop {
	t.Helper()
	c, err := c.withDefaults()
	if err != nil {
		t.Fatal(err)
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	root.Loggers().AddExporter(&cordis.MemoryExporter{})
	t.Cleanup(root.Dispose)
	return &Loop{cfg: c, rt: s, owner: root, route: func(string, *subagent.Spec) error { return nil },
		used: func(context.Context, session.ID) (int64, error) { return 0, errors.New("no log") }}
}

var caller = tools.Run{CallID: "call-1", Agent: agent.Ref{Session: "lead", Incarnation: 1}}

// spent is r with the use of one child.
func spent(r *subagent.Result) *subagent.Result {
	r.Usage = &vocab.Usage{Input: 60, Output: 40}
	return r
}

// A retry is a child too: none starts once the tries before it used the budget.
func TestTokenBudgetStopsARetry(t *testing.T) {
	for name, c := range map[string]struct {
		max     int64
		results []*subagent.Result
		rounds  int
		last    bool
	}{
		"failed child":           {100, []*subagent.Result{spent(failed("crash")), says(allDone)}, 1, false},
		"malformed report":       {100, []*subagent.Result{says("not a report"), says(allDone)}, 1, false},
		"with an earlier report": {200, []*subagent.Result{says(goOn), spent(failed("crash")), says(allDone)}, 2, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := &scripted{results: c.results}
			out, err := loop(t, Config{MaxTokens: c.max}, s).Run(t.Context(), In{Objective: "x"}, caller)
			if err != nil || out.Outcome != OutcomeBudgetLimited || out.Bound != BoundTokens || out.RoundsStarted != c.rounds || (out.LastReport != nil) != c.last {
				t.Errorf("out = %+v, %v; want budget-limited by tokens in round %d", out, err, c.rounds)
			}
			if len(s.specs) != len(c.results)-1 || s.disposed != len(s.specs) {
				t.Errorf("%d children, %d disposed; want %d and no retry", len(s.specs), s.disposed, len(c.results)-1)
			}
		})
	}
}

func TestOutcomes(t *testing.T) {
	for name, c := range map[string]struct {
		cfg     Config
		results []*subagent.Result
		want    Out
		starts  int
	}{
		"complete":            {Config{}, []*subagent.Result{says(goOn), says(allDone)}, Out{Outcome: OutcomeComplete, RoundsStarted: 2}, 2},
		"blocked":             {Config{}, []*subagent.Result{says(stuck)}, Out{Outcome: OutcomeBlocked, RoundsStarted: 1}, 1},
		"round budget":        {Config{MaxRounds: 3}, []*subagent.Result{says(goOn)}, Out{Outcome: OutcomeBudgetLimited, Bound: BoundRounds, RoundsStarted: 3}, 3},
		"token budget":        {Config{MaxTokens: 150}, []*subagent.Result{says(goOn)}, Out{Outcome: OutcomeBudgetLimited, Bound: BoundTokens, RoundsStarted: 2}, 2},
		"failed child, retry": {Config{}, []*subagent.Result{failed("crash"), says(allDone)}, Out{Outcome: OutcomeComplete, RoundsStarted: 1}, 2},
		"bad report, retry":   {Config{}, []*subagent.Result{says(`{"status":"complete","summary":"x"}`), says(allDone)}, Out{Outcome: OutcomeComplete, RoundsStarted: 1}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			s := &scripted{results: c.results}
			out, err := loop(t, c.cfg, s).Run(t.Context(), In{Objective: "ship it"}, caller)
			if err != nil {
				t.Fatal(err)
			}
			if out.Outcome != c.want.Outcome || out.Bound != c.want.Bound || out.RoundsStarted != c.want.RoundsStarted || out.LastReport == nil || out.Note == "" {
				t.Errorf("out = %+v; want %+v with a report and the note", out, c.want)
			}
			if len(s.specs) != c.starts || s.disposed != c.starts {
				t.Errorf("%d children, %d disposed; want %d", len(s.specs), s.disposed, c.starts)
			}
			for _, sp := range s.specs {
				if sp.Creator != caller.Agent || sp.ToolCall != caller.CallID || sp.Notify || sp.Resume || !strings.Contains(sp.Prompt, "ship it") {
					t.Errorf("spec = %+v", sp)
				}
			}
		})
	}
}

// under is r of an external child confined as c.
func under(c subagent.Confined, r *subagent.Result) *subagent.Result {
	r.Confined = c
	return r
}

// The caller is told the weakest confinement any child had, a failed try's
// included, whether the run ends with a result or an error.
func TestRunReportsTheWeakestConfinement(t *testing.T) {
	const full, partial, product = subagent.ConfinedFull, subagent.ConfinedPartial, subagent.ConfinedByProduct
	for name, c := range map[string]struct {
		cfg     Config
		results []*subagent.Result
		want    subagent.Confined
	}{
		"local":          {Config{}, []*subagent.Result{says(allDone)}, ""},
		"full":           {Config{}, []*subagent.Result{under(full, says(allDone))}, full},
		"earlier round":  {Config{}, []*subagent.Result{under(partial, says(goOn)), under(full, says(allDone))}, partial},
		"failed try":     {Config{}, []*subagent.Result{under(product, failed("crash")), under(partial, says(allDone))}, product},
		"budget-limited": {Config{MaxRounds: 1}, []*subagent.Result{under(product, says(goOn))}, product},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := loop(t, c.cfg, &scripted{results: c.results}).Run(t.Context(), In{Objective: "x"}, caller)
			if err != nil || out.Confined != c.want {
				t.Errorf("out = %+v, %v; want confined %q", out, err, c.want)
			}
		})
	}
	_, err := loop(t, Config{}, &scripted{results: []*subagent.Result{under(product, failed("crash"))}}).Run(t.Context(), In{Objective: "x"}, caller)
	if !errors.Is(err, ErrRound) || !strings.Contains(err.Error(), "confined: by-product") {
		t.Errorf("Run = %v; want ErrRound with the confinement", err)
	}
	synctest.Test(t, func(t *testing.T) {
		s := &scripted{results: []*subagent.Result{nil}, stopped: *under(product, failed("stopped"))}
		out, err := loop(t, Config{}, s).Run(t.Context(), In{Objective: "x"}, caller)
		if err != nil || out.Bound != BoundTime || out.Confined != product {
			t.Errorf("out = %+v, %v; want the time bound and the stopped child's confinement", out, err)
		}
	})
}

// A round gets the previous report and its number, and a retry the same ones.
func TestHandoff(t *testing.T) {
	s := &scripted{results: []*subagent.Result{says(goOn), failed("crash"), says(allDone)}}
	if _, err := loop(t, Config{}, s).Run(t.Context(), In{Objective: "ship it", MaxRounds: 5}, caller); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.specs[0].Prompt, "part two") || !strings.Contains(s.specs[0].Prompt, "round 1 of at most 5") {
		t.Errorf("first round's prompt: %s", s.specs[0].Prompt)
	}
	if !strings.Contains(s.specs[1].Prompt, goOn) || !strings.Contains(s.specs[1].Prompt, "round 2 of at most 5") || s.specs[2].Prompt != s.specs[1].Prompt {
		t.Errorf("second round's prompt and its retry's:\n%s\n---\n%s", s.specs[1].Prompt, s.specs[2].Prompt)
	}
}

func TestRunFails(t *testing.T) {
	zero := 0
	stray := failed("stopped")
	stray.Cleanup = subagent.CleanupFailed
	silent := says(goOn)
	silent.Usage = nil
	for name, c := range map[string]struct {
		cfg     Config
		in      In
		results []*subagent.Result
		starts  int
		want    []string
	}{
		"twice":              {Config{}, In{Objective: "x"}, []*subagent.Result{says(goOn), failed("crash")}, 3, []string{"round 2 failed", "crash", "part one"}},
		"no retries":         {Config{RoundRetries: &zero}, In{Objective: "x"}, []*subagent.Result{failed("crash")}, 1, []string{"round 1 failed", "no round reported"}},
		"child left over":    {Config{}, In{Objective: "x"}, []*subagent.Result{stray, says(allDone)}, 1, []string{"could not be stopped"}},
		"use unknown":        {Config{MaxTokens: 10}, In{Objective: "x"}, []*subagent.Result{silent}, 1, []string{"completed", "is unknown"}},
		"report too long":    {Config{MaxHandoffBytes: 256}, In{Objective: "x"}, []*subagent.Result{says(strings.Repeat(" ", 200) + goOn)}, 2, []string{"over 256"}},
		"no objective":       {Config{}, In{Objective: " "}, nil, 0, []string{"objective"}},
		"over the round cap": {Config{MaxRounds: 3}, In{Objective: "x", MaxRounds: 4}, nil, 0, []string{"from 1 to 3"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := &scripted{results: c.results}
			_, err := loop(t, c.cfg, s).Run(t.Context(), c.in, caller)
			if err == nil || len(s.specs) != c.starts {
				t.Fatalf("Run = %v after %d children; want an error after %d", err, len(s.specs), c.starts)
			}
			if c.starts > 0 && !errors.Is(err, ErrRound) {
				t.Errorf("Run = %v; want ErrRound", err)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("Run = %v; want %q in it", err, w)
				}
			}
		})
	}
}

// The time bound stops the open round's child and keeps the last report; a
// cancelled call stops it too and is an error. Neither is retried.
func TestHangingRound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &scripted{results: []*subagent.Result{says(goOn), nil}}
		start := time.Now()
		out, err := loop(t, Config{}, s).Run(t.Context(), In{Objective: "x"}, caller)
		if err != nil || out.Outcome != OutcomeBudgetLimited || out.Bound != BoundTime || out.RoundsStarted != 2 || out.LastReport == nil || out.LastReport.Summary != "part one" {
			t.Errorf("out = %+v, %v; want budget-limited by time in round 2 with round 1's report", out, err)
		}
		if took := time.Since(start); took != 4*time.Hour || s.disposed != 2 || s.specs[1].TimeLimit != 4*time.Hour {
			t.Errorf("took %s, %d disposed, limit %s", took, s.disposed, s.specs[1].TimeLimit)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		s := &scripted{results: []*subagent.Result{nil}}
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, err := loop(t, Config{}, s).Run(ctx, In{Objective: "x"}, caller); !errors.Is(err, context.DeadlineExceeded) || s.disposed != 1 || len(s.specs) != 1 {
			t.Errorf("Run = %v, %d disposed of %d; want the cancellation, one child, disposed", err, s.disposed, len(s.specs))
		}
	})
}

// A round the time bound came before is not counted as started.
func TestTimeEndsBetweenRounds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &scripted{results: []*subagent.Result{says(goOn)}, closing: 5 * time.Hour}
		out, err := loop(t, Config{}, s).Run(t.Context(), In{Objective: "x"}, caller)
		if err != nil || out.Outcome != OutcomeBudgetLimited || out.Bound != BoundTime || out.RoundsStarted != 1 || out.LastReport == nil {
			t.Errorf("out = %+v, %v; want budget-limited by time after round 1 with its report", out, err)
		}
		if len(s.specs) != 1 || s.disposed != 1 {
			t.Errorf("%d children, %d disposed; want 1", len(s.specs), s.disposed)
		}
	})
}

// A child that outlives its stop is the run's error, whether the time bound or
// the caller stopped it: it may still be writing to the workspace.
func TestChildOutlivesItsStop(t *testing.T) {
	for name, limit := range map[string]time.Duration{"time bound": 5 * time.Hour, "cancelled": time.Minute} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &scripted{results: []*subagent.Result{says(goOn), nil},
					stopped: subagent.Result{Stop: subagent.StopAborted, Diagnostic: "pid 7 is still there", Cleanup: subagent.CleanupFailed}}
				ctx, cancel := context.WithTimeout(t.Context(), limit)
				defer cancel()
				out, err := loop(t, Config{}, s).Run(ctx, In{Objective: "x"}, caller)
				if !errors.Is(err, ErrChildLeft) || !errors.Is(err, ErrRound) || !errors.Is(err, context.DeadlineExceeded) || out.Outcome != "" {
					t.Fatalf("Run = %+v, %v; want ErrChildLeft with why the round ended, and no outcome", out, err)
				}
				for _, w := range []string{"round 2 failed", "pid 7 is still there", "part one"} {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("Run = %v; want %q in it", err, w)
					}
				}
				if len(s.specs) != 2 || s.disposed != 2 {
					t.Errorf("%d children, %d disposed; want 2 and no retry", len(s.specs), s.disposed)
				}
			})
		})
	}
}

func TestReportRules(t *testing.T) {
	for raw, ok := range map[string]bool{
		goOn: true, allDone: true, stuck: true,
		`{"status":"continue","summary":"x","nextSteps":[]}`:                        false,
		`{"status":"continue","summary":"x","nextSteps":["y"],"blocker":"z"}`:       false,
		`{"status":"complete","summary":"x","evidence":[]}`:                         false,
		`{"status":"complete","summary":"x","evidence":["e"],"nextSteps":["more"]}`: false,
		`{"status":"complete","summary":" ","evidence":["e"]}`:                      false,
		`{"status":"complete","summary":"x","evidence":[" "]}`:                      false,
		`{"status":"blocked","summary":"x","blocker":" "}`:                          false,
		`{"status":"done","summary":"x"}`:                                           false,
	} {
		var r Report
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		if err := r.check(); (err == nil) != ok {
			t.Errorf("check(%s) = %v; want ok %t", raw, err, ok)
		}
	}
}

func TestResultIsBounded(t *testing.T) {
	r := &Report{Status: "complete", Summary: strings.Repeat("é<", 4000), Evidence: []string{strings.Repeat("e", 4000)}, NextSteps: []string{}}
	got, cut := fit(r, 1024)
	raw, _ := json.Marshal(got)
	if !cut || len(raw) > 1024 || got.Summary == "" || !strings.HasPrefix(r.Summary, got.Summary) || len(r.Evidence) != 1 {
		t.Errorf("fit = %d bytes, cut %t, summary %d bytes", len(raw), cut, len(got.Summary))
	}
}

func TestConfigRefusals(t *testing.T) {
	minus := -1
	for name, c := range map[string]Config{"fork": {Provider: "fork"}, "rounds": {MaxRounds: -1}, "retries": {RoundRetries: &minus}, "handoff": {MaxHandoffBytes: 10}} {
		if _, err := c.withDefaults(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

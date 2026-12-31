package report_test

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/meter"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	tkmodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/timeline/report"
)

var bg = context.Background()

const route vocab.RouteID = "timeline-test"

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// probe runs check when the runtime dispatches an attempt, before the model does.
// A call whose controls the route limits refuses is refused. prepare runs at each
// preparation: a report's composition makes the first, its call the second. cap
// bounds the route's calls in flight.
type probe struct {
	inner   *tkmodel.Scripted
	check   func(context.Context)
	limits  *llm.Route
	prepare func()
	cap     int
}

func (p probe) Prepare(ctx context.Context, r vocab.RouteID, m string, cfg vocab.CallConfig) (llm.Call, error) {
	if p.prepare != nil {
		p.prepare()
	}
	if p.limits != nil {
		var f *vocab.Failure
		if _, err := p.limits.Adapter.Prepare(ctx, p.limits.ID, m, cfg); errors.As(err, &f) && f.Code == vocab.CodeUnsupportedOption {
			return nil, err
		}
	}
	c, err := p.inner.Prepare(ctx, r, m, cfg)
	return probeCall{c, p.check}, err
}

type probeCall struct {
	llm.Call
	check func(context.Context)
}

func (c probeCall) Attempt(ctx context.Context, req session.Request) iter.Seq2[vocab.Chunk, error] {
	c.check(ctx)
	return c.Call.Attempt(ctx, req)
}

// rig is one process over the sqlite home at path with a reporter attached.
type rig struct {
	svc  session.Service
	tree *timeline.Service
	r    *report.Reporter
	// again attaches a second reporter, as a configuration change does.
	again func() *report.Reporter
	stop  func()
}

func start(t *testing.T, path string, cfg report.Config, model probe) rig {
	t.Helper()
	root := cordis.New()
	rt := llm.New(llm.WithInterception(root))
	tkmodel.RegisterRoute(t, rt, llm.Route{ID: route, Adapter: model, Models: []llm.Model{{Name: "m1"}}, MaxConcurrent: model.cap})
	reg := views.New()
	st := must(sqlite.Open(bg, path))
	svc := session.NewService(root, st, session.Config{Folder: reg})
	tree := must(timeline.New(reg, timeline.Config{}, nil))
	r := must(report.New(reg, tree, rt, cfg))
	if err := r.Attach(root, svc); err != nil {
		t.Fatal(err)
	}
	return rig{svc: svc, tree: tree, r: r, again: func() *report.Reporter {
		r := must(report.New(reg, tree, rt, cfg))
		must(0, r.Attach(root, svc))
		return r
	}, stop: func() {
		r.Close()
		root.Dispose()
		if err := st.Close(bg); err != nil {
			t.Error(err)
		}
	}}
}

// work opens a turn on the route with one thing said.
func work(h session.Session, turn int, said string) {
	m := must(vocab.RestoreMessage("u"+said, vocab.RoleUser, nil, vocab.TextBlock(said)))
	must(h.AppendGroup(bg, []event.Draft{must(event.RequestHeader.Draft(event.RequestHeaderPayload{Route: route})),
		must(event.TurnStartType.Draft(event.TurnStart{Turn: turn})), must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))}))
}

// stored is session id's timeline records as another reader of the home sees them.
func stored(path string, id session.ID) (out []event.Record) {
	st := must(sqlite.Open(bg, path))
	defer st.Close(bg)
	r := must(st.OpenRead(bg, string(id)))
	defer r.Close(bg)
	for _, rec := range must(r.Read(bg, 0, 0, store.ReadOptions{})) {
		if strings.HasPrefix(rec.Type, "timeline/") {
			out = append(out, rec)
		}
	}
	return out
}

func types(recs []event.Record) (out []string) {
	for _, r := range recs {
		out = append(out, strings.TrimPrefix(r.Type, "timeline/"))
	}
	return out
}

func decode[T any](t *testing.T, r event.Record) (p T) {
	t.Helper()
	if err := json.Unmarshal([]byte(r.Payload), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// Scenario: Report prompt committed before the model call.
//
//dsh:test DH-T-XINSPECT-10
func TestReportPromptCommittedBeforeTheModelCall(t *testing.T) {
	path := temphome.New(t).DB()
	clock.Run(t, func(t *testing.T) {
		scripted := tkmodel.NewScripted(t, tkmodel.Answer("The API is done."))
		var id session.ID
		var h session.Handle
		var seen []event.Record
		g := start(t, path, report.Config{Reports: true}, probe{inner: scripted, check: func(context.Context) {
			if d, n := h.Durable(), h.Len(); d != n {
				t.Errorf("at dispatch the log is durable to %d of %d", d, n)
			}
			seen = stored(path, id)
		}})
		h = must(g.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
		id = h.ID()
		must(g.tree.Write(bg, h, "", timeline.Tree{ID: "p", Title: "Plan", Tasks: []timeline.Task{{ID: "api", Title: "The API", Status: timeline.Done}}}))
		work(h, 1, "write the API")

		clock.Advance(15*time.Minute - time.Second)
		clock.Settle()
		if n := len(scripted.Attempts()); n != 0 {
			t.Fatalf("%d calls before the interval elapsed", n)
		}
		clock.Advance(time.Second)
		clock.Settle()

		if got := types(seen); !slices.Equal(got, []string{"tree", "report-request"}) {
			t.Fatalf("at dispatch the store held %q", got)
		}
		rq := decode[timeline.ReportRequest](t, seen[1])
		for _, want := range []string{"write the API", "The API", "100% done"} {
			if !strings.Contains(rq.Prompt, want) {
				t.Errorf("the logged prompt lacks %q:\n%s", want, rq.Prompt)
			}
		}
		at := scripted.Attempts()
		if len(at) != 1 {
			t.Fatalf("%d calls, want 1", len(at))
		}
		if m := must(at[0].Request.Messages()); len(m) != 2 || m[0].Blocks()[0].Text.Text != rq.System || m[1].Blocks()[0].Text.Text != rq.Prompt {
			t.Error("what was sent is not what was logged")
		}
		after := stored(path, id)
		if got := types(after); !slices.Equal(got, []string{"tree", "report-request", "report-attempt", "report"}) {
			t.Fatalf("after the call the store holds %q", got)
		}
		if a := decode[timeline.ReportAttempt](t, after[2]); a.RequestSeq != after[1].Seq || a.Outcome != timeline.OutcomeOK {
			t.Errorf("attempt = %+v, want ok for request %d", a, after[1].Seq)
		}
		if r := decode[timeline.Report](t, after[3]); r.Body != "The API is done." || r.RequestSeq != after[1].Seq {
			t.Errorf("report = %+v", r)
		}
		if err := h.Close(bg); err != nil {
			t.Error(err)
		}
		g.stop()
	})
}

// A failed call and an unusable answer are each one settled attempt with no
// report, sent once, and the next report covers their window too. A call in
// flight at the unload is settled cancelled.
//
//dsh:test DH-T-XINSPECT-10
func TestAFailedReportIsSettledAndItsWindowKept(t *testing.T) {
	path := temphome.New(t).DB()
	clock.Run(t, func(t *testing.T) {
		scripted := tkmodel.NewScripted(t, tkmodel.Fails(&vocab.Failure{Code: vocab.CodeServer, Class: vocab.Permanent, Message: "down"}),
			tkmodel.Answer(" "), tkmodel.Answer("All of it."), tkmodel.Answer("never read"))
		calls := 0
		g := start(t, path, report.Config{Reports: true, RollupFactors: []int{}}, probe{inner: scripted, check: func(ctx context.Context) {
			if calls++; calls == 4 {
				<-ctx.Done()
			}
		}})
		h := must(g.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
		work(h, 1, "first")
		for range 4 {
			clock.Advance(15 * time.Minute)
			clock.Settle()
		}
		g.r.Close()
		var got []timeline.Outcome
		var rqs []timeline.ReportRequest
		for _, r := range stored(path, h.ID()) {
			switch r.Type {
			case timeline.ReportAttemptType.Name():
				got = append(got, decode[timeline.ReportAttempt](t, r).Outcome)
			case timeline.ReportRequestType.Name():
				rqs = append(rqs, decode[timeline.ReportRequest](t, r))
			}
		}
		if want := []timeline.Outcome{timeline.OutcomeFailed, timeline.OutcomeRejected, timeline.OutcomeOK, timeline.OutcomeCancelled}; !slices.Equal(got, want) {
			t.Fatalf("outcomes = %q, want %q", got, want)
		}
		if rqs[2].Start != rqs[0].Start || !strings.Contains(rqs[2].Prompt, "first") || rqs[3].Start != rqs[2].End || strings.Contains(rqs[3].Prompt, "first") {
			t.Errorf("windows = %+v", rqs)
		}
		if err := h.Close(bg); err != nil {
			t.Error(err)
		}
		g.stop()
	})
}

// What is said while a report's request is being composed is in the next report,
// once: a window starts at the first event the last report did not read.
//
//dsh:test DH-T-XINSPECT-10
func TestWhatIsSaidDuringCompositionIsInTheNextReport(t *testing.T) {
	path := temphome.New(t).DB()
	clock.Run(t, func(t *testing.T) {
		scripted := tkmodel.NewScripted(t, tkmodel.Answer("One."), tkmodel.Answer("Two."), tkmodel.Answer("Three."))
		var h session.Handle
		said := false
		cfg := report.Config{Reports: true, RollupFactors: []int{}}
		g := start(t, path, cfg, probe{inner: scripted, check: func(context.Context) {}, prepare: func() {
			if !said {
				said = true
				m := must(vocab.RestoreMessage("late", vocab.RoleUser, nil, vocab.TextBlock("said meanwhile")))
				must(h.Append(bg, must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))))
			}
		}})
		h = must(g.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
		work(h, 1, "first")
		for range 3 {
			clock.Advance(15 * time.Minute)
			clock.Settle()
		}
		var rqs []timeline.ReportRequest
		for _, r := range stored(path, h.ID()) {
			if r.Type == timeline.ReportRequestType.Name() {
				rqs = append(rqs, decode[timeline.ReportRequest](t, r))
			}
		}
		if len(rqs) != 3 || rqs[1].From != rqs[0].To || rqs[2].From != rqs[1].To {
			t.Fatalf("windows = %+v, want each to start where the last one's read ended", rqs)
		}
		for i, want := range []string{"first", "said meanwhile"} {
			for j, rq := range rqs {
				if got := strings.Contains(rq.Prompt, want); got != (i == j) {
					t.Errorf("report %d holds %q: %v, want it in report %d alone", j, want, got, i)
				}
			}
		}
		must(0, h.Close(bg))
		g.stop()
	})
}

// A fork's first report covers the fork's own work: nothing said before the cut,
// reported by the source or not, is sent again.
//
//dsh:test DH-T-XINSPECT-8
func TestAForksFirstReportLeavesOutTheSourcesWork(t *testing.T) {
	path := temphome.New(t).DB()
	clock.Run(t, func(t *testing.T) {
		scripted := tkmodel.NewScripted(t, tkmodel.Answer("The source's report."), tkmodel.Answer("The fork's report."))
		g := start(t, path, report.Config{Reports: true, RollupFactors: []int{}}, probe{inner: scripted, check: func(context.Context) {}})
		h := must(g.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
		work(h, 1, "reported before the fork")
		clock.Advance(15 * time.Minute)
		clock.Settle()
		must(h.CloseOpen(bg, surface.CauseInterrupted))
		work(h, 2, "unreported before the fork")
		cut := event.Seq(h.Len()) - 1
		f, _, err := g.svc.Fork(bg, nil, session.ForkOptions{Source: h.ID(), Through: cut})
		if err != nil {
			t.Fatal(err)
		}
		must(h.CloseOpen(bg, surface.CauseInterrupted))

		clock.Advance(time.Minute)
		began := time.Now().UnixMilli()
		work(f, 3, "said in the fork")
		clock.Advance(15 * time.Minute)
		clock.Settle()

		var rqs []timeline.ReportRequest
		for _, r := range stored(path, f.ID()) {
			if r.Seq > cut && r.Type == timeline.ReportRequestType.Name() {
				rqs = append(rqs, decode[timeline.ReportRequest](t, r))
			}
		}
		if len(rqs) != 1 {
			t.Fatalf("the fork asked for %d reports, want 1", len(rqs))
		}
		if rq := rqs[0]; rq.From <= cut || rq.Start != began || !strings.Contains(rq.Prompt, "said in the fork") || strings.Contains(rq.Prompt, "before the fork") {
			t.Errorf("the fork's first report covers events from %d and time from %d, want after %d and from %d:\n%s", rq.From, rq.Start, cut, began, rq.Prompt)
		}
		must(0, f.Close(bg))
		must(0, h.Close(bg))
		g.stop()
	})
}

// Every level is at most MaxInterval, the base one also when nothing is rolled up.
//
//dsh:test DH-T-XINSPECT-10
func TestTheIntervalIsBounded(t *testing.T) {
	for _, c := range []struct {
		interval time.Duration
		factors  []int
		ok       bool
	}{
		{report.MinInterval, []int{}, true},
		{report.MinInterval - 1, []int{}, false},
		{report.MaxInterval, []int{}, true},
		{report.MaxInterval + 1, []int{}, false},
		{report.MaxInterval / 2, []int{2}, true},
		{report.MaxInterval/2 + 1, []int{2}, false},
	} {
		if _, err := (report.Config{Interval: c.interval, RollupFactors: c.factors}).WithDefaults(); (err == nil) != c.ok {
			t.Errorf("interval %v with factors %v: %v, want accepted %v", c.interval, c.factors, err, c.ok)
		}
	}
}

// bundled is the reports config of the shipped x.timeline bundle.
func bundled(t *testing.T) report.Config {
	t.Helper()
	layer := must(profile.Bundle("x.timeline"))
	tree, _, issues := loader.Compose([]loader.Layer{layer})
	if len(issues) > 0 || len(tree) != 1 {
		t.Fatalf("compose: %v", issues)
	}
	i := slices.IndexFunc(tree[0].Children, func(e loader.EntryOptions) bool { return e.Name == report.Name })
	if i < 0 {
		t.Fatal("the bundle does not mount the reports")
	}
	var c report.Config
	if err := json.Unmarshal(must(json.Marshal(tree[0].Children[i].Config)), &c); err != nil {
		t.Fatal(err)
	}
	return must(c.WithDefaults())
}

// Scenario: Reports off by default. The pure scheduler asks for nothing over
// three intervals; the same state with the switch on is due at each.
//
//dsh:test DH-T-XINSPECT-10
func TestReportsAreOffByDefault(t *testing.T) {
	clock.Run(t, func(t *testing.T) {
		cfg := bundled(t)
		on := cfg
		on.Reports = true
		st := report.State{Open: true, Since: time.Now().UnixMilli()}
		for i := range 3 {
			clock.Advance(cfg.Interval)
			if w, due := report.Due(cfg, st, time.Now()); due {
				t.Errorf("interval %d: with the default bundle a report is due: %+v", i, w)
			}
			w, due := report.Due(on, st, time.Now())
			if !due || w.Level != 0 {
				t.Fatalf("interval %d: with the switch on Due = %+v, %v", i, w, due)
			}
			st.Levels = []report.Level{{Asked: w.End}}
			if _, again := report.Due(on, st, time.Now()); again {
				t.Errorf("interval %d is due twice", i)
			}
		}
	})
}

// A higher level sums up the saved reports of its own window, once.
//
//dsh:test DH-T-XINSPECT-10
func TestAHigherLevelSumsUpItsWindow(t *testing.T) {
	cfg := must(report.Config{Reports: true, Interval: time.Minute, RollupFactors: []int{2}}.WithDefaults())
	at := func(m int64) int64 { return 1 + m*60_000 }
	st := report.State{Open: true, Since: at(0), Levels: []report.Level{{Asked: at(4)}, {Asked: at(2), Saved: at(2)}},
		Reports: []report.Row{{Seq: 5, End: at(1)}, {Seq: 8, End: at(2)}, {Seq: 11, Level: 1, End: at(2)}, {Seq: 14, End: at(3)}, {Seq: 17, End: at(4)}}}
	w, due := report.Due(cfg, st, time.UnixMilli(at(4)))
	if !due || w.Level != 1 || w.Start != at(2) || !slices.Equal(w.Sources, []event.Seq{14, 17}) {
		t.Errorf("Due = %+v, %v", w, due)
	}
	st.Reports = st.Reports[:3]
	if w, due := report.Due(cfg, st, time.UnixMilli(at(4))); due {
		t.Errorf("a window with no saved report is due: %+v", w)
	}
}

// The Claude Code route takes no output cap: its report is asked for without
// one, and what is sent is still what was logged.
//
//dsh:test DH-T-XINSPECT-10
func TestAReportRunsOnTheClaudeCodeRoute(t *testing.T) {
	path := temphome.New(t).DB()
	limits := must(claudecode.Route(claudecode.Config{Program: filepath.Join(t.TempDir(), "absent"), Sandbox: &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}}))
	clock.Run(t, func(t *testing.T) {
		scripted := tkmodel.NewScripted(t, tkmodel.Answer("Done."))
		g := start(t, path, report.Config{Reports: true}, probe{inner: scripted, check: func(context.Context) {}, limits: &limits})
		h := must(g.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
		work(h, 1, "go")
		clock.Advance(15 * time.Minute)
		clock.Settle()
		recs := stored(path, h.ID())
		if got := types(recs); !slices.Equal(got, []string{"report-request", "report-attempt", "report"}) {
			t.Fatalf("the store holds %q", got)
		}
		rq, at := decode[timeline.ReportRequest](t, recs[0]), scripted.Attempts()
		if len(at) != 1 || rq.MaxOutputTokens != 0 || at[0].Request.Controls().MaxOutputTokens != 0 {
			t.Errorf("logged cap %d over %d calls, want one call with none", rq.MaxOutputTokens, len(at))
		}
		must(0, h.Close(bg))
		g.stop()
	})
}

// No report is asked for while no turn is open: not by a reporter that attaches
// to an idle session, not of a second level when the turn ends during the first,
// and not after a wait for another session's call.
//
//dsh:test DH-T-XINSPECT-10
func TestNoReportWhileIdle(t *testing.T) {
	end := func(h session.Session) { must(h.CloseOpen(bg, surface.CauseInterrupted)) }
	for name, c := range map[string]struct {
		sessions, want int
		idle           bool
	}{
		"attached while idle":                {sessions: 1, idle: true},
		"the turn ends during a report":      {sessions: 1, want: 2},
		"the turn ends while a report waits": {sessions: 2, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			path := temphome.New(t).DB()
			clock.Run(t, func(t *testing.T) {
				var script []tkmodel.Script
				for range c.want {
					script = append(script, tkmodel.Answer("One."))
				}
				scripted := tkmodel.NewScripted(t, script...)
				var hs []session.Handle
				// At the second interval both levels are due, so a third call would
				// follow the second.
				calls := 0
				cfg := report.Config{Reports: true, RollupFactors: []int{2}, MaxConcurrent: 1}
				g := start(t, path, cfg, probe{inner: scripted, check: func(context.Context) {
					if calls++; calls == c.want {
						for _, h := range hs {
							end(h)
						}
					}
				}})
				for range c.sessions {
					h := must(g.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
					hs = append(hs, h)
					work(h, 1, "go")
				}
				if c.idle {
					g.r.Close()
					end(hs[0])
					defer g.again().Close()
				}
				clock.Advance(time.Hour)
				clock.Settle()
				if n := len(scripted.Attempts()); n != c.want {
					t.Errorf("%d calls, want %d", n, c.want)
				}
				for _, h := range hs {
					must(0, h.Close(bg))
				}
				g.stop()
			})
		})
	}
}

// A turn that ends while a report is prepared sends none: during the composition
// nothing is logged; once the request is logged, while its call is prepared or
// waits for the route, it is settled cancelled. The next turn's report covers the
// same work.
//
//dsh:test DH-T-XINSPECT-10
func TestNoReportWhenTheTurnEndsBeforeDispatch(t *testing.T) {
	request, attempt := timeline.ReportRequestType.Name(), timeline.ReportAttemptType.Name()
	for name, c := range map[string]struct {
		// endAt is the preparation the turns end in; 0 is none: they
		// end once the first call holds the route's only slot and the second waits.
		endAt          int64
		sessions, sent int
		// logged is what the sessions hold after the turns ended.
		logged []string
	}{
		"while it is composed":          {endAt: 1, sessions: 1},
		"while its call is prepared":    {endAt: 2, sessions: 1, logged: []string{request, attempt}},
		"while its call waits its turn": {sessions: 2, sent: 1, logged: []string{request, request, attempt, attempt, timeline.ReportType.Name()}},
	} {
		t.Run(name, func(t *testing.T) {
			path := temphome.New(t).DB()
			clock.Run(t, func(t *testing.T) {
				var script []tkmodel.Script
				for range c.sent + 1 {
					script = append(script, tkmodel.Answer("One."))
				}
				scripted := tkmodel.NewScripted(t, script...)
				var hs []session.Handle
				end := func() {
					for _, h := range hs {
						must(h.CloseOpen(bg, surface.CauseInterrupted))
					}
				}
				var prepared atomic.Int64
				held := make(chan struct{})
				g := start(t, path, report.Config{Reports: true, RollupFactors: []int{}}, probe{inner: scripted, cap: 1,
					prepare: func() {
						if prepared.Add(1) == c.endAt {
							end()
						}
					},
					check: func(context.Context) { <-held }})
				for range c.sessions {
					h := must(g.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
					hs = append(hs, h)
					work(h, 1, "go")
				}
				clock.Advance(15 * time.Minute)
				if c.endAt == 0 {
					end()
				}
				close(held)
				clock.Settle()
				if n := len(scripted.Attempts()); n != c.sent {
					t.Errorf("%d calls, want %d", n, c.sent)
				}
				var logged []string
				unsent, cancelled := hs[0], 0
				for _, h := range hs {
					for _, r := range stored(path, h.ID()) {
						logged = append(logged, r.Type)
						if r.Type == attempt {
							if a := decode[timeline.ReportAttempt](t, r); a.Outcome == timeline.OutcomeCancelled && a.ErrorClass == "idle" && a.Usage == nil {
								unsent = h
								cancelled++
							}
						}
					}
				}
				slices.Sort(logged)
				want := slices.Sorted(slices.Values(c.logged))
				if !slices.Equal(logged, want) || len(c.logged) > 0 && cancelled != 1 {
					t.Fatalf("the sessions hold %q with %d cancelled as idle, want %q", logged, cancelled, want)
				}

				// A report that was never asked for is overdue when the next turn starts.
				work(unsent, 2, "more")
				if cancelled > 0 {
					clock.Advance(15 * time.Minute)
				}
				clock.Settle()
				var last timeline.ReportRequest
				for _, r := range stored(path, unsent.ID()) {
					if r.Type == request {
						last = decode[timeline.ReportRequest](t, r)
					}
				}
				if !strings.Contains(last.Prompt, "Person: go") || !strings.Contains(last.Prompt, "Person: more") {
					t.Errorf("the next report covers %q, want the work of both turns", last.Prompt)
				}
				for _, h := range hs {
					must(0, h.Close(bg))
				}
				g.stop()
			})
		})
	}
}

// A report's usage is billed once in tokenUsage, apart from the conversation's
// attempts, and is still there when the home is reopened.
//
//dsh:test DH-T-XINSPECT-10
func TestReportUsageIsBilled(t *testing.T) {
	path := temphome.New(t).DB()
	clock.Run(t, func(t *testing.T) {
		used := vocab.Usage{Input: 70, Output: 9}
		g := start(t, path, report.Config{Reports: true}, probe{inner: tkmodel.NewScripted(t, tkmodel.Chunks(
			vocab.BlockStart{Kind: vocab.KindText}, vocab.TextDelta{Text: "Done."}, vocab.BlockEnd{Block: vocab.TextBlock("Done.")},
			vocab.UsageChunk{Usage: used}, vocab.Finish{Reason: vocab.FinishStop})), check: func(context.Context) {}})
		h := must(g.svc.Create(bg, nil, session.CreateOptions{Scope: scope.Key{}}))
		work(h, 1, "go")
		clock.Advance(15 * time.Minute)
		clock.Settle()
		must(0, h.Close(bg))
		g.stop()

		g = start(t, path, report.Config{}, probe{inner: tkmodel.NewScripted(t), check: func(context.Context) {}})
		r, _, err := g.svc.Open(bg, nil, h.ID(), session.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got := views.Refold(meter.UsageView(), session.Header{}, must(r.Read(bg, 0, 0)))
		if got.Billed != used || got.Reports != used || got.Attempts != 0 || got.Last != (vocab.Usage{}) {
			t.Errorf("tokenUsage = %+v, want %+v billed once, as reports", got, used)
		}
		must(0, r.Close(bg))
		g.stop()
	})
}

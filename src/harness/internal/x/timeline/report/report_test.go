package report_test

import (
	"context"
	"encoding/json"
	"iter"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	tkmodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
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
type probe struct {
	inner *tkmodel.Scripted
	check func(context.Context)
}

func (p probe) Prepare(ctx context.Context, r vocab.RouteID, m string, cfg vocab.CallConfig) (llm.Call, error) {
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
	stop func()
}

func start(t *testing.T, path string, cfg report.Config, model probe) rig {
	t.Helper()
	root := cordis.New()
	rt := llm.New(llm.WithInterception(root))
	tkmodel.RegisterRoute(t, rt, llm.Route{ID: route, Adapter: model, Models: []llm.Model{{Name: "m1"}}})
	reg := views.New()
	st := must(sqlite.Open(bg, path))
	svc := session.NewService(root, st, session.Config{Folder: reg})
	tree := must(timeline.New(reg, timeline.Config{}, nil))
	r := must(report.New(reg, tree, rt, cfg))
	if err := r.Attach(root, svc); err != nil {
		t.Fatal(err)
	}
	return rig{svc: svc, tree: tree, r: r, stop: func() {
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
		g := start(t, path, report.Config{Reports: true}, probe{scripted, func(context.Context) {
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
		g := start(t, path, report.Config{Reports: true, RollupFactors: []int{}}, probe{scripted, func(ctx context.Context) {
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
		st := report.State{Since: time.Now().UnixMilli()}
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
	st := report.State{Since: at(0), Levels: []report.Level{{Asked: at(4)}, {Asked: at(2), Saved: at(2)}},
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

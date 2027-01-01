package trajectory_test

import (
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory/values"
)

// recorded is the session fixture of the statistics page, as s1.
func recorded(t *testing.T) *query.Service { return query.New(recordedStore(t)) }

func recordedStore(t *testing.T) *sqlite.Store {
	t.Helper()
	st := must[*sqlite.Store](t)(sqlite.OpenHome(t.Context(), temphome.New(t)))
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	f := must[*os.File](t)(os.Open(filepath.Join("..", "..", "..", "x", "stats", "testdata", "session.dshx")))
	defer f.Close()
	if _, err := st.Import(t.Context(), f, sqlite.ImportOptions{NewID: "s1"}); err != nil {
		t.Fatal(err)
	}
	return st
}

// Scenario "Overview render": the overview of the recorded session, and the strip of
// its second step with the links around it.
func TestOverviewRendersTheRecordedSession(t *testing.T) {
	get := serve(t, reader(recorded(t), 0))
	code, whole := get("/sessions/s1/trajectory/overview")
	if code != http.StatusOK {
		t.Fatalf("the overview = %d\n%s", code, whole)
	}
	golden.Assert(t, "trajectory", []byte(strings.ReplaceAll(whole, "<a ", "\n<a ")+"\n"))

	code, part := get("/sessions/s1/trajectory/overview?from=1767225602220&to=1767225602420")
	if code != http.StatusOK || strings.Count(part, `data-kind="assistant"`) != 1 || strings.Contains(part, `data-kind="tool"`) {
		t.Errorf("the second step's strip = %d\n%s", code, part)
	}
	for _, q := range []string{"?from=5&to=4", "?from=x"} {
		if code, _ := get("/sessions/s1/trajectory/overview" + q); code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", q, code)
		}
	}
	if _, page := get("/sessions/s1/trajectory"); !strings.Contains(page, `hx-get="/sessions/s1/trajectory/overview" hx-trigger="load"`) {
		t.Errorf("the page does not load the overview:\n%s", page)
	}
}

// Above the bound the marks of a step are drawn as one per kind, then those of a
// turn, and neither loses a record or its time.
func TestOverviewMergesMarks(t *testing.T) {
	r, old := reader(recorded(t), 0), trajectory.OverviewMaxMarks
	t.Cleanup(func() { trajectory.OverviewMaxMarks = old })
	sum := func(o trajectory.Overview) (n int, busy int64) {
		for _, m := range o.Marks {
			n, busy = n+m.N, busy+m.Busy
		}
		return n, busy
	}
	whole := must[trajectory.Overview](t)(r.Overview(t.Context(), "s1", 0, 0))
	n, busy := sum(whole)
	if len(whole.Marks) != 107 || n != 107 {
		t.Fatalf("%d marks of %d records, want 107", len(whole.Marks), n)
	}
	for bound, want := range map[int]int{4: 4, 3: 3} {
		trajectory.OverviewMaxMarks = bound
		got := must[trajectory.Overview](t)(r.Overview(t.Context(), "s1", 0, 0))
		if gotN, gotBusy := sum(got); len(got.Marks) != want || gotN != n || gotBusy != busy || got.Model != whole.Model {
			t.Errorf("bound %d: %d marks, %d records, %d ms; want %d, %d, %d", bound, len(got.Marks), gotN, gotBusy, want, n, busy)
		}
	}
}

// A settled call offers its typed value while the store is there, says why one is
// gone, and shows none of a released secret.
func TestInspectorShowsTheTypedValue(t *testing.T) {
	r := reader(steps(t, 3), 0)
	w := must[trajectory.Window](t)(r.Tail(t.Context(), "s1"))
	var calls []trajectory.Record
	for _, rec := range w.Records {
		if rec.Kind == trajectory.KindTool {
			calls = append(calls, rec)
		}
	}
	st := must[*values.Store](t)(values.New(values.Config{MaxResultsPerSession: 1}))
	path := func(rec trajectory.Record) string { return "/sessions/s1/trajectory/records/" + rec.ID }
	if _, body := serve(t, r)(path(calls[0])); strings.Contains(body, "part=value") {
		t.Error("a value is offered without a store")
	}
	r.Values = func() (*values.Store, bool) { return st, true }
	get := serve(t, r)
	st.Put(session.ID("s1"), calls[0].Last, "first")
	// 2^53+1 is the first integer a float64 cannot hold.
	st.Put(session.ID("s1"), calls[1].Last, map[string]any{"token": "hunter2", "lines": int64(9007199254740993)})
	if _, body := get(path(calls[1])); !strings.Contains(body, "part=value") {
		t.Errorf("no value is offered:\n%s", body)
	}
	if code, body := get(path(calls[1]) + "?part=value"); code != http.StatusOK || !strings.Contains(body, "&#34;lines&#34;: 9007199254740993") || strings.Contains(body, "hunter2") {
		t.Errorf("the live value = %d\n%s", code, body)
	}
	if code, body := get(path(calls[0]) + "?part=value"); code != http.StatusOK || !strings.Contains(body, "Newer results took its place.") || strings.Contains(body, "first") {
		t.Errorf("the evicted value = %d\n%s", code, body)
	}
	st.Drop("s1")
	if _, body := get(path(calls[1]) + "?part=value"); !strings.Contains(body, "Not kept") {
		t.Errorf("the value after disposal:\n%s", body)
	}
	if code, _ := get(path(calls[2]) + "?part=value"); code != http.StatusNotFound {
		t.Errorf("a failed call's value = %d, want 404", code)
	}
}

// refreshOf is the address the strip in body asks for again.
func refreshOf(t *testing.T, body string) string {
	t.Helper()
	m := regexp.MustCompile(`^<div id="traj-overview"[^>]* hx-get="([^"]+)" hx-trigger="every 5s"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("the strip does not ask for itself again:\n%s", body)
	}
	return html.UnescapeString(m[1])
}

func answer(t *testing.T, input int, tm event.Timing) (event.Draft, error) {
	m := must[vocab.Message](t)(vocab.NewMessage(vocab.RoleAssistant, vocab.TextBlock("ok")))
	return event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m, Usage: &vocab.Usage{Input: input, Total: input}, Timing: &tm})
}

// The model time holds every request the log timed, as the stats projection counts
// it: a failed try before its retry, and a step whose only requests gave no message.
func TestOverviewTimesRequestsWithoutAMessage(t *testing.T) {
	var now int64
	q, put := openAt(t, func() int64 { return now })
	attempt := func(tm *event.Timing, f *vocab.Failure) {
		t.Helper()
		put(event.AssistantAttempt.Draft(event.AssistantAttemptPayload{Timing: tm, Failure: f}))
	}
	busy := &vocab.Failure{Message: "busy"}
	now = 1000
	put(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	put(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}))
	now = 1020
	attempt(&event.Timing{Start: 1012, End: 1020}, busy)
	now = 1060
	put(answer(t, 1, event.Timing{Start: 1030, FirstToken: 1040, End: 1060}))
	put(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 1}))
	put(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 2}))
	now = 1080
	attempt(&event.Timing{Start: 1070, End: 1075}, busy)
	attempt(nil, busy)
	attempt(&event.Timing{Start: 1077, End: 1080}, nil)
	put(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 2}))
	put(event.TurnEndType.Draft(event.TurnEnd{Turn: 1, Reason: event.Reason{Kind: event.ReasonAborted}}))

	r := reader(q, 0)
	o := must[trajectory.Overview](t)(r.Overview(t.Context(), "s1", 0, 0))
	st := must[views.Stats](t)(query.View(t.Context(), q, "s1", views.StatsView()))
	if o.Model != 8+30+5+3 || o.Model != st.ModelMillis {
		t.Errorf("the overview has %d ms of model time, the stats projection %d, want 46", o.Model, st.ModelMillis)
	}
	var drawn []string
	for _, m := range o.Marks {
		drawn = append(drawn, fmt.Sprintf("%s %d %s %d-%d", m.ID, m.Step, m.State, m.From, m.To))
	}
	if got, want := strings.Join(drawn, "\n"), "attempt:2 1 failed 1012-1020\nassistant:3 1 done 1030-1060\n"+
		"attempt:6 2 failed 1070-1075\nattempt:7 2 failed 1080-1080\nattempt:8 2 interrupted 1077-1080"; got != want {
		t.Errorf("the marks are\n%s\nwant\n%s", got, want)
	}
	if first := must[trajectory.Overview](t)(r.Overview(t.Context(), "s1", 1012, 1020)); first.Model != 8 {
		t.Errorf("the failed try alone took %d ms, want 8", first.Model)
	}
	get := serve(t, r)
	_, strip := get("/sessions/s1/trajectory/overview")
	if !strings.Contains(strip, `<a href="/sessions/s1/trajectory?at=2">`) {
		t.Errorf("the failed try does not link to its step:\n%s", strip)
	}
	if code, page := get("/sessions/s1/trajectory?at=2"); code != http.StatusOK || strings.Count(page, `data-record="`) != 1 {
		t.Errorf("the page at the failed try = %d, want the answer as its one row\n%s", code, page)
	}
}

// What is logged while no turn is open is drawn too: before the first turn, between two
// and after the last, in the whole and in a part that holds nothing else.
func TestOverviewDrawsWhatIsLoggedBetweenTurns(t *testing.T) {
	now := int64(1000)
	q, put := openAt(t, func() int64 { return now })
	idle := func(at int64) {
		t.Helper()
		now = at
		put(compact.StartType.Draft(compact.Start{ID: fmt.Sprint("compaction-", at)}))
	}
	turn := func(n int, at int64) {
		t.Helper()
		now = at
		put(event.TurnStartType.Draft(event.TurnStart{Turn: n}))
		put(event.StepStartType.Draft(event.StepStart{Turn: n, Step: 1}))
		now += 100
		put(answer(t, 1, event.Timing{Start: at, End: now}))
		put(event.StepEndType.Draft(event.StepEnd{Turn: n, Step: 1}))
		put(event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: event.Reason{Kind: event.ReasonCompleted}}))
	}
	r := reader(q, 0)
	check := func(name string, from, to int64, marks, bands string) {
		t.Helper()
		o := must[trajectory.Overview](t)(r.Overview(t.Context(), "s1", from, to))
		var gotMarks, gotBands []string
		for _, m := range o.Marks {
			gotMarks = append(gotMarks, fmt.Sprintf("%s@%d.%d", m.ID, m.Turn, m.Step))
		}
		for _, b := range append(o.Turns, o.Steps...) {
			gotBands = append(gotBands, fmt.Sprintf("%d.%d:%d-%d", b.Turn, b.Step, b.From, b.To))
		}
		if got := strings.Join(gotMarks, " "); got != marks {
			t.Errorf("%s: the marks are %q, want %q", name, got, marks)
		}
		if got := strings.Join(gotBands, " "); got != bands {
			t.Errorf("%s: the bands are %q, want %q", name, got, bands)
		}
	}

	idle(1000)
	check("no turn yet", 0, 0, "compaction:0@0.0", "")
	turn(1, 1100)
	idle(1300)
	turn(2, 1400)
	idle(1600)
	check("the whole", 0, 0, "compaction:0@0.0 assistant:3@1.1 compaction:6@1.0 assistant:9@2.1 compaction:12@2.0",
		"1.0:1100-1200 2.0:1400-1500 1.1:1100-1200 2.1:1400-1500")
	check("before the first turn", 1000, 1050, "compaction:0@0.0", "")
	check("between the turns", 1250, 1350, "compaction:6@1.0", "")
	check("after the last turn", 1550, 1600, "compaction:12@2.0", "")
	check("the first turn and what follows it", 1100, 1300, "assistant:3@1.1 compaction:6@1.0", "1.0:1100-1200 1.1:1100-1200")
}

// turns is an empty session s1, and what opens its turn n and what answers and settles
// it 100 ms later. The log's clock starts at 1000.
func turns(t *testing.T) (q *query.Service, begin func(n int), finish func(n, input int)) {
	t.Helper()
	now := int64(1000)
	q, put := openAt(t, func() int64 { return now })
	return q, func(n int) {
			t.Helper()
			put(event.TurnStartType.Draft(event.TurnStart{Turn: n}))
			put(event.StepStartType.Draft(event.StepStart{Turn: n, Step: 1}))
		}, func(n, input int) {
			t.Helper()
			start := now
			now += 100
			put(answer(t, input, event.Timing{Start: start, End: now}))
			put(event.StepEndType.Draft(event.StepEnd{Turn: n, Step: 1}))
			put(event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: event.Reason{Kind: event.ReasonCompleted}}))
		}
}

// A session at rest may go on: the strip and the totals of the whole, and the totals
// over a part, are drawn again once the log has grown, and not before.
func TestOverviewGoesOnWithTheSession(t *testing.T) {
	q, begin, finish := turns(t)
	get := serve(t, reader(q, 0))
	turn := func(n, input int) { t.Helper(); begin(n); finish(n, input) }
	const path = "/sessions/s1/trajectory/overview"
	_, empty := get(path)
	turn(1, 11)
	code, whole := get(refreshOf(t, empty))
	if code != http.StatusOK || !strings.Contains(whole, "1 model requests · 11 input") {
		t.Fatalf("the first turn = %d\n%s", code, whole)
	}
	_, part := get(path + "?from=1000&to=1100")
	for _, body := range []string{whole, part} {
		if code, body := get(refreshOf(t, body)); code != http.StatusNoContent || body != "" {
			t.Errorf("a session at rest is drawn again: %d\n%s", code, body)
		}
	}

	turn(2, 22)
	code, again := get(refreshOf(t, whole))
	if code != http.StatusOK || !strings.Contains(again, "2 model requests · 33 input") || !strings.Contains(again, `data-turn="2"`) || !strings.Contains(again, `data-to="1200"`) {
		t.Errorf("the whole after the second turn = %d\n%s", code, again)
	}
	code, again = get(refreshOf(t, part))
	if code != http.StatusOK || !strings.Contains(again, "2 model requests · 33 input") || !strings.Contains(again, `data-from="1000" data-to="1100"`) {
		t.Errorf("the part after the second turn = %d\n%s", code, again)
	}
	if code, body := get(refreshOf(t, again)); code != http.StatusNoContent {
		t.Errorf("at rest again = %d\n%s", code, body)
	}
	if code, _ := get(path + "?seen=x"); code != http.StatusBadRequest {
		t.Errorf("?seen=x = %d, want 400", code)
	}
}

// The strip is read in several looks at the log. Whichever of them the last events of
// a session land before, the strip names no head it has not drawn: asked for again
// until there is nothing new, it is the strip a new page draws.
func TestOverviewMissesNothingThatLandsWhileItIsRead(t *testing.T) {
	const path = "/sessions/s1/trajectory/overview"
	type session struct {
		begin  func(n int)
		finish func(n, input int)
	}
	for name, c := range map[string]struct{ before, landing func(session) }{
		"the first turn":      {func(session) {}, func(s session) { s.begin(1); s.finish(1, 11) }},
		"another turn":        {func(s session) { s.begin(1); s.finish(1, 11) }, func(s session) { s.begin(2); s.finish(2, 22) }},
		"the rest of a turn":  {func(s session) { s.begin(1) }, func(s session) { s.finish(1, 11) }},
		"the rest and a turn": {func(s session) { s.begin(1) }, func(s session) { s.finish(1, 11); s.begin(2); s.finish(2, 22) }},
	} {
		t.Run(name, func(t *testing.T) {
			for at := 1; ; at++ {
				var s session
				q, begin, finish := turns(t)
				s.begin, s.finish = begin, finish
				c.before(s)
				looks, landed := 0, false
				r := reader(nil, 0)
				r.Query = func() (*query.Service, bool) {
					if looks++; looks == at {
						landed = true
						c.landing(s)
					}
					return q, true
				}
				get := serve(t, r)
				code, drawn := get(path)
				if !landed {
					if at < 3 {
						t.Fatalf("the strip is read in %d looks, want two or more", at-1)
					}
					return
				}
				for polls := 0; code == http.StatusOK; polls++ {
					if polls > 2 {
						t.Fatalf("before look %d: a session at rest is drawn again and again\n%s", at, drawn)
					}
					var body string
					if code, body = get(refreshOf(t, drawn)); code == http.StatusOK {
						drawn = body
					}
				}
				if code != http.StatusNoContent {
					t.Fatalf("before look %d: the strip answers %d", at, code)
				}
				if _, fresh := get(path); drawn != fresh {
					t.Errorf("before look %d: the strip stays at\n%s\na new page draws\n%s", at, drawn, fresh)
				}
			}
		})
	}
}

// While the projections catch up the strip asks again for the part it was asked for,
// and draws that part once they have.
func TestOverviewKeepsItsPartWhileBehind(t *testing.T) {
	st := recordedStore(t)
	q := query.New(st, query.WithMaxCatchUp(1))
	r := reader(nil, 0)
	r.Query = func() (*query.Service, bool) { return q, true }
	get := serve(t, r)
	const path = "/sessions/s1/trajectory/overview"
	for sel, want := range map[string]string{
		"":                                     `data-from="1767225600000" data-to="1767225602520"`,
		"?from=1767225602220&to=1767225602420": `data-from="1767225602220" data-to="1767225602420"`,
		"?from=1767225602220":                  `data-from="1767225602220" data-to="1767225602520"`,
		"?to=1767225602420":                    `data-from="1767225600000" data-to="1767225602420"`,
	} {
		q = query.New(st, query.WithMaxCatchUp(1))
		code, body := get(path + sel)
		if code != http.StatusOK || !strings.Contains(body, "being counted") || refreshOf(t, body) != path+sel {
			t.Fatalf("%q while behind = %d, asks again for %s\n%s", sel, code, refreshOf(t, body), body)
		}
		q = query.New(st)
		if code, body := get(refreshOf(t, body)); code != http.StatusOK || !strings.Contains(body, want) || !strings.Contains(body, "2 model requests") {
			t.Errorf("%q once current = %d, want %s\n%s", sel, code, want, body)
		}
	}
}

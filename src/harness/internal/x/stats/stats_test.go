package stats_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/meter"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/inspect"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/stats"
)

// recorded is the recorded session: one turn of two settled attempts with different
// usage and 104 tool calls, 217 events, so it fills more than one log page.
const recorded = session.ID("recorded")

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

// rig is the recorded session in the SQLite store of a home of its own, and the two
// pages mounted over that store.
type rig struct {
	t      *testing.T
	st     *sqlite.Store
	svc    session.Service
	reg    *views.Registry
	routes *web.Routes
	who    access.Principal
}

func open(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, reg: views.New(), who: access.OwnerPrincipal()}
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	st, err := sqlite.OpenHome(t.Context(), temphome.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	f, err := os.Open(filepath.Join("testdata", "session.dshx"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := st.Import(t.Context(), f, sqlite.ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	r.st, r.svc = st, session.NewService(root, st, session.Config{Folder: r.reg})
	r.routes = web.New(web.Config{}, web.Options{Origin: func() string { return "http://dsh.test" },
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{r.who}, true }})
	fiber, err := root.Apply("services", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, r.routes); err != nil {
			return err
		}
		if _, err := views.Key.Provide(ctx, r.reg); err != nil {
			return err
		}
		if _, err := session.Key.Provide(ctx, r.svc); err != nil {
			return err
		}
		_, err := session.StoreKey.Provide(ctx, st)
		return err
	})
	wait := func(f *cordis.Fiber, err error) {
		t.Helper()
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	wait(fiber, err)
	wait(root.Use(inspect.LogComponent, inspect.LogConfig{}))
	wait(root.Use(stats.Component, cordis.None{}))
	t.Cleanup(r.reg.Bind(st, r.svc))
	return r
}

func (r *rig) get(path, accept string) (int, string) {
	r.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://dsh.test"+path, nil)
	req.Header.Set("Accept", accept)
	rec := httptest.NewRecorder()
	r.routes.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func (r *rig) rows() stats.State {
	r.t.Helper()
	rd, done, err := r.svc.OpenRead(r.t.Context(), recorded)
	if err != nil {
		r.t.Fatal(err)
	}
	defer done()
	snap, err := r.reg.Snapshot(r.t.Context(), rd, []string{stats.Key}, views.Stored)
	if err != nil {
		r.t.Fatal(err)
	}
	h, err := views.Ensure(r.reg, stats.Fold())
	if err != nil {
		r.t.Fatal(err)
	}
	s, err := h.Get(snap)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

// Scenario "Step stats projection": a rebuild into the temporary store leaves the
// step_stats rows of the recorded session.
func TestRebuildLeavesTheStepStatsRows(t *testing.T) {
	r := open(t)
	if err := r.reg.Rebuild(t.Context(), stats.Key, views.RebuildScope{Sessions: []session.ID{recorded}}); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	for _, row := range r.rows().Rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(append(line, '\n'))
	}
	golden.Assert(t, "step_stats", b.Bytes())
}

var (
	rowSeq  = regexp.MustCompile(`<tr id="seq-\d+" data-seq="(\d+)"`)
	newer   = regexp.MustCompile(`<a id="log-newer" href="([^"]+)"`)
	totalOf = regexp.MustCompile(`<tr id="stats-total" data-input="(\d+)" data-cache-read="(\d+)" data-cache-write="(\d+)" data-output="(\d+)">`)
)

// Scenario "Log pages and totals of a recorded session".
func TestLogPagesAndTotalsOfARecordedSession(t *testing.T) {
	r := open(t)
	var export bytes.Buffer
	if err := r.st.Export(t.Context(), &export, string(recorded), sqlite.ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	var want []string
	var sum vocab.Usage
	attempts := 0
	for _, l := range strings.Split(strings.TrimSpace(export.String()), "\n") {
		var e struct {
			Seq  *int64 `json:"seq"`
			Type string `json:"type"`
			Data string `json:"data"`
		}
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatal(err)
		}
		if e.Seq == nil {
			continue
		}
		want = append(want, fmt.Sprint(*e.Seq))
		if e.Type == "assistant/message" || e.Type == "assistant/attempt" {
			var p struct{ Usage vocab.Usage }
			if err := json.Unmarshal([]byte(e.Data), &p); err != nil {
				t.Fatal(err)
			}
			attempts++
			sum.Input, sum.CacheRead = sum.Input+p.Usage.Input, sum.CacheRead+p.Usage.CacheRead
			sum.CacheWrite, sum.Output = sum.CacheWrite+p.Usage.CacheWrite, sum.Output+p.Usage.Output
		}
	}
	if attempts != 2 || len(want) <= inspect.DefaultLogPageSize {
		t.Fatalf("the fixture has %d attempts and %d events", attempts, len(want))
	}

	var got []string
	pages := 0
	for path := inspect.LogPath(recorded); path != ""; pages++ {
		code, body := r.get(path, "text/html")
		if code != http.StatusOK || pages > len(want) {
			t.Fatalf("page %d, %s = %d\n%s", pages, path, code, body)
		}
		for _, m := range rowSeq.FindAllStringSubmatch(body, -1) {
			got = append(got, m[1])
		}
		path = ""
		if m := newer.FindStringSubmatch(body); m != nil {
			path = strings.ReplaceAll(m[1], "&amp;", "&")
		}
	}
	if pages < 2 || !reflect.DeepEqual(got, want) {
		t.Errorf("%d pages show the events %v, want those of the export, each once and in order", pages, got)
	}

	code, body := r.get(inspect.StatsPath(recorded), "text/html")
	m := totalOf.FindStringSubmatch(body)
	if code != http.StatusOK || m == nil {
		t.Fatalf("the statistics page = %d without a totals row\n%s", code, body)
	}
	if got, want := strings.Join(m[1:], " "), fmt.Sprint(sum.Input, sum.CacheRead, sum.CacheWrite, sum.Output); got != want {
		t.Errorf("the totals row holds %s, want the attempts' %s", got, want)
	}
}

// The log filters, jumps, shows one event whole and how the folds stand, and both
// pages are the owner's alone.
func TestLogFiltersAndEventDetail(t *testing.T) {
	r := open(t)
	log := inspect.LogPath(recorded)
	var p inspect.LogPage
	code, body := r.get(log+"?type=assistant/message", "application/json")
	if err := json.Unmarshal([]byte(body), &p); code != http.StatusOK || err != nil {
		t.Fatalf("%d %v\n%s", code, err, body)
	}
	if len(p.Events) != 2 || p.More || p.Events[1].Seq != 214 || p.Events[1].Step != 2 || p.Events[1].Class != views.ClassCurrent || p.Next != p.Head {
		t.Errorf("the filtered page is %+v", p)
	}
	if _, body := r.get(log+"?seq=210", "text/html"); !strings.Contains(body, `<tr id="seq-210" data-seq="210" data-class="log-only" aria-current="true">`) ||
		!strings.Contains(body, `id="log-earlier"`) || !strings.Contains(body, `id="log-follow"`) || !strings.Contains(body, `data-fold="`+stats.Key+`"`) ||
		!strings.Contains(body, `href="/sessions/recorded/stats"`) || !strings.Contains(body, `hx-trigger="every 5s" `+web.RefreshAttr) {
		t.Errorf("the jump to 210 draws:\n%s", body)
	}
	if code, body := r.get(log+"/211", "text/html"); code != http.StatusOK || !strings.Contains(body, "line 104") || !strings.Contains(body, "?cold=1") {
		t.Errorf("event 211 = %d\n%s", code, body)
	}
	if _, body := r.get(log+"?type=none", "text/html"); !strings.Contains(body, `class="log-empty"`) {
		t.Errorf("an empty page says nothing:\n%s", body)
	}
	for path, want := range map[string]int{
		log + "?from=x": http.StatusBadRequest, log + "?seq=-1": http.StatusBadRequest, log + "?class=x": http.StatusBadRequest,
		log + "/x": http.StatusBadRequest, log + "/999": http.StatusNotFound, "/sessions/none/log": http.StatusNotFound,
		"/sessions/none/stats": http.StatusNotFound, inspect.StatsPath(recorded) + "?before=0": http.StatusBadRequest,
	} {
		if code, body := r.get(path, "text/html"); code != want {
			t.Errorf("%s = %d, want %d\n%s", path, code, want, body)
		}
	}
	r.who = access.Principal{Kind: access.KindShareViewer, ID: "v1"}
	for _, path := range []string{log, log + "/3", inspect.StatsPath(recorded)} {
		if code, body := r.get(path, "text/html"); code != http.StatusForbidden || strings.Contains(body, "data-seq") {
			t.Errorf("%s for a share viewer = %d, want 403", path, code)
		}
	}
}

// While the projections catch up, both pages ask again for the page they were asked
// for, and show it once they have; the follower of rows already drawn waits.
func TestPendingPagesKeepTheirSelection(t *testing.T) {
	st := open(t).st
	q := query.New(st)
	src := inspect.Source{Query: func() (*query.Service, store.Store, bool) { return q, st, true }}
	r := &rig{t: t, routes: web.New(web.Config{}, web.Options{Origin: func() string { return "http://dsh.test" },
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{access.OwnerPrincipal()}, true }})}
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	f, err := root.Apply("pages", func(ctx *cordis.Context) error {
		_, err := r.routes.Handle(ctx, append(stats.Routes(src, nil, t.Errorf), inspect.LogRoutes(src, 10, nil, t.Errorf, nil)...)...)
		return err
	})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	log, retry := inspect.LogPath(recorded), regexp.MustCompile(`<p role="status"[^>]* hx-get="([^"]+)"`)
	for _, c := range []struct{ path, want string }{
		{log, `data-seq="0"`},
		{log + "?from=100", `data-seq="100"`},
		{log + "?class=log-only&seq=200&type=tool%2Fcall", `<option selected>tool/call</option>`},
		{log + "?class=current&from=5&type=assistant%2Fmessage", `data-seq="214"`},
		{inspect.StatsPath(recorded), `<details data-turn="1"`},
		{inspect.StatsPath(recorded) + "?before=1", "No step has run yet."},
	} {
		q = query.New(st)
		_, asked := r.get(c.path, "text/html")
		q = query.New(st, query.WithMaxCatchUp(1))
		code, body := r.get(c.path, "text/html")
		m := retry.FindStringSubmatch(body)
		if code != http.StatusOK || m == nil || !strings.Contains(body, `hx-trigger="every 5s" `+web.RefreshAttr) {
			t.Fatalf("%s while behind = %d\n%s", c.path, code, body)
		}
		q = query.New(st)
		if code, body := r.get(html.UnescapeString(m[1]), "text/html"); code != http.StatusOK || body != asked || !strings.Contains(body, c.want) {
			t.Errorf("%s asks again for %s, which shows %d without %s\n%s", c.path, m[1], code, c.want, body)
		}
	}

	q = query.New(st, query.WithMaxCatchUp(1))
	req := httptest.NewRequest(http.MethodGet, "http://dsh.test"+log+"?from=217", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "log-follow")
	rec := httptest.NewRecorder()
	if r.routes.ServeHTTP(rec, req); rec.Code != http.StatusNoContent {
		t.Errorf("the follower is answered %d while behind, want 204\n%s", rec.Code, rec.Body)
	}
}

// script folds drafts logged at the given milliseconds.
type script struct {
	t    *testing.T
	recs []event.Record
}

func (s *script) at(ms int64, d event.Draft, err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatal(err)
	}
	rec, err := d.Stamp(event.Seq(len(s.recs)), ms)
	if err != nil {
		s.t.Fatal(err)
	}
	s.recs = append(s.recs, rec)
}

func (s *script) turn(ms int64, n int) {
	d, err := event.TurnStartType.Draft(event.TurnStart{Turn: n})
	s.at(ms, d, err)
}
func (s *script) step(ms int64, turn, n int) {
	d, err := event.StepStartType.Draft(event.StepStart{Turn: turn, Step: n})
	s.at(ms, d, err)
}
func (s *script) stepEnd(ms int64, turn, n int) {
	d, err := event.StepEndType.Draft(event.StepEnd{Turn: turn, Step: n})
	s.at(ms, d, err)
}
func (s *script) turnEnd(ms int64, n int, kind string) {
	d, err := event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: event.Reason{Kind: kind}})
	s.at(ms, d, err)
}
func (s *script) msg(role vocab.Role, b vocab.Block) vocab.Message {
	m, err := vocab.RestoreMessage(fmt.Sprintf("m%d", len(s.recs)), role, nil, b)
	if err != nil {
		s.t.Fatal(err)
	}
	return m
}
func (s *script) user(ms int64) {
	d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: s.msg(vocab.RoleUser, vocab.TextBlock("go"))})
	s.at(ms, d, err)
}
func (s *script) answer(ms int64, u vocab.Usage, tm event.Timing) {
	d, err := event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: s.msg(vocab.RoleAssistant, vocab.TextBlock("ok")), Usage: &u, Timing: &tm})
	s.at(ms, d, err)
}
func (s *script) call(ms int64, id string) {
	d, err := event.ToolCall.Draft(event.ToolCallPayload{CallID: id, Name: "read", Arguments: "{}"})
	s.at(ms, d, err)
}
func (s *script) result(ms int64, id string) {
	d, err := event.ToolResult.Draft(event.Append(), event.ToolResultPayload{Message: s.msg(vocab.RoleTool, vocab.ToolResultBlock(id, false, vocab.TextPart("x"))), CallID: id})
	s.at(ms, d, err)
}

func fold[S any](recs []event.Record, d views.Definition[S]) S {
	s := d.Init(session.Header{})
	for _, r := range recs {
		if len(d.Types) == 0 || slices.Contains(d.Types, r.Type) {
			s, _ = d.Apply(s, event.Of(r))
		}
	}
	return s
}

// The fold's cases (DH-T-XINSPECT-6): a failed attempt and its retry, parallel and
// nested calls, a steered step, and a cancelled one whose call has no result. The
// totals equal what the tokenUsage and stats projections count.
func TestFoldCases(t *testing.T) {
	s := &script{t: t}
	s.turn(0, 1)
	s.step(10, 1, 1)
	s.user(11)
	d, err := event.AssistantAttempt.Draft(event.AssistantAttemptPayload{Usage: &vocab.Usage{Input: 5, Total: 5}, Timing: &event.Timing{Start: 12, End: 20}, Failure: &vocab.Failure{Message: "busy"}})
	s.at(20, d, err)
	s.answer(60, vocab.Usage{Input: 100, CacheRead: 10, CacheWrite: 3, Output: 7, Total: 120}, event.Timing{Start: 30, FirstToken: 40, End: 60})
	s.call(100, "a")
	s.call(120, "b")
	n, err := tools.NestedCallType.Draft(tools.NestedCall{CallID: "n", Parent: "a", Name: "read", Arguments: "{}"})
	s.at(130, n, err)
	n, err = tools.NestedResultType.Draft(tools.NestedResult{CallID: "n", Parent: "a", Message: s.msg(vocab.RoleTool, vocab.ToolResultBlock("n", false, vocab.TextPart("x")))})
	s.at(140, n, err)
	s.result(200, "a")
	s.result(220, "b")
	s.stepEnd(230, 1, 1)
	s.step(240, 1, 2)
	s.answer(260, vocab.Usage{Input: 1, Output: 1, Total: 2}, event.Timing{Start: 245, FirstToken: 250, End: 260})
	s.stepEnd(261, 1, 2)
	s.step(270, 1, 3)
	s.user(271)
	s.answer(290, vocab.Usage{Output: 4, Total: 4}, event.Timing{Start: 272, FirstToken: 280, End: 290})
	s.call(300, "c")
	s.turnEnd(350, 1, event.ReasonAborted)

	got := fold(s.recs, stats.Fold())
	want := []stats.Row{
		{Turn: 1, Step: 1, Trigger: stats.TriggerPrompt, Start: 10, End: 230, FirstToken: 40, ModelMillis: 38, ToolMillis: 200, ToolUnionMillis: 120,
			Usage: vocab.Usage{Input: 105, CacheRead: 10, CacheWrite: 3, Output: 7, Total: 125}, Attempts: 2, FailedAttempts: 1, ToolCalls: 2, NestedCalls: 1},
		{Turn: 1, Step: 2, Trigger: stats.TriggerTool, Start: 240, End: 261, FirstToken: 250, ModelMillis: 15, Usage: vocab.Usage{Input: 1, Output: 1, Total: 2}, Attempts: 1},
		{Turn: 1, Step: 3, Trigger: stats.TriggerSteer, Start: 270, End: 350, FirstToken: 280, ModelMillis: 18, ToolMillis: 50, ToolUnionMillis: 50,
			Usage: vocab.Usage{Output: 4, Total: 4}, Attempts: 1, ToolCalls: 1},
	}
	if !reflect.DeepEqual(got.Rows, want) {
		t.Errorf("the rows are\n%+v\nwant\n%+v", got.Rows, want)
	}
	if got.Open || got.Running != 0 || len(got.Calls) != 0 {
		t.Errorf("a cancelled turn leaves %+v", got)
	}
	if st := fold(s.recs, views.StatsView()); got.Totals().ModelMillis != st.ModelMillis {
		t.Errorf("the model time is %d ms, the stats projection has %d", got.Totals().ModelMillis, st.ModelMillis)
	}
	usage, total := fold(s.recs, meter.UsageView()), got.Totals()
	if total.Usage != usage.Billed || total.Attempts != usage.Attempts {
		t.Errorf("the totals are %+v, the tokenUsage projection has %+v", total, usage)
	}

	// A state restored from its stored form folds on as the live one does.
	for cut := range s.recs {
		b, err := json.Marshal(fold(s.recs[:cut], stats.Fold()))
		if err != nil {
			t.Fatal(err)
		}
		def, state := stats.Fold(), stats.State{}
		if err := json.Unmarshal(b, &state); err != nil {
			t.Fatal(err)
		}
		def.Init = func(session.Header) stats.State { return state }
		if on := fold(s.recs[cut:], def); !reflect.DeepEqual(on.Rows, got.Rows) {
			t.Errorf("restored at %d the rows are %+v", cut, on.Rows)
		}
	}
}

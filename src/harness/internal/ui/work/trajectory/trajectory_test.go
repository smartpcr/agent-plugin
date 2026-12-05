package trajectory_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work/trajectory"
)

const origin = "http://dsh.test"

type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (p peer) FormToken() string           { return "form-" + p.p.ID }

type sessions struct{}

func (sessions) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	if v != "s1" {
		return nil, fmt.Errorf("%w: session %q", access.ErrUnknown, v)
	}
	return []access.Resource{{Kind: access.ResourceSession, ID: v}}, nil
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// steps is a session s1 of one turn: a prompt holding a released secret, then
// n steps of an answer and a shell call (the third one failing).
func steps(t *testing.T, n int) *query.Service {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	st := must[*sqlite.Store](t)(sqlite.OpenHome(t.Context(), temphome.New(t)))
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	h, err := session.NewService(r, st, session.Config{}).Create(t.Context(), nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(t.Context()) })
	d := must[event.Draft](t)
	msg := must[vocab.Message](t)
	put := func(dr event.Draft) {
		t.Helper()
		if _, err := h.Append(t.Context(), dr); err != nil {
			t.Fatal(err)
		}
	}
	put(d(event.TurnStartType.Draft(event.TurnStart{Turn: 1})))
	put(d(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("fix the build, token hunter2")))})))
	for i := 1; i <= n; i++ {
		call := fmt.Sprintf("c%d", i)
		args := fmt.Sprintf(`{"command":"make %d"}`, i)
		put(d(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: i})))
		put(d(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{
			Message: msg(vocab.NewMessage(vocab.RoleAssistant, vocab.TextBlock(fmt.Sprintf("thinking about step %d", i)),
				vocab.ToolUseBlock(call, "shell", []byte(args)))),
			Usage: &vocab.Usage{Total: 10 * i}, Timing: &event.Timing{Start: 1000, End: 1250}})))
		put(d(event.ToolCall.Draft(event.ToolCallPayload{CallID: call, Name: "shell", Arguments: args})))
		res := msg(vocab.RestoreMessage("r"+call, vocab.RoleTool, nil, vocab.ToolResultBlock(call, i == 3, vocab.TextPart(fmt.Sprintf("out %d", i)))))
		put(d(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{Message: res, CallID: call, IsError: i == 3})))
		put(d(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: i})))
	}
	return query.New(st)
}

func reader(q *query.Service, limit int) trajectory.Reader {
	return trajectory.Reader{Query: func() (*query.Service, bool) { return q, true }, Limit: limit,
		Mask: func(s string) string { return strings.ReplaceAll(s, "hunter2", "********") }}
}

func serve(t *testing.T, r trajectory.Reader) func(path string) (int, string) {
	t.Helper()
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: sessions{},
		Peer: func(*http.Request) (listen.Peer, bool) { return peer{access.OwnerPrincipal()}, true }})
	f, err := testkit.Tree(t).Use(cordis.Define("t", func(ctx *cordis.Context, _ cordis.None) error {
		_, err := routes.Handle(ctx, trajectory.Routes(r, t.Logf)...)
		return err
	}), cordis.None{})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	return func(path string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, origin+path, nil)
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
}

// TestWindowsAreStepAligned: reading back from the tail a few events at a
// time, and forward again from the start, each window starts on a step, so
// every call is read with its result, and together they hold every record
// once, in order (DH-D-UIWORK-1 paging).
func TestWindowsAreStepAligned(t *testing.T) {
	r := reader(steps(t, 6), 9)
	ctx := t.Context()
	all := trajectory.Fold(nil, nil)
	w, err := r.Tail(ctx, "s1")
	for pages := 0; ; pages++ {
		if err != nil {
			t.Fatal(err)
		}
		if pages > 20 {
			t.Fatal("paging back does not end")
		}
		if len(w.Records) > 0 && w.Records[0].Kind == trajectory.KindTool {
			t.Errorf("a window starts inside a step: %+v", w.Records[0])
		}
		all = append(append([]trajectory.Record(nil), w.Records...), all...)
		if !w.Earlier {
			break
		}
		w, err = r.Before(ctx, "s1", w.From)
	}
	check := func(label string, recs []trajectory.Record) {
		t.Helper()
		var tools, failed int
		for i, rec := range recs {
			if i > 0 && rec.Seq <= recs[i-1].Seq {
				t.Errorf("%s: record %s after %s", label, rec.ID, recs[i-1].ID)
			}
			if rec.Kind != trajectory.KindTool {
				continue
			}
			tools++
			if rec.State == trajectory.StateRunning || !rec.HasDur || rec.Title != "shell" || !strings.Contains(rec.Text, "out ") {
				t.Errorf("%s: tool record read apart from its result: %+v", label, rec)
			}
			if rec.State == trajectory.StateFailed {
				failed++
			}
		}
		if len(recs) != 13 || tools != 6 || failed != 1 {
			t.Errorf("%s: %d records (%d tools, %d failed), want 13 (6, 1)", label, len(recs), tools, failed)
		}
		if recs[0].Kind != trajectory.KindUser || strings.Contains(recs[0].Text, "hunter2") {
			t.Errorf("%s: first record %+v, want the masked prompt", label, recs[0])
		}
	}
	check("backward", all)

	var fwd []trajectory.Record
	w, err = r.After(ctx, "s1", 0)
	for pages := 0; err == nil; pages++ {
		if pages > 20 {
			t.Fatal("paging forward does not end")
		}
		fwd = append(fwd, w.Records...)
		if !w.More {
			break
		}
		w, err = r.After(ctx, "s1", w.Next)
	}
	if err != nil {
		t.Fatal(err)
	}
	check("forward", fwd)
}

// TestTrajectoryRoutes: the page opens on the newest steps with the earlier
// link and a following newer control; the rows route pages, searches by text
// and kind (secrets masked before matching) and goes on past a stopped
// search; record and turn links open the window that holds them with the
// record marked; the inspector pages one record's text; bad input is refused.
func TestTrajectoryRoutes(t *testing.T) {
	r := reader(steps(t, 6), 9)
	get := serve(t, r)
	code, page := get("/sessions/s1/trajectory")
	if code != http.StatusOK {
		t.Fatalf("open: %d %s", code, page)
	}
	for _, want := range []string{`id="traj-rows"`, "out 6", `class="traj-earlier" href="/sessions/s1/trajectory/rows?before=`,
		`id="traj-more"`, `hx-trigger="every 5s"`, `Turn 1 · step 6`, `60 tokens`, `250 ms`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q:\n%s", want, page)
		}
	}
	if strings.Contains(page, "fix the build") {
		t.Errorf("the tail holds the first step:\n%s", page)
	}

	_, hits := get("/sessions/s1/trajectory/rows?q=" + url.QueryEscape("OUT 3"))
	if !strings.Contains(hits, "1 matching record(s)") || !strings.Contains(hits, `data-state="failed"`) || strings.Contains(hits, "out 4") {
		t.Errorf("search for out 3:\n%s", hits)
	}
	if _, tools := get("/sessions/s1/trajectory/rows?kind=tool"); !strings.Contains(tools, "6 matching record(s)") {
		t.Errorf("kind filter:\n%s", tools)
	}
	if _, secret := get("/sessions/s1/trajectory/rows?q=hunter2"); !strings.Contains(secret, "0 matching record(s)") {
		t.Errorf("a masked secret is found:\n%s", secret)
	}

	f, err := r.Search(t.Context(), "s1", 0, "", trajectory.KindAssistant)
	if err != nil || len(f.Hits) != 6 || f.Stopped {
		t.Fatalf("search: %+v %v", f, err)
	}
	first := f.Hits[len(f.Hits)-1]
	code, linked := get("/sessions/s1/trajectory?record=" + url.QueryEscape(first.ID))
	if code != http.StatusOK || !strings.Contains(linked, `id="`+first.Anchor()+`" data-record="`+first.ID+`"`) ||
		!strings.Contains(linked, `aria-current="true"`) || !strings.Contains(linked, "thinking about step 1") {
		t.Errorf("record link %s: %d\n%s", first.ID, code, linked)
	}
	if !strings.Contains(linked, `href="`+trajectory.RecordLink("s1", first)+`"`) {
		t.Errorf("rows do not link to themselves:\n%s", linked)
	}
	if code, turn := get("/sessions/s1/trajectory?turn=1"); code != http.StatusOK || !strings.Contains(turn, "fix the build, token ********") {
		t.Errorf("turn link: %d\n%s", code, turn)
	}

	defer func(n int) { trajectory.InspectorPageBytes = n }(trajectory.InspectorPageBytes)
	trajectory.InspectorPageBytes = 8
	insp := "/sessions/s1/trajectory/records/" + url.PathEscape(first.ID)
	code, p1 := get(insp)
	if code != http.StatusOK || !strings.Contains(p1, `<pre class="traj-body">thinking</pre>`) || !strings.Contains(p1, "?from=8") ||
		strings.Contains(p1, "traj-page-earlier") {
		t.Errorf("inspector first page: %d\n%s", code, p1)
	}
	if _, p2 := get(insp + "?from=8"); !strings.Contains(p2, `<pre class="traj-body"> about s</pre>`) || !strings.Contains(p2, "?from=0") {
		t.Errorf("inspector second page:\n%s", p2)
	}

	for path, want := range map[string]int{
		"/sessions/s1/trajectory?turn=9":             http.StatusNotFound,
		"/sessions/s1/trajectory?record=x":           http.StatusBadRequest,
		"/sessions/s1/trajectory/rows?kind=nope":     http.StatusBadRequest,
		"/sessions/s1/trajectory/rows?after=-1":      http.StatusBadRequest,
		"/sessions/s1/trajectory/records/tool:99999": http.StatusNotFound,
		"/sessions/s2/trajectory":                    http.StatusNotFound,
	} {
		if code, body := get(path); code != want {
			t.Errorf("%s: %d, want %d\n%s", path, code, want, body)
		}
	}
}

// TestSearchGoesOn: a search that reads its window budget stops with a link
// that goes on from where it stopped, and the next part finds the rest.
func TestSearchGoesOn(t *testing.T) {
	r := reader(steps(t, 30), 6)
	f, err := r.Search(t.Context(), "s1", 0, "shell", trajectory.KindTool)
	if err != nil {
		t.Fatal(err)
	}
	if !f.Stopped || len(f.Hits) == 0 || len(f.Hits) >= 30 {
		t.Fatalf("first part: %d hits, stopped %v", len(f.Hits), f.Stopped)
	}
	rest, err := r.Search(t.Context(), "s1", f.Before, "shell", trajectory.KindTool)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(f.Hits) + len(rest.Hits); got != 30 || rest.Stopped {
		t.Errorf("both parts: %d hits (rest stopped %v), want 30", got, rest.Stopped)
	}
	get := serve(t, r)
	if _, body := get("/sessions/s1/trajectory/rows?q=shell&kind=tool"); !strings.Contains(body, `class="traj-search-more"`) ||
		!strings.Contains(body, "before="+fmt.Sprint(f.Before)) {
		t.Errorf("a stopped search offers no way on:\n%s", body)
	}
}

package trajectory_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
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

// open is an empty session s1 and a writer of its log.
func open(t *testing.T) (*query.Service, func(event.Draft, error)) { return openAt(t, nil) }

// openAt is open with the log's times read from clock.
func openAt(t *testing.T, clock func() int64) (*query.Service, func(event.Draft, error)) {
	t.Helper()
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	st := must[*sqlite.Store](t)(sqlite.OpenHome(t.Context(), temphome.New(t)))
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	h, err := session.NewService(r, st, session.Config{Clock: clock}).Create(t.Context(), nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(t.Context()) })
	return query.New(st), func(dr event.Draft, err error) {
		t.Helper()
		if err == nil {
			_, err = h.Append(t.Context(), dr)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// steps is a session s1 of one turn: a prompt holding a released secret, then
// n steps of an answer and a shell call (the third one failing).
func steps(t *testing.T, n int) *query.Service {
	t.Helper()
	q, put := open(t)
	msg := must[vocab.Message](t)
	put(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	put(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("fix the build, token hunter2")))}))
	for i := 1; i <= n; i++ {
		call := fmt.Sprintf("c%d", i)
		args := fmt.Sprintf(`{"command":"make %d"}`, i)
		put(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: i}))
		put(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{
			Message: msg(vocab.NewMessage(vocab.RoleAssistant, vocab.TextBlock(fmt.Sprintf("thinking about step %d", i)),
				vocab.ToolUseBlock(call, "shell", []byte(args)))),
			Usage: &vocab.Usage{Total: 10 * i}, Timing: &event.Timing{Start: 1000, End: 1250}}))
		put(event.ToolCall.Draft(event.ToolCallPayload{CallID: call, Name: "shell", Arguments: args}))
		put(result(t, call, fmt.Sprintf("out %d", i), i == 3))
		put(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: i}))
	}
	return q
}

func result(t *testing.T, call, out string, failed bool) (event.Draft, error) {
	res := must[vocab.Message](t)(vocab.RestoreMessage("r"+call, vocab.RoleTool, nil, vocab.ToolResultBlock(call, failed, vocab.TextPart(out))))
	return event.ToolResult.Draft(event.Append(), event.ToolResultPayload{Message: res, CallID: call, IsError: failed})
}

func reader(q *query.Service, limit int) trajectory.Reader {
	return trajectory.Reader{Query: func() (*query.Service, bool) { return q, true }, Limit: limit,
		Mask: func(s string) string { return strings.ReplaceAll(s, "hunter2", "********") }}
}

func serve(t *testing.T, r trajectory.Reader) func(path string) (int, string) {
	t.Helper()
	get := navigate(t, r)
	return func(path string) (int, string) { return get(path, true) }
}

// navigate is serve that also draws full navigations (htmx false), through a
// layout writing the body's session cursor around the page.
func navigate(t *testing.T, r trajectory.Reader) func(path string, htmx bool) (int, string) {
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
	routes.SetLayout(func(_ context.Context, w io.Writer, _ ui.Req, p ui.Page) error {
		_, err := fmt.Fprintf(w, `<body data-session="%s" data-cursor="%d">%s</body>`, p.Session, p.Cursor, p.Main)
		return err
	})
	return func(path string, htmx bool) (int, string) {
		req := httptest.NewRequest(http.MethodGet, origin+path, nil)
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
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
	// The page's stream goes on from the head it was drawn at, not from the
	// log's start: a replay's transcript frames have no target here.
	q, ok := r.Query()
	if !ok {
		t.Fatal("no query")
	}
	head, herr := q.Observe(t.Context(), "s1", query.Window{Limit: 1})
	if herr != nil || head.Head < 2 {
		t.Fatalf("head: %+v %v", head.Head, herr)
	}
	_, doc := navigate(t, r)("/sessions/s1/trajectory", false)
	if !strings.Contains(doc, fmt.Sprintf(`<body data-session="s1" data-cursor="%d">`, head.Head)) {
		t.Errorf("the page is not drawn at the head %d:\n%.300s", head.Head, doc)
	}
	// The session stream's transcript frames need their targets, out of sight.
	if !strings.Contains(doc, `<div class="traj-stream" hidden><section id="transcript"></section><div id="transcript-live"></div><div id="stream-cursor"></div></div>`) {
		t.Errorf("the page holds no hidden transcript targets:\n%s", doc)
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
		"/sessions/s1/trajectory?kind=nope":          http.StatusBadRequest,
		"/sessions/s1/trajectory?at=x":               http.StatusBadRequest,
		"/sessions/s1/trajectory?turn=x":             http.StatusBadRequest,
		"/sessions/s1/trajectory/rows?before=x":      http.StatusBadRequest,
		insp + "?from=-1":                            http.StatusBadRequest,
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

// TestStoreFailuresAreAnswered: every trajectory read answers 503 while no
// session store runs, 404 for a session the store does not hold and 500 when
// the store fails, whose error stays out of the answer.
func TestStoreFailuresAreAnswered(t *testing.T) {
	openStore := func() *sqlite.Store {
		return must[*sqlite.Store](t)(sqlite.OpenHome(t.Context(), temphome.New(t)))
	}
	empty, closed := openStore(), openStore()
	t.Cleanup(func() { _ = empty.Close(t.Context()) })
	if err := closed.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, cause := query.New(closed).Head(t.Context(), "s1")
	if cause == nil {
		t.Fatal("a closed store still answers")
	}
	for name, tc := range map[string]struct {
		r    trajectory.Reader
		want int
	}{
		"no store":     {trajectory.Reader{Query: func() (*query.Service, bool) { return nil, false }}, http.StatusServiceUnavailable},
		"no session":   {reader(query.New(empty), 9), http.StatusNotFound},
		"closed store": {reader(query.New(closed), 9), http.StatusInternalServerError},
	} {
		t.Run(name, func(t *testing.T) {
			get := serve(t, tc.r)
			for _, path := range []string{"", "?turn=1", "?at=1", "/rows", "/rows?q=x", "/rows?before=5", "/rows?after=1", "/records/user:2"} {
				code, body := get("/sessions/s1/trajectory" + path)
				if code != tc.want {
					t.Errorf("%q: %d, want %d\n%s", path, code, tc.want, body)
				}
				if tc.want == http.StatusInternalServerError && strings.Contains(body, cause.Error()) {
					t.Errorf("%q: the answer holds the store's error %q:\n%s", path, cause, body)
				}
			}
		})
	}
}

// TestLongTextIsCutInItsRow: a row draws the first ExcerptRunes characters of
// a longer text, counted in runes, and still draws the file named after the
// cut; a text of just that length is drawn whole.
func TestLongTextIsCutInItsRow(t *testing.T) {
	q, put := open(t)
	put(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	whole := strings.Repeat("é", trajectory.ExcerptRunes)
	for _, s := range []string{whole, whole + "ü [late.png](dsh-attachment:r9)"} {
		put(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: must[vocab.Message](t)(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock(s)))}))
	}
	code, page := serve(t, reader(q, 0))("/sessions/s1/trajectory")
	if code != http.StatusOK {
		t.Fatalf("open: %d %s", code, page)
	}
	for _, want := range []string{`<p class="traj-excerpt">` + whole + `</p>`, `<p class="traj-excerpt">` + whole + `…</p>`} {
		if strings.Count(page, want) != 1 {
			t.Errorf("%d rows draw %.40q, want 1:\n%s", strings.Count(page, want), want, page)
		}
	}
	if !strings.Contains(page, `src="/sessions/s1/attachments/r9"`) {
		t.Errorf("the file named after the cut is not drawn:\n%s", page)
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

// TestOpenStepSettlesInPlace: a call drawn running at the head sits inside the
// follower, whose next read folds that step again, so the call comes back
// once, settled with its own name and arguments, ahead of the newer step,
// never as a second record holding only the result (DH-D-UIWORK-1: the open
// step is a state region).
func TestOpenStepSettlesInPlace(t *testing.T) {
	q, put := open(t)
	msg := must[vocab.Message](t)
	put(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	put(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("go")))}))
	put(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}))
	put(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{
		Message: msg(vocab.NewMessage(vocab.RoleAssistant, vocab.ToolUseBlock("c1", "shell", []byte(`{"command":"make 1"}`))))}))
	put(event.ToolCall.Draft(event.ToolCallPayload{CallID: "c1", Name: "shell", Arguments: `{"command":"make 1"}`}))
	get := serve(t, reader(q, 50))
	_, page := get("/sessions/s1/trajectory")
	more := strings.Index(page, `id="traj-more"`)
	call := strings.Index(page, `data-kind="tool" data-state="running"`)
	if more < 0 || call < more {
		t.Fatalf("the running call is not inside the follower:\n%s", page)
	}
	next := page[strings.Index(page[more:], `hx-get="`)+more+len(`hx-get="`):]
	next = strings.ReplaceAll(next[:strings.Index(next, `"`)], "&amp;", "&")

	put(result(t, "c1", "built", false))
	put(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 1}))
	put(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 2}))
	put(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: msg(vocab.NewMessage(vocab.RoleAssistant, vocab.TextBlock("all done")))}))
	_, rows := get(next)
	if n := strings.Count(rows, `data-kind="tool"`); n != 1 {
		t.Fatalf("the follow-on holds %d tool records, want the call once:\n%s", n, rows)
	}
	tool, follower := strings.Index(rows, `data-kind="tool" data-state="done"`), strings.Index(rows, `id="traj-more"`)
	if tool < 0 || follower < tool || !strings.Contains(rows, `<span class="traj-title">shell</span>`) || !strings.Contains(rows, "make 1") {
		t.Errorf("the call is not drawn settled with its name and arguments before the follower:\n%s", rows)
	}
	if done := strings.Index(rows, "all done"); done < follower {
		t.Errorf("the newer, open step is not inside the follower:\n%s", rows)
	}
}

// TestLongStepStaysWhole: with a window of four events, a step of eight calls
// whose results come after all of them is read whole both ways, and a
// developer message is folded and found (DH-D-UIWORK-1 paging).
func TestLongStepStaysWhole(t *testing.T) {
	q, put := open(t)
	msg := must[vocab.Message](t)
	put(event.DeveloperMessage.Draft(event.Append(), event.MessagePayload{Message: msg(vocab.NewMessage(vocab.RoleDeveloper, vocab.TextBlock("prefer small diffs")))}))
	put(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	put(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("go")))}))
	put(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}))
	var uses []vocab.Block
	for i := 1; i <= 8; i++ {
		uses = append(uses, vocab.ToolUseBlock(fmt.Sprintf("c%d", i), "shell", []byte(`{}`)))
	}
	put(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: msg(vocab.NewMessage(vocab.RoleAssistant, uses...))}))
	for i := 1; i <= 8; i++ {
		put(event.ToolCall.Draft(event.ToolCallPayload{CallID: fmt.Sprintf("c%d", i), Name: "shell", Arguments: `{}`}))
	}
	for i := 1; i <= 8; i++ {
		put(result(t, fmt.Sprintf("c%d", i), fmt.Sprintf("out %d", i), false))
	}
	put(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 1}))
	put(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 2}))
	put(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: msg(vocab.NewMessage(vocab.RoleAssistant, vocab.TextBlock("done")))}))
	put(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 2}))

	r, ctx := reader(q, 4), t.Context()
	check := func(label string, recs []trajectory.Record) {
		t.Helper()
		tools := 0
		for _, rec := range recs {
			if rec.Kind == trajectory.KindTool {
				tools++
				if rec.Title != "shell" || rec.State != trajectory.StateDone || !strings.Contains(rec.Text, "out ") {
					t.Errorf("%s: a call read apart from its result: %+v", label, rec)
				}
			}
		}
		if tools != 8 {
			t.Errorf("%s: %d tool records, want 8", label, tools)
		}
	}
	var back []trajectory.Record
	w, err := r.Tail(ctx, "s1")
	for pages := 0; err == nil; pages++ {
		if pages > 20 {
			t.Fatal("paging back does not end")
		}
		back = append(append([]trajectory.Record(nil), w.Records...), back...)
		if !w.Earlier {
			break
		}
		w, err = r.Before(ctx, "s1", w.From)
	}
	if err != nil {
		t.Fatal(err)
	}
	check("backward", back)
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
	if fwd[0].Kind != trajectory.KindSystem || fwd[0].Title != "developer/message" || fwd[0].Text != "prefer small diffs" {
		t.Errorf("the developer message is not the first record: %+v", fwd[0])
	}
	if f, err := r.Search(ctx, "s1", 0, "SMALL DIFFS", ""); err != nil || len(f.Hits) != 1 || f.Hits[0].Title != "developer/message" {
		t.Errorf("search for the developer message: %+v %v", f, err)
	}
}

// TestInspectorPagesToTheEnd: an offset at or past the end is the empty last
// page, and paging multibyte text a few bytes at a time cuts on characters
// and loses nothing.
func TestInspectorPagesToTheEnd(t *testing.T) {
	defer func(n int) { trajectory.InspectorPageBytes = n }(trajectory.InspectorPageBytes)
	trajectory.InspectorPageBytes = 2
	rec := trajectory.Record{ID: "tool:4", Kind: trajectory.KindTool, Text: "日本語ok"}
	for _, from := range []int{len(rec.Text), len(rec.Text) + 7} {
		in := trajectory.Inspect("s1", rec, from)
		if in.Text != "" || in.From != len(rec.Text) || in.Later != "" || in.Earlier == "" {
			t.Errorf("from %d: %+v", from, in)
		}
	}
	if in := trajectory.Inspect("s1", rec, 1); in.From != 0 || in.Text != "日" {
		t.Errorf("from inside a character: %+v", in)
	}
	var got strings.Builder
	for from, n := 0, 0; ; n++ {
		if n > 20 {
			t.Fatal("paging does not end")
		}
		in := trajectory.Inspect("s1", rec, from)
		got.WriteString(in.Text)
		if in.Later == "" {
			break
		}
		from = must[int](t)(strconv.Atoi(in.Later[strings.LastIndex(in.Later, "=")+1:]))
	}
	if got.String() != rec.Text {
		t.Errorf("pages joined: %q, want %q", got.String(), rec.Text)
	}
}

// longStep is session s1 of one turn whose one step calls c1 and n other
// tools, reads their results, then c1's.
func longStep(t *testing.T, n int) *query.Service {
	t.Helper()
	q, put := open(t)
	msg := must[vocab.Message](t)
	put(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	put(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}))
	uses := []vocab.Block{vocab.ToolUseBlock("c1", "shell", []byte(`{}`))}
	for i := range n {
		uses = append(uses, vocab.ToolUseBlock(fmt.Sprintf("f%d", i), "read", []byte(`{}`)))
	}
	put(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: msg(vocab.NewMessage(vocab.RoleAssistant, uses...))}))
	put(event.ToolCall.Draft(event.ToolCallPayload{CallID: "c1", Name: "shell", Arguments: `{}`}))
	for i := range n {
		put(event.ToolCall.Draft(event.ToolCallPayload{CallID: fmt.Sprintf("f%d", i), Name: "read", Arguments: `{}`}))
	}
	for i := range n {
		put(result(t, fmt.Sprintf("f%d", i), "read", false))
	}
	put(result(t, "c1", "built at last", false))
	put(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 1}))
	return q
}

// TestInspectorReadsTheStepTheListReads: a result more than one query window
// after its call is settled the same in the list and in the inspector
// (record lookup reads the whole step, not one window from the call).
func TestInspectorReadsTheStepTheListReads(t *testing.T) {
	r, ctx := reader(longStep(t, query.MaxWindow/2+20), 0), t.Context()
	w, err := r.Tail(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	var listed trajectory.Record
	for _, rec := range w.Records {
		if rec.Call == "c1" {
			listed = rec
		}
	}
	if listed.State != trajectory.StateDone || !strings.Contains(listed.Text, "built at last") || w.Cut {
		t.Fatalf("the list does not read c1 settled: %+v (cut %v)", listed, w.Cut)
	}
	found, ok, err := r.Find(ctx, "s1", listed.ID)
	if err != nil || !ok || found.State != listed.State || found.Text != listed.Text || found.Last != listed.Last {
		t.Fatalf("the inspector reads %+v (%v, %v), the list %+v", found, ok, err, listed)
	}
	code, body := serve(t, r)(trajectory.Path("s1") + "/records/" + url.PathEscape(listed.ID))
	if code != http.StatusOK || !strings.Contains(body, "built at last") {
		t.Errorf("the inspector route answered %d:\n%s", code, body)
	}
}

// TestOverlongStepSaysItIsCut: a step longer than MaxStepEvents is shown in
// parts each marked cut, on the page as a note; whole steps are never marked.
func TestOverlongStepSaysItIsCut(t *testing.T) {
	defer func(n int) { trajectory.MaxStepEvents = n }(trajectory.MaxStepEvents)
	trajectory.MaxStepEvents = 6
	r, ctx := reader(longStep(t, 12), 4), t.Context()
	cut := 0
	w, err := r.Tail(ctx, "s1")
	for pages := 0; err == nil; pages++ {
		if pages > 20 {
			t.Fatal("paging back does not end")
		}
		if w.Cut {
			cut++
		}
		if !w.Earlier {
			break
		}
		w, err = r.Before(ctx, "s1", w.From)
	}
	if err != nil || cut == 0 {
		t.Fatalf("no window of the overlong step is marked cut (%v)", err)
	}
	if w, err := r.At(ctx, "s1", 9); err != nil || !w.Cut {
		t.Errorf("the window at an event deep in the step: cut %v, %v", w.Cut, err)
	}
	if code, body := serve(t, r)(trajectory.Path("s1")); code != http.StatusOK || !strings.Contains(body, `class="traj-cut"`) || !strings.Contains(body, "longer than 6 events") {
		t.Errorf("the page does not say the step is cut (%d):\n%s", code, body)
	}
	// A search hit from the cut step keeps the qualification.
	if f, err := r.Search(ctx, "s1", 0, "built at last", ""); err != nil || len(f.Hits) == 0 || !f.Cut {
		t.Errorf("a search hit inside the cut step: %+v, %v", f, err)
	}
	if code, body := serve(t, r)(trajectory.Path("s1") + "/rows?q=built+at+last"); code != http.StatusOK || !strings.Contains(body, `class="traj-cut"`) {
		t.Errorf("the search results do not say the step is cut (%d):\n%s", code, body)
	}

	whole := reader(steps(t, 6), 9)
	if f, err := whole.Search(ctx, "s1", 0, "", "tool"); err != nil || len(f.Hits) == 0 || f.Cut {
		t.Errorf("a search over whole steps: hits %d, cut %v, %v", len(f.Hits), f.Cut, err)
	}
	w, err = whole.Tail(ctx, "s1")
	for pages := 0; err == nil; pages++ {
		if pages > 20 {
			t.Fatal("paging back does not end")
		}
		if w.Cut {
			t.Errorf("a window of whole steps is marked cut: %+v", w)
		}
		if !w.Earlier {
			break
		}
		w, err = whole.Before(ctx, "s1", w.From)
	}
}

// TestAgentMessageIsARecord: a message another agent sent, spliced into the
// inbox, is an input record from its sender at the link the team timeline
// gives it.
func TestAgentMessageIsARecord(t *testing.T) {
	q, put := open(t)
	put(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	put(agent.SplicedType.Draft(agent.Splice{List: agent.ListNextStep, Inserted: []agent.InboxMessage{
		{ID: "m1", Source: subagent.SourceAgentMessage, By: "lead", Text: "Message from agent lead:\nplease review, token hunter2"},
		{ID: "u1", Source: "user", Text: "not an agent"}}}))
	r := reader(q, 0)
	w, err := r.Tail(t.Context(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Records) != 1 || w.Records[0].Kind != trajectory.KindUser || w.Records[0].Title != "lead" ||
		!strings.Contains(w.Records[0].Text, "please review, token ********") || strings.Contains(w.Records[0].Text, "not an agent") {
		t.Fatalf("the spliced agent message is not one masked record from lead: %+v", w.Records)
	}
	link := trajectory.MessageLink("s1", w.Records[0].Seq)
	code, body := serve(t, r)(strings.SplitN(link, "#", 2)[0])
	if code != http.StatusOK || !strings.Contains(body, `id="`+w.Records[0].Anchor()+`"`) || !strings.Contains(body, `aria-current="true"`) ||
		!strings.Contains(body, "please review") {
		t.Errorf("the message link does not open the message (%d):\n%s", code, body)
	}
}

// TestRowsDrawTheGallery: a user message, an assistant answer and a tool
// result naming attachments each draw the shared gallery partial after their
// row, every address the session's byte route; a developer message naming one
// draws none (DH-D-UICHAT-9: one gallery for user messages, assistant output,
// tool results and trajectory rows).
func TestRowsDrawTheGallery(t *testing.T) {
	q, put := open(t)
	msg := must[vocab.Message](t)
	put(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	put(event.DeveloperMessage.Draft(event.Append(), event.MessagePayload{Message: msg(vocab.NewMessage(vocab.RoleDeveloper, vocab.TextBlock("see [dev.png](dsh-attachment:rdev)")))}))
	put(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(vocab.NewMessage(vocab.RoleUser, vocab.TextBlock("look [shot.png](dsh-attachment:r1)")))}))
	put(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}))
	put(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{
		Message: msg(vocab.NewMessage(vocab.RoleAssistant, vocab.TextBlock("wrote [notes.txt](dsh-attachment:r2)"),
			vocab.ToolUseBlock("c1", "plot", []byte(`{}`)), vocab.ToolUseBlock("c2", "read_image", []byte(`{}`))))}))
	put(event.ToolCall.Draft(event.ToolCallPayload{CallID: "c1", Name: "plot", Arguments: `{}`}))
	put(result(t, "c1", "drew [plot.png](dsh-attachment:r3)", false))
	// A shipped image tool names no chip: its result carries an image part.
	put(event.ToolCall.Draft(event.ToolCallPayload{CallID: "c2", Name: "read_image", Arguments: `{}`}))
	put(event.ToolResult.Draft(event.Append(), event.ToolResultPayload{CallID: "c2", Message: msg(vocab.RestoreMessage("rc2", vocab.RoleTool, nil,
		vocab.ToolResultBlock("c2", false, vocab.TextPart("a.png: image/png, 4x4"), vocab.ImagePart("image/png", "image:r4"))))}))
	put(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 1}))

	code, page := serve(t, reader(q, 50))("/sessions/s1/trajectory")
	if code != http.StatusOK {
		t.Fatalf("trajectory page: %d\n%s", code, page)
	}
	if n := strings.Count(page, "<dsh-filedrag "); n != 4 {
		t.Errorf("the page draws %d galleries, want one each for the user, assistant and two tool rows:\n%s", n, page)
	}
	for _, want := range []string{
		`<img class="fa-thumb" src="/sessions/s1/attachments/r1"`,
		`href="/sessions/s1/attachments/r2?download=notes.txt"`,
		`<img class="fa-thumb" src="/sessions/s1/attachments/r3"`,
		`<img class="fa-thumb" src="/sessions/s1/attachments/image:r4" alt="image.png"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s:\n%s", want, page)
		}
	}
	if strings.Contains(page, "/attachments/rdev") {
		t.Errorf("a developer message drew a gallery:\n%s", page)
	}
	for _, kind := range []string{trajectory.KindUser, trajectory.KindAssistant, trajectory.KindTool} {
		row := page[strings.Index(page, `data-kind="`+kind+`"`):]
		row = row[:strings.Index(row, "</li>")]
		if !strings.Contains(row, "<dsh-filedrag ") {
			t.Errorf("the %s row holds no gallery:\n%s", kind, row)
		}
	}
}

// TestGalleryMasksCredentialsInNames: a file whose name holds a credential, a
// value the secret store released or a key of the format table, keeps its place
// in the gallery under a masked name, as in the transcript, in a message and in
// a tool result; a file a call and its result both name is drawn once.
func TestGalleryMasksCredentialsInNames(t *testing.T) {
	apiKey := "sk-proj-" + strings.Repeat("Ab3x", 8)
	q, put := open(t)
	msg := must[vocab.Message](t)
	put(event.TurnStartType.Draft(event.TurnStart{Turn: 1}))
	put(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg(vocab.NewMessage(vocab.RoleUser,
		vocab.TextBlock("see ["+apiKey+".png](dsh-attachment:image:aa) and [hunter2 notes.txt](dsh-attachment:file:bb)")))}))
	put(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1}))
	put(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{
		Message: msg(vocab.NewMessage(vocab.RoleAssistant, vocab.ToolUseBlock("c1", "plot", []byte(`{}`))))}))
	put(event.ToolCall.Draft(event.ToolCallPayload{CallID: "c1", Name: "plot", Arguments: `{"in":"[hunter2 in.txt](dsh-attachment:file:cc)"}`}))
	put(result(t, "c1", "read [hunter2 in.txt](dsh-attachment:file:cc), drew [hunter2.png](dsh-attachment:image:dd)", false))
	put(event.StepEndType.Draft(event.StepEnd{Turn: 1, Step: 1}))

	r := reader(q, 50)
	r.Mask = func(s string) string { return strings.ReplaceAll(s, "hunter2", mask.Redacted) }
	code, page := serve(t, r)("/sessions/s1/trajectory")
	if code != http.StatusOK {
		t.Fatalf("trajectory page: %d\n%s", code, page)
	}
	if strings.Contains(page, "hunter2") || strings.Contains(page, `data-name="`+apiKey) {
		t.Errorf("a credential in a file's name is drawn:\n%s", page)
	}
	for _, want := range []string{
		`data-name="` + mask.Redacted + `.png" data-ref="image:aa"`,
		`data-name="` + mask.Redacted + ` notes.txt" data-ref="file:bb"`,
		`data-name="` + mask.Redacted + ` in.txt" data-ref="file:cc"`,
		`data-name="` + mask.Redacted + `.png" data-ref="image:dd"`,
		`src="/sessions/s1/attachments/image:dd"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s:\n%s", want, page)
		}
	}
	if n := strings.Count(page, `data-ref="file:cc"`); n != 1 {
		t.Errorf("a file the call and its result name is drawn %d times, want 1:\n%s", n, page)
	}
}

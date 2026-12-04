package toolcard

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

type ownerPeer struct{ ctx context.Context }

func (ownerPeer) ID() string                  { return "p1" }
func (ownerPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (p ownerPeer) Context() context.Context  { return p.ctx }
func (ownerPeer) FormToken() string           { return "form-p1" }

var lazyURL = regexp.MustCompile(`<details class="tc-output" data-lazy="output"[^>]* hx-get="([^"]+)"`)

// Long sessions fetch closed work on demand (DH-D-UICONV-8, DH-T-UICONV-17): a
// settled card is drawn with its line count and an address, never its output;
// conversation.body returns the output as of the address's cut, a page of
// OutputHeadLines lines at a time with a button for the next page.
func TestClosedCardFetchesItsOutputOnDemand(t *testing.T) {
	home := temphome.New(t)
	r := cordis.New()
	r.Loggers().ClearExporters()
	t.Cleanup(r.Dispose)
	st := must(sqlite.OpenHome(t.Context(), home))
	t.Cleanup(func() { _ = st.Close(t.Context()) })
	svc := session.NewService(r, st, session.Config{})
	h := must(svc.Create(t.Context(), nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}}))
	t.Cleanup(func() { _ = h.Close(t.Context()) })
	var out strings.Builder
	for i := range OutputHeadLines + 3 {
		fmt.Fprintf(&out, "out-%d <b>\n", i)
	}
	use := must(vocab.RestoreMessage("a1", vocab.RoleAssistant, nil, vocab.ToolUseBlock("c1", "shell", json.RawMessage(`{"command":"cat log"}`))))
	must(h.AppendGroup(t.Context(), []event.Draft{
		must(event.TurnStartType.Draft(event.TurnStart{Turn: 1})),
		must(event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})),
		must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: use})),
		callDraft(),
	}))
	must(h.AppendGroup(t.Context(), []event.Draft{resultDraft(false, `{"stage":"shape"}`, out.String())}))

	q := query.New(st)
	tr := transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return q, true }})
	must(tr.Define(Def()))
	en := ui.Req{Lang: "en"}
	page := must(tr.Page(t.Context(), en, "s1")).Main.String()
	m := lazyURL.FindStringSubmatch(page)
	switch {
	case m == nil:
		t.Fatalf("the settled card has no lazy output address:\n%s", page)
	case strings.Contains(page, "out-0"):
		t.Fatalf("the closed card carries its output:\n%s", page)
	case !strings.Contains(page, fmt.Sprintf("%d lines", OutputHeadLines+3)):
		t.Errorf("the closed card does not say how many lines it holds:\n%s", page)
	}
	addr := html.UnescapeString(m[1])

	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return ownerPeer{t.Context()}, true },
		Resolver: access.Stores{Sessions: q}})
	if _, err := routes.Handle(testkit.Tree(t), tr.Routes()...); err != nil {
		t.Fatal(err)
	}
	get := func(u string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, u, nil)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}

	first := get(addr)
	body := first.Body.String()
	more := regexp.MustCompile(`<button type="button" class="tc-more" hx-get="([^"]+)"`).FindStringSubmatch(body)
	switch {
	case first.Code != http.StatusOK:
		t.Fatalf("GET %s = %d: %s", addr, first.Code, body)
	case !strings.Contains(body, "out-0 &lt;b&gt;") || !strings.Contains(body, fmt.Sprintf("out-%d ", OutputHeadLines-1)):
		t.Errorf("the first page lacks its lines: %.300q", body)
	case strings.Contains(body, fmt.Sprintf("out-%d ", OutputHeadLines)) || strings.Contains(body, "<b>"):
		t.Errorf("the first page runs past %d lines or draws markup", OutputHeadLines)
	case more == nil || !strings.Contains(body, "Show 3 more lines"):
		t.Fatalf("the first page offers no next page: ...%q", body[max(0, len(body)-300):])
	}
	second := get(html.UnescapeString(more[1]))
	if b := second.Body.String(); second.Code != http.StatusOK || !strings.Contains(b, fmt.Sprintf("out-%d ", OutputHeadLines+2)) ||
		strings.Contains(b, "out-0 ") || strings.Contains(b, "tc-more") {
		t.Errorf("the second page = %d %.300q", second.Code, b)
	}

	// The address is cut-consistent: as of the record before the result the
	// call had no output, so there is no body; nor for a part, page, node or
	// session that does not exist.
	at := regexp.MustCompile(`at=(\d+)`).FindStringSubmatch(addr)
	early := strings.Replace(addr, "at="+at[1], "at="+strconv.Itoa(must(strconv.Atoi(at[1]))-1), 1)
	for u, want := range map[string]int{
		early: http.StatusNotFound,
		strings.Replace(addr, "part=output", "part=args", 1): http.StatusNotFound,
		addr + "&from=999": http.StatusNotFound,
		strings.Replace(addr, "/nodes/", "/nodes/x", 1):            http.StatusNotFound,
		strings.Replace(addr, "at="+at[1], "at=0", 1):              http.StatusUnprocessableEntity,
		strings.Replace(addr, "/sessions/s1/", "/sessions/s2/", 1): http.StatusNotFound,
	} {
		if rec := get(u); rec.Code != want {
			t.Errorf("GET %s = %d, want %d: %s", u, rec.Code, want, rec.Body)
		}
	}

	// A card with no output is not closed: nothing to fetch.
	if _, closed, err := Closed(en, Facts{Call: "c2", State: Running}, transcript.BodyRef{}); err != nil || closed {
		t.Errorf("a card with no output closed: %v %v", closed, err)
	}
}

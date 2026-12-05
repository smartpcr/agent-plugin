package sessions_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
)

// requestIDOf is the request id the composer partial's prompt form carries.
var requestIDOf = regexp.MustCompile(`id="composer-form"[^>]*>(?:<input [^>]*>)*?<input type="hidden" name="requestId" value="([^"]+)">`)

// A send from the composer is one message (TC-05s, TC-13s, flow F3): the draft
// mints the request id the form carries, the same id posted twice answers the
// same receipt and the log holds one user message; the admitted send clears the
// draft, so the next drawing mints a new id. A draft save over a revision
// another tab already saved is 409 carrying that tab's text.
func TestComposerSendIsOneMessage(t *testing.T) {
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	h := conversationHost(t, model.Reply("hi there"))
	drafts := must(composer.Open(bg, h.st))
	must(sessions.DraftsKey.Provide(h.root, sessions.Drafts(composer.Hook{S: drafts})))
	must(0, must(h.root.Apply("composer", func(c *cordis.Context) error {
		routes, err := web.Key.Get(c)
		if err != nil {
			return err
		}
		_, err = routes.Handle(c, composer.Routes(drafts, nil, nil, nil, t.Logf)...)
		return err
	}, web.Key.Name())).Wait())
	c := must(h.cmds.Create(ctx, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset",
		Model: agent.ModelSelection{Route: route, Model: model.ModelName}}))
	base := "/sessions/" + string(c.Session)

	drawnID := func() string {
		t.Helper()
		code, body := fetch(t, h, base+"/composer")
		m := requestIDOf.FindStringSubmatch(body)
		if code != http.StatusOK || m == nil {
			t.Fatalf("composer: %d %s, want the form with its request id", code, body)
		}
		return m[1]
	}
	r1 := drawnID()
	if again := drawnID(); again != r1 {
		t.Fatalf("redrawn request id %s, want the draft's %s", again, r1)
	}

	if code, body := send(t, h, http.MethodPut, base+"/draft", url.Values{"text": {"hello"}, "rev": {"1"}}, false); code != http.StatusOK {
		t.Fatalf("save at rev 1: %d %s", code, body)
	}
	code, body := send(t, h, http.MethodPut, base+"/draft", url.Values{"text": {"other tab"}, "rev": {"1"}}, false)
	var p struct{ Detail string }
	if err := json.Unmarshal([]byte(body), &p); code != http.StatusConflict || err != nil || p.Detail != "hello" {
		t.Fatalf("stale save: %d %s, want 409 carrying the stored text", code, body)
	}

	form := func() url.Values { return url.Values{"requestId": {r1}, "rev": {"2"}, "text": {"hello"}} }
	code1, body1 := send(t, h, http.MethodPost, base+"/prompt", form(), true)
	code2, body2 := send(t, h, http.MethodPost, base+"/prompt", form(), true)
	type receipt struct {
		Message   string
		Seq       uint64
		Duplicate bool
	}
	var a, b receipt
	if code1 != http.StatusOK || code2 != http.StatusOK || json.Unmarshal([]byte(body1), &a) != nil || json.Unmarshal([]byte(body2), &b) != nil {
		t.Fatalf("prompts: %d %s / %d %s", code1, body1, code2, body2)
	}
	if a.Message != r1 || b.Message != r1 || a.Seq != b.Seq || a.Duplicate || !b.Duplicate {
		t.Fatalf("receipts %+v and %+v: want the first answered again for %s", a, b, r1)
	}
	if err := h.tr.WaitRequests(ctx, 1); err != nil {
		t.Fatal(err)
	}
	live, ok := h.reg.Get(c.Session)
	if !ok {
		t.Fatal("the session is not live")
	}
	if err := agent.WaitIdle(ctx, live); err != nil {
		t.Fatal(err)
	}
	if users := count(t, h.st, c.Session, event.UserMessage.Name()); users != 1 {
		t.Fatalf("the log holds %d user messages, want 1", users)
	}
	if next := drawnID(); next == r1 {
		t.Errorf("after the send the composer still carries %s, want a new request id", r1)
	}
	if d := must(drafts.Get(bg, access.OwnerPrincipal(), c.Session)); d.Text != "" || d.Rev <= 2 {
		t.Errorf("after the send the draft is %+v, want it emptied past rev 2", d)
	}
}

// Without script the composer's form is a navigation: the host answers 303 to
// the session page, not the receipt (ui-chat.md §6.1). Text another tab saved
// after the revision the form posted is kept as the next draft, through the
// send and its duplicate retry.
func TestComposerPlainSendRedirects(t *testing.T) {
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	h := conversationHost(t, model.Reply("hi there"))
	drafts := must(composer.Open(bg, h.st))
	must(sessions.DraftsKey.Provide(h.root, sessions.Drafts(composer.Hook{S: drafts})))
	c := must(h.cmds.Create(ctx, conversation.CreateRequest{Workspace: t.TempDir(), Preset: "test-preset",
		Model: agent.ModelSelection{Route: route, Model: model.ModelName}}))
	base := "/sessions/" + string(c.Session)
	who := access.OwnerPrincipal()
	d := must(drafts.Get(bg, who, c.Session))
	a := must(drafts.Save(bg, who, c.Session, "sent from tab A", d.Rev, d.RequestID))
	b := must(drafts.Save(bg, who, c.Session, "typed later in tab B", a.Rev, a.RequestID))
	for _, try := range []string{"send", "retry"} {
		req := h.form(http.MethodPost, base+"/prompt", h.token,
			url.Values{"requestId": {a.RequestID}, "rev": {strconv.FormatUint(a.Rev, 10)}, "text": {a.Text}}, true)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
		req.AddCookie(h.cookie)
		resp := must(h.client.Do(req))
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != base {
			t.Fatalf("%s: %d to %q, want 303 to %s", try, resp.StatusCode, resp.Header.Get("Location"), base)
		}
		if got := must(drafts.Get(bg, who, c.Session)); got.Text != b.Text || got.RequestID == a.RequestID {
			t.Fatalf("%s: the draft is %+v, want tab B's text under a new request id", try, got)
		}
	}
	// The 303 answers the admitted send; the turn it starts is written after.
	if err := h.tr.WaitRequests(ctx, 1); err != nil {
		t.Fatal(err)
	}
	live, ok := h.reg.Get(c.Session)
	if !ok {
		t.Fatal("the session is not live")
	}
	if err := agent.WaitIdle(ctx, live); err != nil {
		t.Fatal(err)
	}
	if users := count(t, h.st, c.Session, event.UserMessage.Name()); users != 1 {
		t.Fatalf("the log holds %d user messages, want 1", users)
	}
}

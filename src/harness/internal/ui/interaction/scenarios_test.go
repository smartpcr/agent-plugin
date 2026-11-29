package interaction_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
)

// First answer wins across tabs (TC-13s): one pending approval is drawn in two
// tabs of the owner; both post POST /interactions/{iid} at once; exactly one
// settles it through Registry.Answer, the other answers 409, and both tabs
// receive the settled row.
func TestFirstAnswerWinsAcrossTabs(t *testing.T) {
	h := start(t, homeDB(t), workDir(t))
	h.live(t, "s1")
	tabs := []tab{h.tab(t, "/events"), h.tab(t, "/events")}
	h.prompt(t, "s1", "c1")

	var iid string
	for i, tb := range tabs {
		data := tb.await(t, stream.EventInteraction, `data-state="pending"`, `autofocus`)
		m := iidAttr.FindStringSubmatch(data)
		if m == nil || iid != "" && m[1] != iid {
			t.Fatalf("tab %d drew %s", i, data)
		}
		iid = m[1]
	}

	statuses := make([]int, 2)
	var wg sync.WaitGroup
	for i := range statuses {
		wg.Go(func() {
			statuses[i], _ = h.do(t, http.MethodPost, "/interactions/"+url.PathEscape(iid), url.Values{"outcome": {string(human.OutcomeAllowedOnce)}})
		})
	}
	wg.Wait()
	slices.Sort(statuses)
	if statuses[0] != http.StatusNoContent || statuses[1] != http.StatusConflict {
		t.Fatalf("answers = %v, want one 204 and one 409", statuses)
	}
	if n := h.reg.settled.Load(); n != 1 {
		t.Fatalf("%d answers settled the item, want 1", n)
	}
	for i, tb := range tabs {
		data := tb.await(t, stream.EventInteraction, `data-state="settled"`, `data-iid="`+iid+`"`)
		if !strings.Contains(data, `hx-swap-oob="true"`) {
			t.Errorf("tab %d settled row is no replacement: %s", i, data)
		}
	}
	if d := h.decision(t); d.Outcome != approval.OutcomeAllowedOnce {
		t.Fatalf("decision = %+v", d)
	}
}

var deleteAttr = regexp.MustCompile(`hx-delete="([^"]+)"`)

// allowForSession answers the pending write of call on tb "Allow for this
// session" and is the grant it created, once the strip lists it and the
// transcript draws its grant/created notice.
func (h *host) allowForSession(t *testing.T, tb tab, call string) (gid, revoke string) {
	t.Helper()
	data := tb.await(t, stream.EventInteraction, `data-state="pending"`, `data-fact="call">`+call+`<`, `value="allowed-session"`)
	iid := iidAttr.FindStringSubmatch(data)[1]
	if status, body := h.do(t, http.MethodPost, "/interactions/"+url.PathEscape(iid), url.Values{"outcome": {string(human.OutcomeAllowedSession)}}); status != http.StatusNoContent {
		t.Fatalf("answer = %d %s", status, body)
	}
	d := h.decision(t)
	if !d.Approved() || d.Grant == "" {
		t.Fatalf("decision = %+v", d)
	}
	strip, _ := tb.awaitBoth(t, []string{stream.EventInteraction, `id="grants"`, `data-grant="` + d.Grant + `"`},
		[]string{stream.EventSession, `data-grant="` + d.Grant + `"`, `data-state="live"`})
	return d.Grant, deleteAttr.FindStringSubmatch(strip)[1]
}

// asksAgain matches the pending item of call, for await or awaitBoth.
func asksAgain(call string) []string {
	return []string{stream.EventInteraction, `data-state="pending"`, `data-fact="call">` + call + `<`}
}

// Grant ends with the incarnation (INV-8, TC-13s): "Allow for this session" for
// writes under /w/a in session s1 creates a grant drawn in the session's strip
// and, as grant/created, in its transcript; after the host restarts over the
// same store and s1 is resumed by session.prompt, GET /sessions/s1/grants lists
// none, the transcript draws the grant ended, and the prompted write under /w/a
// asks again.
func TestGrantEndsWithTheIncarnation(t *testing.T) {
	path, dir := homeDB(t), workDir(t)
	h := start(t, path, dir)
	h.live(t, "s1")
	live := h.tab(t, "/sessions/s1/live")
	live.await(t, stream.EventInteraction, `id="grants"`, `Nothing is allowed for this session.`)
	h.prompt(t, "s1", "r1")
	gid, _ := h.allowForSession(t, live, "r1")
	var list []approval.Grant
	if status, body := h.do(t, http.MethodGet, "/sessions/s1/grants", nil); status != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil || len(list) != 1 || list[0].ID != gid {
		t.Fatalf("grants before the restart = %d %s, want %s", status, body, gid)
	}
	h.stop()

	h = start(t, path, dir)
	if _, ok := h.agents.Get("s1"); ok {
		t.Fatal("s1 is live before it is prompted")
	}
	h.prompt(t, "s1", "r2")
	if _, ok := h.agents.Get("s1"); !ok {
		t.Fatal("session.prompt did not resume s1")
	}
	if status, body := h.do(t, http.MethodGet, "/sessions/s1/grants", nil); status != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Fatalf("grants after the restart = %d %s, want []", status, body)
	}
	live = h.tab(t, "/sessions/s1/live")
	live.awaitBoth(t, asksAgain("r2"), []string{stream.EventSession, `data-grant="` + gid + `"`, `data-state="ended"`})
}

// A grant revoked from the strip (grant.revoke with the strip's X-DSH-Token)
// ends: in both tabs of the owner the strip first lists it and then is empty
// again and the transcript draws its grant/created and grant/ended notices;
// the next write under the directory asks again.
func TestGrantRevokedFromTheStrip(t *testing.T) {
	h := start(t, homeDB(t), workDir(t))
	h.live(t, "s1")
	live, other := h.tab(t, "/sessions/s1/live"), h.tab(t, "/sessions/s1/live")
	h.prompt(t, "s1", "r1")
	other.await(t, asksAgain("r1")[0], asksAgain("r1")[1:]...)
	gid, revoke := h.allowForSession(t, live, "r1")
	listed := []string{stream.EventInteraction, `id="grants"`, `data-grant="` + gid + `"`}
	other.awaitBoth(t, listed, []string{stream.EventSession, `data-grant="` + gid + `"`, `data-state="live"`})
	if status := h.revoke(t, revoke); status != http.StatusNoContent {
		t.Fatalf("revoke %s = %d", revoke, status)
	}
	for _, tb := range []tab{live, other} {
		tb.awaitBoth(t, []string{stream.EventSession, `data-grant="` + gid + `"`, `data-state="ended"`},
			[]string{stream.EventInteraction, `id="grants"`, `Nothing is allowed for this session.`})
	}
	h.prompt(t, "s1", "r2")
	live.await(t, asksAgain("r2")[0], asksAgain("r2")[1:]...)
}

// A tab that reconnects keeps its page, so its stream's baseline replaces the
// whole interaction region: an item still pending is drawn once, and one
// answered while the tab was away is drawn settled in place of its form.
func TestReconnectReconcilesTheRegion(t *testing.T) {
	h := start(t, homeDB(t), workDir(t))
	ref, log := h.live(t, "s1")
	id := h.hub.NewTab(access.OwnerPrincipal()).ID()
	tb, drop := h.open(t, "/sessions/s1/live", id)
	answered, waiting := h.ask(ref, log, "c1", h.dir), h.ask(ref, log, "c2", h.dir)
	iids := map[string]string{}
	d1, d2 := tb.awaitBoth(t, asksAgain("c1"), asksAgain("c2"))
	iids["c1"], iids["c2"] = iidAttr.FindStringSubmatch(d1)[1], iidAttr.FindStringSubmatch(d2)[1]
	drop()

	if status, body := h.do(t, http.MethodPost, "/interactions/"+url.PathEscape(iids["c1"]), url.Values{"outcome": {string(human.OutcomeAllowedOnce)}}); status != http.StatusNoContent {
		t.Fatalf("answer = %d %s", status, body)
	}
	if d := <-answered; !d.Approved() {
		t.Fatalf("decision = %+v", d)
	}
	tb, _ = h.open(t, "/sessions/s1/live", id)
	s := tb.await(t, stream.EventInteraction, `<div id="interactions" hx-swap-oob="true"`)
	for call, state := range map[string]string{"c1": "settled", "c2": "pending"} {
		at := `data-iid="` + iids[call] + `"`
		if n := strings.Count(s, at); n != 1 || !strings.Contains(s, at+` data-state="`+state+`"`) {
			t.Errorf("%s drawn %d times, want once %s:\n%s", call, n, state, s)
		}
	}
	if status, _ := h.do(t, http.MethodPost, "/interactions/"+url.PathEscape(iids["c2"]), url.Values{"outcome": {string(human.OutcomeDenied)}}); status != http.StatusNoContent {
		t.Fatalf("answer c2 = %d", status)
	}
	<-waiting
	tb.await(t, stream.EventInteraction, `data-iid="`+iids["c2"]+`"`, `data-state="settled"`, `hx-swap-oob="true"`)
}

// A subagent bound Via its parent asks through the parent's ui answerer: its
// request is listed in the parent session's region with its lineage, and an
// allowed-session answer grants the subagent, not the parent.
func TestChildApprovalInRootRegion(t *testing.T) {
	h := start(t, homeDB(t), workDir(t))
	parent, _ := h.live(t, "s1")
	h.via["k1"] = parent
	child, log := h.live(t, "k1")
	live := h.tab(t, "/sessions/s1/live")
	decided := h.ask(child, log, "kc", h.dir)
	data := live.await(t, stream.EventInteraction, `data-state="pending"`, `data-fact="agent">k1#1<`, `data-fact="via">s1<`)
	iid := iidAttr.FindStringSubmatch(data)[1]
	if status, body := h.do(t, http.MethodPost, "/interactions/"+url.PathEscape(iid), url.Values{"outcome": {string(human.OutcomeAllowedSession)}}); status != http.StatusNoContent {
		t.Fatalf("answer = %d %s", status, body)
	}
	if d := <-decided; !d.Approved() || d.Grant == "" {
		t.Fatalf("decision = %+v", d)
	}
	if c, p := h.grants.List(child), h.grants.List(parent); len(c) != 1 || len(p) != 0 {
		t.Fatalf("grants: child %v, parent %v; want the child's only", c, p)
	}
}


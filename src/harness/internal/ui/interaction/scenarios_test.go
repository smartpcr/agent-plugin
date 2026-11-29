package interaction_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/interaction"
)

// First answer wins across tabs (TC-13s): one pending approval is drawn in two
// tabs of the owner; both post POST /interactions/{iid} at once; exactly one
// settles it through Registry.Answer, the other answers 409, and both tabs
// receive the settled row.
func TestFirstAnswerWinsAcrossTabs(t *testing.T) {
	h := start(t, homeDB(t))
	ref, log := h.live(t, "s1")
	tabs := []tab{h.tab(t, "/events"), h.tab(t, "/events")}
	decided := h.ask(ref, log, "c1", workDir(t))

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
	select {
	case d := <-decided:
		if d.Outcome != approval.OutcomeAllowedOnce {
			t.Fatalf("decision = %+v", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the request did not return")
	}
}

// Grant ends with the incarnation (INV-8, TC-13s): "Allow for this session" for
// writes under /w/a in session s1 creates a grant drawn in the session's strip
// and journaled as grant/created; after the host restarts over the same store
// and s1 is resumed, GET /sessions/s1/grants lists none, the log holds the
// grant/ended the resume wrote, and the next write under /w/a asks again.
func TestGrantEndsWithTheIncarnation(t *testing.T) {
	path, dir := homeDB(t), workDir(t)
	h := start(t, path)
	ref, log := h.live(t, "s1")
	strip := h.tab(t, "/sessions/s1/live")
	strip.await(t, stream.EventInteraction, `id="grants"`, `Nothing is allowed for this session.`)
	decided := h.ask(ref, log, "c1", dir)
	data := strip.await(t, stream.EventInteraction, `data-state="pending"`, `value="allowed-session"`)
	iid := iidAttr.FindStringSubmatch(data)[1]
	if status, body := h.do(t, http.MethodPost, "/interactions/"+url.PathEscape(iid), url.Values{"outcome": {string(human.OutcomeAllowedSession)}}); status != http.StatusNoContent {
		t.Fatalf("answer = %d %s", status, body)
	}
	if d := <-decided; !d.Approved() || d.Grant == "" {
		t.Fatalf("decision = %+v", d)
	}
	strip.await(t, stream.EventInteraction, `id="grants"`, `hx-delete="/sessions/s1/grants/`)
	var list []approval.Grant
	if status, body := h.do(t, http.MethodGet, "/sessions/s1/grants", nil); status != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil || len(list) != 1 {
		t.Fatalf("grants before the restart = %d %s, want one", status, body)
	}
	h.stop()

	h = start(t, path)
	ref2, log2 := h.live(t, "s1")
	if status, body := h.do(t, http.MethodGet, "/sessions/s1/grants", nil); status != http.StatusOK || strings.TrimSpace(body) != "[]" {
		t.Fatalf("grants after the restart = %d %s, want []", status, body)
	}
	evs, err := log2.Read(bg, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	notices := grantNotices(t, evs)
	if len(notices) != 1 || !notices[0].Ended || notices[0].ID != list[0].ID || notices[0].Subject != list[0].Subject {
		t.Fatalf("grant notices = %+v, want %s created and ended", notices, list[0].ID)
	}
	h.ask(ref2, log2, "c2", dir)
	deadline := time.Now().Add(10 * time.Second)
	for !slices.ContainsFunc(h.reg.PendingAll(), func(it human.Item) bool { return it.Call == "c2" }) {
		if time.Now().After(deadline) {
			t.Fatal("the next write under the directory did not ask")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// grantNotices folds evs through the grant node definition as the transcript
// does, and draws each notice.
func grantNotices(t *testing.T, evs []event.Event) []interaction.GrantFacts {
	t.Helper()
	def := interaction.GrantDef()
	states := map[string][]byte{}
	var order []string
	for _, ev := range evs {
		if !slices.Contains(def.Types, ev.Type()) {
			continue
		}
		id, _, _, ok := def.Match(ev)
		if !ok {
			t.Fatalf("%s did not match", ev.Type())
		}
		if _, seen := states[id]; !seen {
			order = append(order, id)
		}
		states[id] = def.Fold(states[id], ev)
	}
	var out []interaction.GrantFacts
	for _, id := range order {
		var f interaction.GrantFacts
		if err := json.Unmarshal(states[id], &f); err != nil {
			t.Fatal(err)
		}
		if n := def.View(states[id], en); !strings.Contains(string(n.Shell.HTML()), `data-grant="`+id+`"`) {
			t.Fatalf("notice of %s = %s", id, n.Shell.HTML())
		}
		out = append(out, f)
	}
	return out
}

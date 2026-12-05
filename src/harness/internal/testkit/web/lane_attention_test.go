//go:build scenario

package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// attentionStub stands in for the browser's notifications, whose permission a
// test cannot grant: each notification is drawn as an output element that
// runs its onclick, and visibilityState reads window.laneVisible so a test
// decides which tab is in sight.
const attentionStub = `(() => {
  window.Notification = class {
    constructor(title, o) {
      const n = document.createElement('output');
      n.dataset.testNote = (o && o.tag) || '';
      n.dataset.body = (o && o.body) || '';
      n.textContent = title;
      n.addEventListener('click', () => this.onclick && this.onclick());
      document.body.append(n);
    }
    static get permission() { return 'granted'; }
    static requestPermission() { return Promise.resolve('granted'); }
  };
  Object.defineProperty(Document.prototype, 'visibilityState', { configurable: true, get: () => window.laneVisible ? 'visible' : 'hidden' });
})()`

// notes lists the notifications a page showed as "tag|body", leaving out the
// untagged test notification the Settings switch sends when it turns on.
const notes = `[...document.querySelectorAll('output[data-test-note]')].filter((n) => n.dataset.testNote).map((n) => n.dataset.testNote + '|' + n.dataset.body)`

const leading = `!!document.querySelector('dsh-notify[data-leading]')`

// streamsKept keeps every EventSource a page opens as window.laneStreams, so
// a test can deliver on the attention stream itself; each counts its requests
// as laneTries, the first and every reconnection.
const streamsKept = `(() => {
  const ES = window.EventSource;
  window.laneStreams = [];
  window.EventSource = class extends ES {
    constructor(...a) {
      super(...a);
      this.laneTries = 1;
      this.addEventListener('error', () => this.readyState === ES.CONNECTING && this.laneTries++);
      window.laneStreams.push(this);
    }
  };
})()`

// TestLaneAttentionOverlappingDeliveryNotifiesOnce: the holder is told the
// same waiting item twice while the first telling still awaits the question
// whether a visible tab shows its session (a reconnection replays what
// waits). It shows one notification and remembers the item once.
func TestLaneAttentionOverlappingDeliveryNotifiesOnce(t *testing.T) {
	a := startLane(t)
	for _, s := range []string{attentionStub, streamsKept, `document.cookie = 'dsh-notify=on; path=/; samesite=strict'`} {
		if err := a.b.BeforeEachDocument(s); err != nil {
			t.Fatal(err)
		}
	}
	a.open(t)
	a.waitFor(t, "the tab to hold the attention stream", leading+` && window.laneStreams.some((s) => s.url.includes('attention') && s.readyState === 1)`)
	item := `<i data-attention="apr-overlap" data-session="` + laneSession + `" data-kind="approval" data-body="An approval is waiting">T</i>`
	q, _ := json.Marshal(item)
	got, err := scenario.Eval[[]string](a.b, `(async () => {
  const es = window.laneStreams.find((s) => s.url.includes('attention'));
  const tell = () => es.dispatchEvent(new MessageEvent('attention', { data: `+string(q)+` }));
  tell();
  es.dispatchEvent(new Event('open'));
  tell();
  await new Promise((r) => setTimeout(r, 1000));
  return [...`+notes+`, ...JSON.parse(localStorage.getItem('dsh-notified') || '[]').filter((i) => i === 'apr-overlap').map((i) => 'remembered:' + i)];
})()`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"apr-overlap|An approval is waiting", "remembered:apr-overlap"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("overlapping delivery showed and remembered %q, want %q", got, want)
	}
}

// TestLaneAttentionSurvivesASwap: a swap that draws the every-page dsh-notify
// anew removes the element holding the attention lock. The removed element
// gives the lock and its stream up, so the one drawn in its place leads,
// rather than waiting behind a detached holder no page shows.
func TestLaneAttentionSurvivesASwap(t *testing.T) {
	a := startLane(t)
	if err := a.b.BeforeEachDocument(attentionStub); err != nil {
		t.Fatal(err)
	}
	a.open(t)
	a.waitFor(t, "the tab to hold the attention stream", leading)
	if _, err := scenario.Eval[bool](a.b, `(() => {
  const old = document.querySelector('dsh-notify[data-leading]');
  const drawn = old.cloneNode(true);
  delete drawn.dataset.leading;
  old.replaceWith(drawn);
  return true;
})()`); err != nil {
		t.Fatal(err)
	}
	a.waitFor(t, "the element drawn in its place to lead", leading)
	heldAlone(t, a)
}

// TestLaneAttentionKeptAcrossARedraw: a stream that redraws shell.notices, as
// every live stream does on connect, keeps the every-page dsh-notify and the
// attention stream it holds; a page opens that stream once (DH-ADR-WEBAPP-7).
// It holds with moveBefore and without it, where htmx keeps the element by
// taking it out of the page and putting it back (a browser before moveBefore).
func TestLaneAttentionKeptAcrossARedraw(t *testing.T) {
	for _, c := range []struct{ name, setup string }{
		{"moveBefore", `typeof Element.prototype.moveBefore === 'function'`},
		{"withoutMoveBefore", `(Element.prototype.moveBefore = undefined, true)`},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := startLane(t)
			if err := a.b.BeforeEachDocument(streamsKept); err != nil {
				t.Fatal(err)
			}
			a.open(t)
			a.waitFor(t, "the tab to hold the attention stream", leading+` && window.laneStreams.some((s) => s.url.includes('attention') && s.readyState === 1)`)
			if ok, err := scenario.Eval[bool](a.b, c.setup); err != nil || !ok {
				t.Fatalf("setting up %s: %v %v", c.name, ok, err)
			}
			if _, err := scenario.Eval[bool](a.b, `(() => {
  window.laneHolder = document.querySelector('dsh-notify[data-leading]');
  const drawn = document.querySelector('#shell-notices').cloneNode(true);
  delete drawn.querySelector('dsh-notify').dataset.leading;
  htmx.swap('#shell-notices', drawn.outerHTML, { swapStyle: 'outerHTML' });
  return true;
})()`); err != nil {
				t.Fatal(err)
			}
			if _, err := scenario.Eval[bool](a.b, quiet); err != nil {
				t.Fatalf("wait for the page to be quiet: %v", err)
			}
			got, err := scenario.Eval[string](a.b, `(() => {
  const att = window.laneStreams.filter((s) => s.url.includes('attention'));
  return [document.querySelector('dsh-notify[data-leading]') === window.laneHolder, window.laneHolder.isConnected, att.length, att.map((s) => s.laneTries + ':' + s.readyState).join(' ')].join(' ');
})()`)
			if err != nil || got != "true true 1 1:1" {
				t.Fatalf("after the redraw: holder kept and connected, attention streams, tries:state = %q, want \"true true 1 1:1\" (%v)", got, err)
			}
			heldAlone(t, a)
		})
	}
}

// TestLaneAttentionGrantRacingASwap: the lock is granted to the element a swap
// removes while that grant is on its way, after the abort it can no longer
// cancel (a stub holds the grant back until the swap is done). The removed
// element gives the lock straight back, so the one drawn in its place leads.
func TestLaneAttentionGrantRacingASwap(t *testing.T) {
	a := startLane(t)
	held := `(() => {
  const request = navigator.locks.request.bind(navigator.locks);
  window.laneGrants = [];
  navigator.locks.request = (name, o, cb) => request(name, o, (l) => window.laneHold
    ? new Promise((r) => window.laneGrants.push(() => r(cb(l))))
    : cb(l));
})()`
	for _, s := range []string{attentionStub, held} {
		if err := a.b.BeforeEachDocument(s); err != nil {
			t.Fatal(err)
		}
	}
	a.open(t)
	a.waitFor(t, "the tab to hold the attention stream", leading)
	if _, err := scenario.Eval[bool](a.b, `(() => {
  window.laneHold = true;
  const old = document.querySelector('dsh-notify[data-leading]');
  const drawn = old.cloneNode(true);
  delete drawn.dataset.leading;
  old.replaceWith(drawn);
  return true;
})()`); err != nil {
		t.Fatal(err)
	}
	// The old element's lock is released; the new element's grant is held back.
	a.waitFor(t, "the lock granted to the element drawn in its place", `window.laneGrants.length === 1`)
	if _, err := scenario.Eval[bool](a.b, `(() => {
  window.laneHold = false;
  const drawn = document.querySelector('dsh-notify');
  drawn.replaceWith(drawn.cloneNode(true));
  window.laneGrants.pop()();
  return true;
})()`); err != nil {
		t.Fatal(err)
	}
	a.waitFor(t, "the element drawn last to lead", leading)
	heldAlone(t, a)
}

// heldAlone waits for the attention lock to be held once with nothing waiting.
func heldAlone(t *testing.T, a *laneRun) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), laneWait)
	defer cancel()
	var locks string
	if scenario.Poll(ctx, func() bool {
		locks, _ = scenario.Eval[string](a.b, `navigator.locks.query().then((q) => q.held.length + '/' + q.pending.length)`)
		return locks == "1/0"
	}) != nil {
		t.Fatalf("held/pending attention locks %q, want 1/0", locks)
	}
}

// TestLaneAttentionNotifies is DH-D-WEBAPP-4's browser leg. One tab of the
// browser holds the attention stream whatever the choice; notifications are
// turned on through Settings > General in a page loaded while they were off,
// and take effect there at once. An approval waiting in a session no visible
// tab shows is one notification, in the holder alone, and marks every tab's
// title until it settles; clicking it opens the session, and the tab still
// open takes the stream over without telling the same approval twice. The
// finished turn is told once more, as a finished reply.
func TestLaneAttentionNotifies(t *testing.T) {
	a := startLane(t, laneRead("m1", "call_att_1", "note.txt"), laneText("m2", laneAnswer))
	if err := a.b.BeforeEachDocument(attentionStub); err != nil {
		t.Fatal(err)
	}
	a.open(t)
	a.waitFor(t, "the session tab to hold the attention stream", leading)
	tab, err := a.b.NewTab()
	if err != nil {
		t.Fatal(err)
	}
	if err := tab.BeforeEachDocument(attentionStub); err != nil {
		t.Fatal(err)
	}
	if err := tab.Navigate(a.proxy.URL() + "/settings?section=general"); err != nil {
		t.Fatal(err)
	}
	b := &laneRun{in: a.in, b: tab, proxy: a.proxy, work: a.work, home: a.home}
	toggle := `#this-browser [data-notify-toggle]`
	b.waitFor(t, "the this-browser switch", `!!document.querySelector('`+toggle+`:not([hidden])')`)
	if lead, err := scenario.Eval[bool](b.b, leading); err != nil || lead {
		t.Fatalf("a second tab holds the attention stream (%v)", err)
	}
	// Reloaded, the session tab gives the lock to the Settings tab.
	a.open(t)
	b.waitFor(t, "the Settings tab to take the attention stream over", leading)
	if lead, err := scenario.Eval[bool](a.b, leading); err != nil || lead {
		t.Fatalf("both tabs hold the attention stream (%v)", err)
	}
	titleA, errA := scenario.Eval[string](a.b, `document.title`)
	titleB, errB := scenario.Eval[string](b.b, `document.title`)
	if errA != nil || errB != nil || titleA == "" || titleB == "" {
		t.Fatalf("tab titles %q %q (%v %v)", titleA, titleB, errA, errB)
	}

	// Turned on in the page loaded with notifications off, with no reload.
	if err := b.b.Click(toggle); err != nil {
		t.Fatalf("turn notifications on: %v", err)
	}
	b.waitFor(t, "the dsh-notify choice", `document.cookie.includes('dsh-notify=on')`)
	b.waitFor(t, "the same page still holding the stream", leading)

	a.send(t, "What does the note say?")
	a.waitFor(t, "the pending approval", `!!document.querySelector('section.ia[data-state="pending"]')`)
	iid, err := scenario.Eval[string](a.b, `document.querySelector('section.ia[data-state="pending"]').dataset.iid`)
	if err != nil || iid == "" {
		t.Fatalf("the pending card names no interaction: %q %v", iid, err)
	}
	b.waitFor(t, "the notification", notes+`.length > 0`)
	note, err := scenario.Eval[[]string](b.b, notes)
	if err != nil || len(note) != 1 || note[0] != iid+"|An approval is waiting" {
		t.Fatalf("notifications %q (%v), want one for %s", note, err, iid)
	}
	if n, err := scenario.Eval[int](a.b, notes+`.length`); err != nil || n != 0 {
		t.Fatalf("the session tab showed %d notifications (%v)", n, err)
	}
	marked := func(title string) string {
		q, _ := json.Marshal("\u25CF " + title)
		return `document.title === ` + string(q)
	}
	a.waitFor(t, "the waiting marker on the session tab", marked(titleA))
	b.waitFor(t, "the waiting marker on the Settings tab", marked(titleB))

	if _, err := scenario.Eval[bool](b.b, `([...document.querySelectorAll('output[data-test-note]')].find((n) => n.dataset.testNote).click(), true)`); err != nil {
		t.Fatalf("click the notification: %v", err)
	}
	b.waitFor(t, "the session opened from the notification", `location.pathname === '/sessions/`+laneSession+`'`)
	// The new holder is told the still-pending approval again (data-heard
	// counts what it handled) and shows nothing: this browser was told it.
	heard := func() (leading, handled int) {
		for _, r := range []*laneRun{a, b} {
			k, _ := scenario.Eval[int](r.b, `document.querySelectorAll('dsh-notify[data-leading]').length`)
			h, _ := scenario.Eval[int](r.b, `+(document.querySelector('dsh-notify[data-leading]')?.dataset.heard || 0)`)
			leading, handled = leading+k, handled+h
		}
		return leading, handled
	}
	ctx, cancel := context.WithTimeout(t.Context(), laneWait)
	defer cancel()
	if scenario.Poll(ctx, func() bool { l, h := heard(); return l == 1 && h >= 1 }) != nil {
		l, h := heard()
		for i, r := range []*laneRun{a, b} {
			s, err := scenario.Eval[string](r.b, `location.href + ' ' + document.visibilityState + ' ' + [...document.querySelectorAll('dsh-notify')].map((n) => n.outerHTML).join(' ')`)
			t.Logf("tab %d: %s %v", i, s, err)
			locks, err := scenario.Eval[string](r.b, `navigator.locks.query().then((q) => JSON.stringify(q))`)
			t.Logf("tab %d locks: %s %v", i, locks, err)
		}
		t.Fatalf("after the hand-over %d tabs hold the attention stream, having handled %d events; want 1 and at least 1", l, h)
	}
	for _, r := range []*laneRun{a, b} {
		if n, err := scenario.Eval[int](r.b, notes+`.length`); err != nil || n != 0 {
			t.Fatalf("the approval was told again after the hand-over: %d (%v)", n, err)
		}
	}
	a.waitFor(t, "the marker kept across the hand-over", marked(titleA))

	if err := a.b.Click(`section.ia[data-state="pending"] button[value="allowed-once"]`); err != nil {
		t.Fatalf("allow once: %v", err)
	}
	a.waitFor(t, "the answer", shows(laneAnswer))
	// Settled, the marker goes and each tab keeps its own title.
	q, _ := json.Marshal(titleA)
	a.waitFor(t, "the marker cleared on the session tab", `document.title === `+string(q))
	b.waitFor(t, "the marker cleared on the other tab", `!document.title.startsWith('\u25CF') && document.title !== ''`)
	// The finished turn is one notification, in the holder alone.
	turn := `.filter((n) => n.startsWith('` + laneSession + `/turn/'))`
	var holder, other *laneRun = a, b
	if lead, _ := scenario.Eval[bool](b.b, leading); lead {
		holder, other = b, a
	}
	holder.waitFor(t, "the finished-turn notification", notes+turn+`.length > 0`)
	got, err := scenario.Eval[[]string](holder.b, notes+turn)
	if err != nil || len(got) != 1 || !strings.HasSuffix(got[0], "|A reply has finished") {
		t.Fatalf("finished-turn notifications %q (%v), want one", got, err)
	}
	if n, err := scenario.Eval[int](other.b, notes+`.length`); err != nil || n != 0 {
		t.Fatalf("the tab without the stream showed %d notifications (%v)", n, err)
	}
	if w := a.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

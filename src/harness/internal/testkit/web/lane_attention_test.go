//go:build scenario

package web

import (
	"context"
	"testing"
	"time"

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

// TestLaneAttentionNotifies is DH-D-WEBAPP-4's browser leg: with dsh-notify on,
// one tab of the browser holds the attention stream; an approval waiting in a
// session no visible tab shows is one notification, in that tab alone, naming
// the kind; clicking it opens the session, and the tab still open takes the
// stream over without telling the same approval twice.
func TestLaneAttentionNotifies(t *testing.T) {
	a := startLane(t, laneRead("m1", "call_att_1", "note.txt"), laneText("m2", laneAnswer))
	if err := a.b.BeforeEachDocument(attentionStub); err != nil {
		t.Fatal(err)
	}
	a.open(t)
	if err := a.b.SetCookie(a.proxy.URL()+"/", "dsh-notify", "on"); err != nil {
		t.Fatal(err)
	}
	tab, err := a.b.NewTab()
	if err != nil {
		t.Fatal(err)
	}
	if err := tab.BeforeEachDocument(attentionStub); err != nil {
		t.Fatal(err)
	}
	if err := tab.Navigate(a.proxy.URL() + "/"); err != nil {
		t.Fatal(err)
	}
	b := &laneRun{in: a.in, b: tab, proxy: a.proxy, work: a.work, home: a.home}
	b.waitFor(t, "the home tab to hold the attention stream", `!!document.querySelector('dsh-notify[data-leading]')`)
	// The session tab loaded before the choice was on; reloaded, it waits on
	// the lock the home tab holds.
	a.open(t)
	a.waitFor(t, "the session tab's notify island", `!!document.querySelector('dsh-notify[data-island]')`)
	if lead, err := scenario.Eval[bool](a.b, `!!document.querySelector('dsh-notify[data-leading]')`); err != nil || lead {
		t.Fatalf("a second tab holds the attention stream (%v)", err)
	}

	a.send(t, "What does the note say?")
	a.waitFor(t, "the pending approval", `!!document.querySelector('section.ia[data-state="pending"]')`)
	iid, err := scenario.Eval[string](a.b, `document.querySelector('section.ia[data-state="pending"]').dataset.iid`)
	if err != nil || iid == "" {
		t.Fatalf("the pending card names no interaction: %q %v", iid, err)
	}
	b.waitFor(t, "the notification", `!!document.querySelector('output[data-test-note]')`)
	note, err := scenario.Eval[[]string](b.b, `[...document.querySelectorAll('output[data-test-note]')].map((n) => n.dataset.testNote + '|' + n.dataset.body)`)
	if err != nil || len(note) != 1 || note[0] != iid+"|An approval is waiting" {
		t.Fatalf("notifications %q (%v), want one for %s", note, err, iid)
	}
	if n, err := scenario.Eval[int](a.b, `document.querySelectorAll('output[data-test-note]').length`); err != nil || n != 0 {
		t.Fatalf("the session tab showed %d notifications (%v)", n, err)
	}

	if _, err := scenario.Eval[bool](b.b, `(document.querySelector('output[data-test-note]').click(), true)`); err != nil {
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
		for _, r := range []*laneRun{a, b} {
			_, _ = scenario.Eval[bool](r.b, `(navigator.locks.query().then((q) => { window.laneLocks = JSON.stringify(q); }), true)`)
		}
		time.Sleep(time.Second)
		for i, r := range []*laneRun{a, b} {
			s, err := scenario.Eval[string](r.b, `location.href + ' ' + document.visibilityState + ' ' + document.querySelectorAll('dsh-notify').length + ' ' + [...document.querySelectorAll('dsh-notify')].map((n) => n.outerHTML).join(' ') + ' locks=' + window.laneLocks`)
			t.Logf("tab %d: %s %v", i, s, err)
		}
		t.Fatalf("after the hand-over %d tabs hold the attention stream, having handled %d events; want 1 and at least 1", l, h)
	}
	for _, r := range []*laneRun{a, b} {
		if n, err := scenario.Eval[int](r.b, `document.querySelectorAll('output[data-test-note]').length`); err != nil || n != 0 {
			t.Fatalf("the approval was told again after the hand-over: %d (%v)", n, err)
		}
	}
	if err := a.b.Click(`section.ia[data-state="pending"] button[value="allowed-once"]`); err != nil {
		t.Fatalf("allow once: %v", err)
	}
	a.waitFor(t, "the answer", shows(laneAnswer))
	if w := a.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

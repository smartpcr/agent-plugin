//go:build scenario

package web

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// s73PeerLife bounds each peer browser (scenario.OpenBrowserWithin): far above
// the few minutes a run takes, so it only stops a stuck page.
const s73PeerLife = 10 * time.Minute

// TestS73TwoBrowsersOneApproval is DH-E-UICONV-4's browser leg (DH-S-39 7.3):
// two Chrome instances signed in as the owner and attached to one session both
// answer the same pending approval at once; dsh accepts exactly one answer,
// refuses the other as already answered, and both pages draw it settled.
// Browser A (the lane's own, whose console is a tripwire) only sends the
// prompt, so the refused answer's 409 never lands on it.
func TestS73TwoBrowsersOneApproval(t *testing.T) {
	a := startLane(t, laneRead("m1", "call_s73_1", "note.txt"), laneText("m2", laneAnswer))
	a.open(t)
	cookies, err := a.b.Cookies()
	if err != nil || len(cookies) == 0 {
		t.Fatalf("browser A holds no owner session cookie: %v %v", cookies, err)
	}
	peer := func(name string) *laneRun {
		c := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile-"+name), s73PeerLife)
		// Launch tokens are one-time: the second browser carries the owner's
		// session cookie, as a person signing in on another machine would.
		for _, k := range cookies {
			if err := c.SetCookie(a.proxy.URL()+"/", k.Name, k.Value); err != nil {
				t.Fatalf("signing in browser %s: %v", name, err)
			}
		}
		r := &laneRun{in: a.in, b: c, proxy: a.proxy, work: a.work, home: a.home}
		r.open(t)
		return r
	}
	b, c := peer("B"), peer("C")

	a.send(t, "What does the note say?")
	const pending = `section.ia[data-state="pending"] button[value="allowed-once"]`
	iid := func(r *laneRun, who string) string {
		r.waitFor(t, "the pending approval in browser "+who, "!!document.querySelector('"+pending+"')")
		s, err := scenario.Eval[string](r.b, "document.querySelector('section.ia[data-state=\"pending\"]')?.dataset.iid || ''")
		if err != nil || s == "" {
			t.Fatalf("browser %s's pending card names no interaction: %q %v", who, s, err)
		}
		return s
	}
	id := iid(b, "B")
	if got := iid(c, "C"); got != id {
		t.Fatalf("the browsers draw different approvals: B %s, C %s", id, got)
	}

	// Both press "Allow once" at the same instant through the page's own click
	// handler; a script click returns at once, where chromedp's Click waits
	// unbounded on a node a settled redraw may already have removed.
	click := "(() => { const b = document.querySelector('" + pending + "'); if (!b) return false; b.click(); return true; })()"
	runs, names := []*laneRun{b, c}, []string{"B", "C"}
	from := make([]int, 2)
	errs := make([]string, 2)
	for i, r := range runs {
		from[i] = len(r.b.Evidence().Requests)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	for i, r := range runs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, err := scenario.Eval[bool](r.b, click)
			if err != nil || !ok {
				state, _ := scenario.Eval[string](r.b, "(document.querySelector('#ui-state')?.dataset.state || '') + ' | ' + Array.from(document.querySelectorAll('section.ia')).map(s => s.outerHTML.slice(0, 300)).join(' || ')")
				errs[i] = "browser " + names[i] + " found no pending approval to answer (" + errString(err) + "); page: " + state
			}
		}()
	}
	close(start)
	wg.Wait()
	for _, e := range errs {
		if e != "" {
			t.Fatal(e)
		}
	}
	status := func(i int) int64 {
		var url string
		var code int64
		answered, stop := context.WithTimeout(t.Context(), laneWait)
		defer stop()
		if err := scenario.Poll(answered, func() bool {
			for _, q := range runs[i].b.Evidence().Requests[from[i]:] {
				if q.Method == "POST" && strings.Contains(q.URL, "/interactions/"+id) && q.Status != 0 {
					url, code = q.URL, q.Status
					return true
				}
			}
			return false
		}); err != nil {
			t.Fatalf("browser %s's answer got no response in %v", names[i], laneWait)
		}
		t.Logf("browser %s: POST %s answered %d", names[i], url, code)
		return code
	}
	got := []int64{status(0), status(1)}
	accepted, refused := 0, 0
	for _, s := range got {
		switch s {
		case 204:
			accepted++
		case 409:
			refused++
		}
	}
	if accepted != 1 || refused != 1 {
		t.Fatalf("answers: B %d, C %d; want exactly one accepted (204) and the other refused as already answered (409)", got[0], got[1])
	}

	settled := "!!document.querySelector('section.ia[data-state=\"settled\"][data-iid=\"" + id + "\"]') && !document.querySelector('" + pending + "')"
	for i, r := range runs {
		r.waitFor(t, "browser "+names[i]+" drawing the approval already answered", settled)
		r.waitFor(t, "the answer on browser "+names[i]+"'s live tail", shows(laneAnswer))
	}
	a.waitFor(t, "browser A drawing the approval settled", settled)
	a.waitFor(t, "the turn to end", idle)
	for i, r := range append(runs, a) {
		who := append(names, "A")[i]
		n, err := scenario.Eval[int](r.b, "document.querySelectorAll('.tc[data-call=\"call_s73_1\"]').length")
		if err != nil || n != 1 {
			t.Errorf("browser %s draws the read's tool card %d times (%v), want once", who, n, err)
		}
	}
	if w := a.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

func errString(err error) string {
	if err == nil {
		return "no error"
	}
	return err.Error()
}

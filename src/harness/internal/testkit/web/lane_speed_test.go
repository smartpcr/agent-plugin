//go:build scenario

package web

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	bench "github.com/smartpcr/agent-plugin/src/harness/test/bench/web"
)

// benchSession is the 240-turn workload's session in every speed lane's home.
const benchSession = "ses_00000000000000000000000000000240"

// benchProbe runs before every document of a speed lane. It keeps the page's
// long tasks (benchStalls), the moment its first frame after
// DOMContentLoaded is drawn (benchOpen, from navigation start), and, when a
// send left bench-want in sessionStorage, how long after bench-sent that text
// first showed (benchReply): the send lands on a new page, so the clock is
// carried across it.
const benchProbe = `(() => {
  const stalls = window.benchStalls = [];
  try {
    new PerformanceObserver((l) => l.getEntries().forEach((e) => stalls.push(e.duration))).observe({ type: 'longtask', buffered: true });
  } catch (_) {}
  const now = () => performance.timeOrigin + performance.now();
  const want = sessionStorage.getItem('bench-want');
  const check = (o) => {
    if (!want || !document.body || !document.body.textContent.includes(want)) return false;
    window.benchReply = now() - +sessionStorage.getItem('bench-sent');
    sessionStorage.removeItem('bench-want');
    if (o) o.disconnect();
    return true;
  };
  document.addEventListener('DOMContentLoaded', () => {
    requestAnimationFrame(() => setTimeout(() => { window.benchOpen = performance.now(); }));
    if (want && !check()) new MutationObserver((_, o) => check(o)).observe(document.body, { subtree: true, childList: true, characterData: true });
  });
})()`

// benchEarlier clicks "load earlier" and keeps, as benchEarlier, the time to
// the first frame drawn after the earlier window is in the transcript.
const benchEarlier = `(() => {
  const t0 = performance.now();
  new MutationObserver((_, o) => {
    if (!document.querySelector('#transcript .transcript-history')) return;
    o.disconnect();
    requestAnimationFrame(() => setTimeout(() => { window.benchEarlier = performance.now() - t0; }));
  }).observe(document.querySelector('#transcript'), { childList: true, subtree: true });
  document.querySelector('#transcript-earlier-link').click();
  return true;
})()`

// TestLaneSpeedBudgets is the browser half of the speed gate (DH-D-WEBAPP-7,
// DH-E-WEBAPP-6): each of bench.Samples runs is a fresh host and a fresh
// browser over a home holding the 240-turn workload. A run opens that
// session, loads its earlier page, and sends a message in the lane session,
// timing each in the page; the longest main-thread stall is the longest long
// task over the run. Every budget is judged on the median of the runs, with
// the raw samples reported.
//
// Not measured here yet, because the replay answers at once and a paced
// reply is what they time: the whole reply at the workload's delta pace,
// typing while it streams, the first trajectory view and the resume
// baseline.
func TestLaneSpeedBudgets(t *testing.T) {
	names := []string{"open-session", "load-earlier-page", "longest-stall", "enter-to-first-reply"}
	samples := map[string][]time.Duration{}
	seed := func(t *testing.T, root, wd string) {
		if err := bench.SeedHome(context.Background(), root, benchSession, wd); err != nil {
			t.Fatal(err)
		}
	}
	ms := func(r *laneRun, expr string) time.Duration {
		t.Helper()
		v, err := scenario.Eval[float64](r.b, expr)
		if err != nil {
			t.Fatalf("read %s: %v", expr, err)
		}
		return time.Duration(v * float64(time.Millisecond))
	}
	for run := range bench.Samples {
		r := startLaneSeeded(t, "", seed, laneText("m1", laneAnswer))
		if err := r.b.BeforeEachDocument(benchProbe); err != nil {
			t.Fatal(err)
		}
		if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + benchSession); err != nil {
			t.Fatalf("open the benchmark session: %v", err)
		}
		r.waitFor(t, "the benchmark session drawn", `window.benchOpen !== undefined && !!document.querySelector('#transcript-earlier-link')`)
		samples["open-session"] = append(samples["open-session"], ms(r, `window.benchOpen`))
		if _, err := scenario.Eval[bool](r.b, benchEarlier); err != nil {
			t.Fatalf("load earlier: %v", err)
		}
		r.waitFor(t, "the earlier page drawn", `window.benchEarlier !== undefined`)
		samples["load-earlier-page"] = append(samples["load-earlier-page"], ms(r, `window.benchEarlier`))
		// No long task is a measurement only where long tasks are observed.
		if ok, err := scenario.Eval[bool](r.b, `PerformanceObserver.supportedEntryTypes.includes('longtask')`); err != nil || !ok {
			t.Fatalf("this browser does not observe long tasks (%v)", err)
		}
		stall := ms(r, `Math.max(0, ...window.benchStalls)`)

		r.open(t)
		if err := r.b.SendKeys("#composer-text", "What does the note say?"); err != nil {
			t.Fatal(err)
		}
		want, _ := json.Marshal(laneAnswer)
		if _, err := scenario.Eval[bool](r.b, `(sessionStorage.setItem('bench-want', `+string(want)+`), sessionStorage.setItem('bench-sent', performance.timeOrigin + performance.now()), document.querySelector('#composer-send').click(), true)`); err != nil {
			t.Fatalf("send: %v", err)
		}
		r.waitFor(t, "the reply", `window.benchReply !== undefined`)
		samples["enter-to-first-reply"] = append(samples["enter-to-first-reply"], ms(r, `window.benchReply`))
		samples["longest-stall"] = append(samples["longest-stall"], max(stall, ms(r, `Math.max(0, ...window.benchStalls)`)))
		if w := r.in.Stop(); !w.Empty() {
			t.Errorf("run %d: tripwires %+v", run, w)
		}
	}
	for _, name := range names {
		b, ok := bench.Find(name)
		if !ok {
			t.Fatalf("no budget %q", name)
		}
		rep, err := bench.Judge(b, samples[name])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Log(rep)
		if !rep.Pass {
			t.Errorf("%s over budget: %s", name, rep)
		}
	}
}

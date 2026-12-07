//go:build scenario

package web

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/bench seeds the 240-turn speed workload into the home store before the built dsh web starts on it, and holds the compiled budgets the lane is judged against (DH-ADR-WEBAPP-7)
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/bench"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// benchSession is the 240-turn workload's session in every speed lane's home.
const benchSession = "ses_00000000000000000000000000000240"

// benchProbe runs before every document of a speed lane. It keeps the page's
// long tasks (benchStalls) and the time from navigation start to the first
// rendering opportunity after DOMContentLoaded (benchOpen). When a send left
// bench-want ({name: text}) and bench-sent in sessionStorage, it keeps, per
// name, when the text was first inserted into the live tail or the last
// transcript node (benchInserted) and when the first rendering opportunity
// after that came (benchShown), both from bench-sent: the send lands on a new
// page, so the clock is carried across it. A rendering opportunity is a frame
// callback and a task after it: two frames after a DOM change prove a chance
// to paint, not a painted frame (DH-ADR-WEBAPP-7).
const benchProbe = `(() => {
  const stalls = window.benchStalls = [];
  try {
    new PerformanceObserver((l) => l.getEntries().forEach((e) => stalls.push(e.duration))).observe({ type: 'longtask', buffered: true });
  } catch (_) {}
  const now = () => performance.timeOrigin + performance.now();
  const shown = (then) => requestAnimationFrame(() => setTimeout(then));
  const sent = +sessionStorage.getItem('bench-sent');
  const wants = JSON.parse(sessionStorage.getItem('bench-want') || '{}');
  const left = Object.keys(wants);
  window.benchInserted = {};
  window.benchShown = {};
  const text = () => (document.getElementById('transcript-live')?.textContent || '') + (document.querySelector('#transcript > article.t-node:last-of-type')?.textContent || '');
  const check = (o) => {
    const t = text();
    for (const k of [...left]) {
      if (!t.includes(wants[k])) continue;
      left.splice(left.indexOf(k), 1);
      window.benchInserted[k] = now() - sent;
      shown(() => { window.benchShown[k] = now() - sent; });
    }
    if (!left.length) {
      sessionStorage.removeItem('bench-want');
      if (o) o.disconnect();
    }
  };
  document.addEventListener('DOMContentLoaded', () => {
    shown(() => { window.benchOpen = performance.now(); });
    if (!left.length) return;
    check();
    if (left.length) new MutationObserver((_, o) => check(o)).observe(document.body, { subtree: true, childList: true, characterData: true });
  });
})()`

// benchEarlier clicks "load earlier" when the page has it, and keeps, as
// benchEarlier, the time to the first rendering opportunity after the earlier
// window is in the transcript and the link moved on (or went, at the first
// turn). It is false when there is nothing earlier. benchSettled is set once
// htmx settled this request's swap: the link it brought is a plain link until
// then.
const benchEarlier = `(() => {
  const link = document.querySelector('#transcript-earlier-link');
  if (!link) return false;
  const href = link.getAttribute('href');
  const nodes = document.querySelectorAll('#transcript article.t-node').length;
  delete window.benchEarlier;
  window.benchSettled = false;
  // Only this request's settle counts: the live stream's swaps settle too.
  document.body.addEventListener('htmx:afterSettle', function h(e) {
    if (!(e.detail?.xhr?.responseURL || '').endsWith(href)) return;
    document.body.removeEventListener('htmx:afterSettle', h);
    window.benchSettled = true;
  });
  const t0 = performance.now();
  const done = () => {
    const l = document.querySelector('#transcript-earlier-link');
    return document.querySelectorAll('#transcript article.t-node').length > nodes && (!l || l.getAttribute('href') !== href);
  };
  new MutationObserver((_, o) => {
    if (!done()) return;
    o.disconnect();
    requestAnimationFrame(() => setTimeout(() => { window.benchEarlier = performance.now() - t0; }));
  }).observe(document.body, { childList: true, subtree: true, attributes: true });
  link.click();
  return true;
})()`

// benchPace merges the workload's delta pace into the lane's llm.replay
// entry, a top-level item of the lane's layer after its insert list.
var benchPace = "- id: replay\n  merge:\n    pace:\n      every: " + bench.DeltaEvery.String() + "\n      deltas: " + itoa(bench.Deltas) + "\n"

// benchDraft is the draft typed while the reply streams.
const benchDraft = "a draft typed while the reply streams"

// TestLaneSpeedBudgets is the browser half of the speed gate (DH-D-WEBAPP-7,
// DH-E-WEBAPP-6): each of bench.Samples runs is a fresh host and a fresh
// browser over a home holding the 240-turn workload, whose next model is the
// replay, paced at the workload's 120 deltas every 16ms. A run opens that
// session, loads every older page back to its first turn (the slowest is the
// sample), opens its trajectory view, returns, sends a message there and
// types a draft while the reply streams; the longest main-thread stall is
// the longest long task over the run. The typing must overlap the reply and
// the page must end after the 241st turn. Every budget is judged on the
// median of the runs, with the raw samples reported. resume-baseline is the
// host's render, measured by test/bench/web TestBudgetResumeBaseline.
func TestLaneSpeedBudgets(t *testing.T) {
	names := []string{"open-session", "load-earlier-page", "first-trajectory-view", "enter-to-first-reply", "whole-reply", "typing-while-streaming", "longest-stall"}
	samples := map[string][]time.Duration{}
	seed := func(t *testing.T, root, wd string) {
		if err := bench.SeedHome(context.Background(), scenario.Tree(t), root, benchSession, wd); err != nil {
			t.Fatal(err)
		}
		selectReplay(t, root, benchSession)
	}
	ms := func(r *laneRun, expr string) time.Duration {
		t.Helper()
		v, err := scenario.Eval[float64](r.b, expr)
		if err != nil {
			t.Fatalf("read %s: %v", expr, err)
		}
		return time.Duration(v * float64(time.Millisecond))
	}
	reply := bench.Reply()
	first, last := strings.TrimSpace(reply[0]), strings.TrimSpace(reply[len(reply)-1])
	for run := range bench.Samples {
		r := startLaneSeeded(t, benchPace, seed, laneText("m1", strings.Join(reply, "")))
		for _, probe := range []string{benchProbe, streamsKept} {
			if err := r.b.BeforeEachDocument(probe); err != nil {
				t.Fatal(err)
			}
		}
		stall := time.Duration(0)
		stalls := func() {
			if s := ms(r, `Math.max(0, ...window.benchStalls)`); s > stall {
				stall = s
			}
		}
		page := r.proxy.URL() + "/sessions/" + benchSession
		if err := r.b.Navigate(page); err != nil {
			t.Fatalf("open the benchmark session: %v", err)
		}
		r.waitFor(t, "the benchmark session drawn", `window.benchOpen !== undefined && !!document.querySelector('#transcript-earlier-link')`)
		samples["open-session"] = append(samples["open-session"], ms(r, `window.benchOpen`))
		// "load earlier" is clicked once htmx drives it, as a person would
		// click it on the drawn page; before, the click is a plain link.
		r.waitFor(t, "the page live", `!!window.htmx && document.querySelector('#ui-state')?.dataset.state === 'live'`)
		// No long task is a measurement only where long tasks are observed.
		if ok, err := scenario.Eval[bool](r.b, `PerformanceObserver.supportedEntryTypes.includes('longtask')`); err != nil || !ok {
			t.Fatalf("this browser does not observe long tasks (%v)", err)
		}
		r.firstLoad(t, "/sessions/"+benchSession)

		slowest, pages := time.Duration(0), 0
		for {
			more, err := scenario.Eval[bool](r.b, benchEarlier)
			if err != nil {
				t.Fatalf("load earlier: %v", err)
			}
			if !more {
				break
			}

			r.waitFor(t, "an earlier page drawn and settled", `window.benchEarlier !== undefined && window.benchSettled`)
			slowest = max(slowest, ms(r, `window.benchEarlier`))
			if pages++; pages > bench.Turns {
				t.Fatal("load earlier never reaches the first turn")
			}
		}
		if pages < 2 {
			t.Fatalf("loaded %d earlier pages of the 240-turn session; want every one, several", pages)
		}
		r.waitFor(t, "the first turn shown", shows("Question 1 about the synthetic workspace."))
		samples["load-earlier-page"] = append(samples["load-earlier-page"], slowest)
		stalls()

		if err := r.b.Navigate(page + "/trajectory"); err != nil {
			t.Fatalf("open the trajectory: %v", err)
		}
		r.waitFor(t, "the trajectory view drawn", `window.benchOpen !== undefined && !!document.querySelector('#traj .traj-rec')`)
		samples["first-trajectory-view"] = append(samples["first-trajectory-view"], ms(r, `window.benchOpen`))
		stalls()

		if err := r.b.Navigate(page); err != nil {
			t.Fatalf("return to the session: %v", err)
		}
		r.waitFor(t, "the composer and the live stream", composerReady)
		if err := r.b.SendKeys("#composer-text", "Reply at the workload's pace."); err != nil {
			t.Fatal(err)
		}
		want, _ := json.Marshal(map[string]string{"first": first, "last": last})
		if _, err := scenario.Eval[bool](r.b, `(sessionStorage.setItem('bench-want', JSON.stringify(`+string(want)+`)), sessionStorage.setItem('bench-sent', performance.timeOrigin + performance.now()), window.laneSent = true, document.querySelector('#composer-send').click(), true)`); err != nil {
			t.Fatalf("send: %v", err)
		}
		r.waitFor(t, "the page the send lands on", `!window.laneSent && `+composerReady)
		r.waitFor(t, "the first visible reply", `window.benchShown.first !== undefined`)
		samples["enter-to-first-reply"] = append(samples["enter-to-first-reply"], ms(r, `window.benchShown.first`))

		// The draft is typed key by key; it is in the composer once the page
		// had a chance to paint it, and it overlapped the reply when the
		// reply's last delta was not yet shown then.
		if _, err := scenario.Eval[bool](r.b, `(window.benchTypeFrom = performance.now(), true)`); err != nil {
			t.Fatal(err)
		}
		if err := r.b.SendKeys("#composer-text", benchDraft); err != nil {
			t.Fatalf("type the draft: %v", err)
		}
		draft, _ := json.Marshal(benchDraft)
		if _, err := scenario.Eval[bool](r.b, `(() => {
  const typed = () => document.querySelector('#composer-text').value.endsWith(`+string(draft)+`);
  const done = () => requestAnimationFrame(() => setTimeout(() => {
    window.benchTyped = performance.now() - window.benchTypeFrom;
    window.benchOverlap = window.benchShown.last === undefined;
  }));
  if (typed()) { done(); return true; }
  document.querySelector('#composer-text').addEventListener('input', function h() { if (typed()) { this.removeEventListener('input', h); done(); } });
  return true;
})()`); err != nil {
			t.Fatal(err)
		}
		r.waitFor(t, "the draft typed", `window.benchTyped !== undefined`)
		if overlap, err := scenario.Eval[bool](r.b, `window.benchOverlap`); err != nil || !overlap {
			t.Fatalf("run %d: the typing did not overlap the reply (%v)", run, err)
		}
		samples["typing-while-streaming"] = append(samples["typing-while-streaming"], ms(r, `window.benchTyped`))

		r.waitFor(t, "the whole reply", `window.benchShown.last !== undefined`)
		whole := ms(r, `window.benchShown.last`)
		// The reply was paced: no reply of 120 deltas every 16ms is whole sooner.
		if paced := time.Duration(bench.Deltas) * bench.DeltaEvery; whole < paced {
			t.Fatalf("run %d: the whole reply took %v, under the %v its pace takes; the replay was not paced", run, whole, paced)
		}
		samples["whole-reply"] = append(samples["whole-reply"], whole)
		r.waitFor(t, "the turn ended", idle)
		if last, err := scenario.Eval[string](r.b, `(() => { const n = [...document.querySelectorAll('#transcript article.t-node')]; return n.length ? n.at(-1).dataset.turn + ' ' + Math.max(...n.map((e) => +e.dataset.turn)) : ''; })()`); err != nil || last != "241 241" {
			t.Fatalf("run %d: the page ends after turn %q (last, highest), want 241 (%v)", run, last, err)
		}
		stalls()
		samples["longest-stall"] = append(samples["longest-stall"], stall)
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
	// Beside the fixed budgets, the runner's own: the first run on it
	// records every median as its budget, and a later run past one fails.
	var metrics []bench.Metric
	for _, name := range names {
		m := bench.Metric{Name: name, Unit: "ms", Tolerance: timeTolerance}
		for _, s := range samples[name] {
			m.Samples = append(m.Samples, float64(s)/float64(time.Millisecond))
		}
		metrics = append(metrics, m)
	}
	benchCalibrated(t, "DH-E-WEBAPP-6", benchWorkload(bench.Session(), []byte(strings.Join(reply, "")), []byte(benchPace)), metrics)
}

// loadQuiet is how long the opened page is watched for a request it makes
// without a user action.
const loadQuiet = time.Second

// quiet is a page expression resolving once the page has requested nothing
// new (no resource, stream or stream retry) for loadQuiet, timed in the page.
var quiet = fmt.Sprintf(`new Promise((done) => {
  const count = () => performance.getEntriesByType('resource').length + (window.laneStreams || []).reduce((n, s) => n + 1 + s.laneTries, 0);
  let last = count(), since = performance.now();
  const tick = () => {
    const n = count();
    if (n !== last) { last = n; since = performance.now(); }
    if (performance.now() - since >= %d) { done(true); return; }
    setTimeout(tick, 50);
  };
  tick();
})`, loadQuiet.Milliseconds())

// recordedAsset is a path of the host's fingerprinted assets.
var recordedAsset = regexp.MustCompile(`^/(assets|ui/[a-z]+)/[0-9a-f]{16}-[^/]+$`)

// pageLoad is what the opened page requested: its EventSources, each with the
// requests it made, and the Resource Timing entries.
type pageLoad struct {
	Streams []struct {
		Path  string `json:"path"`
		Tries int    `json:"tries"`
	} `json:"streams"`
	Resources []struct {
		Path      string `json:"path"`
		Initiator string `json:"initiator"`
	} `json:"resources"`
	Documents int `json:"documents"`
}

// firstLoad judges the request budget of the opened session page doc
// (DH-ADR-WEBAPP-7): one document, the recorded assets, two streams (the
// session's and the attention stream, each opened once) and no request
// afterwards without a user action. It is judged in the page, so a request
// of the document navigated from is not counted.
func (r *laneRun) firstLoad(t *testing.T, doc string) {
	t.Helper()
	r.waitFor(t, "both streams open", `window.laneStreams.filter((s) => s.readyState === 1).length >= 2`)
	if _, err := scenario.Eval[bool](r.b, quiet); err != nil {
		t.Fatalf("wait for the page to be quiet: %v", err)
	}
	got, err := scenario.Eval[pageLoad](r.b, `({
  streams: window.laneStreams.map((s) => ({ path: new URL(s.url).pathname, tries: s.laneTries })),
  resources: performance.getEntriesByType('resource').map((e) => ({ path: new URL(e.name).pathname, initiator: e.initiatorType })),
  documents: performance.getEntriesByType('navigation').length,
})`)
	if err != nil {
		t.Fatalf("read the first load: %v", err)
	}
	if got.Documents != 1 {
		t.Errorf("first load: %d documents, want 1", got.Documents)
	}
	var live []string
	for _, s := range got.Streams {
		live = append(live, s.Path)
		if s.Tries != 1 {
			t.Errorf("first load: stream %s requested %d times, want once", s.Path, s.Tries)
		}
	}
	slices.Sort(live)
	if want := []string{"/events/attention", doc + "/live"}; !slices.Equal(live, want) {
		t.Errorf("first load: streams %q, want %q", live, want)
	}
	seen := map[string]bool{}
	for _, e := range got.Resources {
		if !recordedAsset.MatchString(e.Path) || e.Initiator == "xmlhttprequest" || e.Initiator == "fetch" || seen[e.Path] {
			t.Errorf("first load: %s (%s) is not in the budget", e.Path, e.Initiator)
		}
		seen[e.Path] = true
	}
	if t.Failed() {
		t.Logf("first load: %+v", got)
	}
}

// TestLaneBenchProbeWaitsForAFrame: the probe's reply time is the first
// rendering opportunity after the text is in the page, not the insertion.
// The text is inserted and, before the page can render, the main thread is
// held 300ms; the time inserted is taken before the hold and the time shown
// after it.
func TestLaneBenchProbeWaitsForAFrame(t *testing.T) {
	r := startLane(t)
	if err := r.b.BeforeEachDocument(benchProbe); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	if _, err := scenario.Eval[bool](r.b, `(sessionStorage.setItem('bench-want', JSON.stringify({first: 'probe text'})), sessionStorage.setItem('bench-sent', performance.timeOrigin + performance.now()), true)`); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	if _, err := scenario.Eval[bool](r.b, `(() => {
  window.probeAt = performance.timeOrigin + performance.now() - +sessionStorage.getItem('bench-sent');
  document.getElementById('transcript-live').textContent = 'probe text';
  queueMicrotask(() => { const end = performance.now() + 300; while (performance.now() < end) {} });
  return true;
})()`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the probe's shown time", `window.benchShown.first !== undefined`)
	got, err := scenario.Eval[[]float64](r.b, `[window.benchInserted.first - window.probeAt, window.benchShown.first - window.probeAt]`)
	if err != nil || len(got) != 2 {
		t.Fatalf("read the probe: %v %v", got, err)
	}
	if got[0] >= 300 || got[1] < 300 {
		t.Fatalf("inserted %.1fms and shown %.1fms after the text went in; want the insertion before the 300ms hold and the shown time after it", got[0], got[1])
	}
}

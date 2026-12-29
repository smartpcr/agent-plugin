//go:build scenario

package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/llm/vocab builds the reasoning reply the lane streams
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/storage/home names the runtime directory whose record holds the host's pid
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/bench seeds the 240- and 5,000-turn sessions and keeps the calibrated budgets
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/bench"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// BudgetsEnv names the directory of the reference runner's budget files
// (DH-E-UICONV-7, DH-E-WEBAPP-6): <scenario>-budgets-<key>.json, keyed by
// the runner and the workload (budgetsFile), is written by the first run of
// that runner and workload that finds none and checks every later one, and
// each run leaves its own record, <scenario>-run-<run>.json, beside it. Unset, the files go
// to the test's temporary directory, so every run is a calibration run.
const BudgetsEnv = "DSH_BENCH_BUDGETS"

// The tolerances a checked run may exceed a budget by: timings and host CPU
// vary from run to run on one machine, counts and sizes barely.
const (
	timeTolerance  = 0.5
	countTolerance = 0.1
)

// benchCalibrated records ms, the measurements of one run of scenario on
// workload, with the build and the runner, and calibrates or checks the
// budgets (e2e-scenarios.md, "Budget calibration is metadata, not a
// result"): with no budget file the run writes one and logs "budgets:
// calibrated (run <id>)"; with one, a metric past its tolerance fails the
// test naming the metric, the budget and the measured value.
func benchCalibrated(t *testing.T, scenarioID, workload string, ms []bench.Metric) {
	t.Helper()
	dir := os.Getenv(BudgetsEnv)
	if dir == "" {
		dir = t.TempDir()
	} else if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := os.Getenv("DSH_ACCEPTANCE_RUN")
	if run == "" {
		run = "local-" + time.Now().UTC().Format("20060102T150405Z")
	}
	bin := os.Getenv(LaneBinEnv)
	if bin == "" {
		bin = scenario.BinTagged(t, "testhook")
	}
	f, err := os.Open(bin)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	_, err = io.Copy(h, f)
	_ = f.Close()
	if err != nil {
		t.Fatal(err)
	}
	cpu, governor := runnerCPU()
	runner := bench.Runner{Label: os.Getenv("DSH_REFERENCE_RUNNER"), OS: runtime.GOOS, Arch: runtime.GOARCH, CPU: cpu, Governor: governor}
	if runner.Label == "" {
		runner.Label = "unlabelled"
	}
	this, err := bench.Calibrate(scenarioID, run, "sha256:"+hex.EncodeToString(h.Sum(nil)), workload, runner, ms)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range this.Lines() {
		t.Log(l)
	}
	if err := this.Write(filepath.Join(dir, scenarioID+"-run-"+run+".json")); err != nil {
		t.Fatal(err)
	}
	if t.Failed() {
		t.Logf("%s budgets: not calibrated or checked, the run failed", scenarioID)
		return
	}
	path := filepath.Join(dir, budgetsFile(scenarioID, workload, runner))
	c, ok, err := bench.LoadCalibration(path)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		if err := this.Write(path); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s budgets: calibrated (run %s) on %+v, build %s; %s", scenarioID, run, runner, this.Build, path)
		return
	}
	over, err := c.Check(scenarioID, workload, runner, ms)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s budgets: checked against run %s (%s)", scenarioID, c.Run, path)
	for _, o := range over {
		t.Errorf("%s: %s", scenarioID, o)
	}
}

// budgetsFile names the budget file of scenarioID on workload and runner:
// <scenario>-budgets-<key>.json, key the first 12 hex digits of the SHA-256
// of the runner and the workload. A budget file only checks runs of its own
// runner and workload (bench.Calibration.Check), so each new runner or
// workload calibrates its own file instead of failing against another's.
func budgetsFile(scenarioID, workload string, runner bench.Runner) string {
	h := sha256.New()
	for _, p := range []string{runner.Label, runner.OS, runner.Arch, runner.CPU, runner.Governor, workload} {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return scenarioID + "-budgets-" + hex.EncodeToString(h.Sum(nil))[:12] + ".json"
}

// metric is a one-sample metric of a single run.
func metric(name, unit string, v float64, tol float64) bench.Metric {
	return bench.Metric{Name: name, Unit: unit, Samples: []float64{v}, Tolerance: tol}
}

// hostCPU is the CPU time the lane's dsh has used: its pid is the one in the
// runtime record it wrote under the home (launch.PathsFor), not the
// terminal host's that started it.
func (r *laneRun) hostCPU(t *testing.T) time.Duration {
	t.Helper()
	recs, err := filepath.Glob(filepath.Join(home.New(r.home).Run(), "web-*.json"))
	if err != nil || len(recs) != 1 {
		t.Fatalf("the host's runtime record: %q %v; want one", recs, err)
	}
	b, err := os.ReadFile(recs[0])
	if err != nil {
		t.Fatal(err)
	}
	var rec struct {
		PID int `json:"pid"`
	}
	if err := json.Unmarshal(b, &rec); err != nil || rec.PID <= 0 {
		t.Fatalf("the runtime record %s names no pid (%v): %s", recs[0], err, b)
	}
	d, err := processCPU(rec.PID)
	if err != nil {
		t.Fatalf("host CPU of pid %d: %v", rec.PID, err)
	}
	return d
}

// laneElements counts the page's elements.
const laneElements = `document.getElementsByTagName('*').length`

// hostLines are the lines of the host's log that hold s.
func (r *laneRun) hostLines(s string) []string {
	var out []string
	for _, l := range strings.Split(r.in.terminal(), "\n") {
		if strings.Contains(l, s) {
			out = append(out, strings.TrimSpace(l))
		}
	}
	return out
}

// benchFrames keeps, per EventSource message of every type the page listens
// to, its stream, type and data size, as window.benchFrames.
const benchFrames = `(() => {
  const add = EventSource.prototype.addEventListener;
  window.benchFrames = [];
  EventSource.prototype.addEventListener = function (type, fn, o) {
    this.benchTypes = this.benchTypes || new Set();
    if (type !== 'open' && type !== 'error' && !this.benchTypes.has(type)) {
      this.benchTypes.add(type);
      add.call(this, type, (e) => window.benchFrames.push({ url: this.url, type, bytes: (e.data || '').length }));
    }
    return add.call(this, type, fn, o);
  };
})()`

// benchLong is the 5,000-turn session beside the 240-turn benchSession.
const benchLong = "ses_00000000000000000000000000005000"

// LaneS48LongSessions is the body of web/lanelong's TestLaneS48LongSessions,
// DH-E-UICONV-7's long sessions (impl.md 48.15):
// over a home holding the 240- and the 5,000-turn sessions of upstream's
// long-session shape, each is opened, every older page is loaded back to its
// first turn, and the trajectory is opened at its middle turn. The timings,
// element counts, the open response's size and the host's CPU are recorded
// and calibrated or checked; the open response does not grow with the
// session's length.
func LaneS48LongSessions(t *testing.T) {
	seed := func(t *testing.T, root, wd string) {
		for _, s := range []struct {
			id    string
			turns int
		}{{benchSession, bench.Turns}, {benchLong, bench.LongTurns}} {
			if err := bench.SeedHomeTurns(t.Context(), scenario.Tree(t), root, s.id, wd, s.turns); err != nil {
				t.Fatal(err)
			}
		}
	}
	r := startLaneSeeded(t, "", seed)
	if err := r.b.BeforeEachDocument(benchProbe); err != nil {
		t.Fatal(err)
	}
	ms := func(expr string) float64 {
		t.Helper()
		v, err := scenario.Eval[float64](r.b, expr)
		if err != nil {
			t.Fatalf("read %s: %v", expr, err)
		}
		return v
	}
	var metrics []bench.Metric
	size := map[int]float64{}
	for _, s := range []struct {
		id    string
		turns int
	}{{benchSession, bench.Turns}, {benchLong, bench.LongTurns}} {
		n := fmt.Sprint(s.turns)
		cpu := r.hostCPU(t)
		page := r.proxy.URL() + "/sessions/" + s.id
		if err := r.b.Navigate(page); err != nil {
			t.Fatalf("open the %d-turn session: %v", s.turns, err)
		}
		r.waitFor(t, "the "+n+"-turn session's open answered", `document.readyState !== 'loading' && performance.getEntriesByType('navigation').length === 1`)
		if code := ms(`performance.getEntriesByType('navigation')[0].responseStatus`); code != 200 {
			t.Errorf("opening the %d-turn session answered %v; the host logged %q", s.turns, code, r.hostLines("route \"session.open\""))
			continue
		}
		r.waitFor(t, "the "+n+"-turn session drawn", `window.benchOpen !== undefined && !!document.querySelector('#transcript-earlier-link')`)
		size[s.turns] = ms(`performance.getEntriesByType('navigation')[0].decodedBodySize`)
		metrics = append(metrics,
			metric("open-ms-"+n, "ms", ms(`window.benchOpen`), timeTolerance),
			metric("open-elements-"+n, "elements", ms(laneElements), countTolerance),
			metric("open-response-bytes-"+n, "bytes", size[s.turns], countTolerance))
		// The link is clicked once htmx processed it, as a person would click
		// it on the drawn page; before, the click is a plain link. A long
		// page is processed after the state turns live.
		r.waitFor(t, "the page live and the link driven by htmx", `!!window.htmx && document.querySelector('#ui-state')?.dataset.state === 'live' && !!document.querySelector('#transcript-earlier-link')?.['htmx-internal-data']`)

		// Each page is timed twice: in the page, to its first rendering
		// opportunity, and from the click until the page answers again with
		// the swap settled, which also holds the main thread's style and
		// layout work after it (no long task reports that).
		slowest, slowestWall, pages := 0.0, 0.0, 0
		began := time.Now()
		for {
			w0 := time.Now()
			more, err := scenario.Eval[bool](r.b, benchEarlier)
			if err != nil {
				t.Fatalf("load earlier: %v", err)
			}
			if !more {
				break
			}
			r.waitFor(t, "an earlier page drawn and settled", `window.benchEarlier !== undefined && window.benchSettled`)
			slowestWall = max(slowestWall, float64(time.Since(w0))/float64(time.Millisecond))
			slowest = max(slowest, ms(`window.benchEarlier`))
			if pages++; pages > s.turns {
				t.Fatalf("load earlier never reaches the first turn of the %d-turn session", s.turns)
			}
		}
		r.waitFor(t, "the first turn shown", shows("Question 1 about the synthetic workspace."))
		if turns := ms(`new Set([...document.querySelectorAll('#transcript article.t-node')].map((e) => e.dataset.turn)).size`); int(turns) != s.turns {
			t.Errorf("the %d-turn session shows %v turns after every older page", s.turns, turns)
		}
		metrics = append(metrics,
			metric("earlier-pages-"+n, "pages", float64(pages), countTolerance),
			metric("earlier-page-slowest-ms-"+n, "ms", slowest, timeTolerance),
			metric("earlier-page-slowest-wall-ms-"+n, "ms", slowestWall, timeTolerance),
			metric("earlier-all-pages-ms-"+n, "ms", float64(time.Since(began))/float64(time.Millisecond), timeTolerance),
			metric("loaded-elements-"+n, "elements", ms(laneElements), countTolerance))

		mid := s.turns/2 + 1
		if err := r.b.Navigate(fmt.Sprintf("%s/trajectory?turn=%d", page, mid)); err != nil {
			t.Fatalf("jump to turn %d: %v", mid, err)
		}
		r.waitFor(t, fmt.Sprintf("the trajectory at turn %d", mid), fmt.Sprintf(`window.benchOpen !== undefined && (document.querySelector('#traj')?.textContent || '').includes('Question %d about')`, mid))
		metrics = append(metrics,
			metric("jump-to-middle-ms-"+n, "ms", ms(`window.benchOpen`), timeTolerance),
			metric("host-cpu-ms-"+n, "ms", float64(r.hostCPU(t)-cpu)/float64(time.Millisecond), timeTolerance))
	}
	// The open response is the last page and the page around it, whatever
	// came before; the 5,000-turn one may differ by its longer turn numbers.
	if short, long := size[bench.Turns], size[bench.LongTurns]; long > short*(1+countTolerance) {
		t.Errorf("the open response grew with the session's length: %v bytes at %d turns, %v at %d", short, bench.Turns, long, bench.LongTurns)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
	benchCalibrated(t, "DH-E-UICONV-7-sessions", benchWorkload(bench.SessionOf(bench.LongTurns)), metrics)
}

// benchWorkload is the hex SHA-256 of a workload's bytes.
func benchWorkload(parts ...[]byte) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// LaneS48ReasoningStream is the body of web/lanelong's
// TestLaneS48ReasoningStream, DH-E-UICONV-7's long stream (impl.md 48.15):
// the replay answers with a reasoning block cut into bench.ReasoningChunks
// chunks, sent as fast as the host takes them, and then a text. The frames
// the session's live stream delivers, their bytes, the page's elements and
// the host's CPU are recorded and calibrated or checked. The host folds the
// chunks into far fewer frames, the live tail showed the reasoning, and the
// turn ends with the text.
func LaneS48ReasoningStream(t *testing.T) {
	const answer = "The reasoning stream has ended."
	var b strings.Builder
	for i := range bench.ReasoningChunks {
		fmt.Fprintf(&b, "%06d ", i)
	}
	reasoning := b.String()
	m, err := vocab.RestoreMessage("m-reason", vocab.RoleAssistant, nil, vocab.ReasoningBlock(reasoning, "lane-signature", false), vocab.TextBlock(answer))
	if err != nil {
		t.Fatal(err)
	}
	pace := "- id: replay\n  merge:\n    pace:\n      every: 0s\n      deltas: " + itoa(bench.ReasoningChunks) + "\n"
	r := startLaneWith(t, pace, m)
	for _, probe := range []string{benchFrames, `(() => { const o = new MutationObserver(() => { if (document.querySelector('#transcript-live .t-live-reasoning')) { window.benchReasoningShown = true; o.disconnect(); } }); document.addEventListener('DOMContentLoaded', () => o.observe(document.body, { subtree: true, childList: true })); })()`} {
		if err := r.b.BeforeEachDocument(probe); err != nil {
			t.Fatal(err)
		}
	}
	r.open(t)
	cpu := r.hostCPU(t)
	start := time.Now()
	r.send(t, "Think at length.")
	r.waitFor(t, "the answer after the reasoning", shows(answer)+` && `+idle)
	took := time.Since(start)
	used := r.hostCPU(t) - cpu
	type frames struct {
		Count int     `json:"count"`
		Bytes float64 `json:"bytes"`
		Max   float64 `json:"max"`
		Shown bool    `json:"shown"`
	}
	got, err := scenario.Eval[frames](r.b, `(() => {
  const f = window.benchFrames.filter((e) => new URL(e.url).pathname.endsWith('/live'));
  return { count: f.length, bytes: f.reduce((n, e) => n + e.bytes, 0), max: Math.max(0, ...f.map((e) => e.bytes)), shown: !!window.benchReasoningShown };
})()`)
	if err != nil {
		t.Fatalf("read the frames: %v", err)
	}
	elements, err := scenario.Eval[float64](r.b, laneElements)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d chunks of reasoning (%d bytes): %d frames, %v bytes (largest %v), %v elements, host CPU %v, %v from the send to the answer", bench.ReasoningChunks, len(reasoning), got.Count, got.Bytes, got.Max, elements, used, took)
	if !got.Shown {
		t.Error("the live tail never showed the reasoning")
	}
	if got.Count < 1 || got.Count >= bench.ReasoningChunks/10 {
		t.Errorf("the live stream sent %d frames for %d chunks; want the chunks folded into far fewer frames", got.Count, bench.ReasoningChunks)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
	benchCalibrated(t, "DH-E-UICONV-7-reasoning", benchWorkload([]byte(reasoning), []byte(answer)), []bench.Metric{
		metric("stream-ms", "ms", float64(took)/float64(time.Millisecond), timeTolerance),
		metric("frames", "frames", float64(got.Count), timeTolerance),
		metric("bytes-per-frame", "bytes", got.Bytes/float64(max(got.Count, 1)), timeTolerance),
		metric("largest-frame-bytes", "bytes", got.Max, timeTolerance),
		metric("elements", "elements", elements, countTolerance),
		metric("host-cpu-ms", "ms", float64(used)/float64(time.Millisecond), timeTolerance),
	})
}

//go:build scenario

package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"testing"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/bench seeds the 240-turn session whose trajectory the lane pages through
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/bench"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// trajRec is a trajectory row as the page draws it.
type trajRec struct {
	ID, Kind, State, Anchor, Link, Text string
	Dur, Current                        bool
}

// trajRecs is every trajectory row of r's page, in document order.
func (r *laneRun) trajRecs(t *testing.T) []trajRec {
	t.Helper()
	s, err := scenario.Eval[string](r.b, `JSON.stringify([...document.querySelectorAll('#traj li.traj-rec')].map((n) => ({`+
		`ID: n.dataset.record, Kind: n.dataset.kind, State: n.dataset.state, Anchor: n.id,`+
		` Link: n.querySelector('a.traj-pos')?.href ?? '', Text: n.querySelector('.traj-excerpt')?.textContent ?? '',`+
		` Dur: !!n.querySelector('.traj-dur'), Current: n.getAttribute('aria-current') === 'true'})))`)
	if err != nil {
		t.Fatalf("read the trajectory's rows: %v", err)
	}
	var out []trajRec
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		t.Fatalf("the trajectory's rows %q: %v", s, err)
	}
	return out
}

// trajTurn reads the turn of a seeded user record from its prompt.
var trajTurn = regexp.MustCompile(`^(?:Question (\d+) about|Turn (\d+)\.)`)

// trajSteps is the seeded session's records as "<kind> <turn>", in log order:
// each turn's prompt, then its answer, or the model's call and its result.
func trajSteps(t *testing.T, turns int) []string {
	t.Helper()
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(bench.SessionOf(turns)))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var tn bench.Turn
		if err := json.Unmarshal(sc.Bytes(), &tn); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("user %d", tn.N))
		switch tn.Role {
		case "assistant":
			out = append(out, fmt.Sprintf("assistant %d", tn.N))
		case "tool":
			out = append(out, fmt.Sprintf("assistant %d", tn.N), fmt.Sprintf("tool %d", tn.N))
		}
	}
	return out
}

// TestLaneS48Trajectory is DH-E-UIWORK-1's browser half (impl.md 48.14) on
// the trajectory page of the release:
//   - the 240-turn session opens on its last window; loading every earlier
//     window back to the log's start shows each record once, in log order,
//     the same records the seeded log holds, with no step cut apart;
//   - a record's copied link, opened in another browser signed in as the
//     owner, opens the window that holds it with the record targeted, marked
//     current and in view;
//   - while the model's workflow call runs, its record shows running with no
//     duration; once it is stopped, the record shows its duration.
//
// The record's start time is not drawn (no timing overview in the release),
// so that half of the running clause is not claimed here.
func TestLaneS48Trajectory(t *testing.T) {
	seed := func(t *testing.T, root, wd string) {
		if err := bench.SeedHomeTurns(t.Context(), scenario.Tree(t), root, benchSession, wd, bench.Turns); err != nil {
			t.Fatal(err)
		}
	}
	r := startLaneEdits(t, laneS48WorkInsert, laneSandboxProbe, seed, nil, laneLongWorkflow("m1", "call_lane_wf"))

	// Paging to the start.
	page := r.proxy.URL() + "/sessions/" + benchSession + "/trajectory"
	if err := r.b.Navigate(page); err != nil {
		t.Fatalf("open the trajectory: %v", err)
	}
	r.waitFor(t, "the trajectory's last window", `document.querySelectorAll('#traj li.traj-rec').length > 0`)
	tail := r.trajRecs(t)
	windows := 1
	for {
		more, err := scenario.Eval[bool](r.b, `!!document.querySelector('#traj a.traj-earlier')`)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
		n := len(r.trajRecs(t))
		r.waitFor(t, fmt.Sprintf("window %d's link driven by htmx", windows+1), `!!window.htmx && !!document.querySelector('#traj a.traj-earlier')?.['htmx-internal-data'] && !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`)
		if err := r.b.Click(`#traj a.traj-earlier`); err != nil {
			t.Fatalf("load window %d: %v", windows+1, err)
		}
		r.waitFor(t, fmt.Sprintf("window %d", windows+1), fmt.Sprintf(`document.querySelectorAll('#traj li.traj-rec').length > %d && !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`, n))
		windows++
	}
	all := r.trajRecs(t)
	if windows < 3 {
		t.Fatalf("the %d-turn session loaded in %d windows; the lane needs several to page through", bench.Turns, windows)
	}
	if cut, err := scenario.Eval[float64](r.b, `document.querySelectorAll('#traj .traj-cut').length`); err != nil || cut != 0 {
		t.Errorf("windows that cut a step apart: %v (%v)", cut, err)
	}
	seen := map[string]bool{}
	var got []string
	turn := 0
	for _, rec := range all {
		if seen[rec.ID] {
			t.Errorf("record %s shows twice", rec.ID)
		}
		seen[rec.ID] = true
		if !slices.Contains([]string{"user", "assistant", "tool"}, rec.Kind) {
			continue
		}
		if rec.Kind == "user" {
			m := trajTurn.FindStringSubmatch(rec.Text)
			if m == nil {
				t.Fatalf("user record %s names no turn: %q", rec.ID, rec.Text)
			}
			fmt.Sscan(m[1]+m[2], &turn)
		}
		got = append(got, fmt.Sprintf("%s %d", rec.Kind, turn))
	}
	if want := trajSteps(t, bench.Turns); !slices.Equal(got, want) {
		t.Fatalf("paging to the start shows %d records, the log holds %d; first difference at %d", len(got), len(want), firstDiff(got, want))
	}
	t.Logf("paged %d windows back to the start: %d records, each once, in log order", windows, len(all))

	// A copied link, opened by the owner in another browser.
	var target trajRec
	for _, rec := range all {
		if rec.Kind == "user" && rec.Text == "Turn 30." {
			target = rec
		}
	}
	if target.Link == "" || slices.ContainsFunc(tail, func(x trajRec) bool { return x.ID == target.ID }) {
		t.Fatalf("turn 30's prompt (%+v) has no link or is in the last window", target)
	}
	p := r.peer(t, "traj")
	if err := p.b.Navigate(target.Link); err != nil {
		t.Fatalf("open the copied link %s: %v", target.Link, err)
	}
	a, _ := json.Marshal(target.Anchor)
	linked := `(() => { const n = document.getElementById(` + string(a) + `); const b = n?.getBoundingClientRect();` +
		` return {found: !!n, current: n?.getAttribute('aria-current') === 'true', target: document.querySelector(':target')?.id ?? '',` +
		` top: b?.top ?? -1, bottom: b?.bottom ?? -1, height: innerHeight, url: location.href}; })()`
	ctx, cancel := context.WithTimeout(t.Context(), laneWait)
	defer cancel()
	var at struct {
		Found, Current      bool
		Target, URL         string
		Top, Bottom, Height float64
	}
	if scenario.Poll(ctx, func() bool {
		v, err := scenario.Eval[string](p.b, `JSON.stringify(`+linked+`)`)
		if err != nil || json.Unmarshal([]byte(v), &at) != nil {
			return false
		}
		// In view: the row overlaps the viewport (the jump to the anchor may
		// leave its top a fraction of a pixel above it).
		return at.Found && at.Current && at.Target == target.Anchor && at.Bottom > 0 && at.Top < at.Height
	}) != nil {
		t.Fatalf("the copied link %s did not open on %s, targeted, current and in view: %+v", target.Link, target.Anchor, at)
	}
	if cur, err := scenario.Eval[float64](p.b, `document.querySelectorAll('#traj li.traj-rec[aria-current="true"]').length`); err != nil || cur != 1 {
		t.Errorf("records marked current: %v (%v), want the linked one", cur, err)
	}

	// A running call, then stopped.
	r.open(t)
	r.send(t, "Run the long workflow.")
	node := `#transcript details.wr[data-node="workflow-run"]`
	state := `document.querySelector('` + node + `')?.dataset.state`
	r.waitFor(t, "the workflow's node past its start", `(`+state+` ?? 'starting') !== 'starting'`)
	if s, err := scenario.Eval[string](r.b, state); err != nil || s != "running" {
		t.Fatalf("the workflow is %q (%v), not running; its call's output: %q", s, err, r.cardOutput(t, "call_lane_wf"))
	}
	call := func() trajRec {
		t.Helper()
		var found []trajRec
		for _, rec := range r.trajRecs(t) {
			if rec.Kind == "tool" {
				found = append(found, rec)
			}
		}
		if len(found) != 1 {
			t.Fatalf("the session's trajectory shows %d tool records, want the workflow's call: %+v", len(found), found)
		}
		return found[0]
	}
	if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession + "/trajectory"); err != nil {
		t.Fatalf("open the session's trajectory: %v", err)
	}
	r.waitFor(t, "the workflow's call on the trajectory", `!!document.querySelector('#traj li.traj-rec[data-kind="tool"]')`)
	running := call()
	if running.State != "running" || running.Dur || running.Link == "" {
		t.Fatalf("the running call's record %+v: want running, with its position link and no duration", running)
	}
	r.open(t)
	r.waitFor(t, "the running workflow's node with its Stop", `!!document.querySelector('`+node+`[data-state="running"] form.wr-stop button')`)
	if err := r.b.Click(node + `[data-state="running"] form.wr-stop button`); err != nil {
		t.Fatalf("stop the workflow: %v", err)
	}
	r.waitFor(t, "the workflow's node to end cancelled", `(() => { const n = document.querySelector('`+node+`'); return !!n && n.dataset.state === 'cancelled' && !n.querySelector('form.wr-stop'); })()`)
	r.waitFor(t, "the cancelled turn to end", idle)
	if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession + "/trajectory"); err != nil {
		t.Fatalf("reopen the session's trajectory: %v", err)
	}
	r.waitFor(t, "the workflow's call on the trajectory", `!!document.querySelector('#traj li.traj-rec[data-kind="tool"]')`)
	if ended := call(); ended.ID != running.ID || ended.State == "running" || !ended.Dur {
		t.Errorf("the stopped call's record %+v: want %s settled with its duration", ended, running.ID)
	}
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// firstDiff is the first index where a and b differ.
func firstDiff(a, b []string) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

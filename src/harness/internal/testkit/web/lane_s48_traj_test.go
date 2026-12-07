//go:build scenario

package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/llm/vocab builds the lane's bash workflow call on Windows
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/bench seeds the 240-turn session whose trajectory the lane pages through
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/bench"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// trajRec is a trajectory row as the page draws it.
type trajRec struct {
	ID, Kind, State, Anchor, Link, Text, Title, Usage string
	Dur, Current                                      bool
}

// key is what the trajectory and the exported log must agree on: the record,
// its kind, title and state, its token count, and for a call whether a result
// settled it with a duration.
func (rec trajRec) key() string {
	return fmt.Sprintf("%s %s title=%q state=%s usage=%q dur=%t", rec.ID, rec.Kind, rec.Title, rec.State, rec.Usage, rec.Kind == "tool" && rec.Dur)
}

func trajKeys(recs []trajRec) []string {
	out := make([]string, len(recs))
	for i, rec := range recs {
		out[i] = rec.key()
	}
	return out
}

// trajRecs is every trajectory row of r's page, in document order.
func (r *laneRun) trajRecs(t *testing.T) []trajRec {
	t.Helper()
	s, err := scenario.Eval[string](r.b, `JSON.stringify([...document.querySelectorAll('#traj li.traj-rec')].map((n) => ({`+
		`ID: n.dataset.record, Kind: n.dataset.kind, State: n.dataset.state, Anchor: n.id,`+
		` Link: n.querySelector('a.traj-pos')?.href ?? '', Text: n.querySelector('.traj-excerpt')?.textContent ?? '',`+
		` Title: n.querySelector('.traj-title')?.textContent ?? '', Usage: n.querySelector('.traj-usage')?.textContent ?? '',`+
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

// exported is session sid as `dsh session export` writes it from r's home
// while the host holds it, read the way DH-E-UIWORK-1 reads the log: a record
// per message, request and call; a call's result settles it (failed on an
// error); a turn that ends unfinished interrupts what still runs.
func (r *laneRun) exported(t *testing.T, sid string) []trajRec {
	t.Helper()
	file := filepath.Join(t.TempDir(), "session.dshx")
	cmd := exec.CommandContext(t.Context(), r.bin, "--home", r.home, "session", "export", sid, "--out", file)
	cmd.Env = append(os.Environ(), "DSH_HOME="+r.home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dsh session export %s: %v\n%s", sid, err, out)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	var end struct {
		End *struct{ Events int } `json:"dsh_export_end"`
	}
	if len(lines) < 2 || !strings.HasPrefix(lines[0], `{"dsh_export":1`) || json.Unmarshal([]byte(lines[len(lines)-1]), &end) != nil || end.End == nil || end.End.Events != len(lines)-2 {
		t.Fatalf("the export of %s is not a header, its events and their count:\n%s", sid, b)
	}
	var (
		out   []trajRec
		turns []int
		turn  int
		calls = map[string]int{}
	)
	for _, line := range lines[1 : len(lines)-1] {
		var ev struct {
			Seq        int64
			Type, Data string
		}
		var p struct {
			Turn   int
			Reason struct{ Kind string }
			Name   string
			CallID string `json:"call_id"`
			Error  bool   `json:"is_error"`
			Usage  *struct{ Total int }
			In     []struct{ Source, By string } `json:"inserted"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("export event %s: %v", line, err)
		}
		if err := json.Unmarshal([]byte(ev.Data), &p); err != nil {
			t.Fatalf("export event %s's data: %v", line, err)
		}
		add := func(kind, title, state string) *trajRec {
			out, turns = append(out, trajRec{ID: fmt.Sprintf("%s:%d", kind, ev.Seq), Kind: kind, Title: title, State: state}), append(turns, turn)
			return &out[len(out)-1]
		}
		switch ty := ev.Type; {
		case ty == "turn/start" || ty == "step/start":
			turn = p.Turn
		case ty == "turn/end" && p.Reason.Kind != "completed":
			for i := range out {
				if turns[i] == p.Turn && out[i].State == "running" {
					out[i].State = "interrupted"
				}
			}
		case ty == "system/message" || ty == "developer/message":
			add("system", ty, "done")
		case ty == "user/message":
			add("user", "", "done")
		case ty == "assistant/message":
			if rec := add("assistant", "", "done"); p.Usage != nil {
				rec.Usage = fmt.Sprintf("%d tokens", p.Usage.Total)
			}
		case ty == "tool/call":
			add("tool", p.Name, "running")
			calls[p.CallID] = len(out) - 1
		case ty == "tool/result":
			i, called := calls[p.CallID]
			if !called {
				add("tool", "", "done")
				i = len(out) - 1
			}
			out[i].State, out[i].Dur = "done", called
			if p.Error {
				out[i].State = "failed"
			}
		case ty == "agent/inbox/spliced":
			// A splice is a record only when it carries another agent's message.
			var from []string
			for _, in := range p.In {
				if in.Source == "agent-message" && !slices.Contains(from, in.By) {
					from = append(from, in.By)
				}
			}
			if len(from) > 0 {
				add("user", strings.Join(from, ", "), "done")
			}
		case strings.HasPrefix(ty, "request/"):
			add("context", ty, "done")
		case strings.HasPrefix(ty, "compaction/"):
			add("compaction", ty, "done")
		}
	}
	return out
}

// trajWorkflow is the lane's long workflow. On Windows the sandbox's
// restricted token keeps pwsh (.NET) from loading bcrypt.dll
// (winacl.RestrictedToken, evidence DH-S-27): it dies once its thread pool
// starts, seconds in, and the cuts hold the call longer than that. There the
// workflow runs Git for Windows' bash (an msys program, run under MsysToken),
// put first on the host's PATH; the sandbox policy is unchanged.
func trajWorkflow(t *testing.T) vocab.Message {
	t.Helper()
	if runtime.GOOS != "windows" {
		return laneLongWorkflow("m1", "call_lane_wf")
	}
	for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramW6432"), `C:\Program Files`} {
		bin := filepath.Join(root, "Git", "usr", "bin")
		if _, err := os.Stat(filepath.Join(bin, "bash.exe")); root != "" && err == nil {
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			return laneToolUse("m1", "call_lane_wf", "workflow", map[string]any{
				"meta":   map[string]string{"name": "lane-long", "description": "runs until it is stopped"},
				"script": "sleep 600\n", "interpreter": "bash",
			})
		}
	}
	t.Fatal("the trajectory lane's workflow on Windows runs Git for Windows' bash (usr\\bin\\bash.exe), which is not installed")
	return vocab.Message{}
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
//     duration; once it is stopped, the record shows its duration;
//   - the other browser follows the session's trajectory through two network
//     cuts (offline while the call is made, and while it is stopped): once
//     back on, without a reload, it shows every record once, in log order;
//   - that page and a fresh one show the records `dsh session export` writes,
//     one to one: messages, requests, the call with its result's state and
//     duration, and the reply's token count.
//
// The record's start time is not drawn (no timing overview in the release),
// so that half of the running clause is not claimed here.
func TestLaneS48Trajectory(t *testing.T) {
	seed := func(t *testing.T, root, wd string) {
		if err := bench.SeedHomeTurns(t.Context(), scenario.Tree(t), root, benchSession, wd, bench.Turns); err != nil {
			t.Fatal(err)
		}
	}
	r := startLaneEdits(t, laneS48WorkInsert, laneSandboxProbe, seed, nil, trajWorkflow(t))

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

	// The peer follows the lane's session; its network is cut while the call
	// is made. Records reach it only by the tail's polling once it is back.
	if err := p.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession + "/trajectory"); err != nil {
		t.Fatalf("open the session's trajectory in the other browser: %v", err)
	}
	p.waitFor(t, "the trajectory's follower driven by htmx", `!!window.htmx && !!document.querySelector('#traj-more')?.['htmx-internal-data']`)
	if _, err := scenario.Eval[bool](p.b, `(() => { window.laneCut = {failed: 0}; document.body.addEventListener('htmx:sendError', () => window.laneCut.failed++); return true; })()`); err != nil {
		t.Fatal(err)
	}
	failed := func() int {
		t.Helper()
		n, err := scenario.Eval[float64](p.b, `window.laneCut?.failed ?? -1`)
		if err != nil || n < 0 {
			t.Fatalf("the other browser's page was replaced (%v): it must recover without a reload", err)
		}
		return int(n)
	}
	cut := func(what string) {
		t.Helper()
		if err := p.b.SetOffline(true); err != nil {
			t.Fatalf("cut the other browser's network: %v", err)
		}
		p.waitFor(t, "a poll of the trajectory to fail "+what, fmt.Sprintf(`(window.laneCut?.failed ?? 0) > %d`, failed()))
	}
	restore := func(what string, offline func()) {
		t.Helper()
		// One more failed poll: the cut spans a poll after the change.
		p.waitFor(t, "a poll of the trajectory to fail "+what, fmt.Sprintf(`(window.laneCut?.failed ?? 0) > %d`, failed()))
		offline()
		if err := p.b.SetOffline(false); err != nil {
			t.Fatalf("restore the other browser's network: %v", err)
		}
	}
	once := func(recs []trajRec) {
		t.Helper()
		last := int64(-1)
		for _, rec := range recs {
			seq, ok := int64(-1), false
			if _, n, has := strings.Cut(rec.ID, ":"); has {
				_, err := fmt.Sscan(n, &seq)
				ok = err == nil
			}
			if !ok || seq <= last {
				t.Fatalf("after the cut the other browser's records are not each once, in log order: %v", trajKeys(recs))
			}
			last = seq
		}
	}
	cut("before the prompt")

	// A running call, then stopped.
	r.open(t)
	r.send(t, "Run the long workflow.")
	node := `#transcript details.wr[data-node="workflow-run"]`
	state := `document.querySelector('` + node + `')?.dataset.state`
	r.waitFor(t, "the workflow's node past its start", `(`+state+` ?? 'starting') !== 'starting'`)
	if s, err := scenario.Eval[string](r.b, state); err != nil || s != "running" {
		t.Fatalf("the workflow is %q (%v), not running; its call's output: %q", s, err, r.cardOutput(t, "call_lane_wf"))
	}
	restore("while the call runs", func() {
		if n, err := scenario.Eval[float64](p.b, `document.querySelectorAll('#traj li.traj-rec[data-kind="tool"]').length`); err != nil || n != 0 {
			t.Fatalf("the other browser showed the call (%v, %v) while its network was cut", n, err)
		}
	})
	p.waitFor(t, "the running call on the other browser, back on the network", `!!document.querySelector('#traj li.traj-rec[data-kind="tool"][data-state="running"]')`)
	once(p.trajRecs(t))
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
	cut("before the stop")
	if err := r.b.Click(node + `[data-state="running"] form.wr-stop button`); err != nil {
		t.Fatalf("stop the workflow: %v", err)
	}
	r.waitFor(t, "the workflow's node to end cancelled", `(() => { const n = document.querySelector('`+node+`'); return !!n && n.dataset.state === 'cancelled' && !n.querySelector('form.wr-stop'); })()`)
	r.waitFor(t, "the cancelled turn to end", idle)
	restore("after the stop", func() {})
	if err := r.b.Navigate(r.proxy.URL() + "/sessions/" + laneSession + "/trajectory"); err != nil {
		t.Fatalf("reopen the session's trajectory: %v", err)
	}
	r.waitFor(t, "the workflow's call on the trajectory", `!!document.querySelector('#traj li.traj-rec[data-kind="tool"]')`)
	if ended := call(); ended.ID != running.ID || ended.State == "running" || !ended.Dur {
		t.Errorf("the stopped call's record %+v: want %s settled with its duration", ended, running.ID)
	}

	// The exported log, record by record.
	want := trajKeys(r.exported(t, laneSession))
	if got := trajKeys(r.trajRecs(t)); !slices.Equal(got, want) {
		t.Errorf("the trajectory shows\n  %s\nthe exported log holds\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	if !slices.ContainsFunc(want, func(k string) bool { return strings.HasPrefix(k, running.ID+" ") }) ||
		!slices.ContainsFunc(want, func(k string) bool { return strings.Contains(k, "usage=\"2 tokens\"") }) ||
		!slices.ContainsFunc(want, func(k string) bool { return strings.HasPrefix(k, "context:") }) {
		t.Errorf("the exported log lacks the call, the reply's tokens or a request: %v", want)
	}
	var shown []string
	ctx, cancel = context.WithTimeout(t.Context(), laneWait)
	defer cancel()
	if scenario.Poll(ctx, func() bool { shown = trajKeys(p.trajRecs(t)); return slices.Equal(shown, want) }) != nil {
		t.Errorf("after the cuts the other browser shows\n  %s\nthe exported log holds\n  %s", strings.Join(shown, "\n  "), strings.Join(want, "\n  "))
	}
	once(p.trajRecs(t))
	t.Logf("through %d failed polls the other browser shows the exported log's %d records, each once, in order", failed(), len(want))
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

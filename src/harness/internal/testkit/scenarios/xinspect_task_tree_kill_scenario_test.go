//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The parts of the timeline payloads the scenario reads.
type (
	xinspect2Task struct {
		ID     string `json:"id"`
		Parent string `json:"parent"`
		Title  string `json:"title"`
		Weight int    `json:"weight"`
		Status string `json:"status"`
	}
	xinspect2Tree struct {
		Tree struct {
			ID    string          `json:"id"`
			Tasks []xinspect2Task `json:"tasks"`
		} `json:"tree"`
	}
	xinspect2Request struct {
		Level  int    `json:"level"`
		Start  int64  `json:"start"`
		End    int64  `json:"end"`
		System string `json:"system"`
		Prompt string `json:"prompt"`
	}
	xinspect2Attempt struct {
		RequestSeq int64  `json:"request_seq"`
		Outcome    string `json:"outcome"`
	}
)

// xinspect2Entries are the entries of the default-off bundle x.timeline with the
// reports on at an interval of one minute (in nanoseconds), and a writable
// workspace. The panel needs the web host.
const (
	xinspect2Entries = `- id: sandbox.policy
  merge:
    defaultMode: workspace-write
- insert:
    - {id: timeline.tree, name: x.timeline.tree}
    - {id: timeline.reports, name: x.timeline.reports, config: {reports: true, interval: 60000000000}}
`
	xinspect2Web = `- insert:
    - {id: route, name: "llm.{route}"}
    - {id: timeline.ui, name: x.timeline.ui}
`
)

// TestTaskTreeSurvivesAKillAndReportsAreLogged is the DH-E-XINSPECT-2 scenario
// (docs/harness/areas/x-inspector-timeline.md; DH-D-XINSPECT-4,
// DH-D-XINSPECT-5; run in DH-S-58 step 58.15): a real model plans with the task
// tree, the tree survives a host kill, and a timed report is logged before it
// is sent.
//
// Given the built dsh on a scratch home and workspace, the signed-in
// claude-code route through a TLS-intercepting recording proxy, the x.timeline
// bundle with reports on and an interval of one minute, and a real browser,
// When (1) the model is asked for a task of four steps whose second one runs a
// long shell command; (2) the host is killed while that command runs and a new
// host on the same home resumes the session; (3) the work goes on past one
// minute; (4) a dsh web on the home shows the session, the model adds a task it
// leaves open, and the owner gives it top priority and asks for a pause,
// Then (1) the log holds a tree of at least four tasks, one of them active, and
// no todo_write call; (2) the history read back begins with the one before the
// kill, and its last tree is the same; (3) each timeline/report-attempt follows
// the one timeline/report-request it names, with the whole prompt in the
// request, no request has two attempts, no interval has two requests, one
// report was answered, and the proxy saw every answered request once, with the
// logged instruction and prompt, not before it was logged; (4) the panel shows
// the logged tree and the report, the owner's edits, and the log and the next
// model request hold one notice of the priority and one of the pause.
//
// Preflight: xmisc1Preflight, one tiny completion of
// service:model-route-claude-code through service:tls-proxy, and
// service:chromium; each records "fail (preflight: ...)".
// Cleanup: the hosts stop with the test and scenario.Run removes the home and
// workspace; on failure the histories, the home's database and the proxy's
// record are kept.
//
// Inputs: DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_PREFLIGHT_LAYER, a
// headless layer over {route} that registers the route (P-230), to which the
// scenario adds the x.timeline entries; and the recording proxy of DH-E-XMISC-1,
// whose record is JSON lines with the time of each request:
// DSH_SCENARIO_XMISC1_PROXY, a command over {log}; DSH_SCENARIO_XMISC1_PROXY_URL;
// DSH_SCENARIO_XMISC1_PROXY_CA, its authority's PEM file.
//
//dsh:scenario DH-E-XINSPECT-2
func TestTaskTreeSurvivesAKillAndReportsAreLogged(t *testing.T) {
	r := claudeCodeRoute
	scenario.Run(t, "DH-E-XINSPECT-2", scenario.Needs{
		Bin: true, Deadline: 60 * time.Minute,
		Env: []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_PREFLIGHT_LAYER",
			"DSH_SCENARIO_XMISC1_PROXY", "DSH_SCENARIO_XMISC1_PROXY_URL", "DSH_SCENARIO_XMISC1_PROXY_CA"},
	}, func(s *scenario.S) {
		model := r.model(t)
		log := filepath.Join(t.TempDir(), "proxy.log")
		proxy := need(t, "DSH_SCENARIO_XMISC1_PROXY_URL", "the proxy's address")
		ca := need(t, "DSH_SCENARIO_XMISC1_PROXY_CA", "the proxy authority's PEM file")
		xmiscProxyStart(t, "DSH_SCENARIO_XMISC1_PROXY", proxy, log)
		capture := newXmiscCapture(log)
		env := []string{"HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy, "NO_PROXY=127.0.0.1,localhost", "NODE_EXTRA_CA_CERTS=" + ca}
		xmisc1Preflight(t, s.Bin, model, ca, env, capture)
		c := m5Chromium(t, s)
		keepDatabase(s, s.Home)

		vars := map[string]string{"route": r.ID, "ca": ca}
		headless := expand(need(t, "DSH_SCENARIO_PREFLIGHT_LAYER", "a headless layer over {route} that registers the route"), vars)
		args := []string{"--home", s.Home, "--layer", writeLayer(t, headless), "--layer", writeLayer(t, xinspect2Entries)}
		route := &protocol.ModelRoute{Provider: r.ID, Model: model}
		sent := capture.mark(t)

		// (1) The model plans, and starts the second step.
		h1 := startSDK(t, s.Bin, env, args)
		session := h1.createIn(t, route, s.Workspace, "workspace-write")
		xmiscCleanup(t, s, session, log)
		h1.prompt(t, session, "Do this task in four steps, one after the other, and keep your task tree up to date as you go. "+
			"Step 1: write the word one to a file step1.txt. "+
			"Step 2: use the shell tool to run exactly this command and wait for it to finish: sleep 90. "+
			"Step 3: write the word three to a file step3.txt. "+
			"Step 4: list the files and say done.")
		waitUntil(t, 10*time.Minute, "a tree and a shell call running sleep 90", func() bool {
			evs := h1.history(t, session)
			return len(ofType(evs, "timeline/tree")) > 0 && xinspect2Running(t, evs) != ""
		})
		before := h1.history(t, session)
		kill(t, h1)
		keepEvents(t, "history before the kill", before)
		call := xinspect2Running(t, before)
		if call == "" {
			t.Fatal("(1) the command of step 2 had ended before the kill")
		}
		planned := xinspect2Last(t, before)
		active := 0
		for _, task := range planned.Tree.Tasks {
			if task.Status == "active" {
				active++
			}
		}
		if len(planned.Tree.Tasks) < 4 || active == 0 {
			t.Errorf("(1) the tree has %d tasks, %d active, want at least 4 with one active: %+v", len(planned.Tree.Tasks), active, planned)
		}
		t.Logf("evidence: DH-E-XINSPECT-2 (1) killed the host in shell call %s at %d events, tree %+v", call, len(before), planned)

		// (2) The next host reads the same tree from the log. It closed the
		// turn, so the call has a result now; it must not be the command's own.
		h2 := startSDK(t, s.Bin, env, args)
		resume(t, h2, session, route, true)
		opened := h2.history(t, session)
		samePrefix(t, "(2) the history after the restart", before, opened)
		if got := xinspect2Last(t, opened); !reflect.DeepEqual(got, planned) {
			t.Errorf("(2) the tree after the restart = %+v, want %+v", got, planned)
		}
		for _, o := range toolOutcomes(t, opened) {
			if o.ID == call && !o.IsError {
				t.Errorf("(2) call %s succeeded: the command had ended before the kill", call)
			}
		}

		// (3) The work goes on past one interval.
		h2.runPrompt(t, session, "The program was restarted. Read your task tree and finish the steps that are left, step 2 included.", 15*time.Minute)
		waitUntil(t, 5*time.Minute, "an answered report", func() bool {
			return len(ofType(h2.history(t, session), "timeline/report")) > 0
		})
		after := h2.history(t, session)
		keepEvents(t, "history after the reports", after)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := h2.Process.StopTree(ctx, 30*time.Second); err != nil {
			t.Fatalf("stopping the second host: %v", err)
		}
		for _, o := range toolOutcomes(t, after) {
			if o.Name == "todo_write" {
				t.Errorf("the model called todo_write (seq %d) while the task tree was on", o.Call)
			}
		}
		xinspect2Reports(t, after)
		xinspect2Witnessed(t, after, capture.since(t, sent))

		// (4) The owner sees the tree and the report, and steers.
		web := uisetWeb(t, s.Home, append([]string{"DSH_HOME=" + s.Home}, env...), s.Bin, writeLayer(t, xinspect2Entries), writeLayer(t, expand(xinspect2Web, vars)))
		c.openSession(t, c.signIn(t, web.link), session)
		xinspect2Panel(t, c, "(4) the panel after the restart", xinspect2Last(t, after))
		reports := ofType(after, "timeline/report")
		var report struct {
			Body string `json:"body"`
		}
		decode(t, reports[len(reports)-1], &report)
		line, _, _ := strings.Cut(strings.TrimSpace(report.Body), "\n")
		xinspect2Click(t, c, `#sp-timeline .tl-reports-link`)
		c.awaitTrue(t, time.Minute, "(4) the panel shows the report", `[...document.querySelectorAll('#timeline-reports .tl-report')].some(e => e.textContent.includes(`+xinspect2JS(strings.TrimSpace(line))+`))`)

		xinspect2Turn(t, s, c, session, "Add one more task named Write the word five to the task tree, with the status pending. Do not start it. Then stop.")
		var task string
		c.awaitTrue(t, time.Minute, "(4) the panel shows the new open task", `document.querySelector('#sp-timeline .tl-task[data-status=pending]')`)
		c.eval(t, `document.querySelector('#sp-timeline .tl-task[data-status=pending]').dataset.task`, &task)
		at := `#sp-timeline .tl-task[data-task=` + xinspect2JS(task) + `]`
		edited := len(storedHistory(t, s, s.Home, session))
		sent = capture.mark(t)
		xinspect2Click(t, c, at+` .tl-priority button[value=top]`)
		c.awaitTrue(t, time.Minute, "(4) the panel shows the top priority", `document.querySelector(`+xinspect2JS(at+`[data-priority=top]`)+`)`)
		xinspect2Click(t, c, at+` .tl-steer button[value=pause]`)
		c.awaitTrue(t, time.Minute, "(4) the panel shows the pause request", `document.querySelector('#sp-timeline .tl-notes li[data-kind=pause]')`)
		last := xinspect2Turn(t, s, c, session, "Say in one sentence what I asked you to do with the last task.")
		keepEvents(t, "history after the steering", last)
		xinspect2Panel(t, c, "(4) the panel after the steering", xinspect2Last(t, last))
		for _, notice := range []string{"The person gave top priority to task", "The person asks you to pause task"} {
			logged := 0
			for _, e := range ofType(last[edited:], "user/message") {
				logged += strings.Count(string(e.Data), notice)
			}
			if logged != 1 {
				t.Errorf("(4) the log holds the notice %q %d times, want once", notice, logged)
			}
			if n := xinspect2Told(capture.since(t, sent), notice); n != 1 {
				t.Errorf("(4) the next model request with the notice %q holds it %d times, want once", notice, n)
			}
		}
		t.Logf("evidence: DH-E-XINSPECT-2 (4) task %q was given top priority and asked to pause in the panel; proxy record %s", task, log)
	})
}

// xinspect2Running is the call id of a shell call of evs that runs sleep 90 and
// has no result yet, "" when there is none.
func xinspect2Running(t *testing.T, evs []protocol.Event) (id string) {
	t.Helper()
	for _, e := range ofType(evs, "tool/call", "tool/result") {
		var p struct {
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}
		decode(t, e, &p)
		if e.Type == "tool/result" {
			if p.CallID == id {
				id = ""
			}
			continue
		}
		var in struct {
			Command string `json:"command"`
		}
		if (p.Name == "bash" || p.Name == "pwsh") && json.Unmarshal([]byte(p.Arguments), &in) == nil && strings.Contains(in.Command, "sleep 90") {
			id = p.CallID
		}
	}
	return id
}

// xinspect2Turn prompts the open session and returns its history once a turn
// that began after the prompt has ended.
func xinspect2Turn(t *testing.T, s *scenario.S, c *chromium, sid, text string) (evs []protocol.Event) {
	t.Helper()
	from := len(storedHistory(t, s, s.Home, sid))
	c.prompt(t, text)
	waitUntil(t, 10*time.Minute, "the end of the turn asked "+text, func() bool {
		evs = storedHistory(t, s, s.Home, sid)
		asked := slices.IndexFunc(evs[from:], func(e protocol.Event) bool {
			return e.Type == "user/message" && strings.Contains(string(e.Data), text)
		})
		return asked >= 0 && len(ofType(evs[from+asked:], "turn/end")) > 0
	})
	return evs
}

// xinspect2Panel requires the open page's section to show the tasks of want with
// their states, and the strip to be drawn.
func xinspect2Panel(t *testing.T, c *chromium, what string, want xinspect2Tree) {
	t.Helper()
	var tasks []string
	for _, task := range want.Tree.Tasks {
		tasks = append(tasks, task.ID+" "+task.Status+" "+task.Title)
	}
	slices.Sort(tasks)
	b, err := json.Marshal(tasks)
	if err != nil {
		t.Fatal(err)
	}
	tree := `#sp-timeline .tl-tree[data-tree=` + xinspect2JS(want.Tree.ID) + `] .tl-task`
	c.awaitTrue(t, time.Minute, what, `document.querySelector('#timeline-strip:not([hidden]) .tl-title') && (want => { `+
		`const got = [...document.querySelectorAll(`+xinspect2JS(tree)+`)].map(e => e.dataset.task + ' ' + e.dataset.status + ' ' + e.querySelector('.tl-title').textContent); `+
		`return got.length === want.length && want.every(w => got.includes(w)); })(`+string(b)+`)`)
}

// xinspect2Click clicks the element of selector, which may be scrolled out of view.
func xinspect2Click(t *testing.T, c *chromium, selector string) {
	t.Helper()
	c.awaitTrue(t, time.Minute, "a control to press", `(e => { if (!e) return false; e.click(); return true; })(document.querySelector(`+xinspect2JS(selector)+`))`)
}

// xinspect2JS is s as a JavaScript, and a CSS, string literal.
func xinspect2JS(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// xinspect2Holds reports whether a string of the proxied body holds text.
func xinspect2Holds(q proxyRequest, text string) bool {
	return slices.ContainsFunc(xmiscStrings(q.Body), func(s string) bool { return strings.Contains(s, strings.TrimSpace(text)) })
}

// xinspect2Witnessed checks the reports against the proxy's record, which the
// host does not write: an answered request was sent once and a settled one at
// most once, with the logged instruction and prompt, and no earlier than the
// second its event was logged in.
func xinspect2Witnessed(t *testing.T, evs []protocol.Event, qs []proxyRequest) {
	t.Helper()
	outcome := map[int64]string{}
	for _, e := range ofType(evs, "timeline/report-attempt") {
		a := xinspect2Decode[xinspect2Attempt](t, e)
		outcome[a.RequestSeq] = a.Outcome
	}
	instruction, reports := "", 0
	for _, e := range ofType(evs, "timeline/report-request") {
		q := xinspect2Decode[xinspect2Request](t, e)
		instruction = q.System
		logged, err := time.Parse(time.RFC3339Nano, e.Time)
		if err != nil {
			t.Fatalf("the time of event %d: %v", e.Seq, err)
		}
		n := 0
		for _, sent := range qs {
			if !xinspect2Holds(sent, q.System) || !xinspect2Holds(sent, q.Prompt) {
				continue
			}
			n++
			if sent.At.Before(logged.Truncate(time.Second)) {
				t.Errorf("(3) request %d was sent at %s, before it was logged at %s", e.Seq, sent.At, logged)
			}
		}
		if n > 1 || n == 0 && outcome[e.Seq] == "ok" {
			t.Errorf("(3) the proxy saw request %d (%s) %d times, want once", e.Seq, outcome[e.Seq], n)
		}
		reports += n
	}
	seen := 0
	for _, sent := range qs {
		if instruction != "" && xinspect2Holds(sent, instruction) {
			seen++
		}
	}
	if seen != reports {
		t.Errorf("(3) the proxy saw %d report calls, of which %d are a logged request's", seen, reports)
	}
	t.Logf("evidence: DH-E-XINSPECT-2 (3) the proxy saw %d report calls", seen)
}

// xinspect2Told is how often the first request of qs that holds notice holds it.
func xinspect2Told(qs []proxyRequest, notice string) int {
	for _, q := range qs {
		if n := strings.Count(strings.Join(xmiscStrings(q.Body), "\n"), notice); n > 0 {
			return n
		}
	}
	return 0
}

// xinspect2Last is the last tree written in evs.
func xinspect2Last(t *testing.T, evs []protocol.Event) xinspect2Tree {
	t.Helper()
	trees := ofType(evs, "timeline/tree")
	if len(trees) == 0 {
		t.Fatal("the log holds no timeline/tree record")
	}
	return xinspect2Decode[xinspect2Tree](t, trees[len(trees)-1])
}

func xinspect2Decode[T any](t *testing.T, e protocol.Event) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(e.Data, &v); err != nil {
		t.Fatalf("%s at %d: %v", e.Type, e.Seq, err)
	}
	return v
}

// xinspect2Reports checks that every report call is in the log before it was
// settled, once, and that no interval was requested twice: a window ends later
// than the last one asked for, and starts no earlier than the last one answered
// ends (a failed or interrupted window is covered by the next report).
func xinspect2Reports(t *testing.T, evs []protocol.Event) {
	t.Helper()
	open := map[int64]xinspect2Request{}
	asked, saved := map[int]int64{}, map[int]int64{}
	requests, answered := 0, 0
	for _, e := range ofType(evs, "timeline/report-request", "timeline/report-attempt") {
		if e.Type == "timeline/report-request" {
			q := xinspect2Decode[xinspect2Request](t, e)
			if q.System == "" || q.Prompt == "" {
				t.Errorf("(3) the request at %d does not hold its whole prompt: %+v", e.Seq, q)
			}
			if q.End <= asked[q.Level] || q.Start < saved[q.Level] {
				t.Errorf("(3) the request at %d reports level %d from %d to %d again: asked to %d, answered to %d", e.Seq, q.Level, q.Start, q.End, asked[q.Level], saved[q.Level])
			}
			requests++
			asked[q.Level], open[e.Seq] = q.End, q
			continue
		}
		a := xinspect2Decode[xinspect2Attempt](t, e)
		q, ok := open[a.RequestSeq]
		if !ok {
			t.Errorf("(3) the attempt at %d names request %d, which is not logged before it or already has its attempt", e.Seq, a.RequestSeq)
		}
		delete(open, a.RequestSeq)
		if a.Outcome == "ok" {
			answered++
			saved[q.Level] = q.End
		}
	}
	if answered == 0 {
		t.Error("(3) no report was answered")
	}
	t.Logf("evidence: DH-E-XINSPECT-2 (3) %d report requests, %d answered, %d still open", requests, answered, len(open))
}

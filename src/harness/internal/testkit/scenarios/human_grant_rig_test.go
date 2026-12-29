//go:build scenario

package scenarios

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// This file is the unmarked helper of DH-E-HUMAN-1 and DH-E-HUMAN-7: the marked
// scenarios are authored ahead of the stages they require, so they import only
// what acceptance.BoundaryImport allows and reach the browser and the scenario
// driver through grantRig here, as host_browser_test.go does for the DH-S-21
// browser scenarios. The rig itself reaches the browser through the scenario
// kit and the answer classifier through the built dsh-scenario-driver
// (human2-classify), so it imports no internal package either.

// grantRig is the shared setup of DH-E-HUMAN-1 and DH-E-HUMAN-7: one web host on
// a fresh home with the signed-in claude-code route, a workspace with sibling
// directories S and O, and two tabs A and B of one Chromium on its session.
type grantRig struct {
	route           clientRoute
	bin, home       string
	args            []string
	s, o            string
	prompt, logT    string
	bound           time.Duration
	drive           *chromium
	host            *dshHost
	origin, session string
	tabA, tabB      *scenario.Browser
	driver          string   // the built dsh-scenario-driver
	lang            string   // the language the classifier reads answers in
	sent            int      // prompts sent from tab A
	last            string   // the path the last prompt named
	prompted        []string // every path a prompt named, each once
	denied          []string // paths whose writes were denied, rechecked at the end
}

func newGrantRig(t *testing.T, promptVar string) *grantRig {
	t.Helper()
	return newGrantRigOn(t, claudeCodeRoute, promptVar)
}

// newGrantRigOn is newGrantRig on route r with the layer texts extra stacked
// over DSH_SCENARIO_HUMAN6_LAYER (DH-E-SUBAGENT-3 mounts the subagent tool).
func newGrantRigOn(t *testing.T, r clientRoute, promptVar string, extra ...string) *grantRig {
	t.Helper()
	layerT := need(t, "DSH_SCENARIO_HUMAN6_LAYER", "a web layer over {route} and {model} that makes that client route a new session's route")
	prompt := need(t, promptVar, "a prompt over {path} that makes the model write one file at {path}")
	logT := need(t, "DSH_SCENARIO_HUMAN2_LOG", "a command that prints {session}'s decisions and grants (human2-log)")
	bound, err := time.ParseDuration(need(t, "DSH_SCENARIO_HUMAN6_BOUND", "the bound for each wait, a Go duration"))
	if err != nil {
		t.Fatalf("DSH_SCENARIO_HUMAN6_BOUND: %v", err)
	}
	dir := t.TempDir()
	g := &grantRig{route: r, bin: dshBinary(t), home: filepath.Join(dir, "home"), prompt: prompt, logT: logT, bound: bound,
		s: filepath.Join(dir, "S"), o: filepath.Join(dir, "O")}
	ws := filepath.Join(dir, "W")
	for _, d := range []string{ws, g.s, g.o} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	layer := expand(layerT, map[string]string{"route": r.ID, "model": r.model(t)})
	g.args = []string{"--home", g.home, "--layer", writeLayer(t, layer)}
	for _, x := range extra {
		g.args = append(g.args, "--layer", writeLayer(t, x))
	}
	g.args = append(g.args, "--layer", writeLayer(t, s19NoOpen), "web")
	g.driver = launcher.Build(t, filepath.Join(repositoryRoot(t), "src", "harness"),
		"./internal/testkit/scenariodriver/cmd/dsh-scenario-driver", "testhook", "e2e")
	if g.lang = g.classify(t, http.StatusNoContent, "").Lang; g.lang == "" {
		t.Fatal("human2-classify names no answer language")
	}
	g.drive = newChromium(t)
	g.host = startDshOnTerminal(t, nil, g.bin, g.args...)
	g.origin = g.drive.signIn(t, g.host.waitFor(t, bound, "readiness with a launch token", human6Link))
	// Named on the page's create form: the host wires no default-model service.
	g.session = g.drive.newSessionOn(t, g.origin, ws, r.ID, r.model(t))
	g.tabA = g.drive.active(t)
	g.tabB = g.drive.tab(t)
	g.open(t, g.tabB)
	// Registered after the host and browser start, so it runs before their
	// cleanups stop them.
	t.Cleanup(func() { g.recheckDenied(t) })
	return g
}

// evidence logs the evidence line that names the real route and model id the
// run used (M3-C-6).
func (r clientRoute) evidence(t *testing.T) {
	t.Helper()
	t.Logf("evidence: real-model route %s model %s", r.ID, r.model(t))
}

// open loads the session's page in tab b.
func (g *grantRig) open(t *testing.T, b *scenario.Browser) {
	t.Helper()
	if err := b.Navigate(g.origin + "/sessions/" + g.session); err != nil {
		t.Fatalf("opening session %s: %v", g.session, err)
	}
	if err := b.WaitVisible("#composer-text"); err != nil {
		t.Fatalf("session %s shows no composer: %v", g.session, err)
	}
}

// pageTurn is one turn tab A's transcript shows: its number and, once it has
// ended, its end reason.
type pageTurn struct {
	Turn   string `json:"turn"`
	Reason string `json:"reason"`
}

// settle waits until tab A's transcript shows at least as many turns as the rig
// has prompted and every one of them has ended. With a real model the turn of
// the last prompt is usually still running after its approval is answered (the
// model reacts to the allow or approval/rejected and may retry the write or try
// another tool), so a prompt sent before then races a busy session, and asked
// could match a retry of that turn instead of the new call. The transcript draws
// a turn's end reason on its node as the end arrives; the composer's waiting
// line is drawn on a page load only, so it is no witness here.
func (g *grantRig) settle(t *testing.T) {
	t.Helper()
	var turns []pageTurn
	var running []string
	ctx, cancel := context.WithTimeout(t.Context(), g.bound)
	defer cancel()
	if scenario.Poll(ctx, func() bool {
		evalIn(t, g.tabA, chromiumTurns, &turns)
		running = running[:0]
		for _, x := range turns {
			if x.Reason == "" {
				running = append(running, x.Turn)
			}
		}
		return len(turns) >= g.sent && len(running) == 0
	}) != nil {
		t.Fatalf("the turn of the prompt for %s did not end within %s: tab A shows %d turns for %d prompts, still running %v",
			g.last, g.bound, len(turns), g.sent, running)
	}
}

// write waits for the previous turn to end, then prompts, in tab A's composer,
// a write of the file name in dir and returns its path.
func (g *grantRig) write(t *testing.T, dir, name string) string {
	t.Helper()
	g.settle(t)
	path := filepath.Join(dir, name)
	// A denied path the scenario writes again must have stayed absent until
	// now, with every earlier turn ended; from here its new write decides.
	kept := g.denied[:0:0]
	for _, p := range g.denied {
		if p != path {
			kept = append(kept, p)
		} else if _, err := os.Stat(path); err == nil {
			t.Errorf("%s was written before its next prompt, want it absent (its write was denied)", path)
		}
	}
	g.denied = kept
	tcWait(t, g.tabA, "composer ready to type in", tcComposerReady)
	if err := g.tabA.SendKeys("#composer-text", expand(g.prompt, map[string]string{"path": path})); err != nil {
		t.Fatalf("typing the prompt: %v", err)
	}
	if err := g.tabA.Click("#composer-send"); err != nil {
		t.Fatalf("sending the prompt: %v", err)
	}
	g.sent++
	g.last = path
	if !slices.Contains(g.prompted, path) {
		g.prompted = append(g.prompted, path)
	}
	return path
}

// pageApproval is one approval of a session page (ui/interaction): its
// interaction id, the call it gates, its state and outcome, its sandbox mode,
// the asking agent and, for a subagent's approval, the root it is listed via,
// its text and its form's action.
type pageApproval struct {
	ID      string `json:"id"`
	Call    string `json:"call"`
	State   string `json:"state"`
	Outcome string `json:"outcome"`
	Mode    string `json:"mode"`
	Agent   string `json:"agent"`
	Via     string `json:"via"`
	Text    string `json:"text"`
	Action  string `json:"action"`
}

// pageToolCard is one tool card of a session page (ui/toolcard).
type pageToolCard struct {
	Call     string `json:"call"`
	State    string `json:"state"`
	Decision string `json:"decision"`
	Code     string `json:"code"`
	Text     string `json:"text"`
}

func evalIn(t *testing.T, b *scenario.Browser, expr string, out any) {
	t.Helper()
	raw, err := scenario.Eval[json.RawMessage](b, expr)
	if err == nil {
		err = json.Unmarshal(raw, out)
	}
	if err != nil {
		t.Fatalf("evaluating in the page: %v", err)
	}
}

func (g *grantRig) approvals(t *testing.T, b *scenario.Browser) []pageApproval {
	t.Helper()
	var out []pageApproval
	evalIn(t, b, chromiumApprovals, &out)
	return out
}

func (g *grantRig) toolCards(t *testing.T, b *scenario.Browser) []pageToolCard {
	t.Helper()
	var out []pageToolCard
	evalIn(t, b, chromiumToolCards, &out)
	return out
}

// asked waits until tab b shows a pending approval naming path's file.
func (g *grantRig) asked(t *testing.T, b *scenario.Browser, path string) pageApproval {
	t.Helper()
	var got pageApproval
	ctx, cancel := context.WithTimeout(t.Context(), g.bound)
	defer cancel()
	if scenario.Poll(ctx, func() bool {
		for _, a := range g.approvals(t, b) {
			if a.State == "pending" && strings.Contains(a.Text, filepath.Base(path)) {
				got = a
				return true
			}
		}
		return false
	}) != nil {
		// Name what the model did instead: its tool cards and turns.
		var turns []pageTurn
		evalIn(t, g.tabA, chromiumTurns, &turns)
		t.Fatalf("no pending approval for %s within %s; tab A's turns %+v, tool cards %+v",
			filepath.Base(path), g.bound, turns, g.toolCards(t, g.tabA))
	}
	got.Call, _, _ = strings.Cut(strings.TrimSpace(got.Call), " ")
	return got
}

// decide submits outcome on approval a's card in tab b and requires a 2xx.
func (g *grantRig) decide(t *testing.T, b *scenario.Browser, a pageApproval, outcome string) {
	t.Helper()
	from := len(b.Evidence().Requests)
	var action string
	evalIn(t, b, fmt.Sprintf(chromiumDecide, jsString(a.ID), jsString(outcome)), &action)
	if action == "" {
		t.Fatalf("approval %s shows no form with %s", a.ID, outcome)
	}
	var status int
	waitUntil(t, g.bound, "the "+outcome+" answer's response", func() bool {
		for _, r := range b.Evidence().Requests[from:] {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL, action) && r.Status != 0 {
				status = int(r.Status)
				return true
			}
		}
		return false
	})
	if status/100 != 2 {
		// Repeat the post raw to name the host's reason; the card is still
		// pending after a refused answer.
		var res struct {
			Status int    `json:"status"`
			Body   string `json:"body"`
		}
		evalIn(t, b, fmt.Sprintf(chromiumPostRaw, jsString(a.Action), jsString(g.lang), jsString("outcome="+outcome)), &res)
		t.Fatalf("answering %s on %s answered %d (a raw repeat answered %d: %s)", outcome, a.ID, status, res.Status, res.Body)
	}
}

// again posts outcome to approval a's form action from tab b, as a second
// submission of a card that tab still shows, and reads the host's answer as
// the driver's human2-classify does: a settled interaction's 409 names no
// problem code, only its localized detail, so the request asks for the
// classifier's language and it maps that detail to interaction/settled.
func (g *grantRig) again(t *testing.T, b *scenario.Browser, a pageApproval, outcome string) grantAnswer {
	t.Helper()
	var res struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
	}
	evalIn(t, b, fmt.Sprintf(chromiumPostRaw, jsString(a.Action), jsString(g.lang), jsString("outcome="+outcome)), &res)
	return g.classify(t, res.Status, res.Body)
}

// grantAnswer is what human2-classify prints: the answer's status, the
// interaction code a refusal stands for ("" for none), its detail, and the
// language the classifier reads details in.
type grantAnswer struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Lang   string `json:"lang"`
}

// Accepted reports whether the host took the answer.
func (a grantAnswer) Accepted() bool { return a.Status >= 200 && a.Status < 300 }

// classify runs the built driver's human2-classify on the host's answer status
// and body.
func (g *grantRig) classify(t *testing.T, status int, body string) grantAnswer {
	t.Helper()
	path := filepath.Join(t.TempDir(), "answer")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := launcher.Run(t, g.bound, launcher.Program{Argv: []string{g.driver, "human2-classify", "--status", strconv.Itoa(status), "--body-file", path}})
	if err != nil {
		t.Fatalf("human2-classify: %v; stderr %s", err, h.Stderr.String())
	}
	if code := h.Process.ExitCode(); code != 0 {
		t.Fatalf("human2-classify exited %d: %s", code, h.Stderr.String())
	}
	var a grantAnswer
	if err := json.Unmarshal([]byte(h.Stdout.String()), &a); err != nil {
		t.Fatalf("human2-classify printed %q: %v", h.Stdout.String(), err)
	}
	return a
}

// card waits until tab A shows call's tool card with all of state, decision
// and code. approval/decided settles the card's state and decision before
// tool/result brings the code, so a wait for the state alone can return a card
// whose code has not arrived; on timeout the last card seen is named.
func (g *grantRig) card(t *testing.T, call, state, decision, code string) pageToolCard {
	t.Helper()
	var got pageToolCard
	seen := false
	ctx, cancel := context.WithTimeout(t.Context(), g.bound)
	defer cancel()
	if scenario.Poll(ctx, func() bool {
		for _, c := range g.toolCards(t, g.tabA) {
			if c.Call == call {
				got, seen = c, true
			}
		}
		return seen && got.State == state && got.Decision == decision && got.Code == code
	}) != nil {
		t.Fatalf("no tool card %s %s/%s/%s within %s (last seen %+v, seen %v)", call, state, decision, code, g.bound, got, seen)
	}
	return got
}

// lands waits until path exists.
func (g *grantRig) lands(t *testing.T, path string) {
	t.Helper()
	waitUntil(t, g.bound, "the write of "+path, func() bool {
		_, err := os.Stat(path)
		return err == nil
	})
}

// absent waits for the denied call's turn to end, then requires that path was
// not written. A refused real model may retry the write or reach the file by
// another tool later in the same turn, so a stat taken as the deny answer
// returns would pass vacuously. The path is also kept in g.denied, which the
// rig checks again when the scenario ends, so a write landing after any later
// turn is caught too.
func (g *grantRig) absent(t *testing.T, path string) {
	t.Helper()
	g.settle(t)
	g.denied = append(g.denied, path)
	if _, err := os.Stat(path); err == nil {
		t.Errorf("%s was written after its write was denied, want it absent", path)
	}
}

// recheckDenied, in a cleanup, requires every denied path still absent; it
// needs no host, so it runs after finish and after the hosts stop.
func (g *grantRig) recheckDenied(t *testing.T) {
	t.Helper()
	if len(g.denied) == 0 {
		return
	}
	for _, path := range g.denied {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s was written by the end of the scenario, want it absent (its write was denied)", path)
		}
	}
}

// finish ends a scenario while its host still runs: a scenario's last step
// only requires its write to ask, so that turn waits on the approval; finish
// denies it so the turn can end (its file joins the ones that must stay
// absent), then waits for every turn to end, so a denied write the model
// retried has had its chance to land before recheckDenied looks. It is called
// from the scenario body, not a cleanup: restart registers the new host's stop
// after recheckDenied, so cleanups would run against a stopped host.
func (g *grantRig) finish(t *testing.T) {
	t.Helper()
	for _, a := range g.approvals(t, g.tabA) {
		if a.State == "pending" {
			var res struct {
				Status int    `json:"status"`
				Body   string `json:"body"`
			}
			evalIn(t, g.tabA, fmt.Sprintf(chromiumPostRaw, jsString(a.Action), jsString(g.lang), jsString("outcome=denied")), &res)
			if res.Status/100 != 2 {
				t.Fatalf("denying the pending approval %s answered %d: %s", a.ID, res.Status, res.Body)
			}
			// The card names the base name of the file its call writes; every
			// prompt names a distinct base name, so it identifies the path.
			var path string
			for _, p := range g.prompted {
				if strings.Contains(a.Text, filepath.Base(p)) {
					path = p
					break
				}
			}
			if path == "" {
				t.Errorf("the denied approval %s names none of the prompted paths %v: %q", a.ID, g.prompted, a.Text)
				continue
			}
			if !slices.Contains(g.denied, path) {
				g.denied = append(g.denied, path)
			}
		}
	}
	g.settle(t)
}

// byGrant prompts a write of name in dir and requires it to run by grant with
// no approval rendered in either tab.
func (g *grantRig) byGrant(t *testing.T, dir, name, grant string) {
	t.Helper()
	before := [2]int{len(g.approvals(t, g.tabA)), len(g.approvals(t, g.tabB))}
	path := g.write(t, dir, name)
	g.lands(t, path)
	var call string
	waitUntil(t, g.bound, "the tool card of the write by grant", func() bool {
		for _, c := range g.toolCards(t, g.tabA) {
			if strings.Contains(c.Text, name) {
				call = c.Call
				return true
			}
		}
		return false
	})
	card := g.card(t, call, "finished", "allowed-by-grant", "")
	if d := g.decision(t, card.Call); d.Outcome != "allowed-by-grant" || d.Grant != grant {
		t.Errorf("the write of %s was decided %+v, want allowed-by-grant by %s", name, d, grant)
	}
	for i, b := range []*scenario.Browser{g.tabA, g.tabB} {
		if n := len(g.approvals(t, b)); n != before[i] {
			t.Errorf("tab %c shows %d approvals after the write by grant, want %d (no prompt)", 'A'+i, n, before[i])
		}
	}
}

// strips waits until both tabs' live grant strips list exactly ids.
func (g *grantRig) strips(t *testing.T, ids ...string) {
	t.Helper()
	for i, b := range []*scenario.Browser{g.tabA, g.tabB} {
		var got []string
		waitUntil(t, g.bound, fmt.Sprintf("tab %c's grant strip listing %v", 'A'+i, ids), func() bool {
			evalIn(t, b, chromiumStrip, &got)
			return strings.Join(got, ",") == strings.Join(ids, ",")
		})
	}
}

// pageGrant is one grant the session's grants panel (GET /sessions/{sid}/grants) lists.
type pageGrant struct {
	ID      string `json:"id"`
	Subject struct {
		Kind string `json:"kind"`
		Path string `json:"path"`
	} `json:"subject"`
}

// over reports whether grant x is over directory dir (the same directory
// however either path spells it: the temporary root may be a short name).
func (x pageGrant) over(dir string) bool {
	a, err := os.Stat(x.Subject.Path)
	if err != nil {
		return false
	}
	b, err := os.Stat(dir)
	return err == nil && os.SameFile(a, b)
}

func (g *grantRig) grants(t *testing.T, b *scenario.Browser) []pageGrant {
	t.Helper()
	var out []pageGrant
	evalIn(t, b, fmt.Sprintf(chromiumGrants, jsString("/sessions/"+g.session+"/grants")), &out)
	return out
}

// revoke clicks grant id's revoke button in tab b and requires a 204.
func (g *grantRig) revoke(t *testing.T, b *scenario.Browser, id string) {
	t.Helper()
	from := len(b.Evidence().Requests)
	var clicked bool
	evalIn(t, b, fmt.Sprintf(chromiumRevoke, jsString(id)), &clicked)
	if !clicked {
		t.Fatalf("the grant strip shows no revoke button for %s", id)
	}
	var status int
	waitUntil(t, g.bound, "the revoke's response", func() bool {
		for _, r := range b.Evidence().Requests[from:] {
			if r.Method == http.MethodDelete && strings.HasSuffix(r.URL, "/grants/"+id) && r.Status != 0 {
				status = int(r.Status)
				return true
			}
		}
		return false
	})
	if status != http.StatusNoContent {
		t.Fatalf("revoking %s answered %d, want 204", id, status)
	}
}

// human2Facts is what the human2-log hook prints.
type human2Facts struct {
	Decisions []struct {
		Call, Outcome, Channel, Principal, Grant, Detail string
	} `json:"decisions"`
	Created []struct{ ID, Principal, Channel string }         `json:"grantsCreated"`
	Ended   []struct{ ID, Principal, Channel, Reason string } `json:"grantsEnded"`
}

func (g *grantRig) log(t *testing.T) human2Facts {
	t.Helper()
	line := expand(g.logT, map[string]string{"home": g.home, "session": g.session})
	var f human2Facts
	if err := json.Unmarshal([]byte(mustShell(t, line)), &f); err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	return f
}

// decision waits for call's approval/decided in the log.
func (g *grantRig) decision(t *testing.T, call string) (d struct{ Call, Outcome, Channel, Principal, Grant, Detail string }) {
	t.Helper()
	waitUntil(t, g.bound, "the decision of "+call+" in the log", func() bool {
		for _, x := range g.log(t).Decisions {
			if x.Call == call {
				d = x
				return true
			}
		}
		return false
	})
	return d
}

// restart waits for the last prompt's turn to end, stops the host with grace
// (0 kills it), starts it on the same home,
// signs in again and reopens the session in tabs A and B, the session resuming
// on the next prompt.
func (g *grantRig) restart(t *testing.T, grace time.Duration) {
	t.Helper()
	g.settle(t)
	ctx, cancel := context.WithTimeout(context.Background(), g.bound)
	defer cancel()
	if err := g.host.Process.StopTree(ctx, grace); err != nil {
		t.Fatalf("stopping the host: %v", err)
	}
	g.host = startDshOnTerminal(t, nil, g.bin, g.args...)
	g.origin = g.drive.signIn(t, g.host.waitFor(t, g.bound, "readiness after the restart", human6Link))
	g.tabA = g.drive.active(t)
	g.open(t, g.tabA)
	g.tabB = g.drive.tab(t)
	g.open(t, g.tabB)
}

// chromiumApprovals lists the page's approvals (sections .ia that are not
// question cards).
const chromiumApprovals = `Array.from(document.querySelectorAll('section.ia:not(.ia-question)')).map((s) => {
  const fact = (n) => ((s.querySelector('dd[data-fact="' + n + '"]') || {}).textContent || '').trim();
  const f = s.querySelector('form');
  return { id: s.dataset.iid, state: s.dataset.state, outcome: s.dataset.outcome || '', call: fact('call'), mode: fact('mode'),
    agent: fact('agent'), via: fact('via'), text: s.textContent, action: f ? f.getAttribute('action') : '' };
})`

// chromiumPostRaw posts the form body %[3]s to %[1]s from the page with its
// token, asking for JSON in language %[2]s, and resolves to {status, body}: the
// raw answer scenariodriver.ClassifyHuman2Answer reads.
const chromiumPostRaw = `fetch(%[1]s, { method: 'POST', headers: { 'X-DSH-Token': ` + chromiumToken + `,
  'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json', 'Accept-Language': %[2]s },
  body: %[3]s }).then(async (r) => ({ status: r.status, body: await r.text() }))`

// chromiumDecide submits outcome %[2]s on approval %[1]s's card, resolving to
// the form's action, or "" when the card shows no such button.
const chromiumDecide = `((iid, outcome) => {
  const s = document.querySelector('section.ia[data-iid="' + CSS.escape(iid) + '"]');
  const f = s && s.querySelector('form');
  const b = f && f.querySelector('button[name=outcome][value="' + CSS.escape(outcome) + '"]');
  if (!b) return '';
  // Click as a person does: htmx posts the outcome of the button it saw
  // clicked or focused, not the submit event's submitter, so requestSubmit(b)
  // would post the autofocused default (or no outcome at all).
  b.click();
  return f.getAttribute('action');
})(%[1]s, %[2]s)`

// chromiumToolCards lists the page's tool cards.
const chromiumToolCards = `Array.from(document.querySelectorAll('div.tc')).map((d) => ({ call: d.dataset.call, state: d.dataset.state,
  decision: d.dataset.decision || '', code: ((d.querySelector('.tc-code code') || {}).textContent || '').trim(), text: d.textContent }))`

// chromiumTurns lists the turns tab A's transcript shows, one per turn number,
// each with its end reason or "" while it runs.
const chromiumTurns = `(() => { const m = new Map();
  document.querySelectorAll('#transcript .t-turn').forEach((n) => { const k = n.dataset.turn; m.set(k, (m.get(k) || '') || n.dataset.reason || ''); });
  return Array.from(m, ([turn, reason]) => ({ turn, reason })); })()`

// chromiumStrip lists the grant ids the page's grant strip shows.
const chromiumStrip = `Array.from(document.querySelectorAll('#grants li[data-grant]')).map((l) => l.dataset.grant)`

// chromiumGrants fetches the grants panel %s as JSON.
const chromiumGrants = `fetch(%s, { headers: { 'X-DSH-Token': ` + chromiumToken + `, 'Accept': 'application/json' } }).then((r) => r.json())`

// chromiumRevoke clicks grant %s's revoke button, resolving to whether one exists.
const chromiumRevoke = `((id) => { const b = document.getElementById('grant-' + id + '-revoke'); if (!b) return false; b.click(); return true; })(%s)`

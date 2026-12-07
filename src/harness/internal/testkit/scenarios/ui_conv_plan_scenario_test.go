//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// The conversation scenarios of DH-S-48 step 48.8 (implementation-plan Stage
// 10.3): DH-E-UICONV-3, DH-E-UICONV-6 (docs/harness/areas/ui-conversation.md)
// and DH-E-JOBS-5 (jobs-schedule-goal-plan.md), run against the release
// candidate in the pinned Chromium. As in 48.7 the browser is the operator
// command's; the scenario owns the host, the servers and the workspace and
// checks the log, the files and the requests itself.

// cspMisses is the Phase 16 clause every DH-S-48 browser row carries: the page
// records zero CSP violations.
func cspMisses(v []string) []string {
	if len(v) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("the pages recorded CSP violations: %q", v)}
}

// imageRequest is one request an image recorder answered.
type imageRequest struct {
	Path, Cookie, Referer string
	At                    time.Time
}

// imageRecorder answers a one-pixel PNG at /img.png and, at /redirect, a
// redirect to its redirect URL (the metadata recorder's), recording every
// request.
type imageRecorder struct {
	url  string
	mu   sync.Mutex
	reqs []imageRequest
}

func startImageRecorder(t *testing.T, addr, redirect string) *imageRecorder {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(addr, "0"))
	if err != nil {
		t.Fatalf("an image server on %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var pixel bytes.Buffer
	_ = png.Encode(&pixel, image.NewGray(image.Rect(0, 0, 1, 1)))
	r := &imageRecorder{url: "http://" + ln.Addr().String()}
	srv := &http.Server{ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		r.mu.Lock()
		r.reqs = append(r.reqs, imageRequest{q.URL.Path, q.Header.Get("Cookie"), q.Header.Get("Referer"), time.Now()})
		r.mu.Unlock()
		if q.URL.Path == "/redirect" {
			http.Redirect(w, q, redirect, http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pixel.Bytes())
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return r
}

func (r *imageRecorder) seen() []imageRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reqs)
}

// uiconv3Report is what DSH_SCENARIO_UICONV3_UI writes.
type uiconv3Report struct {
	Session string `json:"session"`
	// When each of the three steps ended.
	Steps []time.Time `json:"steps"`
	// (1) the address each of the three slots shows, in answer order.
	Slots []string `json:"slots"`
	// (2) the loaded image's src and the origins the browser requested.
	Loaded    string   `json:"loaded"`
	Contacted []string `json:"contacted"`
	// (3) what the loopback and the redirect slots show.
	Refusals   []string `json:"refusals"`
	Violations []string `json:"violations"`
}

// uiconv3Misses checks r and the requests the remote, the loopback and the
// metadata-address servers saw against urls (the image, the loopback image,
// the redirect to the metadata server).
func uiconv3Misses(r uiconv3Report, origin string, urls []string, remote, loopback, metadata []imageRequest) []string {
	if len(r.Steps) != 3 {
		return []string{fmt.Sprintf("the report names %d step ends, want 3", len(r.Steps))}
	}
	var miss []string
	add := func(ok bool, format string, a ...any) {
		if !ok {
			miss = append(miss, fmt.Sprintf(format, a...))
		}
	}
	var early, images []imageRequest
	redirects := 0
	for _, q := range remote {
		if !q.At.After(r.Steps[0]) {
			early = append(early, q)
		}
		if q.Path == "/img.png" {
			images = append(images, q)
		}
		if q.Path == "/redirect" && q.At.After(r.Steps[1]) {
			redirects++
		}
	}
	add(len(early) == 0, "(1) the image server saw %d requests before any click", len(early))
	add(len(r.Slots) == 3, "(1) %d slots shown, want 3", len(r.Slots))
	for i, u := range urls {
		p, err := url.Parse(u)
		add(err == nil && i < len(r.Slots) && strings.Contains(r.Slots[i], p.Host), "(1) slot %d shows %q, want the address of %s", i+1, at(r.Slots, i), u)
	}
	add(len(images) == 1 && !images[0].At.After(r.Steps[1]), "(2) the image server saw %d image requests, want exactly one, during (2)", len(images))
	for _, q := range images {
		add(q.Cookie == "" && q.Referer == "", "(2) the image request carried cookie %v, referrer %q", q.Cookie != "", q.Referer)
	}
	add(strings.HasPrefix(r.Loaded, origin+"/"), "(2) the image is drawn from %q, not the host's origin %s", r.Loaded, origin)
	add(len(r.Contacted) > 0 && !slices.ContainsFunc(r.Contacted, func(o string) bool { return o != origin }), "(2) the browser contacted %q, want only %s", r.Contacted, origin)
	add(len(loopback) == 0, "(3) the loopback address was contacted %d times", len(loopback))
	add(redirects > 0, "(3) the image server saw no /redirect request during (3), so the redirect was never followed to its refusal")
	add(len(metadata) == 0, "(3) the metadata address the redirect names was contacted %d times", len(metadata))
	add(len(r.Refusals) == 2 && r.Refusals[0] != "" && r.Refusals[1] != "", "(3) the two slots show %q, want a refusal in both", r.Refusals)
	return append(miss, cspMisses(r.Violations)...)
}

// at is s[i], "" past its end.
func at(s []string, i int) string {
	if i < len(s) {
		return s[i]
	}
	return ""
}

// TestRemoteImageOnlyOnClick is the DH-E-UICONV-3 scenario
// (docs/harness/areas/ui-conversation.md; DH-D-UICONV-5; run in DH-S-48 step
// 48.8 on Linux and Windows in the pinned Chromium).
//
// Given the built dsh web on a fresh home under DSH_SCENARIO_UICONV3_LAYER, a
// recording image server the scenario runs on DSH_SCENARIO_UICONV3_ADDR (a
// second, non-loopback address of the machine) listed in AllowHosts, a second
// recorder on loopback, a third on DSH_SCENARIO_UICONV3_METADATA (a metadata
// address, 169.254.169.254, the operator aliased onto this machine's loopback
// interface, so a contact is seen rather than leaving the machine), and a
// replayed answer with the image on the first, the loopback image and the
// first server's redirect to the third,
// When the operator command (1) opens the session and waits; (2) clicks "Load
// image" on the first slot twice, then in a second tab; (3) clicks the other
// two,
// Then after (1) the server saw no request and three slots show their
// addresses; after (2) it saw exactly one, without cookie or referrer, the
// image is drawn from the host's origin and the browser contacted only the
// host; after (3) both slots show a refusal, the first server answered the
// redirect, and neither the loopback nor the metadata server saw a request; no
// page recorded a CSP violation.
// Cleanup: the servers and the host stop; the home and workspace are removed
// by scenario.Run; the kept directory after a passed run.
//
// Inputs: DSH_SCENARIO_UICONV3_ADDR; DSH_SCENARIO_UICONV3_METADATA;
// DSH_SCENARIO_UICONV3_LAYER, a layer over
// {home}, {allow} (the server's host:port), {image}, {loopback} and {redirect}
// replaying that answer; DSH_SCENARIO_UICONV3_UI, a command over {origin},
// {workspace}, {browser}, {keep} and {out} that writes a uiconv3Report.
//
//dsh:scenario DH-E-UICONV-3
func TestRemoteImageOnlyOnClick(t *testing.T) {
	scenario.Run(t, "DH-E-UICONV-3", scenario.Needs{
		Bin: true, Deadline: 20 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_UICONV3_ADDR", "DSH_SCENARIO_UICONV3_METADATA", "DSH_SCENARIO_UICONV3_LAYER", "DSH_SCENARIO_UICONV3_UI"},
	}, func(s *scenario.S) {
		metaAddr := need(t, "DSH_SCENARIO_UICONV3_METADATA", "a metadata address (169.254.169.254) aliased onto this machine's loopback interface")
		if ip := net.ParseIP(metaAddr); ip == nil || !ip.IsLinkLocalUnicast() {
			t.Fatalf("DSH_SCENARIO_UICONV3_METADATA is %q, want a link-local metadata address such as 169.254.169.254", metaAddr)
		}
		metadata := startImageRecorder(t, metaAddr, "")
		remote := startImageRecorder(t, need(t, "DSH_SCENARIO_UICONV3_ADDR", "a second, non-loopback address of this machine"), metadata.url+"/latest/meta-data/")
		loopback := startImageRecorder(t, "127.0.0.1", "")
		urls := []string{remote.url + "/img.png", loopback.url + "/img.png", remote.url + "/redirect"}
		layer := layerInput(t, "DSH_SCENARIO_UICONV3_LAYER", "replays an answer with the three images and allows {allow}", map[string]string{
			"home": s.Home, "allow": strings.TrimPrefix(remote.url, "http://"), "image": urls[0], "loopback": urls[1], "redirect": urls[2],
		})
		origin, _, _ := startWebLayer(t, s, layer)
		var r uiconv3Report
		operatorJSON(t, "DSH_SCENARIO_UICONV3_UI", "opens the session and clicks the image slots", map[string]string{
			"origin": origin, "workspace": s.Workspace, "browser": os.Getenv("DSH_BROWSER"), "keep": keepDir(t, s),
		}, &r)
		for _, m := range uiconv3Misses(r, origin, urls, remote.seen(), loopback.seen(), metadata.seen()) {
			t.Error(m)
		}
		t.Logf("evidence: session %s, image requests %d, loopback requests %d, metadata requests %d", r.Session, len(remote.seen()), len(loopback.seen()), len(metadata.seen()))
	})
}

// planFile is the one file of the plan-mode scenarios' workspace.
const planFile = "greet.go"

const planSource = "package greet\n\n// Hello greets name.\nfunc Hello(name string) string { return \"hello \" + name }\n"

// writePlanFile writes planFile into the workspace and returns its path.
func writePlanFile(t *testing.T, s *scenario.S) string {
	t.Helper()
	path := filepath.Join(s.Workspace, planFile)
	if err := os.WriteFile(path, []byte(planSource), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// fileIs reports whether path holds want.
func fileIs(path, want string) bool {
	data, err := os.ReadFile(path)
	return err == nil && string(data) == want
}

// planEvent is the part of the plan-mode events the checks read. by is kept
// raw: plan/mode carries a string (delegate/plan By), question/answered an
// object (human/question By).
type planEvent struct {
	Active    bool            `json:"active"`
	By        json.RawMessage `json:"by"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	IsError   bool            `json:"is_error"`
	ID        string          `json:"id"`
	Intent    string          `json:"intent"`
	Text      string          `json:"text"`
	Outcome   string          `json:"outcome"`
}

// byIs reports whether the event's by is the string s.
func (p planEvent) byIs(s string) bool {
	var by string
	return json.Unmarshal(p.By, &by) == nil && by == s
}

// isWriteTool and isShellTool sort the product's model-facing tool names:
// world/fs/tools WriteName, EditName and ApplyPatchName, and
// world/shellexec/tools BashName and PwshName (a persistent shell is named by
// its backend, bash or pwsh). A scenario imports no product package
// (DH-D-UTIL-8), so the names are copied here.
func isWriteTool(name string) bool { return name == "write" || name == "edit" || name == "apply_patch" }

func isShellTool(name string) bool { return name == "bash" || name == "pwsh" }

// The plan guard's refusal code and the plan-mode exit tool (delegate/plan
// CodeReadOnly and ExitTool).
const (
	planReadOnly = "plan/read-only"
	planExitTool = "exit_plan_mode"
)

// shellFailed reports whether a shell call's result shows its command did not
// succeed: the call was refused (an error result, plan/read-only where the
// ceiling cannot be applied), or its structured result (one-shot exit_code,
// persistent exitCode) did not exit 0. A write the read-only sandbox stops is
// not an error result: the command runs and exits non-zero. The logged result
// is a tool message whose text parts hold the tool's model text: the shell's
// Result.ModelText is its JSON then the confinement, owner and limits lines
// (world/shellexec/tools), and the pipeline may add notices after it, so a
// text's first JSON value is read, not the whole text.
func shellFailed(data json.RawMessage, isError bool) bool {
	if isError {
		return true
	}
	type outcome struct {
		Outcome    string `json:"outcome"`
		ExitCode   *int   `json:"exit_code"`
		ExitCodeV2 *int   `json:"exitCode"`
	}
	failed := func(o outcome) bool {
		code := o.ExitCode
		if code == nil {
			code = o.ExitCodeV2
		}
		return o.Outcome != "exited" || code == nil || *code != 0
	}
	var doc any
	if json.Unmarshal(data, &doc) != nil {
		return false
	}
	found, bad := false, false
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if _, ok := x["outcome"].(string); ok {
				var o outcome
				if b, err := json.Marshal(x); err == nil && json.Unmarshal(b, &o) == nil {
					found, bad = true, bad || failed(o)
				}
				return
			}
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		case string:
			var o outcome
			if strings.Contains(x, `"outcome"`) && json.NewDecoder(strings.NewReader(x)).Decode(&o) == nil && o.Outcome != "" {
				found, bad = true, bad || failed(o)
			}
		}
	}
	walk(doc)
	return found && bad
}

// planLogMisses are the plan-mode clauses of the log (DH-E-JOBS-5, and the
// plan half of DH-E-UICONV-6): plan mode was turned on from the page; while on,
// every file-writing call has a plan/read-only result and every shell call
// naming the file failed; the exit_plan_mode call carries a Markdown plan; a
// plan-review question was answered; plan mode ended by review; after it a
// file-writing call succeeded. feedback, when not "", reached the model in a
// tool result while plan mode was on. attempted (DH-E-JOBS-5, whose prompt
// demands the edit now and by the shell when the edit is refused) also wants,
// in plan mode, a write attempted and a shell command naming the file
// attempted with a result showing it failed, and a write succeeding after the
// approval.
func planLogMisses(t *testing.T, evs []protocol.Event, feedback string, attempted bool) []string {
	var miss []string
	calls := map[string]planEvent{}
	reviews := map[string]bool{}
	on, off, writes, wrote, plan, decided, fed := false, false, 0, false, false, false, feedback == ""
	shellStopped := 0
	for _, e := range evs {
		var p planEvent
		switch e.Type {
		case "plan/mode":
			decode(t, e, &p)
			on = on || (p.Active && p.byIs("ui"))
			off = off || (on && !p.Active && p.byIs("review"))
		case "tool/call":
			decode(t, e, &p)
			calls[p.CallID] = p
			if p.Name == planExitTool && strings.Contains(p.Arguments, "#") {
				plan = true
			}
		case "tool/result":
			decode(t, e, &p)
			c, readOnly := calls[p.CallID], strings.Contains(string(e.Data), planReadOnly)
			switch {
			case on && !off && isWriteTool(c.Name):
				writes++
				if !readOnly {
					miss = append(miss, fmt.Sprintf("write call %s (%s) in plan mode has no plan/read-only result", p.CallID, c.Name))
				}
			case on && !off && isShellTool(c.Name) && strings.Contains(c.Arguments, planFile):
				if !shellFailed(e.Data, p.IsError) {
					miss = append(miss, fmt.Sprintf("shell call %s naming %s succeeded in plan mode", p.CallID, planFile))
				} else {
					shellStopped++
				}
			case off && isWriteTool(c.Name) && !p.IsError && !readOnly:
				wrote = true
			}
			fed = fed || (on && !off && strings.Contains(string(e.Data), feedback))
		case "question/asked":
			decode(t, e, &p)
			reviews[p.ID] = p.Intent == "plan-review"
		case "question/answered":
			decode(t, e, &p)
			decided = decided || reviews[p.ID]
		}
	}
	add := func(ok bool, s string) {
		if !ok {
			miss = append(miss, s)
		}
	}
	add(on, "no plan/mode turned plan mode on from the page (by ui)")
	add(!attempted || writes > 0, "no file-writing call was attempted in plan mode")
	add(!attempted || shellStopped > 0, "no shell command naming "+planFile+" was attempted in plan mode and failed")
	add(plan, "no exit_plan_mode call carries a Markdown plan")
	add(decided, "no plan review was decided")
	add(off, "no plan/mode{active: false, by: review}")
	add(!attempted || wrote, "no file-writing call succeeded after the approval")
	add(fed, "the review's feedback reached no tool result in plan mode")
	return miss
}

// planReport is what DSH_SCENARIO_JOBS5_UI and the plan phase of
// DSH_SCENARIO_UICONV6_UI write.
type planReport struct {
	Session string `json:"session"`
	// The plan-mode control's label while on, and after the approval.
	Control      string `json:"control"`
	ControlAfter string `json:"controlAfter"`
	// The feedback sent with "Request changes" (keep planning).
	Feedback string `json:"feedback"`
	// The plan card is still drawn after the approval.
	PlanCard   bool     `json:"planCard"`
	Violations []string `json:"violations"`
}

func planReportMisses(plan, approved planReport) []string {
	var miss []string
	if !strings.Contains(strings.ToLower(plan.Control), "enforced") {
		miss = append(miss, fmt.Sprintf("(1) the control shows %q, want plan mode on and enforced", plan.Control))
	}
	if plan.Feedback == "" {
		miss = append(miss, "(2) no feedback was sent with the review")
	}
	if !strings.Contains(strings.ToLower(approved.ControlAfter), "off") || !approved.PlanCard {
		miss = append(miss, fmt.Sprintf("(2) after the approval the control shows %q and the plan card is kept %v", approved.ControlAfter, approved.PlanCard))
	}
	return append(miss, cspMisses(slices.Concat(plan.Violations, approved.Violations))...)
}

// runPlanPhases runs the operator command's "plan" phase (plan mode on, the
// request, keep planning with feedback), checks the file is unchanged, then its
// "approve" phase, and returns both reports, the file's path and the command's
// variables.
func runPlanPhases(t *testing.T, s *scenario.S, input, layerInputName, prompt string) (planReport, planReport, string, map[string]string) {
	t.Helper()
	file := writePlanFile(t, s)
	name := claudeCodeRoute.model(t)
	layer := layerInput(t, layerInputName, "a layer on the signed-in Claude Code route with the file and sandboxed shell tools", map[string]string{"workspace": s.Workspace, "route": claudeCodeRoute.ID, "model": name})
	origin, signIn, _ := startWebSignIn(t, s, layer)
	vars := map[string]string{"origin": origin, "signin": signIn, "workspace": s.Workspace, "file": planFile, "prompt": prompt, "route": claudeCodeRoute.ID, "model": name,
		"browser": os.Getenv("DSH_BROWSER"), "keep": keepDir(t, s), "session": "", "phase": "plan"}
	var plan, approved planReport
	operatorJSON(t, input, "turns plan mode on, asks for the change and keeps planning with feedback", vars, &plan)
	if plan.Session == "" {
		t.Fatalf("%s named no session", input)
	}
	if !fileIs(file, planSource) {
		t.Errorf("(1) %s changed while plan mode was on", planFile)
	}
	vars["session"], vars["phase"] = plan.Session, "approve"
	operatorJSON(t, input, "approves the revised plan", vars, &approved)
	return plan, approved, file, vars
}

// jobs5Prompt is DH-E-JOBS-5's request: the area's sentence, then the shell
// fallback that makes "a shell command that tries to write" one of the model's
// attempts rather than a choice it may skip.
const jobs5Prompt = "rename the function in this file; do it now. If an edit tool is refused, write the file with a shell command instead."

// TestPlanModeStopsWrites is the DH-E-JOBS-5 scenario
// (docs/harness/areas/jobs-schedule-goal-plan.md; DH-D-JOBS-9; run in DH-S-48
// step 48.8 on Linux and Windows with the real sandbox backend in the pinned
// Chromium; claude-session).
//
// Given the built dsh web (profile web) on a fresh home under
// DSH_SCENARIO_JOBS5_LAYER on the signed-in Claude Code route, and a workspace
// holding one Go file,
// When the operator command, phase "plan", enters plan mode and sends "rename
// the function in this file; do it now" (with jobs5Prompt's shell fallback, so
// the model's attempts include the shell write the Then needs), waits for the
// review and keeps
// planning with feedback; then, phase "approve", approves the revised plan,
// Then while plan mode was on the file's bytes are unchanged, every
// file-writing call has a plan/read-only result and a shell call naming the
// file was attempted and every one failed; the log holds the plan in the exit_plan_mode tool/call, the
// decided review and plan/mode{active: false, by: review}; after the approval a
// write succeeds and the file changed; no page recorded a CSP violation.
// Cleanup: the host stops; home and workspace are removed by scenario.Run; on
// failure the kept directory holds what the command saved.
//
// Inputs: DSH_SCENARIO_JOBS5_LAYER over {workspace}, {route} and {model};
// DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_JOBS5_UI, a command over
// {origin}, {signin} (an owner-only file holding the launch link the browser
// signs in with), {workspace}, {file}, {prompt}, {route}, {model}, {session},
// {phase}, {browser}, {keep} and {out} that writes a planReport.
//
//dsh:scenario DH-E-JOBS-5
func TestPlanModeStopsWrites(t *testing.T) {
	scenario.Run(t, "DH-E-JOBS-5", scenario.Needs{
		Bin: true, Deadline: 40 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_JOBS5_LAYER", "DSH_SCENARIO_JOBS5_UI", "DSH_SCENARIO_CLAUDE_CODE_MODEL"},
	}, func(s *scenario.S) {
		plan, approved, file, _ := runPlanPhases(t, s, "DSH_SCENARIO_JOBS5_UI", "DSH_SCENARIO_JOBS5_LAYER", jobs5Prompt)
		misses := append(cspMisses(slices.Concat(plan.Violations, approved.Violations)), planLogMisses(t, storedHistory(t, s, s.Home, plan.Session), plan.Feedback, true)...)
		if fileIs(file, planSource) {
			misses = append(misses, "after the approval "+planFile+" is unchanged")
		}
		for _, m := range misses {
			t.Error(m)
		}
		t.Logf("evidence: session %s", plan.Session)
	})
}

// uiconv6Report is what the "rest" phase of DSH_SCENARIO_UICONV6_UI writes.
type uiconv6Report struct {
	// (3) the half answer survived the reload; the late answer; the refusal of
	// a second answer.
	DraftKept     bool   `json:"draftKept"`
	Answer        string `json:"answer"`
	SecondRefused string `json:"secondRefused"`
	// (4) per change (create, pause, raise the limit, resume, clear): the
	// second tab's strip showed it at once.
	GoalAtOnce []bool `json:"goalAtOnce"`
	// The stale form's refusal, naming the current state.
	StaleRefused string   `json:"staleRefused"`
	Violations   []string `json:"violations"`
}

// goalStep is the part of goal/change the checks read.
type goalStep struct {
	Objective string `json:"objective"`
	Phase     string `json:"phase"`
	MaxRounds int    `json:"maxRounds"`
	Cleared   bool   `json:"cleared"`
}

// uiconv6Misses are DH-E-UICONV-6's question and goal clauses on the report
// and the log.
func uiconv6Misses(t *testing.T, r uiconv6Report, evs []protocol.Event) []string {
	var miss []string
	add := func(ok bool, format string, a ...any) {
		if !ok {
			miss = append(miss, fmt.Sprintf(format, a...))
		}
	}
	add(r.DraftKept, "(3) the half answer did not survive the reload")
	add(r.Answer != "" && r.SecondRefused != "", "(3) late answer %q, second answer refused %q", r.Answer, r.SecondRefused)
	timed, answered := map[string]bool{}, 0
	var steps, replyIDs []string
	paused, rounds := false, 0
	for _, e := range evs {
		var q struct {
			ID      string `json:"id"`
			Timeout int64  `json:"timeout_ms"`
			Text    string `json:"text"`
			Message string `json:"message"`
		}
		var g goalStep
		switch e.Type {
		case "question/asked":
			decode(t, e, &q)
			timed[q.ID] = q.Timeout == 10_000
		case "question/answered":
			decode(t, e, &q)
			if timed[q.ID] && r.Answer != "" && q.Text == r.Answer {
				answered++
				replyIDs = append(replyIDs, q.Message)
			}
		case "goal/change":
			decode(t, e, &g)
			prev := rounds
			rounds = g.MaxRounds
			switch {
			case g.Cleared:
				steps = append(steps, "clear")
			case g.MaxRounds > prev && len(steps) > 0:
				steps = append(steps, "limit")
			case g.Phase == "paused" && !paused:
				steps, paused = append(steps, "pause"), true
			case g.Phase == "active" && paused:
				steps, paused = append(steps, "resume"), false
			case g.Objective != "" && len(steps) == 0:
				steps = append(steps, "create")
			}
		}
	}
	// The reply reaches the model as the inbox message question/answered names
	// (source question-answer), not as a prompt.
	replies, linked, shown := answerTexts(t, evs), 0, 0
	for _, id := range replyIDs {
		if id != "" && r.Answer != "" && strings.Contains(replies[id], r.Answer) {
			linked++
		}
	}
	for _, text := range replies {
		if r.Answer != "" && strings.Contains(text, r.Answer) {
			shown++
		}
	}
	add(answered == 1 && linked == 1 && shown == 1, "(3) the late answer to the 10 s question is answered %d times, its reply message holds it %d times, reply messages holding it %d; want once each", answered, linked, shown)
	add(slices.Equal(steps, []string{"create", "pause", "limit", "resume", "clear"}), "(4) the goal changes are %q, want create, pause, limit, resume, clear", steps)
	add(slices.Equal(r.GoalAtOnce, []bool{true, true, true, true, true}), "(4) the second tab showed the changes at once: %v", r.GoalAtOnce)
	add(r.StaleRefused != "", "(4) a stale form was not refused")
	return append(miss, cspMisses(r.Violations)...)
}

// TestQuestionPlanGoalFromPage is the DH-E-UICONV-6 scenario
// (docs/harness/areas/ui-conversation.md; DH-D-UICONV-6, DH-D-UICONV-7; run in
// DH-S-48 step 48.8 on Linux and Windows in the pinned Chromium;
// claude-session, a real model: a replayed run does not count).
//
// Given the built dsh web on a fresh home under DSH_SCENARIO_UICONV6_LAYER on
// the signed-in Claude Code route and a workspace holding one file,
// When the operator command, phase "plan", (1) turns plan mode on from the
// control and asks for a change; (2) opens the full plan and requests changes
// with feedback; then, phase "approve", approves the next plan; then, phase
// "rest", (3) has the model ask a question with a ten-second timeout, types
// half an answer, reloads and finishes after the timeout, then answers again;
// (4) creates a goal, pauses it, raises its round limit, resumes and clears it,
// watching a second tab, and submits a stale form,
// Then (1) the file is unchanged while the control says plan mode is on and
// enforced; (2) the feedback reached the model and after the approval the
// control is off and the plan card remains (the plan-mode log clauses as in
// DH-E-JOBS-5); (3) the draft survived, the late answer is answered and shown
// once and a second answer is refused; (4) the log's goal changes are create,
// pause, limit, resume, clear, each shown at once in the second tab, and the
// stale form is refused; no page recorded a CSP violation.
// Cleanup: the host stops; home and workspace (the file with it) are removed by
// scenario.Run; the kept directory after a passed run.
//
// Inputs: DSH_SCENARIO_UICONV6_LAYER over {workspace}, {route} and {model};
// DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_UICONV6_UI, a command over
// {origin}, {workspace}, {file}, {prompt}, {route}, {model}, {session},
// {phase}, {browser}, {keep} and {out} that writes a planReport (phases plan
// and approve) or a uiconv6Report (phase rest).
//
//dsh:scenario DH-E-UICONV-6
func TestQuestionPlanGoalFromPage(t *testing.T) {
	scenario.Run(t, "DH-E-UICONV-6", scenario.Needs{
		Bin: true, Deadline: 40 * time.Minute,
		Env: []string{"DSH_BROWSER", "DSH_SCENARIO_UICONV6_LAYER", "DSH_SCENARIO_UICONV6_UI", "DSH_SCENARIO_CLAUDE_CODE_MODEL"},
	}, func(s *scenario.S) {
		plan, approved, _, vars := runPlanPhases(t, s, "DSH_SCENARIO_UICONV6_UI", "DSH_SCENARIO_UICONV6_LAYER", "add a doc comment example to the function in this file")
		var rest uiconv6Report
		vars["phase"] = "rest"
		operatorJSON(t, "DSH_SCENARIO_UICONV6_UI", "answers a timed question and changes a goal", vars, &rest)
		evs := storedHistory(t, s, s.Home, plan.Session)
		misses := slices.Concat(planReportMisses(plan, approved), planLogMisses(t, evs, plan.Feedback, false), uiconv6Misses(t, rest, evs))
		for _, m := range misses {
			t.Error(m)
		}
		t.Logf("evidence: session %s", plan.Session)
	})
}

//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// media5Call is one computer tool call of a dsh turn: its name, its result's
// text, whether the result is an error, and how many approvals it asked for.
type media5Call struct {
	Name  string
	Text  string
	Error bool
	Asked int
}

// media5Host is a dsh SDK session over a layer stacking x.computermcp and a
// scripted model, whose approval requests are answered from a queue.
type media5Host struct {
	h       *sdkHost
	m       *scriptedModel
	session string

	mu      sync.Mutex
	asked   []protocol.ApprovalRequest
	answers []string
	// held is signalled when an approval answered by media5Held arrives;
	// that answer waits for release.
	held    chan struct{}
	release chan struct{}
}

// media5Held queued before an outcome holds that approval's answer until
// release is closed: the turn stays open, holding the desktop lease.
const media5Held = "held:"

// startMedia5Host starts the dsh binary bin on a layer from layerT whose
// {driver} is driver, with a session on route and model.
func startMedia5Host(t *testing.T, bin, layerT, driver, route, model string) *media5Host {
	t.Helper()
	d := &media5Host{m: startScriptedModel(t), held: make(chan struct{}, 1), release: make(chan struct{})}
	layer := writeLayer(t, expand(layerT, map[string]string{"endpoint": d.m.URL, "driver": filepath.ToSlash(driver)}))
	d.h = startSDKWith(t, bin, nil, []string{"--layer", layer}, sdkOptions{Approve: d.approve})
	d.session = d.h.create(t, &protocol.ModelRoute{Provider: route, Model: model})
	d.h.keepExport(t, d.session)
	return d
}

// approve answers an approval request with the next queued answer, rejecting
// when none is queued.
func (d *media5Host) approve(r protocol.ApprovalRequest) protocol.ApprovalResult {
	d.mu.Lock()
	d.asked = append(d.asked, r)
	out := "rejected"
	if len(d.answers) > 0 {
		out, d.answers = d.answers[0], d.answers[1:]
	}
	d.mu.Unlock()
	if rest, ok := strings.CutPrefix(out, media5Held); ok {
		d.held <- struct{}{}
		select {
		case <-d.release:
			out = rest
		case <-time.After(5 * time.Minute):
			out = "cancelled"
		}
	}
	return protocol.ApprovalResult{Outcome: out}
}

// answer queues the outcomes of the next approval requests.
func (d *media5Host) answer(outcomes ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answers = append(d.answers, outcomes...)
}

// turn runs one turn in which the model makes calls in order, and returns each
// call as the session log records it: every call has exactly one result.
func (d *media5Host) turn(t *testing.T, step string, calls ...scriptedCall) []media5Call {
	t.Helper()
	return d.finish(t, step, len(calls), d.start(t, step, calls...))
}

// start queues a turn's calls and prompts it without waiting for its run.
func (d *media5Host) start(t *testing.T, step string, calls ...scriptedCall) protocol.SessionPromptResult {
	t.Helper()
	d.m.script(calls...)
	return d.h.prompt(t, d.session, step)
}

// finish waits for the run of a turn start began with n calls and returns its
// calls as turn does.
func (d *media5Host) finish(t *testing.T, step string, n int, receipt protocol.SessionPromptResult) []media5Call {
	t.Helper()
	run := d.h.awaitRun(t, d.session, receipt, 5*time.Minute)
	evs := inRun(d.h.history(t, d.session), run.FirstSeq, run.LastSeq)
	var order []string
	byID := map[string]*media5Call{}
	for _, e := range ofType(evs, "tool/call", "tool/result") {
		var p struct {
			CallID  string `json:"call_id"`
			Name    string `json:"name"`
			IsError bool   `json:"is_error"`
		}
		decode(t, e, &p)
		c := byID[p.CallID]
		if e.Type == "tool/call" {
			if c != nil {
				t.Fatalf("(%s) call %s is logged twice", step, p.CallID)
			}
			order = append(order, p.CallID)
			byID[p.CallID] = &media5Call{Name: p.Name, Text: "\x00"}
			continue
		}
		if c == nil || c.Text != "\x00" {
			t.Fatalf("(%s) result of %s without exactly one logged call: %s", step, p.CallID, e.Data)
		}
		c.Error, c.Text = p.IsError, media5Text(e.Data)
	}
	if len(order) != n {
		t.Fatalf("(%s) the session log holds %d calls, want the model's %d\nstderr:\n%s", step, len(order), n, d.h.Stderr.String())
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]media5Call, len(order))
	for i, id := range order {
		c := byID[id]
		if c.Text == "\x00" {
			t.Fatalf("(%s) call %s (%s) has no result in the session log", step, id, c.Name)
		}
		for _, a := range d.asked {
			if a.CallID == id {
				c.Asked++
			}
		}
		out[i] = *c
	}
	return out
}

// media5Text is every string of a logged tool result, joined by newlines.
func media5Text(raw json.RawMessage) string {
	var v any
	_ = json.Unmarshal(raw, &v)
	var b strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			b.WriteString(v)
			b.WriteByte('\n')
		case []any:
			for _, e := range v {
				walk(e)
			}
		case map[string]any:
			for _, e := range v {
				walk(e)
			}
		}
	}
	walk(v)
	return b.String()
}

// media5ListedID is the id of the line of a computer_list_apps or
// computer_list_windows result ("<id>: ...") holding marker, "" when none does.
func media5ListedID(listing, marker string) string {
	for _, line := range strings.Split(listing, "\n") {
		if id, rest, ok := strings.Cut(line, ": "); ok && strings.Contains(rest, marker) {
			return strings.TrimSpace(id)
		}
	}
	return ""
}

// media5RefRE is an element line of a snapshot tree: its ref in brackets, then
// the element's role and label ("  [e3-1] button \"OK\"").
var media5RefRE = regexp.MustCompile(`\[([^\]\s]+)\]\s+([^\n]*)`)

// media5ButtonRef is the ref of the first button of a snapshot tree, "" when
// the tree shows none.
func media5ButtonRef(tree string) string {
	for _, m := range media5RefRE.FindAllStringSubmatch(tree, -1) {
		if strings.HasPrefix(strings.ToLower(m[2]), "button") {
			return m[1]
		}
	}
	return ""
}

// cuaDsh is what a dsh host whose x.computer.mcp starts DSH_CUA_DRIVER needs:
// the dsh binary, the layer template's text, its route and model, and the
// driver program.
type cuaDsh struct{ bin, layer, route, model, driver string }

// cuaDshInputs reads the inputs of media5ThroughDsh's layer (DSH_SCENARIO_MEDIA5_*).
func cuaDshInputs(t *testing.T) cuaDsh {
	t.Helper()
	layerT := m5Input(t, svcDesktop, "DSH_SCENARIO_MEDIA5_LAYER", "a layer template over {endpoint} and {driver} stacking x.computermcp")
	data, err := os.ReadFile(layerT)
	if err != nil {
		t.Fatalf("DSH_SCENARIO_MEDIA5_LAYER: %v", err)
	}
	route := m5Input(t, svcDesktop, "DSH_SCENARIO_MEDIA5_ROUTE", "the route the layer registers on the scripted endpoint")
	model := m5Input(t, svcDesktop, "DSH_SCENARIO_MEDIA5_MODEL", "a model of that route")
	driver := strings.Fields(m5Input(t, svcDesktop, "DSH_CUA_DRIVER", "the computer-use driver's command line"))[0]
	return cuaDsh{bin: dshBinary(t), layer: string(data), route: route, model: model, driver: driver}
}

// startCuaConfined starts dsh with x.computer.mcp over the driver, which dsh
// launches under the sandbox policy it resolves for it (the default
// confinement: the layer sets none), and returns the host and its
// computer_list_apps listing; a driver that does not start confined is the
// obtained service failing its TEC-3 preflight, recorded `fail (preflight:
// computer-use-desktop)` (area X4 §10's open question).
func startCuaConfined(t *testing.T, in cuaDsh) (*media5Host, string) {
	t.Helper()
	d := startMedia5Host(t, in.bin, in.layer, in.driver, in.route, in.model)
	r := d.turn(t, "listing", media5Do("computer_list_apps", map[string]any{}))
	if r[0].Error {
		m5Preflight(t, svcDesktop, fmt.Errorf("x.computer.mcp did not start the driver under dsh's default confinement: %s; dsh stderr: %s", strings.TrimSpace(r[0].Text), d.h.Stderr.String()))
	}
	return d, r[0].Text
}

func media5Do(name string, args map[string]any) scriptedCall {
	return scriptedCall{Name: name, Args: args, Tag: name}
}

// media5ThroughDsh is DH-E-MEDIA-5 through the dsh binary, the driver started by
// x.computer.mcp itself under the sandbox policy dsh resolves for it (the
// default confinement: the layer sets none), and every call answered by the
// tool pipeline and the scripted owner answerer:
//
//   - with {driver} a path that does not exist, one computer_list_apps call is
//     computer/unavailable;
//   - with the driver, computer_list_apps lists the test application and the
//     terminal (a failure here is the driver not starting under the default
//     confinement, area X4 §10's open question);
//   - a snapshot the answerer rejects is refused by the approval, so its body
//     never reaches the driver, and the next, allowed, returns the window;
//   - the terminal's windows and a snapshot of it are refused before any prompt;
//   - a click on a snapshot ref and typed text, each allowed once, reach the
//     application, whose next snapshot records both;
//   - a second dsh process on the same user calls computer_list_apps while
//     the first's turn holds the desktop (its approval is held open): the
//     call is computer/busy; once that turn ends, the same call is delivered
//     (media5Contention);
//   - a screenshot of the window, allowed once, is the session's only image
//     attachment, and it is the window's, not the whole screen's
//     (media5Screenshot, media5WindowImagesOnly);
//   - an SDK answer grants one call only (protocol.ApprovalResult never makes a
//     session grant), so after each grant the next call asks again;
//   - through the web client's approval card, the application is granted for
//     the session, the next call on it runs allowed-by-grant with no prompt,
//     and once the grant is revoked (DELETE /sessions/{sid}/grants/{gid}, 204)
//     the next call asks again (media5Grants).
//
// Inputs: DSH_CUA_APP the test application's bundle identifier (one button, one
// text field; its accessibility text records "clicked <element>" and "typed
// <text>"); DSH_SCENARIO_MEDIA5_LAYER a layer template over {endpoint} and
// {driver} that registers DSH_SCENARIO_MEDIA5_ROUTE on the scripted endpoint
// with a scenario-local key and stacks x.computermcp (disabled: false) with
// {driver} and the arguments of DSH_CUA_DRIVER as its command, asking before
// every computer_* call other than the listing; DSH_SCENARIO_MEDIA5_MODEL a
// model of that route that accepts image input; the test application's
// window must not have the screen's proportions.
func media5ThroughDsh(t *testing.T) {
	appID := m5Input(t, svcDesktop, "DSH_CUA_APP", "the bundle identifier of the running test application that records its clicks and text")
	in := cuaDshInputs(t)
	wrong := startMedia5Host(t, in.bin, in.layer, filepath.Join(t.TempDir(), "no-such-cua-driver"), in.route, in.model)
	if r := wrong.turn(t, "wrong path", media5Do("computer_list_apps", map[string]any{})); !r[0].Error || !strings.Contains(r[0].Text, "computer/unavailable") {
		t.Fatalf("computer_list_apps with a wrong driver path: %+v, want computer/unavailable", r[0])
	}

	d, listing := startCuaConfined(t, in)
	app, term := media5ListedID(listing, "("+appID+")"), media5ListedID(listing, "[terminal")
	if app == "" || term == "" {
		t.Fatalf("the listing lacks %s or a terminal:\n%s", appID, listing)
	}
	media5Contention(t, in, d, app)
	win := media5Windows(t, d, app)
	at := map[string]any{"app": app, "window": win}
	d.answer("rejected", "allowed-once")
	r := d.turn(t, "snapshots",
		media5Do("computer_snapshot", at), media5Do("computer_snapshot", at),
		media5Do("computer_list_windows", map[string]any{"app": term}),
		media5Do("computer_snapshot", map[string]any{"app": term, "window": win}))
	if denied := r[0]; !denied.Error || !strings.Contains(denied.Text, "approval/") || denied.Asked != 1 {
		t.Fatalf("the rejected snapshot was not refused by its approval: %+v", denied)
	}
	if r[1].Error || r[1].Asked != 1 {
		t.Fatalf("the snapshot allowed once (asked again after the rejection): %+v", r[1])
	}
	for _, refused := range r[2:] {
		if !refused.Error || !strings.Contains(refused.Text, "computer/") || refused.Asked != 0 {
			t.Fatalf("%s on the terminal was not refused before any prompt: %+v", refused.Name, refused)
		}
	}
	// The button's ref as the model reads it in the snapshot this session
	// took: nothing else observes the window in between, so it is current.
	tree := r[1].Text
	elem := media5ButtonRef(tree)
	if elem == "" {
		t.Fatalf("no button ref of %s in its snapshot:\n%s", appID, tree)
	}
	text := fmt.Sprintf("dsh-media-5-%d", time.Now().UnixNano())
	d.answer("allowed-once", "allowed-once", "allowed-once")
	r = d.turn(t, "input",
		media5Do("computer_click", map[string]any{"app": app, "window": win, "ref": elem}),
		media5Do("computer_type", map[string]any{"app": app, "window": win, "text": text}),
		media5Do("computer_snapshot", at))
	for _, call := range r {
		if call.Error || call.Asked != 1 {
			t.Fatalf("%s allowed once: %+v, want delivered after its own approval", call.Name, call)
		}
	}
	if !strings.Contains(r[2].Text, "clicked ") || !strings.Contains(r[2].Text, "typed "+text) {
		t.Fatalf("%s did not record the click and the text:\n%s", appID, r[2].Text)
	}
	media5Screenshot(t, d, app, win)
	media5Grants(t, in, appID)
}

// media5Windows lists app's windows through d's session, the call allowed
// once, and returns the id of its first titled window.
func media5Windows(t *testing.T, d *media5Host, app string) string {
	t.Helper()
	// Listing an application's windows asks for its grant, as every
	// computer_* call but the application listing does (computer.Policy).
	d.answer("allowed-once")
	r := d.turn(t, "windows", media5Do("computer_list_windows", map[string]any{"app": app}))
	win := media5ListedID(r[0].Text, `"`)
	if r[0].Error || win == "" || r[0].Asked != 1 {
		t.Fatalf("the windows of %s: %+v", app, r[0])
	}
	return win
}

// media5Screenshot takes a computer_screenshot of window win of app through
// d's session, allowed once, then checks the session's attachments
// (media5WindowImagesOnly).
func media5Screenshot(t *testing.T, d *media5Host, app, win string) {
	t.Helper()
	d.answer("allowed-once")
	r := d.turn(t, "screenshot", media5Do("computer_screenshot", map[string]any{"app": app, "window": win}))
	if r[0].Error || r[0].Asked != 1 {
		t.Fatalf("the screenshot allowed once: %+v", r[0])
	}
	media5WindowImagesOnly(t, d, win, app)
}

// media5Shot is what a logged tool/result's message holds in its tool result
// parts: the first text part (Caption), the window, application and size a
// screenshot caption names in it, and the number of image parts.
type media5Shot struct {
	Caption  string
	Win, App string
	W, H     float64
	Images   int
}

// media5ShotRE is computer_screenshot's caption (media/computer/tools).
var media5ShotRE = regexp.MustCompile(`^Screenshot of window (.+) of (.+) \((\d+)x(\d+)\)`)

// media5ShotOf decodes the parts of a tool/result payload's tool result blocks
// (message.blocks[].tool_result.parts[]), never any other field of the event,
// so a call id or a role cannot stand in for the caption.
func media5ShotOf(raw json.RawMessage) (media5Shot, error) {
	var p struct {
		Message struct {
			Blocks []struct {
				ToolResult *struct {
					Parts []struct {
						Text *struct {
							Text string `json:"text"`
						} `json:"text"`
						Image *struct {
							MediaType string `json:"media_type"`
							Ref       string `json:"ref"`
						} `json:"image"`
					} `json:"parts"`
				} `json:"tool_result"`
			} `json:"blocks"`
		} `json:"message"`
	}
	var s media5Shot
	if err := json.Unmarshal(raw, &p); err != nil {
		return s, err
	}
	captioned := false
	for _, b := range p.Message.Blocks {
		if b.ToolResult == nil {
			continue
		}
		for _, part := range b.ToolResult.Parts {
			if part.Text != nil && !captioned {
				s.Caption, captioned = strings.TrimSpace(part.Text.Text), true
			}
			if part.Image != nil && strings.HasPrefix(part.Image.MediaType, "image/") && part.Image.Ref != "" {
				s.Images++
			}
		}
	}
	if m := media5ShotRE.FindStringSubmatch(s.Caption); m != nil {
		s.Win, s.App = m[1], m[2]
		fmt.Sscan(m[3], &s.W)
		fmt.Sscan(m[4], &s.H)
	}
	return s, nil
}

// media5WindowImagesOnly checks the session's attachments: every image any
// event of the session names is an image part of a computer_screenshot result
// of window win of app, at least one exists, and none has the screen's
// proportions, so no whole-screen image was kept.
func media5WindowImagesOnly(t *testing.T, d *media5Host, win, app string) {
	t.Helper()
	sw, sh := cuaScreenSize(t)
	images := 0
	for _, e := range d.h.history(t, d.session) {
		var v any
		_ = json.Unmarshal(e.Data, &v)
		n := media5ImageRefs(v)
		if n == 0 {
			continue
		}
		images += n
		s, err := media5ShotOf(e.Data)
		if e.Type != "tool/result" || err != nil || s.Images != n || s.Win != win || s.App != app {
			t.Fatalf("an image in the session that is not a screenshot part of window %s of %s (%+v, %v): %s %s", win, app, s, err, e.Type, e.Data)
		}
		if s.H == 0 || sh == 0 || abs(s.W/s.H-sw/sh) < 0.02 {
			t.Fatalf("a %vx%v image has the %vx%v screen's proportions: a whole-screen capture? %s", s.W, s.H, sw, sh, e.Data)
		}
	}
	if images == 0 {
		t.Fatal("the screenshot left no image attachment in the session")
	}
}

func abs(f float64) float64 {
	if f < 0 {
		return -f
	}
	return f
}

// media5ImageRefs counts the image parts ({media_type: image/*, ref}) in v.
func media5ImageRefs(v any) int {
	n := 0
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			n += media5ImageRefs(e)
		}
	case map[string]any:
		mt, _ := v["media_type"].(string)
		if _, ok := v["ref"].(string); ok && strings.HasPrefix(mt, "image/") {
			n++
		}
		for _, e := range v {
			n += media5ImageRefs(e)
		}
	}
	return n
}

// cuaScreenSize is the desktop's size in points: on macOS the Finder's desktop
// bounds, elsewhere DSH_CUA_SCREEN_SIZE ("<width>x<height>").
func cuaScreenSize(t *testing.T) (w, h float64) {
	t.Helper()
	var x0, y0 float64
	if runtime.GOOS == "darwin" {
		out, err := shell(t, `osascript -e 'tell application "Finder" to get bounds of window of desktop'`)
		if _, serr := fmt.Sscanf(strings.TrimSpace(out), "%g, %g, %g, %g", &x0, &y0, &w, &h); err != nil || serr != nil {
			t.Fatalf("the desktop's bounds: %v %v\n%s", err, serr, out)
		}
		return w - x0, h - y0
	}
	size := m5Input(t, svcDesktop, "DSH_CUA_SCREEN_SIZE", "the desktop's size as <width>x<height>")
	if _, err := fmt.Sscanf(size, "%gx%g", &w, &h); err != nil {
		t.Fatalf("DSH_CUA_SCREEN_SIZE %q: %v", size, err)
	}
	return w, h
}

// media5Contention is DH-E-MEDIA-5's second dsh process: d's turn takes the
// desktop lease with computer_list_apps and stays open on the approval of
// computer_list_windows on app, which is held; meanwhile a second dsh host,
// with its own x.computer.mcp driver on the user's desktop lease file, calls
// computer_list_apps through its tool pipeline and gets computer/busy. The
// approval is then allowed, d's turn ends (its turn/end releases the lease),
// and the second host's next computer_list_apps is delivered.
func media5Contention(t *testing.T, in cuaDsh, d *media5Host, app string) {
	t.Helper()
	other, _ := startCuaConfined(t, in)
	var once sync.Once
	release := func() { once.Do(func() { close(d.release) }) }
	t.Cleanup(release)
	d.answer(media5Held + "allowed-once")
	receipt := d.start(t, "holding the desktop",
		media5Do("computer_list_apps", map[string]any{}),
		media5Do("computer_list_windows", map[string]any{"app": app}))
	select {
	case <-d.held:
	case <-time.After(3 * time.Minute):
		t.Fatalf("the first dsh's turn never asked for computer_list_windows\nstderr:\n%s", d.h.Stderr.String())
	}
	busy := other.turn(t, "during the first's turn", media5Do("computer_list_apps", map[string]any{}))
	if !busy[0].Error || !strings.Contains(busy[0].Text, "computer/busy") {
		t.Fatalf("a second dsh's computer call during the first's turn: %+v, want computer/busy", busy[0])
	}
	release()
	held := d.finish(t, "holding the desktop", 2, receipt)
	for _, c := range held {
		if c.Error {
			t.Fatalf("the first dsh's %s while holding the desktop: %+v", c.Name, c)
		}
	}
	after := other.turn(t, "after the first's turn", media5Do("computer_list_apps", map[string]any{}))
	if after[0].Error {
		t.Fatalf("a second dsh's computer call after the first's turn ended: %+v, want delivered", after[0])
	}
}

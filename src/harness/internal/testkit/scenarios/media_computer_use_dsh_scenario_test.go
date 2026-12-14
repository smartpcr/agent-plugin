//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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
}

// startMedia5Host starts the dsh binary bin on a layer from layerT whose
// {driver} is driver, with a session on route and model.
func startMedia5Host(t *testing.T, bin, layerT, driver, route, model string) *media5Host {
	t.Helper()
	d := &media5Host{m: startScriptedModel(t)}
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
	defer d.mu.Unlock()
	d.asked = append(d.asked, r)
	out := "rejected"
	if len(d.answers) > 0 {
		out, d.answers = d.answers[0], d.answers[1:]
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
	d.m.script(calls...)
	run := d.h.awaitRun(t, d.session, d.h.prompt(t, d.session, step), 5*time.Minute)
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
	if len(order) != len(calls) {
		t.Fatalf("(%s) the session log holds %d calls, want the model's %d\nstderr:\n%s", step, len(order), len(calls), d.h.Stderr.String())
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
// computer_list_apps listing; a driver that does not start confined fails the
// test (area X4 §10's open question).
func startCuaConfined(t *testing.T, in cuaDsh) (*media5Host, string) {
	t.Helper()
	d := startMedia5Host(t, in.bin, in.layer, in.driver, in.route, in.model)
	r := d.turn(t, "listing", media5Do("computer_list_apps", map[string]any{}))
	if r[0].Error {
		t.Fatalf("x.computer.mcp did not start the driver under dsh's default confinement: %s\nstderr:\n%s", r[0].Text, d.h.Stderr.String())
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
//   - an SDK answer grants one call only (protocol.ApprovalResult never makes a
//     session grant), so after each grant the next call asks again.
//
// Inputs: DSH_CUA_APP the test application's bundle identifier (one button, one
// text field; its accessibility text records "clicked <element>" and "typed
// <text>"); DSH_SCENARIO_MEDIA5_LAYER a layer template over {endpoint} and
// {driver} that registers DSH_SCENARIO_MEDIA5_ROUTE on the scripted endpoint
// with a scenario-local key and stacks x.computermcp (disabled: false) with
// {driver} and the arguments of DSH_CUA_DRIVER as its command, asking before
// every computer_* call other than the listing; DSH_SCENARIO_MEDIA5_MODEL a
// model of that route.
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
	var r []media5Call
	// Listing an application's windows asks for its grant, as every
	// computer_* call but the application listing does (computer.Policy).
	d.answer("allowed-once")
	r = d.turn(t, "windows", media5Do("computer_list_windows", map[string]any{"app": app}))
	win := media5ListedID(r[0].Text, `"`)
	if r[0].Error || win == "" || r[0].Asked != 1 {
		t.Fatalf("the windows of %s: %+v", appID, r[0])
	}
	at := map[string]any{"app": app, "window": win}
	d.answer("rejected", "allowed-once")
	r = d.turn(t, "snapshots",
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
}

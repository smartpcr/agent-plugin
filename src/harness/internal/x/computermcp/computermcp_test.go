package computermcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/fleet"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/computermcp"
)

var (
	ctx = context.Background()
	one = agent.Ref{Session: "s1", Incarnation: 1}
)

// driver serves the stub's computer recipe and connects a private fleet to it.
func driver(t *testing.T, c *stubmcp.Computer) computermcp.Driver {
	t.Helper()
	spec := stubmcp.HTTP(t, stubmcp.Options{Computer: c})
	f := fleet.New(fleet.Options{Version: "dsh"})
	if err := f.Add(ctx, fleet.Entry{Name: computermcp.CuaDriver.Name, HTTP: spec.HTTP}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_ = f.Close(c)
	})
	return computermcp.FleetDriver(f, computermcp.CuaDriver.Name)
}

// started is an adapter started over the stub's computer recipe.
func started(t *testing.T, c *stubmcp.Computer) *computermcp.Adapter {
	t.Helper()
	a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	if err := a.Start(ctx, driver(t, c)); err != nil {
		t.Fatal(err)
	}
	return a
}

func call(name, args string) tools.Call {
	return tools.NewCall("c", name, []byte(args), tools.OriginModel, "", one, nil, nil)
}

// Scenario "Missing recipe tool named": a driver without a tool or argument the
// recipe needs leaves the provider unavailable naming it, and nothing is called.
//
//dsh:test DH-T-XCUA-2
func TestMissingRecipeToolNamed(t *testing.T) {
	for _, tc := range []struct {
		omit string
		want []string
	}{
		{"get_window_state.max_image_dimension", []string{"screenshot", "get_window_state has no argument max_image_dimension", "Cua Driver 0.28.0"}},
		{"click", []string{"lacks what click needs: it has no tool click"}},
		{"check_permissions", []string{"cannot report its operating-system permissions: it has no tool check_permissions"}},
		{"check_permissions.prompt", []string{"without prompting: check_permissions has no argument prompt"}},
	} {
		log := &stubmcp.ComputerLog{}
		a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
		err := a.Start(ctx, driver(t, &stubmcp.Computer{Omit: []string{tc.omit}, Log: log}))
		st := a.Status()
		if herr.Kind(err) != computer.ReasonUnavailable || st.State != computer.StateUnavailable {
			t.Fatalf("without %s: %v, %+v", tc.omit, err, st)
		}
		for _, w := range tc.want {
			if !strings.Contains(st.Reason, w) || !strings.Contains(err.Error(), w) {
				t.Errorf("without %s the reason %q does not say %q", tc.omit, st.Reason, w)
			}
		}
		if _, err := a.Apps(ctx); herr.Kind(err) != computer.ReasonUnavailable || !strings.Contains(err.Error(), tc.want[0]) {
			t.Errorf("a call on an unavailable adapter: %v", err)
		}
		if calls := log.Calls(); len(calls) != 0 {
			t.Errorf("an unavailable adapter called the driver: %+v", calls)
		}
	}
}

// A denied operating-system permission is named; a granted set is the status
// line; a version other than the tested one is a warning, never a failure.
//
//dsh:test DH-T-XCUA-2
func TestPermissionsAndVersion(t *testing.T) {
	a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	err := a.Start(ctx, driver(t, &stubmcp.Computer{Denied: []string{"screen_recording"}}))
	if herr.Kind(err) != computer.ReasonUnavailable || !strings.Contains(a.Status().Reason, "permission screen_recording; grant it ") {
		t.Fatalf("denied screen recording: %v, %+v", err, a.Status())
	}
	a = computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	err = a.Start(ctx, driver(t, &stubmcp.Computer{Denied: []string{"screen_recording", "accessibility"}}))
	if want := "permissions accessibility and screen_recording; grant them "; herr.Kind(err) != computer.ReasonUnavailable ||
		!strings.Contains(a.Status().Reason, want) || !strings.Contains(err.Error(), want) {
		t.Fatalf("both denied: %v, %+v", err, a.Status())
	}
	a = started(t, &stubmcp.Computer{Version: "0.29.1"})
	st := a.Status()
	if st.State != computer.StateAvailable || st.Version != "0.29.1" || st.Provider != "cua-driver" ||
		st.Reason != "permissions granted: accessibility, screen_recording" {
		t.Fatalf("status: %+v", st)
	}
	if w := a.Warnings(); len(w) != 1 || !strings.Contains(w[0], `"0.29.1"`) || !strings.Contains(w[0], "0.28.0") {
		t.Fatalf("warnings: %v", w)
	}
	if a.Info().Version != "0.29.1" || a.Info().Targeting != computer.TargetingWindow {
		t.Fatalf("info: %+v", a.Info())
	}
}

// Scenario "Window grant enforced": with Notes pre-granted, a click in Terminal
// asks for an application grant before anything reaches the driver; a click in
// Notes is delivered in the background.
//
//dsh:test DH-T-XCUA-1
func TestWindowGrantEnforced(t *testing.T) {
	log := &stubmcp.ComputerLog{}
	a := started(t, &stubmcp.Computer{Log: log})
	s, err := computer.New(computer.Options{Config: computer.Config{
		PreGrantedApps: []string{"com.apple.Notes"}, AllowedSensitiveTargets: []string{"com.apple.Terminal"}}})
	if err != nil {
		t.Fatal(err)
	}
	release, err := s.Register(a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	d, err := s.For(ctx, one)
	if err != nil {
		t.Fatal(err)
	}
	apps, err := d.Apps(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 || apps[0].ID != "101" || apps[0].Identity != "com.apple.Notes" || apps[1].Identity != "com.apple.Terminal" {
		t.Fatalf("only running applications, by pid: %+v", apps)
	}
	for _, app := range apps {
		if _, err := d.Windows(ctx, app.ID); err != nil {
			t.Fatal(err)
		}
	}

	terminal := call(computer.ToolClick, `{"app":"202","window":"21","x":5,"y":5}`)
	ask := s.Policy(ctx, terminal)
	want := tools.Subject{Kind: tools.SubjectApplication, Name: "cua-driver:com.apple.Terminal", Label: "app:com.apple.Terminal"}
	if ask.Verdict != tools.VerdictAsk || ask.Subject == nil || *ask.Subject != want {
		t.Fatalf("a click in Terminal without a grant is not offered an approval: %+v", ask)
	}
	if g := s.Guard(ctx, terminal); g != nil {
		t.Fatalf("the allowed terminal was refused before the prompt: %+v", g)
	}
	if d := s.Policy(ctx, call(computer.ToolClick, `{"app":"101","window":"11"}`)); d.Verdict != tools.VerdictAllow {
		t.Fatalf("the granted Notes: %+v", d)
	}
	if err := d.Click(ctx, computer.WindowRef{App: "101", Window: "11"}, computer.Target{X: 3, Y: 2}); err != nil {
		t.Fatal(err)
	}
	var clicks []stubmcp.ComputerCall
	for _, c := range log.Calls() {
		if c.Tool == "click" {
			clicks = append(clicks, c)
		}
	}
	if len(clicks) != 1 || clicks[0].Args["pid"] != json.Number("101") || clicks[0].Args["window_id"] != json.Number("11") ||
		clicks[0].Args["delivery_mode"] != "background" {
		t.Fatalf("the clicks the driver got: %+v", clicks)
	}
}

// Each method sends the recipe's tool and arguments, always in the background,
// and an element token from the snapshot is the ref the seam checks.
//
//dsh:test DH-T-XCUA-1
func TestRecipeMapping(t *testing.T) {
	log := &stubmcp.ComputerLog{}
	a := started(t, &stubmcp.Computer{Log: log})
	w := computer.WindowRef{App: "101", Window: "11"}
	tree, err := a.Snapshot(ctx, w, computer.SnapshotOptions{})
	if err != nil || len(tree.Refs) != 2 || !strings.Contains(tree.Text, `button "Save"`) {
		t.Fatalf("snapshot: %+v, %v", tree, err)
	}
	img, err := a.Screenshot(ctx, w)
	if err != nil || img.MIME != "image/png" || img.Width != 4 || img.Height != 3 || len(img.Data) == 0 {
		t.Fatalf("screenshot: %+v, %v", img, err)
	}
	ref := computer.Target{Ref: tree.Refs[0]}
	for _, err := range []error{
		a.Type(ctx, w, ref, "milk"), a.Key(ctx, w, "return"), a.Key(ctx, w, "cmd+s"), a.Scroll(ctx, w, ref, 0, -3),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, c := range log.Calls() {
		if c.Tool == "check_permissions" {
			continue
		}
		got = append(got, c.Tool)
		if c.Tool != "get_window_state" && c.Args["delivery_mode"] != "background" {
			t.Errorf("%s was not background: %v", c.Tool, c.Args)
		}
		if c.Tool == "scroll" && (c.Args["direction"] != "up" || c.Args["amount"] != json.Number("3")) {
			t.Errorf("scroll: %v", c.Args)
		}
		if c.Tool == "hotkey" && !slices.Equal(c.Args["keys"].([]any), []any{"cmd", "s"}) {
			t.Errorf("hotkey: %v", c.Args)
		}
	}
	if want := []string{"get_window_state", "get_window_state", "type_text", "press_key", "hotkey", "scroll"}; !slices.Equal(got, want) {
		t.Fatalf("driver tools %v, want %v", got, want)
	}
	if snap := log.Calls()[1].Args; snap["include_screenshot"] != false || snap["max_elements"] != json.Number("2000") {
		t.Fatalf("snapshot arguments: %v", snap)
	}
}

// The plus key is a key of its own, alone or last in a chord; a chord with an
// empty key is refused as unsupported and never reaches the driver.
//
//dsh:test DH-T-XCUA-1
func TestPlusKeyChords(t *testing.T) {
	log := &stubmcp.ComputerLog{}
	a := started(t, &stubmcp.Computer{Log: log})
	w := computer.WindowRef{App: "101", Window: "11"}
	for _, chord := range []string{"", "cmd+", "+cmd", "cmd++s", "++"} {
		if err := a.Key(ctx, w, chord); herr.Kind(err) != computer.ReasonUnsupported {
			t.Errorf("chord %q: %v", chord, err)
		}
	}
	if err := a.Key(ctx, w, "+"); err != nil {
		t.Fatal(err)
	}
	if err := a.Key(ctx, w, "cmd++"); err != nil {
		t.Fatal(err)
	}
	if err := a.Key(ctx, w, "cmd+shift++"); err != nil {
		t.Fatal(err)
	}
	var got []stubmcp.ComputerCall
	for _, c := range log.Calls() {
		if c.Tool == "press_key" || c.Tool == "hotkey" {
			got = append(got, c)
		}
	}
	if len(got) != 3 || got[0].Tool != "press_key" || got[0].Args["key"] != "+" {
		t.Fatalf("driver calls: %+v", got)
	}
	if got[1].Tool != "hotkey" || !slices.Equal(got[1].Args["keys"].([]any), []any{"cmd", "+"}) {
		t.Fatalf("cmd++: %+v", got[1])
	}
	if got[2].Tool != "hotkey" || !slices.Equal(got[2].Args["keys"].([]any), []any{"cmd", "shift", "+"}) {
		t.Fatalf("cmd+shift++: %+v", got[2])
	}
}

// Typing at a point clicks the point in the background and then types there;
// typing with no ref or point types into the focus without a click.
//
//dsh:test DH-T-XCUA-1
func TestTypeAtPoint(t *testing.T) {
	log := &stubmcp.ComputerLog{}
	a := started(t, &stubmcp.Computer{Log: log})
	w := computer.WindowRef{App: "101", Window: "11"}
	if err := a.Type(ctx, w, computer.Target{X: 7, Y: 9}, "milk"); err != nil {
		t.Fatal(err)
	}
	if err := a.Type(ctx, w, computer.Target{}, "eggs"); err != nil {
		t.Fatal(err)
	}
	var got []stubmcp.ComputerCall
	for _, c := range log.Calls() {
		if c.Tool == "click" || c.Tool == "type_text" {
			got = append(got, c)
		}
	}
	if len(got) != 3 || got[0].Tool != "click" || got[1].Tool != "type_text" || got[2].Tool != "type_text" {
		t.Fatalf("driver calls: %+v", got)
	}
	click, typed := got[0].Args, got[1].Args
	if click["x"] != json.Number("7") || click["y"] != json.Number("9") || click["delivery_mode"] != "background" ||
		click["pid"] != json.Number("101") || click["window_id"] != json.Number("11") {
		t.Fatalf("the click before typing: %v", click)
	}
	if typed["text"] != "milk" || typed["delivery_mode"] != "background" || typed["x"] != nil || typed["element_token"] != nil {
		t.Fatalf("the typing at the point: %v", typed)
	}
	if focus := got[2].Args; focus["text"] != "eggs" || focus["element_token"] != nil {
		t.Fatalf("the typing into the focus: %v", focus)
	}
}

// A permission report that does not establish every required permission as a
// granted boolean leaves the adapter unavailable, naming what is unclear.
//
//dsh:test DH-T-XCUA-2
func TestUnclearPermissionsRefused(t *testing.T) {
	for _, tc := range []struct{ report, want string }{
		{`{}`, "accessibility (not reported), screen_recording (not reported)"},
		{`{"accessibility":true,"screen_recording":"denied"}`, "screen_recording (denied)"},
		{`{"accessibility":true}`, "screen_recording (not reported)"},
		{`{"accessibility":1,"screen_recording":true}`, "accessibility (1)"},
	} {
		a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
		err := a.Start(ctx, fake{perms: tc.report})
		if st := a.Status(); herr.Kind(err) != computer.ReasonUnavailable || st.State != computer.StateUnavailable ||
			!strings.Contains(st.Reason, "check_permissions does not say") || !strings.Contains(st.Reason, tc.want) {
			t.Errorf("report %s: %v, %+v", tc.report, err, st)
		}
	}
}

// Keys other than the required permissions do not decide availability: a
// non-boolean metadata field is ignored and an optional permission reported
// false is only a warning.
//
//dsh:test DH-T-XCUA-2
func TestExtraPermissionKeysIgnored(t *testing.T) {
	a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	err := a.Start(ctx, fake{perms: `{"accessibility":true,"screen_recording":true,"message":"ok","version":2,"automation":false}`})
	if st := a.Status(); err != nil || st.State != computer.StateAvailable ||
		st.Reason != "permissions granted: accessibility, screen_recording" {
		t.Fatalf("start: %v, %+v", err, st)
	}
	if w := a.Warnings(); !slices.ContainsFunc(w, func(s string) bool { return strings.Contains(s, "optional operating-system permissions automation") }) {
		t.Fatalf("warnings %q do not name the optional permission", w)
	}
}

// While a driver is being checked again (a replacement connection), the
// adapter is unavailable and refuses calls; it is available once the check passes.
//
//dsh:test DH-T-XCUA-3
func TestNothingDispatchedWhileChecking(t *testing.T) {
	a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	if err := a.Start(ctx, fake{}); err != nil || a.Status().State != computer.StateAvailable {
		t.Fatalf("first start: %v, %+v", err, a.Status())
	}
	gate := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(gate) }) }
	started, done := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(done)
		started <- a.Start(ctx, fake{gate: gate})
	}()
	t.Cleanup(func() { release(); <-done })
	waitFor(t, a, "check withdraws availability", func(st computer.Status) bool {
		return st.State == computer.StateUnavailable && strings.Contains(st.Reason, "being checked")
	})
	if _, err := a.Apps(ctx); herr.Kind(err) != computer.ReasonUnavailable {
		t.Fatalf("Apps while checking = %v, want computer/unavailable", err)
	}
	release()
	if err := <-started; err != nil || a.Status().State != computer.StateAvailable {
		t.Fatalf("after the check: %v, %+v", err, a.Status())
	}
}

// fake is a Driver that answers every call with err; check_permissions reports
// perms (both granted when empty), after gate closes when it is set.
type fake struct {
	err   error
	perms string
	gate  chan struct{}
}

func (f fake) Tools() []conn.Tool {
	var out []conn.Tool
	for _, n := range []string{"list_apps", "list_windows", "get_window_state", "click", "type_text", "press_key", "hotkey", "scroll", "check_permissions"} {
		out = append(out, conn.Tool{Name: n, InputSchema: json.RawMessage(`{"properties":{"pid":{},"window_id":{},"element_token":{},"x":{},"y":{},"text":{},"key":{},"keys":{},"direction":{},"amount":{},"delivery_mode":{},"include_screenshot":{},"max_elements":{},"max_depth":{},"max_image_dimension":{},"prompt":{}}}`)})
	}
	return out
}
func (fake) Server() conn.ServerInfo { return conn.ServerInfo{Name: "cua-driver", Version: "0.28.0"} }
func (f fake) Call(_ context.Context, tool string, _ json.RawMessage) (conn.Result, error) {
	if tool == "check_permissions" {
		if f.gate != nil {
			<-f.gate
		}
		if f.perms != "" {
			return conn.Result{Structured: json.RawMessage(f.perms)}, nil
		}
		return conn.Result{Structured: json.RawMessage(`{"accessibility":true,"screen_recording":true}`)}, nil
	}
	return conn.Result{}, f.err
}

// Driver failures map to the seam's codes: an ended driver is computer/lost
// with the outcome unknown, a stale token or a vanished window is
// computer/stale-reference, a cancelled call says to observe first.
//
//dsh:test DH-T-XCUA-3
func TestDriverFailuresMap(t *testing.T) {
	w := computer.WindowRef{App: "101", Window: "11"}
	for _, tc := range []struct {
		err  error
		want herr.Reason
		say  string
	}{
		{&conn.Error{Kind: conn.ServerRestarted, Message: "exited"}, computer.ReasonLost, "unknown"},
		{&conn.Error{Kind: conn.ConnectionClosed, Message: "eof"}, computer.ReasonLost, "observe before retrying"},
		{&conn.Error{Kind: conn.ToolError, Message: "stale element_token e1-1"}, computer.ReasonStaleReference, "new snapshot"},
		{&conn.Error{Kind: conn.ToolError, Message: "no window 11 for pid 101"}, computer.ReasonStaleReference, "no longer valid"},
		{context.Canceled, "", "observe before retrying"},
	} {
		a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
		if err := a.Start(ctx, fake{err: tc.err}); err != nil {
			t.Fatal(err)
		}
		err := a.Click(ctx, w, computer.Target{Ref: "e1-1"})
		if herr.Kind(err) != tc.want || !strings.Contains(err.Error(), tc.say) {
			t.Errorf("%v: got %v", tc.err, err)
		}
		if tc.want == "" && !errors.Is(err, context.Canceled) {
			t.Errorf("a cancelled call lost its cause: %v", err)
		}
	}
	a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	if err := a.Start(ctx, fake{}); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(ctx); err != nil || a.Status().State != computer.StateUnavailable {
		t.Fatalf("close: %v, %+v", err, a.Status())
	}
	if err := a.Key(ctx, w, "a"); herr.Kind(err) != computer.ReasonUnavailable {
		t.Fatalf("after close: %v", err)
	}
}

// waiting is fake whose input calls wait for their context to end.
type waiting struct{ fake }

func (w waiting) Call(ctx context.Context, tool string, args json.RawMessage) (conn.Result, error) {
	if tool == "check_permissions" {
		return w.fake.Call(ctx, tool, args)
	}
	<-ctx.Done()
	return conn.Result{}, ctx.Err()
}

// A call cancelled once it is handed to the driver (Options.Dispatched) returns
// at once, saying the input may have been delivered and to observe first.
func TestCancelledInFlight(t *testing.T) {
	dispatched := make(chan string, 4)
	a := computermcp.New(computermcp.CuaDriver, computermcp.Options{Dispatched: func(tool string) { dispatched <- tool }})
	if err := a.Start(t.Context(), waiting{}); err != nil {
		t.Fatal(err)
	}
	if got := <-dispatched; got != "check_permissions" {
		t.Fatalf("first dispatched %q, want the permission check", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		done <- a.Click(ctx, computer.WindowRef{App: "101", Window: "11"}, computer.Target{Ref: "e1-1"})
	}()
	select {
	case got := <-dispatched:
		if got != "click" {
			t.Fatalf("dispatched %q, want click", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the click never reached the driver")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "observe before retrying") {
			t.Fatalf("a click cancelled in flight: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a click cancelled in flight did not return")
	}
}

// The seam's public status is the adapter's own: unavailable naming a missing
// tool until Start passes, then available with the driver's version and its
// permission line, each change published.
//
//dsh:test DH-T-XCUA-2
func TestServiceStatusFollowsAdapter(t *testing.T) {
	pub := make(chan computer.Status, 16)
	s, err := computer.New(computer.Options{Publish: func(st computer.Status) { pub <- st }})
	if err != nil {
		t.Fatal(err)
	}
	a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	if _, err := s.Register(a); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(); st.State != computer.StateUnavailable || st.Reason == "" {
		t.Fatalf("before start: %+v", st)
	}
	_ = a.Start(ctx, driver(t, &stubmcp.Computer{Omit: []string{"get_window_state.max_image_dimension"}}))
	if st := s.Status(); st.State != computer.StateUnavailable || !strings.Contains(st.Reason, "screenshot") {
		t.Fatalf("without screenshot: %+v", st)
	}
	if err := a.Start(ctx, driver(t, &stubmcp.Computer{})); err != nil {
		t.Fatal(err)
	}
	st := s.Status()
	if st.State != computer.StateAvailable || st.Version != "0.28.0" || !strings.Contains(st.Reason, "permissions granted") {
		t.Fatalf("started: %+v", st)
	}
	for {
		select {
		case p := <-pub:
			if p.State == computer.StateAvailable && p.Version == "0.28.0" {
				return
			}
		default:
			t.Fatal("the start was not published")
		}
	}
}

// Closing stops the driver first: an unconfirmed stop keeps the slot held, so
// nothing else registers over a driver that may still run; releasing again
// retries the stop and frees the slot.
//
//dsh:test DH-T-XCUA-3
func TestUnconfirmedStopKeepsSlot(t *testing.T) {
	s, err := computer.New(computer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	stops := 0
	a := computermcp.New(computermcp.CuaDriver, computermcp.Options{Stop: func(context.Context) error {
		if stops++; stops == 1 {
			return errors.New("the driver did not exit")
		}
		return nil
	}})
	if err := a.Start(ctx, fake{}); err != nil {
		t.Fatal(err)
	}
	release, err := s.Register(a)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if st := s.Status(); !strings.Contains(st.Reason, "could not be closed") || !strings.Contains(st.Reason, "did not exit") {
		t.Fatalf("after a failed stop: %+v", st)
	}
	if _, err := s.Register(computermcp.New(computermcp.CuaDriver, computermcp.Options{})); err == nil {
		t.Fatal("a provider registered over an unconfirmed stop")
	}
	release()
	if st := s.Status(); stops != 2 || st.Reason != computer.NoProvider {
		t.Fatalf("after the retried stop (%d stops): %+v", stops, st)
	}
}

// stdio is the stub program as the driver entry, restarted at most restarts times.
func stdio(t *testing.T, o stubmcp.Options, restarts int) (*fleet.Fleet, fleet.Entry) {
	t.Helper()
	f := fleet.New(fleet.Options{Version: "dsh"})
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := f.Close(c); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
	return f, fleet.Entry{
		Name: computermcp.CuaDriver.Name, Argv: append([]string{stubmcp.Build(t)}, o.Flags()...),
		Launch:  sandbox.Trusted("computermcp test: the stub MCP server built by the test"),
		Restart: fleet.Budget{MaxRestarts: restarts, InitialDelay: 10 * time.Millisecond},
	}
}

// waitFor waits until a's status satisfies ok.
func waitFor(t *testing.T, a *computermcp.Adapter, what string, ok func(computer.Status) bool) {
	t.Helper()
	changed := make(chan struct{}, 1)
	a.Watch(func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	defer a.Watch(nil)
	deadline := time.After(30 * time.Second)
	for !ok(a.Status()) {
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("%s: still %+v", what, a.Status())
		}
	}
}

// A driver program that does not match the recipe is stopped, its stop
// confirmed, before Attach returns: no child keeps running, and the adapter
// names the missing tool.
//
//dsh:test DH-T-XCUA-2
func TestMismatchedDriverStopped(t *testing.T) {
	f, e := stdio(t, stubmcp.Options{}, 0)
	a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	if _, err := computermcp.Attach(ctx, f, a, computermcp.CuaDriver, e); err == nil || !strings.Contains(err.Error(), "list_apps") {
		t.Fatalf("Attach = %v, want the missing list_apps named", err)
	}
	if names := f.Names(); len(names) != 0 {
		t.Fatalf("the mismatched driver is still listed: %v", names)
	}
	if st := a.Status(); st.State != computer.StateUnavailable || !strings.Contains(st.Reason, "list_apps") {
		t.Fatalf("status = %+v", st)
	}
}

// A driver that crashes makes the adapter unavailable while it restarts, is
// checked again when it reconnects, and a driver past its restart budget leaves
// the adapter unavailable naming the failure.
//
//dsh:test DH-T-XCUA-3
func TestDriverCrashFollowed(t *testing.T) {
	f, e := stdio(t, stubmcp.Options{Computer: &stubmcp.Computer{}, CrashFrom: 1, CountFile: filepath.Join(t.TempDir(), "calls")}, 1)
	a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	c, cancel := context.WithCancel(ctx)
	done, err := computermcp.Attach(c, f, a, computermcp.CuaDriver, e)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); <-done })
	if a.Status().State != computer.StateAvailable {
		t.Fatalf("after Attach: %+v", a.Status())
	}
	first, _ := f.Status(e.Name)
	old := computermcp.FleetDriverAt(f, e.Name, first.Generation)
	crash := func() { _, _ = f.Call(ctx, e.Name, "echo", json.RawMessage(`{"text":"x"}`)) }
	crash()
	waitFor(t, a, "restarted driver checked again", func(st computer.Status) bool {
		g, _ := f.Status(e.Name)
		return st.State == computer.StateAvailable && g.Generation > first.Generation
	})
	// The first connection's Driver never reaches the replacement.
	if _, err := old.Call(ctx, "list_apps", json.RawMessage(`{}`)); conn.KindOf(err) != conn.ServerUnavailable {
		t.Fatalf("call bound to the replaced connection = %v, want server unavailable", err)
	}
	if tools := old.Tools(); tools != nil {
		t.Fatalf("replaced connection lists %d tools", len(tools))
	}
	crash()
	waitFor(t, a, "driver past its budget", func(st computer.Status) bool {
		return st.State == computer.StateUnavailable && strings.Contains(st.Reason, "ended")
	})
}

// A driver that crashes during its start check, while its restart budget
// allows a restart, has not failed the check: Attach checks the restarted
// driver and the adapter becomes available over it. A Driver bound to a
// connection that is not current is reported as replaced, not as missing tools.
//
//dsh:test DH-T-XCUA-3
func TestDriverLostDuringCheckRestarted(t *testing.T) {
	count := filepath.Join(t.TempDir(), "calls")
	f, e := stdio(t, stubmcp.Options{Computer: &stubmcp.Computer{}, CrashOnce: "check_permissions", CountFile: count}, 1)
	a := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	c, cancel := context.WithCancel(ctx)
	done, err := computermcp.Attach(c, f, a, computermcp.CuaDriver, e)
	if err != nil {
		t.Fatalf("Attach = %v, want the restarted driver checked", err)
	}
	t.Cleanup(func() { cancel(); <-done })
	if st := a.Status(); st.State != computer.StateAvailable {
		t.Fatalf("after Attach: %+v", st)
	}
	if b, _ := os.ReadFile(count + ".once"); strings.TrimSpace(string(b)) != "2" {
		t.Fatalf("check_permissions calls = %q, want the crashed one and the restarted driver's", b)
	}
	st, _ := f.Status(e.Name)
	stale := computermcp.FleetDriverAt(f, e.Name, st.Generation+1)
	b := computermcp.New(computermcp.CuaDriver, computermcp.Options{})
	if err := b.Start(ctx, stale); err == nil || !strings.Contains(err.Error(), "connection was replaced") || strings.Contains(err.Error(), "list_apps") {
		t.Fatalf("Start over a replaced connection = %v, want the connection named replaced", err)
	}
}

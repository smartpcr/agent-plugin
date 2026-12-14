package stubmcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
)

// ComputerVersion is the version the computer recipe reports unless overridden:
// the Cua Driver version x.computer.mcp's recipe was tested with.
const ComputerVersion = "0.28.0"

// Computer makes the stub a computer-use driver (C241): it serves the tools of
// x.computer.mcp's cua-driver recipe, with the arguments the recipe sends, over
// a fake desktop, and records every call.
type Computer struct {
	Version string        // empty is ComputerVersion
	Apps    []ComputerApp // nil is DefaultComputerApps
	// Omit drops a tool ("click") or one argument of a tool ("get_window_state.max_image_dimension").
	Omit []string
	// Denied are the operating-system permissions check_permissions reports as not granted.
	Denied []string
	Log    *ComputerLog
}

// ComputerApp is one application of the fake desktop.
type ComputerApp struct {
	PID            int
	Name, BundleID string
	Running        bool
	Windows        []ComputerWindow
}

// ComputerWindow is one window of a fake application.
type ComputerWindow struct {
	ID    int
	Title string
}

// ComputerCall is one tool call the stub received.
type ComputerCall struct {
	Tool string
	Args map[string]any
}

// ComputerLog records the computer recipe's calls.
type ComputerLog struct {
	mu    sync.Mutex
	calls []ComputerCall
}

// Calls are the calls so far, oldest first.
func (l *ComputerLog) Calls() []ComputerCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

func (l *ComputerLog) add(c ComputerCall) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, c)
}

// DefaultComputerApps are Notes and Terminal running with one window each, and
// a Calculator that is installed but not running.
func DefaultComputerApps() []ComputerApp {
	return []ComputerApp{
		{PID: 101, Name: "Notes", BundleID: "com.apple.Notes", Running: true, Windows: []ComputerWindow{{ID: 11, Title: "Shopping"}}},
		{PID: 202, Name: "Terminal", BundleID: "com.apple.Terminal", Running: true, Windows: []ComputerWindow{{ID: 21, Title: "zsh"}}},
		{PID: 303, Name: "Calculator", BundleID: "com.apple.calculator"},
	}
}

// computerTools are the recipe's tools and the arguments each accepts.
var computerTools = []struct {
	name string
	args []string
}{
	{"list_apps", nil},
	{"list_windows", []string{"pid"}},
	{"get_window_state", []string{"pid", "window_id", "include_screenshot", "max_elements", "max_depth", "max_image_dimension"}},
	{"click", []string{"pid", "window_id", "element_token", "x", "y", "delivery_mode"}},
	{"type_text", []string{"pid", "window_id", "element_token", "text", "delivery_mode"}},
	{"press_key", []string{"pid", "window_id", "key", "delivery_mode"}},
	{"hotkey", []string{"pid", "window_id", "keys", "delivery_mode"}},
	{"scroll", []string{"pid", "window_id", "element_token", "x", "y", "direction", "amount", "delivery_mode"}},
	{"check_permissions", []string{"prompt"}},
	{"get_desktop_state", nil}, // a driver tool the recipe never calls
}

// computerShot is the window image every screenshot returns.
var computerShot = func() string {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewGray(image.Rect(0, 0, 4, 3)))
	return base64.StdEncoding.EncodeToString(b.Bytes())
}()

// desktop is the fake desktop's state: the snapshot generation that issued the
// element tokens still valid.
type desktop struct {
	c   *Computer
	mu  sync.Mutex
	gen int
}

// addComputer adds the recipe's tools; a call crashed reports as crashing ends
// unanswered.
func addComputer(srv *conn.Server, c *Computer, crashed func(ctx context.Context, tool string) bool) {
	if c.Apps == nil {
		c.Apps = DefaultComputerApps()
	}
	d := &desktop{c: c}
	for _, t := range computerTools {
		if slices.Contains(c.Omit, t.name) {
			continue
		}
		props := map[string]any{}
		for _, a := range t.args {
			if !slices.Contains(c.Omit, t.name+"."+a) {
				props[a] = map[string]any{}
			}
		}
		schema, _ := json.Marshal(map[string]any{"type": "object", "properties": props})
		srv.AddTool(conn.Tool{Name: t.name, Description: "Stub computer tool " + t.name + ".", InputSchema: schema},
			func(ctx context.Context, raw json.RawMessage) (conn.Result, error) {
				if crashed(ctx, t.name) {
					return conn.Result{}, ctx.Err()
				}
				args := map[string]any{}
				if len(raw) > 0 {
					dec := json.NewDecoder(bytes.NewReader(raw))
					dec.UseNumber()
					if err := dec.Decode(&args); err != nil {
						return conn.Result{}, err
					}
				}
				c.Log.add(ComputerCall{Tool: t.name, Args: args})
				out, shot, err := d.call(t.name, args)
				if err != nil {
					return conn.Result{IsError: true, Blocks: []conn.Block{{Type: "text", Text: err.Error()}}}, nil
				}
				b, _ := json.Marshal(out)
				res := conn.Result{Structured: b, Blocks: []conn.Block{{Type: "text", Text: string(b)}}}
				if shot {
					res.Blocks = append(res.Blocks, conn.Block{Type: "image", MIMEType: "image/png", Data: computerShot})
				}
				return res, nil
			})
	}
}

// call answers one tool on the fake desktop: its structured result, whether a
// window image goes with it, or the tool error's text.
func (d *desktop) call(tool string, args map[string]any) (any, bool, error) {
	switch tool {
	case "list_apps":
		var rows []map[string]any
		for _, a := range d.c.Apps {
			rows = append(rows, map[string]any{"name": a.Name, "pid": a.PID, "running": a.Running, "bundle_id": a.BundleID})
		}
		return map[string]any{"apps": rows}, false, nil
	case "check_permissions":
		out := map[string]bool{"accessibility": true, "screen_recording": true}
		for _, p := range d.c.Denied {
			out[p] = false
		}
		return out, false, nil
	case "get_desktop_state":
		return map[string]any{}, false, nil
	}
	app, err := d.app(args)
	if err != nil {
		return nil, false, err
	}
	if tool == "list_windows" {
		var rows []map[string]any
		for _, w := range app.Windows {
			rows = append(rows, map[string]any{"window_id": w.ID, "title": w.Title, "width": 4, "height": 3})
		}
		return map[string]any{"windows": rows}, false, nil
	}
	win, err := d.window(app, args)
	if err != nil {
		return nil, false, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if tool == "get_window_state" {
		shot := args["include_screenshot"] == true
		if shot {
			return map[string]any{"screenshot_width": 4, "screenshot_height": 3}, true, nil
		}
		d.gen++
		t1, t2 := fmt.Sprintf("e%d-1", d.gen), fmt.Sprintf("e%d-2", d.gen)
		tree := fmt.Sprintf("window %q\n  [%s] button \"Save\"\n  [%s] text field \"Body\"", win.Title, t1, t2)
		return map[string]any{"tree": tree, "elements": []map[string]string{{"element_token": t1}, {"element_token": t2}}}, false, nil
	}
	if tok, _ := args["element_token"].(string); tok != "" && !strings.HasPrefix(tok, fmt.Sprintf("e%d-", d.gen)) {
		return nil, false, fmt.Errorf("stale element_token %s: take a new window state", tok)
	}
	return map[string]any{"ok": true}, false, nil
}

func (d *desktop) app(args map[string]any) (ComputerApp, error) {
	pid := fmt.Sprint(args["pid"])
	for _, a := range d.c.Apps {
		if fmt.Sprint(a.PID) == pid && a.Running {
			return a, nil
		}
	}
	return ComputerApp{}, fmt.Errorf("no running app with pid %s", pid)
}

func (d *desktop) window(a ComputerApp, args map[string]any) (ComputerWindow, error) {
	id := fmt.Sprint(args["window_id"])
	for _, w := range a.Windows {
		if fmt.Sprint(w.ID) == id {
			return w, nil
		}
	}
	return ComputerWindow{}, fmt.Errorf("no window %s for pid %d", id, a.PID)
}

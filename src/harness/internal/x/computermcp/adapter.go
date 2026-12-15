package computermcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/conn"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/computer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Driver is the connected computer-use MCP server: its tool list, its
// handshake, and one tool call. FleetDriver is the production one.
type Driver interface {
	Tools() []conn.Tool
	Server() conn.ServerInfo
	Call(ctx context.Context, tool string, args json.RawMessage) (conn.Result, error)
}

// boundDriver is a Driver bound to one connection (FleetDriverAt): Replaced
// reports that the connection is no longer its server's current one.
type boundDriver interface {
	Replaced() bool
}

// Options configure an Adapter; zero fields take the defaults of §6.2.
type Options struct {
	// SnapshotMaxNodes and SnapshotMaxDepth bound a snapshot when the call
	// does not (2,000 and 25).
	SnapshotMaxNodes, SnapshotMaxDepth int
	// Stop stops the driver and confirms it ended; Close returns its error, so
	// the seam keeps the slot while a stop is unconfirmed. Nil stops nothing.
	Stop func(ctx context.Context) error
	// Dispatched, when set, is told each recipe tool as its call is handed to
	// the driver; a scenario uses it to cancel a call in flight.
	Dispatched func(tool string)
}

// Adapter is the computer.Provider over one driver through one recipe. It is
// registered before its driver connects; until Start's check passes, and after
// Fail, every method answers computer/unavailable with the reason. It is a
// computer.Reporter, so the seam's status carries that reason.
type Adapter struct {
	r Recipe
	o Options

	mu       sync.Mutex
	d        Driver
	status   computer.Status
	warnings []string
	changed  func()
}

// New returns an adapter that is unavailable until Start.
func New(r Recipe, o Options) *Adapter {
	if o.SnapshotMaxNodes <= 0 {
		o.SnapshotMaxNodes = 2000
	}
	if o.SnapshotMaxDepth <= 0 {
		o.SnapshotMaxDepth = 25
	}
	return &Adapter{r: r, o: o, status: computer.Status{State: computer.StateUnavailable,
		Reason: r.Driver + " is starting", Provider: r.Name, Targeting: computer.TargetingWindow}}
}

// Status is the adapter's own state: available with the permission line, or
// unavailable naming what is missing.
func (a *Adapter) Status() computer.Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

// Warnings are the start's warnings, such as a version other than the tested one.
func (a *Adapter) Warnings() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.warnings)
}

// Fail makes the adapter unavailable for reason and drops its driver.
func (a *Adapter) Fail(reason string) {
	a.set(nil, computer.Status{State: computer.StateUnavailable, Reason: reason})
}

func (a *Adapter) set(d Driver, st computer.Status) {
	a.mu.Lock()
	st.Provider, st.Targeting = a.r.Name, computer.TargetingWindow
	if st.Version == "" {
		st.Version = a.status.Version
	}
	a.d, a.status = d, st
	notify := a.changed
	a.mu.Unlock()
	if notify != nil {
		notify()
	}
}

// Watch implements computer.Reporter: changed is called after each change of Status.
func (a *Adapter) Watch(changed func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.changed = changed
}

// Start checks the connected driver against the recipe: every tool each
// capability calls with every argument it sends, then, when the recipe names
// one, the permission tool, called once without prompting; availability is
// withdrawn while it runs. A mismatch, a denied permission or a report that does
// not establish every required permission as granted leaves the adapter
// unavailable and is returned as computer/unavailable naming each one; other
// keys in the report are ignored. A version other than the tested one, or an
// optional permission reported false, is a warning.
func (a *Adapter) Start(ctx context.Context, d Driver) error {
	// Nothing is dispatched while a driver is being checked, a replacement too.
	a.Fail(a.r.Driver + " is being checked")
	info := d.Server()
	a.mu.Lock()
	a.status.Version = info.Version
	a.warnings = nil
	if info.Version != a.r.TestedVersion {
		a.warnings = append(a.warnings, fmt.Sprintf("%s reports version %q; the %s recipe was tested with %s",
			a.r.Driver, info.Version, a.r.Name, a.r.TestedVersion))
	}
	a.mu.Unlock()
	tools := d.Tools()
	// A Driver bound to a connection that was replaced lists no tools; that is
	// not a missing tool, and its replacement is checked in its turn.
	if b, ok := d.(boundDriver); ok && b.Replaced() {
		reason := a.r.Driver + "'s connection was replaced during its check"
		a.Fail(reason)
		return computer.Unavailable(reason)
	}
	if miss := a.r.Missing(tools, info.Version); miss != "" {
		a.Fail(miss)
		return computer.Unavailable(miss)
	}
	line := ""
	if a.r.Permissions != "" {
		var perms map[string]any
		if err := a.callOn(ctx, d, a.r.Permissions, a.r.PermissionArgs, &perms); err != nil {
			reason := fmt.Sprintf("%s could not report its permissions: %v", a.r.Driver, err)
			a.Fail(reason)
			return computer.Unavailable(reason)
		}
		// Only the required permissions decide; with none named, every boolean
		// in the report is one. Other keys (a message, a version) are ignored,
		// and an optional permission reported false is a warning.
		required := slices.Clone(a.r.RequiredPermissions)
		if len(required) == 0 {
			for k, v := range perms {
				if _, ok := v.(bool); ok {
					required = append(required, k)
				}
			}
		}
		slices.Sort(required)
		var granted, denied, unclear []string
		for _, k := range required {
			v, ok := perms[k]
			switch b, isBool := v.(bool); {
			case !ok:
				unclear = append(unclear, k+" (not reported)")
			case !isBool:
				unclear = append(unclear, fmt.Sprintf("%s (%v)", k, v))
			case b:
				granted = append(granted, k)
			default:
				denied = append(denied, k)
			}
		}
		var optional []string
		for _, k := range slices.Sorted(maps.Keys(perms)) {
			if v, ok := perms[k].(bool); ok && !v && !slices.Contains(required, k) {
				optional = append(optional, k)
			}
		}
		if len(optional) > 0 {
			a.mu.Lock()
			a.warnings = append(a.warnings, fmt.Sprintf("%s reports the optional operating-system permissions %s as not granted",
				a.r.Driver, strings.Join(optional, ", ")))
			a.mu.Unlock()
		}
		if len(unclear) > 0 || len(granted)+len(denied) == 0 {
			reason := fmt.Sprintf("%s's %s does not say whether its operating-system permissions are granted", a.r.Driver, a.r.Permissions)
			if len(unclear) > 0 {
				reason += ": " + strings.Join(unclear, ", ")
			}
			a.Fail(reason)
			return computer.Unavailable(reason)
		}
		if len(denied) > 0 {
			noun, them := "permission", "it"
			if len(denied) > 1 {
				noun, them = "permissions", "them"
			}
			reason := fmt.Sprintf("%s lacks the operating-system %s %s; grant %s by hand to the driver's own application",
				a.r.Driver, noun, strings.Join(denied, " and "), them)
			a.Fail(reason)
			return computer.Unavailable(reason)
		}
		if len(granted) > 0 {
			line = "permissions granted: " + strings.Join(granted, ", ")
		}
	}
	a.set(d, computer.Status{State: computer.StateAvailable, Reason: line, Version: info.Version})
	return nil
}

// Info implements computer.Provider.
func (a *Adapter) Info() computer.Info {
	a.mu.Lock()
	defer a.mu.Unlock()
	return computer.Info{Name: a.r.Name, Version: a.status.Version, Targeting: computer.TargetingWindow}
}

// Apps lists the running applications.
func (a *Adapter) Apps(ctx context.Context) ([]computer.App, error) {
	var res struct {
		Apps []appRow `json:"apps"`
	}
	if err := a.call(ctx, toolListApps, map[string]any{}, &res); err != nil {
		return nil, err
	}
	var out []computer.App
	for _, r := range res.Apps {
		if r.Running {
			out = append(out, computer.App{ID: computer.AppID(strconv.Itoa(r.PID)), Name: r.Name, Identity: r.identity()})
		}
	}
	return out, nil
}

// Windows lists one application's windows.
func (a *Adapter) Windows(ctx context.Context, app computer.AppID) ([]computer.Window, error) {
	pid, err := pidOf(app)
	if err != nil {
		return nil, err
	}
	var res struct {
		Windows []windowRow `json:"windows"`
	}
	if err := a.call(ctx, toolListWindows, map[string]any{argPID: pid}, &res); err != nil {
		return nil, err
	}
	out := make([]computer.Window, 0, len(res.Windows))
	for _, w := range res.Windows {
		out = append(out, computer.Window{ID: w.ID.String(), Title: w.Title, Width: w.Width, Height: w.Height})
	}
	return out, nil
}

// Snapshot reads the window's accessibility tree; each element token is a ref.
func (a *Adapter) Snapshot(ctx context.Context, w computer.WindowRef, o computer.SnapshotOptions) (computer.Tree, error) {
	if o.MaxNodes <= 0 {
		o.MaxNodes = a.o.SnapshotMaxNodes
	}
	if o.MaxDepth <= 0 {
		o.MaxDepth = a.o.SnapshotMaxDepth
	}
	args, err := windowArgs(w)
	if err != nil {
		return computer.Tree{}, err
	}
	args[argScreenshot], args[argMaxElements], args[argMaxDepth] = false, o.MaxNodes, o.MaxDepth
	var res stateResult
	if err := a.call(ctx, toolWindowState, args, &res); err != nil {
		return computer.Tree{}, err
	}
	t := computer.Tree{Text: res.Tree}
	for _, e := range res.Elements {
		if e.Token != "" {
			t.Refs = append(t.Refs, e.Token)
		}
	}
	if res.Truncated {
		t.Text += "\n[truncated: the tree has more elements than this snapshot shows]"
	}
	if res.Degraded {
		t.Text += "\n[degraded: the application exposes an incomplete accessibility tree]"
	}
	return t, nil
}

// Screenshot is one image of the named window, never the whole screen.
func (a *Adapter) Screenshot(ctx context.Context, w computer.WindowRef) (computer.Image, error) {
	args, err := windowArgs(w)
	if err != nil {
		return computer.Image{}, err
	}
	args[argScreenshot], args[argMaxImageSide] = true, MaxImageDimension
	res, err := a.raw(ctx, toolWindowState, args)
	if err != nil {
		return computer.Image{}, err
	}
	for _, b := range res.Blocks {
		if b.Type != "image" {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(b.Data)
		if err != nil {
			return computer.Image{}, fmt.Errorf("%s: %s: the window image is not base64: %w", a.r.Driver, toolWindowState, err)
		}
		img := computer.Image{MIME: b.MIMEType, Data: data}
		// Size from the driver's own fields; only storage/attachments decodes images.
		var st stateResult
		if decode(res, &st) == nil && st.Width > 0 {
			img.Width, img.Height = st.Width, st.Height
		}
		return img, nil
	}
	return computer.Image{}, herr.Newf(computer.ReasonUnsupported, "%s returned no image of window %s", a.r.Driver, w.Window)
}

// Click delivers one click on a ref or a point of the window's screenshot.
func (a *Adapter) Click(ctx context.Context, w computer.WindowRef, t computer.Target) error {
	args, err := targetArgs(w, t)
	if err != nil {
		return err
	}
	return a.call(ctx, toolClick, args, nil)
}

// Type types text into a ref; at a point, it first clicks the point in the
// background so the text lands there; with neither, into the window's focus.
func (a *Adapter) Type(ctx context.Context, w computer.WindowRef, t computer.Target, text string) error {
	args, err := windowArgs(w)
	if err != nil {
		return err
	}
	args[argDelivery], args[argText] = background, text
	switch {
	case t.Ref != "":
		args[argToken] = t.Ref
	case t.X != 0 || t.Y != 0:
		// type_text has no point argument; focus the point the model chose.
		if err := a.Click(ctx, w, t); err != nil {
			return err
		}
	}
	return a.call(ctx, toolTypeText, args, nil)
}

// Key presses one key, or a chord ("cmd+s") as a hotkey. The plus key itself
// is "+" alone or the last key of a chord ("cmd++").
func (a *Adapter) Key(ctx context.Context, w computer.WindowRef, chord string) error {
	keys, err := chordKeys(chord)
	if err != nil {
		return err
	}
	args, err := windowArgs(w)
	if err != nil {
		return err
	}
	args[argDelivery] = background
	if len(keys) > 1 {
		args[argKeys] = keys
		return a.call(ctx, toolHotkey, args, nil)
	}
	args[argKey] = keys[0]
	return a.call(ctx, toolPressKey, args, nil)
}

// chordKeys splits a chord on "+", reading a trailing "+" as the plus key; a
// chord with an empty key is refused rather than sent to the driver.
func chordKeys(chord string) ([]string, error) {
	var keys []string
	switch {
	case chord == "+":
		return []string{"+"}, nil
	case strings.HasSuffix(chord, "++"):
		keys = append(strings.Split(strings.TrimSuffix(chord, "++"), "+"), "+")
	default:
		keys = strings.Split(chord, "+")
	}
	if slices.Contains(keys, "") {
		return nil, herr.Newf(computer.ReasonUnsupported, "key chord %q has an empty key", chord)
	}
	return keys, nil
}

// Scroll scrolls at a ref or a point: one driver call per moving axis, its
// direction from the sign of the delta.
func (a *Adapter) Scroll(ctx context.Context, w computer.WindowRef, t computer.Target, dx, dy int) error {
	for _, axis := range []struct {
		d        int
		neg, pos string
	}{{dy, "up", "down"}, {dx, "left", "right"}} {
		if axis.d == 0 {
			continue
		}
		args, err := targetArgs(w, t)
		if err != nil {
			return err
		}
		args[argDirection], args[argAmount] = direction(axis.d, axis.neg, axis.pos)
		if err := a.call(ctx, toolScroll, args, nil); err != nil {
			return err
		}
	}
	return nil
}

// Close makes the adapter unavailable, then stops the driver through
// Options.Stop. A stop that is not confirmed is returned, so the seam keeps the
// slot held; releasing again retries it.
func (a *Adapter) Close(ctx context.Context) error {
	a.Fail(a.r.Driver + " was unloaded")
	if a.o.Stop == nil {
		return nil
	}
	if err := a.o.Stop(ctx); err != nil {
		reason := fmt.Sprintf("%s was unloaded but its stop is not confirmed: %v", a.r.Driver, err)
		a.Fail(reason)
		return errors.New(reason)
	}
	return nil
}

func pidOf(app computer.AppID) (int, error) {
	pid, err := strconv.Atoi(string(app))
	if err != nil || pid <= 0 {
		return 0, herr.Newf(computer.ReasonStaleReference, "app %q is not a process id of this driver's listing", app)
	}
	return pid, nil
}

func windowArgs(w computer.WindowRef) (map[string]any, error) {
	pid, err := pidOf(w.App)
	if err != nil {
		return nil, err
	}
	var id any = w.Window
	if n, err := strconv.ParseInt(w.Window, 10, 64); err == nil {
		id = n
	}
	return map[string]any{argPID: pid, argWindow: id}, nil
}

func targetArgs(w computer.WindowRef, t computer.Target) (map[string]any, error) {
	args, err := windowArgs(w)
	if err != nil {
		return nil, err
	}
	args[argDelivery] = background
	if t.Ref != "" {
		args[argToken] = t.Ref
	} else {
		args[argX], args[argY] = t.X, t.Y
	}
	return args, nil
}

// call runs one recipe tool and decodes its result into out (nil discards it).
func (a *Adapter) call(ctx context.Context, tool string, args map[string]any, out any) error {
	res, err := a.raw(ctx, tool, args)
	if err != nil || out == nil {
		return err
	}
	if err := decode(res, out); err != nil {
		return fmt.Errorf("%s: %s: unexpected result: %w", a.r.Driver, tool, err)
	}
	return nil
}

// raw runs one recipe tool on the current driver; an unavailable adapter
// answers computer/unavailable and calls nothing.
func (a *Adapter) raw(ctx context.Context, tool string, args map[string]any) (conn.Result, error) {
	a.mu.Lock()
	d, st := a.d, a.status
	a.mu.Unlock()
	if d == nil || st.State != computer.StateAvailable {
		return conn.Result{}, computer.Unavailable(st.Reason)
	}
	b, err := json.Marshal(args)
	if err != nil {
		return conn.Result{}, err
	}
	var res conn.Result
	return res, a.callOn(ctx, d, tool, b, &res)
}

// callOn calls tool on d, refusing any tool outside the recipe, and maps the
// failure onto computer's codes. out is a *conn.Result for the raw result, or
// a value the result is decoded into.
func (a *Adapter) callOn(ctx context.Context, d Driver, tool string, args json.RawMessage, out any) error {
	if !slices.Contains(a.r.AllowTools(), tool) {
		return herr.Newf(computer.ReasonUnsupported, "the %s recipe does not allow the driver tool %s", a.r.Name, tool)
	}
	if a.o.Dispatched != nil {
		a.o.Dispatched(tool)
	}
	res, err := d.Call(ctx, tool, args)
	if err != nil {
		return a.mapErr(tool, err)
	}
	if p, ok := out.(*conn.Result); ok {
		*p = res
		return nil
	}
	return decode(res, out)
}

// mapErr maps a driver failure onto computer's codes: a driver that ended or
// is gone is computer/lost with the outcome unknown; a stale element token or
// a vanished window is computer/stale-reference; any other tool error is
// passed on as the driver's text.
func (a *Adapter) mapErr(tool string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s: %s: %w; input may have been delivered, observe before retrying", a.r.Driver, tool, err)
	}
	switch conn.KindOf(err) {
	case conn.ConnectionClosed, conn.ServerRestarted:
		return herr.Wrap(computer.ReasonLost, err, fmt.Sprintf(
			"%s ended during %s; whether the input was delivered is unknown, observe before retrying", a.r.Driver, tool))
	case conn.ServerUnavailable:
		return herr.Wrap(computer.ReasonUnavailable, err, a.r.Driver+" is not connected; nothing was sent")
	case conn.ToolError:
		msg := err.Error()
		low := strings.ToLower(msg)
		if strings.Contains(low, "stale") || strings.Contains(low, argToken) ||
			strings.Contains(low, "window") && (strings.Contains(low, "not found") || strings.Contains(low, "no window") || strings.Contains(low, "closed")) {
			return herr.Wrap(computer.ReasonStaleReference, err, fmt.Sprintf(
				"%s refused %s: the reference or window is no longer valid; list windows or take a new snapshot", a.r.Driver, tool))
		}
	}
	return fmt.Errorf("%s: %s: %w", a.r.Driver, tool, err)
}

// decode reads a result's structured content, else its first text block, as
// JSON into out.
func decode(res conn.Result, out any) error {
	if len(res.Structured) > 0 && string(res.Structured) != "null" {
		return json.Unmarshal(res.Structured, out)
	}
	for _, b := range res.Blocks {
		if b.Type == "text" {
			return json.Unmarshal([]byte(b.Text), out)
		}
	}
	return fmt.Errorf("no structured or text content")
}

package browsercdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/chromedp/cdproto/accessibility"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// waitPoll is how often WaitFor reads the page.
const waitPoll = 100 * time.Millisecond

// shotLimits admit a screenshot within the default bounds as it is: the seam's
// tools fit it to the model's budget.
var shotLimits = func() attachments.ImageLimits {
	l := attachments.DefaultImageLimits
	l.BudgetPixels, l.MaxLongEdge, l.TargetBytes = l.MaxPixels, l.MaxSide, int(l.MaxBytes)
	return l
}()

// snapshot is what a tab's last snapshot named: its refs' DOM nodes.
type snapshot struct{ refs map[string]cdp.BackendNodeID }

// shot is how a tab's last screenshot maps to its viewport.
type shot struct {
	scale float64 // image pixels per CSS pixel
	full  bool
}

// Tabs lists, opens, selects and closes tabs. Closing the last one opens an
// empty one first, as a browser with no tab ends.
func (s *session) Tabs(ctx context.Context, op browser.TabOp) ([]browser.Tab, error) {
	id := op.Tab
	if op.Action == browser.TabList || op.Action == browser.TabNew {
		id = ""
	}
	none := len(s.pages()) == 0
	var out []browser.Tab
	err := s.on(ctx, id, func(c context.Context, t *tab) error {
		switch op.Action {
		case browser.TabNew:
			if none {
				break // t is new already
			}
			n, err := s.newTab(c)
			if err != nil {
				return err
			}
			s.activate(c, n)
		case browser.TabSelect:
			s.activate(c, t)
		case browser.TabClose:
			if len(s.pages()) == 1 {
				if _, err := s.newTab(c); err != nil {
					return err
				}
			}
			if err := s.closeTab(c, t); err != nil {
				return err
			}
		}
		var err error
		out, err = s.list(c)
		return err
	})
	return out, err
}

func (s *session) activate(ctx context.Context, t *tab) {
	_, _ = chromedp.CallBrowser(ctx, target.ActivateTarget, target.ActivateTargetParams{TargetID: t.id})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.active = t.id
}

func (s *session) closeTab(ctx context.Context, t *tab) error {
	// The browser drops the tab's session with it, so ask on the browser's.
	if _, err := chromedp.CallBrowser(ctx, target.CloseTarget, target.CloseTargetParams{TargetID: t.id}); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tabs = slices.DeleteFunc(s.tabs, func(x *tab) bool { return x == t })
	if s.active == t.id && len(s.tabs) > 0 {
		s.active = s.tabs[len(s.tabs)-1].id
	}
	return nil
}

func (s *session) list(ctx context.Context) ([]browser.Tab, error) {
	infos, err := chromedp.Targets(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []browser.Tab
	for _, t := range s.tabs {
		b := browser.Tab{ID: string(t.id), URL: t.url, Active: t.id == s.active}
		if i := slices.IndexFunc(infos, func(i *target.Info) bool { return i.TargetID == t.id }); i >= 0 {
			b.URL, b.Title = infos[i].URL, infos[i].Title
		}
		out = append(out, b)
	}
	return out, ctx.Err()
}

// Page describes what the tab shows. Its URL is the browser's, not the page's
// word for it.
func (s *session) Page(ctx context.Context, id string) (browser.Page, error) {
	var p browser.Page
	err := s.on(ctx, id, func(c context.Context, t *tab) (err error) {
		p, _, err = s.page(c, t)
		return err
	})
	return p, err
}

func (s *session) page(ctx context.Context, t *tab) (browser.Page, contents, error) {
	h, err := chromedp.Call(ctx, page.GetNavigationHistory, cdp.Empty{})
	if err != nil {
		return browser.Page{}, contents{}, err
	}
	p := browser.Page{Tab: string(t.id)}
	if i := int(h.CurrentIndex); i >= 0 && i < len(h.Entries) {
		p.URL, p.Title = h.Entries[i].URL, h.Entries[i].Title
	}
	p.Origin, _ = tools.WebOrigin(p.URL)
	c, err := s.contents(ctx)
	p.HasCredentialField = len(c.credential) > 0 || c.foreign
	return p, c, err
}

// contents is what a walk of a page's documents found.
type contents struct {
	// frames are the documents this session can read, the top one first.
	frames []cdp.FrameID
	// credential are its password and one-time-code fields.
	credential map[cdp.BackendNodeID]bool
	// foreign says a cross-site frame has such a field, or could not be read.
	foreign bool
}

func (s *session) contents(ctx context.Context) (contents, error) {
	out := contents{credential: map[cdp.BackendNodeID]bool{}}
	doc, err := chromedp.Call(ctx, dom.GetDocument, dom.GetDocumentParams{Depth: new(int64(-1)), Pierce: new(true)})
	if err != nil {
		return out, err
	}
	out.frames = append(out.frames, "") // the top document
	s.walk(ctx, doc.Root, &out)
	return out, nil
}

func (s *session) walk(ctx context.Context, n *cdp.Node, out *contents) {
	if n == nil {
		return
	}
	if credential(n) {
		out.credential[n.BackendNodeID] = true
	}
	if n.ContentDocument != nil {
		out.frames = append(out.frames, n.FrameID)
	} else if n.FrameID != "" && strings.EqualFold(n.NodeName, "iframe") {
		out.foreign = out.foreign || s.foreignCredential(ctx, target.ID(n.FrameID))
	}
	for _, list := range [][]*cdp.Node{n.Children, n.ShadowRoots, {n.ContentDocument}} {
		for _, c := range list {
			s.walk(ctx, c, out)
		}
	}
}

// foreignCredential looks for a credential field in a cross-site frame, which
// has a DevTools session of its own. One that cannot be read counts as having it.
func (s *session) foreignCredential(ctx context.Context, id target.ID) bool {
	s.mu.Lock()
	fctx := s.frames[id]
	s.mu.Unlock()
	if fctx == nil {
		var err error
		if fctx, err = s.listen(ctx, id, frameWait, func(any) {}); err != nil {
			return true
		}
		s.mu.Lock()
		s.frames[id] = fctx
		s.mu.Unlock()
	}
	c, cancel := bound(fctx, ctx, frameWait)
	defer cancel()
	in, err := s.contents(c)
	return err != nil || in.foreign || len(in.credential) > 0
}

// credential reports whether n is a password or one-time-code input.
func credential(n *cdp.Node) bool {
	if !strings.EqualFold(n.NodeName, "input") {
		return false
	}
	for i := 0; i+1 < len(n.Attributes); i += 2 {
		name, value := strings.ToLower(n.Attributes[i]), strings.ToLower(n.Attributes[i+1])
		if name == "type" && strings.TrimSpace(value) == "password" {
			return true
		}
		if name == "autocomplete" && slices.ContainsFunc(strings.Fields(value), func(v string) bool {
			return v == "one-time-code" || v == "current-password" || v == "new-password"
		}) {
			return true
		}
	}
	return false
}

// Navigate opens url in the tab, after the guard has allowed it and each
// redirect.
func (s *session) Navigate(ctx context.Context, id, url string) (browser.Page, error) {
	var p browser.Page
	err := s.on(ctx, id, func(c context.Context, t *tab) error {
		// A request that is not of the web never pauses, so ask here too.
		if err := s.guard(c, browser.DocumentRequest{URL: url}); err != nil {
			return err
		}
		s.begin()
		s.mu.Lock()
		t.model = url
		s.mu.Unlock()
		r, err := chromedp.Call(c, page.Navigate, page.NavigateParams{URL: url})
		if err != nil {
			return err
		}
		if err := s.settle(c); err != nil {
			return err
		}
		if r.ErrorText != "" {
			return fmt.Errorf("browser: %s did not load: %s", url, r.ErrorText)
		}
		p, _, err = s.page(c, t)
		return err
	})
	return p, err
}

// Snapshot is the accessibility text of the tab's documents: named and
// actionable nodes, each actionable one with a ref minted for this snapshot.
func (s *session) Snapshot(ctx context.Context, id string, o browser.SnapshotOptions) (browser.Snapshot, error) {
	var out browser.Snapshot
	err := s.on(ctx, id, func(c context.Context, t *tab) error {
		p, in, err := s.page(c, t)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.minted++
		w := &writer{prefix: fmt.Sprintf("s%de", s.minted), max: o.MaxNodes, credential: in.credential, refs: map[string]cdp.BackendNodeID{}}
		s.mu.Unlock()
		for i, f := range in.frames {
			tree, err := chromedp.Call(c, accessibility.GetFullAXTree, accessibility.GetFullAXTreeParams{FrameID: f})
			if err != nil {
				if i == 0 {
					return err
				}
				continue // a frame that has gone since
			}
			w.tree(tree.Nodes)
		}
		out = browser.Snapshot{Page: p, Text: w.text.String(), Refs: w.order, Credential: w.secret, Truncated: w.truncated}
		s.mu.Lock()
		t.last = &snapshot{refs: w.refs}
		s.mu.Unlock()
		return nil
	})
	return out, err
}

// Screenshot is a PNG of the viewport or the whole page.
func (s *session) Screenshot(ctx context.Context, id string, o browser.ShotOptions) (browser.Image, error) {
	var img browser.Image
	err := s.on(ctx, id, func(c context.Context, t *tab) error {
		m, err := chromedp.Call(c, page.GetLayoutMetrics, cdp.Empty{})
		if err != nil {
			return err
		}
		// Not the image's width over the viewport's: the image includes a classic
		// scrollbar and the viewport's width does not.
		var scale float64
		if err := evaluate(c, "window.devicePixelRatio", &scale); err != nil {
			return err
		}
		if !o.FullPage {
			scale *= m.CSSVisualViewport.Scale // the pinch zoom, which a full page is without
		}
		r, err := chromedp.Call(c, page.CaptureScreenshot, page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatPng, CaptureBeyondViewport: new(o.FullPage)})
		if err != nil {
			return err
		}
		a, err := attachments.AdmitImage(c, r.Data, shotLimits)
		if err != nil {
			return fmt.Errorf("browser: the screenshot: %w", err)
		}
		img = browser.Image{MIME: a.MediaType, Data: a.Data, Width: a.Width, Height: a.Height}
		s.mu.Lock()
		t.shot = shot{scale: scale, full: o.FullPage}
		s.mu.Unlock()
		return nil
	})
	return img, err
}

func stale(ref string) error {
	return herr.Newf(browser.ReasonStaleReference, "element %q is not on the page any more; take a snapshot and use a ref from it", ref)
}

// node is ref's DOM node in the tab's last snapshot.
func (s *session) node(t *tab, ref string) (cdp.BackendNodeID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t.last != nil {
		if n, ok := t.last.refs[ref]; ok {
			return n, nil
		}
	}
	return 0, stale(ref)
}

// point is where input for tg goes, in CSS pixels of the viewport.
func (s *session) point(ctx context.Context, t *tab, tg browser.Target) (x, y float64, err error) {
	if tg.Ref != "" {
		n, err := s.node(t, tg.Ref)
		if err != nil {
			return 0, 0, err
		}
		if _, err := chromedp.Call(ctx, dom.ScrollIntoViewIfNeeded, dom.ScrollIntoViewIfNeededParams{BackendNodeID: n}); err != nil {
			return 0, 0, stale(tg.Ref)
		}
		q, err := chromedp.Call(ctx, dom.GetContentQuads, dom.GetContentQuadsParams{BackendNodeID: n})
		if err != nil {
			return 0, 0, stale(tg.Ref)
		}
		for _, quad := range q.Quads {
			if len(quad) == 8 && math.Abs((quad[4]-quad[0])*(quad[5]-quad[1])) >= 1 {
				return (quad[0] + quad[2] + quad[4] + quad[6]) / 4, (quad[1] + quad[3] + quad[5] + quad[7]) / 4, nil
			}
		}
		return 0, 0, herr.Newf(browser.ReasonStaleReference, "element %q has no visible area to act on; take a snapshot", tg.Ref)
	}
	s.mu.Lock()
	last := t.shot
	s.mu.Unlock()
	x, y = float64(tg.X), float64(tg.Y)
	if last.scale > 0 {
		x, y = x/last.scale, y/last.scale
	}
	m, err := chromedp.Call(ctx, page.GetLayoutMetrics, cdp.Empty{})
	if err != nil {
		return 0, 0, err
	}
	v := m.CSSVisualViewport
	if last.full {
		x, y = x-v.PageX, y-v.PageY
	}
	if x < 0 || y < 0 || x >= v.ClientWidth || y >= v.ClientHeight {
		return 0, 0, herr.Newf(browser.ReasonStaleReference, "point %d,%d is outside what the tab shows now; scroll to it and take a screenshot", tg.X, tg.Y)
	}
	return x, y, nil
}

// act runs an input on the tab and waits for what it caused.
func (s *session) act(ctx context.Context, id string, fn func(ctx context.Context, t *tab) error) error {
	return s.on(ctx, id, func(c context.Context, t *tab) error {
		s.begin()
		if err := fn(c, t); err != nil {
			return err
		}
		return s.settle(c)
	})
}

// Click presses and releases the left button on the target.
func (s *session) Click(ctx context.Context, id string, tg browser.Target) error {
	return s.act(ctx, id, func(c context.Context, t *tab) error { return s.click(c, t, tg) })
}

func (s *session) click(ctx context.Context, t *tab, tg browser.Target) error {
	x, y, err := s.point(ctx, t, tg)
	if err != nil {
		return err
	}
	for _, m := range []input.DispatchMouseEventParams{
		{Type: input.DispatchMouseEventTypeMouseMoved, X: x, Y: y},
		{Type: input.DispatchMouseEventTypeMousePressed, X: x, Y: y, Button: input.MouseButtonLeft, ClickCount: 1},
		{Type: input.DispatchMouseEventTypeMouseReleased, X: x, Y: y, Button: input.MouseButtonLeft, ClickCount: 1},
	} {
		if _, err := chromedp.Call(ctx, input.DispatchMouseEvent, m); err != nil {
			return err
		}
	}
	return nil
}

// Type puts text into the target, in place of what an element held, and with
// submit presses Enter after it. It reads the element again first: a page can
// turn a field into a credential field after the snapshot.
func (s *session) Type(ctx context.Context, id string, tg browser.Target, text string, submit bool) error {
	return s.act(ctx, id, func(c context.Context, t *tab) error {
		if tg.Ref == "" {
			if err := s.click(c, t, tg); err != nil {
				return err
			}
		} else {
			n, err := s.node(t, tg.Ref)
			if err != nil {
				return err
			}
			d, err := chromedp.Call(c, dom.DescribeNode, dom.DescribeNodeParams{BackendNodeID: n})
			if err != nil {
				return stale(tg.Ref)
			}
			if credential(d.Node) {
				return herr.New(browser.ReasonCredentialField, "typing into a password or one-time-code field is refused; ask the user to sign in by hand in the browser window")
			}
			if _, err := chromedp.Call(c, dom.Focus, dom.FocusParams{BackendNodeID: n}); err != nil {
				return stale(tg.Ref)
			}
			all := input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeRawKeyDown, Commands: []string{"selectAll"}}
			if _, err := chromedp.Call(c, input.DispatchKeyEvent, all); err != nil {
				return err
			}
		}
		if _, err := chromedp.Call(c, input.InsertText, input.InsertTextParams{Text: text}); err != nil {
			return err
		}
		if submit {
			return press(c, "Enter")
		}
		return nil
	})
}

// PressKey presses and releases a key.
func (s *session) PressKey(ctx context.Context, id, key string) error {
	return s.act(ctx, id, func(c context.Context, _ *tab) error { return press(c, key) })
}

func press(ctx context.Context, name string) error {
	k, mods, err := parseKey(name)
	if err != nil {
		return err
	}
	for _, e := range k.events(mods) {
		if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, e); err != nil {
			return err
		}
	}
	return nil
}

// Scroll turns the wheel over the target, or over the middle of the page.
func (s *session) Scroll(ctx context.Context, id string, tg browser.Target, dx, dy int) error {
	return s.act(ctx, id, func(c context.Context, t *tab) error {
		var x, y float64
		if tg == (browser.Target{}) {
			m, err := chromedp.Call(c, page.GetLayoutMetrics, cdp.Empty{})
			if err != nil {
				return err
			}
			x, y = m.CSSVisualViewport.ClientWidth/2, m.CSSVisualViewport.ClientHeight/2
		} else {
			var err error
			if x, y, err = s.point(c, t, tg); err != nil {
				return err
			}
		}
		// The typed parameters drop a zero delta, which Chrome requires.
		return chromedp.Do(c, chromedp.Func(func(ctx context.Context, tg *chromedp.Target) error {
			return tg.Call(ctx, input.DispatchMouseEvent.Method, map[string]any{"type": "mouseWheel", "x": x, "y": y, "deltaX": dx, "deltaY": dy}, nil)
		}))
	})
}

// WaitFor polls the page's text until cond holds or its timeout (callTimeout at
// most) ends.
func (s *session) WaitFor(ctx context.Context, id string, cond browser.Condition) error {
	return s.on(ctx, id, func(c context.Context, _ *tab) error {
		timeout := s.cfg.CallTimeout
		if cond.Timeout > 0 {
			timeout = min(timeout, cond.Timeout)
		}
		c, cancel := context.WithTimeout(c, timeout)
		defer cancel()
		for {
			var text string
			err := evaluate(c, "document.body ? document.body.innerText : ''", &text)
			if err == nil && strings.Contains(text, cond.Text) != cond.Gone {
				return nil
			}
			select {
			case <-c.Done():
				if errors.Is(ctx.Err(), context.Canceled) {
					return ctx.Err()
				}
				what := "did not appear"
				if cond.Gone {
					what = "was still there"
				}
				return fmt.Errorf("browser: %q %s within %v", cond.Text, what, timeout)
			case <-s.lost:
				return errLost()
			case <-time.After(waitPoll):
			}
		}
	})
}

// actionable are the roles an input can act on, besides whatever has focus.
var actionable = map[string]bool{
	"button": true, "link": true, "textbox": true, "searchbox": true, "checkbox": true, "radio": true, "combobox": true,
	"listbox": true, "option": true, "menuitem": true, "menuitemcheckbox": true, "menuitemradio": true, "tab": true,
	"switch": true, "slider": true, "spinbutton": true, "treeitem": true,
}

// writer writes accessibility trees as an indented list of at most max nodes.
type writer struct {
	prefix     string
	max        int
	credential map[cdp.BackendNodeID]bool
	values     []string // what the credential fields of the current tree hold

	text      strings.Builder
	written   int
	truncated bool
	refs      map[string]cdp.BackendNodeID
	order     []string
	secret    []string
}

func (w *writer) tree(nodes []*accessibility.Node) {
	byID := make(map[accessibility.NodeID]*accessibility.Node, len(nodes))
	for _, n := range nodes {
		byID[n.NodeID] = n
	}
	w.values = nil
	for _, n := range nodes {
		if v := words(n.Value); v != "" && w.credential[n.BackendDOMNodeID] {
			w.values = append(w.values, v)
		}
	}
	for _, n := range nodes {
		if byID[n.ParentID] == nil {
			w.node(byID, n, 0, "")
		}
	}
}

func (w *writer) node(byID map[accessibility.NodeID]*accessibility.Node, n *accessibility.Node, depth int, parent string) {
	if w.truncated {
		return
	}
	role, name := str(n.Role), words(n.Name)
	if role == "InlineTextBox" {
		return
	}
	// A name computed from content, a heading's or a label's, includes the value
	// of a field in it. The content's own text is still written.
	if role != "StaticText" && slices.ContainsFunc(w.values, func(v string) bool { return strings.Contains(name, v) }) {
		name = ""
	}
	acts := !n.Ignored && role != "RootWebArea" && role != "Iframe" && n.BackendDOMNodeID != 0 && (actionable[role] || focusable(n))
	if !n.Ignored && (acts || name != "" && !(role == "StaticText" && name == parent)) {
		if w.max > 0 && w.written >= w.max {
			w.truncated = true
			return
		}
		w.written++
		w.line(n, depth, role, name, acts)
		depth, parent = depth+1, name
	}
	if w.credential[n.BackendDOMNodeID] {
		return // its children are the text of its value
	}
	for _, id := range n.ChildIDs {
		if c := byID[id]; c != nil {
			w.node(byID, c, depth, parent)
		}
	}
}

func (w *writer) line(n *accessibility.Node, depth int, role, name string, acts bool) {
	fmt.Fprintf(&w.text, "%s- %s", strings.Repeat("  ", depth), role)
	if name != "" {
		fmt.Fprintf(&w.text, " %q", name)
	}
	secret := w.credential[n.BackendDOMNodeID]
	if acts {
		ref := fmt.Sprintf("%s%d", w.prefix, len(w.order)+1)
		w.refs[ref] = n.BackendDOMNodeID
		w.order = append(w.order, ref)
		if secret {
			w.secret = append(w.secret, ref)
		}
		fmt.Fprintf(&w.text, " [ref=%s]", ref)
	}
	if v := str(n.Value); v != "" && !secret {
		fmt.Fprintf(&w.text, ": %q", v)
	}
	w.text.WriteByte('\n')
}

func focusable(n *accessibility.Node) bool {
	return slices.ContainsFunc(n.Properties, func(p *accessibility.Property) bool {
		var on bool
		return p.Name == accessibility.PropertyNameFocusable && p.Value != nil && decode(p.Value.Value, &on) == nil && on
	})
}

// words is an accessibility value as text, with its white space collapsed.
func words(v *accessibility.Value) string { return strings.Join(strings.Fields(str(v)), " ") }

// str is an accessibility value as text.
func str(v *accessibility.Value) string {
	if v == nil || len(v.Value) == 0 {
		return ""
	}
	var s string
	if decode(v.Value, &s) == nil {
		return s
	}
	return string(v.Value)
}

// decode reads a protocol value into out; an absent one leaves it alone.
func decode(raw []byte, out any) error {
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

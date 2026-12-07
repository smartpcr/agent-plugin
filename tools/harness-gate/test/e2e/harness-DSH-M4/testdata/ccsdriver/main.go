// Command ccsdriver is the operator command of the Stage 10.3 e2e suite
// (tools/harness-gate/test/e2e/harness-DSH-M4): it drives the composer island of
// DH-E-LEXICAL-1 in the pinned Chromium or, with -engine firefox, in Firefox
// over Marionette (firefox.go), and writes the scenario's composerReport; and
// the plan review of DH-E-JOBS-5 (jobs5.go).
// The suite builds it with "go build -overlay" inside src/harness, so it never
// sits in the product tree.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// report is the scenario's composerReport (ui_chat_composer_scenario_test.go),
// the fields of DH-E-LEXICAL-1.
type report struct {
	Session             string   `json:"session"`
	ModuleOrigins       []string `json:"moduleOrigins"`
	Violations          []string `json:"violations"`
	ChipLabels          []string `json:"chipLabels"`
	CaretAfterChip      bool     `json:"caretAfterChip"`
	ChipRemoved         bool     `json:"chipRemoved"`
	UndoRestored        bool     `json:"undoRestored"`
	RedoRemoved         bool     `json:"redoRemoved"`
	PasteMarkupElements int      `json:"pasteMarkupElements"`
	PasteOneUndo        bool     `json:"pasteOneUndo"`
	ComposedTimes       int      `json:"composedTimes"`
	SentComposing       int      `json:"sentComposing"`
	BeforeReloadText    string   `json:"beforeReloadText"`
	BeforeReloadChips   []string `json:"beforeReloadChips"`
	ReloadText          string   `json:"reloadText"`
	ReloadChips         []string `json:"reloadChips"`
	DraftCleared        bool     `json:"draftCleared"`
	CaretAboveKeyboard  bool     `json:"caretAboveKeyboard"`
	Zoomed              bool     `json:"zoomed"`
	TablePassed         bool     `json:"tablePassed"`
	// Table is each DH-T-LEXICAL-1 row as the page answered it, for the kept log.
	Table []string `json:"table,omitempty"`
}

// page is the browser a driver works: the pinned Chromium (chromium) or
// Firefox over Marionette (firefox.go). Press takes a chromedp kb key.
type page interface {
	Navigate(url string) error
	Eval(expr string) (json.RawMessage, error)
	Click(sel string) error
	Press(key string) error
	PressChord(chord string) error
	// Insert inserts s at the caret as text that comes from no key press.
	Insert(s string) error
	// Compose runs an input method's composition of reading, then of the
	// candidate word, which Enter confirms.
	Compose(reading, word string) error
	// Touch turns touch emulation with a phone's on-screen keyboard on or off.
	Touch(on bool) error
	// Paste pastes a clipboard holding html and text at the caret.
	Paste(html, text string) error
	Requests() []browser.Request
}

type driver struct {
	b      *browser.Browser // the Chromium of p, nil in Firefox
	p      page
	route  string
	model  string
	origin string
	trace  []string
	// feedback and nudge are the plan phase's texts (planTexts).
	feedback, nudge string
}

const (
	// ready scrolls the composer into view first: islands load as they come
	// into view, and on a taller page the composer starts below the fold.
	ready   = `(document.querySelector('dsh-composer')?.scrollIntoView({block: 'end'}), !!document.querySelector('dsh-composer[data-ready="yes"] #composer-editor') && document.querySelector('#ui-state')?.dataset.state === 'live')`
	text    = `document.querySelector('#composer-text').value`
	chips   = `[...document.querySelectorAll('#composer-editor [data-chip]')].map((n) => n.textContent)`
	tokenJS = `JSON.parse(document.body.getAttribute('hx-headers') || '{}')['X-DSH-Token']`
	// newSession registers the workspace %s and starts a session in it on route
	// %s and model %s ("" the home's default), as the page's own form does.
	newSession = `(async (dir, route, model) => {
  const h = { 'X-DSH-Token': ` + tokenJS + `, 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' };
  const ws = await (await fetch('/workspaces', { method: 'POST', headers: h, body: 'path=' + encodeURIComponent(dir) })).json();
  const r = await fetch('/sessions', { method: 'POST', headers: h, body: 'workspace=' + encodeURIComponent(ws.id) + (route ? '&route=' + encodeURIComponent(route) : '') + (model ? '&model=' + encodeURIComponent(model) : '') + '&requestId=ccs-' + Date.now() });
  const t = await r.text();
  try { const s = JSON.parse(t); if (s.session) return s.session; } catch (e) {}
  return 'ERR ' + r.status + ' ' + t;
})(%s, %s, %s)`
	// pasteHTML and pasteText are the clipboard a paste of markup carries.
	pasteHTML = `<b class="ccs-paste">bold</b><img class="ccs-paste" src="data:,"><a class="ccs-paste" href="#">link</a>`
	pasteText = "bold link"
	// caret is where the caret is against the visible viewport. Both sides are
	// compared in layout units (1/60 CSS pixel, the finest position Firefox
	// lays out; Chromium's 1/64 rounds the same): the editor scrolls the caret
	// to the viewport's very edge, and adding the viewport's fractional offset
	// in floating point misses that edge by about 1e-5 px. A caret one layout
	// unit outside the viewport still fails.
	caret = `(() => { const s = getSelection(); if (!s.rangeCount) return { ok: false, scale: visualViewport.scale };
  const r = s.getRangeAt(0).getClientRects()[0] || s.getRangeAt(0).startContainer.parentElement.getBoundingClientRect();
  const u = (x) => Math.round(x * 60);
  const v = visualViewport; return { ok: u(r.bottom) <= u(v.offsetTop + v.height) && u(r.top) >= u(v.offsetTop), scale: v.scale, at: [r.top, r.bottom, v.offsetTop, v.height] }; })()`
)

func main() {
	if len(os.Args) >= 2 && (os.Args[1] == "jobs5" || os.Args[1] == "uiconv6") {
		jobs5Main(os.Args[1], os.Args[2:])
		return
	}
	if len(os.Args) < 2 || os.Args[1] != "lexical1" {
		fmt.Fprintln(os.Stderr, "usage: ccsdriver lexical1|jobs5|uiconv6 -signin F ... -keep K -out O")
		os.Exit(2)
	}
	f := flag.NewFlagSet("lexical1", flag.ExitOnError)
	signIn := f.String("signin", "", "the file holding the launch link")
	workspace := f.String("workspace", "", "the scenario's workspace")
	token := f.String("token", "", "the mention token the pick yields")
	browserPath := f.String("browser", "", "the pinned Chromium")
	keep := f.String("keep", "", "where a failed run's evidence is kept")
	out := f.String("out", "", "the report file")
	_ = f.String("origin", "", "the host's origin (read from the link)")
	_ = f.String("file", "", "the picked file")
	route := f.String("route", "", "the route the session runs on")
	model := f.String("model", "", "the model of that route")
	engine := f.String("engine", "chromium", "chromium, or firefox driven over Marionette")
	_ = f.Parse(os.Args[2:])
	var r report
	with := withBrowser
	if *engine == "firefox" {
		with = withFirefox
	}
	trace, err := with(*signIn, *browserPath, filepath.Join(*keep, "profile"), *keep, *route, *model, &r.Violations, &r.ModuleOrigins,
		func(d *driver, link string) error { return d.run(&r, link, *workspace, *token) })
	finish(*keep, "ccsdriver.log", trace, err, r, *out)
}
func (d *driver) log(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	d.trace = append(d.trace, line)
	fmt.Fprintln(os.Stderr, "ccsdriver:", line)
}

func (d *driver) eval(expr string, v any) error {
	raw, err := d.p.Eval(expr)
	if err != nil {
		return fmt.Errorf("%s: %w", expr, err)
	}
	return json.Unmarshal(raw, v)
}

func (d *driver) until(within time.Duration, what, cond string) error {
	end := time.Now().Add(within)
	for {
		var ok bool
		if d.eval("!!("+cond+")", &ok) == nil && ok {
			return nil
		}
		if time.Now().After(end) {
			var seen string
			_ = d.eval(`JSON.stringify({menu: (document.querySelector('#composer-menu') || {}).outerHTML || null, text: (document.querySelector('#composer-text') || {}).value,
  defined: !!customElements.get('dsh-composer'), ready: (document.querySelector('dsh-composer') || {dataset: {}}).dataset.ready || null,
  editor: !!document.querySelector('#composer-editor'), state: (document.querySelector('#ui-state') || {dataset: {}}).dataset.state || null,
  modules: performance.getEntriesByType('resource').filter((e) => e.initiatorType === 'script' || /\.m?js/.test(e.name)).map((e) => e.name.replace(location.origin, '') + ' ' + e.responseStatus)})`, &seen)
			return fmt.Errorf("%s: %s did not hold within %s; the page held %s", what, cond, within, seen)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (d *driver) insert(s string) error { return d.p.Insert(s) }

// key presses chord ("ctrl+z", "ctrl+shift+z") and waits past the history's
// merge window, so each gesture is a step of its own.
func (d *driver) key(chord string) error {
	if err := d.p.PressChord(chord); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond)
	return nil
}

func (d *driver) state() (string, []string, error) {
	var t string
	var c []string
	if err := d.eval(text, &t); err != nil {
		return "", nil, err
	}
	return t, c, d.eval(chips, &c)
}

// prompts is how many prompts the page posted so far.
func (d *driver) prompts() int {
	n := 0
	for _, q := range d.p.Requests() {
		if q.Method == "POST" && strings.HasSuffix(strings.SplitN(q.URL, "?", 2)[0], "/prompt") {
			n++
		}
	}
	return n
}

func (d *driver) run(r *report, link, workspace, token string) error {
	// (1) sign in, open a session and focus the composer.
	if err := d.p.Navigate(link); err != nil {
		return errors.New("the browser could not open the launch link") // err would quote the token
	}
	if err := d.until(time.Minute, "signed in", `document.body && document.body.hasAttribute('hx-headers')`); err != nil {
		return err
	}
	ws, _ := json.Marshal(workspace)
	if err := d.eval(fmt.Sprintf(newSession, ws, jsString(d.route), jsString(d.model)), &r.Session); err != nil {
		return err
	}
	if !strings.HasPrefix(r.Session, "ses_") {
		return fmt.Errorf("starting a session: %s", r.Session)
	}
	if err := d.open(r.Session); err != nil {
		return err
	}
	// (2) "@" and part of the file name, a keyboard pick, text after it.
	// Files complete by path prefix: the token less its last six characters.
	if len(token) < 8 {
		return fmt.Errorf("token %q is too short to type a prefix of", token)
	}
	if err := d.insert(token[:len(token)-6]); err != nil {
		return err
	}
	if err := d.until(30*time.Second, "the mention menu", `[...document.querySelectorAll('#composer-menu [role=option]')].some((o) => o.dataset.token === `+jsString(token)+`)`); err != nil {
		return err
	}
	var at int
	_ = d.eval(`[...document.querySelectorAll('#composer-menu [role=option]')].findIndex((o) => o.dataset.token === `+jsString(token)+`)`, &at)
	for range at {
		if err := d.p.Press(kb.ArrowDown); err != nil {
			return err
		}
	}
	if err := d.key("enter"); err != nil {
		return err
	}
	t, c, err := d.state()
	if err != nil {
		return err
	}
	var pos int
	_ = d.eval(`document.querySelector('#composer-text').selectionEnd`, &pos)
	r.ChipLabels = c
	r.CaretAfterChip = strings.Contains(t, token) && pos >= strings.Index(t, token)+len(token)
	d.log("pick: text %q chips %q caret %d", t, c, pos)
	const after = "please review"
	if err := d.insert(after); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond)
	// (3) Backspace at the chip's edge, undo, redo; a second undo keeps the
	// chip for the send.
	for range len(" " + after) {
		if err := d.p.Press(kb.ArrowLeft); err != nil {
			return err
		}
		time.Sleep(30 * time.Millisecond)
	}
	// The editor reads the moved selection on selectionchange, after the keys.
	time.Sleep(400 * time.Millisecond)
	if err := d.key("backspace"); err != nil {
		return err
	}
	t, c, _ = d.state()
	r.ChipRemoved = len(c) == 0 && !strings.Contains(t, token) && strings.Contains(t, after)
	d.log("backspace: %q %q", t, c)
	if err := d.key("ctrl+z"); err != nil {
		return err
	}
	t, c, _ = d.state()
	r.UndoRestored = len(c) == 1 && strings.Contains(t, token)
	d.log("undo: %q %q", t, c)
	if err := d.key("ctrl+shift+z"); err != nil {
		return err
	}
	t, c, _ = d.state()
	r.RedoRemoved = len(c) == 0 && !strings.Contains(t, token)
	d.log("redo: %q %q", t, c)
	if err := d.key("ctrl+z"); err != nil {
		return err
	}
	// (4) a paste of markup, then undo.
	if err := d.p.Press(kb.End); err != nil {
		return err
	}
	pre, _, _ := d.state()
	if err := d.p.Paste(pasteHTML, pasteText); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond)
	pasted, _, _ := d.state()
	_ = d.eval(`document.querySelectorAll('#composer-editor .ccs-paste, #composer-editor b, #composer-editor img, #composer-editor a').length`, &r.PasteMarkupElements)
	if err := d.key("ctrl+z"); err != nil {
		return err
	}
	undone, _, _ := d.state()
	r.PasteOneUndo = pasted != pre && strings.Contains(pasted, "bold link") && undone == pre
	d.log("paste: %q -> %q -> undo %q", pre, pasted, undone)
	// (5) a word composed with the input method, confirmed with Enter.
	if err := d.compose("ni hao", "你好"); err != nil {
		return err
	}
	time.Sleep(time.Second)
	t, _, _ = d.state()
	r.ComposedTimes = strings.Count(t, "你好")
	r.SentComposing = d.prompts()
	d.log("composed: %q, %d prompts", t, r.SentComposing)
	// (6) reload once the draft is saved.
	time.Sleep(2 * time.Second)
	if r.BeforeReloadText, r.BeforeReloadChips, err = d.state(); err != nil {
		return err
	}
	if err := d.open(r.Session); err != nil {
		return err
	}
	if r.ReloadText, r.ReloadChips, err = d.state(); err != nil {
		return err
	}
	// (7) Enter sends.
	if err := d.p.Click("#composer-editor"); err != nil {
		return err
	}
	if err := d.p.Press(kb.End); err != nil {
		return err
	}
	if err := d.p.Press(kb.Enter); err != nil {
		return err
	}
	r.DraftCleared = d.until(30*time.Second, "the draft clears", text+` === '' && !document.querySelector('#composer-editor [data-chip]')`) == nil
	var answered []string
	for _, q := range d.p.Requests() {
		if strings.Contains(q.URL, "/prompt") || strings.Contains(q.URL, "/draft") {
			answered = append(answered, fmt.Sprintf("%s %s %d %s", q.Method, q.URL[len(d.origin):], q.Status, q.Failed))
		}
	}
	d.log("sent: %d prompts, cleared %v; %q", d.prompts(), r.DraftCleared, answered)
	// (8) touch with an on-screen keyboard: a draft long enough to scroll,
	// edited at its end. The send moved the focus off the editor.
	if err := d.focus(); err != nil {
		return err
	}
	if err := d.touch(r); err != nil {
		return err
	}
	// The trigger-detection table of DH-T-LEXICAL-1.
	if err := d.focus(); err != nil {
		return err
	}
	return d.table(r)
}

// focus puts the caret in the editor once the page is ready.
func (d *driver) focus() error {
	if err := d.until(time.Minute, "the composer", ready); err != nil {
		return err
	}
	if err := d.p.Click("#composer-editor"); err != nil {
		return err
	}
	return d.until(10*time.Second, "the editor focused", `document.activeElement === document.querySelector('#composer-editor')`)
}

func (d *driver) open(sid string) error {
	if err := d.p.Navigate(d.origin + "/sessions/" + sid); err != nil {
		return err
	}
	if err := d.until(time.Minute, "session "+sid, ready); err != nil {
		return err
	}
	return d.p.Click("#composer-editor")
}

func (d *driver) compose(reading, word string) error { return d.p.Compose(reading, word) }

// chromium is the page of the pinned Chromium.
type chromium struct{ *browser.Browser }

func (c chromium) Eval(expr string) (json.RawMessage, error) {
	return browser.Eval[json.RawMessage](c.Browser, expr)
}

func (c chromium) Insert(s string) error {
	_, err := chromedp.Call(c.CCSContext(), input.InsertText, input.InsertTextParams{Text: s})
	return err
}

func (c chromium) Requests() []browser.Request { return c.Evidence().Requests }

// Paste fires a paste at the editor, as a clipboard would.
func (c chromium) Paste(html, text string) error {
	_, err := c.Eval(fmt.Sprintf(`(() => { const d = new DataTransfer(); d.setData('text/html', %s); d.setData('text/plain', %s);
  document.querySelector('#composer-editor').dispatchEvent(new ClipboardEvent('paste', { clipboardData: d, bubbles: true, cancelable: true }));
  return true; })()`, jsString(html), jsString(text)))
	return err
}

// Compose sets the reading, then the candidate, as the composition; Enter
// (key code 229, as while composing) confirms it.
func (c chromium) Compose(reading, word string) error {
	ctx := c.CCSContext()
	for _, s := range []string{reading, word} {
		n := int64(len([]rune(s)))
		if _, err := chromedp.Call(ctx, input.ImeSetComposition, input.ImeSetCompositionParams{Text: s, SelectionStart: n, SelectionEnd: n}); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
	}
	if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeRawKeyDown, Key: "Enter", Code: "Enter", WindowsVirtualKeyCode: 229}); err != nil {
		return err
	}
	if _, err := chromedp.Call(ctx, input.InsertText, input.InsertTextParams{Text: word}); err != nil {
		return err
	}
	_, err := chromedp.Call(ctx, input.DispatchKeyEvent, input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeKeyUp, Key: "Enter", Code: "Enter", WindowsVirtualKeyCode: 13})
	return err
}

// Touch emulates a phone whose on-screen keyboard took the lower 340 of its
// 844 pixels.
func (c chromium) Touch(on bool) error {
	ctx := c.CCSContext()
	if _, err := chromedp.Call(ctx, emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: on, MaxTouchPoints: 5}); err != nil {
		return err
	}
	if !on {
		_, err := chromedp.Call(ctx, emulation.ClearDeviceMetricsOverride, cdp.Empty{})
		return err
	}
	_, err := chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{Width: 390, Height: 504, DeviceScaleFactor: 3, Mobile: true})
	return err
}

func (d *driver) touch(r *report) error {
	if err := d.p.Touch(true); err != nil {
		return err
	}
	for i := range 40 {
		if err := d.insert(fmt.Sprintf("line %d of a long draft\n", i)); err != nil {
			return err
		}
	}
	if err := d.insert("end"); err != nil {
		return err
	}
	time.Sleep(500 * time.Millisecond)
	var v struct {
		OK    bool      `json:"ok"`
		Scale float64   `json:"scale"`
		At    []float64 `json:"at"`
	}
	if err := d.eval(caret, &v); err != nil {
		return err
	}
	r.CaretAboveKeyboard, r.Zoomed = v.OK, v.Scale != 1
	d.log("touch: caret visible %v, scale %v, caret top/bottom and viewport top/height %v", v.OK, v.Scale, v.At)
	return d.p.Touch(false)
}

// table runs the trigger-detection rows: what is typed, and the completion the
// page asks for ("" none). A dismissed token asks nothing more once Escape shut it.
func (d *driver) table(r *report) error {
	rows := []struct{ typed, want string }{
		{"@compo", "mention?q=compo"},
		{"see @compo", "mention?q=compo"},
		{"mail@compo", ""},
		{"/he", "command?q=he"},
		{"say /he", ""},
		{"看 @笔记", "mention?q=" + url.QueryEscape("笔记")},
		{"看@笔记", ""},
		{"@compo\x1b", "mention?q=compo"},
	}
	r.TablePassed = true
	for _, row := range rows {
		if err := d.key("ctrl+a"); err != nil {
			return err
		}
		if err := d.key("backspace"); err != nil {
			return err
		}
		before := len(d.p.Requests())
		typed, dismiss := strings.CutSuffix(row.typed, "\x1b")
		if err := d.insert(typed); err != nil {
			return err
		}
		time.Sleep(600 * time.Millisecond)
		var asked []string
		if dismiss {
			if err := d.key("escape"); err != nil {
				return err
			}
			var open bool
			_ = d.eval(`!document.querySelector('#composer-menu').hidden`, &open)
			if open {
				asked = append(asked, "menu open after Escape")
			}
			time.Sleep(600 * time.Millisecond)
		}
		for _, q := range d.p.Requests()[before:] {
			if _, c, ok := strings.Cut(q.URL, "/completions/"); ok {
				asked = append(asked, c)
			}
		}
		want := []string{}
		if row.want != "" {
			want = []string{row.want}
		}
		pass := slices.Equal(slices.Compact(asked), want)
		r.TablePassed = r.TablePassed && pass
		r.Table = append(r.Table, fmt.Sprintf("%q: asked %q, want %q: %v", row.typed, asked, want, pass))
		d.log("table: %s", r.Table[len(r.Table)-1])
	}
	return nil
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

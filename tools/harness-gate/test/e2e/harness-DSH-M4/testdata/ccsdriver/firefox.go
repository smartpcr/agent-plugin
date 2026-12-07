package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/chromedp/kb"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// firefox is the page of Firefox, driven over Marionette (the protocol the
// browser serves itself; no geckodriver). The input method is Gecko's own
// nsITextInputProcessor, run in the browser's chrome: it raises the trusted
// composition and key events an operating-system input method raises. The
// requests and policy violations are recorded in the chrome as well, over
// every navigation (watch).
type firefox struct {
	conn net.Conn
	r    *bufio.Reader
	id   int
}

// watch runs once in the chrome: it records every HTTP request the browser
// makes, with its method and whether it loads a script, and every policy
// violation the console reports, and starts an input transaction on the window.
const watch = `const w = window;
if (!w.__ccs) {
  w.__ccs = { req: [], csp: [] };
  w.__ccs.obs = { observe(s) { const ch = s.QueryInterface(Ci.nsIHttpChannel);
    w.__ccs.req.push({ Method: ch.requestMethod, URL: ch.URI.spec, Type: ch.loadInfo.externalContentPolicyType === Ci.nsIContentPolicy.TYPE_SCRIPT ? 'Script' : '' }); } };
  Services.obs.addObserver(w.__ccs.obs, 'http-on-modify-request');
  w.__ccs.con = { observe(m) { if (m instanceof Ci.nsIScriptError && /CSP/i.test(m.category + ' ' + m.errorMessage)) w.__ccs.csp.push(m.errorMessage + ' ' + m.sourceName); } };
  Services.console.registerListener(w.__ccs.con);
  w.__ccs.tip = Cc['@mozilla.org/text-input-processor;1'].createInstance(Ci.nsITextInputProcessor);
}
if (!w.__ccs.tip.beginInputTransactionForTests(w)) throw new Error('no input transaction');
return true;`

func withFirefox(signIn, browserPath, profile, keep, route, model string, violations, origins *[]string, fn func(d *driver, link string) error) (trace []string, err error) {
	link, err := os.ReadFile(signIn)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimSpace(string(link)))
	if err != nil {
		return nil, errors.New("the sign-in file holds no link")
	}
	_ = os.RemoveAll(profile)
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return nil, err
	}
	prefs := `user_pref("marionette.port", 0);
user_pref("browser.shell.checkDefaultBrowser", false);
user_pref("intl.accept_languages", "en-US");
user_pref("dom.meta-viewport.enabled", true);
`
	if err := os.WriteFile(filepath.Join(profile, "user.js"), []byte(prefs), 0o600); err != nil {
		return nil, err
	}
	cmd := exec.Command(browserPath, "-marionette", "-remote-allow-system-access", "-headless", "-no-remote", "-new-instance", "-profile", profile)
	cmd.Env = append(os.Environ(), "MOZ_CRASHREPORTER_DISABLE=1")
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	f, err := dialMarionette(profile, exited)
	if err != nil {
		_ = cmd.Process.Kill()
		return nil, err
	}
	d := &driver{p: f, origin: u.Scheme + "://" + u.Host, route: route, model: model}
	defer func() {
		trace = d.trace
		var ev struct{ CSP []string }
		if raw, cerr := f.chrome(`return { CSP: window.__ccs.csp };`); cerr == nil {
			_ = json.Unmarshal(raw, &ev)
		}
		*violations = append(*violations, ev.CSP...)
		for _, q := range f.Requests() {
			if o, perr := url.Parse(q.URL); q.Type == "Script" && perr == nil && !strings.Contains(strings.Join(*origins, " "), o.Scheme+"://"+o.Host) {
				*origins = append(*origins, o.Scheme+"://"+o.Host)
			}
		}
		if err != nil {
			if raw, serr := f.send("WebDriver:TakeScreenshot", map[string]any{"full": true}); serr == nil {
				var s struct{ Value string }
				_ = json.Unmarshal(raw, &s)
				trace = append(trace, "screenshot kept: "+filepath.Join(keep, "firefox.png.b64"))
				_ = os.WriteFile(filepath.Join(keep, "firefox.png.b64"), []byte(s.Value), 0o600)
			}
		}
		_, _ = f.send("Marionette:Quit", map[string]any{"flags": []string{"eForceQuit"}})
		_ = f.conn.Close()
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
		}
	}()
	if _, err := f.chrome(watch); err != nil {
		return nil, err
	}
	return nil, fn(d, u.String())
}

// dialMarionette connects to the Marionette port Firefox writes into its
// profile and starts a session.
func dialMarionette(profile string, exited <-chan struct{}) (*firefox, error) {
	end := time.Now().Add(time.Minute)
	for {
		if b, err := os.ReadFile(filepath.Join(profile, "MarionetteActivePort")); err == nil && len(strings.TrimSpace(string(b))) > 0 {
			conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strings.TrimSpace(string(b)), 10*time.Second)
			if err != nil {
				return nil, err
			}
			f := &firefox{conn: conn, r: bufio.NewReader(conn)}
			if _, err := f.read(); err != nil { // the server's hello
				return nil, err
			}
			_, err = f.send("WebDriver:NewSession", map[string]any{"capabilities": map[string]any{"alwaysMatch": map[string]any{"pageLoadStrategy": "normal"}}})
			return f, err
		}
		select {
		case <-exited:
			return nil, errors.New("Firefox exited before it served Marionette")
		case <-time.After(200 * time.Millisecond):
		}
		if time.Now().After(end) {
			return nil, errors.New("Firefox served no Marionette port within a minute")
		}
	}
}

func (f *firefox) read() ([]byte, error) {
	n, err := f.r.ReadString(':')
	if err != nil {
		return nil, err
	}
	size, err := strconv.Atoi(n[:len(n)-1])
	if err != nil {
		return nil, fmt.Errorf("marionette: bad frame length %q", n)
	}
	buf := make([]byte, size)
	_, err = io.ReadFull(f.r, buf)
	return buf, err
}

// send runs one Marionette command and returns its result.
func (f *firefox) send(name string, params any) (json.RawMessage, error) {
	f.id++
	msg, _ := json.Marshal([]any{0, f.id, name, params})
	_ = f.conn.SetDeadline(time.Now().Add(3 * time.Minute))
	if _, err := fmt.Fprintf(f.conn, "%d:%s", len(msg), msg); err != nil {
		return nil, err
	}
	for {
		raw, err := f.read()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		var resp []json.RawMessage
		if err := json.Unmarshal(raw, &resp); err != nil || len(resp) != 4 {
			return nil, fmt.Errorf("%s: bad response %.200s", name, raw)
		}
		if id, _ := strconv.Atoi(string(resp[1])); id != f.id {
			continue
		}
		if string(resp[2]) != "null" {
			var e struct{ Error, Message string }
			_ = json.Unmarshal(resp[2], &e)
			return nil, fmt.Errorf("%s: %s: %s", name, e.Error, e.Message)
		}
		return resp[3], nil
	}
}

func (f *firefox) script(body string, args ...any) (json.RawMessage, error) {
	if args == nil {
		args = []any{}
	}
	raw, err := f.send("WebDriver:ExecuteScript", map[string]any{"script": body, "args": args})
	if err != nil {
		return nil, err
	}
	var v struct{ Value json.RawMessage }
	return v.Value, json.Unmarshal(raw, &v)
}

// chrome runs body in the browser's chrome, not the page.
func (f *firefox) chrome(body string, args ...any) (json.RawMessage, error) {
	if _, err := f.send("Marionette:SetContext", map[string]any{"value": "chrome"}); err != nil {
		return nil, err
	}
	defer func() { _, _ = f.send("Marionette:SetContext", map[string]any{"value": "content"}) }()
	return f.script(body, args...)
}

func (f *firefox) Navigate(u string) error {
	_, err := f.send("WebDriver:Navigate", map[string]any{"url": u})
	return err
}

func (f *firefox) Eval(expr string) (json.RawMessage, error) {
	return f.script("return (" + expr + ");")
}

func (f *firefox) Click(sel string) error {
	raw, err := f.send("WebDriver:FindElement", map[string]any{"using": "css selector", "value": sel})
	if err != nil {
		return err
	}
	var el struct{ Value map[string]string }
	if err := json.Unmarshal(raw, &el); err != nil {
		return err
	}
	for _, id := range el.Value {
		_, err = f.send("WebDriver:ElementClick", map[string]any{"id": id})
		return err
	}
	return fmt.Errorf("no element %s", sel)
}

// keys are the WebDriver codes of the chromedp kb keys and named chord keys
// the driver presses.
var keys = map[string]string{
	kb.Enter: "\ue007", kb.Backspace: "\ue003", kb.Escape: "\ue00c", kb.ArrowLeft: "\ue012", kb.ArrowDown: "\ue015", kb.End: "\ue010",
	"enter": "\ue007", "backspace": "\ue003", "escape": "\ue00c", "ctrl": "\ue009", "shift": "\ue008", "alt": "\ue00a",
}

func (f *firefox) keys(held []string, key string) error {
	var acts []map[string]any
	for _, k := range append(held, key) {
		acts = append(acts, map[string]any{"type": "keyDown", "value": k})
	}
	acts = append(acts, map[string]any{"type": "keyUp", "value": key})
	for i := len(held) - 1; i >= 0; i-- {
		acts = append(acts, map[string]any{"type": "keyUp", "value": held[i]})
	}
	_, err := f.send("WebDriver:PerformActions", map[string]any{"actions": []any{map[string]any{"type": "key", "id": "keyboard", "actions": acts}}})
	return err
}

func (f *firefox) Press(key string) error {
	k, ok := keys[key]
	if !ok {
		return fmt.Errorf("firefox: no WebDriver code for key %q", key)
	}
	return f.keys(nil, k)
}

func (f *firefox) PressChord(chord string) error {
	parts := strings.Split(strings.ToLower(chord), "+")
	var held []string
	for _, m := range parts[:len(parts)-1] {
		k, ok := keys[m]
		if !ok {
			return fmt.Errorf("firefox: chord %q: modifier %q", chord, m)
		}
		held = append(held, k)
	}
	key := parts[len(parts)-1]
	if k, ok := keys[key]; ok {
		key = k
	} else if len([]rune(key)) != 1 {
		return fmt.Errorf("firefox: chord %q: key %q", chord, key)
	}
	return f.keys(held, key)
}

// Insert commits s through the input transaction, as an input method that
// inserts text without key presses does (Chromium's Input.insertText).
func (f *firefox) Insert(s string) error {
	_, err := f.chrome(`if (!window.__ccs.tip.commitCompositionWith(arguments[0])) throw new Error('the commit was not taken'); return true;`, s)
	return err
}

// Compose composes reading, converts it to the candidate word (the selected
// clause) and confirms it with Enter, which the input method takes: its
// keydown is marked as processed by the input method, as Firefox marks an
// operating-system input method's.
func (f *firefox) Compose(reading, word string) error {
	_, err := f.chrome(`const [reading, word] = arguments; const w = window, tip = w.__ccs.tip;
for (const [s, attr] of [[reading, tip.ATTR_RAW_CLAUSE], [word, tip.ATTR_SELECTED_CLAUSE]]) {
  tip.setPendingCompositionString(s); tip.appendClauseToPendingComposition(s.length, attr); tip.setCaretInPendingComposition(s.length);
  if (!tip.flushPendingComposition()) throw new Error('the composition of ' + s + ' was not taken');
}
tip.commitComposition(new w.KeyboardEvent('', { key: 'Enter', code: 'Enter', keyCode: w.KeyboardEvent.DOM_VK_RETURN }));
return true;`, reading, word)
	return err
}

// Touch turns touch events on for the page and sizes the window as a phone
// whose on-screen keyboard took the lower 340 of its 844 pixels.
func (f *firefox) Touch(on bool) error {
	override, w, h := "none", 1280, 900
	if on {
		override, w, h = "enabled", 390, 504
	}
	if _, err := f.chrome(`gBrowser.selectedBrowser.browsingContext.touchEventsOverride = arguments[0]; return true;`, override); err != nil {
		return err
	}
	_, err := f.send("WebDriver:SetWindowRect", map[string]any{"width": w, "height": h})
	return err
}

// Paste puts html and text on the clipboard and presses Ctrl+V: a trusted
// paste. Headless Firefox keeps a clipboard of its own, so the host's is
// untouched.
func (f *firefox) Paste(html, text string) error {
	if _, err := f.chrome(`const t = Cc['@mozilla.org/widget/transferable;1'].createInstance(Ci.nsITransferable);
t.init(null);
for (const [flavor, data] of [['text/html', arguments[0]], ['text/plain', arguments[1]]]) {
  const s = Cc['@mozilla.org/supports-string;1'].createInstance(Ci.nsISupportsString); s.data = data;
  t.addDataFlavor(flavor); t.setTransferData(flavor, s);
}
Services.clipboard.setData(t, null, Ci.nsIClipboard.kGlobalClipboard);
return true;`, html, text); err != nil {
		return err
	}
	return f.PressChord("ctrl+v")
}

func (f *firefox) Requests() []browser.Request {
	var reqs []browser.Request
	if raw, err := f.chrome(`return window.__ccs.req;`); err == nil {
		_ = json.Unmarshal(raw, &reqs)
	}
	return reqs
}

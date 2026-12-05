//go:build scenario

package scenarios

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	//lint:ignore scenarioimport profile.UserLayerPath places the probe bundle (uisetProbes) beside the user layer the built dsh reads; a copy of that path rule here could drift from it
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	//lint:ignore scenarioimport the batch 43.9 drivers drive headless Chromium through the browser lane's driver (impl.md Stage 5.1), as host_browser_test.go does; it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	//lint:ignore scenarioimport the testkit probe entries of a testhook build are the "start count is unchanged" evidence (see [binding] below); it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/probe"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// The drivers of guarded batch 43.9 (implementation-plan.md; e2e-scenarios.md
// "Live settings from two browsers", "A provider key never leaves the store",
// "A plugin managed from the settings page"). Each drives the settings page in
// Chromium against the built dsh on a scratch home.
//
// [binding] Tool parallelism (DH-E-UISET-1) and MaxInlineTokens (DH-E-STORAGE-5)
// are not live fields in this build (tools/core MaxParallel, boot/builtin
// storage maxInlineTokens): the drivers edit tools.prompt's live persona text
// instead, the "below the minimum" value is a default permission preset no
// preset table holds. "The probe's start count is unchanged" is read from the
// testkit probe entries (testkit/probe) of a testhook build: both hosts serve
// their probe report, and every probe's start count must stay what it was once
// the hosts were up, through every applied, refused and broken edit.

const (
	uisetSuffix = "config.personaSuffix"
	uisetPrefix = "config.personaPrefix"
	uisetPreset = "config.defaultPreset"
)

var (
	uisetLayerPath = regexp.MustCompile(`id="general-layer-path">([^<]+)<`)
	uisetPosition  = regexp.MustCompile(`:\d+:\d+`)
	uisetHan       = regexp.MustCompile(`\p{Han}`)
)

// uisetHost is a dsh web on a home, with its launch link and a stop that the
// test's cleanup also runs (once).
type uisetHost struct {
	h    *dshHost
	link string
	stop func()
}

func uisetWeb(t *testing.T, home string, env []string, bin string, layers ...string) uisetHost {
	t.Helper()
	args := []string{"--home", home}
	for _, l := range layers {
		args = append(args, "--layer", l)
	}
	h := startDshOnTerminal(t, env, bin, append(args, "web", "--port", "0", "--no-open")...)
	var once sync.Once
	stop := func() { once.Do(func() { _ = terminate(t, h); h.await(time.Minute) }) }
	t.Cleanup(stop)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("host output:\n%s", h.output())
		}
	})
	return uisetHost{h: h, link: storageLaunchLink(t, h, boot3Wait), stop: stop}
}

// uisetPage signs c in through link and opens section of the settings page in
// the active tab; it returns the origin.
func uisetPage(t *testing.T, c *chromium, link, section string) string {
	t.Helper()
	origin := c.signIn(t, link)
	uisetGo(t, c.active(t), origin, section)
	return origin
}

func uisetGo(t *testing.T, b *browser.Browser, origin, section string) {
	t.Helper()
	if err := b.Navigate(origin + "/settings?section=" + section); err != nil {
		t.Fatalf("opening the %s section: %v", section, err)
	}
	uisetAwait(t, b, 30*time.Second, "the "+section+" section", `document.querySelector('#settings-section-`+section+`') && document.readyState === 'complete'`)
}

func uisetAwait(t *testing.T, b *browser.Browser, within time.Duration, what, cond string) {
	t.Helper()
	var last error
	if !uisetPoll(t, within, func() bool {
		ok, err := browser.Eval[bool](b, "!!("+cond+")")
		last = err
		return err == nil && ok
	}) {
		page, _ := browser.Eval[string](b, `(document.querySelector('main') || document.body).innerHTML.slice(0, 6000)`)
		t.Fatalf("%s: %s did not hold within %s (last error: %v); the page:\n%s", what, cond, within, last, page)
	}
}

// uisetPoll reports whether cond holds within the bound, polling it with the
// scenario helper (procwait) rather than sleeping (QG-4); it stops early when
// the test ends.
func uisetPoll(t *testing.T, within time.Duration, cond func() bool) bool {
	ctx, cancel := context.WithTimeout(t.Context(), within)
	defer cancel()
	return scenario.Poll(ctx, cond) == nil
}

func uisetEval[T any](t *testing.T, b *browser.Browser, expr string) T {
	t.Helper()
	v, err := browser.Eval[T](b, expr)
	if err != nil {
		t.Fatalf("evaluating %s: %v", expr, err)
	}
	return v
}

// uisetControl is the value control of the live form of path.
func uisetControl(path string) string {
	return `document.querySelector('form.settings-field[data-path="` + path + `"] [name=value]')`
}

func uisetValue(t *testing.T, b *browser.Browser, path string) string {
	t.Helper()
	return uisetEval[string](t, b, `(`+uisetControl(path)+` || {value: ''}).value`)
}

// uisetType replaces the draft of path's field with value, as typing does.
func uisetType(t *testing.T, b *browser.Browser, path, value string) {
	t.Helper()
	if !uisetEval[bool](t, b, `(() => { const i = `+uisetControl(path)+`; if (!i) return false; i.value = `+jsString(value)+
		`; i.dispatchEvent(new Event('input', {bubbles: true})); return true })()`) {
		t.Fatalf("the page has no live field %s; it has %v", path, uisetEval[[]string](t, b, `[...document.querySelectorAll('form.settings-field')].map(f => f.dataset.entry + ' ' + f.dataset.path)`))
	}
}

// uisetSubmit submits form sel the way its button does and returns the status
// of the request it sent (0 when none was answered within 30s).
func uisetSubmit(t *testing.T, b *browser.Browser, sel, method string) int64 {
	t.Helper()
	// A form htmx has not processed yet (just swapped in) would submit natively.
	uisetAwait(t, b, 10*time.Second, "the form "+sel+" is wired", `(f => f && (!f.matches('[hx-post],[hx-put],[hx-delete]') || f['htmx-internal-data']))(document.querySelector(`+jsString(sel)+`))`)
	from := len(b.Evidence().Requests)
	if !uisetEval[bool](t, b, `(() => { const f = document.querySelector(`+jsString(sel)+`); if (!f) return false; f.requestSubmit(); return true })()`) {
		t.Fatalf("the page has no form %s", sel)
	}
	var status int64
	uisetPoll(t, 30*time.Second, func() bool {
		for _, r := range b.Evidence().Requests[from:] {
			if r.Method == method && (r.Status != 0 || r.Failed != "") {
				status = r.Status
				return true
			}
		}
		return false
	})
	return status
}

func uisetSave(t *testing.T, b *browser.Browser, path string) int64 {
	t.Helper()
	return uisetSubmit(t, b, `form.settings-field[data-path="`+path+`"]`, http.MethodPut)
}

// uisetFetch is the body the signed-in tab b reads at path.
func uisetFetch(t *testing.T, b *browser.Browser, path string) string {
	t.Helper()
	return uisetEval[string](t, b, `fetch(`+jsString(path)+`, {credentials: 'same-origin'}).then(r => r.text())`)
}

func uisetRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func uisetNotice(t *testing.T, b *browser.Browser) string {
	t.Helper()
	return uisetEval[string](t, b, `(document.querySelector('#notices') || {innerText: ''}).innerText`)
}

// uisetProbes readies home for the testkit probe entries and the control that
// reports them (a testhook build reads both).
func uisetProbes(t *testing.T, home string) {
	t.Helper()
	bundle := filepath.Join(filepath.Dir(profile.UserLayerPath(home)), probe.BundleFile)
	for _, d := range []string{filepath.Join(home, probe.ControlDir), filepath.Dir(bundle)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(bundle, []byte(probe.Bundle), 0o600); err != nil {
		t.Fatal(err)
	}
}

var uisetProbeLine = regexp.MustCompile(`(?m)^(probe\d+) pid=(\d+) starts=(\d+) config=`)

// uisetStarts is every probe's start count, keyed "<pid> <probe>", over the
// controls of the hosts on home; it waits until hosts*2 probes report.
func uisetStarts(t *testing.T, home string, hosts int) map[string]int {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second}
	var got map[string]int
	var last string
	ok := uisetPoll(t, 30*time.Second, func() bool {
		got, last = map[string]int{}, ""
		addrs, _ := filepath.Glob(filepath.Join(home, probe.ControlDir, "*.addr"))
		for _, a := range addrs {
			addr, err1 := os.ReadFile(a)
			tok, err2 := os.ReadFile(strings.TrimSuffix(a, ".addr") + ".token")
			if err1 != nil || err2 != nil {
				return false
			}
			req, _ := http.NewRequest(http.MethodGet, string(addr)+"/inspect", nil)
			req.Header.Set(probe.TokenHeader, string(tok))
			resp, err := client.Do(req)
			if err != nil {
				return false
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			last += string(b)
			for _, m := range uisetProbeLine.FindAllStringSubmatch(string(b), -1) {
				n, _ := strconv.Atoi(m[3])
				got[m[2]+" "+m[1]] = n
			}
		}
		return len(got) == hosts*2
	})
	if !ok {
		t.Fatalf("the probe reports of %d hosts on %s: %v\n%s", hosts, home, got, last)
	}
	return got
}

// uisetLive is the shared course of DH-E-UISET-1 and DH-E-STORAGE-5: two hosts
// A and B on one home, browser 1 on A and browser 2 on B; when overlay is set,
// both hosts carry a launch layer that sets the persona prefix.
func uisetLive(t *testing.T, s *scenario.S, overlay bool) {
	env := []string{"DSH_HOME=" + s.Home}
	layers := []string{writeLayer(t, s19NoOpen)}
	bin := scenario.BinTagged(t, "testhook")
	uisetProbes(t, s.Home)
	if overlay {
		layers = append(layers, writeLayer(t, "- id: tools.prompt\n  merge:\n    personaPrefix: from-the-overlay\n"))
	}
	a := uisetWeb(t, s.Home, env, bin, layers...)
	bh := uisetWeb(t, s.Home, env, bin, layers...)
	defer a.stop()
	defer bh.stop()
	c1, c2 := newChromium(t), newChromium(t)
	o1 := uisetPage(t, c1, a.link, "general")
	m := uisetLayerPath.FindStringSubmatch(c1.html(t))
	if m == nil {
		t.Fatalf("the General section names no settings file:\n%s", c1.html(t))
	}
	file := m[1]
	// The permission table is optional: a hand edit of the settings file puts
	// it in the tree so its live default is on the page.
	seed := "- insert:\n    - id: permissions\n      name: permission.presets\n      config:\n        defaultPreset: workspace-write\n"
	if old, err := os.ReadFile(file); err == nil && strings.TrimSpace(string(old)) != "[]" {
		seed = string(old) + seed
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	b1 := c1.active(t)
	uisetGo(t, b1, o1, "live")
	o2 := uisetPage(t, c2, bh.link, "live")
	b2 := c2.active(t)
	for _, b := range []*browser.Browser{b1, b2} {
		uisetAwait(t, b, 15*time.Second, "the hand-inserted permission table is live", uisetControl(uisetPreset))
	}
	starts := uisetStarts(t, s.Home, 2)
	restarted := func(step string) {
		t.Helper()
		if now := uisetStarts(t, s.Home, 2); !maps.Equal(now, starts) {
			t.Errorf("%s: a probe entry restarted: starts %v, were %v", step, now, starts)
		}
	}

	// (1) A save applies without a restart and reaches B within its poll.
	uisetType(t, b1, uisetSuffix, "uiset-first")
	if st := uisetSave(t, b1, uisetSuffix); st != http.StatusOK {
		t.Fatalf("(1) the first save answered %d", st)
	}
	if !strings.Contains(uisetRead(t, file), "uiset-first") {
		t.Errorf("(1) %s does not hold the saved value", file)
	}
	uisetAwait(t, b1, 10*time.Second, "(1) A applied the value", `!document.querySelector('#settings-form-user[data-pending]')`)
	uisetAwait(t, b2, 10*time.Second, "(1) B shows the value", uisetControl(uisetSuffix)+`?.value === 'uiset-first'`)
	if strings.Count(uisetRead(t, file), "merge:") != 1 {
		t.Errorf("(1) the settings file holds other than one merge op:\n%s", uisetRead(t, file))
	}
	restarted("(1)")

	// (2) Browser 2's draft against an old version is refused, kept, then saved.
	uisetType(t, b2, uisetSuffix, "uiset-draft")
	if err := b2.SetOffline(true); err != nil {
		t.Fatal(err)
	}
	// The emulation fails new requests; the open stream closes only once the
	// page has handled 'offline', and until then the second save's redraw
	// could still reach browser 2 and bring it the new version.
	uisetAwait(t, b2, 10*time.Second, "(2) browser 2 closed its stream", `document.getElementById('ui-state')?.dataset.state === 'offline'`)
	uisetType(t, b1, uisetSuffix, "uiset-second")
	if st := uisetSave(t, b1, uisetSuffix); st != http.StatusOK {
		t.Fatalf("(2) the second save answered %d", st)
	}
	// Back online the page reconnects its stream at once and the redraw brings
	// the new version into the form; the reconnect waits until the stale save
	// is answered, or the redraw can win the race and the save is no longer stale.
	if !uisetEval[bool](t, b2, `(() => { window.addEventListener('online', (e) => e.stopImmediatePropagation(), {capture: true, once: true}); return true })()`) {
		t.Fatal("(2) holding browser 2's reconnect")
	}
	if err := b2.SetOffline(false); err != nil {
		t.Fatal(err)
	}
	if st := uisetSave(t, b2, uisetSuffix); st != http.StatusConflict {
		t.Errorf("(2) browser 2's save at the old version answered %d, want 409", st)
	}
	uisetEval[bool](t, b2, `(() => { window.dispatchEvent(new Event('online')); return true })()`)
	uisetAwait(t, b2, 15*time.Second, "(2) browser 2 keeps its draft beside the stored value",
		uisetControl(uisetSuffix)+`?.value === 'uiset-draft' && `+uisetControl(uisetSuffix)+`.hasAttribute('data-conflict')`)
	if st := uisetSave(t, b2, uisetSuffix); st != http.StatusOK {
		t.Errorf("(2) browser 2's second save answered %d", st)
	}
	uisetAwait(t, b1, 10*time.Second, "(2) A shows browser 2's value", uisetControl(uisetSuffix)+`?.value === 'uiset-draft'`)
	restarted("(2)")

	// (3) A value no preset table holds is refused beside the field; the file is unchanged.
	before := uisetRead(t, file)
	uisetType(t, b1, uisetPreset, "no-such-preset")
	if st := uisetSave(t, b1, uisetPreset); st != http.StatusUnprocessableEntity {
		t.Errorf("(3) the bad preset answered %d, want 422", st)
	}
	if n := uisetNotice(t, b1); !strings.Contains(strings.ToLower(n), "preset") {
		t.Errorf("(3) the refusal names no field: %q", n)
	}
	if overlay {
		uisetType(t, b1, uisetPrefix, "from-the-page")
		if st := uisetSave(t, b1, uisetPrefix); st != http.StatusConflict {
			t.Errorf("(3) the overlay's field answered %d, want 409", st)
		}
		if n := uisetNotice(t, b1); !strings.Contains(n, "overrides") {
			t.Errorf("(3) the refusal does not name the overlay: %q", n)
		}
	}
	if uisetRead(t, file) != before {
		t.Errorf("(3) a refused save changed %s", file)
	}
	restarted("(3)")

	// (4) Browser 1 in Chinese: every label of the section's chrome is Chinese.
	if !overlay {
		if err := b1.SetCookie(o1+"/", "lang", "zh"); err != nil {
			t.Fatal(err)
		}
		uisetGo(t, b1, o1, "live")
		labels := uisetEval[[]string](t, b1, `[...document.querySelectorAll('[id^=settings-nav-], form.settings-field button')].map(e => e.innerText)`)
		for _, l := range labels {
			if !uisetHan.MatchString(l) {
				t.Errorf("(4) the label %q is not Chinese", l)
			}
		}
		if len(labels) == 0 {
			t.Error("(4) the section has no labels")
		}
	}

	// (5) A syntax error is named with file, line and column on both pages and
	// changes no running value; the correction applies.
	if err := os.WriteFile(file, []byte(before+"- id: [unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, b := range []*browser.Browser{b1, b2} {
		uisetAwait(t, b, 15*time.Second, "(5) the page names the broken file", `[...document.querySelectorAll('.settings-issue')].some(e => e.innerText.includes(`+jsString(filepath.Base(file))+`))`)
		if issue := uisetEval[string](t, b, `document.querySelector('.settings-issue').innerText`); !uisetPosition.MatchString(issue) {
			t.Errorf("(5) the issue names no line and column: %q", issue)
		}
		if v := uisetValue(t, b, uisetSuffix); v != "uiset-draft" {
			t.Errorf("(5) a host left its running value: %q", v)
		}
	}
	if err := os.WriteFile(file, []byte(strings.Replace(before, "uiset-draft", "uiset-fixed", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, b := range []*browser.Browser{b1, b2} {
		uisetAwait(t, b, 15*time.Second, "(5) the correction applies", `!document.querySelector('.settings-issue') && `+uisetControl(uisetSuffix)+`?.value === 'uiset-fixed'`)
	}
	restarted("(5)")
	for _, h := range []uisetHost{a, bh} {
		if !pidAlive(t, h.h.pid()) {
			t.Errorf("host %d exited", h.h.pid())
		}
	}
	_ = o2
	a.stop()
	bh.stop()
}

// TestLiveSettingFromTwoBrowsers is DH-E-UISET-1 (TC-32): a live setting
// applies without restart in two processes, a stale save keeps the draft, a bad
// value and a broken file change nothing, and the page follows the language.
//
//dsh:scenario DH-E-UISET-1
func TestLiveSettingFromTwoBrowsers(t *testing.T) {
	scenario.Run(t, "DH-E-UISET-1", scenario.Needs{Deadline: 20 * time.Minute}, func(s *scenario.S) { uisetLive(t, s, false) })
}

// TestSettingsEditChangesARunningHost is DH-E-STORAGE-5 (TC-32): with a launch
// overlay setting one live field, a page edit reaches both processes as one
// merge op; out-of-range, overlaid, stale and broken edits change nothing.
//
//dsh:scenario DH-E-STORAGE-5
func TestSettingsEditChangesARunningHost(t *testing.T) {
	scenario.Run(t, "DH-E-STORAGE-5", scenario.Needs{Deadline: 20 * time.Minute}, func(s *scenario.S) { uisetLive(t, s, true) })
}

// uisetStandIn is a loopback OpenAI-compatible endpoint that answers only
// requests carrying key as their bearer token.
func uisetStandIn(t *testing.T, key string) (*httptest.Server, func() int) {
	var mu sync.Mutex
	authorized := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, `{"error":{"message":"bad key"}}`, http.StatusUnauthorized)
			return
		}
		mu.Lock()
		authorized++
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/models") {
			fmt.Fprint(w, `{"object":"list","data":[{"id":"m-1","object":"model"}]}`)
			return
		}
		if !bytes.Contains(body, []byte(`"stream":true`)) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"c","object":"chat.completion","model":"m-1","choices":[{"index":0,"message":{"role":"assistant","content":"uiset3 done"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, d := range []string{
			`{"id":"c","object":"chat.completion.chunk","model":"m-1","choices":[{"index":0,"delta":{"role":"assistant","content":"uiset3 done"},"finish_reason":null}]}`,
			`{"id":"c","object":"chat.completion.chunk","model":"m-1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`,
			`[DONE]`} {
			fmt.Fprintf(w, "data: %s\n\n", d)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() int { mu.Lock(); defer mu.Unlock(); return authorized }
}

// uisetBodies records the text of every XHR answer of each document.
const uisetBodies = `window.__uisetBodies = []; (() => { const s = XMLHttpRequest.prototype.send; XMLHttpRequest.prototype.send = function (...a) {
  this.addEventListener('loadend', () => { try { window.__uisetBodies.push(this.responseText) } catch (e) {} }); return s.apply(this, a) } })()`

// TestProviderKeyNeverLeavesTheStore is DH-E-UISET-3 (TC-32).
//
// [binding] The per-run canary key is accepted by a loopback OpenAI-compatible
// stand-in (open question m4-uiset3-key). This build has no route check or
// model discovery control on the page: the turn through the stand-in, which
// answers only that key, is the check.
//
//dsh:scenario DH-E-UISET-3
func TestProviderKeyNeverLeavesTheStore(t *testing.T) {
	scenario.Run(t, "DH-E-UISET-3", scenario.Needs{Bin: true, Deadline: 20 * time.Minute}, func(s *scenario.S) {
		key := fmt.Sprintf("sk-uiset3-canary-%d", time.Now().UnixNano())
		stand, authorized := uisetStandIn(t, key)
		host := uisetWeb(t, s.Home, []string{"DSH_HOME=" + s.Home}, s.Bin, writeLayer(t, s19NoOpen+"- id: dirbrowse.local\n  merge:\n    roots: ["+strconv.Quote(s.Workspace)+"]\n"))
		defer host.stop()
		c := newChromium(t)
		origin := uisetPage(t, c, host.link, "sharing")
		b := c.active(t)
		if err := b.BeforeEachDocument(uisetBodies); err != nil {
			t.Fatal(err)
		}
		var captured []string
		capture := func() {
			captured = append(captured, c.html(t))
			captured = append(captured, uisetEval[[]string](t, b, `window.__uisetBodies || []`)...)
		}
		visit := func(section string) { capture(); uisetGo(t, b, origin, section) }
		visit("sharing")

		// Model requests to the stand-in on, as the sharing section's forms post.
		uisetEval[bool](t, b, `(() => { document.querySelector('#sharing-model-request-endpoint-form [name=value]').value = `+jsString(stand.URL+"/v1")+`; return true })()`)
		if st := uisetSubmit(t, b, "#sharing-model-request-endpoint-form", http.MethodPut); st != http.StatusOK {
			t.Fatalf("the endpoint answered %d", st)
		}
		visit("sharing")
		if st := uisetSubmit(t, b, "#sharing-model-request-switch", http.MethodPut); st != http.StatusOK {
			t.Fatalf("the switch answered %d", st)
		}

		// (1) Add from the catalogue and store the key: a masked preview.
		visit("providers")
		uisetEval[bool](t, b, `(() => { const f = document.querySelector('#provider-add-form'); f.querySelector('[name=name]').value = 'llm.openai-chat';
		  f.querySelector('[name=id]').value = 'work'; f.querySelector('[name=baseURL]').value = `+jsString(stand.URL+"/v1")+`; f.querySelector('[name=models]').value = 'm-1'; return true })()`)
		uisetSubmit(t, b, "#provider-add-form", http.MethodPost)
		uisetAwait(t, b, 15*time.Second, "(1) the added row", `document.querySelector('#provider-work')`)
		setKey := func(v string) {
			uisetEval[bool](t, b, `(() => { document.querySelector('#provider-work-key').value = `+jsString(v)+`; return true })()`)
			uisetSubmit(t, b, "#provider-work-key-form", http.MethodPut)
		}
		setKey(key)
		uisetAwait(t, b, 15*time.Second, "(1) the stored key", `document.querySelector('#provider-work[data-key=set]')`)
		if p := uisetEval[string](t, b, `(document.querySelector('#provider-work-key-preview') || {innerText: ''}).innerText`); p != "****" {
			t.Errorf("(1) the row's preview is %q, want the mask alone", p)
		}

		// (2) A pasted NAME=value is refused and the field drawn empty.
		setKey("OPENAI_API_KEY=" + key)
		uisetAwait(t, b, 15*time.Second, "(2) the refusal", `document.querySelector('#providers-outcome[role=alert]') && document.querySelector('#provider-work-key').value === ''`)

		// (3) A turn on the route runs through the stored key. [binding] The
		// conversation's route is a hand edit of the settings file: the page
		// refuses a provider id another entry's route names, so it is pointed
		// at the route only once the page has added it, and back before removal.
		visit("general")
		m := uisetLayerPath.FindStringSubmatch(c.html(t))
		if m == nil {
			t.Fatal("the General section names no settings file")
		}
		file := m[1]
		conv := "- id: host.conversation\n  merge:\n    route: work\n    models: [m-1]\n"
		if err := os.WriteFile(file, []byte(uisetRead(t, file)+conv), 0o600); err != nil {
			t.Fatal(err)
		}
		capture()
		if err := b.Navigate(origin + "/"); err != nil {
			t.Fatal(err)
		}
		ws := uisetWorkspace(t, c, s.Workspace)
		var sid, last string
		if !uisetPoll(t, 30*time.Second, func() bool {
			sid, last = uisetTrySession(t, c, ws, "work", "m-1")
			return sid != ""
		}) {
			t.Fatalf("(3) no session on route work: %s", last)
		}
		c.openSession(t, origin, sid)
		c.prompt(t, "uiset3 hello")
		uisetAwait(t, c.active(t), 2*time.Minute, "(3) the turn's answer", `document.body.innerText.includes('uiset3 done')`)
		if authorized() == 0 {
			t.Error("(3) the stand-in saw no request with the stored key")
		}
		_ = sid

		// (4) Remove the route with its key.
		if err := os.WriteFile(file, []byte(strings.Replace(uisetRead(t, file), conv, "", 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		visit("providers")
		uisetEval[bool](t, b, `(() => { document.querySelector('#provider-work-delete-key').checked = true; return true })()`)
		uisetSubmit(t, b, "#provider-work-remove-form", http.MethodDelete)
		uisetAwait(t, b, 15*time.Second, "(4) the route gone", `!document.querySelector('#provider-work') && !document.querySelector('#providers-outcome[data-partial]')`)
		if cred := uisetFetch(t, b, "/api/credentials/work/api-key"); strings.Contains(cred, `"configured":true`) {
			t.Errorf("(4) the key outlived its route: %s", cred)
		}
		capture()
		host.stop()

		// (5) The key is in no answer, page, host log or file of the home.
		for _, m := range b.Evidence().Messages {
			captured = append(captured, fmt.Sprint(m))
		}
		captured = append(captured, host.h.output())
		for i, text := range captured {
			if strings.Contains(text, key) {
				t.Errorf("(5) captured text %d carries the key", i)
			}
		}
		_ = filepath.WalkDir(s.Home, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if data, err := os.ReadFile(p); err == nil && bytes.Contains(data, []byte(key)) {
					t.Errorf("(5) %s holds the key", p)
				}
			}
			return nil
		})
	})
}

// TestPluginManagedFromTheSettingsPage is DH-E-UISET-4 (TC-32).
//
// [binding] The reference plugin is the kit's stub plugin (tools greet and
// relay, asking tools.offer and tools.call); the model is the operator's
// signed-in route (D-3), named by DSH_SCENARIO_UISET4_LAYER (a layer template;
// {workspace} expands), DSH_SCENARIO_UISET4_ROUTE and DSH_SCENARIO_UISET4_MODEL,
// and DSH_SCENARIO_UISET4_HOST is the route's host, the one destination the
// outbound recorder may see. The scenario runs on Linux only: on Windows,
// whose backend cannot enforce the plugin's confinement, the page's add starts
// no process (DH-E-EXT-1 (4) is not offered on the page), so the process, tool
// and restart steps cannot run and the row there is skipped, never passed. That
// refusal has its own proof (TestSettingsPluginAddRunsOnlyTheApprovedCopy), and
// the open review surviving the rows' redraw is TestPluginReviewKeepsItsTicks
// on both systems.
//
//dsh:scenario DH-E-UISET-4
func TestPluginManagedFromTheSettingsPage(t *testing.T) {
	inputs := []string{"DSH_SCENARIO_UISET4_LAYER", "DSH_SCENARIO_UISET4_ROUTE", "DSH_SCENARIO_UISET4_MODEL", "DSH_SCENARIO_UISET4_HOST"}
	scenario.Run(t, "DH-E-UISET-4", scenario.Needs{Bin: true, Env: inputs, OS: []string{"linux"}, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		version := fmt.Sprintf("1.0.%d", time.Now().UnixNano()%1_000_000)
		dir := filepath.Join(s.TempDir(), "uiset4-src")
		uisetStub(t, dir, launcher.Build(t, ".", stubPluginPackage), version)
		procs := func() map[int]string {
			p, err := extProcs("stub-plugin", "-version", version)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		recorder := startUtil4Proxy(t)
		env := []string{"DSH_HOME=" + s.Home, "HTTPS_PROXY=" + recorder.URL, "HTTP_PROXY=" + recorder.URL, "NO_PROXY=127.0.0.1,localhost"}
		route := layerInput(t, "DSH_SCENARIO_UISET4_LAYER", "a layer naming the signed-in route", map[string]string{"workspace": s.Workspace})
		host := uisetWeb(t, s.Home, env, s.Bin, writeLayer(t, s19NoOpen), writeLayer(t, route))
		defer host.stop()
		c := newChromium(t)
		origin := uisetPage(t, c, host.link, "plugins")
		b := c.active(t)
		// Remove asks through hx-confirm; every document of the tab accepts it.
		if err := b.BeforeEachDocument(`window.confirm = () => true`); err != nil {
			t.Fatal(err)
		}
		uisetEval[bool](t, b, `(() => { window.confirm = () => true; return true })()`)

		// (1) Inspect: both requests shown unticked, no process.
		uisetEval[bool](t, b, `(() => { document.querySelector('#plugin-dir').value = `+jsString(dir)+`; return true })()`)
		uisetSubmit(t, b, "#plugin-inspect-form", http.MethodPost)
		uisetAwait(t, b, 30*time.Second, "(1) the report", `document.querySelector('#plugin-report')`)
		if n := uisetEval[int](t, b, `document.querySelectorAll('#plugin-capabilities input[name=grant]').length`); n != 2 {
			t.Errorf("(1) the report offers %d requests, want 2", n)
		}
		if uisetEval[bool](t, b, `[...document.querySelectorAll('#plugin-capabilities input')].some(i => i.checked)`) {
			t.Error("(1) the report ticks a request before the owner does")
		}
		hold(t, 3*time.Second)
		if p := procs(); len(p) != 0 {
			t.Fatalf("(1) inspect started the plugin: %v", p)
		}
		placed := boot3Tree(t, dir)

		// (2) Add with tools.offer ticked: one process, one grant listed.
		uisetEval[bool](t, b, `(() => { document.querySelector('#plugin-capabilities input[value="tools.offer"]').checked = true; return true })()`)
		uisetSubmit(t, b, "#plugin-add-form", http.MethodPost)
		uisetAwait(t, b, 30*time.Second, "(2) the row with one grant", `document.querySelector('#plugin-stub-grants')?.innerText.includes('tools.offer') && !document.querySelector('#plugin-stub-grants').innerText.includes('tools.call')`)
		var first map[int]string
		waitUntil(t, boot3Wait, "(2) one stub process", func() bool { first = procs(); return len(first) == 1 })
		c.newSessionOn(t, origin, s.Workspace, os.Getenv("DSH_SCENARIO_UISET4_ROUTE"), os.Getenv("DSH_SCENARIO_UISET4_MODEL"))
		c.prompt(t, "Call the stub plugin's greet tool once, then its relay tool once, then stop.")
		uisetAwait(t, c.active(t), 5*time.Minute, "(2) one call succeeded and one was denied",
			`document.querySelectorAll('.tc[data-state=finished]').length === 1 && document.querySelectorAll('.tc[data-state=denied], .tc[data-state=failed]').length === 1 && !document.querySelector('.tc[data-state=running]')`)
		uisetGo(t, b, origin, "plugins")

		// (3) A changed source: the banner, and the old copy keeps running.
		if err := os.WriteFile(filepath.Join(dir, "greeting.txt"), []byte("changed "+version), 0o644); err != nil {
			t.Fatal(err)
		}
		uisetAwait(t, b, 30*time.Second, "(3) the source-changed banner", `document.querySelector('#plugin-stub-changed')`)
		if !maps.Equal(procs(), first) {
			t.Errorf("(3) the running copy changed with its source: %v, was %v", procs(), first)
		}
		changed := boot3Tree(t, dir)

		// (4) Review with tools.offer ticked; the old copy crashes under the open
		// review, whose redrawn rows leave the review and its tick as they were.
		// Approve and restart: the new digest runs; kill it: exit and restart shown.
		uisetSubmit(t, b, "#plugin-stub-review-form", http.MethodPost)
		uisetAwait(t, b, 30*time.Second, "(4) the review", `document.querySelector('#plugin-add-form[data-plugin=stub]')`)
		uisetEval[bool](t, b, `(() => { document.querySelector('#plugin-capabilities input[value="tools.offer"]').checked = true; return true })()`)
		digest := uisetEval[string](t, b, `document.querySelector('#plugin-report').dataset.digest`)
		for pid := range first {
			if err := killPid(pid); err != nil {
				t.Fatal(err)
			}
		}
		uisetAwait(t, b, time.Minute, "(4) the old copy's exit under the open review", `document.querySelector('#plugin-stub-exit')`)
		if !uisetEval[bool](t, b, `document.querySelector('#plugin-report')?.dataset.digest === `+jsString(digest)+
			` && document.querySelector('#plugin-capabilities input[value="tools.offer"]').checked`) {
			t.Fatal("(4) the rows' redraw lost the open review or its tick")
		}
		uisetSubmit(t, b, "#plugin-add-form", http.MethodPost)
		uisetAwait(t, b, 30*time.Second, "(4) approved", `document.querySelector('#settings-plugins[data-outcome=approved]') && !document.querySelector('#plugin-stub-changed')`)
		uisetSubmit(t, b, "#plugin-stub-restart-form", http.MethodPost)
		old := map[string]bool{}
		for _, cmd := range first {
			old[cmd] = true
		}
		var second map[int]string
		waitUntil(t, boot3Wait, "(4) the new digest's copy running", func() bool {
			second = procs()
			for _, cmd := range second {
				if old[cmd] {
					return false
				}
			}
			return len(second) == 1
		})
		hold(t, 2*time.Second)
		shown := uisetEval[string](t, b, `(document.querySelector('#plugin-stub-exit') || {innerText: ''}).innerText`)
		for pid := range second {
			if err := killPid(pid); err != nil {
				t.Fatal(err)
			}
		}
		uisetAwait(t, b, time.Minute, "(4) the new copy's exit and restart shown",
			`(document.querySelector('#plugin-stub-exit')?.innerText ?? '') !== '' && document.querySelector('#plugin-stub-exit').innerText !== `+jsString(shown))

		// (5) Remove: no process, the directory byte-identical, no other destination.
		uisetSubmit(t, b, "#plugin-stub-remove-form", http.MethodPost)
		uisetAwait(t, b, 30*time.Second, "(5) removed", `!document.querySelector('#plugin-stub')`)
		waitUntil(t, boot3Wait, "(5) no stub process", func() bool { return len(procs()) == 0 })
		if now := boot3Tree(t, dir); !maps.EqualFunc(now, changed, bytes.Equal) || maps.EqualFunc(now, placed, bytes.Equal) {
			t.Error("(5) the operator's directory is not byte-identical to its changed source")
		}
		model := os.Getenv("DSH_SCENARIO_UISET4_HOST")
		for _, seen := range recorder.tunnels() {
			if !strings.Contains(seen, model) {
				t.Errorf("(5) the recorder saw %q, not the model route", seen)
			}
		}
		host.stop()
	})
}

// TestPluginReviewKeepsItsTicks: an owner reviewing an installed plugin, with
// a capability ticked, keeps the report, its digest and the tick while the
// section's stream redraws the plugin rows under it (the running copy crashes
// on Linux; on Windows, where nothing starts, the waiting status moves every
// second); the approval then applies at the reviewed digest. The report element
// is the same node throughout and the rows element is a new one, so the frame
// replaced the rows alone. Its row is DH-S-43-plugin-review, a check of step
// 43.5 beside DH-E-UISET-4, not a guarded DH-E record.
func TestPluginReviewKeepsItsTicks(t *testing.T) {
	scenario.Run(t, "DH-S-43-plugin-review", scenario.Needs{Bin: true, OS: []string{"linux", "windows"}, Deadline: 15 * time.Minute}, func(s *scenario.S) {
		version := fmt.Sprintf("1.1.%d", time.Now().UnixNano()%1_000_000)
		dir := filepath.Join(s.TempDir(), "review-src")
		uisetStub(t, dir, launcher.Build(t, ".", stubPluginPackage), version)
		procs := func() map[int]string {
			p, err := extProcs("stub-plugin", "-version", version)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
		host := uisetWeb(t, s.Home, []string{"DSH_HOME=" + s.Home}, s.Bin, writeLayer(t, s19NoOpen))
		defer host.stop()
		c := newChromium(t)
		uisetPage(t, c, host.link, "plugins")
		b := c.active(t)
		if err := b.BeforeEachDocument(`window.confirm = () => true`); err != nil {
			t.Fatal(err)
		}
		uisetEval[bool](t, b, `(() => { window.confirm = () => true; return true })()`)

		uisetEval[bool](t, b, `(() => { document.querySelector('#plugin-dir').value = `+jsString(dir)+`; return true })()`)
		uisetSubmit(t, b, "#plugin-inspect-form", http.MethodPost)
		uisetAwait(t, b, 30*time.Second, "the report", `document.querySelector('#plugin-report')`)
		uisetEval[bool](t, b, `(() => { document.querySelector('#plugin-capabilities input[value="tools.offer"]').checked = true; return true })()`)
		uisetSubmit(t, b, "#plugin-add-form", http.MethodPost)
		uisetAwait(t, b, 30*time.Second, "the added row", `document.querySelector('#plugin-stub-grants')?.innerText.includes('tools.offer')`)
		var running map[int]string
		if runtime.GOOS != "windows" {
			waitUntil(t, boot3Wait, "the approved stub running", func() bool { running = procs(); return len(running) > 0 })
		}

		uisetSubmit(t, b, "#plugin-stub-review-form", http.MethodPost)
		uisetAwait(t, b, 30*time.Second, "the review", `document.querySelector('#plugin-add-form[data-plugin=stub]')`)
		uisetEval[bool](t, b, `(() => { document.querySelector('#plugin-capabilities input[value="tools.call"]').checked = true;
		  window.uisetReport = document.querySelector('#plugin-report'); window.uisetRows = document.querySelector('#plugins-rows');
		  window.uisetCard = document.querySelector('#plugin-stub').outerHTML; return true })()`)
		digest := uisetEval[string](t, b, `window.uisetReport.dataset.digest`)
		for pid := range running {
			if err := killPid(pid); err != nil {
				t.Fatal(err)
			}
		}
		uisetAwait(t, b, time.Minute, "the rows redrawn under the open review",
			`document.querySelector('#plugins-rows') !== window.uisetRows && document.querySelector('#plugin-stub').outerHTML !== window.uisetCard`)
		if !uisetEval[bool](t, b, `document.querySelector('#plugin-report') === window.uisetReport && window.uisetReport.dataset.digest === `+jsString(digest)+
			` && document.querySelector('#plugin-capabilities input[value="tools.call"]').checked && !document.querySelector('#plugin-capabilities input[value="tools.offer"]').checked`) {
			t.Fatalf("the rows' redraw replaced the open review or changed its ticks:\n%s", uisetEval[string](t, b, `document.querySelector('main').innerHTML`))
		}

		uisetSubmit(t, b, "#plugin-add-form", http.MethodPost)
		uisetAwait(t, b, 30*time.Second, "approved at the reviewed digest", `document.querySelector('#settings-plugins[data-outcome=approved]')`)
		if g := uisetEval[string](t, b, `document.querySelector('#plugin-stub-grants').innerText`); !strings.Contains(g, "tools.call") || !strings.Contains(g, "tools.offer") {
			t.Errorf("the approval left grants %q, want tools.offer kept and tools.call added", g)
		}
		uisetSubmit(t, b, "#plugin-stub-remove-form", http.MethodPost)
		uisetAwait(t, b, 30*time.Second, "removed", `!document.querySelector('#plugin-stub')`)
		waitUntil(t, boot3Wait, "no stub process", func() bool { return len(procs()) == 0 })
		host.stop()
	})
}

// killPid ends process pid as a crash would.
func killPid(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}

// uisetWorkspace adds dir as a workspace from the signed-in page; its id.
func uisetWorkspace(t *testing.T, c *chromium, dir string) string {
	t.Helper()
	ws := uisetEval[string](t, c.active(t), `(async (dir) => {
  const h = { 'X-DSH-Token': `+chromiumToken+`, 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' };
  const r = await fetch('/workspaces', { method: 'POST', headers: h, body: 'path=' + encodeURIComponent(dir) });
  const text = await r.text();
  try { const w = JSON.parse(text); if (w.id) return w.id; } catch (e) {}
  return 'refused: ' + r.status + ' ' + text;
})(`+jsString(dir)+`)`)
	if ws == "" || strings.HasPrefix(ws, "refused: ") {
		t.Fatalf("adding workspace %s: %s", dir, ws)
	}
	return ws
}

// uisetTrySession starts a session in workspace ws on route and model from the
// signed-in page, returning its id, or "" and the host's answer.
func uisetTrySession(t *testing.T, c *chromium, ws, route, model string) (string, string) {
	t.Helper()
	sid := uisetEval[string](t, c.active(t), fmt.Sprintf(`(async (ws, route, model) => {
  const h = { 'X-DSH-Token': `+chromiumToken+`, 'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' };
  const r = await fetch('/sessions', { method: 'POST', headers: h,
    body: 'workspace=' + encodeURIComponent(ws) + '&route=' + encodeURIComponent(route) + '&model=' + encodeURIComponent(model) + '&requestId=uiset3-' + Date.now() });
  const text = await r.text();
  try { const s = JSON.parse(text); if (s.session) return s.session; } catch (e) {}
  return 'refused: ' + r.status + ' ' + text;
})(%s, %s, %s)`, jsString(ws), jsString(route), jsString(model)))
	if sid == "" || strings.HasPrefix(sid, "refused: ") {
		return "", sid
	}
	return sid, ""
}

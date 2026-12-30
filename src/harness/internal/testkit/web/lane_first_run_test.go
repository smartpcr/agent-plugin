//go:build scenario

package web

import (
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestLaneFirstRunWithoutCSPViolations is TC-35's browser half (Stage 8.10,
// DH-D-WEBAPP-3/4): on an empty home the sign-in lands on first run; with model
// requests switched on in Data sharing, the first-run form saves a provider and
// its key and opens the shell; the General settings section loads
// the "this browser" card with its <dsh-notify> island, and /about draws. The
// recorder logs no CSP violation over the whole flow.
func TestLaneFirstRunWithoutCSPViolations(t *testing.T) {
	in := Start(t, Options{Home: scenario.Home(shortT{t})})
	r := &laneRun{in: in, b: in.Browser}
	t.Cleanup(func() { in.Stop() })
	if err := r.b.Navigate(in.SignIn); err != nil {
		t.Fatalf("sign in: %v", err)
	}
	el := func(id string) string { return `document.getElementById('` + id + `')` }
	idle := ` && !!window.htmx && !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`
	wait := func(what, cond string) { t.Helper(); r.waitFor(t, what, cond+idle) }
	click := func(id string) {
		t.Helper()
		if ok, err := scenario.Eval[bool](r.b, `(() => { const b = `+el(id)+`; if (!b || b.disabled) return false; b.click(); return true; })()`); err != nil || !ok {
			t.Fatalf("no enabled %s: %v", id, err)
		}
	}

	typeIn := func(id, text string) {
		t.Helper()
		if _, err := scenario.Eval[bool](r.b, `(() => { const e = `+el(id)+`; e.focus(); e.select(); return true; })()`); err != nil {
			t.Fatal(err)
		}
		if err := r.b.SendKeys("#"+id, text); err != nil {
			t.Fatalf("type in %s: %v", id, err)
		}
	}
	open := func(path string) {
		t.Helper()
		if err := r.b.Navigate(strings.TrimSuffix(in.URL, "/") + path); err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
	}

	wait("first run on an empty home", `location.pathname.endsWith('/setup') && !!`+el("setup-form"))

	// Data sharing first: setup refuses a key while model requests are off.
	const endpoint = "http://127.0.0.1:9/v1"
	open("/settings?section=sharing")
	wait("the sharing section", `!!`+el("sharing-model-request-endpoint")+` && !!`+el("sharing-model-request-switch-toggle"))
	// Set and saved in one evaluation: the stream draws the section again as it
	// connects, and a redraw during the typing would take the field away.
	r.waitFor(t, "the endpoint set and its save pressed", lanePress("#sharing-model-request-endpoint-save", el("sharing-model-request-endpoint")+`?.defaultValue === '`+endpoint+`'`, `(() => {
  if (!b.form['htmx-internal-data']) return false;
  const e = b.form.querySelector('#sharing-model-request-endpoint');
  e.value = '`+endpoint+`';
  e.dispatchEvent(new Event('input', {bubbles: true}));
  return e.value === '`+endpoint+`';
})()`))
	wait("the endpoint stored", el("sharing-model-request-endpoint")+`?.defaultValue === '`+endpoint+`'`)
	click("sharing-model-request-switch-toggle")
	wait("model requests on", el("sharing-model-request-switch-toggle")+`?.getAttribute('aria-checked') === 'true'`)

	// The first-run form, saved: the key is stored and the shell opens.
	open("/setup")
	wait("the setup form", `!!`+el("setup-form")+` && `+el("setup-privacy")+`?.dataset.consent === 'on'`)
	if _, err := scenario.Eval[bool](r.b, `(() => { const s = `+el("setup-provider")+`; s.value = 'llm.openai-chat'; return s.value === 'llm.openai-chat'; })()`); err != nil {
		t.Fatal(err)
	}
	typeIn("setup-key", "sk-lane-first-run")
	typeIn("setup-base-url", endpoint)
	typeIn("setup-model", "m-1")
	click("setup-save")
	wait("the shell after the save", `!location.pathname.endsWith('/setup') && !!`+el("product-status")+` && !!`+el("ui-state"))

	open("/settings?section=general")
	wait("the this-browser card with its notify island", el("this-browser")+` && !!document.querySelector('dsh-notify')`+
		` && `+el("notify-state")+`?.dataset.notify === 'off'`)
	open("/about")
	wait("the about page", `!!`+el("about-release"))

	if v := in.page.Evidence().Violations; len(v) > 0 {
		for _, x := range v {
			t.Errorf("csp: %s blocked %s at %s:%d", x.Directive, x.BlockedURI, x.SourceFile, x.Line)
		}
	}
}

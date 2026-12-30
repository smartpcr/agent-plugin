//go:build scenario

package web

import (
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestLaneSettingsProvidersFromAFreshHome is the providers page's browser half
// (Stage 8.7, DH-D-UISET-3/4): on a fresh home, with nothing pre-seeded, the
// owner sets the model-request endpoint and switches model requests on in the
// Data sharing section, which enables Add provider; two providers of one
// protocol are added, and the add form comes back empty after each. A refused
// models edit keeps the typed models beside the stored ones; a save of another
// provider keeps the other unsaved models and add-form drafts, while an unsaved
// key is never carried over. A save made stale by another tab's models keeps
// its draft, marked as a conflict beside the accepted models.
func TestLaneSettingsProvidersFromAFreshHome(t *testing.T) {
	besideAnother(t)
	in := Start(t, Options{Home: scenario.Home(shortT{t})})
	r := &laneRun{in: in, b: in.Browser, proxy: newLaneProxy(t, in.URL)}
	t.Cleanup(func() { in.Stop() })
	if err := r.b.Navigate(r.proxy.URL() + strings.TrimPrefix(in.SignIn, in.URL)); err != nil {
		t.Fatalf("sign in: %v", err)
	}
	el := func(id string) string { return `document.getElementById('` + id + `')` }
	live := `document.getElementById('ui-state')?.dataset.state === 'live' && !!window.htmx`
	// htmx readies swapped-in forms when they settle; a click before that
	// would submit natively, so every wait also waits for htmx to be idle.
	idle := ` && !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`
	wait := func(what, cond string) { t.Helper(); r.waitFor(t, what, cond+idle) }
	typeIn := func(id, text string) {
		t.Helper()
		if _, err := scenario.Eval[bool](r.b, `(() => { const e = `+el(id)+`; e.focus(); e.select(); return true; })()`); err != nil {
			t.Fatal(err)
		}
		if err := r.b.SendKeys("#"+id, text); err != nil {
			t.Fatalf("type %q in %s: %v", text, id, err)
		}
	}
	click := func(id string) {
		t.Helper()
		if ok, err := scenario.Eval[bool](r.b, `(() => { const b = `+el(id)+`; if (!b || b.disabled) return false; b.click(); return true; })()`); err != nil || !ok {
			t.Fatalf("no enabled %s: %v", id, err)
		}
	}
	q := strconv.Quote

	// Data sharing: the endpoint field, then the switch.
	const endpoint = "http://127.0.0.1:9/v1"
	if err := r.b.Navigate(r.proxy.URL() + "/settings?section=sharing"); err != nil {
		t.Fatalf("open the sharing section: %v", err)
	}
	wait("the sharing section with the model-request endpoint field", live+` && !!`+el("sharing-model-request-endpoint")+
		` && `+el("sharing-model-request-switch-toggle")+`?.getAttribute('aria-checked') === 'false'`)
	// Set and saved in one evaluation: the stream draws the section again as it
	// connects, and a redraw during the typing would take the field away.
	r.waitFor(t, "the endpoint set and its save pressed", lanePress("#sharing-model-request-endpoint-save", el("sharing-model-request-endpoint")+`?.defaultValue === `+q(endpoint), `(() => {
  if (!b.form['htmx-internal-data']) return false;
  const e = b.form.querySelector('#sharing-model-request-endpoint');
  e.value = `+q(endpoint)+`;
  e.dispatchEvent(new Event('input', {bubbles: true}));
  return e.value === `+q(endpoint)+`;
})()`))
	wait("the endpoint stored and redrawn", el("sharing-model-request-endpoint")+`?.defaultValue === `+q(endpoint))
	click("sharing-model-request-switch-toggle")
	wait("model requests switched on", el("sharing-model-request-switch-toggle")+`?.getAttribute('aria-checked') === 'true'`)

	// Model providers: Add is enabled; two routes of one protocol are added.
	if err := r.b.Navigate(r.proxy.URL() + "/settings?section=providers"); err != nil {
		t.Fatalf("open the providers section: %v", err)
	}
	wait("the providers section with Add provider enabled", live+` && `+el("providers-consent")+`?.dataset.on === 'true' && `+el("provider-add-save")+`?.disabled === false`)
	for _, id := range []string{"work", "home"} {
		typeIn("provider-add-id", id)
		typeIn("provider-add-base-url", endpoint)
		typeIn("provider-add-models", id+"-1")
		click("provider-add-save")
		wait("provider "+id+" added and the add form emptied", el("provider-"+id+"-models")+`?.defaultValue === `+q(id+"-1")+
			` && `+el("provider-add-id")+`.value === '' && `+el("provider-add-base-url")+`.value === '' && `+el("provider-add-models")+`.value === ''`)
	}

	// A refused models edit keeps what was typed beside the stored models.
	typeIn("provider-work-models", "a b")
	click("provider-work-models-save")
	wait("the refused edit's draft kept", el("settings-providers")+`.dataset.outcome === 'failed'`+
		` && `+el("provider-work-models")+`.defaultValue === 'work-1' && `+el("provider-work-models")+`.value === 'a b'`)

	// Saving work's models keeps home's models draft and the add form's draft;
	// home's unsaved key is cleared, never carried over.
	typeIn("provider-home-models", "home-draft")
	typeIn("provider-add-id", "draft-id")
	typeIn("provider-home-key", "sk-lane-unsaved")
	typeIn("provider-work-models", "work-2")
	click("provider-work-models-save")
	wait("work's models saved, the other drafts kept, the key cleared", el("provider-work-models")+`.defaultValue === 'work-2' && `+el("provider-work-models")+`.value === 'work-2'`+
		` && `+el("provider-home-models")+`.defaultValue === 'home-1' && `+el("provider-home-models")+`.value === 'home-draft'`+
		` && `+el("provider-add-id")+`.value === 'draft-id' && `+el("provider-home-key")+`.value === ''`+
		` && !`+el("provider-work-models")+`.hasAttribute('data-conflict') && !`+el("provider-home-models")+`.hasAttribute('data-conflict')`)

	// Another tab saves home's models (a request made with this page's
	// headers, its answer not swapped in); this tab's save of its home draft is
	// then stale, and its answer shows the other tab's models. The draft is
	// kept, marked as a conflict beside the accepted models.
	if ok, err := scenario.Eval[bool](r.b, `(async () => {
		const f = `+el("provider-home-models-form")+`;
		const body = new URLSearchParams({_token: f.querySelector('[name=_token]').value, models: 'remote-model'});
		const res = await fetch('/providers/home/models', {method: 'PUT', headers: JSON.parse(f.getAttribute('hx-headers')), body});
		return res.ok && (await res.text()).includes('data-outcome="saved"');
	})()`); err != nil || !ok {
		t.Fatalf("the other tab's models save: %v", err)
	}
	click("provider-home-models-save")
	wait("the stale save's draft kept as a conflict beside the other tab's models", el("settings-providers")+`.dataset.outcome === 'stale'`+
		` && `+el("provider-home-models")+`.defaultValue === 'remote-model' && `+el("provider-home-models")+`.value === 'home-draft'`+
		` && `+el("provider-home-models")+`.hasAttribute('data-conflict')`+
		` && getComputedStyle(`+el("provider-home-models-conflict")+`).display !== 'none' && `+el("provider-home-models-conflict")+`.textContent.includes('remote-model')`+
		` && `+el("provider-add-id")+`.value === 'draft-id'`)
	// Saving the kept draft over the accepted models settles the conflict.
	click("provider-home-models-save")
	wait("the kept draft saved and the conflict settled", el("settings-providers")+`.dataset.outcome === 'saved'`+
		` && `+el("provider-home-models")+`.defaultValue === 'home-draft' && `+el("provider-home-models")+`.value === 'home-draft'`+
		` && !`+el("provider-home-models")+`.hasAttribute('data-conflict')`)

	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

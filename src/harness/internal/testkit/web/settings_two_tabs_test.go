//go:build scenario

package web

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// settingsField finds the live settings form of tools.prompt's path.
func settingsField(path string) string {
	return `document.querySelector('section[data-entry="tools.prompt"] form.settings-field[data-path="` + path + `"]')`
}

// TestLaneSettingsLiveEditTwoTabs is TC-32's browser half (Stage 8.7, DH-T-UISET
// two tabs): two Chrome tabs signed in as the owner on the Live settings page.
// A setting saved in tab A redraws in tab B over the live stream; B's unsaved
// draft of another field survives the redraw, and its draft of the same field
// is kept beside the accepted value (data-conflict) rather than lost, and stays
// marked through a later redraw for another field. A's own save is no
// conflict, and B's Reset drops its draft for the inherited value.
func TestLaneSettingsLiveEditTwoTabs(t *testing.T) {
	// No session is needed: a plain release dsh web on a fresh home.
	in := Start(t, Options{Home: scenario.Home(shortT{t})})
	a := &laneRun{in: in, b: in.Browser, proxy: newLaneProxy(t, in.URL)}
	t.Cleanup(func() { in.Stop() })
	if err := a.b.Navigate(a.proxy.URL() + strings.TrimPrefix(in.SignIn, in.URL)); err != nil {
		t.Fatalf("sign in: %v", err)
	}
	cookies, err := a.b.Cookies()
	if err != nil || len(cookies) == 0 {
		t.Fatalf("tab A holds no owner session cookie: %v %v", cookies, err)
	}
	c := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile-B"), s73PeerLife)
	for _, k := range cookies {
		if err := c.SetCookie(a.proxy.URL()+"/", k.Name, k.Value); err != nil {
			t.Fatalf("signing in tab B: %v", err)
		}
	}
	b := &laneRun{in: a.in, b: c, proxy: a.proxy}

	prefix, suffix := settingsField("config.personaPrefix"), settingsField("config.personaSuffix")
	value := func(form string) string { return `(` + form + `?.querySelector('[name="value"]'))` }
	ready := `document.getElementById('ui-state')?.dataset.state === 'live' && !!window.htmx && !!` + value(prefix) + ` && !!` + value(suffix)
	for _, r := range []*laneRun{a, b} {
		if err := r.b.Navigate(r.proxy.URL() + "/settings?section=live"); err != nil {
			t.Fatalf("open the settings page: %v", err)
		}
		r.waitFor(t, "the live settings page", ready)
	}
	id := func(r *laneRun, form string) string {
		s, err := scenario.Eval[string](r.b, value(form)+`?.id || ''`)
		if err != nil || s == "" {
			t.Fatalf("the field has no id: %q %v", s, err)
		}
		return "#" + s
	}
	typeIn := func(r *laneRun, form, text string) {
		t.Helper()
		sel := id(r, form)
		if _, err := scenario.Eval[bool](r.b, `(() => { const e = document.querySelector('`+sel+`'); e.focus(); e.select(); return true; })()`); err != nil {
			t.Fatal(err)
		}
		if err := r.b.SendKeys(sel, text); err != nil {
			t.Fatalf("type %q: %v", text, err)
		}
	}
	click := func(r *laneRun, form, button string) {
		t.Helper()
		ok, err := scenario.Eval[bool](r.b, `(() => { const b = `+form+`?.querySelector('[id$="-`+button+`"]'); if (!b) return false; b.click(); return true; })()`)
		if err != nil || !ok {
			t.Fatalf("no %s button: %v", button, err)
		}
	}
	q := strconv.Quote
	// htmx readies swapped-in forms when they settle; a click before that
	// would not go through htmx, so waits before a click also wait for idle.
	idle := ` && !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling')`

	// B drafts both fields; A saves the opening.
	typeIn(b, suffix, "suffix draft")
	typeIn(b, prefix, "prefix draft")
	typeIn(a, prefix, "Saved in A.")
	click(a, prefix, "save")

	a.waitFor(t, "tab A holding its own save without a conflict",
		value(prefix)+`.defaultValue === `+q("Saved in A.")+` && `+value(prefix)+`.value === `+q("Saved in A.")+` && !`+value(prefix)+`.hasAttribute('data-conflict')`)
	b.waitFor(t, "tab B redrawn with A's value, its own draft kept and marked",
		value(prefix)+`.defaultValue === `+q("Saved in A.")+` && `+value(prefix)+`.value === "prefix draft" && `+value(prefix)+`.hasAttribute('data-conflict')`+
			` && getComputedStyle(`+prefix+`.querySelector('.settings-conflict')).display !== 'none' && `+prefix+`.querySelector('.settings-conflict').textContent.includes(`+q("Saved in A.")+`)`)
	b.waitFor(t, "tab B's draft of the other field kept", value(suffix)+`.value === "suffix draft" && !`+value(suffix)+`.hasAttribute('data-conflict')`)
	a.waitFor(t, "tab A idle before its next save", `true`+idle)

	// A saves the other field: B's redraw leaves the opening's value unchanged,
	// and its unresolved conflict stays marked and shown.
	typeIn(a, suffix, "Closed in A.")
	click(a, suffix, "save")
	b.waitFor(t, "tab B redrawn with A's other value, the opening's conflict still shown",
		value(suffix)+`.defaultValue === `+q("Closed in A.")+` && `+value(suffix)+`.value === "suffix draft" && `+value(suffix)+`.hasAttribute('data-conflict')`+
			` && `+value(prefix)+`.value === "prefix draft" && `+value(prefix)+`.hasAttribute('data-conflict')`+
			` && getComputedStyle(`+prefix+`.querySelector('.settings-conflict')).display !== 'none'`+idle)

	// B resets the opening: its draft goes and both tabs show the inherited value.
	click(b, prefix, "reset")
	inherited := value(prefix) + `.defaultValue !== ` + q("Saved in A.")
	b.waitFor(t, "tab B's reset dropping its draft", inherited+` && `+value(prefix)+`.value === `+value(prefix)+`.defaultValue && !`+value(prefix)+`.hasAttribute('data-conflict')`)
	a.waitFor(t, "tab A redrawn with the inherited value", inherited+` && `+value(prefix)+`.value === `+value(prefix)+`.defaultValue`)
	b.waitFor(t, "tab B's other draft still kept", value(suffix)+`.value === "suffix draft"`)

	if w := a.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

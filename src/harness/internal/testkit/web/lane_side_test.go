//go:build scenario

package web

import (
	"net/url"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// lanePanes is the expression of the split side panel's two pane rectangles,
// or null while the panel is not split into two drawn panes.
const lanePanes = `(() => { const p = [...document.querySelectorAll('#side.side-split > .side-pane')].map((e) => e.getBoundingClientRect()); return p.length === 2 && p[0].width > 0 && p[1].width > 0 ? p : null; })()`

// laneReady is the start of an expression that holds once the page has loaded,
// htmx (whose forms the side panel's controls are) is ready, the stream has
// drawn the aside and every framed island in the aside (a terminal tab) shows
// its frame, so a click does not land on a node about to be replaced or moved:
// the island loader keeps a frame hidden until it mounts, then shows it, which
// pushes the controls below it down by the frame's height.
const laneReady = `document.readyState === 'complete' && !!window.htmx && document.getElementById('ui-state')?.dataset.state === 'live' && document.getElementById('ui-state').dataset.epoch !== '0' && ![...document.querySelectorAll('#aside [data-island][data-frame]')].some((el) => !el.querySelector(':scope > iframe:not([hidden])')) && `

// TestLaneSidePanesSplit is the side panel's layout (DH-D-UISIDE-3) in the
// browser: three terminal tabs, the panel split and two tabs moved to the
// second pane; the panes stand side by side, half each, where the panel has
// room and stack where it does not; a page whose second pane shows its
// second tab keeps that choice when the stream draws the aside on connecting
// and again after a dropped network comes back; a layout another page puts
// is drawn here by the stream. No tripwire fires.
func TestLaneSidePanesSplit(t *testing.T) {
	besideAnother(t)
	r := startLane(t)
	if err := r.b.Viewport(1440, 900); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	base := r.proxy.URL() + "/sessions/" + laneSession
	if err := r.b.Navigate(base + "?side=t1"); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 3 {
		r.waitFor(t, "the side panel's New terminal button", laneReady+`!!document.querySelector('#aside form.side-new button')`)
		if err := r.b.Click("#aside form.side-new button"); err != nil {
			t.Fatalf("new terminal %d: %v", i, err)
		}
		r.waitFor(t, "the new terminal's tab", `/[?&]side=term(%3A|:)/.test(location.search) && !`+jsQuote(ids)+`.includes(new URLSearchParams(location.search).get('side'))`)
		id, err := scenario.Eval[string](r.b, `new URLSearchParams(location.search).get('side')`)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	r.waitFor(t, "the loaded page", laneReady+`true`)
	if err := r.b.Click(`#side > form.side-layout button`); err != nil {
		t.Fatalf("split: %v", err)
	}
	r.waitFor(t, "the split panel", `!!document.querySelector('#side.side-split > .side-pane[data-pane="1"]')`)
	for _, id := range ids[1:] {
		sel := `#side .side-pane[data-pane="0"] .side-tab[data-tab="` + id + `"] form.side-layout button`
		r.waitFor(t, "the move button of "+id, laneReady+`!!document.querySelector('`+sel+`')`)
		if err := r.b.Click(sel); err != nil {
			t.Fatalf("move %s: %v", id, err)
		}
		r.waitFor(t, id+" in the second pane", `!!document.querySelector('#side .side-pane[data-pane="1"] .side-tab[data-tab="`+id+`"]')`)
	}

	// The second pane shows its second tab, not its first (the default).
	second, err := scenario.Eval[string](r.b, `document.querySelectorAll('#side .side-pane[data-pane="1"] .side-tab')[1]?.dataset.tab || ''`)
	if err != nil || second == "" {
		t.Fatalf("the second pane's second tab: %q %v", second, err)
	}
	if err := r.b.Navigate(base + "?side=" + url.QueryEscape(ids[0]) + "&side2=" + url.QueryEscape(second)); err != nil {
		t.Fatal(err)
	}
	chosen := `!!document.querySelector('#side .side-pane[data-pane="1"] .side-tab[data-tab="` + second + `"] > a[aria-current="page"]')`
	r.waitFor(t, "the live stream's first draw", `(() => { const s = document.getElementById('ui-state'); return s?.dataset.state === 'live' && s.dataset.epoch !== '0'; })()`)
	r.waitFor(t, "the drawn panes", lanePanes+` !== null`)
	if ok, err := scenario.Eval[bool](r.b, chosen); err != nil || !ok {
		t.Errorf("the stream's first draw lost the second pane's tab (%v)", err)
	}
	if ok, err := scenario.Eval[bool](r.b, `(() => { const [a, b] = `+lanePanes+`; return a.right <= b.left && Math.abs(a.top - b.top) < 2 && Math.abs(a.width - b.width) < 2 && a.width >= 200; })()`); err != nil || !ok {
		p, _ := scenario.Eval[string](r.b, `JSON.stringify(`+lanePanes+`)`)
		t.Errorf("the panes are not side by side, half each: %s (%v)", p, err)
	}

	// A dropped network: the stream reconnects and redraws the aside (a new
	// #side) for both panes' tabs.
	if _, err := scenario.Eval[bool](r.b, `(document.getElementById('side').dataset.lane = 'old', window.dispatchEvent(new Event('offline')), true)`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the offline state", `document.getElementById('ui-state')?.dataset.state === 'offline'`)
	if _, err := scenario.Eval[bool](r.b, `(window.dispatchEvent(new Event('online')), true)`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the redrawn aside", `document.getElementById('ui-state')?.dataset.state === 'live' && !!document.getElementById('side') && !document.querySelector('#side[data-lane]')`)
	if ok, err := scenario.Eval[bool](r.b, chosen); err != nil || !ok {
		t.Errorf("the reconnect's draw lost the second pane's tab (%v)", err)
	}

	// Too narrow for two panes beside each other: they stack.
	if err := r.b.Viewport(900, 900); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the stacked panes", `(() => { const p = `+lanePanes+`; return !!p && p[1].top >= p[0].bottom; })()`)

	// Another page shows one pane (a put this page does not navigate on): the
	// stream draws it here.
	if _, err := scenario.Eval[bool](r.b, `(() => { const f = document.querySelector('#side > form.side-layout'); fetch(f.getAttribute('hx-put'), {method: 'PUT', body: new URLSearchParams(new FormData(f)), credentials: 'same-origin', redirect: 'manual'}); return true; })()`); err != nil {
		t.Fatal(err)
	}
	r.waitFor(t, "the panel drawn by the stream as one pane", `!!document.getElementById('side') && !document.querySelector('#side.side-split') && document.querySelectorAll('#side > .side-pane').length === 1`)
	if w := r.in.Stop(); !w.Empty() {
		t.Errorf("tripwires %+v", w)
	}
}

// jsQuote is a JavaScript array literal of the strings.
func jsQuote(s []string) string {
	b := "["
	for i, v := range s {
		if i > 0 {
			b += ","
		}
		b += "'" + v + "'"
	}
	return b + "]"
}

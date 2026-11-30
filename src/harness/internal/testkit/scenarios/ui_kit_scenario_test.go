//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// galleryLayer adds ui.gallery, which only a testhook build carries
// (internal/boot/builtin/testhook.go), to the web profile.
const galleryLayer = "- insert:\n    - id: ui.gallery\n      name: ui.gallery\n"

// galleryTabbable is k-dialog's tabbable selector (kit/dialog.js), so the
// scenario knows the dialog's last control as the module does.
const galleryTabbable = `a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])`

// startGallery builds dsh with the testhook tag, starts a listening host
// (DSH_SCENARIO_WEB_ARGS, host_web_test.go) with ui.gallery on a fresh home,
// signs Chromium in with the printed launch link and returns the driver, the
// origin and the host.
func startGallery(t *testing.T) (*chromium, string, *webHost) {
	t.Helper()
	drive := newChromium(t)
	bin := dshBinary(t, "testhook")
	host := startWebHost(t, bin, host4Dir(t), nil, writeLayer(t, s19NoOpen), writeLayer(t, galleryLayer))
	t.Cleanup(func() { stopHost(t, host.dshHost) })
	return drive, drive.signIn(t, host.link), host
}

// openGallery loads /gallery in a new tab and waits for htmx and k-dialog.
func openGallery(t *testing.T, drive *chromium, origin string) {
	t.Helper()
	if s := drive.step(t, "chromium", "open", origin+"/gallery"); s.Status != 200 {
		t.Fatalf("opening /gallery: %d at %s", s.Status, s.URL)
	}
	// A desktop window: under 768 px the frame's fixed drawer link lies over the
	// header's end, where the appearance menu is.
	if err := drive.active(t).Viewport(1280, 900); err != nil {
		t.Fatalf("sizing the window: %v", err)
	}
	drive.awaitTrue(t, 15*time.Second, "htmx and k-dialog", `window.htmx && customElements.get('k-dialog')`)
}

// focusedID is the id of the active tab's focused element.
func focusedID(t *testing.T, drive *chromium) string {
	t.Helper()
	var id string
	drive.eval(t, `document.activeElement ? document.activeElement.id : ''`, &id)
	return id
}

// wire scrolls id into view, so its island loads, and waits for element's
// definition.
func wire(t *testing.T, drive *chromium, id, element string) {
	t.Helper()
	var ok bool
	drive.eval(t, fmt.Sprintf(`(document.getElementById(%s).scrollIntoView(), true)`, jsString(id)), &ok)
	drive.awaitTrue(t, 10*time.Second, element+" loaded", fmt.Sprintf(`customElements.get(%s)`, jsString(element)))
}

// focusOn moves focus to id from script.
func focusOn(t *testing.T, drive *chromium, id string) {
	t.Helper()
	var ok bool
	drive.eval(t, fmt.Sprintf(`(document.getElementById(%s).focus(), document.activeElement.id === %[1]s)`, jsString(id)), &ok)
	if !ok {
		t.Fatalf("%s did not take focus", id)
	}
}

// keyTo presses key and waits for focus to reach want.
func keyTo(t *testing.T, drive *chromium, what, key, want string) {
	t.Helper()
	drive.press(t, key)
	drive.awaitTrue(t, 5*time.Second, what, fmt.Sprintf(`document.activeElement && document.activeElement.id === %s`, jsString(want)))
}

// noPageFaults fails the scenario on a console error or a policy violation in
// any tab of either window.
func noPageFaults(t *testing.T, drive *chromium) {
	t.Helper()
	for i, b := range append(append([]*browser.Browser(nil), drive.tabs...), drive.private) {
		if b == nil {
			continue
		}
		where := fmt.Sprintf("tab %d", i+1)
		if b == drive.private {
			where = "the second profile"
		}
		if errs := b.Evidence().ConsoleErrors; len(errs) != 0 {
			t.Errorf("console errors in %s: %q", where, errs)
		}
	}
	if v := drive.violations(); len(v) != 0 {
		t.Errorf("policy violations: %q", v)
	}
}

// galleryWidgetTable reads the roles, names and states of the gallery's
// widgets from the DOM and lists every rule of the widget table
// (docs/harness/areas/ui-kit.md DH-D-UIKIT-4) the page breaks now, with the state it read.
// It is a DOM read of the ARIA the page sets, not Chromium's accessibility
// tree: the driver has no Accessibility domain call (see uikit1Open).
const galleryWidgetTable = `(() => {
	const bad = [], seen = {};
	const byId = (id) => id ? document.getElementById(id) : null;
	const text = (e) => e ? e.textContent.trim().replace(/\s+/g, ' ') : '';
	const name = (e) => {
		if (!e) return '';
		const l = e.getAttribute('aria-label');
		if (l) return l.trim();
		const by = e.getAttribute('aria-labelledby');
		if (by) return by.split(/\s+/).map((i) => text(byId(i))).join(' ').trim();
		if (e.labels && e.labels.length) return text(e.labels[0]);
		return text(e);
	};
	const role = (e) => e.getAttribute('role') || ({ dialog: 'dialog', a: 'link', button: 'button' })[e.localName] || '';
	const need = (ok, rule) => { if (!ok) bad.push(rule); };
	for (const d of document.querySelectorAll('#dialogs dialog')) {
		seen['dialog ' + d.id] = { open: d.open, modal: d.matches(':modal'), name: name(d) };
		need(['dialog', 'alertdialog'].includes(role(d)) && name(d), 'dialog ' + d.id + ': role dialog or alertdialog with a name');
		need(!d.open || d.matches(':modal'), 'dialog ' + d.id + ': an open dialog is modal');
	}
	const mo = byId('gallery-menu-open'), mp = byId('gallery-menu');
	if (mo && mp) {
		const open = mp.matches(':popover-open'), m = mp.querySelector('[role="menu"]');
		const items = Array.from(mp.querySelectorAll('[role="menuitem"]'));
		const off = byId('gallery-menu-blocked');
		seen.menu = { open, expanded: mo.getAttribute('aria-expanded'), items: items.map(name) };
		need(mo.getAttribute('aria-haspopup') === 'menu', 'menu: the opener has aria-haspopup menu');
		need(mo.getAttribute('aria-expanded') === String(open), 'menu: the opener aria-expanded is ' + open);
		need(m && name(m) === name(mo), 'menu: the menu is named by its opener');
		need(items.length === 3 && items.every((i) => name(i)), 'menu: three named menu items');
		need(off && off.getAttribute('aria-disabled') === 'true' && text(byId(off.getAttribute('aria-describedby'))), 'menu: the disabled item has aria-disabled and its reason');
	}
	for (const tl of document.querySelectorAll('[role="tablist"]')) {
		const tabs = Array.from(tl.querySelectorAll('[role="tab"]'));
		const sel = tabs.filter((x) => x.getAttribute('aria-selected') === 'true');
		seen['tabs ' + tl.id] = tabs.map((x) => x.id + '=' + x.getAttribute('aria-selected'));
		need(name(tl), 'tabs ' + tl.id + ': the tab list has a name');
		need(sel.length === 1, 'tabs ' + tl.id + ': exactly one tab is selected');
		for (const x of tabs) {
			const p = byId(x.getAttribute('aria-controls'));
			need(p && role(p) === 'tabpanel' && p.getAttribute('aria-labelledby') === x.id, 'tabs: ' + x.id + ' controls a tab panel labelled by it');
			need(p && p.hidden === (x.getAttribute('aria-selected') !== 'true'), 'tabs: the panel of ' + x.id + ' shows exactly when it is selected');
		}
	}
	const tip = byId('gallery-tip'), dc = byId('gallery-described');
	if (tip && dc) {
		seen.tooltip = { open: tip.matches(':popover-open') };
		need(role(tip) === 'tooltip' && text(tip), 'tooltip: role tooltip with text');
		need((dc.getAttribute('aria-describedby') || '').split(/\s+/).includes(tip.id), 'tooltip: the described control points at it');
	}
	const q = byId('gallery-pick-q');
	if (q) {
		const lb = byId(q.getAttribute('aria-controls'));
		const opts = lb ? Array.from(lb.querySelectorAll('[role="option"]')) : [];
		const ad = q.getAttribute('aria-activedescendant');
		seen.picklist = { expanded: q.getAttribute('aria-expanded'), hidden: lb ? lb.hidden : null, active: ad, options: opts.map((o) => o.id + '=' + o.getAttribute('aria-selected')) };
		need(role(q) === 'combobox' && name(q), 'pick list: the input is a named combobox');
		need(lb && role(lb) === 'listbox' && name(lb), 'pick list: it controls a named listbox');
		need(lb && q.getAttribute('aria-expanded') === String(!lb.hidden), 'pick list: aria-expanded matches the listbox shown');
		need(!ad || (byId(ad) && byId(ad).getAttribute('aria-selected') === 'true'), 'pick list: the active option is selected');
		need(opts.filter((o) => o.getAttribute('aria-selected') === 'true').length <= 1, 'pick list: at most one option is selected');
	}
	return { bad, seen };
})()`

// widgetTable checks the active tab against galleryWidgetTable after step and
// logs what it read, so a failed run keeps the reads.
func widgetTable(t *testing.T, drive *chromium, step string) {
	t.Helper()
	var r struct {
		Bad  []string        `json:"bad"`
		Seen json.RawMessage `json:"seen"`
	}
	drive.eval(t, galleryWidgetTable, &r)
	t.Logf("widget table after %s: %s", step, r.Seen)
	for _, b := range r.Bad {
		t.Errorf("after %s: %s", step, b)
	}
}

// galleryKitBlocked runs before every document of the second profile: the kit
// modules' elements are never defined, so each island keeps the markup the
// host drew, as when the modules do not load. The names it refused are kept
// in window.dshBlocked, so the scenario sees the block took effect.
const galleryKitBlocked = `(() => {
	const kit = new Set(['k-dialog', 'k-menu', 'k-tabs', 'k-tip', 'k-combobox']);
	const define = CustomElementRegistry.prototype.define;
	window.dshBlocked = [];
	CustomElementRegistry.prototype.define = function (n, c, o) {
		if (kit.has(n)) { window.dshBlocked.push(n); return; }
		return define.call(this, n, c, o);
	};
})()`

// page2 drives the second profile's page, which the driver's helpers (they act on
// the normal window's active tab) do not reach.
type page2 struct {
	t *testing.T
	b *browser.Browser
}

func (p page2) eval(expr string, out any) {
	p.t.Helper()
	raw, err := browser.Eval[json.RawMessage](p.b, expr)
	if err == nil {
		err = json.Unmarshal(raw, out)
	}
	if err != nil {
		p.t.Fatalf("second profile: evaluating in the page: %v", err)
	}
}

func (p page2) press(key string) {
	p.t.Helper()
	if err := p.b.Press(key); err != nil {
		p.t.Fatalf("second profile: pressing %q: %v", key, err)
	}
}

func (p page2) await(within time.Duration, what, cond string) {
	p.t.Helper()
	var last error
	for end := time.Now().Add(within); ; time.Sleep(50 * time.Millisecond) {
		ok, err := browser.Eval[bool](p.b, "!!("+cond+")")
		if err == nil && ok {
			return
		}
		last = err
		if time.Now().After(end) {
			p.t.Fatalf("second profile: %s: %s did not hold within %s (last error: %v)", what, cond, within, last)
		}
	}
}

func (p page2) focus(id string) {
	p.t.Helper()
	var ok bool
	p.eval(fmt.Sprintf(`(document.getElementById(%s).focus(), document.activeElement.id === %[1]s)`, jsString(id)), &ok)
	if !ok {
		p.t.Fatalf("second profile: %s did not take focus", id)
	}
}

// uikit1Open are the parts of DH-E-UIKIT-1 (docs/harness/areas/ui-kit.md, docs/stories/harness-DSH-M3/e2e-scenarios.md
// "The widgets are operable by keyboard alone") this scenario does not prove
// yet, each with what it waits on. While any is listed the scenario report's
// row is skipped with this list as its reason and the bridge's row reads "not
// run (skipped: " uikit1Summary ")", never passed, and a run that requires
// DH-E-UIKIT-1 fails (scenario.Main): the steps that are implemented still run
// and fail the row on any fault.
var uikit1Open = []string{
	"dialog > menu > submenu with three Escapes each closing one layer: the gallery draws no menu inside a dialog and the kit has no submenu",
	"Enter in a k-submit field during and after composition with a Chinese input method: the kit has no k-submit island and the driver has no IME composition (Input.imeSetComposition)",
	"a k-copy announcing \"Copied\" once in the live region: the kit has no k-copy island and the gallery no code block to copy",
	"the accessibility tree after each step: the driver has no Accessibility domain call, so the DOM ARIA read of galleryWidgetTable stands in",
	"the pick list is filtered: the gallery's example list ignores q, so only the query round trip, the announcement and the choice are observed, not a narrowed list",
	"in the second profile the dialog behaves the same: without k-dialog the host's <dialog open> is non-modal by design (kit/dialog.js), so only that it opens, its controls take Tab and its Close button closes it are checked",
}

// TestDialogTrapsAndReturnsFocus: the gallery's widgets are operable from the
// keyboard in a real Chromium against the real host (docs/harness/areas/ui-kit.md
// DH-E-UIKIT-1; DH-D-UIKIT-1, DH-D-UIKIT-4). Executed in DH-S-22 (step 22.7);
// authored in DH-S-21.
//
// The catalogue row: given the gallery on loopback, Chromium with script, a
// second profile with the kit modules blocked and a Chinese input method, when
// by keyboard only a dialog, a menu inside it and its submenu are opened and
// Escape is pressed three times; a menu is walked with arrows, Home, End and a
// letter; a tab list is walked; a tooltip is dismissed with Escape; a pick list
// is filtered and chosen; Enter is pressed in a k-submit field during and after
// composition; a code block is copied; the accessibility tree is read after
// each step; and the dialog and menu steps are repeated in the second profile,
// then focus never leaves an open dialog and returns to each opener, each
// Escape closes exactly one layer, the tree shows the widget table, composition
// never submits, "Copied" appears once in the live region, no policy violation
// is recorded, and in the second profile the dialog behaves the same and every
// menu item is reachable with Tab.
//
// This run covers part of it. Given the binary built from this checkout with
// the testhook tag, profile web with ui.gallery inserted on an empty temporary
// home, signed in through the printed launch link in headless Chromium
// (internal/testkit/browser; the preflight runs first and fails the run without
// a browser), when /gallery is opened and, with focus moved to each widget and
// every action from the keyboard, (1) each overlay opener takes Enter, its
// dialog is tabbed through one control past its last and closed with Escape,
// (2) the menu opener takes ArrowDown, ArrowDown, ArrowDown, ArrowDown, ArrowUp,
// Home, End, then "i" three times, then Escape, (3) the first tab list takes
// ArrowRight, ArrowRight, End, Home, ArrowLeft and Space, (4) the described
// control takes focus and then Escape, (5) the pick list's input takes "Reas",
// ArrowDown, ArrowDown and Enter, and the widget table (galleryWidgetTable) is
// read after each step; and (6) a second profile whose kit elements are never
// defined (galleryKitBlocked) signs in with a new launch link, opens /gallery,
// opens the menu with Enter and tabs through it, and opens the dialog with
// Enter, tabs through it and closes it with Enter on its Close button, then in
// (1) the dialog is modal with focus inside it at every step, Tab from its last
// control lands on its first, and after Escape it has left #dialogs and focus
// is on its opener; in (2) the menu opens on the first item, Down moves through
// the items (the disabled one included) and wraps, Up wraps back, Home and End
// jump, each "i" moves to the next item starting with it, wrapping, and Escape
// closes it with focus on the opener and aria-expanded false; in (3) focus
// moves and wraps over the tabs with only the selected tab in the Tab order,
// and Space selects the focused tab and shows only its panel; in (4) the
// tooltip shows while the control has focus and Escape hides it; in (5) typing
// opens the listbox, sends the query to the host and announces the list's
// result count in #announce, Down moves the active option and Enter requests
// the active option's choice; every widget-table read holds; in (6) the block
// took effect, each menu item takes focus from Tab in turn, the dialog opens,
// its controls take Tab and its Close button closes it; and no tab of either
// profile logged a console error or a policy violation. Cleanup: the host is
// stopped and the home and profiles deleted; on failure the test log keeps the
// widget-table reads.
//
// The rest of the row is listed in uikit1Open: while it is not empty, the row
// is recorded skipped with that list (uikit1Summary in the bridge's row) as its
// reason and stays open.
//
// Inputs: DSH_SCENARIO_WEB_ARGS (host_web_test.go); DSH_BROWSER (the
// preflight's browser).
//
//dsh:scenario DH-E-UIKIT-1
func TestDialogTrapsAndReturnsFocus(t *testing.T) {
	drive, origin, host := startGallery(t)
	openGallery(t, drive, origin)
	var modal bool
	if drive.eval(t, `!!document.querySelector('dialog:modal')`, &modal); modal {
		t.Fatal("a dialog is modal as the gallery loads")
	}
	widgetTable(t, drive, "the gallery loads")

	// (1) Every overlay: Enter on its opener, Tab past the last control, Escape.
	var openers []string
	drive.eval(t, `Array.from(document.querySelectorAll('[id^="gallery-open-"]'), e => e.id)`, &openers)
	if len(openers) == 0 {
		t.Fatal("the gallery shows no overlay opener")
	}
	t.Logf("evidence: the gallery shows %d overlay openers: %s", len(openers), strings.Join(openers, ", "))
	for _, opener := range openers {
		focusOn(t, drive, opener)
		drive.press(t, browser.KeyEnter)
		// Settled too: htmx focuses the swap's [autofocus] as it settles, after the
		// dialog is already modal.
		drive.awaitTrue(t, 5*time.Second, opener+" open", `document.querySelector('#dialogs dialog')?.matches(':modal') && !document.querySelector('.htmx-added, .htmx-settling, .htmx-swapping')`)
		widgetTable(t, drive, opener+" open")
		var ids []string
		drive.eval(t, fmt.Sprintf(`Array.from(document.querySelector('#dialogs dialog').querySelectorAll(%s)).filter(e => e.getClientRects().length).map(e => e.id || e.outerHTML)`, jsString(galleryTabbable)), &ids)
		if len(ids) == 0 {
			t.Fatalf("%s: the dialog has no tabbable control", opener)
		}
		// Check containment before the first press and after every press, so each
		// of the len(ids)+2 presses logged below is verified.
		presses := len(ids) + 2
		for i := 0; i <= presses; i++ {
			var inside bool
			drive.eval(t, `document.querySelector('#dialogs dialog').contains(document.activeElement)`, &inside)
			if !inside {
				t.Fatalf("%s: after %d Tab presses focus is on %q, outside the open dialog", opener, i, focusedID(t, drive))
			}
			if i < presses {
				drive.press(t, keyTab)
			}
		}
		// Tab from the last control wraps to the first.
		var wrapped bool
		drive.eval(t, fmt.Sprintf(`(() => {
			const d = document.querySelector('#dialogs dialog');
			const l = Array.from(d.querySelectorAll(%s)).filter(e => e.getClientRects().length);
			l[l.length - 1].focus();
			return document.activeElement === l[l.length - 1];
		})()`, jsString(galleryTabbable)), &wrapped)
		if !wrapped {
			t.Fatalf("%s: the dialog's last control did not take focus", opener)
		}
		drive.press(t, keyTab)
		drive.awaitTrue(t, 5*time.Second, opener+": Tab from the last control lands on the first",
			fmt.Sprintf(`(() => { const d = document.querySelector('#dialogs dialog'); const l = Array.from(d.querySelectorAll(%s)).filter(e => e.getClientRects().length); return document.activeElement === l[0]; })()`, jsString(galleryTabbable)))
		drive.press(t, keyEscape)
		drive.awaitTrue(t, 5*time.Second, opener+" closed", `!document.querySelector('#dialogs k-dialog') && !document.querySelector('dialog:modal')`)
		id := focusedID(t, drive)
		if id != opener {
			t.Errorf("%s: after Escape focus is on %q, want its opener", opener, id)
		}
		t.Logf("evidence: %s: focus stayed inside the open dialog for %d Tab presses over its %d tabbable controls, wrapped from the last control to the first, and after Escape returned to %q",
			opener, presses, len(ids), id)
		widgetTable(t, drive, opener+" closed")
	}

	// (2) The menu's arrows and its letter typeahead.
	wire(t, drive, "gallery-menu-open", "k-menu")
	focusOn(t, drive, "gallery-menu-open")
	keyTo(t, drive, "ArrowDown opens the menu on its first item", keyArrowDown, "gallery-menu-link")
	drive.awaitTrue(t, 5*time.Second, "the menu is open", `document.getElementById('gallery-menu').matches(':popover-open') && document.getElementById('gallery-menu-open').getAttribute('aria-expanded') === 'true'`)
	widgetTable(t, drive, "the menu opens")
	for _, s := range []struct{ what, key, want string }{
		{"ArrowDown to the second item", keyArrowDown, "gallery-menu-do"},
		{"ArrowDown to the disabled item", keyArrowDown, "gallery-menu-blocked"},
		{"ArrowDown wraps to the first item", keyArrowDown, "gallery-menu-link"},
		{"ArrowUp wraps to the last item", keyArrowUp, "gallery-menu-blocked"},
		{"Home jumps to the first item", keyHome, "gallery-menu-link"},
		{"End jumps to the last item", keyEnd, "gallery-menu-blocked"},
		{"a letter wraps to the next item starting with it", "i", "gallery-menu-link"},
		{"the letter again moves to the next such item", "i", "gallery-menu-do"},
		{"and again", "i", "gallery-menu-blocked"},
	} {
		keyTo(t, drive, "menu: "+s.what, s.key, s.want)
	}
	widgetTable(t, drive, "the menu is walked")
	keyTo(t, drive, "menu: Escape returns to the opener", keyEscape, "gallery-menu-open")
	drive.awaitTrue(t, 5*time.Second, "Escape closes the menu", `!document.getElementById('gallery-menu').matches(':popover-open') && document.getElementById('gallery-menu-open').getAttribute('aria-expanded') === 'false'`)
	widgetTable(t, drive, "the menu closes")

	// (3) The tab list: manual activation.
	wire(t, drive, "gallery-tabs", "k-tabs")
	drive.awaitTrue(t, 5*time.Second, "only the selected tab is in the Tab order", `document.getElementById('gallery-tabs-1').tabIndex === 0 && document.getElementById('gallery-tabs-2').tabIndex === -1`)
	focusOn(t, drive, "gallery-tabs-1")
	for _, s := range []struct{ what, key, want string }{
		{"ArrowRight to the second tab", keyArrowRight, "gallery-tabs-2"},
		{"ArrowRight wraps to the first tab", keyArrowRight, "gallery-tabs-1"},
		{"End jumps to the last tab", keyEnd, "gallery-tabs-2"},
		{"Home jumps to the first tab", keyHome, "gallery-tabs-1"},
		{"ArrowLeft wraps to the last tab", keyArrowLeft, "gallery-tabs-2"},
	} {
		keyTo(t, drive, "tabs: "+s.what, s.key, s.want)
	}
	var moved string
	drive.eval(t, `['gallery-tabs-1', 'gallery-tabs-2'].map(id => document.getElementById(id).getAttribute('aria-selected')).join()`, &moved)
	if moved != "true,false" {
		t.Errorf("moving focus selected a tab: aria-selected %s, want true,false", moved)
	}
	drive.press(t, " ")
	drive.awaitTrue(t, 5*time.Second, "Space selects the focused tab and shows only its panel", `(() => {
		const one = document.getElementById('gallery-tabs-1'), two = document.getElementById('gallery-tabs-2');
		return two.getAttribute('aria-selected') === 'true' && one.getAttribute('aria-selected') === 'false' &&
			two.tabIndex === 0 && one.tabIndex === -1 &&
			!document.getElementById('gallery-tabs-2-panel').hidden && document.getElementById('gallery-tabs-1-panel').hidden;
	})()`)
	widgetTable(t, drive, "a tab is selected")

	// (4) The tooltip.
	wire(t, drive, "gallery-described", "k-tip")
	focusOn(t, drive, "gallery-described")
	drive.awaitTrue(t, 5*time.Second, "the tooltip shows while its control has focus", `document.getElementById('gallery-tip').matches(':popover-open')`)
	widgetTable(t, drive, "the tooltip shows")
	drive.press(t, keyEscape)
	drive.awaitTrue(t, 5*time.Second, "Escape hides the tooltip", `!document.getElementById('gallery-tip').matches(':popover-open')`)
	widgetTable(t, drive, "the tooltip hides")

	// (5) The pick list: type, move, choose.
	wire(t, drive, "gallery-pick-q", "k-combobox")
	drive.awaitTrue(t, 5*time.Second, "the pick list starts closed", `document.getElementById('gallery-pick-q').getAttribute('aria-expanded') === 'false' && document.getElementById('gallery-pick-list').hidden`)
	widgetTable(t, drive, "the pick list loads")
	b := drive.active(t)
	from := len(b.Evidence().Requests)
	var cleared bool
	drive.eval(t, `(document.getElementById('announce').textContent = '', true)`, &cleared)
	focusOn(t, drive, "gallery-pick-q")
	for _, k := range "Reas" {
		drive.press(t, string(k))
	}
	drive.awaitTrue(t, 10*time.Second, "typing opens the listbox and announces the redrawn list", `(() => {
		const q = document.getElementById('gallery-pick-q'), l = document.getElementById('gallery-pick-list');
		return q.value === 'Reas' && q.getAttribute('aria-expanded') === 'true' && !l.hidden &&
			l.dataset.results && document.getElementById('announce').textContent === l.dataset.results &&
			!document.querySelector('.htmx-request, .htmx-settling, .htmx-swapping');
	})()`)
	if !requested(b, from, "q=Reas") {
		t.Errorf("typing in the pick list sent no query q=Reas to the host; requests: %s", requestLog(b, from))
	}
	widgetTable(t, drive, "the pick list is filtered")
	drive.press(t, keyArrowDown)
	drive.awaitTrue(t, 5*time.Second, "Down makes the first option active", `document.getElementById('gallery-pick-q').getAttribute('aria-activedescendant') === 'gallery-pick-o0'`)
	drive.press(t, keyArrowDown)
	drive.awaitTrue(t, 5*time.Second, "Down moves to the second option", `document.getElementById('gallery-pick-q').getAttribute('aria-activedescendant') === 'gallery-pick-o1' && document.getElementById('gallery-pick-o1').getAttribute('aria-selected') === 'true'`)
	widgetTable(t, drive, "an option is active")
	var choice string
	drive.eval(t, `document.getElementById('gallery-pick-o1').value`, &choice)
	from = len(b.Evidence().Requests)
	drive.press(t, browser.KeyEnter)
	deadline := time.Now().Add(10 * time.Second)
	for !requested(b, from, "choice="+choice) && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if !requested(b, from, "choice="+choice) {
		t.Errorf("Enter on the active option requested no choice=%s; requests: %s", choice, requestLog(b, from))
	}

	// (6) The second profile, kit elements never defined: the dialog and the menu.
	drive.private = drive.start(t, "private")
	if err := drive.private.BeforeEachDocument(galleryKitBlocked); err != nil {
		t.Fatalf("blocking the kit in the second profile: %v", err)
	}
	mustControl(t, oneRecord(t, host.home).Socket, "launch.open", map[string]any{"print": true})
	if s := drive.step(t, "chromium", "private", host.nextLink(t, host.link)); s.Status != 200 {
		t.Fatalf("second profile: signing in: %d at %s", s.Status, s.URL)
	}
	if s := drive.step(t, "chromium", "private", origin+"/gallery"); s.Status != 200 {
		t.Fatalf("second profile: opening /gallery: %d at %s", s.Status, s.URL)
	}
	p := page2{t: t, b: drive.private}
	if err := p.b.Viewport(1280, 900); err != nil {
		t.Fatalf("second profile: sizing the window: %v", err)
	}
	p.await(15*time.Second, "htmx loads", `window.htmx && document.readyState === 'complete'`)
	var ok bool
	p.eval(`(document.getElementById('gallery-menu-open').scrollIntoView(), true)`, &ok)
	p.await(10*time.Second, "k-menu is blocked", `window.dshBlocked.includes('k-menu') && !customElements.get('k-menu')`)

	p.focus("gallery-menu-open")
	p.press(browser.KeyEnter)
	p.await(5*time.Second, "Enter opens the menu", `document.getElementById('gallery-menu').matches(':popover-open')`)
	for _, want := range []string{"gallery-menu-link", "gallery-menu-do", "gallery-menu-blocked"} {
		p.press(keyTab)
		p.await(5*time.Second, "Tab reaches menu item "+want, fmt.Sprintf(`document.activeElement && document.activeElement.id === %s`, jsString(want)))
	}
	p.press(keyEscape)
	p.await(5*time.Second, "Escape closes the menu", `!document.getElementById('gallery-menu').matches(':popover-open')`)

	opener := openers[len(openers)-1]
	p.focus(opener)
	p.press(browser.KeyEnter)
	p.await(5*time.Second, opener+" opens", `document.querySelector('#dialogs dialog')?.open && !document.querySelector('.htmx-request, .htmx-added, .htmx-settling, .htmx-swapping')`)
	p.await(10*time.Second, "k-dialog is blocked", `window.dshBlocked.includes('k-dialog') && !customElements.get('k-dialog') && !document.querySelector('#dialogs dialog').matches(':modal')`)
	var ids []string
	p.eval(fmt.Sprintf(`Array.from(document.querySelector('#dialogs dialog').querySelectorAll(%s)).filter(e => e.getClientRects().length).map(e => e.id)`, jsString(galleryTabbable)), &ids)
	if len(ids) == 0 {
		t.Fatalf("second profile: %s: the dialog has no tabbable control", opener)
	}
	p.focus(ids[0])
	for _, want := range ids[1:] {
		p.press(keyTab)
		p.await(5*time.Second, "Tab reaches dialog control "+want, fmt.Sprintf(`document.activeElement && document.activeElement.id === %s`, jsString(want)))
	}
	var closer string
	p.eval(`(document.querySelector('#dialogs dialog form[method="dialog"] button') || {}).id || ''`, &closer)
	if closer == "" {
		t.Fatalf("second profile: %s: the dialog has no Close button", opener)
	}
	p.focus(closer)
	p.press(browser.KeyEnter)
	p.await(5*time.Second, "the Close button closes the dialog", `!document.querySelector('#dialogs dialog[open]')`)

	noPageFaults(t, drive)

	if !t.Failed() && len(uikit1Open) != 0 {
		reason := "partial, open: " + strings.Join(uikit1Open, "; ")
		t.Log(reason)
		// The bridge's row reason is the log of the first skipped test, cut to 200
		// characters: skipped first, this subtest makes it uikit1Summary alone,
		// not the parent's log, which opens with the printed launch link.
		t.Run("open", func(t *testing.T) { t.Skip(uikit1Summary) })
		scenario.Cause(t, reason)
		t.Skip(reason)
	}
}

// uikit1Summary names uikit1Open's items in fewer than 200 characters, the
// bridge's cell (bridge_test.go brgCell), so the row lists every one.
const uikit1Summary = "partial, open: nested layers, k-submit composition, k-copy, a11y tree, narrowed list, blocked-kit dialog"

// requested reports whether b requested a URL containing part since from.
func requested(b *browser.Browser, from int, part string) bool {
	for _, r := range b.Evidence().Requests[from:] {
		if strings.Contains(r.URL, part) {
			return true
		}
	}
	return false
}

// requestLog lists b's requests since from, for a failure message.
func requestLog(b *browser.Browser, from int) string {
	var s strings.Builder
	for _, r := range b.Evidence().Requests[from:] {
		fmt.Fprintf(&s, "\n  %s %s %d", r.Method, r.URL, r.Status)
	}
	return s.String()
}

// galleryFrames runs before every document of a page the appearance scenario
// loads, ahead of the document's own scripts and modules. It samples the
// canvas background (the <html> background, else body's, as the canvas
// paints it), the color scheme and data-appearance in every animation frame
// from the first one until three frames after load, into window.dshFrames,
// and sets window.dshFramesDone when it stops. A frame's animation callbacks
// run just before that frame's style, layout and paint, and none runs while
// the head's stylesheet still blocks rendering, so frame 0 is the state the
// first paint draws and a frame of the wrong scheme anywhere up to load is a
// flash. kit records whether k-dialog was defined yet, so the log shows the
// first frame came before the kit modules ran. It reads computed styles, not
// pixels: the driver has no Page.captureScreenshot (see uikit2Open).
const galleryFrames = `(() => {
	const frames = [];
	window.dshFrames = frames;
	const opaque = (c) => c && c !== 'rgba(0, 0, 0, 0)' && c !== 'transparent';
	const sample = (ts) => {
		const h = document.documentElement;
		if (!h) return;
		const hs = getComputedStyle(h);
		let canvas = hs.backgroundColor;
		if (!opaque(canvas) && document.body) canvas = getComputedStyle(document.body).backgroundColor;
		frames.push({ t: ts, ready: document.readyState, appearance: h.dataset.appearance || '', scheme: hs.colorScheme,
			canvas: opaque(canvas) ? canvas : '', kit: !!customElements.get('k-dialog'), dark: matchMedia('(prefers-color-scheme: dark)').matches });
	};
	let after = 0;
	const tick = (ts) => {
		sample(ts);
		if (document.readyState === 'complete') after++;
		if (after < 3 && frames.length < 600) requestAnimationFrame(tick);
		else window.dshFramesDone = true;
	};
	requestAnimationFrame(tick);
})()`

// galleryPaint reads what galleryFrames recorded and the page's first-paint
// time, -1 when Chromium reported none.
const galleryPaint = `({ frames: window.dshFrames || [], firstPaint: (performance.getEntriesByName('first-paint')[0] || { startTime: -1 }).startTime })`

// paintFrame is one galleryFrames sample.
type paintFrame struct {
	T                                 float64
	Ready, Appearance, Scheme, Canvas string
	Kit, Dark                         bool
}

// galleryServed fetches the page's own URL again and returns its <html> start
// tag as the host sends it, whether it links a stylesheet, and each script
// before that link which would run while the page is parsed (neither defer,
// async, a module nor the import map): what a profile with scripts blocked
// receives and paints from.
const galleryServed = `fetch(location.href, { credentials: 'same-origin', cache: 'no-store' }).then(r => r.text()).then(s => {
	const sheet = s.search(/<link[^>]+rel="stylesheet"/i);
	const before = sheet < 0 ? '' : s.slice(0, sheet);
	const blocking = (before.match(/<script\b[^>]*>/gi) || []).filter((tag) => !/\s(defer|async)[\s>=]|type="(module|importmap)"/i.test(tag));
	return { html: (s.match(/<html\b[^>]*>/i) || [''])[0], sheet: sheet >= 0, blocking };
})`

// galleryLook reads what the active page shows: the <html> attributes the
// shell sets, the background body shows (its own when opaque, else the
// nearest ancestor's, as the canvas paints it), the color scheme, the root and
// body font sizes and font families, the served dark and light tokens resolved
// to colors, the serif and system font tokens resolved to families, the number
// of kit icons and each icon whose fill is not its text colour.
const galleryLook = `(() => {
	const bg = (e) => { for (; e; e = e.parentElement) { const c = getComputedStyle(e).backgroundColor; if (c !== 'rgba(0, 0, 0, 0)' && c !== 'transparent') return c; } return ''; };
	const probe = (prop, name) => { const p = document.createElement('span'); p.style[prop] = 'var(' + name + ')'; document.body.append(p); const c = getComputedStyle(p)[prop]; p.remove(); return c; };
	const h = document.documentElement;
	const icons = Array.from(document.querySelectorAll('svg.k-icon'));
	return {
		appearance: h.dataset.appearance || '', size: h.dataset.textSize || '', dataFont: h.dataset.font || '',
		body: getComputedStyle(document.body).backgroundColor, shown: bg(document.body),
		scheme: getComputedStyle(h).colorScheme, prefersDark: matchMedia('(prefers-color-scheme: dark)').matches,
		rootFont: getComputedStyle(h).fontSize, bodyFont: getComputedStyle(document.body).fontSize,
		rootFamily: getComputedStyle(h).fontFamily, bodyFamily: getComputedStyle(document.body).fontFamily,
		dark: probe('color', '--ui-static-gray-900'), light: probe('color', '--ui-static-white'),
		serif: probe('fontFamily', '--ui-font-serif'), system: probe('fontFamily', '--ui-font-system'),
		icons: icons.length,
		offIcons: icons.flatMap((i) => { const s = getComputedStyle(i); return s.fill === s.color || s.fill.toLowerCase() === 'currentcolor' ? [] : [(i.closest('[id]') || {}).id + ': fill ' + s.fill + ', colour ' + s.color]; }),
	};
})()`

// look is galleryLook decoded.
type look struct {
	Appearance, Size, DataFont, Body, Shown, Scheme string
	PrefersDark                                     bool
	RootFont, BodyFont, RootFamily, BodyFamily      string
	Dark, Light, Serif, System                      string
	Icons                                           int
	OffIcons                                        []string
}

// uikit2Open are the parts of DH-E-UIKIT-2 (docs/harness/areas/ui-kit.md, docs/stories/harness-DSH-M3/e2e-scenarios.md
// "The chosen appearance is in the first paint, in both schemes, with no
// violation") this scenario does not prove yet, each with what it waits on.
// While any is listed the scenario report's row is skipped with this list as
// its reason and the bridge's row reads "not run (skipped: " uikit2Summary
// ")", never passed, and a run that requires DH-E-UIKIT-2 fails
// (scenario.Main): the steps that are implemented still run and fail the row
// on any fault.
var uikit2Open = []string{
	"preference system under an emulated light and then dark system: the driver has no Emulation.setEmulatedMedia, so system is checked only under the browser's own prefers-color-scheme",
	"a profile with scripts blocked: the driver has no Emulation.setScriptExecutionDisabled, so the served <html> tag carrying the choice with no script running before the stylesheet, and frames sampled before the kit modules run, stand in",
	"a first-paint screenshot: the driver has no Page.captureScreenshot, so the computed canvas background of every rendered frame from the first to load (galleryFrames) stands in",
	"a session page: the gallery page is loaded, not /sessions/<id>",
	"icons drawn in the terminal frame: the gallery draws no terminal frame, so only the gallery's kit icons are checked",
	"forced colours keep every control visible with focus rings: the driver has no forced-colors emulation",
	"nothing animates under reduced motion: the driver has no prefers-reduced-motion emulation",
}

// uikit2Summary names uikit2Open's items in fewer than 200 characters, the
// bridge's cell (bridge_test.go brgCell), so the row lists every one.
const uikit2Summary = "partial, open: emulated light/dark, scripts-blocked profile, first-paint screenshot, session page, terminal-frame icons, forced colours, reduced motion"

// TestDarkAppearanceApplied: the chosen appearance is in the first paint and
// reaches the page's computed styles, outlives a reload and holds in a second
// profile of the same owner (docs/harness/areas/ui-kit.md DH-E-UIKIT-2; DH-D-UIKIT-2,
// DH-D-UIKIT-3). Executed in DH-S-22 (step 22.7); authored in DH-S-21.
//
// This run covers part of the row. Given the binary built from this checkout
// with the testhook tag, profile web with ui.gallery inserted on an empty
// temporary home (whose preference is the default, system) and headless
// Chromium signed in through the printed launch link (the preflight runs first
// and fails the run without a browser), with galleryFrames installed before
// every document of each page, when (0) /gallery is loaded under preference
// system, (1) appearance light at text size 14 with the system font is applied
// from the header's appearance menu, (2) appearance dark at text size 18 with
// the serif font list is applied, (3) the page is reloaded, (4) /gallery is
// opened in a second tab and (5) a second profile signs in as the same owner
// with a new launch link and opens /gallery, then in every load every rendered
// frame from the first (sampled no later than Chromium's first-paint time)
// until load already shows the expected canvas background and data-appearance:
// in (0) the served dark token when the browser prefers dark, else the light
// one, with color scheme "light dark"; in (1) the light token
// (--ui-static-white, #ffffff); in (2) to (5) the dark token
// (--ui-static-gray-900, #202123) and color scheme dark. After (2) to (5)
// <html> carries data-appearance dark, data-text-size 18 and data-font serif,
// the background body shows equals the dark token and not the light one, the
// root and body font size is 18px and their font family is the serif token's
// list, not the system one; after (2) the <html> tag the host sends already
// carries the choice and links the stylesheet with no script before it that
// runs while the page is parsed (only deferred ones and the import map); every kit
// icon's fill is its text colour; after (2) and (5) no cookie, localStorage or
// sessionStorage entry names or holds the appearance; no request of any page leaves the origin;
// and no page logged a console error or a policy violation. Cleanup: the host
// is stopped and the home and profiles deleted; the test log keeps every
// frame sample and look read.
//
// The rest of the row is listed in uikit2Open: while it is not empty, the row
// is recorded skipped with that list (uikit2Summary in the bridge's row) as its
// reason and stays open.
//
// Inputs: DSH_SCENARIO_WEB_ARGS (host_web_test.go); DSH_BROWSER (the
// preflight's browser).
//
//dsh:scenario DH-E-UIKIT-2
func TestDarkAppearanceApplied(t *testing.T) {
	const darkToken, lightToken = "rgb(32, 33, 35)", "rgb(255, 255, 255)"
	drive, origin, host := startGallery(t)

	// load navigates b to url with galleryFrames already installed on b.
	load := func(b *browser.Browser, what, url string) {
		t.Helper()
		from := len(b.Evidence().Requests)
		if err := b.Navigate(url); err != nil {
			t.Logf("%s: %v", what, err)
		}
		if s := documentStatus(b.Evidence().Requests[from:]); s != 200 {
			t.Fatalf("%s: %d loading %s", what, s, url)
		}
	}
	watch := func(b *browser.Browser, what string) {
		t.Helper()
		if err := b.BeforeEachDocument(galleryFrames); err != nil {
			t.Fatalf("%s: installing the frame sampler: %v", what, err)
		}
		// A desktop window: under 768 px the frame's fixed drawer link lies over
		// the header's end, where the appearance menu is.
		if err := b.Viewport(1280, 900); err != nil {
			t.Fatalf("%s: sizing the window: %v", what, err)
		}
	}
	type page struct {
		eval  func(expr string, out any)
		await func(within time.Duration, what, cond string)
	}
	normal := page{
		eval:  func(expr string, out any) { t.Helper(); drive.eval(t, expr, out) },
		await: func(within time.Duration, what, cond string) { t.Helper(); drive.awaitTrue(t, within, what, cond) },
	}
	read := func(p page, step string) look {
		t.Helper()
		var l look
		p.eval(galleryLook, &l)
		t.Logf("%s: %+v", step, l)
		if l.Dark != darkToken || l.Light != lightToken {
			t.Fatalf("%s: the served tokens resolve to dark %q and light %q, want %s and %s", step, l.Dark, l.Light, darkToken, lightToken)
		}
		if l.Icons == 0 {
			t.Errorf("%s: the gallery shows no kit icon", step)
		}
		for _, o := range l.OffIcons {
			t.Errorf("%s: an icon does not take the text colour: %s", step, o)
		}
		return l
	}
	// firstPaint checks every frame galleryFrames sampled on p's document.
	firstPaint := func(p page, step, appearance, canvas, scheme string) {
		t.Helper()
		p.await(15*time.Second, step+": the frame sampler finished", `window.dshFramesDone === true`)
		var r struct {
			Frames     []paintFrame
			FirstPaint float64
		}
		p.eval(galleryPaint, &r)
		t.Logf("%s: first paint at %.1f ms; frames: %+v", step, r.FirstPaint, r.Frames)
		if len(r.Frames) == 0 {
			t.Errorf("%s: no rendered frame was sampled", step)
			return
		}
		if f := r.Frames[0]; r.FirstPaint >= 0 && f.T > r.FirstPaint {
			t.Errorf("%s: the first sampled frame (%.1f ms) came after the first paint (%.1f ms)", step, f.T, r.FirstPaint)
		}
		for i, f := range r.Frames {
			if f.Canvas != canvas || f.Appearance != appearance || f.Scheme != scheme {
				t.Errorf("%s: frame %d of %d (%s, kit defined %v) shows canvas %q, appearance %q, scheme %q, want %s, %s, %s",
					step, i, len(r.Frames), f.Ready, f.Kit, f.Canvas, f.Appearance, f.Scheme, canvas, appearance, scheme)
				break
			}
		}
	}
	apply := func(appearance, size, font string) {
		t.Helper()
		b := drive.active(t)
		if err := b.Click("#theme-menu-summary"); err != nil {
			t.Fatalf("opening the appearance menu: %v", err)
		}
		if err := b.Click("#theme-appearance-" + appearance); err != nil {
			t.Fatalf("choosing appearance %s: %v", appearance, err)
		}
		for _, s := range []struct{ id, value string }{{"theme-size", size}, {"theme-font", font}} {
			var ok bool
			drive.eval(t, fmt.Sprintf(`(() => { const s = document.getElementById(%s); s.value = %s; s.dispatchEvent(new Event('change', {bubbles: true})); return s.value === %[2]s; })()`, jsString(s.id), jsString(s.value)), &ok)
			if !ok {
				t.Fatalf("the menu's %s has no %s", s.id, s.value)
			}
		}
		if err := b.Click("#theme-apply"); err != nil {
			t.Fatalf("applying the appearance: %v", err)
		}
		drive.awaitTrue(t, 15*time.Second, "appearance "+appearance+" applied", fmt.Sprintf(
			`document.readyState === 'complete' && location.pathname === '/gallery' && document.documentElement.dataset.appearance === %s && document.documentElement.dataset.textSize === %s && document.documentElement.dataset.font === %s`,
			jsString(appearance), jsString(size), jsString(font)))
	}
	dark := func(p page, step string) {
		t.Helper()
		firstPaint(p, step, "dark", darkToken, "dark")
		l := read(p, step)
		t.Logf("evidence: %s: <html> data-appearance %s; body shows background %s; tokens dark %s light %s", step, l.Appearance, l.Shown, l.Dark, l.Light)
		if l.Appearance != "dark" || l.Size != "18" || l.DataFont != "serif" {
			t.Errorf("%s: <html> carries appearance %q, text size %q, font %q, want dark, 18, serif", step, l.Appearance, l.Size, l.DataFont)
		}
		if l.Shown != darkToken {
			t.Errorf("%s: body shows background %q (its own %q), want the dark token %s", step, l.Shown, l.Body, darkToken)
		}
		if !strings.Contains(l.Scheme, "dark") || strings.Contains(l.Scheme, "light") {
			t.Errorf("%s: the color scheme is %q, want dark", step, l.Scheme)
		}
		if l.RootFont != "18px" || l.BodyFont != "18px" {
			t.Errorf("%s: font size is %s on <html> and %s on body, want 18px", step, l.RootFont, l.BodyFont)
		}
		if l.Serif == "" || l.Serif == l.System || l.RootFamily != l.Serif || l.BodyFamily != l.Serif {
			t.Errorf("%s: font family is %q on <html> and %q on body, want the serif list %q (the system one is %q)", step, l.RootFamily, l.BodyFamily, l.Serif, l.System)
		}
	}

	// (0) The fresh home's preference, system, follows the browser's scheme.
	b := drive.active(t)
	watch(b, "the first tab")
	load(b, "opening /gallery", origin+"/gallery")
	normal.await(15*time.Second, "htmx and k-dialog", `window.htmx && customElements.get('k-dialog')`)
	var prefersDark bool
	normal.eval(`matchMedia('(prefers-color-scheme: dark)').matches`, &prefersDark)
	want := lightToken
	if prefersDark {
		want = darkToken
	}
	firstPaint(normal, "system", "system", want, "light dark")
	if l := read(normal, "system"); l.Shown != want {
		t.Errorf("system (browser prefers dark: %v): body shows background %q, want %s", prefersDark, l.Shown, want)
	}

	// (1) Light, so dark is a change the page has to make.
	apply("light", "14", "system")
	firstPaint(normal, "light", "light", lightToken, "light")
	if l := read(normal, "light"); l.Shown != lightToken || l.RootFamily != l.System {
		t.Errorf("light: body shows background %q and font %q, want the light token %s and the system font %q", l.Shown, l.RootFamily, lightToken, l.System)
	}

	// (2) Dark at text size 18 with the serif font list, drawn by the host.
	apply("dark", "18", "serif")
	dark(normal, "dark")
	var served struct {
		HTML     string
		Sheet    bool
		Blocking []string
	}
	normal.eval(galleryServed, &served)
	t.Logf("served: %+v", served)
	for _, a := range []string{`data-appearance="dark"`, `data-text-size="18"`, `data-font="serif"`} {
		if !strings.Contains(served.HTML, a) {
			t.Errorf("the host sends %s, without %s: a page without script would not show the choice", served.HTML, a)
		}
	}
	if !served.Sheet || len(served.Blocking) != 0 {
		t.Errorf("the host's page links a stylesheet: %v; scripts before it that run while it is parsed: %q", served.Sheet, served.Blocking)
	}

	// noClientStore fails step if the page's cookies or web storage hold an
	// appearance key: the choice is a host preference per principal
	// (DH-ADR-UIKIT-8), not a cookie or local state.
	noClientStore := func(p page, step string) {
		t.Helper()
		var keys []string
		p.eval(`(() => {
			const re = /appearance|theme|text.?size|font/i;
			const out = [];
			for (const c of document.cookie.split(';')) { const k = c.split('=')[0].trim(); if (k && re.test(k)) out.push('cookie ' + k); }
			for (const [n, s] of [['localStorage', localStorage], ['sessionStorage', sessionStorage]]) {
				for (let i = 0; i < s.length; i++) { const k = s.key(i); if (re.test(k) || re.test(s.getItem(k) || '')) out.push(n + ' ' + k); }
			}
			return out;
		})()`, &keys)
		if len(keys) != 0 {
			t.Errorf("%s: the browser stores the appearance itself: %q", step, keys)
		}
	}
	noClientStore(normal, "dark")

	// (3) A reload keeps it. Reload and new tab share this profile's cookies
	// and storage, so only (5) proves the host stores the choice.
	var marked bool
	normal.eval(`(window.dshOld = true)`, &marked)
	if s := drive.step(t, "chromium", "reload", ""); s.Status != 200 {
		t.Fatalf("reloading /gallery: %d at %s", s.Status, s.URL)
	}
	normal.await(15*time.Second, "the reloaded page", `!window.dshOld && document.readyState === 'complete'`)
	dark(normal, "after reload")

	// (4) So does a new tab.
	nb := drive.tab(t)
	watch(nb, "the second tab")
	load(nb, "opening /gallery in a second tab", origin+"/gallery")
	normal.await(15*time.Second, "the second tab's htmx and k-dialog", `window.htmx && customElements.get('k-dialog')`)
	dark(normal, "new tab")

	// (5) And a second profile of the same owner, which shares no cookie or
	// storage with the first: the choice is the principal's, stored by the host.
	drive.private = drive.start(t, "private")
	watch(drive.private, "the second profile")
	mustControl(t, oneRecord(t, host.home).Socket, "launch.open", map[string]any{"print": true})
	load(drive.private, "second profile: signing in", host.nextLink(t, host.link))
	load(drive.private, "second profile: opening /gallery", origin+"/gallery")
	p := page2{t: t, b: drive.private}
	second := page{eval: p.eval, await: p.await}
	second.await(15*time.Second, "the second profile's htmx and k-dialog", `window.htmx && customElements.get('k-dialog')`)
	dark(second, "second profile")
	noClientStore(second, "second profile")

	for i, tb := range append(append([]*browser.Browser(nil), drive.tabs...), drive.private) {
		for _, r := range tb.Evidence().Requests {
			if r.URL != origin && !strings.HasPrefix(r.URL, origin+"/") && !strings.HasPrefix(r.URL, "data:") && !strings.HasPrefix(r.URL, "blob:") {
				t.Errorf("page %d requested %s %s, off the origin %s", i+1, r.Method, r.URL, origin)
			}
		}
	}
	noPageFaults(t, drive)

	if !t.Failed() && len(uikit2Open) != 0 {
		reason := "partial, open: " + strings.Join(uikit2Open, "; ")
		t.Log(reason)
		// As in TestDialogTrapsAndReturnsFocus: skipped first, this subtest makes
		// the bridge's row reason uikit2Summary alone.
		t.Run("open", func(t *testing.T) { t.Skip(uikit2Summary) })
		scenario.Cause(t, reason)
		t.Skip(reason)
	}
}

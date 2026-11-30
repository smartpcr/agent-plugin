//go:build scenario

package scenarios

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// galleryLayer adds ui.gallery, which only a testhook build carries
// (internal/boot/builtin/testhook.go), to the web profile.
const galleryLayer = "- insert:\n    - id: ui.gallery\n      name: ui.gallery\n"

// galleryTabbable is k-dialog's tabbable selector (kit/dialog.js), so the
// scenario knows the dialog's last control as the module does.
const galleryTabbable = `a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])`

// startGallery builds dsh with the testhook tag, starts a listening host
// (DSH_SCENARIO_WEB_ARGS, host_web_test.go) with ui.gallery on a fresh home,
// signs Chromium in with the printed launch link and returns the driver and the
// origin.
func startGallery(t *testing.T) (*chromium, string) {
	t.Helper()
	drive := newChromium(t)
	bin := dshBinary(t, "testhook")
	host := startWebHost(t, bin, host4Dir(t), nil, writeLayer(t, s19NoOpen), writeLayer(t, galleryLayer))
	t.Cleanup(func() { stopHost(t, host.dshHost) })
	return drive, drive.signIn(t, host.link)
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
// any tab.
func noPageFaults(t *testing.T, drive *chromium) {
	t.Helper()
	for _, b := range drive.tabs {
		if errs := b.Evidence().ConsoleErrors; len(errs) != 0 {
			t.Errorf("console errors: %q", errs)
		}
	}
	if v := drive.violations(); len(v) != 0 {
		t.Errorf("policy violations: %q", v)
	}
}

// TestDialogTrapsAndReturnsFocus: the gallery's widgets are operable from the
// keyboard in a real Chromium against the real host (areas/uikit.md
// DH-E-UIKIT-1; DH-D-UIKIT-4). Executed in DH-S-22 (step 22.7); authored in
// DH-S-21.
//
// Given the binary built from this checkout with the testhook tag, profile web
// with ui.gallery inserted on an empty temporary home, signed in through the
// printed launch link in headless Chromium (internal/testkit/browser; the
// preflight runs first and fails the run without a browser), when /gallery is
// opened and (1) each overlay opener is clicked, its dialog tabbed through one
// control past its last and closed with Escape, (2) the menu opener takes
// ArrowDown, ArrowDown, ArrowDown, ArrowDown, ArrowUp, Home, End and Escape,
// (3) the first tab list takes ArrowRight, ArrowRight, End, Home, ArrowRight
// and Space and (4) the described control takes focus and then Escape, then in
// (1) the dialog is modal with focus inside it at every step, Tab from its last
// control lands on its first, and after Escape it has left #dialogs and focus
// is on its opener; in (2) the menu opens on the first item, Down moves through
// the items (the disabled one included) and wraps, Up wraps back, Home and End
// jump, and Escape closes it with focus on the opener and aria-expanded false;
// in (3) focus moves and wraps over the tabs with only the selected tab in the
// Tab order, and Space selects the focused tab and shows only its panel; in (4)
// the tooltip shows while the control has focus and Escape hides it; and no tab
// logged a console error or a policy violation. Cleanup: the host is stopped
// and the home deleted.
//
// Inputs: DSH_SCENARIO_WEB_ARGS (host_web_test.go); DSH_BROWSER (the
// preflight's browser).
//
//dsh:scenario DH-E-UIKIT-1
func TestDialogTrapsAndReturnsFocus(t *testing.T) {
	drive, origin := startGallery(t)
	openGallery(t, drive, origin)
	var modal bool
	if drive.eval(t, `!!document.querySelector('dialog:modal')`, &modal); modal {
		t.Fatal("a dialog is modal as the gallery loads")
	}

	// (1) Every overlay: open, Tab past the last control, Escape.
	var openers []string
	drive.eval(t, `Array.from(document.querySelectorAll('[id^="gallery-open-"]'), e => e.id)`, &openers)
	if len(openers) == 0 {
		t.Fatal("the gallery shows no overlay opener")
	}
	b := drive.active(t)
	for _, opener := range openers {
		if err := b.Click("#" + opener); err != nil {
			t.Fatalf("clicking %s: %v", opener, err)
		}
		// Settled too: htmx focuses the swap's [autofocus] as it settles, after the
		// dialog is already modal.
		drive.awaitTrue(t, 5*time.Second, opener+" open", `document.querySelector('#dialogs dialog')?.matches(':modal') && !document.querySelector('.htmx-added, .htmx-settling, .htmx-swapping')`)
		var ids []string
		drive.eval(t, fmt.Sprintf(`Array.from(document.querySelector('#dialogs dialog').querySelectorAll(%s)).filter(e => e.getClientRects().length).map(e => e.id || e.outerHTML)`, jsString(galleryTabbable)), &ids)
		if len(ids) == 0 {
			t.Fatalf("%s: the dialog has no tabbable control", opener)
		}
		for i := 0; i <= len(ids)+1; i++ {
			var inside bool
			drive.eval(t, `document.querySelector('#dialogs dialog').contains(document.activeElement)`, &inside)
			if !inside {
				t.Fatalf("%s: after %d Tab presses focus is on %q, outside the open dialog", opener, i, focusedID(t, drive))
			}
			drive.press(t, keyTab)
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
		if id := focusedID(t, drive); id != opener {
			t.Errorf("%s: after Escape focus is on %q, want its opener", opener, id)
		}
	}

	// (2) The menu's arrows.
	wire(t, drive, "gallery-menu-open", "k-menu")
	focusOn(t, drive, "gallery-menu-open")
	keyTo(t, drive, "ArrowDown opens the menu on its first item", keyArrowDown, "gallery-menu-link")
	drive.awaitTrue(t, 5*time.Second, "the menu is open", `document.getElementById('gallery-menu').matches(':popover-open') && document.getElementById('gallery-menu-open').getAttribute('aria-expanded') === 'true'`)
	for _, s := range []struct{ what, key, want string }{
		{"ArrowDown to the second item", keyArrowDown, "gallery-menu-do"},
		{"ArrowDown to the disabled item", keyArrowDown, "gallery-menu-blocked"},
		{"ArrowDown wraps to the first item", keyArrowDown, "gallery-menu-link"},
		{"ArrowUp wraps to the last item", keyArrowUp, "gallery-menu-blocked"},
		{"Home jumps to the first item", keyHome, "gallery-menu-link"},
		{"End jumps to the last item", keyEnd, "gallery-menu-blocked"},
		{"Escape returns to the opener", keyEscape, "gallery-menu-open"},
	} {
		keyTo(t, drive, "menu: "+s.what, s.key, s.want)
	}
	drive.awaitTrue(t, 5*time.Second, "Escape closes the menu", `!document.getElementById('gallery-menu').matches(':popover-open') && document.getElementById('gallery-menu-open').getAttribute('aria-expanded') === 'false'`)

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

	// (4) The tooltip.
	wire(t, drive, "gallery-described", "k-tip")
	focusOn(t, drive, "gallery-described")
	drive.awaitTrue(t, 5*time.Second, "the tooltip shows while its control has focus", `document.getElementById('gallery-tip').matches(':popover-open')`)
	drive.press(t, keyEscape)
	drive.awaitTrue(t, 5*time.Second, "Escape hides the tooltip", `!document.getElementById('gallery-tip').matches(':popover-open')`)

	noPageFaults(t, drive)
}

// galleryLook reads what the active tab shows: the <html> attributes the
// shell sets, the background body shows (its own when opaque, else the
// nearest ancestor's, as the canvas paints it), the color scheme, the root and
// body font sizes, and the served dark and light tokens resolved to colors.
const galleryLook = `(() => {
	const bg = (e) => { for (; e; e = e.parentElement) { const c = getComputedStyle(e).backgroundColor; if (c !== 'rgba(0, 0, 0, 0)' && c !== 'transparent') return c; } return ''; };
	const token = (name) => { const p = document.createElement('span'); p.style.color = 'var(' + name + ')'; document.body.append(p); const c = getComputedStyle(p).color; p.remove(); return c; };
	const h = document.documentElement;
	return {
		appearance: h.dataset.appearance || '', size: h.dataset.textSize || '',
		body: getComputedStyle(document.body).backgroundColor, shown: bg(document.body),
		scheme: getComputedStyle(h).colorScheme,
		rootFont: getComputedStyle(h).fontSize, bodyFont: getComputedStyle(document.body).fontSize,
		dark: token('--ui-static-gray-900'), light: token('--ui-static-white'),
	};
})()`

// look is galleryLook decoded.
type look struct {
	Appearance, Size, Body, Shown, Scheme, RootFont, BodyFont, Dark, Light string
}

// TestDarkAppearanceApplied: the appearance menu's choice reaches the page's
// computed styles and outlives a reload (areas/uikit.md DH-E-UIKIT-2;
// DH-D-UIKIT-2). Executed in DH-S-22 (step 22.7); authored in DH-S-21.
//
// Given the binary built from this checkout with the testhook tag, profile web
// with ui.gallery inserted on an empty temporary home and headless Chromium
// signed in through the printed launch link (the preflight runs first and fails
// the run without a browser), when /gallery is opened and (1) appearance light
// is applied from the header's appearance menu, (2) appearance dark with text
// size 18 is applied, (3) the page is reloaded and (4) /gallery is opened in a
// second tab, then after (1) the background body shows is the served light
// token; after (2), (3) and (4) <html> carries data-appearance dark and
// data-text-size 18, the background body shows equals the served dark token
// (--ui-static-gray-900, #202123) and not the light one, the color scheme is
// dark and the root and body font size is 18px; and no tab logged a console
// error or a policy violation. Cleanup: the host is stopped and the home
// deleted.
//
// Inputs: DSH_SCENARIO_WEB_ARGS (host_web_test.go); DSH_BROWSER (the
// preflight's browser).
//
//dsh:scenario DH-E-UIKIT-2
func TestDarkAppearanceApplied(t *testing.T) {
	drive, origin := startGallery(t)
	openGallery(t, drive, origin)

	read := func(step string) look {
		t.Helper()
		var l look
		drive.eval(t, galleryLook, &l)
		t.Logf("%s: %+v", step, l)
		return l
	}
	apply := func(appearance, size string) {
		t.Helper()
		b := drive.active(t)
		if err := b.Click("#theme-menu-summary"); err != nil {
			t.Fatalf("opening the appearance menu: %v", err)
		}
		if err := b.Click("#theme-appearance-" + appearance); err != nil {
			t.Fatalf("choosing appearance %s: %v", appearance, err)
		}
		var ok bool
		drive.eval(t, fmt.Sprintf(`(() => { const s = document.getElementById('theme-size'); s.value = %s; s.dispatchEvent(new Event('change', {bubbles: true})); return s.value === %[1]s; })()`, jsString(size)), &ok)
		if !ok {
			t.Fatalf("the text size menu has no %s", size)
		}
		if err := b.Click("#theme-apply"); err != nil {
			t.Fatalf("applying the appearance: %v", err)
		}
		drive.awaitTrue(t, 15*time.Second, "appearance "+appearance+" applied", fmt.Sprintf(
			`document.readyState === 'complete' && location.pathname === '/gallery' && document.documentElement.dataset.appearance === %s && document.documentElement.dataset.textSize === %s`,
			jsString(appearance), jsString(size)))
	}
	dark := func(step string, l look) {
		t.Helper()
		if l.Appearance != "dark" || l.Size != "18" {
			t.Errorf("%s: <html> carries appearance %q, text size %q, want dark, 18", step, l.Appearance, l.Size)
		}
		if l.Dark == "" || l.Dark == l.Light {
			t.Fatalf("%s: the served dark token resolves to %q, the light one to %q", step, l.Dark, l.Light)
		}
		if l.Dark != "rgb(32, 33, 35)" {
			t.Errorf("%s: the served dark token --ui-static-gray-900 is %s, want rgb(32, 33, 35) (#202123)", step, l.Dark)
		}
		if l.Shown != l.Dark {
			t.Errorf("%s: body shows background %q (its own %q), want the dark token %s", step, l.Shown, l.Body, l.Dark)
		}
		if !strings.Contains(l.Scheme, "dark") || strings.Contains(l.Scheme, "light") {
			t.Errorf("%s: the color scheme is %q, want dark", step, l.Scheme)
		}
		if l.RootFont != "18px" || l.BodyFont != "18px" {
			t.Errorf("%s: font size is %s on <html> and %s on body, want 18px", step, l.RootFont, l.BodyFont)
		}
	}

	// (1) Light first, so dark is a change the page has to make.
	apply("light", "14")
	if l := read("light"); l.Shown != l.Light || l.Light != "rgb(255, 255, 255)" {
		t.Errorf("light: body shows background %q, want the light token %q (rgb(255, 255, 255))", l.Shown, l.Light)
	}

	// (2) Dark at text size 18.
	apply("dark", "18")
	dark("dark", read("dark"))

	// (3) A reload keeps it: the choice is the principal's, stored by the host.
	if s := drive.step(t, "chromium", "reload", ""); s.Status != 200 {
		t.Fatalf("reloading /gallery: %d at %s", s.Status, s.URL)
	}
	drive.awaitTrue(t, 15*time.Second, "the reloaded page", `document.readyState === 'complete'`)
	dark("after reload", read("after reload"))

	// (4) So does a new tab.
	openGallery(t, drive, origin)
	dark("new tab", read("new tab"))

	noPageFaults(t, drive)
}

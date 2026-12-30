//go:build scenario

package web

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestLaneKeepsTheHostNoticeThroughAStop is P-273 (4): a page that is open while
// the host stops normally keeps the "host not reachable" notice, and shows it
// once its stream has ended. Its navigation, header and side panel keep the
// composition they had, although the unload withdraws the components that drew
// them.
func TestLaneKeepsTheHostNoticeThroughAStop(t *testing.T) {
	r := startLane(t)
	tab := func() *laneRun {
		b, err := r.b.NewTab()
		if err != nil {
			t.Fatal(err)
		}
		return &laneRun{in: r.in, b: b, proxy: r.proxy, work: r.work, home: r.home}
	}
	page, about := tab(), tab()
	// The lane's own page is a console tripwire: it leaves before its host does.
	if err := r.b.Navigate("about:blank"); err != nil {
		t.Fatal(err)
	}
	page.open(t)
	page.waitFor(t, "the live page, drawn by its stream", laneReady+`true`)
	page.waitFor(t, "the notice, hidden while the host is reachable",
		`(() => { const n = document.getElementById('product-gone'); return !!n && getComputedStyle(n).display === 'none'; })()`)

	if err := about.b.Navigate(r.proxy.URL() + "/about"); err != nil {
		t.Fatal(err)
	}
	about.waitFor(t, "the About page", `!!document.getElementById('host-stop-open') && `+streamLive)
	if err := about.b.Click("#host-stop-open"); err != nil {
		t.Fatal(err)
	}
	about.waitFor(t, "the stop confirmation", `!!document.querySelector('#host-stop-slot #host-stop-confirm') && !document.querySelector('.htmx-settling, .htmx-request, .htmx-swapping')`)
	// #ui-state is the connection's own indicator: the page changes it when the
	// stream ends.
	composition := func(sel string) string {
		t.Helper()
		html, err := scenario.Eval[string](page.b, `(() => { const n = document.querySelector('`+sel+`')?.cloneNode(true); n?.querySelector('#ui-state')?.remove(); return n?.outerHTML || ''; })()`)
		if err != nil || html == "" {
			t.Fatalf("%s is not on the page (%v)", sel, err)
		}
		return html
	}
	before := map[string]string{}
	for _, sel := range []string{"#nav", "#shell-header", "#aside"} {
		before[sel] = composition(sel)
	}
	if err := about.b.Click("#host-stop-confirm"); err != nil {
		t.Fatal(err)
	}
	if !r.in.host.Await(laneWait) {
		t.Fatalf("the host still runs %v after the stop was confirmed", laneWait)
	}
	page.waitFor(t, "the page to see its stream end", `['reconnecting', 'stalled'].includes(document.querySelector('#ui-state')?.dataset.state)`)
	shown, err := scenario.Eval[string](page.b, `(() => { const n = document.getElementById('product-gone'); return n ? getComputedStyle(n).display : 'missing'; })()`)
	if err != nil {
		t.Fatal(err)
	}
	if shown != "block" {
		t.Errorf("#product-gone after the stop is %s, want shown", shown)
	}
	for sel, was := range before {
		if now := composition(sel); now != was {
			t.Errorf("the stop changed %s:\nbefore %s\nafter  %s", sel, was, now)
		}
	}
}

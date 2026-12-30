//go:build scenario

package web

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestLaneKeepsTheHostNoticeThroughAStop is P-273 (4): a page that is open while
// the host stops normally keeps the "host not reachable" notice, and shows it
// once its stream has ended.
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
	page.waitFor(t, "the live page", streamLive)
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
}

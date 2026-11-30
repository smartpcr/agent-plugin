//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	//lint:ignore scenarioimport the C86 operator-step scenarios drive headless Chromium through the browser lane's driver (impl.md Stage 5.1); it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
)

// uicoreBound bounds each wait of the UICORE scenarios but the 2 s live bound.
const uicoreBound = 90 * time.Second

// uicore1Live is how soon after its layer changes the open page loses or regains
// the feature (DH-E-UICORE-1).
const uicore1Live = 2 * time.Second

// uicoreHome is a fresh home under a short temporary directory, removed when
// the test ends: the host binds its control socket under <home>/run, and under
// t.TempDir (named after the test) that path can exceed the 108-byte limit of a
// Unix socket address.
func uicoreHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dshui")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Windows releases a stopped host's handles on the home shortly after it exits.
		for i := 0; i < 20 && os.RemoveAll(dir) != nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if _, err := os.Stat(dir); err == nil {
			t.Errorf("the home %s survives the test", dir)
		}
	})
	return filepath.Join(dir, "home")
}

// uicore1Layer inserts the testhook feature ui.testkit-feature (a nav item and
// the island <dsh-testkit-feature>, boot/builtin testhook_feature.go), unloaded
// when disabled; the web profile's layer watch reloads the tree on a change.
func uicore1Layer(disabled bool) string {
	s := "- insert:\n    - id: testkit-feature\n      name: ui.testkit-feature\n"
	if disabled {
		s += "      disabled: true\n"
	}
	return s
}

// uicore1Shown is the expression that is the feature's nav item and island as
// the open page shows them: [nav, island].
const uicore1Shown = `[!!document.querySelector('#nav #testkit-feature-nav'), !!document.querySelector('#nav dsh-testkit-feature[data-island]')]`

// TestFeatureLeavesAndReturnsLive: a feature unloaded and loaded again leaves
// and returns on an open page without a navigation (areas/ui-core.md
// DH-E-UICORE-1; impl.md 22.5; DH-D-UICORE-1, DH-D-UICORE-4).
//
// Given the testhook dsh on a fresh temporary home, profile web, a layer
// inserting the test feature ui.testkit-feature (a nav item and an island) and
// headless Chromium signed in through the printed link on a page showing both,
// when the layer is rewritten to disable the feature and then to enable it
// again, then within 2 s of each write the page's DOM loses both and regains
// both, and no navigation occurs: the same document (a marker set on window
// survives), the same URL and the same history length; the page records no
// policy violation. Cleanup: the host is stopped and the home deleted.
//
// Inputs: DSH_BROWSER, the preflight's Chromium.
//
//dsh:scenario DH-E-UICORE-1
func TestFeatureLeavesAndReturnsLive(t *testing.T) {
	drive := newChromium(t)
	bin := dshBinary(t, "testhook")
	home := uicoreHome(t)
	layer := writeLayer(t, uicore1Layer(false))
	host := startDshOnTerminal(t, nil, bin, "--home", home, "--layer", layer, "--layer", writeLayer(t, s19NoOpen), "web")
	drive.signIn(t, host.waitFor(t, uicoreBound, "readiness with a launch token", human6Link))
	b := drive.active(t)

	shown := func() [2]bool {
		var s [2]bool
		drive.eval(t, uicore1Shown, &s)
		return s
	}
	waitUntil(t, uicoreBound, "the live stream and the feature's nav item and island", func() bool {
		live, err := browser.Eval[bool](b, `document.querySelector('#ui-state')?.dataset.state === 'live'`)
		return err == nil && live && shown() == [2]bool{true, true}
	})
	if _, err := browser.Eval[bool](b, `window.uicore1Kept = true`); err != nil {
		t.Fatal(err)
	}
	var url string
	drive.eval(t, `location.href`, &url)
	hist, err := b.History()
	if err != nil {
		t.Fatal(err)
	}

	for _, leg := range []struct {
		name     string
		disabled bool
		want     [2]bool
	}{{"unloaded", true, [2]bool{false, false}}, {"reloaded", false, [2]bool{true, true}}} {
		if err := os.WriteFile(layer, []byte(uicore1Layer(leg.disabled)), 0o600); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		waitUntil(t, uicoreBound, "the feature "+leg.name+" on the open page", func() bool { return shown() == leg.want })
		took := time.Since(start)
		t.Logf("the feature %s on the open page %v after its layer changed", leg.name, took.Round(time.Millisecond))
		if took > uicore1Live {
			t.Errorf("the feature %s on the open page %v after its layer changed, want within %v", leg.name, took.Round(time.Millisecond), uicore1Live)
		}
		var kept bool
		var now string
		drive.eval(t, `window.uicore1Kept === true`, &kept)
		drive.eval(t, `location.href`, &now)
		h, err := b.History()
		if err != nil {
			t.Fatal(err)
		}
		if !kept || now != url || !slices.Equal(h, hist) {
			t.Errorf("the feature %s with a navigation: same document %v, URL %s (was %s), history %q (was %q)",
				leg.name, kept, now, url, h, hist)
		}
	}
	if v := drive.violations(); len(v) > 0 {
		t.Errorf("policy violations: %q", v)
	}
}

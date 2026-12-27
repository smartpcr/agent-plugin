//go:build scenario

package web

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/testkit/updatefeed serves the release feed signed with the key the lane's dsh_testupdatekey build trusts
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
)

// laneNextRelease is the release the lane's feed offers; the host is a
// development build, which counts as older than every release.
const laneNextRelease = "0.50.8"

// feedKeys are updatefeed's committed signing keys; only test files name them.
func feedKeys(t testing.TB) updatefeed.Keys {
	t.Helper()
	dir := filepath.Join("..", "updatefeed", "testdata")
	return updatefeed.LoadKeys(t, filepath.Join(dir, "test.key"), filepath.Join(dir, "foreign.key"))
}

// TestLaneUpdateStatusCheckNow is the browser part of M5-TC-12 (tech-spec sec.
// 2.5, P-47 part 3; DH-D-WEBAPP-10): on a host whose update.check is on, "check
// now" on the product page shows the notice naming release N+1 and the dsh
// update command, leaves the running version as it was, and asks the feed for
// the signed manifest once and for no archive. The page logs no console error
// and no CSP violation.
//
// The host trusts updatefeed's key, which only a dsh_testupdatekey build does; a
// release build has no update source (D-M5-6), so DSH_LANE_BIN fails the test.
func TestLaneUpdateStatusCheckNow(t *testing.T) {
	if bin := os.Getenv(LaneBinEnv); bin != "" {
		t.Fatalf("%s names a release build (%s), which has no update source (D-M5-6): this test needs its own dsh_testupdatekey build", LaneBinEnv, bin)
	}
	feed := updatefeed.New(t, feedKeys(t), updatefeed.Options{Version: laneNextRelease})
	short := shortT{t}
	layer := filepath.Join(short.TempDir(), "update.yml")
	// The web profile mounts update.check, off; its source and its permit are the
	// sharing gate's update-check kind.
	if err := os.WriteFile(layer, []byte("- id: sharing\n  merge:\n    kinds:\n      update-check:\n        enabled: true\n"+
		"        endpoint: "+strconv.Quote(feed.Origin())+"\n"+
		"- id: update.check\n  merge:\n    check: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in := Start(t, Options{
		Binary: laneLogBin(t, scenario.BinTagged(t, "testhook", "dsh_testupdatekey")),
		Home:   scenario.Home(short),
		Layers: []string{layer},
	})
	r := &laneRun{in: in, b: in.Browser}
	t.Cleanup(func() { in.Stop() })
	if err := r.b.Navigate(in.SignIn); err != nil {
		t.Fatalf("sign in: %s", redact(err.Error()))
	}
	if err := r.b.Navigate(in.URL + "/about"); err != nil {
		t.Fatalf("open the product page: %v", err)
	}
	const (
		release = `document.getElementById('about-release').textContent`
		notice  = `document.querySelector('#product-status [data-product-row="update-available"]')`
	)
	r.waitFor(t, "the product page with the automatic check on and no notice",
		`!!window.htmx && !!document.getElementById('update-check-now') && !`+notice+
			` && !!document.querySelector('#about-update [data-update-auto="on"]')`)
	running, err := scenario.Eval[string](r.b, release)
	if err != nil || running == "" || running == laneNextRelease {
		t.Fatalf("the running version row reads %q (%v)", running, err)
	}
	if got := feed.Requests(); len(got) != 0 {
		t.Fatalf("before check now the feed saw %q", got)
	}

	if err := r.b.Click("#update-check-now"); err != nil {
		t.Fatalf("press check now: %v", err)
	}
	r.waitFor(t, "the notice of the new release", `!!`+notice)
	// The manual check is over; the first automatic one comes update.StartDelay
	// (a minute) after the host started.
	requests := feed.Requests()
	text, err := scenario.Eval[string](r.b, notice+`.textContent`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, laneNextRelease) || !strings.Contains(text, "dsh update") {
		t.Errorf("the notice reads %q, want release %s and the dsh update command", text, laneNextRelease)
	}
	if after, err := scenario.Eval[string](r.b, release); err != nil || after != running {
		t.Errorf("the running version row went from %q to %q (%v)", running, after, err)
	}
	if want := []string{"update.json", "update.json.sig"}; !slices.Equal(requests, want) {
		t.Errorf("the feed saw %q, want %q: one manifest request, its signature and no archive", requests, want)
	}
	ev := in.page.Evidence()
	for _, e := range ev.ConsoleErrors {
		t.Errorf("console error: %s", redact(e))
	}
	for _, v := range ev.Violations {
		t.Errorf("csp: %s blocked %s at %s:%d", v.Directive, v.BlockedURI, v.SourceFile, v.Line)
	}
}

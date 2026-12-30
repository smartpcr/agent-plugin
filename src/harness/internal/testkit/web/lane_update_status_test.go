//go:build scenario

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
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
	besideAnother(t)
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
	// A page's error can quote a link or a form that holds a credential.
	out := in.quiet(t)
	if err := r.b.Navigate(in.SignIn); err != nil {
		out.Fatalf("sign in: %v", err)
	}
	if err := r.b.Navigate(in.URL + "/about"); err != nil {
		out.Fatalf("open the product page: %v", err)
	}
	// The kit blanks a form token by its shape: hold the product to that shape.
	r.waitFor(out, "a form token shaped as the kit blanks it",
		`/^[0-9a-f]{64}$/.test(JSON.parse(document.body.getAttribute('hx-headers'))['X-DSH-Token'])`)
	const (
		release = `document.getElementById('about-release').textContent`
		notice  = `document.querySelector('#product-status [data-product-row="update-available"]')`
	)
	r.waitFor(t, "the product page with the automatic check on and no notice",
		`!!window.htmx && !!document.getElementById('update-check-now') && !`+notice+
			` && !!document.querySelector('#about-update [data-update-auto="on"]')`)
	running, err := scenario.Eval[string](r.b, release)
	if err != nil || running == "" || running == laneNextRelease {
		out.Fatalf("the running version row reads %q (%v)", running, err)
	}
	if got := feed.Requests(); len(got) != 0 {
		out.Fatalf("before check now the feed saw %q", got)
	}

	if err := r.b.Click("#update-check-now"); err != nil {
		out.Fatalf("press check now: %v", err)
	}
	r.waitFor(t, "the notice of the new release", `!!`+notice)
	// The manual check is over; the first automatic one comes update.StartDelay
	// (a minute) after the host started.
	requests := feed.Requests()
	text, err := scenario.Eval[string](r.b, notice+`.textContent`)
	if err != nil {
		out.Fatal(err)
	}
	if !strings.Contains(text, laneNextRelease) || !strings.Contains(text, "dsh update") {
		out.Errorf("the notice reads %q, want release %s and the dsh update command", text, laneNextRelease)
	}
	if after, err := scenario.Eval[string](r.b, release); err != nil || after != running {
		out.Errorf("the running version row went from %q to %q (%v)", running, after, err)
	}
	if want := []string{"update.json", "update.json.sig"}; !slices.Equal(requests, want) {
		out.Errorf("the feed saw %q, want %q: one manifest request, its signature and no archive", requests, want)
	}
	in.checkPage(out)
}

// endedTB is a recordingTB whose test is out of time, so a wait in it fails at
// once.
type endedTB struct{ *recordingTB }

func (e endedTB) Context() context.Context {
	ctx, cancel := context.WithCancel(e.recordingTB.Context())
	cancel()
	return ctx
}

// TestLaneWaitForPrintsNoToken: a wait that times out prints what the page shows,
// so a form token the page also holds is blanked in it, in the run's own browser
// and in a second one, which is a peer with a token of its own that the run has
// never seen.
func TestLaneWaitForPrintsNoToken(t *testing.T) {
	serve := func(token string) string {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<body hx-headers="{&#34;X-DSH-Token&#34;:&#34;%s&#34;}"><div id="transcript"><article class="t-node" id="n1">sent %s</article></div>`, token, token)
		}))
		t.Cleanup(s.Close)
		return s.URL
	}
	own := scenario.OpenBrowser(t, filepath.Join(t.TempDir(), "own"))
	in := &Instance{known: new(secrets), page: chromium{own}}
	for i, b := range []*scenario.Browser{own, scenario.OpenBrowser(t, filepath.Join(t.TempDir(), "second"))} {
		token := strings.Repeat([]string{"f0f1e2d3", "a4b5c6d7"}[i], 8)
		if err := b.Navigate(serve(token)); err != nil {
			t.Fatal(err)
		}
		rec := &recordingTB{TB: t}
		rec.run(func(testing.TB) { (&laneRun{in: in, b: b}).waitFor(endedTB{rec}, "nothing", "false") })
		if len(rec.fatals) != 1 || !strings.Contains(rec.fatals[0], "sent REDACTED") {
			t.Errorf("browser %d: %d failures, want one that quotes the transcript with the token blanked", i, len(rec.fatals))
		}
		if strings.Contains(strings.Join(rec.fatals, ""), token) {
			t.Errorf("browser %d: the timeout prints the form token", i)
		}
	}
}

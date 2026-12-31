//go:build scenario

package scenarios

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// The feed's files and the test update key, restated here because a scenario
// imports only the standard library and the scenario helpers (DH-D-UTIL-8):
// internal/update's ManifestFile and ManifestSigFile, and
// internal/testkit/updatefeed/testdata/test.pub, the key the dsh_testupdatekey
// build trusts (internal/update/key_testupdatekey.go).
const (
	updater1Manifest    = "update.json"
	updater1ManifestSig = "update.json.sig"
	updater1TestKey     = "k+26pFmLVqX/W0Va8detKGfYX09FTS7WtiIbvcPbRRI="
	updater1MaxManifest = 1 << 20
	updater1Available   = "available"
)

// updater1Within bounds one `dsh update --check` run.
const updater1Within = 2 * time.Minute

// updater1First bounds the host's first automatic check: update.check waits
// StartDelay after mount, plus room for the host to start and the request to land.
const updater1First = time.Minute + 2*time.Minute // update.StartDelay + slack

// TestTheOptionalCheckIsSilentWhenOff is the DH-E-ELECTRONUPDATER-1 scenario
// (docs/stories/harness-DSH-M5/e2e-scenarios.md 58.2, M5-TC-48; DH-D-CLI-8,
// DH-D-WEBAPP-10): the web host's optional check is silent when off, gives a
// notice when on, and no notice for a tampered or foreign-signed manifest; a
// public build has no update source.
//
// Given service:published-release: a private feed (D-M5-6) of release N+1
// signed with the test update key, a tampered copy and a foreign-key copy, each
// a feed root holding <root>/stable/update.json and its .sig, logging every
// request path to one file; the default public candidate (dshBinary()) and the
// dsh_testupdatekey candidate (dshBinary("dsh_testupdatekey")),
// When (1) the public build runs `dsh update --check` against the feed; (2) the
// test-key build runs `dsh update --check --json` against the feed, the tampered
// copy and the foreign-key copy; (3) a test-key web host runs with update.check
// off for longer than its first check would wait, then (4) one host with it on
// per feed: the signed feed, the tampered copy and the foreign-key copy,
// Then (1) it prints "no update source" and the feed logs no request; (2) the
// feed reports N+1 with exactly update.json and update.json.sig requested, and
// the copies are refused (non-zero exit, no "available"); (3) the off host,
// serving its signed-in /about page with update.check off before and after the
// interval, makes no request and shows no notice; (4) each on host requests
// exactly update.json and its signature, and its /about page shows the N+1
// notice for the signed feed and a refused check, with no notice, for the
// tampered and foreign-key copies.
//
// Preflight (TEC-3): update.json and update.json.sig are fetched from the feed
// and the signature verified with the test key; a failure records
// "fail (preflight: ...)", or "dropped" under D-M5-5, and nothing else runs.
// Cleanup: the hosts are stopped with their tree (updater1Host), the homes are temp
// directories; removing the feed and the test key is the operator's step of the
// published-release row, outside this test.
//
// Inputs: DSH_SCENARIO_UPDATER1_FEED, _TAMPERED and _FOREIGN, the three feed
// roots (each read as DSH_UPDATE_FEED_URL); DSH_SCENARIO_UPDATER1_LOG, the feed's
// request log, one request path per line; DSH_SCENARIO_UPDATER1_VERSION, N+1;
// DSH_SCENARIO_UPDATER1_LAYER, a layer over {feed} and {check} mounting
// host.sharing (update-check enabled with endpoint {feed}) and update.check
// (check {check}); DSH_SCENARIO_UPDATER1_ARGS, the ";"-separated arguments that
// run a web host until stopped (for example "web;--no-open;--port;0").
//
//dsh:scenario DH-E-ELECTRONUPDATER-1
func TestTheOptionalCheckIsSilentWhenOff(t *testing.T) {
	feed := need(t, "DSH_SCENARIO_UPDATER1_FEED", "the test-key feed root of release N+1")
	tampered := need(t, "DSH_SCENARIO_UPDATER1_TAMPERED", "the tampered copy's feed root")
	foreign := need(t, "DSH_SCENARIO_UPDATER1_FOREIGN", "the foreign-key copy's feed root")
	logFile := need(t, "DSH_SCENARIO_UPDATER1_LOG", "the feed's request log, one path per line")
	next := need(t, "DSH_SCENARIO_UPDATER1_VERSION", "release N+1's version")
	layerT := need(t, "DSH_SCENARIO_UPDATER1_LAYER", "a layer over {feed} and {check} mounting host.sharing and update.check")
	args := needList(t, "DSH_SCENARIO_UPDATER1_ARGS", "arguments running a web host until stopped, ';'-separated")

	if err := updater1Preflight(feed, next); err != nil {
		t.Fatalf("fail (preflight: %v)", err)
	}
	public, keyed := dshBinary(t), dshBinary(t, "dsh_testupdatekey")
	env := func(root string) []string { return []string{update1Env(root)} }

	// (1) The public build has no update source and asks nothing.
	mark := updater1Log(t, logFile)
	r := runDsh(t, updater1Within, env(feed), public, "update", "--check")
	if r.code == 0 || !strings.Contains(r.stdout+r.stderr, "no update source") {
		t.Fatalf("public build: exit %d\n%s%s", r.code, r.stdout, r.stderr)
	}
	if got := updater1Since(t, logFile, mark); len(got) != 0 {
		t.Fatalf("the public build requested %q", got)
	}

	// (2) The test-key build reports N+1 from the manifest and its signature only.
	mark = updater1Log(t, logFile)
	r = runDsh(t, updater1Within, env(feed), keyed, "update", "--check", "--json")
	var doc struct{ Result, Available string }
	if err := json.Unmarshal([]byte(r.stdout), &doc); err != nil || r.code != 0 || doc.Result != updater1Available || doc.Available != next {
		t.Fatalf("test-key build: exit %d, %+v, %v\n%s%s", r.code, doc, err, r.stdout, r.stderr)
	}
	updater1OnlyManifest(t, updater1Since(t, logFile, mark))
	for name, root := range map[string]string{"tampered": tampered, "foreign-key": foreign} {
		r = runDsh(t, updater1Within, env(root), keyed, "update", "--check", "--json")
		if r.code == 0 || strings.Contains(r.stdout, `"available"`) {
			t.Errorf("%s copy gave a notice: exit %d\n%s%s", name, r.code, r.stdout, r.stderr)
		}
	}

	// (3) Off: the host is up and serving its signed-in page, with update.check
	// mounted and off, before the interval starts; it is still serving after the
	// interval, so its silence is the switch, not a host that died or never ran.
	// The host prints its launch link only on a terminal (tty_test.go), so it runs
	// on one; storageLaunchLink redacts the token from any failure.
	mark = updater1Log(t, logFile)
	off := updater1Host(t, keyed, append([]string{"--home", t.TempDir(), "--layer",
		writeLayer(t, expand(layerT, map[string]string{"feed": feed, "check": "false"}))}, args...)...)
	offPage := storageSignIn(t, t.Context(), storageLaunchLink(t, off, time.Minute))
	if p := updater1About(offPage); !strings.Contains(p, `id="about-update"`) || !strings.Contains(p, `data-update-auto="off"`) {
		t.Fatalf("the off host's page shows no update.check that is off:\n%s", p)
	}
	<-time.After(updater1First)
	if p := updater1About(offPage); strings.Contains(p, updater1NoticeRow) {
		t.Fatalf("update.check off shows a notice:\n%s", p)
	}
	if got := updater1Since(t, logFile, mark); len(got) != 0 {
		t.Fatalf("update.check off requested %q\n%s", got, storageRedact(off.output()))
	}
	if err := off.Stop(); err != nil {
		t.Errorf("stopping the off host: %v", err)
	}

	// (4) On: each host's first automatic check reads the manifest and its
	// signature only; the signed feed gives the notice on the page, and the
	// tampered and foreign-key feeds give a refused check and no notice.
	for _, h := range []struct {
		name, root string
		notice     bool
	}{{"signed", feed, true}, {"tampered", tampered, false}, {"foreign-key", foreign, false}} {
		mark = updater1Log(t, logFile)
		on := updater1Host(t, keyed, append([]string{"--home", t.TempDir(), "--layer",
			writeLayer(t, expand(layerT, map[string]string{"feed": h.root, "check": "true"}))}, args...)...)
		page := storageSignIn(t, t.Context(), storageLaunchLink(t, on, time.Minute))
		want := `data-update-result="failed"`
		if h.notice {
			want = updater1NoticeRow
		}
		deadline := time.Now().Add(updater1First)
		var got []string
		var p string
		for time.Now().Before(deadline) {
			got, p = updater1Since(t, logFile, mark), updater1About(page)
			if len(got) >= 2 && strings.Contains(p, want) {
				break
			}
			<-time.After(time.Second)
		}
		updater1OnlyManifest(t, got)
		switch {
		case !strings.Contains(p, want):
			t.Errorf("%s feed: the page never showed %s:\n%s", h.name, want, p)
		case h.notice && !strings.Contains(p, next):
			t.Errorf("%s feed: the notice does not name %s:\n%s", h.name, next, p)
		case !h.notice && strings.Contains(p, updater1NoticeRow):
			t.Errorf("%s feed gave a notice:\n%s", h.name, p)
		}
		if err := on.Stop(); err != nil {
			t.Errorf("stopping the %s host: %v", h.name, err)
		}
	}
}

// updater1NoticeRow marks the "release N+1 is available" row
// (internal/ui/product's update-available row).
const updater1NoticeRow = `data-product-row="update-available"`

// updater1Host starts bin on a terminal of its own (startDshOnTerminal), since
// the host prints its launch link only there, with the launcher's lines -- a
// surviving tree's output at cleanup among them -- redacted (storageHost): the
// terminal's text holds the launch token.
func updater1Host(t *testing.T, bin string, args ...string) *dshHost {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return storageHost(t, t, []string{terminalHostEnv + "=" + bin}, self, args...)
}

// updater1About is the signed-in /about page, which carries the update rows and
// the update section, without the form token: failures print it.
func updater1About(c *storageClient) string {
	c.t.Helper()
	code, b := c.send(http.MethodGet, "/about", nil, "text/html")
	if code != http.StatusOK {
		c.t.Fatalf("GET /about answered %d", code)
	}
	return storageRedact(string(b), c.token)
}

// updater1PreflightTimeout bounds one preflight fetch of the external feed.
const updater1PreflightTimeout = 30 * time.Second

func update1Env(root string) string { return "DSH_UPDATE_FEED_URL=" + root }

// updater1Preflight fetches the feed's manifest and signature and verifies them
// with the test key; the manifest must name want.
func updater1Preflight(root, want string) error {
	raw, err := updater1Signed(root)
	if err != nil {
		return err
	}
	var m struct{ Version string }
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("%s: %v", updater1Manifest, err)
	}
	if m.Version != want {
		return fmt.Errorf("the feed offers %s, not %s", m.Version, want)
	}
	return nil
}

// updater1Signed is the stable manifest of the feed at root, its signature
// verified with the test key.
func updater1Signed(root string) ([]byte, error) {
	raw, err := updater1Fetch(root, updater1Manifest, updater1MaxManifest)
	if err != nil {
		return nil, err
	}
	sig, err := updater1Fetch(root, updater1ManifestSig, updater1MaxManifest)
	if err != nil {
		return nil, err
	}
	key, _ := base64.StdEncoding.DecodeString(updater1TestKey)
	s, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sig)))
	if err != nil || !ed25519.Verify(ed25519.PublicKey(key), raw, s) {
		return nil, fmt.Errorf("%s's signature does not verify under the test update key", updater1Manifest)
	}
	return raw, nil
}

// updater1Fetch reads at most limit bytes of the stable channel's file name.
// The whole fetch, headers and body, is bounded by updater1PreflightTimeout: a
// stalled feed fails the preflight instead of hanging the scenario.
func updater1Fetch(root, name string, limit int64) ([]byte, error) {
	client := &http.Client{Timeout: updater1PreflightTimeout}
	resp, err := client.Get(strings.TrimSuffix(root, "/") + "/stable/" + name)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", name, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

// updater1Log is the number of requests logged so far.
func updater1Log(t *testing.T, path string) int { return len(updater1Lines(t, path)) }

// updater1Since is the request paths logged after the first mark.
func updater1Since(t *testing.T, path string, mark int) []string {
	lines := updater1Lines(t, path)
	if mark > len(lines) {
		t.Fatalf("the request log %s shrank from %d to %d lines", path, mark, len(lines))
	}
	return lines[mark:]
}

func updater1Lines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// updater1OnlyManifest fails unless got is exactly the manifest and its signature.
func updater1OnlyManifest(t *testing.T, got []string) {
	t.Helper()
	var names []string
	for _, p := range got {
		names = append(names, p[strings.LastIndex(p, "/")+1:])
	}
	if !slices.Equal(names, []string{updater1Manifest, updater1ManifestSig}) {
		t.Fatalf("requests = %q, want %s and %s only", got, updater1Manifest, updater1ManifestSig)
	}
}

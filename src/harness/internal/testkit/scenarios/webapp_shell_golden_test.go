//go:build scenario

package scenarios

import (
	"bytes"
	"context"
	"flag"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The goldens are re-recorded only with the one -update switch, the same one
// testkit/golden registers (reused when another package of the binary already
// did), and never when CI is set (DH-ADR-TOOLCHAIN-4).
var shellUpdate = func() func() bool {
	if flag.Lookup("update") == nil {
		flag.Bool("update", false, "rewrite testdata/*.golden files from this run")
	}
	return func() bool { return flag.Lookup("update").Value.String() == "true" }
}()

// shellTab is each page's random tab id (X-Dsh-Tab), replaced by TAB.
var shellTab = regexp.MustCompile(`(X-Dsh-Tab&#34;:&#34;)[0-9a-f]+`)

// shellEpoch is the connection indicator's composition epoch, a count of the
// host's composition changes that depends on start-up timing, replaced by EPOCH.
var shellEpoch = regexp.MustCompile(`(<div id="ui-state" [^>]*data-epoch=")[0-9]+"`)

// shellRelease is the release of the connection indicator and of the reload
// prompt, the build's version stamp (it moves with every commit), replaced by
// RELEASE; TestWebappShellGolden checks it against /about before normalising.
var shellRelease = regexp.MustCompile(`(<div id="(?:ui-state|release-notice)" [^>]*data-release=")[^"]*"`)

// aboutRelease is /about's release row.
var aboutRelease = regexp.MustCompile(`<dd id="about-release">([^<]*)</dd>`)

// shellGone is the "host not reachable" notice.
var shellGone = regexp.MustCompile(`(?s)<p id="product-gone"[^>]*>(.*?)</p>`)

// shellGolden compares got with testdata/<name>.golden, or records it.
func shellGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	file := filepath.Join("testdata", filepath.FromSlash(name)+".golden")
	if shellUpdate() {
		if ci, set := os.LookupEnv("CI"); set {
			t.Fatalf("-update refused for %s: CI is set (CI=%q)", file, ci)
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("golden %s: %v (record it with -update)", file, err)
	}
	if !bytes.Equal(want, got) {
		at := 0
		for at < len(want) && at < len(got) && want[at] == got[at] {
			at++
		}
		lo := max(0, at-80)
		t.Errorf("golden %s differs at byte %d (re-record an intended change with -update):\nwant …%s\n got …%s",
			file, at, want[lo:min(len(want), at+80)], got[lo:min(len(got), at+80)])
	}
}

// TestWebappShellGolden is TC-35, golden half (DH-D-WEBAPP-3, C157).
//
// Given dsh web, as shipped (no test tags) and built from this checkout, on a
// scratch empty home, signed in through its launch link,
// When the first-run page /setup and, after "set up later", the home page / are
// rendered in English,
// Then each page's HTML, with the sign-in's form token replaced by TOKEN, and
// its random tab id by TAB, its composition epoch by EPOCH, its release by
// RELEASE, and the Content-Security-Policy header, the same on both, equal their
// committed goldens; and (DH-T-WEBAPP-11) the home page's "host not reachable"
// notice names this profile's launch word, "dsh web", in English and Chinese,
// and /about shows the release #ui-state carries.
// Cleanup: the host stops and the scratch home is removed.
func TestWebappShellGolden(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	home := filepath.Join(t.TempDir(), "home")
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + home}, dshBinary(t), "--home", home, "--layer", writeLayer(t, s19NoOpen), "web")
	t.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
	c := storageSignIn(t, ctx, storageLaunchLink(t, h, 2*time.Minute))
	fetch := func(path, lang string) ([]byte, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/html")
		req.Header.Set("Accept-Language", lang)
		resp, err := c.http.Do(req)
		if err != nil {
			t.Fatalf("GET %s failed", path)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || resp.Request.URL.Path != path {
			t.Fatalf("GET %s answered %d at %s", path, resp.StatusCode, resp.Request.URL.Path)
		}
		return b, resp.Header.Get("Content-Security-Policy")
	}
	get := func(path string) ([]byte, string) {
		t.Helper()
		b, csp := fetch(path, "en")
		if c.token == "" || !bytes.Contains(b, []byte(c.token)) {
			t.Fatalf("GET %s: the page carries no form token to normalise", path)
		}
		b = bytes.ReplaceAll(b, []byte(c.token), []byte("TOKEN"))
		b = shellEpoch.ReplaceAll(shellTab.ReplaceAll(b, []byte("${1}TAB")), []byte(`${1}EPOCH"`))
		return shellRelease.ReplaceAll(b, []byte(`${1}RELEASE"`)), csp
	}
	setupPage, csp := get("/setup")
	if code, body := c.send(http.MethodPost, "/setup/later", nil, "text/html"); code/100 != 2 && code/100 != 3 {
		t.Fatalf("set up later answered %d: %s", code, body)
	}
	homePage, homeCSP := get("/")
	if csp == "" || homeCSP != csp {
		t.Fatalf("the shell's CSP differs between pages:\n%s\n%s", csp, homeCSP)
	}
	shellGolden(t, "webapp/shell-setup-en.html", setupPage)
	shellGolden(t, "webapp/shell-home-en.html", homePage)
	shellGolden(t, "webapp/shell-csp", []byte(strings.TrimSpace(csp)+"\n"))

	for lang, word := range map[string]string{"en": "Host not reachable", "zh": "无法连接到主机"} {
		page, _ := fetch("/", lang)
		m := shellGone.FindSubmatch(page)
		if m == nil || !bytes.Contains(m[1], []byte(word)) || !bytes.Contains(m[1], []byte("dsh web")) {
			t.Errorf("%s: the host-gone notice does not name \"dsh web\": %q", lang, m)
		}
	}
	page, _ := fetch("/", "en")
	about, _ := fetch("/about", "en")
	state := regexp.MustCompile(`<div id="ui-state" [^>]*data-release="([^"]*)"`).FindSubmatch(page)
	shown := aboutRelease.FindSubmatch(about)
	if state == nil || shown == nil || len(state[1]) == 0 || !bytes.Equal(state[1], shown[1]) {
		t.Errorf("/about's release differs from #ui-state's: ui-state=%q about=%q", state, shown)
	}
}

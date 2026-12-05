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
// its random tab id by TAB, its composition epoch by EPOCH, and the Content-Security-Policy header, the same on both, equal their committed
// goldens.
// Cleanup: the host stops and the scratch home is removed.
func TestWebappShellGolden(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	home := filepath.Join(t.TempDir(), "home")
	h := startDshOnTerminal(t, []string{"DSH_HOME=" + home}, dshBinary(t), "--home", home, "--layer", writeLayer(t, s19NoOpen), "web")
	t.Cleanup(func() { _ = terminate(t, h); h.await(time.Minute) })
	c := storageSignIn(t, ctx, storageLaunchLink(t, h, 2*time.Minute))
	get := func(path string) ([]byte, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Accept", "text/html")
		req.Header.Set("Accept-Language", "en")
		resp, err := c.http.Do(req)
		if err != nil {
			t.Fatalf("GET %s failed", path)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || resp.Request.URL.Path != path {
			t.Fatalf("GET %s answered %d at %s", path, resp.StatusCode, resp.Request.URL.Path)
		}
		if c.token == "" || !bytes.Contains(b, []byte(c.token)) {
			t.Fatalf("GET %s: the page carries no form token to normalise", path)
		}
		b = bytes.ReplaceAll(b, []byte(c.token), []byte("TOKEN"))
		b = shellEpoch.ReplaceAll(shellTab.ReplaceAll(b, []byte("${1}TAB")), []byte(`${1}EPOCH"`))
		return b, resp.Header.Get("Content-Security-Policy")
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
}

//go:build scenario

package scenarios

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport profile.UserLayerPath names the live layer the built dsh watches; a copy of that path rule here could drift from it
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	//lint:ignore scenarioimport the pages are driven through the kit's CDP browser driver, as in host_browser_test.go
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// xiOn is the user layer holding the entry the owner disables, and xiOff the same
// layer with it disabled: a layer given by --layer comes after the user layer, which
// could not name an entry inserted there.
const (
	xiOn  = "- insert:\n    - {id: inspect.registry, name: host.inspect}\n"
	xiOff = "- insert:\n    - {id: inspect.registry, name: host.inspect, disabled: true}\n"
)

// xiLayers are the shipped bundle x.inspect and the layer turning both of its
// switches on.
func xiLayers(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.FromSlash("../../boot/profile/bundles/x.inspect.yml"))
	if err != nil {
		t.Fatal(err)
	}
	return []string{writeLayer(t, string(b)), writeLayer(t, s19NoOpen+"- id: x.inspect\n  disabled: false\n- id: x.inspect:profile\n  merge: {enabled: true}\n")}
}

// xiFetch answers a GET of path from the signed-in page: its status, type and
// text, or for bytes their base64.
const xiFetch = `(async () => { const r = await fetch(%s, {headers: {Accept: %s}}); const b = new Uint8Array(await r.arrayBuffer());
	let s = ''; for (const c of b) s += String.fromCharCode(c); return {status: r.status, body: btoa(s)}; })()`

type xiAnswer struct {
	Status int    `json:"status"`
	Body   []byte `json:"body"`
}

func xiGet(t *testing.T, b *browser.Browser, path, accept string) xiAnswer {
	t.Helper()
	return uisetEval[xiAnswer](t, b, fmt.Sprintf(xiFetch, jsString(path), jsString(accept)))
}

// TestInspectorShowsARealSessionInTheBrowser is the DH-E-XINSPECT-1 scenario
// (areas/x-inspector-timeline.md; impl.md steps 56.1 to 56.3, run at 58.15).
//
// Given Chromium, the recording TLS proxy, the built dsh web host on loopback with
// the bundle x.inspect and its profiles on, a keyed model route whose requests
// the host sends itself, and the Go toolchain;
// When (1) the owner sends a prompt that makes two tool calls; (2) opens the tree
// page and disables one optional entry in the user layer; (3) opens the page of
// outbound requests; (4) downloads a five-second CPU profile and opens it with
// go tool pprof; (6) restarts the host on a network address with TLS and asks for a
// profile;
// Then (2) the entry's row leaves the tree without a reload; (3) the model request
// the proxy captured is listed with its status and time, its key nowhere in the
// page's source; (4) the tool reads the profile; (6) the profile is refused with
// inspect/local-only, while the tree and the requests still answer the owner.
//
// Step (5), the log and statistics pages, joins with those pages (impl.md 56.3).
//
// Inputs, besides the proxy's: DSH_SCENARIO_XINSPECT_LAYER, a layer keying the route
// DSH_SCENARIO_XINSPECT_ROUTE from the variable DSH_OWNER_RUNTIME_KEY and naming it
// for host.conversation; DSH_SCENARIO_XINSPECT_MODEL, a model of it;
// DSH_SCENARIO_XINSPECT_KEY, its key, never logged; DSH_SCENARIO_XINSPECT_HOST, the
// host it calls; DSH_SCENARIO_XINSPECT_REMOTE_LAYER, a layer binding host.listen to a
// network address of this machine with a certificate Chromium trusts. The signed-in
// Claude Code route does not serve here: its program sends the model request, and a
// child process's traffic is not in the capture.
//
// Cleanup: the hosts stop, and DSH_SCENARIO_XINSPECT_CLEANUP, a command over {keep},
// deletes the proxy's capture unless the scenario failed.
//
//dsh:scenario DH-E-XINSPECT-1
func TestInspectorShowsARealSessionInTheBrowser(t *testing.T) {
	scenario.Run(t, "DH-E-XINSPECT-1", scenario.Needs{
		OS: []string{"linux", "windows"}, Deadline: 30 * time.Minute, Bin: true, Programs: []string{"go"},
		Env: []string{"DSH_SCENARIO_XINSPECT_LAYER", "DSH_SCENARIO_XINSPECT_ROUTE", "DSH_SCENARIO_XINSPECT_MODEL", "DSH_SCENARIO_XINSPECT_KEY",
			"DSH_SCENARIO_XINSPECT_HOST", "DSH_SCENARIO_XINSPECT_REMOTE_LAYER", "DSH_SCENARIO_XINSPECT_CLEANUP"},
	}, func(s *scenario.S) {
		m5Cleanup(t, s, "DSH_SCENARIO_XINSPECT_CLEANUP", "command over {keep} deleting the proxy's capture")
		c := m5Chromium(t, s)
		proxy := preflightTLSProxy(t)
		key := need(t, "DSH_SCENARIO_XINSPECT_KEY", "the route's key")
		modelHost := need(t, "DSH_SCENARIO_XINSPECT_HOST", "the host the route calls")

		work := filepath.Join(s.Workspace, "inspected")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "one.txt"), []byte("first\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env := append([]string{"DSH_HOME=" + s.Home, "DSH_OWNER_RUNTIME_KEY=" + key}, proxy.env()...)
		layers := append(xiLayers(t), need(t, "DSH_SCENARIO_XINSPECT_LAYER", "a layer keying the route"))
		user := profile.UserLayerPath(s.Home)
		if err := os.MkdirAll(filepath.Dir(user), 0o700); err != nil {
			t.Fatal(err)
		}
		saveLikeAnEditor(t, user, xiOn)
		r := &attachRig{t: t, s: s, c: c}
		r.host = uisetWeb(t, s.Home, env, s.Bin, layers...)
		s.Cleanup(r.host.stop)
		r.origin = c.signIn(t, r.host.link)
		t.Logf("evidence: versions: Chromium %s", s19Version(t, c.active(t)))

		// (1)
		mark := proxy.mark(t)
		sid := c.newSessionOn(t, r.origin, work, os.Getenv("DSH_SCENARIO_XINSPECT_ROUTE"), os.Getenv("DSH_SCENARIO_XINSPECT_MODEL"))
		evs, _ := r.turn(sid, "(1)", "List the files of your working directory with a tool, then read one.txt with a second tool call. Then answer with its text.")
		if calls := ofType(evs, "tool/call"); len(calls) < 2 {
			t.Errorf("(1) the turn made %d tool calls, want two", len(calls))
		}
		if hosts := proxy.hosts(t, mark); !slices.Contains(hosts, modelHost) {
			t.Fatalf("(1) the proxy captured requests to %q, none to the model's %s", hosts, modelHost)
		}

		// (2)
		b := c.active(t)
		const row = `document.querySelector('#debug-tree [data-entry="inspect.registry"]')`
		if err := b.Navigate(r.origin + "/debug/tree"); err != nil {
			t.Fatal(err)
		}
		uisetAwait(t, b, time.Minute, "(2) the entry's row", row)
		uisetEval[bool](t, b, `(window.dshSamePage = true)`)
		saveLikeAnEditor(t, user, xiOff)
		uisetAwait(t, b, time.Minute, "(2) the row gone from the same page", `window.dshSamePage && document.querySelector('#debug-tree [data-fiber]') && !`+row)

		// (3)
		if err := b.Navigate(r.origin + "/debug/http"); err != nil {
			t.Fatal(err)
		}
		listed := fmt.Sprintf(`[...document.querySelectorAll('#debug-http tr[data-status="200"]')].find((r) => r.textContent.includes(%s))`, jsString(modelHost))
		uisetAwait(t, b, time.Minute, "(3) the model request with its status and time", listed+` && /\d(ms|s)/.test(`+listed+`.textContent)`)
		detail := uisetEval[string](t, b, listed+`.querySelector('a').getAttribute('href')`)
		for _, path := range []string{"/debug/http", detail} {
			got := xiGet(t, b, path, "text/html")
			if got.Status != http.StatusOK || !strings.Contains(string(got.Body), modelHost) {
				t.Errorf("(3) %s = %d and does not name %s", path, got.Status, modelHost)
			}
			if strings.Contains(string(got.Body), key) {
				t.Errorf("(3) the route's key is in the source of %s", path)
			}
			if path == detail && !strings.Contains(string(got.Body), "***") {
				t.Errorf("(3) %s shows no masked credential", path)
			}
		}

		// (4)
		got := xiGet(t, b, "/debug/profile?kind=cpu&seconds=5", "*/*")
		if got.Status != http.StatusOK || len(got.Body) == 0 {
			t.Fatalf("(4) the CPU profile = %d, %d bytes", got.Status, len(got.Body))
		}
		file := filepath.Join(t.TempDir(), "cpu.pprof")
		if err := os.WriteFile(file, got.Body, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(t.Context(), "go", "tool", "pprof", "-top", file).CombinedOutput(); err != nil || !strings.Contains(string(out), "Type: cpu") {
			t.Errorf("(4) go tool pprof: %v\n%s", err, out)
		}

		// (6)
		r.host.stop()
		r.host = uisetWeb(t, s.Home, env, s.Bin, append(layers, need(t, "DSH_SCENARIO_XINSPECT_REMOTE_LAYER", "a layer binding a network address with TLS"))...)
		s.Cleanup(r.host.stop)
		if !strings.HasPrefix(r.host.link, "https://") {
			t.Fatalf("(6) the host over TLS printed a link that is not https, to %s", originOf(r.host.link))
		}
		conn, err := tls.Dial("tcp", strings.TrimPrefix(originOf(r.host.link), "https://"), nil)
		if err != nil {
			t.Fatalf("(6) the certificate of DSH_SCENARIO_XINSPECT_REMOTE_LAYER: %v", err)
		}
		_ = conn.Close()
		r.origin = c.signIn(t, r.host.link)
		b = c.active(t)
		if got := xiGet(t, b, "/debug/profile?kind=cpu&seconds=5", "application/json"); got.Status != http.StatusForbidden || !strings.Contains(string(got.Body), "inspect/local-only") {
			t.Errorf("(6) a profile over the network = %d %s, want 403 inspect/local-only", got.Status, got.Body)
		}
		for _, path := range []string{"/debug/tree", "/debug/http"} {
			if got := xiGet(t, b, path, "text/html"); got.Status != http.StatusOK {
				t.Errorf("(6) %s = %d for the owner, want 200", path, got.Status)
			}
		}
	})
}

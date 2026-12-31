//go:build scenario

package scenarios

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	//lint:ignore scenarioimport profile.UserLayerPath names the live layer the built dsh watches; a copy of that path rule here could drift from it
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	//lint:ignore scenarioimport the pages are driven through the kit's CDP browser driver, as in host_browser_test.go
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	//lint:ignore scenarioimport session B's server answers with the kit's recorded chat completion, as the process tests' servers do
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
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

// xiModel is session B's model: a server of this scenario on 127.0.0.1, and the
// witness of what the host sent it. It stands in for no vendor.
type xiModel struct {
	*httptest.Server
	key string // made for this run; the host reads it from xiKeyEnv, and nothing prints it

	mu           sync.Mutex
	asked, keyed int // the requests, and those of them that carried key unchanged
}

// xiKeyEnv supplies the reference secret://dshtest/inspect-model.
const xiKeyEnv = "DSHTEST_INSPECT_MODEL"

func newXiModel(t *testing.T) *xiModel {
	t.Helper()
	m := &xiModel{key: "inspect-" + rand.Text()}
	answer := model.ChatText("noted").Body
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, rq *http.Request) {
		_, _ = io.Copy(io.Discard, rq.Body)
		m.mu.Lock()
		m.asked++
		if rq.Header.Get("Authorization") == "Bearer "+m.key {
			m.keyed++
		}
		m.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *xiModel) counts() (asked, keyed int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.asked, m.keyed
}

// layer is the keyed route xi-local to m, and the leave to send it requests.
func (m *xiModel) layer() string {
	return fmt.Sprintf("- insert:\n    - id: xi.local\n      name: llm.openai-chat\n      config: {route: xi-local, baseURL: %[1]q, key: \"secret://dshtest/inspect-model\", models: [m-1]}\n"+
		"- id: sharing\n  name: host.sharing\n  merge: {kinds: {model-request: {enabled: true, endpoint: %[1]q}}}\n", m.URL+"/v1")
}

// xiAddress is an address of this machine other than loopback, IPv4 before IPv6.
func xiAddress() (net.IP, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var six net.IP
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok || !n.IP.IsGlobalUnicast() { // neither loopback nor link-local
			continue
		}
		if n.IP.To4() != nil {
			return n.IP, nil
		}
		six = n.IP
	}
	if six == nil {
		return nil, errors.New("this machine has no address other than loopback")
	}
	return six, nil
}

// xiCertificate writes a self-signed certificate for ip, valid for one day, and its
// key into dir, and returns the layer that binds host.listen to ip with them and
// the base64 SHA-256 of its public key. No certificate store learns of it.
func xiCertificate(t *testing.T, dir string, ip net.IP) (layer, spki string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "dsh scenario DH-E-XINSPECT-1"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour), IPAddresses: []net.IP{ip},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	raw, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	public, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	for file, block := range map[string]*pem.Block{certFile: {Type: "CERTIFICATE", Bytes: raw}, keyFile: {Type: "PRIVATE KEY", Bytes: private}} {
		if err := os.WriteFile(file, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sum := sha256.Sum256(public)
	return fmt.Sprintf("- id: host.listen\n  merge:\n    bind: %q\n    allowedPeers: [%q]\n    tls: {certFile: %q, keyFile: %q}\n", ip, ip, filepath.ToSlash(certFile), filepath.ToSlash(keyFile)),
		base64.StdEncoding.EncodeToString(sum[:])
}

// xiCaptured is steps (3)'s page: it lists one model request, session B's, by m's
// address with its status and time, and m's key is in the source of neither the
// page nor the request's detail.
func xiCaptured(t *testing.T, b *browser.Browser, origin string, m *xiModel) {
	t.Helper()
	if err := b.Navigate(origin + "/debug/http"); err != nil {
		t.Fatal(err)
	}
	const rows = `[...document.querySelectorAll('#debug-http tr[data-exchange]')].filter((r) => r.cells[1].textContent === 'model-request')`
	uisetAwait(t, b, time.Minute, "(3) the model request with its status and time",
		rows+fmt.Sprintf(`.some((r) => r.dataset.status === '200' && r.textContent.includes(%s) && /^\d\d:\d\d:\d\d/.test(r.cells[0].textContent) && /\d(ms|s)$/.test(r.cells[5].textContent))`, jsString(m.URL)))
	// Session A had its turn before, so its request would be listed by now.
	if n := uisetEval[int](t, b, rows+`.length`); n != 1 {
		t.Errorf("(3) the page lists %d model requests, want session B's alone", n)
	}
	if asked, keyed := m.counts(); asked != 1 || keyed != 1 {
		t.Errorf("(3) the server received %d requests, %d of them with the key unchanged, want 1 and 1", asked, keyed)
	}
	detail := uisetEval[string](t, b, rows+`[0].querySelector('a').getAttribute('href')`)
	for _, path := range []string{"/debug/http", detail} {
		got := xiGet(t, b, path, "text/html")
		if got.Status != http.StatusOK || !strings.Contains(string(got.Body), m.URL) {
			t.Errorf("(3) %s = %d, naming the server %s: %t", path, got.Status, m.URL, strings.Contains(string(got.Body), m.URL))
		}
		if strings.Contains(string(got.Body), m.key) {
			t.Errorf("(3) the route's key is in the source of %s", path)
		}
		if path == detail && !strings.Contains(string(got.Body), "***") {
			t.Errorf("(3) %s shows no masked credential", path)
		}
	}
	t.Log("evidence: (3) the captured request went to a server of this scenario: it proves the capture and the masking, and nothing about a vendor's endpoint")
	t.Log("evidence: (3) session A's model request is not listed: the Claude Code program sends it, and a child process's traffic is not in the capture")
}

// xiRemote is step (6) in c, a browser that accepts the host's certificate: the host
// other machines can reach refuses a profile and still answers the owner's pages.
func xiRemote(t *testing.T, c *chromium, link string) {
	t.Helper()
	if !strings.HasPrefix(link, "https://") {
		t.Fatalf("(6) the host over TLS printed a link that is not https, to %s", originOf(link))
	}
	c.signIn(t, link)
	b := c.active(t)
	if got := xiGet(t, b, "/debug/profile?kind=cpu&seconds=5", "application/json"); got.Status != http.StatusForbidden || !strings.Contains(string(got.Body), "inspect/local-only") {
		t.Errorf("(6) a profile over the network = %d %.2000s, want 403 inspect/local-only", got.Status, got.Body)
	}
	for _, path := range []string{"/debug/tree", "/debug/http"} {
		if got := xiGet(t, b, path, "text/html"); got.Status != http.StatusOK {
			t.Errorf("(6) %s = %d for the owner, want 200", path, got.Status)
		}
	}
}

// TestInspectorShowsARealSessionInTheBrowser is the DH-E-XINSPECT-1 scenario
// (areas/x-inspector-timeline.md; impl.md steps 56.1 to 56.3, plan P-283). Authored
// in Stage 9.1, executed only in Stage 11.6 (58.15).
//
// Given Chromium, the Go toolchain, the signed-in Claude Code route, and one built
// dsh web host on loopback with the bundle x.inspect and its profiles on;
// When (1) the owner has session A, on Claude Code, make two tool calls; (2) opens
// the tree page and disables one optional entry in the user layer; (3) has one short
// turn in session B, on a keyed route to a server of this scenario, and opens the
// page of outbound requests; (4) downloads a five-second CPU profile and opens it
// with go tool pprof; (6) restarts the host on a network address of this machine,
// with a certificate this scenario made, and asks for a profile in a second browser
// that accepts that one certificate;
// Then (2) the entry's row leaves the tree without a reload; (3) session B's request
// is listed with the server's address, its status and its time, the server received
// it with the key unchanged, and the key is in the source of neither the page nor
// the detail, which shows ***; session A's request is not listed; (4) the tool reads
// the profile; (6) the profile is refused with inspect/local-only, while the tree
// and the requests still answer the owner.
//
// Step (5), the log and statistics pages of session A, is Stage 9.2's: it adds the
// step to this test with those pages (impl.md 56.3).
//
// Inputs: DSH_SCENARIO_CLAUDE_CODE_MODEL, a model of the signed-in route, and
// DSH_SCENARIO_PREFLIGHT_LAYER, a headless layer over {route} that registers it, for
// the preflight's one tiny completion.
//
// Cleanup: the hosts and the server stop; the home, the certificate and the profile
// are deleted.
//
//dsh:scenario DH-E-XINSPECT-1
func TestInspectorShowsARealSessionInTheBrowser(t *testing.T) {
	scenario.Run(t, "DH-E-XINSPECT-1", scenario.Needs{
		OS: []string{"linux", "windows"}, Deadline: 30 * time.Minute, Bin: true, Programs: []string{"go", "claude"},
	}, func(s *scenario.S) {
		m5Input(t, svcClaudeCodeRoute, "DSH_SCENARIO_CLAUDE_CODE_MODEL", "a model of the signed-in route")
		m5Input(t, svcClaudeCodeRoute, "DSH_SCENARIO_PREFLIGHT_LAYER", "a headless layer over {route} that registers the route")
		layerT := need(t, "DSH_SCENARIO_PREFLIGHT_LAYER", "a headless layer over {route} that registers the route")
		claude := claudeCodeRoute.model(t)
		if os.Getenv("DSH_BROWSER_LOOPBACK_ONLY") != "" {
			t.Fatal("DSH_BROWSER_LOOPBACK_ONLY is set: it keeps the browser off the network address of step (6)")
		}
		addr, err := xiAddress()
		if err != nil {
			t.Fatalf("step (6) needs a network address of this machine: %v", err)
		}
		c := m5Chromium(t, s)
		xhooksPreflight(t, s.Bin, layerT, claude)
		remote, spki := xiCertificate(t, s.TempDir(), addr)
		server := newXiModel(t)
		s.Cleanup(server.Close)

		work := filepath.Join(s.Workspace, "inspected")
		if err := os.MkdirAll(work, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "one.txt"), []byte("first\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		env := []string{"DSH_HOME=" + s.Home, xiKeyEnv + "=" + server.key}
		layers := append(xiLayers(t), writeLayer(t, server.layer()+
			"- id: preset.standard\n  merge:\n    children:\n      fs.tools: {config: {applyPatch: true}}\n- insert:\n    - {id: claude, name: llm.claude-code}\n"+
			"- id: host.conversation\n  merge:\n    route: "+claudeCodeRoute.ID+"\n    models: ["+claude+"]\n"))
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
		sid := c.newSessionOn(t, r.origin, work, claudeCodeRoute.ID, claude)
		evs, _ := r.turn(sid, "(1)", "List the files of your working directory with a tool, then read one.txt with a second tool call. Then answer with its text.")
		if calls := ofType(evs, "tool/call"); len(calls) < 2 {
			t.Errorf("(1) the turn made %d tool calls, want two", len(calls))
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

		// (3), in a folder of session B's own
		short := filepath.Join(s.Workspace, "short")
		if err := os.MkdirAll(short, 0o755); err != nil {
			t.Fatal(err)
		}
		r.turn(c.newSessionOn(t, r.origin, short, "xi-local", "m-1"), "(3)", "Say noted.")
		b = c.active(t)
		xiCaptured(t, b, r.origin, server)
		// (4)
		got := xiGet(t, b, "/debug/profile?kind=cpu&seconds=5", "*/*")
		if got.Status != http.StatusOK || len(got.Body) == 0 {
			t.Fatalf("(4) the CPU profile = %d, %d bytes", got.Status, len(got.Body))
		}
		file := filepath.Join(s.TempDir(), "cpu.pprof")
		if err := os.WriteFile(file, got.Body, 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(t.Context(), "go", "tool", "pprof", "-top", file).CombinedOutput(); err != nil || !strings.Contains(string(out), "Type: cpu") {
			t.Errorf("(4) go tool pprof: %v\n%s", err, out)
		}

		// (6)
		r.host.stop()
		r.host = uisetWeb(t, s.Home, env, s.Bin, append(layers, writeLayer(t, remote))...)
		s.Cleanup(r.host.stop)
		second := newChromium(t)
		second.flags = []browser.Flag{{Name: "ignore-certificate-errors-spki-list", Value: spki}}
		xiRemote(t, m5Closes(s, second), r.host.link)
	})
}

//go:build scenario

package scenarios

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// util4ProxyNames are the proxy names a launch reads from its environment; any
// of them set, even empty, makes the launch drop the system setting whole.
var util4ProxyNames = []string{"HTTPS_PROXY", "HTTP_PROXY", "ALL_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "all_proxy", "no_proxy"}

// TestSystemSettingsProxyIsUsed: a proxy set only in the operating system's
// network settings carries the model request; an environment proxy takes its
// place; a PAC address is named, never fetched (areas/util-test-support.md
// DH-E-UTIL-4; DH-D-UTIL-9, DH-ADR-UTIL-10). Executed in DH-S-32 (step 32.3) on
// Windows; the macOS row is not run (macos-return-stage).
//
// Given the built dsh, a logging forward proxy set only in the OS settings (no
// proxy name in this process's environment), a keyed model route and a fresh
// home, when (1) a headless prompt runs, (2) it runs again with HTTPS_PROXY set to
// a second logging proxy and (3) it runs again with a PAC address in the system
// setting, then (1) the model host is in the first proxy's log, the launch printed
// no proxy diagnostic and no other source names a proxy, so the request went
// through the source "system"; (2) the model host is only in the second proxy's
// log; (3) the launch prints "not supported; export HTTPS_PROXY" without quoting
// the address, and the PAC address receives nothing. Cleanup: the system setting
// is restored by DSH_SCENARIO_UTIL4_PAC_OFF even when the scenario fails.
//
// The second proxy and the PAC address are served by the scenario itself on
// loopback: a real CONNECT proxy that logs each tunnel's host, and an HTTP server
// that counts every request.
//
// Inputs: DSH_OWNER_RUNTIME_KEY, the owner's key typed in the tester's shell (D-3),
// passed to dsh as an environment entry, never on a command line;
// DSH_SCENARIO_UTIL4_PROXY, the first proxy's address as the OS setting holds it
// (host:port); DSH_SCENARIO_UTIL4_LOG, that proxy's request log;
// DSH_SCENARIO_UTIL4_SYSTEM, a command line that prints the OS's static proxy
// setting; DSH_SCENARIO_UTIL4_PAC_ON, a command line over {pac} that puts the PAC
// address {pac} into the system setting, and DSH_SCENARIO_UTIL4_PAC_OFF, one that
// removes it again; DSH_SCENARIO_UTIL4_LAYER, a layer registering a keyed route
// whose key is read from DSH_OWNER_RUNTIME_KEY, sharing off;
// DSH_SCENARIO_UTIL4_PROMPT, a prompt answered by one model request; and
// DSH_SCENARIO_UTIL4_HOST, the model's host name as a proxy logs it.
//
//dsh:scenario DH-E-UTIL-4
func TestSystemSettingsProxyIsUsed(t *testing.T) {
	key := need(t, "DSH_OWNER_RUNTIME_KEY", "the owner's run-time key, typed in the tester's shell (D-3)")
	proxy := need(t, "DSH_SCENARIO_UTIL4_PROXY", "the first logging proxy's address as set in the OS settings")
	logPath := need(t, "DSH_SCENARIO_UTIL4_LOG", "the first proxy's request log")
	system := need(t, "DSH_SCENARIO_UTIL4_SYSTEM", "a command line printing the OS's static proxy setting")
	pacOn := need(t, "DSH_SCENARIO_UTIL4_PAC_ON", "a command line over {pac} setting a PAC address in the system setting")
	pacOff := need(t, "DSH_SCENARIO_UTIL4_PAC_OFF", "a command line removing that PAC address again")
	layerText := need(t, "DSH_SCENARIO_UTIL4_LAYER", "a layer registering a keyed route read from DSH_OWNER_RUNTIME_KEY")
	prompt := need(t, "DSH_SCENARIO_UTIL4_PROMPT", "a prompt answered by one model request")
	host := need(t, "DSH_SCENARIO_UTIL4_HOST", "the model's host name as a proxy logs it")

	for _, name := range util4ProxyNames {
		if _, set := os.LookupEnv(name); set {
			t.Fatalf("%s is set in this environment: the proxy must be set only in the OS settings", name)
		}
	}
	if got := mustShell(t, system); !strings.Contains(got, strings.TrimPrefix(proxy, "http://")) {
		t.Fatalf("the OS proxy setting does not name the first proxy %s:\n%s", proxy, got)
	}

	bin := dshBinary(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "home")
	layer := writeLayer(t, layerText)
	keyed := "DSH_OWNER_RUNTIME_KEY=" + key
	run := func(t *testing.T, env ...string) dshRun {
		t.Helper()
		return runDsh(t, 5*time.Minute, append([]string{keyed}, env...), bin, "--home", root, "--layer", layer, "headless", prompt)
	}
	logged := func() string {
		data, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatalf("the first proxy's log: %v", err)
		}
		return string(data)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("kept: the first proxy's log %s", logPath)
		}
	})

	t.Run("the system setting carries the request", func(t *testing.T) {
		before := len(logged())
		r := run(t)
		if r.code != 0 {
			t.Fatalf("the headless run exited %d:\n%s", r.code, r.stderr)
		}
		if strings.Contains(r.stderr, "dsh: proxy:") {
			t.Fatalf("the launch reported a system proxy diagnostic, so the setting was not used:\n%s", r.stderr)
		}
		if got := logged()[before:]; !strings.Contains(got, host) {
			t.Fatalf("the first proxy logged no request to %s:\n%s", host, got)
		}
	})

	t.Run("an environment proxy takes the system's place", func(t *testing.T) {
		second := startUtil4Proxy(t)
		before := len(logged())
		r := run(t, "HTTPS_PROXY="+second.URL)
		if r.code != 0 {
			t.Fatalf("the headless run through %s exited %d:\n%s", second.URL, r.code, r.stderr)
		}
		if !second.saw(host) {
			t.Fatalf("the second proxy logged no tunnel to %s: %v", host, second.tunnels())
		}
		if got := logged()[before:]; strings.Contains(got, host) {
			t.Fatalf("the first proxy also carried a request to %s with HTTPS_PROXY set:\n%s", host, got)
		}
	})

	t.Run("a PAC address is named and never fetched", func(t *testing.T) {
		var hits atomic.Int64
		pac := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			_, _ = io.WriteString(w, `function FindProxyForURL(url, host) { return "DIRECT"; }`)
		}))
		t.Cleanup(pac.Close)
		pacURL := pac.URL + "/proxy.pac"
		t.Cleanup(func() { mustShell(t, pacOff) })
		mustShell(t, expand(pacOn, map[string]string{"pac": pacURL}))
		r := run(t)
		out := r.stdout + r.stderr
		if !strings.Contains(out, "not supported; export HTTPS_PROXY") {
			t.Errorf("the launch did not say the PAC address is not supported:\n%s", out)
		}
		if strings.Contains(out, pacURL) {
			t.Errorf("the launch quoted the PAC address:\n%s", out)
		}
		if n := hits.Load(); n != 0 {
			t.Errorf("the PAC address received %d requests, want none", n)
		}
	})
}

// util4Proxy is a logging forward proxy on loopback that tunnels CONNECT
// requests and refuses every other method.
type util4Proxy struct {
	URL string

	mu   sync.Mutex
	seen []string
}

func startUtil4Proxy(t *testing.T) *util4Proxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &util4Proxy{URL: "http://" + ln.Addr().String()}
	srv := &http.Server{Handler: http.HandlerFunc(p.serve), ReadHeaderTimeout: 30 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return p
}

func (p *util4Proxy) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.seen = append(p.seen, r.Method+" "+r.Host)
	p.mu.Unlock()
	if r.Method != http.MethodConnect {
		http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
		return
	}
	up, err := net.DialTimeout("tcp", r.Host, 30*time.Second)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		_ = up.Close()
		return
	}
	defer conn.Close()
	defer up.Close()
	if _, err := fmt.Fprint(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(up, buf)
		_ = up.Close()
	}()
	_, _ = io.Copy(conn, up)
}

// saw reports whether a tunnel to host was opened.
func (p *util4Proxy) saw(host string) bool {
	for _, s := range p.tunnels() {
		if strings.HasPrefix(s, "CONNECT "+host+":") || s == "CONNECT "+host {
			return true
		}
	}
	return false
}

func (p *util4Proxy) tunnels() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

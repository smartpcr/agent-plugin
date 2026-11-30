//go:build scenario

package scenarios

import (
	"fmt"
	"net"
	neturl "net/url"
	"os"
	"strings"
	"testing"
	"time"

	//lint:ignore scenarioimport the web profile's page resource log is the browser lane driver's evidence (impl.md Stage 5.1); it reaches no product internals
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// TestProfilesSendOnlyModelRequests is the DH-E-BUNDLE-3 scenario
// (docs/harness/areas/bundle-preset.md; DH-D-BUNDLE-2, DH-D-BUNDLE-3; tech-spec
// sec. 4.5: authored in DH-S-16, run in DH-S-22): the web, headless and sdk
// profiles send nothing but model requests.
//
// Given the built dsh behind a recording proxy that is the only route out
// (DSH_SCENARIO_BUNDLE3_PROXY starts it over {log}), an empty home, a real model
// API, the Go SDK client for sdk and a real browser for web,
// When each of the three profiles starts, runs one prompt that uses a shell tool
// and stops,
// Then the proxy log holds requests to the model route's hosts only, and every
// asset URL in the web page's resource log is loopback (impl.md 22.11, TC-24s;
// implementation-plan Stage 5.10).
// Cleanup: the home is removed by scenario.Run; the proxy log and the page's
// resource log are kept in the test log on failure.
//
// Inputs: DSH_SCENARIO_BUNDLE3_PROXY, a command over {log} running the recording
// proxy in the foreground, one requested host per log line (host, host:port, a
// URL, or "<METHOD> <host-or-URL> ..." such as a CONNECT line);
// DSH_SCENARIO_BUNDLE3_PROXY_URL, its address; DSH_SCENARIO_BUNDLE3_MODEL_HOST, the
// ";"-separated hosts the model route may reach, each exact or "*.domain" for
// its subdomains; a logged host must equal one (a host that merely contains
// one, such as api.example.com.attacker.net, is egress); DSH_SCENARIO_BUNDLE3_LAYER, a layer template file
// ({workspace}) on the signed-in Claude Code route (no API key: tech-spec sec.
// 4.3). Headless Chromium (internal/testkit/browser, host_browser_test.go) is the
// web profile's browser (C86): it signs in through the printed link, starts a
// session in the workspace, sends the prompt in the composer and waits for the
// answer. Chromium itself is not behind the proxy: its requests go to the
// loopback host only, and the host's own egress is what the log records.
//
//dsh:scenario DH-E-BUNDLE-3
func TestProfilesSendOnlyModelRequests(t *testing.T) {
	scenario.Run(t, "DH-E-BUNDLE-3", scenario.Needs{
		Bin: true, Deadline: 30 * time.Minute,
		Env: []string{"DSH_SCENARIO_BUNDLE3_PROXY", "DSH_SCENARIO_BUNDLE3_PROXY_URL", "DSH_SCENARIO_BUNDLE3_MODEL_HOST", "DSH_SCENARIO_BUNDLE3_LAYER"},
	}, func(s *scenario.S) {
		drive := newChromium(t)
		log := s.TempDir() + string(os.PathSeparator) + "proxy.log"
		startShellTree(t, expand(need(t, "DSH_SCENARIO_BUNDLE3_PROXY", "the recording proxy"), map[string]string{"log": log}))
		proxy := need(t, "DSH_SCENARIO_BUNDLE3_PROXY_URL", "the proxy's address")
		model := needList(t, "DSH_SCENARIO_BUNDLE3_MODEL_HOST", "the hosts the model route may reach")
		layer := layerInput(t, "DSH_SCENARIO_BUNDLE3_LAYER", "a layer on the signed-in Claude Code route", map[string]string{"workspace": s.Workspace})
		for _, p := range []string{"web", "headless", "sdk"} {
			profileLayer(t, s.Home, p, layer)
		}
		env := []string{"DSH_HOME=" + s.Home, "HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy, "ALL_PROXY=" + proxy, "NO_PROXY="}
		prompt := "Run the shell command echo bundle3 and tell me what it printed."

		h := startDshOnTerminal(t, env, s.Bin, "--home", s.Home, "--layer", writeLayer(t, s19NoOpen), "web")
		link := h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) })
		origin := drive.signIn(t, link)
		drive.newSession(t, origin, s.Workspace)
		drive.prompt(t, prompt)
		waitUntil(t, 10*time.Minute, "the web answer to the prompt", func() bool {
			var done bool
			drive.eval(t, `document.body.innerText.split('bundle3').length > 3 && !document.getElementById('composer-cancel')`, &done)
			return done
		})
		if err := terminate(t, h); err != nil || !h.await(time.Minute) {
			t.Errorf("web: the host did not stop: %v", err)
		}
		reqs := drive.requests()
		if off := offLoopback(reqs); len(off) > 0 {
			t.Errorf("web: the page fetched %d asset(s) from off the loopback host:\n%s", len(off), strings.Join(off, "\n"))
		}
		if !loadedFrom(reqs, origin) {
			t.Errorf("web: the page's resource log holds no document from %s: the asset check saw no page", origin)
		}
		if t.Failed() {
			t.Logf("page resource log:\n%s", requestLines(reqs))
		}

		if r := dshIn(t, s, 10*time.Minute, env, "headless", prompt); r.code != 0 {
			t.Errorf("headless: exit %d:\n%s", r.code, r.stderr)
		}

		ctx := s.Context()
		c, err := sdk.Start(ctx, sdk.Options{Bin: s.Bin, Home: s.Home, Dir: s.Workspace, Env: env[1:]})
		if err != nil {
			t.Fatalf("sdk: %v", err)
		}
		sess, err := c.Create(ctx, sdk.CreateOptions{Cwd: s.Workspace})
		if err == nil {
			_, err = sess.Run(ctx, sdk.Input{Text: prompt})
		}
		if err != nil {
			t.Errorf("sdk: the prompt failed: %v", err)
		}
		if err := c.Close(ctx); err != nil {
			t.Errorf("sdk: close: %v", err)
		}

		data, err := os.ReadFile(log)
		if err != nil || len(strings.TrimSpace(string(data))) == 0 {
			t.Fatalf("the proxy logged nothing (%v): the profiles did not route through it", err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			host, ok := egressHost(line)
			switch {
			case !ok:
				t.Errorf("the proxy log holds a line naming no host, counted as egress: %q", line)
			case !egressAllowed(host, model):
				t.Errorf("the proxy log holds a request to %s, not one of the model route's hosts %v: %s", host, model, line)
			}
		}
		if t.Failed() {
			t.Logf("proxy log:\n%s", data)
		}
	})
}

// httpMethods are the request methods a proxy log line may lead with.
var httpMethods = map[string]bool{
	"CONNECT": true, "GET": true, "HEAD": true, "POST": true, "PUT": true,
	"PATCH": true, "DELETE": true, "OPTIONS": true, "TRACE": true,
}

// egressHost is the host a recording proxy's log line names: the line is a
// host, host:port or URL, or a request line "<METHOD> <host-or-URL> ..." (a
// CONNECT target, say). The host is lower case without a trailing dot. A line
// in no such form names no host (false), so the caller counts it as egress
// rather than letting an unread line pass.
func egressHost(line string) (string, bool) {
	f := strings.Fields(line)
	var target string
	switch {
	case len(f) == 1 && !httpMethods[strings.ToUpper(f[0])]:
		target = f[0]
	case len(f) >= 2 && httpMethods[strings.ToUpper(f[0])]:
		target = f[1]
	default:
		return "", false
	}
	var host string
	if strings.Contains(target, "://") {
		u, err := neturl.Parse(target)
		if err != nil {
			return "", false
		}
		host = u.Hostname()
	} else {
		if strings.ContainsAny(target, "/@?#") {
			return "", false
		}
		host = target
		if h, port, err := net.SplitHostPort(target); err == nil {
			if port == "" {
				return "", false
			}
			host = h
		} else if strings.Count(target, ":") == 1 {
			return "", false
		}
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
		if strings.Contains(host, ":") && net.ParseIP(host) == nil {
			return "", false
		}
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "" || strings.ContainsAny(host, "/@?#[] ") {
		return "", false
	}
	return host, true
}

// egressAllowed reports whether host is one of allowed: equal to an entry, or
// a strict subdomain of a "*.domain" entry. Matching is exact on labels, never
// by substring or prefix.
func egressAllowed(host string, allowed []string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, a := range allowed {
		a = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(a)), ".")
		if suffix, ok := strings.CutPrefix(a, "*."); ok {
			if suffix != "" && strings.HasSuffix(host, "."+suffix) {
				return true
			}
			continue
		}
		if a != "" && host == a {
			return true
		}
	}
	return false
}

// localSchemes are URL schemes whose resources the page makes itself, with no
// network fetch.
var localSchemes = map[string]bool{"data": true, "blob": true, "about": true}

// offLoopback lists, as "<METHOD> <URL>", each request of reqs whose URL is not
// on the loopback host: http, https, ws or wss to localhost, 127.0.0.0/8 or
// ::1. A data:, blob: or about: URL is no fetch; any other scheme, or a URL that
// does not parse, is listed.
func offLoopback(reqs []browser.Request) []string {
	var out []string
	for _, r := range reqs {
		u, err := neturl.Parse(r.URL)
		if err == nil && localSchemes[strings.ToLower(u.Scheme)] {
			continue
		}
		if err != nil || !webScheme(u.Scheme) || !loopbackHost(u.Hostname()) {
			out = append(out, r.Method+" "+r.URL)
		}
	}
	return out
}

func webScheme(s string) bool {
	switch strings.ToLower(s) {
	case "http", "https", "ws", "wss":
		return true
	}
	return false
}

// loopbackHost reports whether host is localhost or a loopback IP address.
func loopbackHost(host string) bool {
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// loadedFrom reports whether reqs hold a document fetched from origin that got
// a response, so an empty or unrelated resource log cannot pass the asset check.
func loadedFrom(reqs []browser.Request, origin string) bool {
	for _, r := range reqs {
		if r.Type == "Document" && r.Status != 0 && strings.HasPrefix(r.URL, strings.TrimSuffix(origin, "/")+"/") {
			return true
		}
	}
	return false
}

// requestLines is reqs one per line, for the failure log.
func requestLines(reqs []browser.Request) string {
	var b strings.Builder
	for _, r := range reqs {
		fmt.Fprintf(&b, "%s %s %d %s %s\n", r.Method, r.URL, r.Status, r.Type, r.Failed)
	}
	return b.String()
}

// requests is every page request the normal and private windows recorded so
// far, tab by tab: the page's resource log.
func (c *chromium) requests() []browser.Request {
	var out []browser.Request
	for _, b := range append(append([]*browser.Browser(nil), c.tabs...), c.private) {
		if b != nil {
			out = append(out, b.Evidence().Requests...)
		}
	}
	return out
}

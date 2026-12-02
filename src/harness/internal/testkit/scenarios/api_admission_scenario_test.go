//go:build scenario

package scenarios

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSecondMachineAdmittedOnlyAfterApproval is the DH-E-API-2 scenario
// (docs/harness/areas/api.md; DH-D-API-2, DH-D-API-3; DH-ADR-API-6, DH-ADR-API-9;
// tech-spec sec. 4.5: authored in DH-S-21, run in DH-S-22 step 22.2, TC-22s): a
// browser on another machine is admitted only by the stated path, the owner's
// launch link over TLS, and every forged or foreign request is refused.
//
// Given two machines on one network (E5: this one runs the host; the second runs
// Chromium, which internal/testkit/browser attaches to over DevTools), a
// certificate the second machine trusts for the host's name, a TLS reverse proxy
// that strips a path prefix, and the binary built from this checkout on a fresh
// home,
// When (1) dsh starts bound to the wildcard address; (2) it starts bound to the
// network address without TLS; (3) it starts with TLS, the second machine opens
// the UI without a token in a fresh profile, the owner admits it by printing a
// launch link (launch.open), and the second machine opens that link and walks
// the UI; (4) from that browser the admitted page posts without its form token
// and with a forged one, a page of another origin posts to the host (into a frame
// and as the whole tab) and fetches it, a page served over TLS from another port
// of the host's own name does the same, and the host is requested under a name
// not on the allow-list; (5) the fresh
// profile opens the UI without a token again; (6) the host restarts behind the
// proxy and the second machine opens the UI under the proxy before and after the
// owner admits it,
// Then (1) and (2) fail at start-up naming the cause and nothing listens; (3) the
// tokenless open is refused (401 or 403) with no session cookie, and the
// launch link shows the UI with a Secure session cookie, no token in the address
// bar, a working event stream and form, and no policy violation; (4) every one is
// refused with 403 -- the posts the tab can read as web/forgery, the name as
// auth/host -- although the same-site page's server shows the
// browser sends the session cookie to that name; (5) is refused; the admitted
// page still loads afterwards, so nothing was signed out; (6) the first open
// under the proxy is refused and the owner's link reaches the shell under it.
// Cleanup: the hosts, the proxy, the pages and the browser contexts stop and the
// home is deleted here; removing the certificate from the trust store is the
// runbook's.
//
// Scope: no WebSocket admission is claimed. M3 serves no socket route and the
// listener refuses every upgrade whatever its Origin (listen/admit_test.go), so a
// cross-site socket's refusal would not distinguish admission from that blanket
// refusal; the check belongs with the first real socket endpoint.
//
// Inputs (the E5 inputs DH-E-HOST-2 reads): DSH_SCENARIO_WEB_ARGS
// (host_web_test.go); DSH_SCENARIO_HOST2_LAYER over {tls}, {cert}, {key} and
// {public}, binding DSH_SCENARIO_HOST2_ADDR (whose host the wildcard of step 1
// replaces) and trusting DSH_SCENARIO_HOST2_NAME; DSH_SCENARIO_HOST2_PAIR,
// "cert;key"; DSH_SCENARIO_HOST2_BROWSER, the second machine's DevTools address;
// DSH_SCENARIO_HOST2_PROXY and DSH_SCENARIO_HOST2_PROXY_URL as DH-E-HOST-2 reads
// them. The proxy on this machine already makes this machine an allowed source,
// so the request under a foreign name is sent from here and meets the Host check.
//
//dsh:scenario DH-E-API-2
func TestSecondMachineAdmittedOnlyAfterApproval(t *testing.T) {
	needE5(t)
	layerT := need(t, "DSH_SCENARIO_HOST2_LAYER", "layer over {tls}, {cert}, {key} and {public} binding the network address")
	addr := need(t, "DSH_SCENARIO_HOST2_ADDR", "the network host:port the layer binds")
	name := need(t, "DSH_SCENARIO_HOST2_NAME", "the name the certificate is for, a trusted host")
	pair := needList(t, "DSH_SCENARIO_HOST2_PAIR", "cert;key of the trusted certificate")
	if len(pair) != 2 {
		t.Fatalf("DSH_SCENARIO_HOST2_PAIR is cert;key, got %v", pair)
	}
	drive := newRemoteChromium(t, "DSH_SCENARIO_HOST2_BROWSER")
	notThisMachine(t, drive.remote)
	proxy := need(t, "DSH_SCENARIO_HOST2_PROXY", "command over {upstream} running the prefix-stripping proxy")
	proxyURL := strings.TrimRight(need(t, "DSH_SCENARIO_HOST2_PROXY_URL", "the proxy's URL with the prefix"), "/")
	addrHost, _, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("DSH_SCENARIO_HOST2_ADDR %q is not host:port: %v", addr, err)
	}
	bin := dshBinary(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "home")
	cert, key := filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	copyFile(t, pair[0], cert)
	copyFile(t, pair[1], key)
	layerText := func(tlsOn, public string) string {
		return expand(layerT, map[string]string{"tls": tlsOn, "cert": cert, "key": key, "public": public})
	}
	layer := func(tlsOn, public string) string { return writeLayer(t, layerText(tlsOn, public)) }
	step := func(name, u string) browserState { return drive.step(t, "remote", name, u) }
	refusedStart := func(what, layerFile, cause string) {
		t.Helper()
		r := runDsh(t, time.Minute, []string{"DSH_HOME=" + root}, bin,
			append([]string{"--home", root, "--layer", layerFile}, needList(t, webArgsEnv, "arguments starting a listening host")...)...)
		if r.code == 0 || !strings.Contains(strings.ToLower(r.stdout+r.stderr), cause) {
			t.Errorf("%s exited %d without naming %q:\n%s%s", what, r.code, cause, r.stdout, r.stderr)
		}
		if c, err := net.DialTimeout("tcp", addr, 3*time.Second); err == nil {
			c.Close()
			t.Fatalf("%s: %s accepts connections after the refused start; layer:\n%s", what, addr, layerFile)
		}
	}

	// (1) The wildcard address does not start; (2) nor does a network bind
	// without TLS or the explicit flag.
	on := layerText("on", "")
	if !strings.Contains(on, addrHost) {
		t.Fatalf("DSH_SCENARIO_HOST2_LAYER does not bind %s; the wildcard of step 1 replaces it:\n%s", addrHost, on)
	}
	wildcard := "0.0.0.0"
	if ip := net.ParseIP(addrHost); ip != nil && ip.To4() == nil {
		wildcard = "::"
	}
	refusedStart("(1) a wildcard bind", writeLayer(t, strings.ReplaceAll(on, addrHost, wildcard)), "unspecified")
	refusedStart("(2) a plain network bind", layer("off", ""), "allowinsecureremote")

	// (3) Over TLS the second machine is refused until the owner admits it.
	h := startWebHost(t, bin, root, nil, layer("on", ""))
	if !strings.HasPrefix(h.link, "https://") {
		t.Fatalf("(3) the TLS host printed %s", h.link)
	}
	origin := h.origin()
	refusedOpen := func(what string, s browserState) {
		t.Helper()
		if s.Status != http.StatusUnauthorized && s.Status != http.StatusForbidden {
			t.Errorf("%s answered %d at %s, want admission's 401 or 403", what, s.Status, s.URL)
		}
		if c, ok := s.sessionCookie(); ok {
			t.Errorf("%s left the session cookie %s in the browser", what, c.Name)
		}
	}
	refusedOpen("(3) the UI without a token in a fresh profile", step("private", origin+"/"))
	mustControl(t, oneRecord(t, root).Socket, "launch.open", map[string]any{"print": true})
	admitted := step("open", h.nextLink(t, h.link))
	if admitted.Status != http.StatusOK || !strings.HasPrefix(admitted.URL, origin+"/") {
		t.Fatalf("(3) the owner's link ended at %s (%d), want the UI under %s", admitted.URL, admitted.Status, origin)
	}
	noTokenShown(t, "(3)", admitted)
	held, ok := admitted.sessionCookie()
	if !ok || !held.Secure {
		t.Fatalf("(3) the session cookie is %+v (present %v), want Secure", held, ok)
	}
	walk := step("walk", origin+"/")
	if err := prefixCoverageError(walk.Responses, origin); err != nil {
		t.Errorf("(3) the admitted UI does not work: %v: %+v", err, walk.Responses)
	}
	if v := drive.violations(); len(v) > 0 {
		t.Errorf("(3) the browser reported policy violations: %q", v)
	}

	// (4) The admitted page's own posts without the form token, or with a forged one.
	var forged []pageProblem
	drive.eval(t, fmt.Sprintf(chromiumForgedPosts, jsString(origin+"/auth/sign-out")), &forged)
	if len(forged) != 2 {
		t.Fatalf("(4) the forged posts resolved to %+v, want two answers", forged)
	}
	for i, what := range []string{"without a form token", "with a forged form token"} {
		if forged[i].Status != http.StatusForbidden || forged[i].Code != "web/forgery" {
			t.Errorf("(4) the same-origin post %s answered %d %q, want 403 web/forgery", what, forged[i].Status, forged[i].Code)
		}
	}

	// A page of another origin (plain HTTP on this machine's address: another
	// site) and a page from another port of the host's own name (TLS with the
	// host's certificate: the same site, so the browser sends the cookie).
	signOut := origin + "/auth/sign-out"
	ln, err := net.Listen("tcp", net.JoinHostPort(addrHost, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closing(ln))
	cross := serveOtherOrigin(t, ln, "http://"+ln.Addr().String(), crossPage{action: signOut, fetch: origin + "/"})
	hostName := mustParseURL(t, origin).Hostname()
	pairTLS, err := tls.LoadX509KeyPair(cert, key)
	if err != nil {
		t.Fatalf("loading DSH_SCENARIO_HOST2_PAIR: %v", err)
	}
	ln, err = net.Listen("tcp", net.JoinHostPort(addrHost, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closing(ln))
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	sameSite := serveOtherOrigin(t, tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{pairTLS}}),
		"https://"+net.JoinHostPort(hostName, port),
		crossPage{action: signOut, fetch: origin + "/"})
	for _, p := range []struct {
		what string
		page *otherOrigin
	}{{"the other origin's page", cross}, {"the same-site page", sameSite}} {
		visit := step("visit", p.page.url+"/")
		var toHost []browserResponse
		for _, r := range visit.Responses {
			if strings.HasPrefix(r.URL, origin+"/") {
				toHost = append(toHost, r)
			}
		}
		// A cross-site frame may run in a process of its own whose requests the
		// tab's log does not hold; /top below shows the form post's refusal.
		if len(toHost) == 0 {
			t.Errorf("(4) %s never reached the host: %+v", p.what, visit.Responses)
		}
		for _, r := range toHost {
			if r.Status != http.StatusForbidden {
				t.Errorf("(4) %s: %s %s answered %d, want 403", p.what, r.Method, r.URL, r.Status)
			}
		}
		if p.page == sameSite {
			if !p.page.received(held) {
				t.Errorf("(4) the same-site page's server never received the session cookie %s; the post's refusal proves nothing about the cookie", held.Name)
			}
		}
		step("visit", p.page.url+"/top")
		var shown struct {
			URL  string `json:"url"`
			Code string `json:"code"`
		}
		drive.eval(t, chromiumShownProblem, &shown)
		if !strings.HasPrefix(shown.URL, origin+"/") || shown.Code != "web/forgery" {
			t.Errorf("(4) %s posted as the whole tab shows %q at %s, want the host's web/forgery refusal", p.what, shown.Code, shown.URL)
		}
	}
	if status, reason := foreignName(t, addr, name, origin); status != http.StatusForbidden || reason != "auth/host" {
		t.Errorf("(4) the host under a name not on the allow-list answered %d %q, want 403 auth/host", status, reason)
	}

	// (5) A fresh profile without a token is still refused, and the admitted
	// browser is still signed in: nothing above changed the host.
	refusedOpen("(5) the UI without a token in the fresh profile", step("reload-private", ""))
	if s := step("open", origin+"/"); s.Status != http.StatusOK {
		t.Errorf("(5) the admitted browser answered %d after the refused requests, want the UI", s.Status)
	} else if _, ok := s.sessionCookie(); !ok {
		t.Errorf("(5) the admitted browser lost its session cookie to the refused requests")
	}
	stopHost(t, h.dshHost)

	// (6) Behind the trusted TLS proxy: refused under the prefix until the owner
	// admits the browser, then the shell under the prefix.
	h = startWebHost(t, bin, root, nil, layer("on", proxyURL))
	proxyLine := expand(proxy, map[string]string{"upstream": "https://" + addr})
	proxied := startShellTree(t, proxyLine)
	if !strings.HasPrefix(h.link, proxyURL+"/") {
		t.Fatalf("(6) the host printed %s, want a link under %s", h.link, proxyURL)
	}
	awaitListening(t, proxyURL, proxyLine, proxied)
	refusedOpen("(6) the UI under the proxy without a token in a fresh profile", step("private", proxyURL+"/"))
	mustControl(t, oneRecord(t, root).Socket, "launch.open", map[string]any{"print": true})
	s := step("private", h.nextLink(t, h.link))
	if s.Status != http.StatusOK || !strings.HasPrefix(s.URL, proxyURL+"/") {
		t.Errorf("(6) the owner's link under the proxy ended at %s (%d), want the shell under %s", s.URL, s.Status, proxyURL)
	} else if c, ok := s.sessionCookie(); !ok || !c.Secure {
		t.Errorf("(6) the session cookie under the proxy is %+v (present %v), want Secure", c, ok)
	}
	noTokenShown(t, "(6)", s)
	stopHost(t, h.dshHost)
}

// pageProblem is a refusal as a page's script reads it: the status and the
// Problem code.
type pageProblem struct {
	Status int    `json:"status"`
	Code   string `json:"code"`
}

// chromiumForgedPosts posts to %s from the page, same-origin, once without a form
// token and once with a forged one, and resolves to the two pageProblems.
const chromiumForgedPosts = `Promise.all([{}, { 'X-DSH-Token': 'forged' }].map((extra) =>
  fetch(%[1]s, { method: 'POST', headers: Object.assign({ 'Content-Type': 'application/x-www-form-urlencoded',
    'Accept': 'application/json' }, extra), body: extra['X-DSH-Token'] ? '_token=forged' : '' })
  .then(async (r) => { let code = ''; try { code = (await r.json()).code || ''; } catch (e) {} return { status: r.status, code }; })))`

// chromiumShownProblem is the tab's URL and the code of the refusal it shows
// (web's problem page carries it as data-code).
const chromiumShownProblem = `({ url: location.href, code: (document.querySelector('[data-code]') || { dataset: {} }).dataset.code || '' })`

// received reports whether the page's server was sent c.
func (o *otherOrigin) received(c browserCookie) bool {
	for _, h := range o.cookies() {
		for _, kv := range strings.Split(h, ";") {
			if strings.TrimSpace(kv) == c.Name+"="+c.Value {
				return true
			}
		}
	}
	return false
}

// foreignName requests origin's root at addr over TLS for serverName with a Host
// header no allow-list holds, and returns the status and the Problem's reason.
// The certificate is not verified: the Host check is what is asked.
func foreignName(t *testing.T, addr, serverName, origin string) (int, string) {
	t.Helper()
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: serverName, InsecureSkipVerify: true},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
		},
	}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, origin+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "dsh-not-allowed.invalid"
	req.Header.Set("Accept", "application/json")
	resp, err := (&http.Client{Transport: tr, Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("(4) requesting %s as %s: %v", addr, req.Host, err)
	}
	defer resp.Body.Close()
	var p struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&p)
	return resp.StatusCode, p.Reason
}

// mustParseURL is u parsed, failing the scenario when it does not parse.
func mustParseURL(t *testing.T, u string) *url.URL {
	t.Helper()
	p, err := url.Parse(u)
	if err != nil {
		t.Fatalf("parsing %s: %v", u, err)
	}
	return p
}

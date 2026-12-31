//go:build scenario

package scenarios

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// TestWebTranslationSendsOnlyWhenChosen: web translation sends nothing until
// chosen, sends one paragraph when chosen, and stops at the off-switch
// (areas/x-recommendations-misc.md DH-E-XMISC-2; DH-D-XMISC-2, DH-D-XMISC-6).
// Authored in Stage 10.2, executed in Stage 11.6 (58.17).
//
// Given the built dsh, a fresh home, profile web on the signed-in Claude Code
// route, the real Bing and Google endpoints (service:web-translation-endpoints)
// reached through a TLS-intercepting recording proxy (service:tls-proxy) set
// in the proxy variables egress reads, its authority in egress.Config.ExtraCACerts,
// and every setting at its default,
// When (1) two turns run and their reasoning is drawn; (2) the
// reasoning-translation bundle is turned on and a block is translated; (3) the
// translation sender is turned on with provider bing and a block translated;
// (4) the off-switch is set and an untranslated block translated; (5) it is
// cleared, provider google chosen and another block translated,
// Then (1) and (2) the proxy saw no request to either translation host; (3) one
// POST per paragraph to Bing whose body holds that paragraph only, and the
// block shows the translation; (4) no request, and the toolbar names
// sharing/off; (5) requests go to Google only.
//
// Preflight (TEC-3): per provider, one one-word translation through the proxy,
// answered and recorded. No probe recorded is "preflight: service:tls-proxy:
// ..."; a provider that refuses, rate-limits or is unreachable is unavailable
// and its step is "dropped (environment unavailable: <provider>)" (D-M5-5),
// never passed, while the other provider still runs; neither answering drops
// the scenario. Cleanup: the sender setting lives only in the test's layer
// files, removed with the test; scenario.Run deletes the home; on failure the
// session export and the proxy record are kept (keepDir).
//
// Inputs: DSH_SCENARIO_CLAUDE_CODE_MODEL; DSH_SCENARIO_XMISC2_PROXY, a command
// over {log} starting the recording proxy that writes JSON lines;
// DSH_SCENARIO_XMISC2_PROXY_URL; DSH_SCENARIO_XMISC2_PROXY_CA, its authority's
// PEM file; DSH_SCENARIO_XMISC2_BING and DSH_SCENARIO_XMISC2_GOOGLE, the
// endpoints; DSH_SCENARIO_XMISC2_LAYER, a web layer over {route}, {model},
// {workspace} and {ca}; DSH_SCENARIO_XMISC2_BUNDLE, a layer turning on
// reasoning-translation with no provider chosen; DSH_SCENARIO_XMISC2_SENDER, a
// layer over {provider}, {endpoint}, {bing} and {google} turning on translate.web
// with both endpoints, the translation sender to {endpoint} and translate.view
// on {provider}; DSH_SCENARIO_XMISC2_PROMPT, a prompt answered with reasoning.
//
//dsh:scenario DH-E-XMISC-2
func TestWebTranslationSendsOnlyWhenChosen(t *testing.T) {
	scenario.Run(t, "DH-E-XMISC-2", scenario.Needs{
		Bin: true, Deadline: 45 * time.Minute,
		Env: []string{"DSH_SCENARIO_CLAUDE_CODE_MODEL", "DSH_SCENARIO_XMISC2_PROXY", "DSH_SCENARIO_XMISC2_PROXY_URL", "DSH_SCENARIO_XMISC2_PROXY_CA",
			"DSH_SCENARIO_XMISC2_BING", "DSH_SCENARIO_XMISC2_GOOGLE", "DSH_SCENARIO_XMISC2_LAYER", "DSH_SCENARIO_XMISC2_BUNDLE",
			"DSH_SCENARIO_XMISC2_SENDER", "DSH_SCENARIO_XMISC2_PROMPT"},
	}, func(s *scenario.S) {
		log := filepath.Join(t.TempDir(), "proxy.log")
		proxy := need(t, "DSH_SCENARIO_XMISC2_PROXY_URL", "the proxy's address")
		ca := need(t, "DSH_SCENARIO_XMISC2_PROXY_CA", "the proxy authority's PEM file")
		xmiscProxyStart(t, "DSH_SCENARIO_XMISC2_PROXY", proxy, log)
		capture := newXmiscCapture(log)
		endpoints := map[string]string{
			"bing":   need(t, "DSH_SCENARIO_XMISC2_BING", "the Bing endpoint"),
			"google": need(t, "DSH_SCENARIO_XMISC2_GOOGLE", "the Google endpoint"),
		}
		available := xmisc2Preflight(t, proxy, ca, capture, endpoints)
		model := claudeCodeRoute.model(t)
		vars := map[string]string{"route": claudeCodeRoute.ID, "model": model, "workspace": s.Workspace, "ca": ca, "bing": endpoints["bing"], "google": endpoints["google"]}
		base := writeLayer(t, layerInput(t, "DSH_SCENARIO_XMISC2_LAYER", "a web layer on the route trusting the proxy's authority", vars))
		bundle := writeLayer(t, layerInput(t, "DSH_SCENARIO_XMISC2_BUNDLE", "a layer turning on reasoning-translation with no provider", vars))
		sender := func(p string) string {
			v := map[string]string{"provider": p, "endpoint": endpoints[p]}
			for k, x := range vars {
				v[k] = x
			}
			return writeLayer(t, layerInput(t, "DSH_SCENARIO_XMISC2_SENDER", "a layer turning on the translation sender for {provider}", v))
		}
		prompt := need(t, "DSH_SCENARIO_XMISC2_PROMPT", "a prompt answered with reasoning")
		// The route's own client trusts the proxy's authority too.
		env := []string{"HTTPS_PROXY=" + proxy, "HTTP_PROXY=" + proxy, "NO_PROXY=127.0.0.1,localhost", "NODE_EXTRA_CA_CERTS=" + ca}
		e := &extHost{t: t, s: s, route: claudeCodeRoute.ID, model: model}
		start := func(extra []string, layers ...string) {
			if e.h != nil {
				_ = terminate(t, e.h)
				e.h.await(time.Minute)
			}
			e.h, e.c = xmiscRestart(t, s, append(append([]string{}, env...), extra...), layers...)
		}
		sent := func(since int) map[string][]proxyRequest {
			out := map[string][]proxyRequest{}
			for _, q := range capture.since(t, since) {
				for p, ep := range endpoints {
					if sameHost(q.URL, ep) {
						out[p] = append(out[p], q)
					}
				}
			}
			return out
		}
		mark := func() int { return capture.mark(t) }

		// (1)
		start(nil, base)
		e.session = e.open()
		xmiscCleanup(t, s, e.session, log)
		m := mark()
		xmiscTurn(e, prompt)
		xmiscTurn(e, prompt)
		if got := sent(m); len(got) != 0 {
			t.Errorf("(1) the proxy saw translation requests with the bundle off: %v", got)
		}

		// (2)
		start(nil, base, bundle)
		m = mark()
		if d := xmiscBlock(e, http.MethodPost, xmiscTurn(e, prompt), "translation"); d.State != "none" {
			t.Errorf("(2) with no provider chosen the block drew %+v, want none", d)
		}
		if got := sent(m); len(got) != 0 {
			t.Errorf("(2) the proxy saw translation requests with no provider chosen: %v", got)
		}

		// (3) and (5)
		step := func(name, p string) {
			if !available[p] {
				t.Logf("(%s) dropped (environment unavailable: %s)", name, p)
				return
			}
			start(nil, base, bundle, sender(p))
			m := mark()
			at := xmiscTurn(e, prompt)
			if d := xmiscBlock(e, http.MethodPost, at, "translation"); d.State != "translated" {
				t.Errorf("(%s) the block drew %+v, want translated by %s", name, d, p)
			}
			reqs := xmiscRequests(t, storedHistory(t, s, s.Home, e.session), at)
			got := sent(m)
			for o, qs := range got {
				if o != p {
					t.Errorf("(%s) the proxy saw %d requests to %s with %s chosen", name, len(qs), o, p)
				}
			}
			if len(got[p]) != len(reqs) || len(reqs) == 0 {
				t.Errorf("(%s) the proxy saw %d requests to %s for %d translation/request events, want one each", name, len(got[p]), p, len(reqs))
			}
			// Each POST matches one translation/request of its own, so a
			// paragraph sent twice cannot stand in for one never sent.
			matched := make([]bool, len(reqs))
			for _, q := range got[p] {
				body, ok := xmisc2Text(p, q.Body)
				i := -1
				for j, r := range reqs {
					if !matched[j] && ok && r.Text == body {
						i = j
						break
					}
				}
				if q.Method != http.MethodPost || i < 0 || !strings.Contains(at.text, strings.TrimSpace(body)) {
					t.Errorf("(%s) %s %s carries %q, want a POST of one paragraph of the block not sent before", name, q.Method, q.URL, q.Body)
					continue
				}
				matched[i] = true
			}
			for j, r := range reqs {
				if !matched[j] {
					t.Errorf("(%s) translation/request %d (%q) has no POST of its own to %s", name, r.seq, r.Text, p)
				}
			}
		}
		step("3", "bing")

		// (4)
		start([]string{"DSH_SHARING_OFF=1"}, base, bundle, sender("bing"))
		m = mark()
		if d := xmiscBlock(e, http.MethodPost, xmiscTurn(e, prompt), "translation"); d.State != "unavailable" || !strings.Contains(d.HTML, "sharing/off") {
			t.Errorf("(4) with the off-switch set the block drew %+v, want unavailable naming sharing/off", d.State)
		}
		if got := sent(m); len(got) != 0 {
			t.Errorf("(4) the proxy saw translation requests with the off-switch set: %v", got)
		}

		step("5", "google")
		t.Logf("evidence: session %s, providers available %v, proxy record %s", e.session, available, log)
	})
}

// xmisc2Preflight is TEC-3's preflight: per provider one one-word translation
// through the proxy, trusted by its authority. A provider is available when
// it answered with a translation in its own reply shape and the proxy recorded
// exactly that POST (method, host, path and body). It returns which providers
// are available. The probes are sent once each, after xmiscProxyStart saw the
// proxy accept a connection; the record is then read once every answered probe
// is in it (any probe, when none answered) or xmiscProxyCapture has passed,
// and has settled.
//
// The proxy is broken ("preflight: service:tls-proxy: ...") when it recorded
// no probe at all, or when a provider answered but its probe is not in the
// record. A provider whose probe failed (unreachable, refused, rate-limited or
// a reply that is not a translation) while the proxy recorded some probe is
// an unavailable endpoint, and its step is dropped.
func xmisc2Preflight(t *testing.T, proxy, ca string, capture *xmiscCapture, endpoints map[string]string) map[string]bool {
	t.Helper()
	pem, err := os.ReadFile(ca)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(pem) {
		scenario.Cause(t, fmt.Sprintf("preflight: service:tls-proxy: the authority %s does not read as PEM (%v)", ca, err))
		t.Fatal("preflight: service:tls-proxy failed")
	}
	pu, err := url.Parse(proxy)
	if err != nil {
		t.Fatalf("the proxy's address: %v", err)
	}
	c := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(pu), TLSClientConfig: &tls.Config{RootCAs: roots}}}
	defer c.CloseIdleConnections()
	failed := map[string]string{}
	probes := map[string]proxyRequest{}
	for p, ep := range endpoints {
		u, ctype, body := xmisc2Probe(p, ep)
		probes[p] = proxyRequest{Method: http.MethodPost, URL: u, Body: body}
		resp, err := c.Post(u, ctype, strings.NewReader(body))
		if err != nil {
			failed[p] = err.Error()
			continue
		}
		reply, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			failed[p] = fmt.Sprintf("%d: %s", resp.StatusCode, reply)
			continue
		}
		if err := xmisc2Reply(p, reply); err != nil {
			failed[p] = fmt.Sprintf("%v: %s", err, reply)
		}
	}
	// The proxy may write its record after it answered: wait, bounded, for
	// every answered probe (or any probe, when none answered) to be recorded,
	// then for the record to settle. No probe is ever sent again.
	var recorded map[string]int
	count := func(reqs []proxyRequest) bool {
		recorded = map[string]int{}
		for _, q := range reqs {
			for p, probe := range probes {
				if xmisc2SameRequest(q, probe) {
					recorded[p]++
				}
			}
		}
		if len(failed) == len(endpoints) {
			return len(recorded) > 0
		}
		for p := range endpoints {
			if _, bad := failed[p]; !bad && recorded[p] == 0 {
				return false
			}
		}
		return true
	}
	if !xmiscPoll(xmiscProxyCapture, func() bool {
		reqs, _, _, err := xmiscProxyLog(capture.path)
		if err != nil {
			scenario.Cause(t, fmt.Sprintf("preflight: service:tls-proxy: its record %s does not read: %v", capture.path, err))
			t.Fatal("preflight: service:tls-proxy failed")
		}
		return count(reqs)
	}) {
		t.Logf("not every answered probe was recorded within %s; judging the record as it is", xmiscProxyCapture)
	}
	count(capture.settled(t))
	if len(recorded) == 0 {
		scenario.Cause(t, fmt.Sprintf("preflight: service:tls-proxy: no probe was recorded (failures: %v)", failed))
		t.Fatal("preflight: service:tls-proxy failed")
	}
	available := map[string]bool{}
	for p := range endpoints {
		why, bad := failed[p]
		switch {
		case !bad && recorded[p] != 1:
			scenario.Cause(t, fmt.Sprintf("preflight: service:tls-proxy: %s answered but the proxy recorded its probe %d times, want once", p, recorded[p]))
			t.Fatal("preflight: service:tls-proxy failed")
		case bad:
			t.Logf("provider %s unavailable: %s (probe recorded %d times); its step is dropped (environment unavailable: %s)", p, why, recorded[p], p)
		default:
			available[p] = true
		}
	}
	if !available["bing"] && !available["google"] {
		scenario.Cause(t, "dropped (environment unavailable: service:web-translation-endpoints)")
		t.Fatal("neither translation endpoint answered through the proxy")
	}
	return available
}

// xmisc2Reply checks that reply is provider p's translation reply holding a
// translation: Bing's [{"translations":[{"text":...,"to":"de"}]}], Google's
// [[["segment",...],...],...].
func xmisc2Reply(p string, reply []byte) error {
	if p == "bing" {
		var v []struct {
			Translations []struct {
				Text string `json:"text"`
				To   string `json:"to"`
			} `json:"translations"`
		}
		if err := json.Unmarshal(reply, &v); err != nil {
			return fmt.Errorf("bing reply: %w", err)
		}
		if len(v) != 1 || len(v[0].Translations) == 0 || strings.TrimSpace(v[0].Translations[0].Text) == "" || v[0].Translations[0].To != "de" {
			return errors.New("bing reply holds no translation to de")
		}
		return nil
	}
	var v []json.RawMessage
	var segs [][]json.RawMessage
	if err := json.Unmarshal(reply, &v); err != nil || len(v) == 0 || json.Unmarshal(v[0], &segs) != nil || len(segs) == 0 || len(segs[0]) == 0 {
		return errors.New("google reply is not a list of segments")
	}
	var text string
	if json.Unmarshal(segs[0][0], &text) != nil || strings.TrimSpace(text) == "" {
		return errors.New("google reply holds no translation")
	}
	return nil
}

// xmisc2SameRequest reports whether the proxy recorded q as probe: the same
// method, host, path and body.
func xmisc2SameRequest(q, probe proxyRequest) bool {
	x, err1 := url.Parse(q.URL)
	y, lastErr := url.Parse(probe.URL)
	return err1 == nil && lastErr == nil && q.Method == probe.Method && sameHost(q.URL, probe.URL) &&
		strings.TrimSuffix(x.Path, "/") == strings.TrimSuffix(y.Path, "/") && q.Body == probe.Body
}

// xmisc2Probe is one one-word translation to provider p at ep, in the shape
// x/translate/web sends.
func xmisc2Probe(p, ep string) (u, ctype, body string) {
	q := url.Values{}
	if p == "bing" {
		q.Set("api-version", "3.0")
		q.Set("to", "de")
		data, _ := json.Marshal([]map[string]string{{"Text": "hello"}})
		return withQuery(ep, q), "application/json", string(data)
	}
	q.Set("client", "gtx")
	q.Set("sl", "auto")
	q.Set("tl", "de")
	q.Set("dt", "t")
	return withQuery(ep, q), "application/x-www-form-urlencoded", url.Values{"q": {"hello"}}.Encode()
}

// xmisc2Text is the one text a request body to provider p carries, ok false
// for any other body: Bing's must be [{"Text": ...}] with no other field and
// nothing after it; Google's a form with one q and nothing else.
func xmisc2Text(p, body string) (string, bool) {
	if p == "bing" {
		var v []map[string]json.RawMessage
		dec := json.NewDecoder(strings.NewReader(body))
		if dec.Decode(&v) != nil || len(v) != 1 || len(v[0]) != 1 {
			return "", false
		}
		if _, err := dec.Token(); !errors.Is(err, io.EOF) {
			return "", false
		}
		var text string
		raw, ok := v[0]["Text"]
		if !ok || json.Unmarshal(raw, &text) != nil {
			return "", false
		}
		return text, true
	}
	f, err := url.ParseQuery(body)
	if err != nil || len(f) != 1 || len(f["q"]) != 1 {
		return "", false
	}
	return f["q"][0], true
}

// withQuery is ep with q added to its query.
func withQuery(ep string, q url.Values) string {
	u, err := url.Parse(ep)
	if err != nil {
		return ep
	}
	have := u.Query()
	for k, v := range q {
		have[k] = v
	}
	u.RawQuery = have.Encode()
	return u.String()
}

// sameHost reports whether a and b name one host.
func sameHost(a, b string) bool {
	x, err1 := url.Parse(a)
	y, lastErr := url.Parse(b)
	return err1 == nil && lastErr == nil && x.Hostname() != "" && strings.EqualFold(x.Hostname(), y.Hostname())
}

// The recording proxy's bounds: how long it may take to accept a connection
// after it is started, to record what it forwarded, and how long its record
// must stay unchanged to count as settled.
const (
	xmiscProxyReady   = 2 * time.Minute
	xmiscProxyCapture = 2 * time.Minute
	xmiscProxyQuiet   = 2 * time.Second
)

// xmiscProxyStart starts the recording proxy, the command input over {log},
// and waits, bounded, until its address proxy accepts a TCP connection. The
// wait sends no request, so it puts nothing in the record. A proxy that never
// accepts is the row's reason "preflight: service:tls-proxy: ...".
func xmiscProxyStart(t *testing.T, input, proxy, log string) {
	t.Helper()
	if err := xmiscProxyUp(t, need(t, input, "the recording proxy"), proxy, log); err != nil {
		scenario.Cause(t, "preflight: service:tls-proxy: "+err.Error())
		t.Fatal("preflight: service:tls-proxy failed")
	}
}

// xmiscProxyUp is xmiscProxyStart of the command itself, returning why the proxy
// is not up.
func xmiscProxyUp(t *testing.T, command, proxy, log string) error {
	t.Helper()
	u, err := url.Parse(proxy)
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("the address %q names no host (%v)", proxy, err)
	}
	addr := u.Host
	if u.Port() == "" {
		port := "80"
		if u.Scheme == "https" {
			port = "443"
		}
		addr = net.JoinHostPort(u.Hostname(), port)
	}
	startShellTree(t, expand(command, map[string]string{"log": log}))
	var lastErr error
	if !xmiscPoll(xmiscProxyReady, func() bool {
		c, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			lastErr = err
			return false
		}
		_ = c.Close()
		return true
	}) {
		return fmt.Errorf("%s did not accept a connection within %s (%v)", addr, xmiscProxyReady, lastErr)
	}
	return nil
}

// xmiscPoll calls done every 200ms until it holds, reporting false when within
// passes first.
func xmiscPoll(within time.Duration, done func() bool) bool {
	deadline := time.After(within)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for !done() {
		select {
		case <-tick.C:
		case <-deadline:
			return done()
		}
	}
	return true
}

// xmiscProxyLog reads the proxy's JSON-lines record up to its last complete
// line: a record not yet created is empty with size -1, and a line still being
// written is left for a later read. size is the record's size and whole
// reports whether it ends at a line's end.
func xmiscProxyLog(path string) (reqs []proxyRequest, size int64, whole bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, -1, true, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	size, whole = int64(len(data)), len(data) == 0 || data[len(data)-1] == '\n'
	if i := strings.LastIndexByte(string(data), '\n'); i >= 0 {
		data = data[:i]
	} else {
		data = nil
	}
	for _, l := range strings.Split(string(data), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		var q proxyRequest
		if err := json.Unmarshal([]byte(l), &q); err != nil {
			return nil, size, whole, fmt.Errorf("a line of %s is not a request: %w", path, err)
		}
		reqs = append(reqs, q)
	}
	return reqs, size, whole, nil
}

// xmiscCapture is the proxy's record read under a guard: it may be missing
// only until a settled read has found it (the proxy's startup); after that
// every read must find it holding at least the bytes and the requests of the
// last settled read, those requests unchanged, so a lost, truncated or
// rewritten record fails rather than reading as an empty interval.
type xmiscCapture struct {
	path string
	size int64 // -1 until a settled read found the record
	reqs []proxyRequest
}

func newXmiscCapture(path string) *xmiscCapture { return &xmiscCapture{path: path, size: -1} }

// check is how a read of size bytes holding reqs breaks the guard.
func (c *xmiscCapture) check(reqs []proxyRequest, size int64) error {
	switch {
	case c.size < 0:
		return nil
	case size < 0:
		return fmt.Errorf("went missing after a read found %d bytes (%d requests)", c.size, len(c.reqs))
	case size < c.size || len(reqs) < len(c.reqs):
		return fmt.Errorf("shrank from %d bytes (%d requests) to %d bytes (%d requests)", c.size, len(c.reqs), size, len(reqs))
	}
	for i, q := range c.reqs {
		if r := reqs[i]; !r.At.Equal(q.At) || r.Method != q.Method || r.URL != q.URL || r.Body != q.Body {
			return fmt.Errorf("request %d was rewritten after it was read", i)
		}
	}
	return nil
}

// settled reads the record once it has stayed the same size, ending at a
// line's end, for xmiscProxyQuiet, so a request the proxy is still writing is
// read whole rather than cut or missed. It fails t when the record does not
// settle within xmiscProxyCapture, does not read or breaks the guard.
func (c *xmiscCapture) settled(t *testing.T) []proxyRequest {
	t.Helper()
	last, since := int64(-2), time.Now()
	var reqs []proxyRequest
	if !xmiscPoll(xmiscProxyCapture, func() bool {
		got, size, whole, err := xmiscProxyLog(c.path)
		if err == nil {
			err = c.check(got, size)
		}
		if err != nil {
			t.Fatalf("the proxy's record %s: %v", c.path, err)
		}
		if size != last || !whole {
			last, since = size, time.Now()
			return false
		}
		reqs = got
		return time.Since(since) >= xmiscProxyQuiet
	}) {
		t.Fatalf("the proxy's record %s did not settle within %s", c.path, xmiscProxyCapture)
	}
	c.size, c.reqs = last, reqs
	return reqs
}

// mark is the number of requests in the settled record, which must exist.
func (c *xmiscCapture) mark(t *testing.T) int {
	t.Helper()
	n := len(c.settled(t))
	if c.size < 0 {
		t.Fatalf("the proxy's record %s does not exist at a mark", c.path)
	}
	return n
}

// since is the settled record's requests after mark m.
func (c *xmiscCapture) since(t *testing.T, m int) []proxyRequest {
	t.Helper()
	reqs := c.settled(t)
	if len(reqs) < m {
		t.Fatalf("the proxy's record %s holds %d requests, fewer than its mark %d", c.path, len(reqs), m)
	}
	return reqs[m:]
}

// The proxy's record is read up to its last complete line: a missing record
// is empty and a line still being written is left for later.
func TestXmiscProxyLogReadsCompleteLines(t *testing.T) {
	log := filepath.Join(t.TempDir(), "proxy.log")
	if reqs, size, whole, err := xmiscProxyLog(log); err != nil || len(reqs) != 0 || size != -1 || !whole {
		t.Fatalf("missing record: %v, %d, %v, %v", reqs, size, whole, err)
	}
	line := `{"method":"POST","url":"https://a.example/t","body":"x"}`
	if err := os.WriteFile(log, []byte(line+"\n"+`{"method":"PO`), 0o600); err != nil {
		t.Fatal(err)
	}
	if reqs, _, whole, err := xmiscProxyLog(log); err != nil || len(reqs) != 1 || whole || reqs[0].Body != "x" {
		t.Fatalf("partial last line: %+v, %v, %v", reqs, whole, err)
	}
	if err := os.WriteFile(log, []byte("not json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := xmiscProxyLog(log); err == nil {
		t.Fatal("a complete line that is not a request read without error")
	}
}

// The guarded record may be missing only before a settled read found it;
// after that, loss, truncation or a rewritten request is an error, and growth
// is not.
func TestXmiscCaptureFailsOnLossOrShrink(t *testing.T) {
	q := func(body string) proxyRequest {
		return proxyRequest{Method: "POST", URL: "https://a.example/t", Body: body}
	}
	c := newXmiscCapture("proxy.log")
	if err := c.check(nil, -1); err != nil {
		t.Fatalf("missing at startup: %v", err)
	}
	c.size, c.reqs = 40, []proxyRequest{q("a"), q("b")}
	for name, tc := range map[string]struct {
		reqs []proxyRequest
		size int64
	}{
		"missing":   {nil, -1},
		"truncated": {[]proxyRequest{q("a")}, 20},
		"emptied":   {nil, 0},
		"rewritten": {[]proxyRequest{q("a"), q("c")}, 40},
	} {
		if err := c.check(tc.reqs, tc.size); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if err := c.check([]proxyRequest{q("a"), q("b"), q("c")}, 60); err != nil {
		t.Errorf("grown: %v", err)
	}
}

//go:build scenario

package scenarios

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// The TEC-3 services of the M5 sender scenarios (DH-E-HOST-3, DH-E-HOST-12,
// DH-E-UISET-2; docs/stories/harness-DSH-M5/architecture.md TEC-3), as their
// rows name them.
const (
	svcTLSProxy  = "tls-proxy"
	svcCollector = "recording-collector"
	svcChromium  = "chromium"
)

// sharingOffEnv is the off-switch variable (host/sharing.EnvOff), named here so
// the scenario files import nothing past the standard library.
const sharingOffEnv = "DSH_SHARING_OFF"

// m5Input is the run-time input name of the TEC-3 service svc. An input the run
// lacks is an environment the operator could not obtain: the row reads
// "dropped (environment unavailable: svc)" with the preflight record (D-M5-5),
// and the scenario fails, never skips.
func m5Input(t *testing.T, svc, name, what string) string {
	t.Helper()
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		m5End(t, "dropped (environment unavailable: "+svc+")", fmt.Sprintf("%s is not set: %s", name, what))
	}
	return v
}

// m5Preflight fails the scenario as "fail (preflight: svc)" when err, the
// preflight of an obtained service, is not nil.
func m5Preflight(t *testing.T, svc string, err error) {
	t.Helper()
	if err != nil {
		m5End(t, "fail (preflight: "+svc+")", err.Error())
	}
}

// m5End records row with its preflight record as the row's reason and ends the scenario.
func m5End(t *testing.T, row, record string) {
	t.Helper()
	reason := row + "; preflight record: " + record
	scenario.Cause(t, reason)
	t.Fatal(reason)
}

// m5Chromium is the chromium preflight (browser.Require's checks, recorded as
// the row's preflight failure) and the driver over it.
func m5Chromium(t *testing.T) *chromium {
	t.Helper()
	info, err := scenario.BrowserPreflight(t.Context())
	m5Preflight(t, svcChromium, err)
	t.Logf("preflight %s: %s %s", svcChromium, info.Path, info.Version)
	return newChromium(t)
}

// m5Cleanup registers the operator's cleanup command, input name, over {keep}:
// "true" when the scenario failed, so the command keeps the capture and the
// collector's file as evidence; else it deletes them. The home is a temp
// directory, removed by the test.
func m5Cleanup(t *testing.T, name, what string) {
	t.Helper()
	line := need(t, name, what)
	t.Cleanup(func() {
		keep := fmt.Sprint(t.Failed())
		if h, err := shellTree(t, expand(line, map[string]string{"keep": keep}), cleanupShellWithin); err != nil {
			t.Errorf("cleanup %s: %v\n%s%s", name, err, h.Stdout.String(), h.Stderr.String())
		}
	})
}

// tlsProxy is service:tls-proxy: the operator's TLS-intercepting forward
// proxy, its per-run certificate authority and its capture log.
type tlsProxy struct {
	addr   string // http://host:port
	ca     string // the per-run CA, a PEM file (egress.Config.ExtraCACerts)
	log    string // one record per request, its absolute URL first, then its body
	client *http.Client
}

// preflightTLSProxy is service:tls-proxy's preflight: the CA loads, a probe
// request through the proxy verifies under it, and the capture log records it.
func preflightTLSProxy(t *testing.T) *tlsProxy {
	t.Helper()
	p := &tlsProxy{
		addr: m5Input(t, svcTLSProxy, "DSH_TLS_PROXY_URL", "the TLS-intercepting recording proxy, http://host:port"),
		ca:   m5Input(t, svcTLSProxy, "DSH_EXTRA_CA_CERTS", "the proxy's per-run certificate authority, a PEM file"),
		log:  m5Input(t, svcTLSProxy, "DSH_SCENARIO_M5_PROXY_LOG", "the proxy's capture log: one record per request, its absolute URL first, then its body"),
	}
	probe := m5Input(t, svcTLSProxy, "DSH_SCENARIO_M5_PROXY_PROBE", "an https URL the capture probe fetches through the proxy")
	m5Preflight(t, svcTLSProxy, p.dial())
	mark := p.mark(t)
	resp, err := p.client.Get(probe)
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	m5Preflight(t, svcTLSProxy, err)
	u, _ := url.Parse(probe)
	if !pollUntil(30*time.Second, 200*time.Millisecond, func() bool { return slices.Contains(p.hosts(mark), u.Hostname()) }) {
		m5Preflight(t, svcTLSProxy, fmt.Errorf("the capture log %s did not record the probe %s within 30s", p.log, probe))
	}
	t.Logf("preflight %s: %s captured %s under %s", svcTLSProxy, p.addr, probe, p.ca)
	return p
}

// dial builds the client that reaches through the proxy, trusting its CA.
func (p *tlsProxy) dial() error {
	u, err := url.Parse(p.addr)
	if err != nil || u.Host == "" {
		return fmt.Errorf("DSH_TLS_PROXY_URL %q is not http://host:port: %v", p.addr, err)
	}
	pem, err := os.ReadFile(p.ca)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return fmt.Errorf("%s holds no PEM certificate", p.ca)
	}
	p.client = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		Proxy: http.ProxyURL(u), TLSClientConfig: &tls.Config{RootCAs: pool},
	}}
	return nil
}

// env is the environment of a dsh the scenario starts: every request goes
// through the proxy, and the off-switch variable is not set.
func (p *tlsProxy) env() []string {
	return []string{"HTTPS_PROXY=" + p.addr, "HTTP_PROXY=" + p.addr, "NO_PROXY=", sharingOffEnv + "="}
}

// mark is the capture log's length now; since and hosts read past it.
func (p *tlsProxy) mark(t *testing.T) int64 { t.Helper(); return fileMark(t, p.log) }

// since is what the capture log recorded after mark.
func (p *tlsProxy) since(mark int64) string { return readFrom(p.log, mark) }

// capturedURL finds a record's absolute URL.
var capturedURL = regexp.MustCompile(`https?://[^\s"'<>]+`)

// urls are the absolute URLs of the requests captured after mark, in order.
func (p *tlsProxy) urls(mark int64) []*url.URL {
	var out []*url.URL
	for _, line := range strings.Split(p.since(mark), "\n") {
		if u, err := url.Parse(capturedURL.FindString(line)); err == nil && u.Host != "" {
			out = append(out, u)
		}
	}
	return out
}

// hosts are the hosts of the requests captured after mark, each once.
func (p *tlsProxy) hosts(mark int64) []string {
	var out []string
	for _, u := range p.urls(mark) {
		if !slices.Contains(out, u.Hostname()) {
			out = append(out, u.Hostname())
		}
	}
	return out
}

// awaitHost waits for a request to one of hosts captured after mark: a turn's
// model request has gone out.
func (p *tlsProxy) awaitHost(t *testing.T, mark int64, within time.Duration, what string, hosts []string) {
	t.Helper()
	if !pollUntil(within, time.Second, func() bool {
		return slices.ContainsFunc(p.hosts(mark), func(h string) bool { return slices.Contains(hosts, h) })
	}) {
		t.Fatalf("%s: no request to %v reached the proxy within %s; captured %v", what, hosts, within, p.hosts(mark))
	}
}

// collector is service:recording-collector: the operator's OTLP/HTTP collector
// and the file it writes every received request to, one OTLP/JSON document a line.
type collector struct {
	url  string
	file string
	mark int64 // the file's length after the preflight's probe event
}

// preflightCollector is service:recording-collector's preflight: one probe
// event, sent through the proxy, appears in the collector's file.
func preflightCollector(t *testing.T, p *tlsProxy) *collector {
	t.Helper()
	c := &collector{
		url:  m5Input(t, svcCollector, "DSH_RECORDING_COLLECTOR_URL", "the recording collector's OTLP/HTTP logs URL"),
		file: m5Input(t, svcCollector, "DSH_SCENARIO_M5_COLLECTOR_FILE", "the file the collector writes each received request to"),
	}
	mark := fileMark(t, c.file)
	probe := fmt.Sprintf("dsh-preflight-%d", time.Now().UnixNano())
	body := fmt.Sprintf(`{"resourceLogs":[{"scopeLogs":[{"scope":{"name":"preflight"},"logRecords":[{"eventName":"preflight.probe","body":{"stringValue":%q}}]}]}]}`, probe)
	resp, err := p.client.Post(c.url, "application/json", strings.NewReader(body))
	if err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			err = fmt.Errorf("the probe event was answered %s", resp.Status)
		}
	}
	m5Preflight(t, svcCollector, err)
	if !pollUntil(time.Minute, 500*time.Millisecond, func() bool { return strings.Contains(readFrom(c.file, mark), probe) }) {
		m5Preflight(t, svcCollector, fmt.Errorf("the probe event %s did not reach %s within a minute", probe, c.file))
	}
	c.mark = fileMark(t, c.file)
	t.Logf("preflight %s: probe %s recorded by %s through %s", svcCollector, probe, c.url, p.addr)
	return c
}

// otlpRecord is one log record the collector wrote: its resource attributes,
// scope, event name, time and attributes (every value as its JSON text).
type otlpRecord struct {
	Resource map[string]string
	Scope    string
	Event    string
	Time     time.Time
	Attrs    map[string]string
}

// records are the dsh records (scope host.report) the collector wrote after
// mark; a line that is not OTLP/JSON fails the scenario.
func (c *collector) records(t *testing.T, mark int64) []otlpRecord {
	t.Helper()
	type kv struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	var out []otlpRecord
	for _, line := range strings.Split(readFrom(c.file, mark), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var doc struct {
			ResourceLogs []struct {
				Resource  struct{ Attributes []kv } `json:"resource"`
				ScopeLogs []struct {
					Scope      struct{ Name string } `json:"scope"`
					LogRecords []struct {
						EventName    string `json:"eventName"`
						TimeUnixNano string `json:"timeUnixNano"`
						Attributes   []kv   `json:"attributes"`
					} `json:"logRecords"`
				} `json:"scopeLogs"`
			} `json:"resourceLogs"`
		}
		if err := json.Unmarshal([]byte(line), &doc); err != nil {
			t.Fatalf("the collector's file %s holds a line that is not OTLP/JSON: %v\n%s", c.file, err, line)
		}
		flat := func(attrs []kv) map[string]string {
			m := map[string]string{}
			for _, a := range attrs {
				m[a.Key] = string(a.Value)
			}
			return m
		}
		for _, rl := range doc.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				if sl.Scope.Name != "host.report" {
					continue
				}
				for _, lr := range sl.LogRecords {
					var ns int64
					_, _ = fmt.Sscan(lr.TimeUnixNano, &ns)
					out = append(out, otlpRecord{Resource: flat(rl.Resource.Attributes), Scope: sl.Scope.Name,
						Event: lr.EventName, Time: time.Unix(0, ns), Attrs: flat(lr.Attributes)})
				}
			}
		}
	}
	return out
}

// identityRows counts the installation identifiers home's database holds
// (human/identity: kv namespace "identity"); a database not created yet holds none.
func identityRows(t *testing.T, home string) int {
	t.Helper()
	path := filepath.Join(home, "dsh.db")
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	db, err := scenario.OpenDBReadOnly(path)
	if err != nil {
		t.Fatalf("opening %s: %v", path, err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM kv WHERE namespace = 'identity'`).Scan(&n); err != nil {
		t.Fatalf("reading the identity namespace of %s: %v", path, err)
	}
	return n
}

// fileMark is path's length, 0 when it does not exist yet.
func fileMark(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return info.Size()
}

// readFrom is path's content past mark; empty when it is shorter or unreadable.
func readFrom(path string, mark int64) string {
	data, err := os.ReadFile(path)
	if err != nil || int64(len(data)) < mark {
		return ""
	}
	return string(data[mark:])
}

// sharingRows are the sharing page's sender rows in the active tab: kind to
// data-state (on, off, unavailable or stopped).
func (c *chromium) sharingRows(t *testing.T) map[string]string {
	t.Helper()
	rows := map[string]string{}
	c.eval(t, `Object.fromEntries([...document.querySelectorAll('#sharing-senders li[data-kind]')].map(li => [li.dataset.kind, li.dataset.state]))`, &rows)
	return rows
}

// openSharing opens the sharing page at origin in the active tab.
func (c *chromium) openSharing(t *testing.T, origin string) {
	t.Helper()
	if err := c.active(t).Navigate(origin + "/settings?section=sharing"); err != nil {
		t.Fatalf("opening the sharing page: %v", err)
	}
	c.awaitTrue(t, 30*time.Second, "the sharing page", `document.querySelector('#sharing-off')`)
}

// toggleKind clicks switch's toggle on the sharing page at origin (the
// switch's PUT swaps nothing) and reloads the page until row reads want.
func (c *chromium) toggleKind(t *testing.T, origin, switchID, row, want string) {
	t.Helper()
	if err := c.active(t).Click("#" + switchID + "-toggle"); err != nil {
		t.Fatalf("clicking %s: %v", switchID, err)
	}
	var got string
	if !pollUntil(30*time.Second, 500*time.Millisecond, func() bool {
		c.openSharing(t, origin)
		c.eval(t, fmt.Sprintf(`document.querySelector('#%s')?.dataset.state ?? document.querySelector('#%s')?.dataset.off ?? ''`, row, row), &got)
		return got == want
	}) {
		t.Fatalf("after clicking %s, #%s reads %q, want %q", switchID, row, got, want)
	}
}

// m5Kinds are the eight sender kinds M5 builds (architecture.md sec. 2).
var m5Kinds = []string{"session-upload", "session-log-contribution", "feedback", "analytics", "telemetry", "update-check", "translation", "speech-audio"}

// reportLayer points every M5 kind at endpoint, collector's OTLP logs URL, and
// mounts the reporter and the shell's usage counting (no shipped profile does);
// every kind stays off until the scenario turns it on.
func reportLayer(endpoint string) string {
	var b strings.Builder
	b.WriteString("- id: sharing\n  name: host.sharing\n  merge:\n    kinds:\n")
	for _, k := range m5Kinds {
		fmt.Fprintf(&b, "      %s:\n        endpoint: %s\n", k, endpoint)
	}
	b.WriteString("- insert:\n    - id: otlplog\n      name: host.otlplog\n    - id: report\n      name: host.report\n    - id: usage\n      name: ui.usage\n")
	return b.String()
}

// m5Route is the model route the M5 sender scenarios run turns on, from
// run-time inputs: a layer template (over {workspace}, {ca}, {route} and
// {model}) that configures it and trusts the proxy's CA (egress
// extraCACerts), and the hosts its requests may reach.
type m5Route struct {
	layer        string
	route, model string
	hosts        []string
}

func m5RouteInputs(t *testing.T, s *scenario.S, p *tlsProxy) m5Route {
	t.Helper()
	r := m5Route{
		route: need(t, "DSH_SCENARIO_M5_ROUTE", "the model route the scenario's sessions use"),
		model: need(t, "DSH_SCENARIO_M5_MODEL", "a model the route accepts"),
		hosts: needList(t, "DSH_SCENARIO_M5_MODEL_HOST", "the hosts the model route may reach"),
	}
	r.layer = writeLayer(t, layerInput(t, "DSH_SCENARIO_M5_LAYER", "a layer configuring the route and trusting the proxy's CA",
		map[string]string{"workspace": s.Workspace, "ca": p.ca, "route": r.route, "model": r.model}))
	return r
}

// m5Launch starts the web profile on s.Home with env and layers (each a file),
// signs drive in through its launch link and returns the host and its origin.
func m5Launch(t *testing.T, s *scenario.S, drive *chromium, env []string, layers ...string) (*dshHost, string) {
	t.Helper()
	args := []string{"--home", s.Home, "--layer", writeLayer(t, s19NoOpen)}
	for _, l := range layers {
		args = append(args, "--layer", l)
	}
	h := startDshOnTerminal(t, append([]string{"DSH_HOME=" + s.Home}, env...), s.Bin, append(args, "web")...)
	link := h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) })
	return h, drive.signIn(t, link)
}

// m5Turn sends text in session sid and waits for the turn: its model request
// reaches the proxy, then the reloaded session page shows no Stop.
func m5Turn(t *testing.T, drive *chromium, p *tlsProxy, r m5Route, origin, sid, text string) {
	t.Helper()
	drive.openSession(t, origin, sid)
	mark := p.mark(t)
	drive.prompt(t, text)
	p.awaitHost(t, mark, 10*time.Minute, "the turn "+text, r.hosts)
	waitUntil(t, 10*time.Minute, "the turn "+text+" ends", func() bool {
		drive.openSession(t, origin, sid)
		var busy bool
		drive.eval(t, `!!document.getElementById('composer-cancel')`, &busy)
		return !busy
	})
}

// identityID is home's installation identifier (human/identity's record), ""
// when there is none.
func identityID(t *testing.T, home string) string {
	t.Helper()
	if identityRows(t, home) == 0 {
		return ""
	}
	db, err := scenario.OpenDBReadOnly(filepath.Join(home, "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var value string
	if err := db.QueryRowContext(t.Context(), `SELECT value FROM kv WHERE namespace = 'identity' AND key = 'anonymous-user-id'`).Scan(&value); err != nil {
		t.Fatalf("reading the installation identifier: %v", err)
	}
	var rec struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(value), &rec); err != nil {
		t.Fatalf("the installation identifier's record %q: %v", value, err)
	}
	return rec.ID
}

// checkLockedSwitch fails unless the open sharing page, of a host started with
// DSH_SHARING_OFF=value, shows the off-switch on, locked and disabled, its note
// naming the variable.
func checkLockedSwitch(t *testing.T, drive *chromium, value string) {
	t.Helper()
	var locked struct {
		Off, Locked, Note, Checked string
		Disabled                   bool
	}
	drive.eval(t, `(() => { const s = document.querySelector('#sharing-off'), b = document.querySelector('#sharing-off-switch-toggle');
  return {Off: s.dataset.off, Locked: s.dataset.locked || '', Note: (document.querySelector('#sharing-off-locked') || {}).textContent || '',
    Checked: b ? b.getAttribute('aria-checked') : '', Disabled: !!(b && b.disabled)}; })()`, &locked)
	if locked.Off != "true" || locked.Locked != "true" || locked.Checked != "true" || !locked.Disabled {
		t.Errorf("under %s=%s the off-switch reads %+v, want on, locked and disabled", sharingOffEnv, value, locked)
	}
	if !strings.Contains(locked.Note, sharingOffEnv) {
		t.Errorf("the locked off-switch's note %q does not name %s", locked.Note, sharingOffEnv)
	}
}

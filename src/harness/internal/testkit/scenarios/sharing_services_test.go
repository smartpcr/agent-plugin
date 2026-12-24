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

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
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
		m5End(t, preflightRow(svc), err.Error())
	}
}

// preflightRow is the report row of a failed preflight of svc.
func preflightRow(svc string) string { return "fail (preflight: " + svc + ")" }

// m5End records row with its preflight record as the row's reason and ends the scenario.
func m5End(t *testing.T, row, record string) {
	t.Helper()
	reason := row + "; preflight record: " + record
	scenario.Cause(t, reason)
	t.Fatal(reason)
}

// m5Chromium is the chromium preflight (browser.Require's checks, recorded as
// the row's preflight failure) and the driver over it.
func m5Chromium(t *testing.T, s *scenario.S) *chromium {
	t.Helper()
	info, err := scenario.BrowserPreflight(t.Context())
	m5Preflight(t, svcChromium, err)
	t.Logf("preflight %s: %s %s", svcChromium, info.Path, info.Version)
	return m5Closes(s, newChromium(t))
}

// m5Closes closes c among the scenario's cleanups, so that a fault in its
// evidence reaches the row, and before m5Cleanup's command ends what c uses.
func m5Closes(s *scenario.S, c *chromium) *chromium {
	s.Cleanup(c.close)
	return c
}

// m5Cleanup registers the operator's cleanup command, input name, over {keep}:
// "true" when the scenario failed, so the command keeps the capture and the
// collector's file as evidence; else it deletes them. It is one of the
// scenario's cleanups (S.Cleanup), not of the test's, which run once the row is
// written: a command that fails fails the row. A scenario calls it first, so it
// runs last, before the workspace and the home go.
func m5Cleanup(t *testing.T, s *scenario.S, name, what string) {
	t.Helper()
	line := need(t, name, what)
	s.Cleanup(func() {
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
	m5Preflight(t, svcTLSProxy, p.preflight(probe, 30*time.Second))
	t.Logf("preflight %s: %s captured %s under %s", svcTLSProxy, p.addr, probe, p.ca)
	return p
}

// preflight is the proxy's checks: the capture log is readable, the CA loads,
// the probe fetched through the proxy verifies under it and is captured within
// within. Every failure, the capture log's included, is its error, so the row
// reads "fail (preflight: tls-proxy)".
func (p *tlsProxy) preflight(probe string, within time.Duration) error {
	u, err := url.Parse(probe)
	if err != nil || u.Host == "" {
		return fmt.Errorf("DSH_SCENARIO_M5_PROXY_PROBE %q is not an absolute URL: %v", probe, err)
	}
	mark, err := sizeOf(p.log)
	if err != nil {
		return fmt.Errorf("the capture log: %w", err)
	}
	if err := p.dial(); err != nil {
		return err
	}
	resp, err := p.client.Get(probe)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	var last error
	if !pollUntil(within, 200*time.Millisecond, func() bool {
		text, err := capture(p.log, mark)
		last = err
		return err == nil && slices.Contains(hostsIn(text), u.Hostname())
	}) {
		return fmt.Errorf("the capture log %s did not record the probe %s within %s (last read: %v)", p.log, probe, within, last)
	}
	return nil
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

// since is what the capture log recorded after mark; a capture lost or cut
// short after the preflight fails the scenario instead of reading as silence.
func (p *tlsProxy) since(t *testing.T, mark int64) string {
	t.Helper()
	return mustCapture(t, p.log, mark)
}

// capturedURL finds a record's absolute URL.
var capturedURL = regexp.MustCompile(`https?://[^\s"'<>]+`)

// urls are the absolute URLs of the requests captured after mark, in order.
func (p *tlsProxy) urls(t *testing.T, mark int64) []*url.URL {
	t.Helper()
	return urlsIn(p.since(t, mark))
}

// hosts are the hosts of the requests captured after mark, each once.
func (p *tlsProxy) hosts(t *testing.T, mark int64) []string {
	t.Helper()
	return hostsIn(p.since(t, mark))
}

// urlsIn are the absolute URLs of the requests in text, a capture, in order.
func urlsIn(text string) []*url.URL {
	var out []*url.URL
	for _, line := range strings.Split(text, "\n") {
		if u, err := url.Parse(capturedURL.FindString(line)); err == nil && u.Host != "" {
			out = append(out, u)
		}
	}
	return out
}

// hostsIn are the hosts of the requests in text, a capture, each once.
func hostsIn(text string) []string {
	var out []string
	for _, u := range urlsIn(text) {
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
		return slices.ContainsFunc(p.hosts(t, mark), func(h string) bool { return slices.Contains(hosts, h) })
	}) {
		t.Fatalf("%s: no request to %v reached the proxy within %s; captured %v", what, hosts, within, p.hosts(t, mark))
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
	m5Preflight(t, svcCollector, c.preflight(p, time.Minute))
	t.Logf("preflight %s: probe event recorded by %s through %s", svcCollector, c.url, p.addr)
	return c
}

// preflight is the collector's checks: its file is readable, and one probe
// event, sent through p, appears in it within within; c.mark is then the
// file's length. Every failure, the file's included, is its error, so the row
// reads "fail (preflight: recording-collector)".
func (c *collector) preflight(p *tlsProxy, within time.Duration) error {
	mark, err := sizeOf(c.file)
	if err != nil {
		return fmt.Errorf("the collector's file: %w", err)
	}
	probe := fmt.Sprintf("dsh-preflight-%d", time.Now().UnixNano())
	body := fmt.Sprintf(`{"resourceLogs":[{"scopeLogs":[{"scope":{"name":"preflight"},"logRecords":[{"eventName":"preflight.probe","body":{"stringValue":%q}}]}]}]}`, probe)
	resp, err := p.client.Post(c.url, "application/json", strings.NewReader(body))
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("the probe event was answered %s", resp.Status)
	}
	var last error
	if !pollUntil(within, 500*time.Millisecond, func() bool {
		text, err := capture(c.file, mark)
		last = err
		return err == nil && strings.Contains(text, probe)
	}) {
		return fmt.Errorf("the probe event %s did not reach %s within %s (last read: %v)", probe, c.file, within, last)
	}
	if c.mark, err = sizeOf(c.file); err != nil {
		return fmt.Errorf("the collector's file after the probe: %w", err)
	}
	return nil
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

// since is what the collector wrote after mark; a file lost or cut short
// after the preflight fails the scenario instead of reading as silence.
func (c *collector) since(t *testing.T, mark int64) string {
	t.Helper()
	return mustCapture(t, c.file, mark)
}

// records are the report records the collector wrote after mark. Every
// request there must be a report record batch exactly as host/telemetry/report
// sends it (parseCollector); anything else fails the scenario.
func (c *collector) records(t *testing.T, mark int64) []otlpRecord {
	t.Helper()
	text := c.since(t, mark)
	recs, err := parseCollector(text)
	if err != nil {
		t.Fatalf("the collector's file %s: %v\n%s", c.file, err, text)
	}
	return recs
}

// The OTLP/JSON shape host/otlplog writes, and nothing past it: a field it
// does not write fails the decoding.
type (
	otlpKV struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}
	otlpValue struct {
		StringValue *string `json:"stringValue"`
		IntValue    *string `json:"intValue"`
		BoolValue   *bool   `json:"boolValue"`
	}
	otlpLogRecord struct {
		TimeUnixNano         string      `json:"timeUnixNano"`
		ObservedTimeUnixNano string      `json:"observedTimeUnixNano"`
		SeverityNumber       int         `json:"severityNumber"`
		SeverityText         string      `json:"severityText"`
		EventName            string      `json:"eventName"`
		Body                 *otlpKVBody `json:"body"`
		Attributes           []otlpKV    `json:"attributes"`
	}
	otlpKVBody struct {
		StringValue string `json:"stringValue"`
	}
	otlpDoc struct {
		ResourceLogs []struct {
			Resource struct {
				Attributes []otlpKV `json:"attributes"`
			} `json:"resource"`
			ScopeLogs []struct {
				Scope struct {
					Name    string `json:"name"`
					Version string `json:"version"`
				} `json:"scope"`
				LogRecords []otlpLogRecord `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
)

// reportScope is the instrumentation scope of every report record
// (host/telemetry/report.Name).
const reportScope = "host.report"

// parseCollector reads text, the collector's lines (one received request
// each), as report record batches. It refuses, rather than skips, a request
// that is not one: a line that is not that OTLP/JSON or carries a field
// host/otlplog does not write, a scope other than host.report, a record with
// a body or no event name, an attribute that is not a string, integer or
// boolean or is named twice, and a request with no record.
func parseCollector(text string) ([]otlpRecord, error) {
	var out []otlpRecord
	for n, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		req := n + 1
		dec := json.NewDecoder(strings.NewReader(line))
		dec.DisallowUnknownFields()
		var doc otlpDoc
		if err := dec.Decode(&doc); err != nil {
			return nil, fmt.Errorf("request %d is not a report record batch: %v", req, err)
		}
		if dec.More() {
			return nil, fmt.Errorf("request %d holds more than one document", req)
		}
		found := 0
		for _, rl := range doc.ResourceLogs {
			resource, err := otlpAttrs(rl.Resource.Attributes)
			if err != nil {
				return nil, fmt.Errorf("request %d resource: %v", req, err)
			}
			for _, sl := range rl.ScopeLogs {
				if sl.Scope.Name != reportScope {
					return nil, fmt.Errorf("request %d carries scope %q, not %s", req, sl.Scope.Name, reportScope)
				}
				for _, lr := range sl.LogRecords {
					if lr.EventName == "" {
						return nil, fmt.Errorf("request %d carries a record with no event name", req)
					}
					if lr.Body != nil && lr.Body.StringValue != "" {
						return nil, fmt.Errorf("request %d record %s carries a body %q; report records carry none", req, lr.EventName, lr.Body.StringValue)
					}
					attrs, err := otlpAttrs(lr.Attributes)
					if err != nil {
						return nil, fmt.Errorf("request %d record %s: %v", req, lr.EventName, err)
					}
					var ns int64
					if _, err := fmt.Sscan(lr.TimeUnixNano, &ns); err != nil {
						return nil, fmt.Errorf("request %d record %s time %q: %v", req, lr.EventName, lr.TimeUnixNano, err)
					}
					out = append(out, otlpRecord{Resource: resource, Scope: sl.Scope.Name, Event: lr.EventName, Time: time.Unix(0, ns), Attrs: attrs})
					found++
				}
			}
		}
		if found == 0 {
			return nil, fmt.Errorf("request %d carries no report record", req)
		}
	}
	return out, nil
}

// otlpAttrs flattens kvs to key and value's JSON text, refusing a key named
// twice and a value that is not exactly one string, integer or boolean.
func otlpAttrs(kvs []otlpKV) (map[string]string, error) {
	m := map[string]string{}
	for _, a := range kvs {
		if _, dup := m[a.Key]; dup {
			return nil, fmt.Errorf("attribute %q is named twice", a.Key)
		}
		dec := json.NewDecoder(strings.NewReader(string(a.Value)))
		dec.DisallowUnknownFields()
		var v otlpValue
		if err := dec.Decode(&v); err != nil {
			return nil, fmt.Errorf("attribute %q value %s: %v", a.Key, a.Value, err)
		}
		set := 0
		for _, ok := range []bool{v.StringValue != nil, v.IntValue != nil, v.BoolValue != nil} {
			if ok {
				set++
			}
		}
		if set != 1 {
			return nil, fmt.Errorf("attribute %q value %s is not one string, integer or boolean", a.Key, a.Value)
		}
		m[a.Key] = string(a.Value)
	}
	return m, nil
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

// fileMark is path's length after the preflights, failing the scenario when
// it cannot be read (the preflights read it through sizeOf).
func fileMark(t *testing.T, path string) int64 {
	t.Helper()
	n, err := sizeOf(path)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// sizeOf is path's length, 0 when it does not exist yet; any other failure to
// read it is an error naming path.
func sizeOf(path string) (int64, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	if info.IsDir() {
		return 0, fmt.Errorf("%s is a directory, not a file", path)
	}
	return info.Size(), nil
}

// capture is path's content past mark. Evidence the preflight established
// must still be there: a file that cannot be read, or holds fewer bytes than
// mark (truncated or replaced), is an error, never an empty capture.
func capture(path string, mark int64) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading the evidence %s: %w", path, err)
	}
	if int64(len(data)) < mark {
		return "", fmt.Errorf("the evidence %s holds %d bytes, fewer than the %d already read: it was truncated or replaced", path, len(data), mark)
	}
	return string(data[mark:]), nil
}

// mustCapture is capture, failing the scenario on its error.
func mustCapture(t *testing.T, path string, mark int64) string {
	t.Helper()
	text, err := capture(path, mark)
	if err != nil {
		t.Fatal(err)
	}
	return text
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
	r.layer = writeLayer(t, layerInput(t, "DSH_SCENARIO_M5_LAYER", "a layer configuring the route (model-request enabled for its endpoint) and trusting the proxy's CA",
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
	m5StopFirst(t, s, h.Host)
	link := h.waitFor(t, 2*time.Minute, "a launch link", func(out string) string { return launchLink.FindString(plainText(out)) })
	return h, drive.signIn(t, link)
}

// m5StopFirst stops h, if it still runs, among the scenario's cleanups: before
// the scenario removes the home h has open, which Windows refuses, failing the
// row. Spawn's own stop is the test's and comes after.
func m5StopFirst(t *testing.T, s *scenario.S, h *launcher.Host) {
	s.Cleanup(func() {
		if err := h.Stop(); err != nil {
			t.Errorf("stopping the host before its home is removed: %v", err)
		}
	})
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

// m5RefusedTurn sends text in session sid while the off-switch withholds the
// model-request permit and waits for the refusal: a new turn ending with a
// reason other than completed, or an error notice. It never waits for a model
// request, which must not go out; the caller checks the capture for that.
func m5RefusedTurn(t *testing.T, drive *chromium, origin, sid, text string) {
	t.Helper()
	drive.openSession(t, origin, sid)
	var turns int
	drive.eval(t, `document.querySelectorAll('#transcript .t-turn[data-reason]').length`, &turns)
	drive.prompt(t, text)
	var outcome string
	waitUntil(t, 2*time.Minute, "the refusal of the turn "+text, func() bool {
		drive.eval(t, fmt.Sprintf(`(() => { const n = document.querySelector('.notice-error'); if (n) return 'notice ' + (n.dataset.code || n.textContent.trim());
  const ts = document.querySelectorAll('#transcript .t-turn[data-reason]'); return ts.length > %d ? 'turn ' + ts[ts.length - 1].dataset.reason : ''; })()`, turns), &outcome)
		return outcome != ""
	})
	if outcome == "turn completed" {
		t.Errorf("the turn %q completed with the off-switch on, want it refused", text)
	}
	t.Logf("the turn %q under the off-switch: %s", text, outcome)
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

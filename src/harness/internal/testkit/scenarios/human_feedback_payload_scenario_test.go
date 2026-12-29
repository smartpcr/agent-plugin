//go:build scenario

package scenarios

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// svcVendorUpload is service:vendor-upload-endpoint (architecture.md TEC-3):
// the vendor's upload endpoint and an opted-in test account (M5-A-3).
const svcVendorUpload = "vendor-upload-endpoint"

// human5Mask is what the upload's baseline redactor writes over a secret
// (session/upload.Mask), named here so the file imports only the scenario kit.
const human5Mask = "[redacted]"

// TestTheFeedbackFormShowsItsPayloadBeforeAnythingIsSent is DH-E-HUMAN-5
// (interaction-credentials.md; Stage 11.2, step 58.2; M5-ENV-2; authored in
// Stage 3.2 and executed only in Stage 11.2).
//
// Given the web profile on an empty home, a real browser, the vendor upload
// endpoint and its opted-in test account, every request through
// service:tls-proxy, and a session of several turns in which a tool printed a
// planted secret the store had released. When (1) feedback is submitted with
// default settings; (2) "export" is chosen; (3) session upload is turned on
// with the endpoint as destination, feedback is submitted with "attach
// session", the preview is opened and cancelled; (4) it is submitted again and
// confirmed. Then (1) the endpoint received nothing, the form says nothing was
// sent and no identifier exists; (2) the exported records have the planted
// value masked; (3) the preview names the endpoint, the event count and
// "identifier will be created", and nothing arrives; (4) what arrives equals
// the previewed records and count, each once, the planted value masked, and
// the identifier now exists.
//
// TEC-3 preflight: the tls-proxy and chromium checks of the M5 sender
// scenarios, and one authenticated no-op probe of the endpoint
// (DSH_SCENARIO_HUMAN5_PROBE, a command that exits 0 when the test account
// reaches it and sends no feedback). An input the run lacks records "dropped
// (environment unavailable: <service>)" (D-M5-5) and a failing probe "fail
// (preflight: <service>)", each with its preflight record; neither skips.
//
// Cleanup: DSH_SCENARIO_HUMAN5_CLEANUP (over {keep}) deletes the test feedback
// the run uploaded from the vendor's test account and the proxy's capture,
// keeping the capture when an assertion failed; the host is stopped and the
// home removed with the test.
//
// Inputs: the proxy inputs of DH-E-HOST-3, the DSH_SCENARIO_M5_ROUTE/MODEL/
// MODEL_HOST/LAYER route inputs, DSH_SCENARIO_HUMAN5_ENDPOINT (the upload
// endpoint URL), DSH_SCENARIO_HUMAN5_LAYER (a layer over {endpoint} pointing
// session-upload at it), DSH_SCENARIO_HUMAN5_SECRET (the planted value, held
// in the home's secret store by the layer), DSH_SCENARIO_HUMAN5_PROBE and
// DSH_SCENARIO_HUMAN5_CLEANUP.
//
//dsh:scenario DH-E-HUMAN-5
func TestTheFeedbackFormShowsItsPayloadBeforeAnythingIsSent(t *testing.T) {
	scenario.Run(t, "DH-E-HUMAN-5", scenario.Needs{Bin: true, Deadline: time.Hour}, func(s *scenario.S) {
		m5Cleanup(t, s, "DSH_SCENARIO_HUMAN5_CLEANUP", "deletes the uploaded test feedback and the proxy's capture; {keep} is true when the capture is kept")
		drive := m5Chromium(t, s)
		proxy := preflightTLSProxy(t)
		endpoint := human5Preflight(t)
		secret := need(t, "DSH_SCENARIO_HUMAN5_SECRET", "the planted secret value the home's secret store holds")
		r := m5RouteInputs(t, s, proxy)
		upLayer := writeLayer(t, layerInput(t, "DSH_SCENARIO_HUMAN5_LAYER", "a layer pointing session-upload at {endpoint} and holding the planted secret",
			map[string]string{"endpoint": endpoint.String()}))
		_, origin := m5Launch(t, s, drive, proxy.env(), r.layer, upLayer)

		sid := drive.newSessionOn(t, origin, s.Workspace, r.route, r.model)
		m5Turn(t, drive, proxy, r, origin, sid, "Run the shell command: echo "+secret)
		m5Turn(t, drive, proxy, r, origin, sid, "Say done.")

		// (1) Default feedback sends nothing and creates no identifier.
		mark := proxy.mark(t)
		human5Submit(t, drive, origin, sid, false)
		drive.awaitTrue(t, time.Minute, "(1) the form's local-only notice", `document.querySelector('#feedback-result[data-sent="false"]')`)
		human5NothingArrives(t, proxy, mark, endpoint, "(1)")
		if id := identityID(t, s.Home); id != "" {
			t.Errorf("(1) default feedback created the identifier %s", id)
		}

		// (2) Export: the redacted records, the planted value masked.
		var export string
		drive.eval(t, `fetch(document.querySelector('#feedback-export').href).then(r => r.text())`, &export)
		if strings.Contains(export, secret) || !strings.Contains(export, human5Mask) {
			t.Errorf("(2) the export does not mask the planted value (%d bytes)", len(export))
		}

		// (3) Upload on; attach, preview, cancel: nothing arrives.
		drive.openSharing(t, origin)
		drive.toggleKind(t, origin, "sharing-session-upload-switch", "sharing-session-upload", "on")
		mark = proxy.mark(t)
		human5Submit(t, drive, origin, sid, true)
		drive.awaitTrue(t, time.Minute, "(3) the preview", `document.querySelector('#feedback-result #feedback-upload')`)
		var pv struct {
			Destination, Count, Identity string
		}
		drive.eval(t, `(() => { const u = document.querySelector('#feedback-result #feedback-upload'); return {Destination: u.dataset.destination || '',
  Count: u.dataset.count || '', Identity: (u.querySelector('.sp-upload-identity') || {}).textContent || ''}; })()`, &pv)
		if !strings.Contains(pv.Destination, endpoint.Host) || pv.Count == "" || !strings.Contains(pv.Identity, "identifier will be created") {
			t.Errorf("(3) the preview reads %+v, want the endpoint %s, a count and \"identifier will be created\"", pv, endpoint.Host)
		}
		previewed := human5Previewed(t, drive)
		if pv.Count != fmt.Sprint(len(previewed)) {
			t.Errorf("(3) the preview counts %s records and lists %d", pv.Count, len(previewed))
		}
		if err := drive.active(t).Click("#feedback-result #feedback-upload-cancel"); err != nil {
			t.Fatalf("(3) cancelling the preview: %v", err)
		}
		hold(t, time.Minute)
		human5NothingArrives(t, proxy, mark, endpoint, "(3)")

		// (4) Submit again and confirm: exactly the previewed records arrive,
		// each once, and the identifier exists.
		human5Submit(t, drive, origin, sid, true)
		drive.awaitTrue(t, time.Minute, "(4) the preview", `document.querySelector('#feedback-result #feedback-upload')`)
		previewed = human5Previewed(t, drive)
		var digest string
		drive.eval(t, `document.querySelector('#feedback-result #feedback-upload').dataset.digest || ''`, &digest)
		if digest != human5Digest(previewed) {
			t.Errorf("(4) the preview names digest %q, its listed records hash to %q", digest, human5Digest(previewed))
		}
		mark = proxy.mark(t)
		if err := drive.active(t).Click("#feedback-result #feedback-upload button[type=submit]"); err != nil {
			t.Fatalf("(4) confirming the preview: %v", err)
		}
		proxy.awaitHost(t, mark, 5*time.Minute, "(4) the confirmed upload", []string{endpoint.Hostname()})
		var got string
		var received []string
		var parseErr error
		waitUntil(t, 5*time.Minute, "(4) every previewed record at the endpoint", func() bool {
			got = proxy.since(t, mark)
			received, parseErr = human5Received(got, endpoint)
			return parseErr == nil && len(received) >= len(previewed)
		})
		if parseErr != nil {
			t.Fatalf("(4) reading the endpoint's requests: %v", parseErr)
		}
		// Exactly the previewed records, in order, each once: the count and
		// the digest the user confirmed.
		if !slices.Equal(received, previewed) || human5Digest(received) != digest {
			t.Errorf("(4) the endpoint received %d records (digest %s), want exactly the %d previewed in order (digest %s)",
				len(received), human5Digest(received), len(previewed), digest)
		}
		if strings.Contains(got, secret) {
			t.Error("(4) the planted value left the machine")
		}
		if identityID(t, s.Home) == "" {
			t.Error("(4) the confirmed upload created no identifier")
		}
		// The form says "sent" only once the upload has completed.
		drive.awaitTrue(t, 5*time.Minute, "(4) the form reporting the completed upload",
			`document.querySelector('#feedback-result[data-state="completed"][data-sent="true"]')`)
	})
}

// human5Preflight is service:vendor-upload-endpoint's TEC-3 preflight: the
// endpoint input parses and the operator's authenticated no-op probe exits 0.
func human5Preflight(t *testing.T) *url.URL {
	t.Helper()
	return vendorUploadPreflight(t, "DSH_SCENARIO_HUMAN5_ENDPOINT", "DSH_SCENARIO_HUMAN5_PROBE")
}

// vendorUploadPreflight is human5Preflight over the inputs endpoint and probe.
func vendorUploadPreflight(t *testing.T, endpoint, probeInput string) *url.URL {
	t.Helper()
	raw := m5Input(t, svcVendorUpload, endpoint, "the vendor's upload endpoint URL")
	probe := m5Input(t, svcVendorUpload, probeInput, "an authenticated no-op probe of the endpoint with the opted-in test account")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		m5Preflight(t, svcVendorUpload, fmt.Errorf("%s %q is not an https URL: %v", endpoint, raw, err))
	}
	h, err := shellTree(t, probe, time.Minute)
	if err != nil {
		out := ""
		if h != nil {
			out = h.Stdout.String() + h.Stderr.String()
		}
		m5Preflight(t, svcVendorUpload, fmt.Errorf("probe %q: %v\n%s", probe, err, out))
	}
	t.Logf("preflight %s: %s probed", svcVendorUpload, u.Host)
	return u
}

// human5Submit opens session sid's feedback form, writes a remark, ticks
// "attach session" when attach, and submits it.
func human5Submit(t *testing.T, drive *chromium, origin, sid string, attach bool) {
	t.Helper()
	drive.openSession(t, origin, sid)
	b := drive.active(t)
	if err := b.Click("#feedback-open"); err != nil {
		t.Fatalf("opening the feedback form: %v", err)
	}
	if err := b.SendKeys("#feedback-text", "DH-E-HUMAN-5 test feedback"); err != nil {
		t.Fatalf("writing the feedback: %v", err)
	}
	var ticked bool
	drive.eval(t, `document.querySelector('#feedback-attach').checked`, &ticked)
	if ticked != attach {
		if err := b.Click("#feedback-attach"); err != nil {
			t.Fatalf("ticking attach session: %v", err)
		}
	}
	if err := b.Click("#feedback-submit"); err != nil {
		t.Fatalf("submitting the feedback: %v", err)
	}
}

// human5Previewed is every record the open preview lists, paging through it.
func human5Previewed(t *testing.T, drive *chromium) []string {
	t.Helper()
	var all []string
	for {
		var page []string
		drive.eval(t, `[...document.querySelectorAll('#feedback-result #feedback-upload li[data-seq] code')].map(c => c.textContent)`, &page)
		all = append(all, page...)
		var more bool
		drive.eval(t, `!!document.querySelector('#feedback-result #feedback-upload .sp-upload-more')`, &more)
		if !more {
			return all
		}
		if err := drive.active(t).Click("#feedback-result #feedback-upload .sp-upload-more"); err != nil {
			t.Fatalf("paging the preview: %v", err)
		}
		drive.awaitTrue(t, 30*time.Second, "the next preview page", fmt.Sprintf(`document.querySelectorAll('#feedback-result #feedback-upload li[data-seq]').length && document.querySelector('#feedback-result #feedback-upload li[data-seq] code').textContent !== %q`, page[0]))
	}
}

// human5Digest is session/upload.Digest over canonical record lines:
// "sha256:" and the hex SHA-256 of each line followed by a newline, in order.
func human5Digest(lines []string) string {
	h := sha256.New()
	for _, l := range lines {
		h.Write([]byte(l))
		h.Write([]byte{'\n'})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// human5Header is a capture record's first line: the request's absolute URL
// (after its method, when the proxy writes one), then the body's start.
var human5Header = regexp.MustCompile(`^\s*(?:[A-Z]+\s+)?(https?://[^\s"'<>]+)\s*(.*)$`)

// capturedRequest is one request of a capture: its URL and its body.
type capturedRequest struct {
	u    *url.URL
	body strings.Builder
}

// capturedRequests are the requests in capture, in order.
func capturedRequests(capture string) []*capturedRequest {
	var reqs []*capturedRequest
	for _, line := range strings.Split(capture, "\n") {
		if m := human5Header.FindStringSubmatch(line); m != nil && !strings.HasPrefix(strings.TrimSpace(line), "{") {
			if u, err := url.Parse(m[1]); err == nil && u.Host != "" {
				r := &capturedRequest{u: u}
				r.body.WriteString(m[2])
				reqs = append(reqs, r)
				continue
			}
		}
		if len(reqs) > 0 {
			reqs[len(reqs)-1].body.WriteString("\n" + line)
		}
	}
	return reqs
}

// human5Received is, in capture order, every OTLP log record body of the
// requests in capture sent to endpoint (its host and path); other requests
// are ignored. A request to endpoint whose body is not an OTLP/JSON logs
// document, raw or as a JSON string, is an error, never silence.
func human5Received(capture string, endpoint *url.URL) ([]string, error) {
	var out []string
	for _, r := range capturedRequests(capture) {
		if r.u.Hostname() != endpoint.Hostname() || strings.TrimSuffix(r.u.Path, "/") != strings.TrimSuffix(endpoint.Path, "/") {
			continue
		}
		bodies, err := human5Bodies(strings.TrimSpace(r.body.String()))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", r.u, err)
		}
		out = append(out, bodies...)
	}
	return out, nil
}

// human5Bodies is the ordered record bodies of one OTLP/JSON logs document.
func human5Bodies(body string) ([]string, error) {
	var quoted string
	if json.Unmarshal([]byte(body), &quoted) == nil {
		body = quoted
	}
	var env struct {
		ResourceLogs []struct {
			ScopeLogs []struct {
				LogRecords []struct {
					Body *struct {
						StringValue *string `json:"stringValue"`
					} `json:"body"`
				} `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		return nil, fmt.Errorf("the body is not OTLP/JSON logs: %w", err)
	}
	var out []string
	for _, rl := range env.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			for _, lr := range sl.LogRecords {
				if lr.Body == nil || lr.Body.StringValue == nil {
					return nil, errors.New("a log record has no string body")
				}
				out = append(out, *lr.Body.StringValue)
			}
		}
	}
	return out, nil
}

// human5NothingArrives fails step when a request to the endpoint was captured
// after mark.
func human5NothingArrives(t *testing.T, p *tlsProxy, mark int64, endpoint *url.URL, step string) {
	t.Helper()
	for _, u := range p.urls(t, mark) {
		if u.Hostname() == endpoint.Hostname() {
			t.Errorf("%s a request reached the endpoint before consent: %s", step, u)
		}
	}
}

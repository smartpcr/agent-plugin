//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"net/url"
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
		m5Cleanup(t, "DSH_SCENARIO_HUMAN5_CLEANUP", "deletes the uploaded test feedback and the proxy's capture; {keep} is true when the capture is kept")
		drive := m5Chromium(t)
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
		drive.awaitTrue(t, time.Minute, "(3) the preview", `document.querySelector('#sp-upload')`)
		var pv struct {
			Destination, Count, Identity string
		}
		drive.eval(t, `(() => { const u = document.querySelector('#sp-upload'); return {Destination: u.dataset.destination || '',
  Count: u.dataset.count || '', Identity: (u.querySelector('.sp-upload-identity') || {}).textContent || ''}; })()`, &pv)
		if !strings.Contains(pv.Destination, endpoint.Host) || pv.Count == "" || !strings.Contains(pv.Identity, "identifier will be created") {
			t.Errorf("(3) the preview reads %+v, want the endpoint %s, a count and \"identifier will be created\"", pv, endpoint.Host)
		}
		previewed := human5Previewed(t, drive)
		if pv.Count != fmt.Sprint(len(previewed)) {
			t.Errorf("(3) the preview counts %s records and lists %d", pv.Count, len(previewed))
		}
		if err := drive.active(t).Click("#sp-upload-cancel"); err != nil {
			t.Fatalf("(3) cancelling the preview: %v", err)
		}
		hold(t, time.Minute)
		human5NothingArrives(t, proxy, mark, endpoint, "(3)")

		// (4) Submit again and confirm: exactly the previewed records arrive,
		// each once, and the identifier exists.
		human5Submit(t, drive, origin, sid, true)
		drive.awaitTrue(t, time.Minute, "(4) the preview", `document.querySelector('#sp-upload')`)
		previewed = human5Previewed(t, drive)
		mark = proxy.mark(t)
		if err := drive.active(t).Click("#sp-upload button[type=submit]"); err != nil {
			t.Fatalf("(4) confirming the preview: %v", err)
		}
		proxy.awaitHost(t, mark, 5*time.Minute, "(4) the confirmed upload", []string{endpoint.Hostname()})
		var got string
		waitUntil(t, 5*time.Minute, "(4) every previewed record at the endpoint", func() bool {
			got = proxy.since(t, mark)
			for _, rec := range previewed {
				if !strings.Contains(got, human5Escaped(t, rec)) {
					return false
				}
			}
			return true
		})
		for _, rec := range previewed {
			if n := strings.Count(got, human5Escaped(t, rec)); n != 1 {
				t.Errorf("(4) a previewed record arrived %d times, want once: %s", n, rec)
			}
		}
		if n := human5Bodies(got); n != len(previewed) {
			t.Errorf("(4) the endpoint received %d records, want exactly the %d previewed", n, len(previewed))
		}
		if strings.Contains(got, secret) {
			t.Error("(4) the planted value left the machine")
		}
		if identityID(t, s.Home) == "" {
			t.Error("(4) the confirmed upload created no identifier")
		}
	})
}

// human5Preflight is service:vendor-upload-endpoint's TEC-3 preflight: the
// endpoint input parses and the operator's authenticated no-op probe exits 0.
func human5Preflight(t *testing.T) *url.URL {
	t.Helper()
	raw := m5Input(t, svcVendorUpload, "DSH_SCENARIO_HUMAN5_ENDPOINT", "the vendor's upload endpoint URL")
	probe := m5Input(t, svcVendorUpload, "DSH_SCENARIO_HUMAN5_PROBE", "an authenticated no-op probe of the endpoint with the opted-in test account")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		m5Preflight(t, svcVendorUpload, fmt.Errorf("DSH_SCENARIO_HUMAN5_ENDPOINT %q is not an https URL: %v", raw, err))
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
		drive.eval(t, `[...document.querySelectorAll('#sp-upload li[data-seq] code')].map(c => c.textContent)`, &page)
		all = append(all, page...)
		var more bool
		drive.eval(t, `!!document.querySelector('#sp-upload .sp-upload-more')`, &more)
		if !more {
			return all
		}
		if err := drive.active(t).Click("#sp-upload .sp-upload-more"); err != nil {
			t.Fatalf("paging the preview: %v", err)
		}
		drive.awaitTrue(t, 30*time.Second, "the next preview page", fmt.Sprintf(`document.querySelectorAll('#sp-upload li[data-seq]').length && document.querySelector('#sp-upload li[data-seq] code').textContent !== %q`, page[0]))
	}
}

// human5Escaped is rec as it appears inside a JSON string of an upload body.
func human5Escaped(t *testing.T, rec string) string {
	t.Helper()
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Trim(string(b), `"`)
}

// human5Bodies is the number of OTLP log record bodies in capture, the upload
// requests' records, whether the capture holds the bodies raw or JSON-escaped.
func human5Bodies(capture string) int {
	compact := strings.Join(strings.Fields(capture), "")
	return max(strings.Count(compact, `"body":{"stringValue":`), strings.Count(compact, `\"body\":{\"stringValue\":`))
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

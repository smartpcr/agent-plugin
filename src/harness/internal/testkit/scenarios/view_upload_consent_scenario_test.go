//go:build scenario

package scenarios

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// view4Preview is the open upload preview in the feedback form.
const view4Preview = "#feedback-result #feedback-upload"

// TestNothingIsUploadedWithoutConsentAndAnUploadSurvivesAKill is DH-E-VIEW-4
// (docs/harness/areas/session-views.md; Stage 3.8, batch 50.9; M5-TC-13;
// DH-D-VIEW-9).
//
// Given the web profile on an empty home, a real browser, the upload endpoint
// with its opted-in test account, every request through service:tls-proxy, and a
// session in which a tool printed a planted secret. When (1) feedback is
// submitted with default settings; (2) session upload is turned on, feedback is
// submitted with the session attached and the preview declined, then accepted,
// and the host is killed while the upload runs, its first batch recorded as
// delivered; (3) the host is started again; (4) another upload is confirmed and
// the off-switch set while it runs. Then nothing reaches the endpoint from
// before the host first starts until the confirmation; (3) the upload resumes
// after the recorded watermark and the endpoint ends with exactly the previewed
// records, up to the feedback event, the planted value masked; (4) no request is
// made after the switch and the session shows the upload cancelled.
//
// Delivery is at least once (session-views.md): the batch in flight at the kill
// was sent but not recorded, so that one record, and no other, may come twice.
// The host sends a batch only once it has recorded the one before, so the kill
// waits for the second record. The watermark is read from the session's own log,
// between the kill and the restart, and covers at least the first record: the
// resumed records start right after it, and the log then ends the upload
// "completed" (P-273 (2)).
//
// TEC-3 preflight: the tls-proxy and chromium checks of the M5 sender scenarios
// and one authenticated no-op probe of the endpoint (DSH_SCENARIO_VIEW4_PROBE).
// An input the run lacks records "dropped (environment unavailable: <service>)"
// (D-M5-5) and a failing check "fail (preflight: <service>)"; neither skips.
//
// Cleanup: DSH_SCENARIO_VIEW4_CLEANUP (over {keep}) deletes the uploaded test
// records and the proxy's capture; the host is stopped and the home removed with
// the test.
//
// Inputs: DSH_VENDOR_UPLOAD_URL (the upload endpoint), the proxy inputs of
// DH-E-HOST-3, the DSH_SCENARIO_M5_ROUTE/MODEL/MODEL_HOST/LAYER route inputs,
// DSH_SCENARIO_VIEW4_LAYER (a layer over {endpoint} mounting a shell tool
// allowed to run without asking, host.otlplog and session.upload with maxBatchRecords 1, and pointing
// session-upload at the endpoint), DSH_SCENARIO_VIEW4_SECRET (a value the home's
// secret store holds), DSH_SCENARIO_VIEW4_PROBE and DSH_SCENARIO_VIEW4_CLEANUP.
//
//dsh:scenario DH-E-VIEW-4
func TestNothingIsUploadedWithoutConsentAndAnUploadSurvivesAKill(t *testing.T) {
	scenario.Run(t, "DH-E-VIEW-4", scenario.Needs{Bin: true, Deadline: time.Hour}, func(s *scenario.S) {
		m5Cleanup(t, s, "DSH_SCENARIO_VIEW4_CLEANUP", "deletes the uploaded test records and the proxy's capture; {keep} is true when the capture is kept")
		drive := m5Chromium(t, s)
		proxy := preflightTLSProxy(t)
		endpoint := vendorUploadPreflight(t, "DSH_VENDOR_UPLOAD_URL", "DSH_SCENARIO_VIEW4_PROBE")
		secret := need(t, "DSH_SCENARIO_VIEW4_SECRET", "the planted secret value the home's secret store holds")
		r := m5RouteInputs(t, s, proxy)
		upLayer := writeLayer(t, layerInput(t, "DSH_SCENARIO_VIEW4_LAYER", "a layer mounting the uploader with maxBatchRecords 1 and pointing session-upload at {endpoint}",
			map[string]string{"endpoint": endpoint.String()}))
		before := proxy.mark(t) // the preflights' own requests are behind it
		if v := dshIn(t, s, time.Minute, nil, "--version"); v.code == 0 {
			t.Logf("evidence: versions: %s", strings.TrimSpace(v.stdout))
		}
		h, origin := m5Launch(t, s, drive, proxy.env(), r.layer, upLayer)
		sid := drive.newSessionOn(t, origin, s.Workspace, r.route, r.model)
		if err := os.WriteFile(filepath.Join(s.Workspace, "planted.txt"), []byte(secret+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		m5Turn(t, drive, proxy, r, origin, sid, "Run the shell command: cat planted.txt")
		m5Turn(t, drive, proxy, r, origin, sid, "Say done.")

		received := func(mark int64) []string {
			t.Helper()
			got, err := human5Received(proxy.since(t, mark), endpoint)
			if err != nil {
				t.Fatalf("reading the endpoint's requests: %v", err)
			}
			return got
		}
		// arrive waits for n whole records; a request still being written to the
		// capture does not parse yet.
		arrive := func(step string, page *scenario.Browser, mark int64, n int) {
			t.Helper()
			if !pollUntil(time.Minute, 10*time.Millisecond, func() bool {
				got, err := human5Received(proxy.since(t, mark), endpoint)
				return err == nil && len(got) >= n
			}) {
				says, _ := scenario.Eval[string](page, `[...document.querySelectorAll('#notices, #feedback-result')].map((e) => e.id + JSON.stringify(e.dataset) + ' ' + e.innerText.slice(0, 300)).join(' | ')`)
				t.Fatalf("%s fewer than %d records reached the endpoint within a minute of the confirmation; the page says %q", step, n, says)
			}
		}
		preview := func(step string) []string {
			t.Helper()
			human5Submit(t, drive, origin, sid, true)
			drive.awaitTrue(t, time.Minute, step+" the preview", `document.querySelector('`+view4Preview+`')`)
			records := human5Previewed(t, drive)
			var count, digest string
			drive.eval(t, `document.querySelector('`+view4Preview+`').dataset.count || ''`, &count)
			drive.eval(t, `document.querySelector('`+view4Preview+`').dataset.digest || ''`, &digest)
			if count != fmt.Sprint(len(records)) || digest != human5Digest(records) {
				t.Errorf("%s the preview counts %s records with digest %s and lists %d with %s", step, count, digest, len(records), human5Digest(records))
			}
			return records
		}

		nothingYet := func(step string) {
			t.Helper()
			if got := view4Uploading(proxy.since(t, before), endpoint, r.hosts); len(got) > 0 {
				t.Errorf("%s requests reached the endpoint before consent: %v", step, got)
			}
		}
		nothingYet("(1) the start of the host and two turns:")

		// (1) Default feedback sends nothing.
		human5Submit(t, drive, origin, sid, false)
		drive.awaitTrue(t, time.Minute, "(1) the form's local-only notice", `document.querySelector('#feedback-result[data-sent="false"]')`)
		nothingYet("(1)")

		// (2) Upload on: the declined preview sends nothing either.
		drive.openSharing(t, origin)
		drive.toggleKind(t, origin, "sharing-session-upload-switch", "sharing-session-upload", "on")
		preview("(2) declined:")
		if err := drive.active(t).Click(view4Preview + "-cancel"); err != nil {
			t.Fatalf("(2) declining the preview: %v", err)
		}
		hold(t, time.Minute)
		nothingYet("(2) declined:")

		previewed := preview("(2)")
		view4EndsAtFeedback(t, previewed)
		if all := strings.Join(previewed, "\n"); strings.Contains(all, secret) || !strings.Contains(all, human5Mask) {
			t.Fatalf("(2) the preview shows the planted value, or no mask %s where the tool printed it; does the session have a shell tool that runs without asking?", human5Mask)
		}
		if len(previewed) < 3 {
			t.Fatalf("(2) the preview holds %d records, too few to be killed between two", len(previewed))
		}
		mark := proxy.mark(t)
		nothingYet("(2) before the confirmation:")
		t.Logf("evidence: uploads captured before consent: %d records, counted from before the host started", len(received(before)))
		if err := drive.active(t).Click(view4Preview + " button[type=submit]"); err != nil {
			t.Fatalf("(2) confirming the preview: %v", err)
		}
		arrive("(2)", drive.active(t), mark, 2)
		pid := rcCrash(t, h, s.Home)
		sent := received(mark)
		n := len(sent)
		if n >= len(previewed) || !slices.Equal(sent, previewed[:n]) {
			t.Fatalf("(2) at the kill of %d the endpoint held %d of the %d previewed records, want some of them, in order; is maxBatchRecords 1?", pid, n, len(previewed))
		}
		log := view4Log(t, s, sid)
		recorded, err := view4Through(previewed, log.delivered)
		if err != nil || log.authorised != 1 || len(log.ended) != 0 {
			t.Fatalf("(2) at the kill the log holds %+v, want one authorised upload not ended (%v)", log, err)
		}
		if recorded < 1 || recorded > n || recorded < n-1 {
			t.Fatalf("(2) at the kill the recorded watermark covers %d records and the endpoint held %d, want at least one recorded and at most the one in flight more", recorded, n)
		}

		// (3) The host resumes the upload by itself, after the watermark.
		restart := proxy.mark(t)
		_, origin = m5Launch(t, s, drive, proxy.env(), r.layer, upLayer)
		var resumed []string
		if !pollUntil(5*time.Minute, 500*time.Millisecond, func() bool {
			got, err := human5Received(proxy.since(t, restart), endpoint)
			resumed = got
			return err == nil && len(got) > 0 && got[len(got)-1] == previewed[len(previewed)-1]
		}) {
			t.Fatalf("(3) after the restart %d records arrived, not the last of the %d previewed", len(resumed), len(previewed))
		}
		hold(t, 30*time.Second)
		resumed = received(restart)
		if !slices.Equal(resumed, previewed[recorded:]) {
			t.Errorf("(3) the recorded watermark covered %d of %d records and %d arrived after the restart; want exactly those past it, in order", recorded, len(previewed), len(resumed))
		}
		log = view4Log(t, s, sid)
		if through, err := view4Through(previewed, log.delivered); err != nil || through != len(previewed) || log.authorised != 1 || !slices.Equal(log.ended, []string{"completed"}) {
			t.Errorf("(3) after the restart the log holds %+v, want the one upload delivered through its last record and ended completed (%v)", log, err)
		}
		if strings.Contains(proxy.since(t, mark), secret) {
			t.Error("(3) the planted value left the machine in the upload")
		}
		t.Logf("evidence: uploads captured after consent: %d previewed, %d before the kill, %d after the restart", len(previewed), n, len(resumed))
		t.Logf("evidence: upload log: watermark at the kill covers %d records; after the restart delivered through %v, ended %v", recorded, log.delivered, log.ended)

		// (4) The off-switch during another upload: a second page holds the switch.
		again := preview("(4)")
		page, mark := drive.active(t), proxy.mark(t)
		drive.tab(t)
		drive.openSharing(t, origin)
		if err := page.Click(view4Preview + " button[type=submit]"); err != nil {
			t.Fatalf("(4) confirming the preview: %v", err)
		}
		arrive("(4)", page, mark, 1)
		drive.toggleKind(t, origin, "sharing-off-switch", "sharing-off", "true")
		off := proxy.mark(t)
		if got := received(mark); len(got) >= len(again) {
			t.Fatalf("(4) all %d records had arrived when the switch was set; the switch stopped nothing", len(got))
		}
		hold(t, time.Minute)
		human5NothingArrives(t, proxy, off, endpoint, "(4) after the off-switch:")
		sideAwait(t, page, "(4) the session shows the upload cancelled", `document.querySelector('#feedback-result[data-state="cancelled"][data-sent="false"]')`)
	})
}

// view4Uploads is what a session's log says of its uploads: how many were
// authorised, each recorded watermark and each end reason, in log order.
type view4Uploads struct {
	authorised int
	delivered  []int64
	ended      []string
}

// view4Log reads session sid's upload events from the home's store, through
// `dsh session export`.
func view4Log(t *testing.T, s *scenario.S, sid string) view4Uploads {
	t.Helper()
	r := dshIn(t, s, time.Minute, nil, "session", "export", sid)
	if r.code != 0 {
		t.Fatalf("exporting %s exited %d: %s", sid, r.code, r.stderr)
	}
	var u view4Uploads
	for _, l := range exportLines(t, r.stdout) {
		kind, _ := l["type"].(string)
		if !strings.HasPrefix(kind, "session-upload/") {
			continue
		}
		var d struct {
			Through int64
			Reason  string
		}
		raw, _ := l["data"].(string)
		if err := json.Unmarshal([]byte(raw), &d); err != nil {
			t.Fatalf("the payload of %s at seq %v: %v", kind, l["seq"], err)
		}
		switch kind {
		case "session-upload/authorised":
			u.authorised++
		case "session-upload/delivered":
			u.delivered = append(u.delivered, d.Through)
		case "session-upload/ended":
			u.ended = append(u.ended, d.Reason)
		}
	}
	return u
}

// view4Through is how many of records the last watermark of delivered covers: 0
// when none was recorded. A watermark that falls back, or that is no record's
// seq, is an error.
func view4Through(records []string, delivered []int64) (int, error) {
	if len(delivered) == 0 {
		return 0, nil
	}
	if !slices.IsSorted(delivered) {
		return 0, fmt.Errorf("the watermark falls back: %v", delivered)
	}
	last := delivered[len(delivered)-1]
	for i, line := range records {
		var r struct{ Seq int64 }
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			return 0, err
		}
		if r.Seq == last {
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("the watermark %d is the seq of none of the %d records", last, len(records))
}

// view4Uploading are the URLs of the requests in capture that went to endpoint,
// or to its host by another path. A host the model route shares with the
// endpoint also takes the turns' requests, so there only endpoint's own path
// counts.
func view4Uploading(capture string, endpoint *url.URL, modelHosts []string) []string {
	var out []string
	for _, r := range capturedRequests(capture) {
		if r.u.Hostname() == endpoint.Hostname() &&
			(strings.TrimSuffix(r.u.Path, "/") == strings.TrimSuffix(endpoint.Path, "/") || !slices.Contains(modelHosts, r.u.Hostname())) {
			out = append(out, r.u.String())
		}
	}
	return out
}

// view4EndsAtFeedback checks that a preview's records rise by seq and end at the
// feedback event the form recorded.
func view4EndsAtFeedback(t *testing.T, records []string) {
	t.Helper()
	last, kind := int64(-1), ""
	for i, line := range records {
		var r struct {
			Seq  int64
			Type string
		}
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("(2) previewed record %d: %v", i+1, err)
		}
		if r.Seq <= last {
			t.Errorf("(2) previewed record %d has seq %d after %d", i+1, r.Seq, last)
		}
		last, kind = r.Seq, r.Type
	}
	if !strings.Contains(kind, "feedback") {
		t.Errorf("(2) the preview ends at a %q event, want the feedback event", kind)
	}
}

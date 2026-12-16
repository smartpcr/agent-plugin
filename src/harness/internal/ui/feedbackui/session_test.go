package feedbackui_test

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/feedbackui"
)

const sessionSecret = "sk-feedbackformABCDEFGHIJKLMN"

// formRig is the session feedback routes over newRig's session, C176 on the
// sharing gate pointed at an upload sink, and the owner as the only peer.
type formRig struct {
	rig
	up   *upload.Service
	sink *uploadsink.Sink
	base string
	web  *web.Routes
}

// newFormRig builds the rig; wrap, when given, is the C176 the form sees over
// the real one.
func newFormRig(t *testing.T, cfg upload.Config, wrap ...func(feedbackui.Uploads) feedbackui.Uploads) formRig {
	t.Helper()
	r := newRig(t)
	sink := uploadsink.New(t)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionUpload: {Enabled: true, Endpoint: sink.Endpoint(string(sharing.SessionUpload))},
	}}, nil)
	up, err := upload.New(upload.Options{Sessions: r.sessions, Folds: r.folds, Gate: gate,
		Exporter: otlplog.New(egresstest.New(t, sink.Origin()).Service()), Redactors: upload.NewRegistry(nil), Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(up.Close)
	d := r.deps
	var seen feedbackui.Uploads = up
	for _, w := range wrap {
		seen = w(seen)
	}
	d.Uploads = func() (feedbackui.Uploads, bool) { return seen, true }
	d.Identity = func(context.Context) string { return "inst-1" }
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true },
		Resolver: access.Stores{Sessions: r.q}})
	if _, err := routes.Handle(testkit.Tree(t), feedbackui.SessionRoutes(d)...); err != nil {
		t.Fatal(err)
	}
	return formRig{rig: r, up: up, sink: sink, base: "/sessions/" + r.sid + "/feedback/", web: routes}
}

// serve answers one same-origin htmx request; form, when set, is posted.
func serve(t *testing.T, routes *web.Routes, method, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	body := strings.NewReader("")
	if form != nil {
		form.Set(web.TokenField, "form-p1")
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

func (f formRig) serve(t *testing.T, method, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return serve(t, f.web, method, path, form)
}

// attr is the first value of attribute name in page, unescaped.
func attr(t *testing.T, page, name string) string {
	t.Helper()
	m := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `="([^"]*)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no %s in:\n%s", name, page)
	}
	return html.UnescapeString(m[1])
}

// consentOf is the confirmation form of a drawn preview.
func consentOf(t *testing.T, page string) url.Values {
	t.Helper()
	consent := url.Values{}
	for _, name := range []string{"through", "fingerprint", "digest", "destination"} {
		m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("the preview carries no %s:\n%s", name, page)
		}
		consent.Set(name, html.UnescapeString(m[1]))
	}
	return consent
}

// Scenario: the session feedback form sends only a confirmed upload (C182) --
// Given a session, C176 and an upload sink on loopback, When the owner submits
// feedback without and then with "attach session", exports, confirms a stale
// preview and then the drawn one, Then nothing reaches the sink before the
// confirmation, each export is the redacted records of the preview it was
// offered with (later events left out), the stale confirmation is refused,
// the result reports the upload as sending until it completes and only then
// as sent, naming exactly the authorised digest, and the sink got exactly the
// previewed records, the credential masked.
func TestSessionFeedbackSendsOnlyAConfirmedUpload(t *testing.T) {
	f := newFormRig(t, upload.Config{})
	plain := f.serve(t, http.MethodPost, f.base+"report", url.Values{"text": {"the diff view wraps"}})
	if plain.Code != http.StatusOK || !strings.Contains(plain.Body.String(), `data-sent="false"`) ||
		strings.Contains(plain.Body.String(), `class="sp-section sp-upload"`) {
		t.Fatalf("feedback without attach: %d\n%s", plain.Code, plain.Body)
	}
	plainExport := attr(t, plain.Body.String(), "href")
	plainPreview, err := f.up.Latest(bg, session.ID(f.sid))
	if err != nil {
		t.Fatal(err)
	}
	drawn := f.serve(t, http.MethodPost, f.base+"report", url.Values{"text": {"token " + sessionSecret + " leaked"}, "attach": {"on"}})
	page := drawn.Body.String()
	if drawn.Code != http.StatusOK || !strings.Contains(page, `action="`+f.base+`upload"`) || !strings.Contains(page, `id="feedback-upload"`) ||
		!strings.Contains(page, `hx-target="#feedback-result"`) || strings.Contains(page, `id="sp-upload"`) ||
		!strings.Contains(page, `data-sent="false"`) || strings.Contains(page, sessionSecret) || !strings.Contains(page, "inst-1") {
		t.Fatalf("feedback with attach draws no redacted preview to confirm: %d\n%s", drawn.Code, page)
	}
	consent := consentOf(t, page)
	latest, err := f.up.Latest(bg, session.ID(f.sid))
	if err != nil || consent.Get("digest") != latest.Digest || latest.Count <= plainPreview.Count {
		t.Fatalf("the drawn preview is not the latest (%v): %s vs %+v", err, consent.Get("digest"), latest)
	}

	// Each export is the preview it was offered with: the plain one leaves
	// out the later remark, and the drawn one the event appended below.
	for _, c := range []struct {
		link string
		want upload.Preview
	}{{plainExport, plainPreview}, {attr(t, page, "href"), latest}} {
		export := f.serve(t, http.MethodGet, c.link, nil)
		exported := decodeLines(t, export.Body.Bytes())
		if export.Code != http.StatusOK || strings.Contains(export.Body.String(), sessionSecret) ||
			len(exported) != c.want.Count || upload.Digest(exported) != c.want.Digest {
			t.Fatalf("the export of %s is not its redacted preview: %d, %d records\n%s", c.link, export.Code, len(exported), export.Body)
		}
		if _, err := f.svc.Record(bg, session.ID(f.sid), feedback.By{Principal: "owner"}, feedback.Remark{Text: "written after the preview"}); err != nil {
			t.Fatal(err)
		}
	}
	forged, _ := url.Parse(attr(t, page, "href"))
	q := forged.Query()
	q.Set("digest", "sha256:"+strings.Repeat("0", 64))
	forged.RawQuery = q.Encode()
	if got := f.serve(t, http.MethodGet, forged.String(), nil); got.Code != http.StatusConflict {
		t.Fatalf("an export naming another digest was not refused: %d\n%s", got.Code, got.Body)
	}

	stale := url.Values{}
	for k, v := range consent {
		stale[k] = v
	}
	stale.Set("digest", strings.Repeat("0", len(latest.Digest)))
	if got := f.serve(t, http.MethodPost, f.base+"upload", stale); got.Code != http.StatusConflict {
		t.Fatalf("a stale confirmation was not refused: %d\n%s", got.Code, got.Body)
	}
	if n := f.sink.Count(); n != 0 {
		t.Fatalf("%d requests before the confirmation", n)
	}

	// The result reloads from the status of exactly the confirmed upload.
	sent := f.serve(t, http.MethodPost, f.base+"upload", consent)
	poll := f.pollOf(t, consent)
	body := sent.Body.String()
	if sent.Code != http.StatusOK || !strings.Contains(body, `data-digest="`+latest.Digest+`"`) ||
		(strings.Contains(body, `data-sent="true"`) && !strings.Contains(body, `data-state="completed"`)) ||
		(strings.Contains(body, `data-sent="false"`) && attr(t, body, "hx-get") != poll) {
		t.Fatalf("the confirmation's result names no authorised digest, or reports sent before completion: %d\n%s", sent.Code, body)
	}
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	procwait.Until(ctx, t, func() bool {
		st, err := f.up.Status(bg, session.ID(f.sid))
		return err == nil && !st.Active()
	})
	done := f.serve(t, http.MethodGet, poll, nil)
	if b := done.Body.String(); done.Code != http.StatusOK || !strings.Contains(b, `data-sent="true"`) ||
		!strings.Contains(b, `data-state="completed"`) || !strings.Contains(b, `data-digest="`+latest.Digest+`"`) || strings.Contains(b, "hx-get") {
		t.Fatalf("the completed upload's status: %d\n%s", done.Code, b)
	}
	var got []upload.Record
	for _, req := range f.sink.Of(string(sharing.SessionUpload)) {
		if bytes.Contains(req.Body, []byte(sessionSecret)) {
			t.Fatal("the credential left the machine")
		}
		got = append(got, otlpRecords(t, req.Body)...)
	}
	if len(got) != latest.Count || upload.Digest(got) != latest.Digest {
		t.Fatalf("the sink got %d records, want exactly the %d confirmed", len(got), latest.Count)
	}
}

// An upload the endpoint refuses is never reported sent: the result ends
// failed, attaches nothing and stops reloading.
func TestSessionFeedbackReportsAFailedUpload(t *testing.T) {
	f := newFormRig(t, upload.Config{MaxAttempts: 1, RetryBackoff: time.Millisecond})
	f.sink.SetStatus(http.StatusInternalServerError)
	drawn := f.serve(t, http.MethodPost, f.base+"report", url.Values{"text": {"attach this"}, "attach": {"on"}})
	if drawn.Code != http.StatusOK {
		t.Fatalf("report: %d\n%s", drawn.Code, drawn.Body)
	}
	consent := consentOf(t, drawn.Body.String())
	sent := f.serve(t, http.MethodPost, f.base+"upload", consent)
	poll := f.pollOf(t, consent)
	if sent.Code != http.StatusOK || strings.Contains(sent.Body.String(), `data-sent="true"`) {
		t.Fatalf("the confirmation reported delivery before it happened: %d\n%s", sent.Code, sent.Body)
	}
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	procwait.Until(ctx, t, func() bool {
		st, err := f.up.Status(bg, session.ID(f.sid))
		return err == nil && !st.Active()
	})
	ended := f.serve(t, http.MethodGet, poll, nil)
	if b := ended.Body.String(); ended.Code != http.StatusOK || !strings.Contains(b, `data-sent="false"`) ||
		!strings.Contains(b, `data-state="failed"`) || strings.Contains(b, "data-digest") || strings.Contains(b, "hx-get") ||
		!strings.Contains(b, "did not finish") {
		t.Fatalf("the failed upload's status: %d\n%s", ended.Code, b)
	}
	if f.sink.Count() == 0 {
		t.Fatal("the endpoint saw no attempt")
	}
}

// The status a feedback result reloads from is that of the upload it
// confirmed: once another upload of the session replaced a failed one -- the
// identical preview authorised again, or the panel's with another digest --
// the feedback result reads replaced, never the other upload's digest or
// completion, and stops reloading; a status naming no upload is refused.
func TestSessionFeedbackStatusIsOfTheConfirmedUpload(t *testing.T) {
	f := newFormRig(t, upload.Config{MaxAttempts: 1, RetryBackoff: time.Millisecond})
	f.sink.SetStatus(http.StatusInternalServerError)
	drawn := f.serve(t, http.MethodPost, f.base+"report", url.Values{"text": {"attach this"}, "attach": {"on"}})
	consent := consentOf(t, drawn.Body.String())
	if sent := f.serve(t, http.MethodPost, f.base+"upload", consent); sent.Code != http.StatusOK {
		t.Fatalf("confirmation: %d\n%s", sent.Code, sent.Body)
	}
	poll := f.pollOf(t, consent)
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	ended := func() bool {
		st, err := f.up.Status(bg, session.ID(f.sid))
		return err == nil && !st.Active()
	}
	procwait.Until(ctx, t, ended)
	replaced := func(why string, b string, code int) {
		t.Helper()
		if code != http.StatusOK || !strings.Contains(b, `data-state="replaced"`) || !strings.Contains(b, `data-sent="false"`) ||
			strings.Contains(b, "data-digest") || strings.Contains(b, "hx-get") || !strings.Contains(b, "replaced the one you confirmed") {
			t.Fatalf("the first upload's status after %s: %d\n%s", why, code, b)
		}
	}

	// The identical preview authorised again is another upload: the first's
	// status never reads as its completion.
	f.sink.SetStatus(http.StatusOK)
	through, err := strconv.ParseInt(consent.Get("through"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	same, err := f.up.Preview(bg, session.ID(f.sid), event.Seq(through))
	if err != nil || same.Digest != consent.Get("digest") || same.Fingerprint != consent.Get("fingerprint") {
		t.Fatalf("the preview again is not the confirmed one (%v)", err)
	}
	if _, err := f.up.Authorise(bg, same); err != nil {
		t.Fatal(err)
	}
	procwait.Until(ctx, t, ended)
	if st, _ := f.up.Status(bg, session.ID(f.sid)); st.Reason != upload.Completed || st.Digest != same.Digest {
		t.Fatalf("the identical preview's upload: %+v", st)
	}
	again := f.pollOf(t, consent)
	if again == poll {
		t.Fatalf("two authorisations of the same preview share the status %s", poll)
	}
	got := f.serve(t, http.MethodGet, poll, nil)
	replaced("the identical preview's upload completed", got.Body.String(), got.Code)
	if b := f.serve(t, http.MethodGet, again, nil).Body.String(); !strings.Contains(b, `data-state="completed"`) || !strings.Contains(b, `data-sent="true"`) {
		t.Fatalf("the identical preview's own status: %s", b)
	}

	// So is an upload of another preview (the panel's, with another digest).
	if _, err := f.svc.Record(bg, session.ID(f.sid), feedback.By{Principal: "owner"}, feedback.Remark{Text: "after the first"}); err != nil {
		t.Fatal(err)
	}
	next, err := f.up.Latest(bg, session.ID(f.sid))
	if err != nil || next.Digest == consent.Get("digest") {
		t.Fatalf("the second preview has the first's digest (%v)", err)
	}
	if _, err := f.up.Authorise(bg, next); err != nil {
		t.Fatal(err)
	}
	procwait.Until(ctx, t, ended)
	if st, _ := f.up.Status(bg, session.ID(f.sid)); st.Reason != upload.Completed || st.Digest != next.Digest {
		t.Fatalf("the second upload: %+v", st)
	}

	got = f.serve(t, http.MethodGet, poll, nil)
	if strings.Contains(got.Body.String(), next.Digest) {
		t.Fatalf("the first upload's status names the other upload's digest:\n%s", got.Body)
	}
	replaced("another preview's upload completed", got.Body.String(), got.Code)
	if bare := f.serve(t, http.MethodGet, f.base+"upload", nil); bare.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a status naming no upload: %d\n%s", bare.Code, bare.Body)
	}
}

// endUnrecorded is C176 whose Status, once set, reports what Status reports
// when the uploader stopped but its end could not be appended: the log's
// active phase with Unrecorded naming the end it reached.
type endUnrecorded struct {
	feedbackui.Uploads
	set *atomic.Bool
}

func (u endUnrecorded) Status(ctx context.Context, id session.ID) (upload.State, error) {
	st, err := u.Uploads.Status(ctx, id)
	if err == nil && u.set.Load() && st.Active() {
		st.Unrecorded = upload.Completed
	}
	return st, err
}

// An upload that stopped with its end unrecorded is neither reported sending
// (it would reload forever) nor sent: the result names the persistence error
// and the end it reached, and stops reloading.
func TestSessionFeedbackReportsAnUnrecordedEnd(t *testing.T) {
	var set atomic.Bool
	f := newFormRig(t, upload.Config{MaxBatchRecords: 64, FlushInterval: time.Hour},
		func(u feedbackui.Uploads) feedbackui.Uploads { return endUnrecorded{Uploads: u, set: &set} })
	drawn := f.serve(t, http.MethodPost, f.base+"report", url.Values{"text": {"attach this"}, "attach": {"on"}})
	consent := consentOf(t, drawn.Body.String())
	sent := f.serve(t, http.MethodPost, f.base+"upload", consent)
	poll := f.pollOf(t, consent)
	if b := sent.Body.String(); sent.Code != http.StatusOK || attr(t, b, "hx-get") != poll || !strings.Contains(b, `data-sent="false"`) {
		t.Fatalf("the running upload's result: %d\n%s", sent.Code, b)
	}
	set.Store(true)
	got := f.serve(t, http.MethodGet, poll, nil)
	if b := got.Body.String(); got.Code != http.StatusOK || !strings.Contains(b, `data-state="unrecorded"`) ||
		!strings.Contains(b, `data-unrecorded="completed"`) || !strings.Contains(b, `data-sent="false"`) ||
		strings.Contains(b, "hx-get") || !strings.Contains(b, "could not be saved") {
		t.Fatalf("the unrecorded end's status: %d\n%s", got.Code, b)
	}
}

// noUploads is a C176 that fails the test when the form reads it.
type noUploads struct{ t *testing.T }

func (u noUploads) fail(call string) error {
	u.t.Errorf("the form called %s for a remark not yet in the log", call)
	return context.Canceled
}
func (u noUploads) Status(context.Context, session.ID) (upload.State, error) {
	return upload.State{}, u.fail("Status")
}
func (u noUploads) Preview(context.Context, session.ID, event.Seq) (upload.Preview, error) {
	return upload.Preview{}, u.fail("Preview")
}
func (u noUploads) Latest(context.Context, session.ID) (upload.Preview, error) {
	return upload.Preview{}, u.fail("Latest")
}
func (u noUploads) Records(context.Context, upload.Preview, upload.Page) ([]upload.Record, error) {
	return nil, u.fail("Records")
}
func (u noUploads) Authorise(context.Context, upload.Preview) (upload.State, error) {
	return upload.State{}, u.fail("Authorise")
}

// Feedback on a session another process holds is filed for that holder
// (pending): the result says so and names the request, and offers neither a
// preview, an export nor a confirmation, since none would hold the remark.
func TestSessionFeedbackPendingOffersNoUpload(t *testing.T) {
	hm := temphome.New(t)
	holderStore, err := sqlite.OpenHome(bg, hm)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holderStore.Close(bg) })
	holder := cordis.New()
	t.Cleanup(holder.Dispose)
	// The holder's store hides its request table: it never applies the remark.
	held, err := session.NewService(holder, struct{ store.Store }{holderStore}, session.Config{Folder: views.New()}).
		Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "S"}, Scope: scope.Key{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Flush(bg); err != nil {
		t.Fatal(err)
	}

	st, err := sqlite.OpenHome(bg, hm)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	root := cordis.New()
	t.Cleanup(root.Dispose)
	reg := views.New()
	svc, err := feedback.New(reg, session.NewService(root, st, session.Config{Folder: reg}), feedback.Config{})
	if err != nil {
		t.Fatal(err)
	}
	d := feedbackui.Deps{Service: func() (*feedback.Service, bool) { return svc, true },
		Uploads: func() (feedbackui.Uploads, bool) { return noUploads{t}, true }}
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true },
		Resolver: access.Stores{Sessions: query.New(st)}})
	if _, err := routes.Handle(testkit.Tree(t), feedbackui.SessionRoutes(d)...); err != nil {
		t.Fatal(err)
	}
	got := serve(t, routes, http.MethodPost, "/sessions/S/feedback/report", url.Values{"text": {"while held"}, "attach": {"on"}})
	b := got.Body.String()
	if got.Code != http.StatusOK || !strings.Contains(b, `data-outcome="pending"`) || attr(t, b, "data-request") == "" ||
		!strings.Contains(b, "waiting for the window") || strings.Contains(b, "feedback-export") || strings.Contains(b, "sp-upload") {
		t.Fatalf("pending feedback: %d\n%s", got.Code, b)
	}
}

// decodeLines reads an export: one record per line.
func decodeLines(t *testing.T, b []byte) []upload.Record {
	t.Helper()
	var out []upload.Record
	for _, line := range bytes.Split(bytes.TrimSuffix(b, []byte("\n")), []byte("\n")) {
		var rec upload.Record
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("export line %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

// otlpRecords reads the records of one OTLP log request the sink got.
func otlpRecords(t *testing.T, body []byte) []upload.Record {
	t.Helper()
	var env struct {
		ResourceLogs []struct {
			ScopeLogs []struct {
				LogRecords []struct {
					Body struct {
						StringValue string `json:"stringValue"`
					} `json:"body"`
				} `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("request body: %v", err)
	}
	var out []upload.Record
	for _, rl := range env.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			for _, lr := range sl.LogRecords {
				var rec upload.Record
				if err := json.Unmarshal([]byte(lr.Body.StringValue), &rec); err != nil {
					t.Fatalf("record %q: %v", lr.Body.StringValue, err)
				}
				out = append(out, rec)
			}
		}
	}
	return out
}

// pollOf is the status URL of the session's latest upload, the one consent
// confirmed: consent's boundary, fingerprint, digest and destination, and the
// upload's authorisation.
func (f formRig) pollOf(t *testing.T, consent url.Values) string {
	t.Helper()
	st, err := f.up.Status(bg, session.ID(f.sid))
	if err != nil || st.Phase == upload.PhaseNone || st.Digest != consent.Get("digest") {
		t.Fatalf("no upload of the confirmed preview: %+v (%v)", st, err)
	}
	q := url.Values{"authorisation": {strconv.FormatInt(int64(st.Authorisation), 10)}}
	for _, k := range []string{"through", "fingerprint", "digest", "destination"} {
		q.Set(k, consent.Get(k))
	}
	return f.base + "upload?" + q.Encode()
}

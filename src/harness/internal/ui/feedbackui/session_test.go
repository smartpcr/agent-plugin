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
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/uploadsink"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/feedbackui"
)

const sessionSecret = "sk-feedbackformABCDEFGHIJKLMN"

// Scenario: the session feedback form sends only a confirmed upload (C182) --
// Given a session, C176 and an upload sink on loopback, When the owner submits
// feedback without and then with "attach session", exports, confirms a stale
// preview and then the drawn one, Then nothing reaches the sink before the
// confirmation, the export is the preview's redacted records, the stale
// confirmation is refused, and afterwards the result names exactly the
// authorised digest and the sink got exactly the previewed records, the
// credential masked.
func TestSessionFeedbackSendsOnlyAConfirmedUpload(t *testing.T) {
	r := newRig(t)
	sink := uploadsink.New(t)
	gate := sharing.New(sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{
		sharing.SessionUpload: {Enabled: true, Endpoint: sink.Endpoint(string(sharing.SessionUpload))},
	}}, nil)
	up, err := upload.New(upload.Options{Sessions: r.sessions, Folds: r.folds, Gate: gate,
		Exporter: otlplog.New(egresstest.New(t, sink.Origin()).Service()), Redactors: upload.NewRegistry(nil)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(up.Close)
	d := r.deps
	d.Uploads = func() (feedbackui.Uploads, bool) { return up, true }
	d.Identity = func(context.Context) string { return "inst-1" }
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true },
		Resolver: access.Stores{Sessions: r.q}})
	if _, err := routes.Handle(testkit.Tree(t), feedbackui.SessionRoutes(d)...); err != nil {
		t.Fatal(err)
	}
	serve := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		var body *strings.Reader
		if form != nil {
			form.Set(web.TokenField, "form-p1")
			body = strings.NewReader(form.Encode())
		} else {
			body = strings.NewReader("")
		}
		req := httptest.NewRequest(method, path, body)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		return rec
	}
	base := "/sessions/" + r.sid + "/feedback/"

	plain := serve(http.MethodPost, base+"report", url.Values{"text": {"the diff view wraps"}})
	if plain.Code != http.StatusOK || !strings.Contains(plain.Body.String(), `data-sent="false"`) ||
		!strings.Contains(plain.Body.String(), `id="feedback-export"`) || strings.Contains(plain.Body.String(), `id="sp-upload"`) {
		t.Fatalf("feedback without attach: %d\n%s", plain.Code, plain.Body)
	}
	drawn := serve(http.MethodPost, base+"report", url.Values{"text": {"token " + sessionSecret + " leaked"}, "attach": {"on"}})
	page := drawn.Body.String()
	if drawn.Code != http.StatusOK || !strings.Contains(page, `action="`+base+`upload"`) ||
		!strings.Contains(page, `data-sent="false"`) || strings.Contains(page, sessionSecret) || !strings.Contains(page, "inst-1") {
		t.Fatalf("feedback with attach draws no redacted preview to confirm: %d\n%s", drawn.Code, page)
	}
	consent := url.Values{}
	for _, name := range []string{"through", "fingerprint", "digest", "destination"} {
		m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(page)
		if m == nil {
			t.Fatalf("the preview carries no %s:\n%s", name, page)
		}
		consent.Set(name, html.UnescapeString(m[1]))
	}
	latest, err := up.Latest(bg, session.ID(r.sid))
	if err != nil || consent.Get("digest") != latest.Digest {
		t.Fatalf("the drawn preview is not the latest (%v): %s vs %+v", err, consent.Get("digest"), latest)
	}

	export := serve(http.MethodGet, base+"export", nil)
	exported := decodeLines(t, export.Body.Bytes())
	if export.Code != http.StatusOK || strings.Contains(export.Body.String(), sessionSecret) ||
		len(exported) != latest.Count || upload.Digest(exported) != latest.Digest {
		t.Fatalf("the export is not the redacted preview: %d, %d records\n%s", export.Code, len(exported), export.Body)
	}
	stale := url.Values{}
	for k, v := range consent {
		stale[k] = v
	}
	stale.Set("digest", strings.Repeat("0", len(latest.Digest)))
	if got := serve(http.MethodPost, base+"upload", stale); got.Code != http.StatusConflict {
		t.Fatalf("a stale confirmation was not refused: %d\n%s", got.Code, got.Body)
	}
	if n := sink.Count(); n != 0 {
		t.Fatalf("%d requests before the confirmation", n)
	}

	sent := serve(http.MethodPost, base+"upload", consent)
	if sent.Code != http.StatusOK || !strings.Contains(sent.Body.String(), `data-sent="true"`) ||
		!strings.Contains(sent.Body.String(), `data-digest="`+latest.Digest+`"`) {
		t.Fatalf("the confirmation's result names no authorised digest: %d\n%s", sent.Code, sent.Body)
	}
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	procwait.Until(ctx, t, func() bool {
		st, err := up.Status(bg, session.ID(r.sid))
		return err == nil && !st.Active()
	})
	var got []upload.Record
	for _, req := range sink.Of(string(sharing.SessionUpload)) {
		if bytes.Contains(req.Body, []byte(sessionSecret)) {
			t.Fatal("the credential left the machine")
		}
		got = append(got, otlpRecords(t, req.Body)...)
	}
	if len(got) != latest.Count || upload.Digest(got) != latest.Digest {
		t.Fatalf("the sink got %d records, want exactly the %d confirmed", len(got), latest.Count)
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

package sessionpanel_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// stubUploads is C176 over one fixed preview of s1 and its records.
type stubUploads struct {
	p                     upload.Preview
	recs                  []upload.Record
	latestErr, recordsErr error
	pages                 []upload.Page
	authorised            []upload.Preview
}

func (s *stubUploads) Latest(_ context.Context, id session.ID) (upload.Preview, error) {
	if s.latestErr != nil {
		return upload.Preview{}, s.latestErr
	}
	p := s.p
	p.Session = id
	return p, nil
}

func (s *stubUploads) Preview(ctx context.Context, id session.ID, through event.Seq) (upload.Preview, error) {
	if through != s.p.Through {
		return upload.Preview{}, herr.New(upload.ReasonInvalid, "stub: another through")
	}
	return s.Latest(ctx, id)
}

func (s *stubUploads) Records(_ context.Context, _ upload.Preview, pg upload.Page) ([]upload.Record, error) {
	s.pages = append(s.pages, pg)
	if s.recordsErr != nil {
		return nil, s.recordsErr
	}
	return s.recs[min(pg.Offset, len(s.recs)):], nil
}

func (s *stubUploads) Authorise(_ context.Context, p upload.Preview) (upload.State, error) {
	s.authorised = append(s.authorised, p)
	return upload.State{}, nil
}

func stubPreview() *stubUploads {
	return &stubUploads{
		p: upload.Preview{Through: 2, Fingerprint: "redactors:sha256:ab", Digest: "sha256:cd", Count: 3, Destination: "https://upload.example/v1/logs"},
		recs: []upload.Record{
			{Seq: 0, Type: "turn/user-message", Time: 1700000000000, Payload: []byte(`{"text":"first <one>"}`)},
			{Seq: 1, Type: "turn/user-message", Time: 1700000000001, Withheld: true},
			{Seq: 2, Type: "turn/user-message", Time: 1700000000002, Payload: []byte(`{"text":"last"}`)},
		},
	}
}

// TestWithUploadsServesTheServicePreview: over C176, the upload section draws
// the service's latest preview, its records and the installation identifier;
// a page is drawn only while the preview the form names still matches; the
// confirm hands Authorise exactly that preview; and a failing service answers
// 409 naming its reason.
func TestWithUploadsServesTheServicePreview(t *testing.T) {
	s := stubPreview()
	d := local().WithUploads(func() (sessionpanel.Uploads, bool) { return s, true },
		func(context.Context) string { return "inst-7" })
	srv := serve(t, d)

	code, body := get(t, srv, "/sessions/s1/panel/upload", "en")
	if code != http.StatusOK {
		t.Fatalf("upload preview: %d: %s", code, body)
	}
	for _, want := range []string{`data-digest="sha256:cd"`, `data-count="3"`, "<code>inst-7</code>", `data-seq="0"`, "first \\u003cone\\u003e",
		`data-seq="1" data-type="turn/user-message" data-withheld`, `action="/sessions/s1/panel/upload"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the section lacks %q:\n%s", want, body)
		}
	}
	if len(s.pages) != 1 || s.pages[0] != (upload.Page{Offset: 0, Limit: sessionpanel.UploadPage}) {
		t.Errorf("records read %+v, want the first page", s.pages)
	}
	if _, body := get(t, srv, "/sessions/s1/panel/upload?via=feedback", "en"); !strings.Contains(body, `action="/sessions/s1/feedback/upload"`) ||
		!strings.Contains(body, `id="`+sessionpanel.FeedbackUploadID+`"`) {
		t.Errorf("the section via the feedback form confirms elsewhere:\n%s", body)
	}

	q := url.Values{"through": {"2"}, "fingerprint": {s.p.Fingerprint}, "digest": {s.p.Digest}, "destination": {s.p.Destination}, "offset": {"2"}, "via": {"feedback"}}
	code, body = get(t, srv, "/sessions/s1/panel/upload/records?"+q.Encode(), "en")
	if code != http.StatusOK || !strings.Contains(body, `data-seq="2"`) || strings.Contains(body, `data-seq="0"`) || !strings.Contains(body, "sp-upload-prev") {
		t.Errorf("page from 2: %d:\n%s", code, body)
	}
	for name, bad := range map[string]url.Values{
		"digest":      {"digest": {"sha256:other"}},
		"fingerprint": {"fingerprint": {"redactors:sha256:other"}},
		"destination": {"destination": {"https://elsewhere.example"}},
		"through":     {"through": {"1"}},
	} {
		stale := url.Values{}
		for k, v := range q {
			stale[k] = v
		}
		for k, v := range bad {
			stale[k] = v
		}
		if code, _ := get(t, srv, "/sessions/s1/panel/upload/records?"+stale.Encode(), "en"); code != http.StatusConflict {
			t.Errorf("a page with another %s answers %d, want 409", name, code)
		}
	}
	if code, _ := get(t, srv, "/sessions/s1/panel/upload/records?through=x&offset=0&fingerprint=f&digest=d", "en"); code != http.StatusBadRequest {
		t.Errorf("a page with no through answers %d, want 400", code)
	}

	form := url.Values{"through": {"2"}, "fingerprint": {s.p.Fingerprint}, "digest": {s.p.Digest}, "destination": {s.p.Destination}}
	if code := confirm(t, srv, form); code >= 400 {
		t.Fatalf("confirming answers %d", code)
	}
	want := upload.Preview{Session: "s1", Through: 2, Fingerprint: s.p.Fingerprint, Digest: s.p.Digest, Destination: s.p.Destination}
	if len(s.authorised) != 1 || s.authorised[0].Session != want.Session || s.authorised[0].Through != want.Through ||
		s.authorised[0].Fingerprint != want.Fingerprint || s.authorised[0].Digest != want.Digest || s.authorised[0].Destination != want.Destination {
		t.Fatalf("Authorise got %+v, want %+v", s.authorised, want)
	}

	s.latestErr = herr.New(upload.ReasonUnavailable, "stub: session-upload is off")
	if code, _ := get(t, srv, "/sessions/s1/panel/upload", "en"); code != http.StatusConflict {
		t.Errorf("a failing Latest answers %d, want 409", code)
	}
	s.latestErr, s.recordsErr = nil, errors.New("stub: records")
	if _, err := d.Upload(context.Background(), "s1"); !errors.Is(err, s.recordsErr) {
		t.Errorf("a failing Records: %v", err)
	}
}

// TestWithUploadsWithNoService: with no C176 loaded every upload call fails as
// unavailable and nothing is authorised; a nil identity draws the "created
// when you send" note.
func TestWithUploadsWithNoService(t *testing.T) {
	d := local().WithUploads(func() (sessionpanel.Uploads, bool) { return nil, false }, nil)
	ctx := context.Background()
	c := sessionpanel.UploadConsent{Through: 2, Fingerprint: "f", Digest: "d"}
	if _, err := d.Upload(ctx, "s1"); !herr.Has(err, upload.ReasonUnavailable) {
		t.Errorf("Upload: %v", err)
	}
	if _, err := d.Page(ctx, "s1", c, 0); !herr.Has(err, upload.ReasonUnavailable) {
		t.Errorf("Page: %v", err)
	}
	if err := d.Authorise(ctx, "s1", c); !herr.Has(err, upload.ReasonUnavailable) {
		t.Errorf("Authorise: %v", err)
	}
	if p := d.Build(ctx, ui.Req{Lang: "en", Principal: ui.Principal{Kind: access.KindOwner}}, "s1"); p.Upload != nil {
		t.Error("a panel with no upload service draws an upload section")
	}

	s := stubPreview()
	d = local().WithUploads(func() (sessionpanel.Uploads, bool) { return s, true }, nil)
	if _, err := d.Page(ctx, "s1", sessionpanel.UploadConsent{Through: 9, Fingerprint: "f", Digest: "d"}, 0); !herr.Has(err, upload.ReasonInvalid) {
		t.Errorf("a Preview that fails: %v", err)
	}
	pv, err := d.Upload(ctx, "s1")
	if err != nil || pv.Identity != "" {
		t.Fatalf("Upload with no identity: %+v, %v", pv, err)
	}
	html, err := sessionpanel.UploadSection(ui.Req{Lang: "en", FormToken: "tok"}, "s1", pv, "")
	if err != nil || !strings.Contains(string(html.HTML()), "sp-upload-identity") || !strings.Contains(string(html.HTML()), `value="tok"`) {
		t.Fatalf("UploadSection: %v\n%s", err, html.HTML())
	}
}

// UploadFrom draws a preview's facts and each record's canonical body;
// Consent is the preview a form names, as Authorise takes it.
func TestUploadFromAndConsent(t *testing.T) {
	s := stubPreview()
	pv := sessionpanel.UploadFrom(s.p, s.recs)
	if pv.Through != 2 || pv.Count != 3 || pv.Digest != s.p.Digest || pv.Fingerprint != s.p.Fingerprint || pv.Destination != s.p.Destination || len(pv.Records) != 3 {
		t.Fatalf("UploadFrom: %+v", pv)
	}
	if r := pv.Records[1]; r.Seq != 1 || !r.Withheld || r.Body != string(s.recs[1].Canonical()) {
		t.Errorf("withheld record drawn %+v", r)
	}
	c := sessionpanel.UploadConsent{Through: pv.Through, Fingerprint: pv.Fingerprint, Digest: pv.Digest, Destination: pv.Destination}
	if got := sessionpanel.Consent("s1", c); got.Session != "s1" || got.Through != 2 || got.Fingerprint != c.Fingerprint || got.Digest != c.Digest || got.Destination != c.Destination {
		t.Errorf("Consent: %+v", got)
	}
	html, err := sessionpanel.HTML(ui.Req{Lang: "en"}, sessionpanel.Panel{Session: "s1"})
	if err != nil || !strings.Contains(string(html.HTML()), `data-session="s1"`) {
		t.Errorf("HTML: %v\n%s", err, html.HTML())
	}
}

package sessionpanel_test

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// preview is an upload preview of n records through seq n, drawing the first
// shown of them; record 7 is withheld by a redactor.
func preview(n, shown int) sessionpanel.UploadPreview {
	pv := sessionpanel.UploadPreview{Through: int64(n), Fingerprint: "redactors:sha256:5d41402abc4b2a76", Count: n,
		Digest: "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08", Destination: "https://upload.example/v1/logs"}
	for i := 1; i <= shown; i++ {
		r := sessionpanel.UploadRecord{Seq: int64(i), Type: "turn/user-message",
			Body: fmt.Sprintf(`{"seq":%d,"type":"turn/user-message","time":1700000000000,"payload":{"text":"step <%d>"}}`, i, i)}
		if i == 7 {
			r.Withheld = true
			r.Body = `{"seq":7,"type":"turn/user-message","time":1700000000000,"withheld":true}`
		}
		pv.Records = append(pv.Records, r)
	}
	return pv
}

// uploading is local() offering pv and recording each consent Authorise gets;
// refuse, when set, is what Authorise answers.
func uploading(pv sessionpanel.UploadPreview, got *[]sessionpanel.UploadConsent, refuse error) sessionpanel.Deps {
	d := local()
	d.Upload = func(context.Context, session.ID) (sessionpanel.UploadPreview, error) { return pv, nil }
	d.Authorise = func(_ context.Context, id session.ID, c sessionpanel.UploadConsent) error {
		if id != "s1" {
			return fmt.Errorf("authorised %s", id)
		}
		*got = append(*got, c)
		return refuse
	}
	d.Page = func(_ context.Context, _ session.ID, c sessionpanel.UploadConsent, offset int) (sessionpanel.UploadPreview, error) {
		if c.Through != pv.Through || c.Fingerprint != pv.Fingerprint || c.Digest != pv.Digest || c.Destination != pv.Destination {
			return sessionpanel.UploadPreview{}, herr.New(upload.ReasonChanged, "upload: not the fixed preview")
		}
		all := preview(pv.Count, pv.Count).Records
		out := pv
		out.Records = all[min(offset, len(all)):min(len(all), offset+sessionpanel.UploadPage)]
		return out, nil
	}
	return d
}

// TestUploadPanelShowsTheDigest is Stage 3.2's "Upload panel shows the
// digest": given a preview of 30 records, the session panel drawn for the
// owner equals testdata/upload_panel.golden, with every record, the count, the
// digest and the "send exactly this" button carrying that preview.
func TestUploadPanelShowsTheDigest(t *testing.T) {
	pv := preview(30, 30)
	var got []sessionpanel.UploadConsent
	code, body := get(t, serve(t, uploading(pv, &got, nil)), "/sessions/s1/panel", "en")
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	golden.Assert(t, "upload_panel", body)
	if n := strings.Count(body, "<li data-seq="); n != 30 {
		t.Errorf("the panel lists %d records, want 30", n)
	}
	for _, want := range []string{`id="sp-upload"`, `<dd>30</dd>`, "<code>" + pv.Digest + "</code>", "Send exactly this",
		`name="digest" value="` + pv.Digest + `"`, `name="through" value="30"`, `name="fingerprint" value="` + pv.Fingerprint + `"`,
		`action="/sessions/s1/panel/upload"`, "step &lt;3&gt;", "data-withheld"} {
		if !strings.Contains(body, want) {
			t.Errorf("the upload section lacks %q", want)
		}
	}
	if strings.Contains(body, "sp-upload-more") {
		t.Errorf("a preview drawn whole counts more records")
	}
	if len(got) != 0 {
		t.Errorf("drawing the panel authorised %+v", got)
	}
}

// TestUploadPanelOmission: a preview larger than its drawn page counts the
// rest; a reader who is not the owner, a preview that fails and a panel with
// no Authorise draw no upload section.
func TestUploadPanelOmission(t *testing.T) {
	var got []sessionpanel.UploadConsent
	d := uploading(preview(130, 100), &got, nil)
	owner := ui.Req{Lang: "en", Principal: ui.Principal{Kind: access.KindOwner}}
	if p := d.Build(context.Background(), owner, "s1"); p.Upload == nil {
		t.Fatal("the owner is offered no upload section")
	}
	_, body := get(t, serve(t, d), "/sessions/s1/panel", "en")
	if !strings.Contains(body, "and 30 more records") {
		t.Errorf("the records past the page are not counted:\n%s", body)
	}
	if p := d.Build(context.Background(), ui.Req{Lang: "en", Principal: ui.Principal{Kind: "member", ID: "p1"}}, "s1"); p.Upload != nil {
		t.Error("a reader who is not the owner is offered the upload")
	}
	failing := d
	failing.Upload = func(context.Context, session.ID) (sessionpanel.UploadPreview, error) {
		return sessionpanel.UploadPreview{}, fmt.Errorf("no session-upload sender")
	}
	if p := failing.Build(context.Background(), owner, "s1"); p.Upload != nil {
		t.Error("a preview that fails draws an upload section")
	}
	none := d
	none.Authorise = nil
	if p := none.Build(context.Background(), owner, "s1"); p.Upload != nil {
		t.Error("a panel that cannot authorise draws an upload section")
	}
	srvNone := serve(t, none)
	if code := confirm(t, srvNone, url.Values{"through": {"30"}, "fingerprint": {"f"}, "digest": {"d"}}); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Errorf("the upload route answers %d with no Authorise", code)
	}

	// A truncated preview with no pager draws neither the section nor a link
	// to an unregistered page, and neither upload route is served.
	unpaged := d
	unpaged.Page = nil
	if p := unpaged.Build(context.Background(), owner, "s1"); p.Upload != nil {
		t.Error("a panel that cannot page its preview draws an upload section")
	}
	srvUnpaged := serve(t, unpaged)
	if _, body := get(t, srvUnpaged, "/sessions/s1/panel", "en"); strings.Contains(body, "sp-upload") || strings.Contains(body, "/panel/upload") {
		t.Errorf("an unpaged panel links to the upload:\n%s", body)
	}
	if code, _ := get(t, srvUnpaged, "/sessions/s1/panel/upload/records?offset=100", "en"); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Errorf("the records route answers %d with no pager", code)
	}
	if code := confirm(t, srvUnpaged, url.Values{"through": {"30"}, "fingerprint": {"f"}, "digest": {"d"}, "destination": {"x"}}); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		t.Errorf("the upload route answers %d with no pager", code)
	}
}

// confirm posts the "send exactly this" form as the owner.
func confirm(t *testing.T, srv *httptest.Server, form url.Values) int {
	t.Helper()
	form.Set("_token", peer{access.OwnerPrincipal()}.FormToken())
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/sessions/s1/panel/upload", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	client := *srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// TestUploadConfirmSendsExactlyThePreview: the confirm form hands Authorise
// exactly the preview the panel drew, and a refusal (the preview changed)
// answers 409 naming the upload reason.
func TestUploadConfirmSendsExactlyThePreview(t *testing.T) {
	pv := preview(30, 30)
	var got []sessionpanel.UploadConsent
	srv := serve(t, uploading(pv, &got, nil))
	form := url.Values{"through": {"30"}, "fingerprint": {pv.Fingerprint}, "digest": {pv.Digest}, "destination": {pv.Destination}}
	if code := confirm(t, srv, form); code >= 400 {
		t.Fatalf("confirming answers %d", code)
	}
	want := sessionpanel.UploadConsent{Through: 30, Fingerprint: pv.Fingerprint, Digest: pv.Digest, Destination: pv.Destination}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("Authorise got %+v, want exactly %+v", got, want)
	}

	got = nil
	changed := herr.New(upload.ReasonChanged, "upload: the redactors changed; preview again")
	srv = serve(t, uploading(pv, &got, changed))
	if code := confirm(t, srv, form); code != http.StatusConflict {
		t.Errorf("a changed preview answers %d, want 409", code)
	}
	if code := confirm(t, srv, url.Values{"through": {"30"}, "fingerprint": {pv.Fingerprint}}); code != http.StatusUnprocessableEntity {
		t.Errorf("a confirm with no digest answers %d, want 422", code)
	}
	if len(got) != 1 {
		t.Errorf("Authorise was called %d times, want once (the form without a digest is refused before it)", len(got))
	}
}

// TestUploadPanelPagesTheSamePreview: every record of a preview larger than
// one page is reachable from the section, page by page over the same fixed
// preview, and a page of a preview that no longer matches is refused.
func TestUploadPanelPagesTheSamePreview(t *testing.T) {
	pv := preview(130, 100)
	var got []sessionpanel.UploadConsent
	srv := serve(t, uploading(pv, &got, nil))
	_, body := get(t, srv, "/sessions/s1/panel", "en")
	i := strings.Index(body, `class="sp-upload-more" href="`)
	if i < 0 {
		t.Fatalf("the section links no next page:\n%s", body)
	}
	next := html.UnescapeString(body[i+len(`class="sp-upload-more" href="`):])
	next = next[:strings.IndexByte(next, '"')]
	code, page := get(t, srv, next, "en")
	if code != http.StatusOK {
		t.Fatalf("next page %s: status %d: %s", next, code, page)
	}
	if n := strings.Count(page, "<li data-seq="); n != 30 || !strings.Contains(page, `data-seq="101"`) || !strings.Contains(page, `data-seq="130"`) {
		t.Errorf("the next page draws %d records, want 101..130:\n%s", n, page)
	}
	if strings.Contains(page, "sp-upload-more") || !strings.Contains(page, "Earlier records") {
		t.Errorf("the last page links on, or not back:\n%s", page)
	}
	if !strings.Contains(page, `name="digest" value="`+pv.Digest+`"`) {
		t.Errorf("the page's confirm names another preview:\n%s", page)
	}
	stale := strings.Replace(next, "digest=", "digest=sha256%3Aother", 1)
	if code, _ := get(t, srv, stale, "en"); code != http.StatusConflict {
		t.Errorf("a page of another preview answers %d, want 409", code)
	}
	if len(got) != 0 {
		t.Errorf("paging authorised %+v", got)
	}
}

// TestUploadConfirmAcceptsThroughZero: a preview through event 0 sends that
// one record, so its confirm is accepted.
func TestUploadConfirmAcceptsThroughZero(t *testing.T) {
	pv := preview(1, 1)
	pv.Through = 0
	var got []sessionpanel.UploadConsent
	srv := serve(t, uploading(pv, &got, nil))
	form := url.Values{"through": {"0"}, "fingerprint": {pv.Fingerprint}, "digest": {pv.Digest}, "destination": {pv.Destination}}
	if code := confirm(t, srv, form); code >= 400 {
		t.Fatalf("confirming through 0 answers %d", code)
	}
	if len(got) != 1 || got[0].Through != 0 {
		t.Errorf("Authorise got %+v, want through 0", got)
	}
}

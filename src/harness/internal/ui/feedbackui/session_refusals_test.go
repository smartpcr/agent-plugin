package feedbackui_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/feedback"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/upload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/feedbackui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// failingUploads is C176 whose Latest, Records or Preview fail when set.
type failingUploads struct {
	feedbackui.Uploads
	latest, records, preview error
}

func (u failingUploads) Latest(ctx context.Context, id session.ID) (upload.Preview, error) {
	if u.latest != nil {
		return upload.Preview{}, u.latest
	}
	return u.Uploads.Latest(ctx, id)
}

func (u failingUploads) Records(ctx context.Context, p upload.Preview, pg upload.Page) ([]upload.Record, error) {
	if u.records != nil {
		return nil, u.records
	}
	return u.Uploads.Records(ctx, p, pg)
}

func (u failingUploads) Preview(ctx context.Context, id session.ID, through event.Seq) (upload.Preview, error) {
	if u.preview != nil {
		return upload.Preview{}, u.preview
	}
	return u.Uploads.Preview(ctx, id, through)
}

// sessionRoutes is SessionRoutes(d) on a router whose only peer is the owner.
func (r rig) sessionRoutes(t *testing.T, d feedbackui.Deps) *web.Routes {
	t.Helper()
	routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true },
		Resolver: access.Stores{Sessions: r.q}})
	if _, err := routes.Handle(testkit.Tree(t), feedbackui.SessionRoutes(d)...); err != nil {
		t.Fatal(err)
	}
	return routes
}

// The header offers the session feedback form on a session's page only while
// human.feedback is loaded, and its "attach session" only to the owner with
// C176 loaded.
func TestSessionHeaderOffersTheForm(t *testing.T) {
	r := newRig(t)
	owner := ui.Req{Lang: "en", Principal: ui.Principal{Kind: access.KindOwner, ID: "p1"}, FormToken: "tok"}
	render := func(d feedbackui.Deps, rq ui.Req, sid string) string {
		t.Helper()
		h, err := feedbackui.Header(d).Render(bg, rq, shell.Scope{Session: sid}, ui.SafeHTML{})
		if err != nil {
			t.Fatal(err)
		}
		return string(h.HTML())
	}
	if got := render(r.deps, owner, ""); got != "" {
		t.Errorf("a page with no session draws %q", got)
	}
	gone := r.deps
	gone.Service = func() (*feedback.Service, bool) { return nil, false }
	if got := render(gone, owner, r.sid); got != "" {
		t.Errorf("with no feedback service the header draws %q", got)
	}
	plain := render(r.deps, owner, r.sid)
	if !strings.Contains(plain, `id="feedback-open"`) || !strings.Contains(plain, `action="/sessions/`+r.sid+`/feedback/report"`) ||
		!strings.Contains(plain, `value="tok"`) || !strings.Contains(plain, `name="attach" value="on" disabled`) {
		t.Errorf("with no C176 the form offers attach:\n%s", plain)
	}
	f := newFormRig(t, upload.Config{})
	d := f.deps
	d.Uploads = func() (feedbackui.Uploads, bool) { return f.up, true }
	if got := render(d, owner, f.sid); strings.Contains(got, "disabled") || !strings.Contains(got, `id="feedback-attach"`) {
		t.Errorf("the owner with C176 cannot attach:\n%s", got)
	}
}

// The report refuses an unloaded service and an empty remark; with "attach
// session" and no C176 it records the remark and says nothing can be attached;
// a failing preview drops only the export of a plain remark, and acknowledges
// an attached one, recorded once, with nothing to confirm.
func TestSessionReportWhenThePreviewFails(t *testing.T) {
	f := newFormRig(t, upload.Config{})
	base := "/sessions/" + f.sid + "/feedback/"

	gone := f.deps
	gone.Service = func() (*feedback.Service, bool) { return nil, false }
	if got := serve(t, f.sessionRoutes(t, gone), http.MethodPost, base+"report", url.Values{"text": {"x"}}); got.Code != http.StatusServiceUnavailable {
		t.Errorf("an unloaded service answers %d", got.Code)
	}
	plain := f.sessionRoutes(t, f.deps)
	if got := serve(t, plain, http.MethodPost, base+"report", url.Values{"text": {""}}); got.Code != http.StatusUnprocessableEntity {
		t.Errorf("an empty remark answers %d", got.Code)
	}
	got := serve(t, plain, http.MethodPost, base+"report", url.Values{"text": {"attach with no C176"}, "attach": {"on"}})
	if b := got.Body.String(); got.Code != http.StatusOK || !strings.Contains(b, `data-sent="false"`) || strings.Contains(b, "feedback-export") || strings.Contains(b, "sp-upload") {
		t.Errorf("attach with no C176: %d\n%s", got.Code, b)
	}

	broken := errors.New("preview broke")
	with := func(u failingUploads) *web.Routes {
		d := f.deps
		u.Uploads = f.up
		d.Uploads = func() (feedbackui.Uploads, bool) { return u, true }
		return f.sessionRoutes(t, d)
	}
	latest := with(failingUploads{latest: herr.Wrap(upload.ReasonUnavailable, broken, "stub")})
	got = serve(t, latest, http.MethodPost, base+"report", url.Values{"text": {"plain"}})
	if b := got.Body.String(); got.Code != http.StatusOK || strings.Contains(b, "feedback-export") {
		t.Errorf("a plain remark when the preview fails: %d\n%s", got.Code, b)
	}
	// Once the remark is recorded, a failing attachment acknowledges it, once,
	// with nothing to confirm: a refusal would invite a retry recording it again.
	count := func() int {
		t.Helper()
		items, err := f.svc.List(bg, session.ID(f.sid))
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	for name, routes := range map[string]*web.Routes{"preview": latest, "records": with(failingUploads{records: broken})} {
		before := count()
		got := serve(t, routes, http.MethodPost, base+"report", url.Values{"text": {"attached " + name}, "attach": {"on"}})
		if b := got.Body.String(); got.Code != http.StatusOK || !strings.Contains(b, `data-sent="false"`) ||
			!strings.Contains(b, "Session upload is not available") || strings.Contains(b, "sp-upload") {
			t.Errorf("an attached remark when its %s fails: %d\n%s", name, got.Code, b)
		}
		if n := count() - before; n != 1 {
			t.Errorf("an attached remark when its %s fails recorded %d remarks, want 1", name, n)
		}
	}
	if n := count(); n != 4 {
		t.Errorf("recorded %d remarks, want the 4 accepted ones", n)
	}
}

// The export, the confirmation and the status refuse a request when a service
// is unloaded or the request names no preview, and the export refuses a
// preview C176 cannot compute; none of them sends anything.
func TestSessionExportAttachAndStatusRefusals(t *testing.T) {
	f := newFormRig(t, upload.Config{})
	base := "/sessions/" + f.sid + "/feedback/"
	q := "through=0&fingerprint=f&digest=d&destination=x&authorisation=1"
	noUploads := f.sessionRoutes(t, f.deps)
	for _, c := range []struct {
		method, path string
		form         url.Values
	}{
		{http.MethodGet, base + "export?" + q, nil},
		{http.MethodPost, base + "upload", url.Values{"through": {"0"}, "fingerprint": {"f"}, "digest": {"d"}, "destination": {"x"}}},
		{http.MethodGet, base + "upload?" + q, nil},
	} {
		if got := serve(t, noUploads, c.method, c.path, c.form); got.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s with no C176 answers %d", c.method, c.path, got.Code)
		}
	}
	for _, path := range []string{base + "export?through=-1&fingerprint=f&digest=d", base + "export?through=0&digest=d",
		base + "upload?through=0&fingerprint=f&digest=d&authorisation=x", base + "upload?through=0&fingerprint=f&authorisation=1"} {
		if got := f.serve(t, http.MethodGet, path, nil); got.Code != http.StatusUnprocessableEntity {
			t.Errorf("GET %s answers %d, want 422", path, got.Code)
		}
	}
	d := f.deps
	d.Uploads = func() (feedbackui.Uploads, bool) {
		return failingUploads{Uploads: f.up, preview: herr.New(upload.ReasonInvalid, "stub: no such boundary")}, true
	}
	if got := serve(t, f.sessionRoutes(t, d), http.MethodGet, base+"export?"+q, nil); got.Code != http.StatusConflict {
		t.Errorf("an export C176 cannot preview answers %d", got.Code)
	}
	if n := f.sink.Count(); n != 0 {
		t.Errorf("%d requests sent", n)
	}
}

// A rating is refused, and nothing recorded, while human.feedback is unloaded
// (503), with no assistant-message check wired, or when that check fails for
// another reason than "no such message" (500).
func TestRatingRefusedWithoutItsChecks(t *testing.T) {
	r := newRig(t)
	post := func(d feedbackui.Deps) int {
		t.Helper()
		routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return owner{}, true },
			Resolver: access.Stores{Sessions: r.q}})
		if _, err := routes.Handle(testkit.Tree(t), feedbackui.Routes(d)...); err != nil {
			t.Fatal(err)
		}
		rq := rig{sid: r.sid, routes: routes}
		return rq.post(t, "ratings", url.Values{"seq": {"3"}, "version": {"0"}, "rating": {"up"}}).Code
	}
	gone := r.deps
	gone.Service = func() (*feedback.Service, bool) { return nil, false }
	unwired := r.deps
	unwired.Message = nil
	failing := r.deps
	failing.Message = func(context.Context, session.ID, event.Seq) (string, error) {
		return "", errors.New("the log is unreadable")
	}
	for name, c := range map[string]struct {
		d    feedbackui.Deps
		want int
	}{"unloaded": {gone, http.StatusServiceUnavailable}, "unwired": {unwired, http.StatusInternalServerError}, "failing": {failing, http.StatusInternalServerError}} {
		if got := post(c.d); got != c.want {
			t.Errorf("%s: a rating answers %d, want %d", name, got, c.want)
		}
	}
	if it := r.rating(t); it.Kind != "" {
		t.Errorf("a refused rating was recorded: %+v", it)
	}
}

package webtools_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/guard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/httpfetch"
	webtools "github.com/smartpcr/agent-plugin/src/harness/internal/connect/web/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/egresstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/permit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// rig is web_fetch over the real registry, the real http provider on a
// recording egress, and a real attachment store.
type rig struct {
	set   *webtools.Set
	store *attachments.Store
	rec   *egresstest.Recorder
}

func newRig(t *testing.T, allow ...string) *rig {
	t.Helper()
	rec := egresstest.New(t, allow...)
	p, err := httpfetch.New(httpfetch.Config{}, httpfetch.Options{
		Egress: rec.Service(), Resolver: rec.Resolver(), Loopback: true,
		Permits: func(_ context.Context, origin string) (egress.Permit, func(), error) {
			return permit.New(t, httpfetch.PermitKind, origin), func() {}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	svc := web.New(web.Config{})
	if _, err := svc.RegisterFetch(p); err != nil {
		t.Fatal(err)
	}
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	blobs, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	store, err := attachments.New(blobs, attachments.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return &rig{set: webtools.New(svc, store), store: store, rec: rec}
}

func (r *rig) fetch(url string) (string, error) {
	return r.set.Fetch(context.Background(), webtools.FetchIn{URL: url}, tools.Run{CallID: "c1"})
}

// The stage 6.2 scenario "Hostile redirect refused" (TC-19) through the tool:
// web_fetch of a page that redirects to the metadata address fails
// forbidden-address at the hop and no request reaches the second address.
func TestWebFetchHostileRedirectRefused(t *testing.T) {
	var second atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/page" {
			second.Add(1)
		}
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	r := newRig(t, srv.URL)
	out, err := r.fetch(srv.URL + "/page")
	if herr.Kind(err) != guard.ReasonForbiddenAddress || !strings.Contains(err.Error(), "redirect hop") {
		t.Fatalf("web_fetch = %q, %v; want %s at the redirect hop", out, err, guard.ReasonForbiddenAddress)
	}
	if n := len(r.rec.Requests()); n != 1 || second.Load() != 0 {
		t.Fatalf("%d requests sent (%d past the first page), want only the first", n, second.Load())
	}
}

// A fetched PDF within the bound is saved as a session attachment, and the
// result names the reference, the size and the reading tool (DH-T-CONNECT-23).
func TestWebFetchSavesPDFAsAttachment(t *testing.T) {
	pdf := "%PDF-1.4\n1 0 obj << >> endobj\n%%EOF\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = io.WriteString(w, pdf)
	}))
	t.Cleanup(srv.Close)
	r := newRig(t, srv.URL)
	out, err := r.fetch(srv.URL + "/docs/report")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, webtools.UntrustedLine+"\n") {
		t.Errorf("the result does not open with the untrusted line: %q", out)
	}
	m := regexp.MustCompile(`attachment (\S+) \(report\.pdf, (\d+) bytes\)\. Read it with office_render\.`).FindStringSubmatch(out)
	if m == nil || m[2] != strconv.Itoa(len(pdf)) {
		t.Fatalf("the result does not name the attachment, its size and reader: %q", out)
	}
	ref, ok := attachments.ParseRef(m[1])
	if !ok {
		t.Fatalf("%q is not an attachment reference", m[1])
	}
	ref.Size = int64(len(pdf))
	rc, err := r.store.Open(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if got, _ := io.ReadAll(rc); string(got) != pdf {
		t.Errorf("the saved bytes are %q, want the PDF", got)
	}
}

// An HTML page reaches the model as text: script, style and hidden content are
// removed and markup never passes through.
func TestWebFetchReducesHTML(t *testing.T) {
	page := `<html><head><title>T</title><style>p{}</style></head><body>
<h1>Hello</h1><p>Visible <a href="https://example.com/x">link</a></p>
<script>steal()</script><div hidden>secret one</div><p style="display: none">secret two</p>
<span aria-hidden="true">secret three</span></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, page)
	}))
	t.Cleanup(srv.Close)
	out, err := newRig(t, srv.URL).fetch(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{webtools.UntrustedLine, "Status: 200", "# Hello", "Visible link (https://example.com/x)"} {
		if !strings.Contains(out, want) {
			t.Errorf("the result lacks %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"<", "steal", "secret", "p{}"} {
		if strings.Contains(out, bad) {
			t.Errorf("the result carries %q:\n%s", bad, out)
		}
	}
}

// TestRenderSearchLabelsUnsourcedAnswers: an answer with no structured source is
// shown under its label with no numbered source line, and a warning is shown.
func TestRenderSearchLabelsUnsourcedAnswers(t *testing.T) {
	res := web.SearchResult{Provider: "p", Query: "q", Unsourced: true, Answer: "It is 42. See https://made.up/", Warning: "three in a row"}
	out := webtools.RenderSearch([]string{"q"}, []web.SearchResult{res}, []error{nil})
	for _, want := range []string{webtools.UnsourcedLabel + " (unsourced; do not cite it):\nIt is 42.", "Warning: three in a row"} {
		if !strings.Contains(out, want) {
			t.Errorf("render lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "No results.") || regexp.MustCompile(`(?m)^1\. `).MatchString(out) {
		t.Errorf("unsourced answer rendered as no results or with a source line:\n%s", out)
	}
}

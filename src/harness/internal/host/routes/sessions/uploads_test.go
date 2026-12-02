package sessions_test

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const uploadOrigin = "http://dsh.test"

// uploadRig is session s1's routes over a real attachment store.
func uploadRig(t *testing.T) (*web.Routes, *attachments.Store, *recordingDrafts) {
	t.Helper()
	r := root(t)
	st, _ := seed(t, r, "reply")
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	as := must(attachments.New(must(blob.New(l)), attachments.Config{MaxFileBytes: 1 << 20}))
	owners := must(sessions.OpenOwners(bg, st))
	drafts := &recordingDrafts{}
	q := query.New(st)
	d := sessions.Deps{
		Query:       func() (*query.Service, bool) { return q, true },
		Attachments: func() (sessions.Attachments, bool) { return sessions.StoreAttachments(as, owners), true },
		Drafts:      func() (sessions.Drafts, bool) { return drafts, true },
	}
	return table(t, r, d, access.Stores{Sessions: q}, func() string { return uploadOrigin }), as, drafts
}

type file struct {
	name string
	data []byte
}

// uploadBody is the multipart body of files after the token; with cut, it
// stops halfway through the last file and never closes.
func uploadBody(files []file, cut bool) (*bytes.Buffer, string) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	_ = mw.WriteField(web.TokenField, "form-p1")
	for i, f := range files {
		fw, _ := mw.CreateFormFile("file", f.name)
		if cut && i == len(files)-1 {
			_, _ = fw.Write(f.data[:len(f.data)/2])
			return &b, mw.FormDataContentType()
		}
		_, _ = fw.Write(f.data)
	}
	_ = mw.Close()
	return &b, mw.FormDataContentType()
}

func postUpload(routes *web.Routes, files []file, cut bool) *httptest.ResponseRecorder {
	body, ct := uploadBody(files, cut)
	req := httptest.NewRequest(http.MethodPost, "/sessions/s1/uploads", body)
	req.Header.Set("Content-Type", ct)
	req.Header.Set("Origin", uploadOrigin)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// A multi-file post through session.upload over the attachment store yields one
// chip per file, each listed on the draft and read back by its ref; an image
// goes through C88's admission and a body cut off mid-file yields no chip.
//
//dsh:test DH-T-UICORE-14
func TestUploadOneChipPerFileThroughAdmission(t *testing.T) {
	routes, _, drafts := uploadRig(t)
	text := bytes.Repeat([]byte("plan "), 200)
	rec := postUpload(routes, []file{{"plan.txt", text}, {"dot.png", pngOf(t, 4, 4)}}, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var out struct{ Attachments []sessions.Attachment }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Attachments) != 2 || out.Attachments[0].Name != "plan.txt" || out.Attachments[1].Name != "dot.png" ||
		!strings.HasPrefix(out.Attachments[0].Ref, "file:") || out.Attachments[0].Size != int64(len(text)) {
		t.Fatalf("chips %+v, want plan.txt then dot.png", out.Attachments)
	}
	if got := drafts.list(); len(got) != 2 || got[0] != out.Attachments[0].Ref || got[1] != out.Attachments[1].Ref {
		t.Fatalf("draft lists %q, want both refs", got)
	}
	get := httptest.NewRecorder()
	routes.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/sessions/s1/attachments/"+out.Attachments[0].Ref, nil))
	if get.Code != http.StatusOK || !bytes.Equal(get.Body.Bytes(), text) {
		t.Fatalf("read back: %d, %d bytes", get.Code, get.Body.Len())
	}
	if rec := postUpload(routes, []file{{"cut.txt", text}}, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("cut body: %d %s, want 400", rec.Code, rec.Body)
	}
	// A PNG header over garbage sniffs as an image and admission refuses it.
	bad := append(pngOf(t, 1, 1)[:16], bytes.Repeat([]byte{0}, 64)...)
	if rec := postUpload(routes, []file{{"bad.png", bad}}, false); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("broken image: %d %s, want 422", rec.Code, rec.Body)
	}
	if got := drafts.list(); len(got) != 2 {
		t.Fatalf("refused uploads listed on the draft: %q", got)
	}
	nf := httptest.NewRecorder()
	routes.ServeHTTP(nf, httptest.NewRequest(http.MethodGet, "/sessions/s1/attachments/file:"+strings.Repeat("0", 64), nil))
	if nf.Code != http.StatusNotFound {
		t.Fatalf("unknown ref: %d, want 404", nf.Code)
	}
}

// A stored ref is read back only through the session that uploaded it: the
// same digest named from another session is unknown there, and the record
// outlives the store's reopening (operator answer attachment-ref-scoping).
func TestAttachmentRefsAreScopedToTheUploadingSession(t *testing.T) {
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	as := must(attachments.New(must(blob.New(l)), attachments.Config{MaxFileBytes: 1 << 20}))
	st, _ := seed(t, root(t), "reply")
	a := sessions.StoreAttachments(as, must(sessions.OpenOwners(bg, st)))
	at, err := a.Save(bg, "s1", "plan.txt", strings.NewReader("the plan"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Open(bg, "s2", at.Ref); !herr.Has(err, blob.ReasonNotFound) {
		t.Fatalf("another session read %s: %v, want not found", at.Ref, err)
	}
	reopened := sessions.StoreAttachments(as, must(sessions.OpenOwners(bg, st)))
	_, body, err := reopened.Open(bg, "s1", at.Ref)
	if err != nil {
		t.Fatalf("the uploading session after a reopen: %v", err)
	}
	_ = body.Close()
	// Uploading the same bytes through s2 makes the ref s2's too.
	if _, err := a.Save(bg, "s2", "copy.txt", strings.NewReader("the plan")); err != nil {
		t.Fatal(err)
	}
	if _, body, err := a.Open(bg, "s2", at.Ref); err != nil {
		t.Fatalf("s2 after its own upload: %v", err)
	} else {
		_ = body.Close()
	}
}

// recordingDrafts records the refs Attached lists.
type recordingDrafts struct {
	mu   sync.Mutex
	refs []string
}

func (*recordingDrafts) Sent(context.Context, access.Principal, session.ID, string, uint64) error {
	return nil
}

func (d *recordingDrafts) Attached(_ context.Context, _ access.Principal, _ session.ID, ref, _ string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.refs = append(d.refs, ref)
	return nil
}

func (d *recordingDrafts) list() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.refs...)
}

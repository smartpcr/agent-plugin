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
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/conversation"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const uploadOrigin = "http://dsh.test"

// uploadRig is session s1's routes over a real attachment store, its prompts
// recorded.
func uploadRig(t *testing.T) (*web.Routes, *attachments.Store, *recordingDrafts, *promptCommands) {
	t.Helper()
	routes, as, _, drafts, cmds := uploadRigWith(t)
	return routes, as, drafts, cmds
}

// uploadRigWith is uploadRig that also answers the routes' attachment store.
func uploadRigWith(t *testing.T) (*web.Routes, *attachments.Store, sessions.Attachments, *recordingDrafts, *promptCommands) {
	t.Helper()
	r := root(t)
	st, _ := seed(t, r, "reply")
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	as := must(attachments.New(must(blob.New(l)), attachments.Config{MaxFileBytes: 1 << 20}))
	at := sessions.StoreAttachments(as, must(sessions.OpenOwners(bg, st)))
	drafts := &recordingDrafts{}
	cmds := &promptCommands{}
	q := query.New(st)
	d := sessions.Deps{
		Commands:    func() (conversation.Commands, bool) { return cmds, true },
		Query:       func() (*query.Service, bool) { return q, true },
		Attachments: func() (sessions.Attachments, bool) { return at, true },
		Drafts:      func() (sessions.Drafts, bool) { return drafts, true },
	}
	routes := table(t, r, d, access.Stores{Sessions: q}, func() string { return uploadOrigin })
	routes.SetActivator(sessions.Activator(d))
	return routes, as, at, drafts, cmds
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
	routes, _, drafts, _ := uploadRig(t)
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

// An upload is referenced by a session's transcript only once a message that
// session admitted carries it; a staged upload never sent, or another
// session's, is not, so session.attachment refuses it to a share viewer (C228).
func TestUploadIsReferencedOnlyOnceSent(t *testing.T) {
	l := home.New(t.TempDir())
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	as := must(attachments.New(must(blob.New(l)), attachments.Config{MaxFileBytes: 1 << 20}))
	st, _ := seed(t, root(t), "reply")
	a := sessions.StoreAttachments(as, must(sessions.OpenOwners(bg, st))).(sessions.Referenced)
	sent := must(a.(sessions.Attachments).Save(bg, "s1", "sent.txt", strings.NewReader("sent")))
	staged := must(a.(sessions.Attachments).Save(bg, "s1", "staged.txt", strings.NewReader("staged")))
	if ok, err := a.Referenced(bg, "s1", sent.Ref); err != nil || ok {
		t.Fatalf("unsent upload referenced: %v %v", ok, err)
	}
	if err := a.Refer(bg, "s1", []string{sent.Ref}); err != nil {
		t.Fatal(err)
	}
	reopened := sessions.StoreAttachments(as, must(sessions.OpenOwners(bg, st))).(sessions.Referenced)
	for _, c := range []struct {
		id   session.ID
		ref  string
		want bool
	}{{"s1", sent.Ref, true}, {"s1", staged.Ref, false}, {"s2", sent.Ref, false}} {
		if ok, err := reopened.Referenced(bg, c.id, c.ref); err != nil || ok != c.want {
			t.Fatalf("Referenced(%s, %s) = %v %v, want %v", c.id, c.ref, ok, err, c.want)
		}
	}
	// A ref s2 names in its transcript but never uploaded is still not served.
	if err := a.Refer(bg, "s2", []string{sent.Ref}); err != nil {
		t.Fatal(err)
	}
	if ok, _ := a.Referenced(bg, "s2", sent.Ref); ok {
		t.Fatal("s2 references an upload it never made")
	}
}

// recordingDrafts records the refs Attached lists and the sends Sent clears;
// Staged answers staged for the draft at stagedID and stagedRev.
type recordingDrafts struct {
	mu        sync.Mutex
	refs      []string
	sent      []string
	staged    []sessions.Attachment
	stagedID  string
	stagedRev uint64
}

func (d *recordingDrafts) Sent(_ context.Context, _ access.Principal, _ session.ID, requestID string, _ uint64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sent = append(d.sent, requestID)
	return nil
}

func (d *recordingDrafts) Staged(_ context.Context, _ access.Principal, _ session.ID, requestID string, rev uint64) ([]sessions.Attachment, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if requestID != d.stagedID || rev != d.stagedRev {
		return nil, nil
	}
	return d.staged, nil
}

// promptCommands records each admitted prompt.
type promptCommands struct {
	conversation.Commands
	mu  sync.Mutex
	got []conversation.PromptRequest
	// dedupe answers a repeated request id with the first receipt, marked
	// Duplicate, as conversation's send does.
	dedupe bool
}

func (c *promptCommands) Prompt(_ context.Context, r conversation.PromptRequest) (conversation.Receipt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, g := range c.got {
		if c.dedupe && g.RequestID == r.RequestID {
			return conversation.Receipt{Session: r.Session, Message: r.RequestID, Seq: 1, Duplicate: true}, nil
		}
	}
	c.got = append(c.got, r)
	return conversation.Receipt{Session: r.Session, Message: r.RequestID, Seq: 1}, nil
}

// A retried send answered with the first message's receipt appended nothing,
// so an upload its text names is not recorded as referenced; the first send's
// upload is.
func TestDuplicateSendReferencesNothing(t *testing.T) {
	routes, _, at, _, cmds := uploadRigWith(t)
	cmds.dedupe = true
	var up struct{ Attachments []sessions.Attachment }
	for _, name := range []string{"first.txt", "later.txt"} {
		rec := postUpload(routes, []file{{name, []byte(name)}}, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("upload: %d %s", rec.Code, rec.Body)
		}
		var one struct{ Attachments []sessions.Attachment }
		if err := json.Unmarshal(rec.Body.Bytes(), &one); err != nil {
			t.Fatal(err)
		}
		up.Attachments = append(up.Attachments, one.Attachments...)
	}
	first, later := up.Attachments[0], up.Attachments[1]
	token := func(a sessions.Attachment) string { return "[" + a.Name + "](dsh-attachment:" + a.Ref + ")" }
	for _, text := range []string{token(first), token(later)} {
		if rec := postPrompt(routes, url.Values{"requestId": {"r1"}, "text": {text}}); rec.Code != http.StatusOK {
			t.Fatalf("prompt: %d %s", rec.Code, rec.Body)
		}
	}
	ref := at.(sessions.Referenced)
	if ok, err := ref.Referenced(bg, "s1", first.Ref); err != nil || !ok {
		t.Fatalf("the admitted upload: referenced %v %v, want true", ok, err)
	}
	if ok, err := ref.Referenced(bg, "s1", later.Ref); err != nil || ok {
		t.Fatalf("the duplicate's upload: referenced %v %v, want false", ok, err)
	}
}

func postPrompt(routes *web.Routes, fields url.Values) *httptest.ResponseRecorder {
	fields.Set(web.TokenField, "form-p1")
	req := httptest.NewRequest(http.MethodPost, "/sessions/s1/prompt", strings.NewReader(fields.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", uploadOrigin)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

// A send carries its attachments: an image chip in the text goes as an image
// of the message, an upload listed on the draft at the sent revision (a form
// without script writes no chip) goes too, a file as its token; only then is
// the draft cleared. A ref the session never uploaded refuses the send and
// leaves the draft alone.
//
//dsh:test DH-T-UICHAT-2
func TestPromptCarriesItsAttachments(t *testing.T) {
	routes, _, drafts, cmds := uploadRig(t)
	rec := postUpload(routes, []file{{"dot.png", pngOf(t, 4, 4)}, {"plan.txt", []byte("the plan")}, {"b.png", pngOf(t, 2, 2)}}, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var up struct{ Attachments []sessions.Attachment }
	if err := json.Unmarshal(rec.Body.Bytes(), &up); err != nil {
		t.Fatal(err)
	}
	dot, plan, b := up.Attachments[0], up.Attachments[1], up.Attachments[2]
	drafts.stagedID, drafts.stagedRev = "r1", 4
	drafts.staged = []sessions.Attachment{dot, plan, b}
	text := "look [dot.png](dsh-attachment:" + dot.Ref + ")"
	if rec := postPrompt(routes, url.Values{"requestId": {"r1"}, "rev": {"4"}, "text": {text}}); rec.Code != http.StatusOK {
		t.Fatalf("prompt: %d %s", rec.Code, rec.Body)
	}
	got := cmds.got[0]
	wantText := text + "\n[plan.txt](dsh-attachment:" + plan.Ref + ")"
	if got.Text != wantText || len(got.Images) != 2 || got.Images[0] != (vocab.Image{MediaType: "image/png", Ref: dot.Ref}) || got.Images[1].Ref != b.Ref {
		t.Fatalf("sent %q with %+v, want %q with dot.png and b.png", got.Text, got.Images, wantText)
	}
	if len(drafts.sent) != 1 {
		t.Fatalf("draft cleared %d times, want once", len(drafts.sent))
	}
	// Another revision's staged uploads are not this send's.
	if rec := postPrompt(routes, url.Values{"requestId": {"r1"}, "rev": {"5"}, "text": {"hi"}}); rec.Code != http.StatusOK || cmds.got[1].Text != "hi" || len(cmds.got[1].Images) != 0 {
		t.Fatalf("send at another revision: %d, %+v", rec.Code, cmds.got[1])
	}
	foreign := "[x](dsh-attachment:file:" + strings.Repeat("0", 64) + ")"
	if rec := postPrompt(routes, url.Values{"requestId": {"r2"}, "rev": {"1"}, "text": {foreign}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown ref: %d %s, want 422", rec.Code, rec.Body)
	}
	if len(cmds.got) != 2 || len(drafts.sent) != 2 {
		t.Fatalf("a refused send was admitted (%d) or cleared its draft (%d)", len(cmds.got), len(drafts.sent))
	}
	// Sent before the autosave that would detach them: chips taken out of the
	// text name their uploads in detach, and those do not go.
	drafts.stagedID, drafts.stagedRev = "r3", 2
	detach := url.Values{"requestId": {"r3"}, "rev": {"2"}, "text": {"just text"}, "detach": {plan.Ref + " " + b.Ref}}
	if rec := postPrompt(routes, detach); rec.Code != http.StatusOK {
		t.Fatalf("prompt with detach: %d %s", rec.Code, rec.Body)
	}
	if got := cmds.got[2]; got.Text != "just text" || len(got.Images) != 1 || got.Images[0].Ref != dot.Ref {
		t.Fatalf("sent %q with %+v, want the text with dot.png only", got.Text, got.Images)
	}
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

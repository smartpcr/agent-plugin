package chatimport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

const (
	siteOrigin = "http://dsh.test"
	whoHeader  = "X-Test-Who"
)

// peer is a request's sender, whose kind the test names in whoHeader.
type peer struct{ p access.Principal }

func (p peer) ID() string                  { return p.p.ID }
func (p peer) Principal() access.Principal { return p.p }
func (peer) Context() context.Context      { return context.Background() }
func (peer) FormToken() string             { return "token" }

func principal(who string) access.Principal {
	if who == "" {
		return access.OwnerPrincipal()
	}
	return access.Principal{Kind: who, ID: who}
}

type noResources struct{}

func (noResources) Resolve(context.Context, access.From, string) ([]access.Resource, error) {
	return nil, nil
}

func newRoutes() *web.Routes {
	return web.New(web.Config{}, web.Options{Origin: func() string { return siteOrigin }, Resolver: noResources{},
		Peer: func(r *http.Request) (listen.Peer, bool) { return peer{principal(r.Header.Get(whoHeader))}, true }})
}

// site is the form's routes on a listener.
type site struct {
	*form
	url string
	// reads counts the reads of a file part by the upload handler.
	reads atomic.Int64
	// staged, when set, runs once a request's staging file is locked.
	staged func()
}

// countedReader counts its reads.
type countedReader struct {
	io.Reader
	n *atomic.Int64
}

func (c countedReader) Read(p []byte) (int, error) {
	c.n.Add(1)
	return c.Reader.Read(p)
}

// serve puts f's page on a listener; an upload may take limit, or the page's own
// time when it is 0.
func serve(t *testing.T, f *form, limit time.Duration) *site {
	t.Helper()
	s := &site{form: f}
	page := &uploadForm{ops: f.operations, workspaces: f.place.reg, log: f.log.printf,
		source: func(r io.Reader) io.Reader {
			if s.staged != nil {
				s.staged()
			}
			return countedReader{r, &s.reads}
		}}
	list := page.routes()
	if limit != 0 {
		list[1].Limits.HandlerTimeout = limit
	}
	root := testkit.Tree(t)
	t.Cleanup(func() { root.Dispose() })
	routes := newRoutes()
	if _, err := routes.Handle(root, list...); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	s.url = srv.URL + Path
	return s
}

// field is one part of a form; a file has a name.
type field struct{ name, file, value string }

func (s *site) workspace() field { return field{name: "workspace", value: s.place.ws.ID} }
func zipField(body []byte) field {
	return field{name: "file", file: "private-name.zip", value: string(body)}
}
func large(n int) (padding field) { return field{name: "padding", value: strings.Repeat("x", n)} }

// storedZip is the fixture's export uncompressed, so the file is larger than what
// it holds and the importer's limit on the contents does not apply first.
func storedZip(t *testing.T) []byte {
	t.Helper()
	src := os.DirFS(fixture)
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	err := fs.WalkDir(src, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		out, err := w.CreateHeader(&zip.FileHeader{Name: path, Method: zip.Store})
		if err != nil {
			return err
		}
		_, err = out.Write(must(fs.ReadFile(src, path)))
		return err
	})
	if err := errors.Join(err, w.Close()); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// body is a form of fields after its token.
func body(t *testing.T, fields ...field) (contentType, text string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	errs := []error{w.WriteField(web.TokenField, "token")}
	for _, f := range fields {
		create := w.CreateFormField
		if f.file != "" {
			create = func(name string) (io.Writer, error) { return w.CreateFormFile(name, f.file) }
		}
		part, err := create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		_, err = io.WriteString(part, f.value)
		errs = append(errs, err)
	}
	if err := errors.Join(append(errs, w.Close())...); err != nil {
		t.Fatal(err)
	}
	return w.FormDataContentType(), b.String()
}

// send makes a request as who and returns the answer with its body. A body that
// is not a *strings.Reader is sent without its length.
func send(t *testing.T, method, url, who, contentType string, r io.Reader, headers ...string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", siteOrigin)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set(whoHeader, who)
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(text)
}

// post uploads a form without its length and returns the status and the reason.
func (s *site) post(t *testing.T, contentType string, r io.Reader) (int, string) {
	t.Helper()
	return s.submit(t, contentType, io.MultiReader(r))
}

// submit uploads r as the page's script does, with its length when r shows it.
func (s *site) submit(t *testing.T, contentType string, r io.Reader, headers ...string) (int, string) {
	t.Helper()
	resp, text := send(t, http.MethodPost, s.url, "", contentType, r, append(headers, "Accept", "application/json", "HX-Request", "true")...)
	var p web.Problem
	if resp.StatusCode >= http.StatusBadRequest {
		if err := json.Unmarshal([]byte(text), &p); err != nil {
			t.Fatalf("%d %s: %v", resp.StatusCode, text, err)
		}
	}
	return resp.StatusCode, p.Reason
}

// page is the import page as a later request sees it.
func (s *site) page(t *testing.T) string {
	t.Helper()
	resp, text := send(t, http.MethodGet, s.url, "", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the page answered %d: %s", resp.StatusCode, text)
	}
	return text
}

// stored is the number of sessions in the home.
func (s *site) stored(t *testing.T) int {
	t.Helper()
	return len(must(s.place.store.List(t.Context(), store.Query{})).Summaries)
}

// unstarted checks that no import was started and nothing is left of the upload.
func (s *site) unstarted(t *testing.T) {
	t.Helper()
	late := time.After(5 * time.Minute)
	for op, known := s.current(); known; op, known = s.current() {
		if op.State != StateUploading {
			t.Fatalf("a refused upload left the operation %+v", op)
		}
		select {
		case <-s.moved:
		case <-late:
			t.Fatal("the refused upload did not end")
		}
	}
	s.free(t)
}

// Only the owner has the page, its entry in the navigation and the upload; what
// anyone else sends leaves no file and takes no slot.
//
//dsh:test DH-T-XINSPECT-14
func TestFormIsTheOwnersOnly(t *testing.T) {
	s := serve(t, newForm(t, faulty{}), 0)
	sh, root := shell.New(), testkit.Tree(t)
	t.Cleanup(func() { root.Dispose() })
	if err := errors.Join(sh.Declare(root, shell.Region{Name: shell.RegionNav, Kind: shell.List}), sh.Contribute(root, navEntry())); err != nil {
		t.Fatal(err)
	}
	nav := func(who string) string {
		p := principal(who)
		rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: p.Kind, ID: p.ID}}
		return sh.RenderRegion(t.Context(), rq, shell.RegionNav, shell.Scope{}, ui.SafeHTML{}).String()
	}
	if got := nav(""); !strings.Contains(got, `href="`+Path+`"`) {
		t.Errorf("the owner's navigation has no entry: %s", got)
	}
	kind, form := body(t, s.workspace(), zipField(zipBytes(t, os.DirFS(fixture))))
	for _, who := range []string{"guest", access.KindShareViewer} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if resp, text := send(t, method, s.url, who, kind, strings.NewReader(form)); resp.StatusCode != http.StatusForbidden {
				t.Errorf("%s by a %s = %d %s", method, who, resp.StatusCode, text)
			}
		}
		if got := nav(who); strings.Contains(got, Path) {
			t.Errorf("the navigation of a %s has the entry: %s", who, got)
		}
	}
	if _, err := os.Stat(s.staging.dir); !errors.Is(err, fs.ErrNotExist) || s.reads.Load() != 0 {
		t.Errorf("a refused sender's file was read %d times; the staging folder: %v", s.reads.Load(), err)
	}
	s.unstarted(t)
}

// The page works without a script: the form posts, the answer leads back to the
// page, and the page shows the result of the import that ran after the answer.
//
//dsh:test DH-T-XINSPECT-14
func TestFormImports(t *testing.T) {
	s := serve(t, newForm(t, faulty{}), 0)
	if page := s.page(t); !strings.Contains(page, s.place.ws.ID) || !strings.Contains(page, `enctype="multipart/form-data"`) {
		t.Errorf("the page has no form for the workspace: %s", page)
	}
	kind, form := body(t, s.workspace(), zipField(zipBytes(t, os.DirFS(fixture))))
	resp, text := send(t, http.MethodPost, s.url, "", kind, strings.NewReader(form))
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != Path {
		t.Fatalf("the upload answered %d to %q: %s", resp.StatusCode, resp.Header.Get("Location"), text)
	}
	op := s.end(t)
	if op.State != StateDone || len(op.Result.Sessions) != 3 {
		t.Fatalf("the import ended as %+v", op)
	}
	page := s.page(t)
	for _, id := range op.Result.Sessions {
		if !strings.Contains(page, string(id)) {
			t.Errorf("the page does not list %s: %s", id, page)
		}
	}
	if strings.Contains(page, "hx-trigger") || strings.Contains(page, "private-name") {
		t.Errorf("the page of an ended import polls or names the file: %s", page)
	}
	s.free(t)
	s.log.want(t, s.staging, 0)

	// The same file again imports nothing and says so.
	if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusOK {
		t.Fatalf("the second upload = %d", code)
	}
	if op := s.end(t); op.State != StateDone || len(op.Result.Sessions) != 0 || op.Result.AlreadyImported != 3 {
		t.Errorf("the second import ended as %+v", op)
	}
}

// The page's script sends the token in a header and, with the form, in its field.
// The field is taken then, once and first; the header's token is the one checked.
//
//dsh:test DH-T-XINSPECT-14
func TestFormWithTheTokenTwice(t *testing.T) {
	s := serve(t, newForm(t, faulty{}), 0)
	file := zipField(zipBytes(t, os.DirFS(fixture)))
	kind, form := body(t, s.workspace(), file)
	if code, _ := s.submit(t, kind, strings.NewReader(form), web.HeaderToken, "another"); code != http.StatusForbidden {
		t.Errorf("a wrong token in the header = %d", code)
	}
	again := field{name: web.TokenField, value: "token"}
	for name, fields := range map[string][]field{"twice in the form": {again, s.workspace(), file}, "after the workspace": {s.workspace(), again, file}} {
		kind, form := body(t, fields...)
		if code, _ := s.submit(t, kind, strings.NewReader(form), web.HeaderToken, "token"); code != http.StatusBadRequest {
			t.Errorf("the token's field %s = %d", name, code)
		}
	}
	s.unstarted(t)
	if code, _ := s.submit(t, kind, strings.NewReader(form), web.HeaderToken, "token"); code != http.StatusOK {
		t.Fatalf("the script's upload = %d", code)
	}
	if op := s.end(t); op.State != StateDone || len(op.Result.Sessions) != 3 {
		t.Errorf("the import ended as %+v", op)
	}
}

// The page names why an import failed or a conversation was skipped by its reason
// and never quotes the archive's entries or what the files hold.
//
//dsh:test DH-T-XINSPECT-14
func TestErrorsOnThePageQuoteNothing(t *testing.T) {
	const private = "private-entry"
	good := chat("a", question)
	export := func(name, text string) []byte {
		src := exportOf("a", good)
		src[name] = &fstest.MapFile{Data: []byte(text)}
		return zipBytes(t, src)
	}
	for _, c := range []struct {
		name   string
		file   []byte
		state  State
		reason herr.Reason
		text   string
	}{
		{"an entry over the limit", export(private, strings.Repeat("x", 8<<10)), StateFailed, ReasonEntryTooLarge, "larger than the limit or than it declares"},
		{"a name outside the archive", export(private+`\x`, "x"), StateFailed, ReasonBadArchive, "not a whole and readable chat export"},
		{"a file of another conversation", export(conversationEntry("a"), strings.Replace(good, `"id":"a"`, `"id":"`+private+`"`, 1)), StateDone, ReasonMalformed, "the conversation cannot be read"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := serve(t, newLimitedForm(t, faulty{}, Config{MaxEntryBytes: 4 << 10}), 0)
			kind, form := body(t, s.workspace(), zipField(c.file))
			if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusOK {
				t.Fatalf("the upload = %d", code)
			}
			op, page := s.end(t), s.page(t)
			if op.State != c.state || !strings.Contains(page, c.text) || !strings.Contains(page, "("+string(c.reason)+")") {
				t.Errorf("the import ended as %+v and the page is %s", op, page)
			}
			if strings.Contains(page, private) {
				t.Errorf("the page quotes the archive: %s", page)
			}
			s.log.want(t, s.staging, 0, private)
		})
	}
}

// Markup in the title of a skipped conversation is text on the page.
//
//dsh:test DH-T-XINSPECT-14
func TestSkippedTitleIsEscaped(t *testing.T) {
	s := serve(t, newForm(t, faulty{}), 0)
	empty := strings.Replace(chat("a"), "About a", "<b>bold</b>", 1)
	kind, form := body(t, s.workspace(), zipField(zipBytes(t, exportOf("a", empty))))
	if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusOK {
		t.Fatalf("the upload = %d", code)
	}
	op, page := s.end(t), s.page(t)
	if op.State != StateDone || len(op.Result.Skipped) != 1 {
		t.Fatalf("the import ended as %+v", op)
	}
	if !strings.Contains(page, "<li>&lt;b&gt;bold&lt;/b&gt;: ") || strings.Contains(page, "<b>") {
		t.Errorf("the title is not escaped: %s", page)
	}
}

// An import that fails lists exactly the sessions it stored to a later request of
// the page and names its error, without the text of the store's message.
//
//dsh:test DH-T-XINSPECT-14
func TestFailedImportOnThePage(t *testing.T) {
	n := 0
	s := serve(t, newForm(t, faulty{importErr: func() error {
		if n++; n == 3 {
			return &store.Error{Code: store.CodeClosed, Msg: "private words"}
		}
		return nil
	}}), 0)
	kind, form := body(t, s.workspace(), zipField(zipBytes(t, exportOf("a", chat("a", question), "b", chat("b", question), "c", chat("c", question)))))
	if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusOK {
		t.Fatalf("the upload = %d", code)
	}
	op, page := s.end(t), s.page(t)
	if op.State != StateFailed || len(op.Result.Sessions) != 2 || strings.Count(page, "<li>") != 2 {
		t.Errorf("the import ended as %+v and the page is %s", op, page)
	}
	for _, id := range op.Result.Sessions {
		if held, _, err := s.place.store.Provenance(t.Context(), string(id)); err != nil || !held || !strings.Contains(page, string(id)) {
			t.Errorf("%s is stored: %t, %v; the page is %s", id, held, err, page)
		}
	}
	if !strings.Contains(page, "could not read or store the data ("+string(store.CodeClosed)+")") || strings.Contains(page, "private words") {
		t.Errorf("the page does not name the error, or quotes it: %s", page)
	}
	if s.page(t) != page {
		t.Error("a later request shows another result")
	}
	s.free(t)
}

// A file of exactly the limit is imported, and bytes after the form within the
// body's limit change nothing; a larger file, and a body that is too large after
// its form, are refused, with a length or without.
//
//dsh:test DH-T-XINSPECT-14
func TestFormLimits(t *testing.T) {
	export := storedZip(t)
	s := serve(t, newLimitedForm(t, faulty{}, Config{MaxArchiveBytes: int64(len(export))}), 0)
	over := append(bytes.Clone(export), 0)
	kind, form := body(t, s.workspace(), zipField(over))
	if code, reason := s.post(t, kind, strings.NewReader(form)); code != http.StatusRequestEntityTooLarge || reason != string(ReasonArchiveTooLarge) {
		t.Errorf("a file over the limit = %d %q", code, reason)
	}
	s.unstarted(t)
	kind, form = body(t, s.workspace(), zipField(export))
	tail := form + strings.Repeat("x", 2*formRoom)
	for name, post := range map[string]func(*testing.T, string, io.Reader) (int, string){"without a length": s.post,
		"with a length": func(t *testing.T, kind string, r io.Reader) (int, string) { return s.submit(t, kind, r) }} {
		if code, _ := post(t, kind, strings.NewReader(tail)); code != http.StatusRequestEntityTooLarge {
			t.Errorf("bytes over the body's limit after the form, %s = %d", name, code)
		}
		s.unstarted(t)
		if got := s.stored(t); got != 0 {
			t.Errorf("a refused body %s left %d sessions", name, got)
		}
	}
	if code, _ := s.post(t, kind, strings.NewReader(form+strings.Repeat("x", 1<<10))); code != http.StatusOK {
		t.Fatalf("a file of the limit with bytes after the form = %d", code)
	}
	if op := s.end(t); op.State != StateDone || len(op.Result.Sessions) != 3 {
		t.Errorf("the import ended as %+v", op)
	}
}

// A file part that goes past the limit without a length is never staged beyond
// it; one of exactly the limit is refused for nothing but what it holds.
//
//dsh:test DH-T-XINSPECT-14
func TestUploadIsCutAtTheLimit(t *testing.T) {
	const limit = 1 << 20
	s := serve(t, newLimitedForm(t, faulty{}, Config{MaxArchiveBytes: limit}), 0)
	remove := s.staging.remove
	var sizes []int64
	s.staging.remove = func(path string) error {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		sizes = append(sizes, info.Size())
		return remove(path)
	}
	kind, form := body(t, s.workspace(), zipField(make([]byte, 2*limit)))
	if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("a file of 2 MiB = %d", code)
	}
	s.unstarted(t)
	if len(sizes) == 0 || slices.Max(sizes) > limit {
		t.Errorf("the staging file held %d bytes at its removal, want at most %d", sizes, limit)
	}
	kind, form = body(t, s.workspace(), zipField(make([]byte, limit)))
	if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusOK {
		t.Fatalf("a file of the limit = %d", code)
	}
	if op := s.end(t); reasonOf(op.Err) != ReasonBadArchive || sizes[len(sizes)-1] != limit {
		t.Errorf("the import ended as %+v with a file of %d bytes", op, sizes)
	}
	s.free(t)
}

// An upload that breaks off inside its file has the same answer and leaves
// nothing, whether or not another host holds the guard once the file is locked.
//
//dsh:test DH-T-XINSPECT-13
func TestBrokenUpload(t *testing.T) {
	for _, c := range []struct {
		name string
		cut  int    // bytes missing at the end
		then string // what ends the body instead
		like string // what the file holds after a line break, before its boundary
	}{
		{"inside the file", 200, "", ""},
		{"inside the last boundary", 10, "", ""},
		{"before the end of the last boundary", 4, "", ""},
		{"inside the end of the last boundary", 3, "", ""},
		{"after another boundary", 4, "\r\n", ""},
		{"inside the next part's header", 4, "\r\nContent-Disposition: form-data; name=\"file\"; filename=\"b.zip\"\r\n", ""},
		{"after a file that holds a closing line", 4, "\r\n", "--\n"},
		{"after a file that holds the start of one", 4, "\r\n", "--x"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := serve(t, newForm(t, faulty{}), 0)
			kind, form := body(t, s.workspace(), zipField(zipBytes(t, os.DirFS(fixture))))
			if c.like != "" {
				_, boundary, _ := strings.Cut(kind, "boundary=")
				end := strings.LastIndex(form, "\r\n--"+boundary+"--")
				form = form[:end] + "\n--" + boundary + c.like + form[end:]
			}
			broken := func() (int, string) { return s.post(t, kind, strings.NewReader(form[:len(form)-c.cut]+c.then)) }
			code, reason := broken()
			if code != http.StatusBadRequest || s.reads.Load() == 0 {
				t.Errorf("the broken upload = %d %q after %d reads", code, reason, s.reads.Load())
			}
			s.unstarted(t)
			held := false
			s.staged = func() {
				if got := s.staging.files(t); len(got) != 1 {
					t.Errorf("the staging folder holds %q while the file is read", got)
				}
				s.staging.holdGuard(t)
				held = true
			}
			if again, why := broken(); again != code || why != reason || !held {
				t.Errorf("with the guard held %t the broken upload = %d %q, want %d %q", held, again, why, code, reason)
			}
			s.unstarted(t)
			s.log.want(t, s.staging, 0)
			if got := s.stored(t); got != 0 {
				t.Errorf("the broken uploads left %d sessions", got)
			}
			s.free(t)
		})
	}
}

// A ZIP that Go opens and refuses at once is closed, so its copy goes.
//
//dsh:test DH-T-XINSPECT-13
func TestInsecurePathInTheExport(t *testing.T) {
	t.Setenv("GODEBUG", "zipinsecurepath=0")
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	if _, err := w.Create("../outside.json"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	s := serve(t, newForm(t, faulty{}), 0)
	kind, form := body(t, s.workspace(), zipField(b.Bytes()))
	if code, reason := s.post(t, kind, strings.NewReader(form)); code != http.StatusOK {
		t.Fatalf("the upload = %d %q", code, reason)
	}
	if op := s.end(t); reasonOf(op.Err) != ReasonBadArchive || op.CopyLeft {
		t.Errorf("the import ended as %+v", op)
	}
	s.free(t)
}

// A form that is refused starts no import and leaves nothing; only a form whose
// fields before the file are right has its file read.
//
//dsh:test DH-T-XINSPECT-14
func TestRefusedForms(t *testing.T) {
	file := zipField(zipBytes(t, os.DirFS(fixture)))
	s := serve(t, newForm(t, faulty{}), 0)
	ws := s.workspace()
	for _, c := range []struct {
		name   string
		fields []field
		cut    int // bytes missing at the end
		code   int
		reads  bool
	}{
		{"no workspace", []field{file}, 0, http.StatusBadRequest, false},
		{"unknown workspace", []field{{name: "workspace", value: "none"}, file}, 0, http.StatusNotFound, false},
		{"another field first", []field{large(8), ws, file}, 0, http.StatusBadRequest, false},
		{"no file", []field{ws}, 0, http.StatusBadRequest, false},
		{"a file that is a text", []field{ws, {name: "file", value: "x"}}, 0, http.StatusBadRequest, false},
		{"a field after the file", []field{ws, file, large(8)}, 0, http.StatusBadRequest, true},
		{"a second file", []field{ws, file, file}, 0, http.StatusBadRequest, true},
		{"cut inside the file", []field{ws, file}, 200, http.StatusBadRequest, true},
		{"cut inside the last boundary", []field{ws, file}, 10, http.StatusBadRequest, true},
		{"cut before the end of the last boundary", []field{ws, file}, 4, http.StatusBadRequest, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s.reads.Store(0)
			kind, form := body(t, c.fields...)
			if code, _ := s.post(t, kind, strings.NewReader(form[:len(form)-c.cut])); code != c.code {
				t.Errorf("answered %d, want %d", code, c.code)
			}
			if got := s.reads.Load(); (got != 0) != c.reads {
				t.Errorf("the file part was read %d times", got)
			}
			s.unstarted(t)
			s.log.want(t, s.staging, 0)
		})
	}
}

// An upload whose sender stalls inside the file is refused at the route's time
// and leaves nothing.
//
//dsh:test DH-T-XINSPECT-14
func TestStalledUpload(t *testing.T) {
	s := serve(t, newForm(t, faulty{}), 300*time.Millisecond)
	kind, form := body(t, s.workspace(), zipField(zipBytes(t, os.DirFS(fixture))))
	r, w := io.Pipe()
	var sent sync.WaitGroup
	sent.Go(func() { _, _ = io.WriteString(w, form[:len(form)-200]) })
	t.Cleanup(func() { w.Close(); r.Close(); sent.Wait() })
	if code, _ := s.post(t, kind, r); code != http.StatusServiceUnavailable {
		t.Errorf("a stalled upload = %d", code)
	}
	s.unstarted(t)
}

// During an import a second upload is refused as busy without a read of its file,
// and one over the body's limit as too large, with a length or without; none
// disturbs the import.
//
//dsh:test DH-T-XINSPECT-14
func TestUploadDuringAnImport(t *testing.T) {
	entered, resume := make(chan struct{}), make(chan struct{})
	n := 0
	s := serve(t, newLimitedForm(t, faulty{importErr: func() error {
		if n++; n == 2 {
			close(entered)
			<-resume
		}
		return nil
	}}, Config{MaxArchiveBytes: 64 << 10}), 0)
	kind, form := body(t, s.workspace(), zipField(zipBytes(t, os.DirFS(fixture))))
	if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusOK {
		t.Fatalf("the upload = %d", code)
	}
	<-entered
	s.reads.Store(0)
	if page := s.page(t); !strings.Contains(page, `<progress max="3" value="1">`) || !strings.Contains(page, `hx-trigger="every 1s" `+web.RefreshAttr) {
		t.Errorf("the page shows no progress or does not mark its polls: %s", page)
	}
	before, _ := s.current()
	files, stored := s.staging.files(t), s.stored(t)
	if len(files) != 1 || stored != 1 {
		t.Errorf("inside the second conversation there are the files %q and %d sessions", files, stored)
	}
	largeKind, tooLarge := body(t, s.workspace(), zipField(make([]byte, 140<<10)))
	for _, c := range []struct {
		name, kind string
		r          io.Reader
		code       int
		reason     string
	}{
		{"within the limit", kind, strings.NewReader(form), http.StatusConflict, string(ReasonBusy)},
		{"that declares a length over the limit", largeKind, strings.NewReader(tooLarge), http.StatusRequestEntityTooLarge, ""},
		{"over the limit without a length", largeKind, io.MultiReader(strings.NewReader(tooLarge)), http.StatusRequestEntityTooLarge, ""},
	} {
		if code, reason := s.submit(t, c.kind, c.r); code != c.code || c.reason != "" && reason != c.reason {
			t.Errorf("an upload %s = %d %q, want %d %q", c.name, code, reason, c.code, c.reason)
		}
		if got := s.reads.Load(); got != 0 {
			t.Errorf("the file of an upload %s was read %d times", c.name, got)
		}
		if op, _ := s.current(); op.State != before.State || op.Done != before.Done || op.Total != before.Total || op.Workspace != before.Workspace {
			t.Errorf("after an upload %s the operation is %+v, before it %+v", c.name, op, before)
		}
		if got := s.staging.files(t); !slices.Equal(got, files) {
			t.Errorf("after an upload %s the staging folder holds %q, before it %q", c.name, got, files)
		}
		if got := s.stored(t); got != stored {
			t.Errorf("after an upload %s the home holds %d sessions, before it %d", c.name, got, stored)
		}
	}
	close(resume)
	if op := s.end(t); op.State != StateDone || len(op.Result.Sessions) != 3 {
		t.Errorf("the import ended as %+v", op)
	}
	s.free(t)
}

// A refused upload whose file cannot be removed has its own answer and one line
// in the log; the next upload sweeps the file. While another host holds the
// guard, an upload is refused without a file.
//
//dsh:test DH-T-XINSPECT-13
func TestRefusedUploadWithACopyLeft(t *testing.T) {
	export := storedZip(t)
	s := serve(t, newLimitedForm(t, faulty{}, Config{MaxArchiveBytes: int64(len(export))}), 0)
	remove := s.staging.remove
	s.staging.removeWait = 0
	s.staging.remove = func(path string) error { return &fs.PathError{Op: "remove", Path: path, Err: errors.New("in use")} }
	kind, form := body(t, s.workspace(), zipField(append(bytes.Clone(export), 0)))
	if code, reason := s.post(t, kind, strings.NewReader(form)); code != http.StatusRequestEntityTooLarge || reason != string(ReasonArchiveTooLarge) {
		t.Errorf("the refused upload = %d %q", code, reason)
	}
	s.log.want(t, s.staging, 1, "private-name")
	if got := s.staging.files(t); len(got) != 1 {
		t.Errorf("the staging folder holds %q, want the copy", got)
	}
	s.staging.remove = remove

	s.staging.guardWait = 20 * time.Millisecond
	release := s.staging.holdGuard(t)
	kind, form = body(t, s.workspace(), zipField(export))
	if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusInternalServerError {
		t.Errorf("an upload while the guard is held = %d", code)
	}
	s.log.want(t, s.staging, 1, "private-name")
	release()
	s.staging.guardWait = time.Minute
	if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusOK {
		t.Fatalf("the next upload = %d", code)
	}
	if op := s.end(t); op.State != StateDone || op.CopyLeft {
		t.Errorf("the import ended as %+v", op)
	}
	s.free(t)
	s.log.want(t, s.staging, 0)
}

// The component sweeps what a dead host left when it starts and with a collector
// that comes later, shares one importer, and takes its routes and its step with it.
//
//dsh:test DH-T-XINSPECT-13
func TestComponent(t *testing.T) {
	p := newPlace(t)
	s := newStaging(p.home, t.Logf)
	s.left(t, "dead")
	root, routes, sh := testkit.Tree(t), newRoutes(), shell.New()
	t.Cleanup(func() { root.Dispose() })
	must(home.Key.Provide(root, p.home))
	must(session.StoreKey.Provide(root, store.Store(p.store)))
	must(web.Key.Provide(root, routes))
	must(shell.Key.Provide(root, sh))
	if err := sh.Declare(root, shell.Region{Name: shell.RegionNav, Kind: shell.List}); err != nil {
		t.Fatal(err)
	}
	fiber := must(root.Use(Component, Config{}))
	if err := fiber.Wait(); err != nil {
		t.Fatal(err)
	}
	if got := s.files(t); len(got) != 0 {
		t.Errorf("the start left %q", got)
	}
	srv := httptest.NewServer(routes)
	t.Cleanup(srv.Close)
	if resp, _ := send(t, http.MethodGet, srv.URL+Path, "", "", nil); resp.StatusCode != http.StatusOK {
		t.Errorf("the page = %d", resp.StatusCode)
	}
	slot := must(must(Key.Get(root)).Reserve())
	kind, form := body(t, field{name: "workspace", value: p.ws.ID}, zipField(nil))
	if resp, _ := send(t, http.MethodPost, srv.URL+Path, "", kind, strings.NewReader(form)); resp.StatusCode != http.StatusConflict {
		t.Errorf("an upload while the service's importer is busy = %d", resp.StatusCode)
	}
	slot.Release()

	c := must(retention.New(p.home, p.blobs, retention.DefaultConfig(), nil))
	must(retention.Key.Provide(root, c))
	s.left(t, "dead")
	// The step is registered once the component has seen the collector.
	tick, late := time.NewTicker(10*time.Millisecond), time.After(5*time.Minute)
	defer tick.Stop()
	for !slices.Contains(must(c.Run(t.Context())).Steps, Name+".staging") {
		select {
		case <-tick.C:
		case <-late:
			t.Fatal("the collector has no step of the component")
		}
	}
	if got := s.files(t); len(got) != 0 {
		t.Errorf("the collector left %q", got)
	}
	fiber.Dispose()
	if resp, _ := send(t, http.MethodGet, srv.URL+Path, "", "", nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("the page after the component = %d", resp.StatusCode)
	}
	s.left(t, "dead")
	must(c.Run(t.Context()))
	if got := s.files(t); len(got) != 1 {
		t.Errorf("the collector swept after the component: %q", got)
	}
}

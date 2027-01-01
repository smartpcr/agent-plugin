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
		source: func(r io.Reader) io.Reader { return countedReader{r, &s.reads} }}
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
	resp, text := send(t, http.MethodPost, s.url, "", contentType, io.MultiReader(r), "Accept", "application/json", "HX-Request", "true")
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

// An import that fails lists exactly the sessions it stored to a later request of
// the page, with its error as text.
//
//dsh:test DH-T-XINSPECT-14
func TestFailedImportOnThePage(t *testing.T) {
	n := 0
	s := serve(t, newForm(t, faulty{importErr: func() error {
		if n++; n == 3 {
			return errors.New("<b>disk full</b>")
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
	if !strings.Contains(page, "&lt;b&gt;disk full") || strings.Contains(page, "<b>disk") {
		t.Errorf("the error is not text on the page: %s", page)
	}
	s.free(t)
}

// A file of exactly the limit is imported; a larger one, and a body that is too
// large after its form, are refused although neither says its length.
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
	if code, _ := s.post(t, kind, strings.NewReader(form+strings.Repeat("x", 2*formRoom))); code != http.StatusRequestEntityTooLarge {
		t.Errorf("bytes over the body's limit after the form = %d", code)
	}
	s.unstarted(t)
	if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusOK {
		t.Fatalf("a file of the limit = %d", code)
	}
	if op := s.end(t); op.State != StateDone || len(op.Result.Sessions) != 3 {
		t.Errorf("the import ended as %+v", op)
	}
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
// and one over the body's limit as too large; neither disturbs the import.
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
	}}, Config{MaxArchiveBytes: 1 << 20}), 0)
	kind, form := body(t, s.workspace(), zipField(zipBytes(t, os.DirFS(fixture))))
	if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusOK {
		t.Fatalf("the upload = %d", code)
	}
	<-entered
	s.reads.Store(0)
	if page := s.page(t); !strings.Contains(page, `<progress max="3" value="1">`) || !strings.Contains(page, "hx-trigger") {
		t.Errorf("the page shows no progress: %s", page)
	}
	if code, reason := s.post(t, kind, strings.NewReader(form)); code != http.StatusConflict || reason != string(ReasonBusy) {
		t.Errorf("a second upload = %d %q", code, reason)
	}
	kind, form = body(t, s.workspace(), zipField(make([]byte, 2<<20)))
	if code, _ := s.post(t, kind, strings.NewReader(form)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("a second upload over the limit = %d", code)
	}
	if got := s.reads.Load(); got != 0 {
		t.Errorf("the refused files were read %d times", got)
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

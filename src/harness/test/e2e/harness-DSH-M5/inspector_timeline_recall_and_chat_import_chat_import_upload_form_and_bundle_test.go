//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/chatimport"
)

// The e2e suite of Stage 9.7 (DH-D-XINSPECT-7, C227, P-284). What the exported
// component shows is driven over HTTP on temp homes; what needs the seams of the
// owning packages, or their built-host and browser set-ups, is their own named
// test, run once per package and required to print its PASS line.

const (
	cifFeature = "inspector_timeline_recall_and_chat_import_chat_import_upload_form_and_bundle.feature"
	cifOrigin  = "http://dsh.test"
	cifWho     = "X-Test-Who"
	cifRuns    = "docs/stories/harness-DSH-M1/evidence/runs/"

	cifReview   = 6584911518
	cifEvidence = "f16a95af99af0124a1b1e05a4a6b5c5dabc89946" // the final evidence commit
	cifSquash   = "1a7f390304914add3d52bbbe0e95784af6a29b30"
)

var (
	cifSuiteT *testing.T
	cifKW     map[string][]string
	cifOwned  map[string]*cifRun

	cifRegion  = regexp.MustCompile(`(?s)<section id="chat-import-status".*?</section>`)
	cifStateIn = regexp.MustCompile(`data-state="(\w*)"`)
	cifListed  = regexp.MustCompile(`<li><a href="/sessions/(ses_[0-9a-f]+)">`)
)

type cifPeer struct{ p access.Principal }

func (p cifPeer) ID() string                  { return p.p.ID }
func (p cifPeer) Principal() access.Principal { return p.p }
func (cifPeer) Context() context.Context      { return context.Background() }
func (cifPeer) FormToken() string             { return "token" }

func cifPrincipal(who string) access.Principal {
	if who == "" {
		return access.OwnerPrincipal()
	}
	return access.Principal{Kind: who, ID: who}
}

type cifNoResources struct{}

func (cifNoResources) Resolve(context.Context, access.From, string) ([]access.Resource, error) {
	return nil, nil
}

// cifStore is the home's store; before, when set, decides on the nth import.
type cifStore struct {
	*sqlite.Store
	before func(ctx context.Context, n int) error
	n      atomic.Int64
}

func (s *cifStore) Import(ctx context.Context, r io.Reader, o sqlite.ImportOptions) (store.Header, error) {
	if n := int(s.n.Add(1)); s.before != nil {
		if err := s.before(ctx, n); err != nil {
			return store.Header{}, err
		}
	}
	return s.Store.Import(ctx, r, o)
}

// cifHost is the chat import's component behind the real pipeline on a listener.
type cifHost struct {
	*vciHome
	store *cifStore
	fiber *cordis.Fiber
	im    chatimport.Importer
	sh    shell.Shell
	url   string
	dir   string // the staging folder
}

// cifStart starts a host; left names files of a dead host in its staging folder.
func cifStart(tb *pfoTB, limit int64, before func(context.Context, int) error, left ...string) *cifHost {
	h := &cifHost{vciHome: vciNewHome(tb), sh: shell.New()}
	h.store = &cifStore{Store: h.st, before: before}
	h.dir = filepath.Join(h.layout.Root(), chatimport.StagingDir)
	for _, name := range left {
		lssOK(home.EnsurePrivateDir(h.dir))
		lssOK(lssMust(home.CreatePrivateFile(filepath.Join(h.dir, name))).Close())
	}
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return cifOrigin }, Resolver: cifNoResources{},
		Peer: func(r *http.Request) (listen.Peer, bool) { return cifPeer{cifPrincipal(r.Header.Get(cifWho))}, true }})
	root := testkit.Tree(tb)
	lssMust(home.Key.Provide(root, h.layout))
	lssMust(session.StoreKey.Provide(root, store.Store(h.store)))
	lssMust(web.Key.Provide(root, routes))
	lssMust(shell.Key.Provide(root, h.sh))
	lssOK(h.sh.Declare(root, shell.Region{Name: shell.RegionNav, Kind: shell.List}))
	h.fiber = lssMust(root.Use(chatimport.Component, chatimport.Config{MaxArchiveBytes: limit}))
	lssOK(h.fiber.Wait())
	h.im = lssMust(chatimport.Key.Get(root))
	srv := httptest.NewServer(routes)
	tb.Cleanup(srv.Close)
	h.url = srv.URL + chatimport.Path
	return h
}

// form is an import form for h's workspace and the offset of its file's content.
func (h *cifHost) form(file []byte, more ...string) (kind string, body []byte, at int) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	lssOK(errors.Join(w.WriteField(web.TokenField, "token"), w.WriteField("workspace", h.ws.ID)))
	part := lssMust(w.CreateFormFile("file", "export.zip"))
	at = b.Len()
	lssMust(part.Write(file))
	for _, name := range more {
		lssOK(w.WriteField(name, "x"))
	}
	lssOK(w.Close())
	return w.FormDataContentType(), b.Bytes(), at
}

type cifAnswer struct {
	code         int
	reason, body string
}

// send makes a request as who. A body that is not a *bytes.Reader has no declared
// length. It may run beside the scenario, so it returns its error.
func (h *cifHost) send(method, who, kind string, r io.Reader) (a cifAnswer, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, h.url, r)
	if err != nil {
		return a, err
	}
	for k, v := range map[string]string{"Origin": cifOrigin, cifWho: who, "Content-Type": kind} {
		req.Header.Set(k, v)
	}
	if method == http.MethodPost {
		req.Header.Set("Accept", "application/json")
		req.Header.Set("HX-Request", "true")
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return a, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	a = cifAnswer{code: resp.StatusCode, body: string(b)}
	if err == nil && method == http.MethodPost && a.code >= http.StatusBadRequest {
		var p web.Problem
		err = json.Unmarshal(b, &p)
		a.reason = p.Reason
	}
	return a, err
}

func (h *cifHost) upload(kind string, body []byte, declared bool) cifAnswer {
	var r io.Reader = bytes.NewReader(body)
	if !declared {
		r = io.MultiReader(r)
	}
	return lssMust(h.send(http.MethodPost, "", kind, r))
}

// region is the status region of the page and its state.
func (h *cifHost) region() (string, string) {
	a := lssMust(h.send(http.MethodGet, "", "", nil))
	region := cifRegion.FindString(a.body)
	state := cifStateIn.FindStringSubmatch(region)
	if a.code != http.StatusOK || state == nil {
		h.tb.Fatalf("the page answered %d without a status region: %s", a.code, a.body)
	}
	return region, state[1]
}

func (h *cifHost) ended() (region, state string) {
	cifUntil(h.tb, "the import to end", func() bool {
		region, state = h.region()
		return state == string(chatimport.StateDone) || state == string(chatimport.StateFailed)
	})
	return region, state
}

func cifUntil(tb *pfoTB, what string, fact func() bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := procwait.Poll(ctx, fact); err != nil {
		tb.Fatalf("waiting for %s: %v", what, err)
	}
}

// files is the staging folder's files; a folder that is not there has none.
func (h *cifHost) files() (names []string) {
	list, err := os.ReadDir(h.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		h.tb.Fatal(err)
	}
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

func (h *cifHost) ids() (ids []string) {
	for _, s := range h.list() {
		ids = append(ids, s.Header.ID)
	}
	slices.Sort(ids)
	return ids
}

// clean requires an empty staging folder and a free slot.
func (h *cifHost) clean(what string) {
	if got := h.files(); len(got) != 0 {
		h.tb.Errorf("%s: the staging folder holds %q", what, got)
	}
	slot, err := h.im.Reserve()
	if err != nil {
		h.tb.Errorf("%s: the slot is not free: %v", what, err)
		return
	}
	slot.Release()
}

// untouched is clean after an upload that started no import. Its refusal is sent
// before its handler has let go of the slot, so that is waited for.
func (h *cifHost) untouched(what string) {
	cifUntil(h.tb, what+" to let go", func() bool { _, state := h.region(); return state == "" })
	h.clean(what)
	if n := h.store.n.Load(); n != 0 || len(h.list()) != 0 {
		h.tb.Errorf("%s: %d writes, %d sessions", what, n, len(h.list()))
	}
}

// cifZip is the synthetic export as a ZIP of size bytes, or of its own size when
// size is 0: a ZIP may have other bytes before it.
func cifZip(tb *pfoTB, size int) []byte {
	v := &vciState{tb: tb}
	v.fixture()
	b := lssMust(os.ReadFile(v.zip("export.zip", 0)))
	if size == 0 {
		return b
	}
	return append(make([]byte, size-len(b)), b...)
}

// ---- the owning packages' tests ----

type cifRun struct {
	code int
	out  string
	err  error
}

var cifNamed = regexp.MustCompile(`"(Test\w+)" of "([^"]+)"`)

// owned requires test's PASS line in a run of its package that exits 0. The first
// test asked of a package runs every one the feature names there.
func (s *cifState) owned(test, pkg string) {
	r := cifOwned[pkg]
	if r == nil {
		r = &cifRun{}
		cifOwned[pkg] = r
		var names []string
		for _, m := range cifNamed.FindAllStringSubmatch(string(lssMust(os.ReadFile(cifFeature))), -1) {
			if m[2] == pkg {
				names = append(names, m[1])
			}
		}
		args := []string{"test", "-v", "-count=1", "-timeout=10m"}
		if pkg == "internal/testkit/web" {
			args = append(args, "-tags=scenario")
		}
		mod := filepath.Join("..", "..", "..")
		if pkg == "internal/x/chatimport" {
			args = append(args, "-overlay="+cifOverlay(s.tb, mod))
		}
		args = append(args, "-run=^("+strings.Join(names, "|")+")$", "./"+pkg+"/")
		s.tb.Logf("go %s", strings.Join(args, " "))
		var stderr string
		r.code, r.out, stderr, r.err = tcrGo(11*time.Minute, mod, ldrGoEnv(), args...)
		r.out += stderr
	}
	lssOK(r.err)
	if got := lptCounts(r.out, test); r.code != 0 || got != [3]int{1, 0, 0} || strings.Contains(r.out, "--- SKIP: ") {
		s.tb.Fatalf("the run of %s exited %d, want 0; %s has %v PASS, FAIL and SKIP lines, want one PASS and no skip in the run\n%s", pkg, r.code, test, got, fsdTail(r.out, 60))
	}
}

// ---- the copy that is left, in the owning package ----

// cifProbe is added to package chatimport through a go test -overlay, since only
// the package can replace the staging code's remove function and lower its time.
const cifProbe = `package chatimport

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
)

// A staging file that cannot be removed is logged once, without a word of the
// export, and is gone before the next form import creates its own.
func TestE2ECopyLeft(t *testing.T) {
	export := storedZip(t)
	private := []string{"private-name", "Tides", "in Lisbon", "Tide *table*", "Four questions", "What do these show?"}
	for _, title := range private[1:] {
		if !bytes.Contains(export, []byte(title)) {
			t.Fatalf("the export has no %q", title)
		}
	}
	for name, refused := range map[string]bool{"finished import": false, "refused upload": true} {
		t.Run(name, func(t *testing.T) {
			s := serve(t, newLimitedForm(t, faulty{}, Config{MaxArchiveBytes: int64(len(export))}), 0)
			remove := s.staging.remove
			s.staging.removeWait = 20 * time.Millisecond
			var copied string
			s.staging.remove = func(path string) error {
				copied = filepath.Base(path)
				return &fs.PathError{Op: "remove", Path: path, Err: errors.New("in use")}
			}
			file, code, reason := export, http.StatusOK, ""
			if refused {
				file, code, reason = append(bytes.Clone(export), 0), http.StatusRequestEntityTooLarge, string(ReasonArchiveTooLarge)
			}
			kind, form := body(t, s.workspace(), zipField(file))
			if c, r := s.post(t, kind, strings.NewReader(form)); c != code || r != reason {
				t.Fatalf("the upload = %d %q", c, r)
			}
			if refused {
				for _, known := s.current(); known; _, known = s.current() {
					select {
					case <-s.moved:
					case <-time.After(5 * time.Minute):
						t.Fatal("the refused upload did not end")
					}
				}
			} else if op := s.end(t); op.State != StateDone || !op.CopyLeft || len(op.Result.Sessions) != 3 {
				t.Errorf("the import ended as %+v", op)
			} else if page := s.page(t); !strings.Contains(page, "The temporary copy of the uploaded file could not be removed.") {
				t.Errorf("the page does not tell of the copy: %s", page)
			}
			if got := s.staging.files(t); len(got) != 1 || got[0] != copied {
				t.Fatalf("the staging folder holds %q, want the copy %q", got, copied)
			}
			s.log.mu.Lock()
			if len(s.log.lines) != 1 || !strings.Contains(s.log.lines[0], "the staging file was not removed") {
				t.Errorf("logged %q, want the one failed removal", s.log.lines)
			}
			s.log.mu.Unlock()
			s.log.want(t, s.staging, 1, append(private, strings.TrimSuffix(copied, ".zip"))...)
			lock, err := fsx.TryLockBeyondEnd(filepath.Join(s.staging.dir, copied))
			if err != nil {
				t.Fatalf("the copy's lock is not free: %v", err)
			}
			lock.Unlock()
			must(s.im.Reserve()).Release()

			// What the folder holds at each removal, before and after it, and once
			// the next import's file is there.
			var steps [][]string
			s.staging.remove = func(path string) error {
				steps = append(steps, append([]string{"remove", filepath.Base(path)}, s.staging.files(t)...))
				err := remove(path)
				steps = append(steps, append([]string{"removed"}, s.staging.files(t)...))
				return err
			}
			s.staged = func() { steps = append(steps, append([]string{"created"}, s.staging.files(t)...)) }
			kind, form = body(t, s.workspace(), zipField(export))
			if c, r := s.post(t, kind, strings.NewReader(form)); c != http.StatusOK {
				t.Fatalf("the next upload = %d %q", c, r)
			}
			op := s.end(t)
			if stored := len(op.Result.Sessions) + op.Result.AlreadyImported; op.State != StateDone || op.CopyLeft || stored != 3 {
				t.Errorf("the next import ended as %+v", op)
			}
			t.Logf("the folder during the next import: %q", steps)
			if len(steps) != 5 || len(steps[2]) != 2 || steps[2][1] == copied {
				t.Fatalf("the folder was seen as %q", steps)
			}
			next := steps[2][1]
			want := [][]string{{"remove", copied, copied}, {"removed"}, {"created", next}, {"remove", next, next}, {"removed"}}
			if !slices.EqualFunc(steps, want, slices.Equal[[]string]) {
				t.Errorf("the folder was seen as %q, want %q", steps, want)
			}
			s.free(t)
			s.log.want(t, s.staging, 0)
		})
	}
}
`

// cifOverlay adds cifProbe to its package for one go command.
func cifOverlay(tb *pfoTB, mod string) string {
	dir := tb.TempDir()
	probe, overlay := filepath.Join(dir, "probe.go"), filepath.Join(dir, "overlay.json")
	at := filepath.Join(lssMust(filepath.Abs(mod)), "internal", "x", "chatimport", "zz_e2e_cif_test.go")
	lssOK(os.WriteFile(probe, []byte(cifProbe), 0o600))
	lssOK(os.WriteFile(overlay, lssMust(json.Marshal(map[string]any{"Replace": map[string]string{at: probe}})), 0o600))
	return overlay
}

// ---- one scenario ----

type cifState struct {
	tb      *pfoTB
	h       *cifHost
	answers map[string]cifAnswer
	most    int64 // the largest staging file seen
	region  string
	resume  func()
	cases   []string
	ends    map[string][2]string
	web     *lssHost
	routes  []web.Info
	nav     string

	git                alrGit
	body, head, block  string
	files              []string
	reviews            []pcgReview
	passed             pcgReview
	idReviewed, idHead string
}

func (s *cifState) limited(n, unit int64) { s.h = cifStart(s.tb, n*unit, nil) }

func (s *cifState) othersAsk() {
	kind, form, _ := s.h.form(cifZip(s.tb, 0))
	for _, who := range []string{"guest", access.KindShareViewer} {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			s.answers[method+" by a "+who] = lssMust(s.h.send(method, who, kind, bytes.NewReader(form)))
		}
	}
}

func (s *cifState) allAnswered(code int) {
	if len(s.answers) != 4 {
		s.tb.Fatalf("%d answers, want 4", len(s.answers))
	}
	for what, a := range s.answers {
		if a.code != code {
			s.tb.Errorf("%s = %d %s, want %d", what, a.code, a.body, code)
		}
	}
}

func (s *cifState) nothingStaged() {
	// The component's start makes the folder, for its sweep.
	if left := s.h.files(); len(left) != 0 {
		s.tb.Errorf("the staging folder holds %q", left)
	}
	s.h.untouched("a refused sender")
}

func (s *cifState) ownersEntry() {
	link := `href="` + chatimport.Path + `"`
	for _, who := range []string{"", "guest", access.KindShareViewer} {
		p := cifPrincipal(who)
		rq := ui.Req{Lang: "en", Principal: ui.Principal{Kind: p.Kind, ID: p.ID}}
		nav := s.h.sh.RenderRegion(context.Background(), rq, shell.RegionNav, shell.Scope{}, ui.SafeHTML{}).String()
		if got := strings.Contains(nav, link); got != (who == "") {
			s.tb.Errorf("the navigation of %q has the entry: %t\n%s", p.Kind, got, nav)
		}
	}
	s.h.region()
}

// overLimit sends the file up to the limit, waits until that is staged, and then
// sends the rest, while the staging file is measured.
func (s *cifState) overLimit(mib int) {
	kind, form, at := s.h.form(make([]byte, mib<<20))
	const limit = 1 << 20
	r, w := io.Pipe()
	type result struct {
		a   cifAnswer
		err error
	}
	answered := make(chan result, 1)
	go func() {
		a, err := s.h.send(http.MethodPost, "", kind, r)
		r.CloseWithError(errors.New("answered"))
		answered <- result{a, err}
	}()
	size := func() (n int64) {
		for _, name := range s.h.files() {
			if info, err := os.Stat(filepath.Join(s.h.dir, name)); err == nil {
				n = max(n, info.Size())
			}
		}
		s.most = max(s.most, n)
		return n
	}
	lssMust(w.Write(form[:at+limit]))
	// The form's reader keeps back what could be the start of a boundary.
	cifUntil(s.tb, "the limit to be staged", func() bool { return size() >= limit-4096 })
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		for rest := form[at+limit:]; len(rest) > 0; {
			n := min(len(rest), 32<<10)
			if _, err := w.Write(rest[:n]); err != nil {
				return // the answer came first
			}
			rest = rest[n:]
		}
		w.Close()
	}()
	var got result
	cifUntil(s.tb, "the answer", func() bool {
		size()
		select {
		case got = <-answered:
			return true
		default:
			return false
		}
	})
	<-sent
	lssOK(got.err)
	s.answers["the upload"] = got.a
}

func (s *cifState) refusedAs(code int) {
	if a := s.answers["the upload"]; a.code != code {
		s.tb.Errorf("the upload = %d %q, want %d", a.code, a.reason, code)
	}
}

func (s *cifState) neverOver(mib int64) {
	if s.most > mib<<20 || s.most < mib<<20-4096 {
		s.tb.Errorf("the staging file was seen with up to %d bytes", s.most)
	}
	s.tb.Logf("the largest size seen: %d bytes", s.most)
}

// imports uploads body, which must be imported in full.
func (s *cifState) imports(what, kind string, body []byte) {
	if a := s.h.upload(kind, body, false); a.code != http.StatusOK {
		s.tb.Fatalf("%s = %d %q", what, a.code, a.reason)
	}
	region, state := s.h.ended()
	if got := s.h.ids(); state != "done" || len(got) != vciCount || !slices.Equal(cifIDs(region), got) {
		s.tb.Errorf("%s ended as %s with the sessions %q: %s", what, state, got, region)
	}
	s.h.clean(what)
}

func cifIDs(region string) (ids []string) {
	for _, m := range cifListed.FindAllStringSubmatch(region, -1) {
		ids = append(ids, m[1])
	}
	slices.Sort(ids)
	return ids
}

func (s *cifState) exactLimit() {
	kind, form, _ := s.h.form(cifZip(s.tb, 1<<20))
	s.imports("an export of exactly the limit", kind, form)
}

var errCifFull = &store.Error{Code: sqlite.CodeFull, Msg: "private words"}

func cifFailAt(at int) func(context.Context, int) error {
	return func(_ context.Context, n int) error {
		if n == at {
			return errCifFull
		}
		return nil
	}
}

func (s *cifState) importedByForm() {
	kind, form, _ := s.h.form(cifZip(s.tb, 0))
	if a := s.h.upload(kind, form, true); a.code != http.StatusOK {
		s.tb.Fatalf("the upload = %d %q", a.code, a.reason)
	}
}

func (s *cifState) endsNamingTheError(want string) {
	region, state := s.h.ended()
	if s.region = region; state != want || !strings.Contains(region, `role="alert"`) ||
		!strings.Contains(region, "("+string(sqlite.CodeFull)+")") || strings.Contains(region, errCifFull.Msg) {
		s.tb.Errorf("the region ended as %s: %s", state, region)
	}
}

func (s *cifState) listsStored(n int) {
	if held := s.h.ids(); len(held) != n || !slices.Equal(cifIDs(s.region), held) || strings.Count(s.region, "<li>") != n {
		s.tb.Errorf("the store holds %q and the region lists %q: %s", held, cifIDs(s.region), s.region)
	}
	s.h.clean("the failed import")
}

// cifHold holds the second import until resume or the end of the import's context.
func cifHold() (before func(context.Context, int) error, entered chan struct{}, resume func()) {
	entered = make(chan struct{})
	gate := make(chan struct{})
	return func(ctx context.Context, n int) error {
		if n != 2 {
			return nil
		}
		close(entered)
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, entered, sync.OnceFunc(func() { close(gate) })
}

func cifEntered(tb *pfoTB, entered <-chan struct{}) {
	select {
	case <-entered:
	case <-time.After(2 * time.Minute):
		tb.Fatal("the import did not reach its second conversation")
	}
}

func (s *cifState) heldImport() {
	before, entered, resume := cifHold()
	s.h, s.resume = cifStart(s.tb, 64<<10, before), resume
	s.importedByForm()
	cifEntered(s.tb, entered)
}

func (s *cifState) threeMore() {
	region, state := s.h.region()
	files, ids := s.h.files(), s.h.ids()
	if state != "importing" || len(files) != 1 || len(ids) != 1 {
		s.tb.Fatalf("the held import is %s with the files %q and %d sessions", state, files, len(ids))
	}
	kind, small, _ := s.h.form(cifZip(s.tb, 0))
	largeKind, large, _ := s.h.form(make([]byte, 140<<10))
	for _, c := range []struct {
		name, kind string
		body       []byte
		declared   bool
	}{{"within", kind, small, false}, {"declared", largeKind, large, true}, {"undeclared", largeKind, large, false}} {
		s.answers[c.name] = s.h.upload(c.kind, c.body, c.declared)
		if now, _ := s.h.region(); now != region || !slices.Equal(s.h.files(), files) || !slices.Equal(s.h.ids(), ids) || s.h.store.n.Load() != 2 {
			s.tb.Errorf("after the upload %s: files %q, %d sessions, region %s", c.name, s.h.files(), len(s.h.ids()), now)
		}
	}
}

func (s *cifState) busyAnswers(busy int, reason string, large int) {
	if a := s.answers["within"]; a.code != busy || a.reason != reason {
		s.tb.Errorf("the upload within the limit = %d %q", a.code, a.reason)
	}
	for _, name := range []string{"declared", "undeclared"} {
		if a := s.answers[name]; a.code != large {
			s.tb.Errorf("the upload over the limit (%s) = %d %q", name, a.code, a.reason)
		}
	}
}

func (s *cifState) heldEnds() {
	s.resume()
	region, state := s.h.ended()
	if held := s.h.ids(); state != "done" || len(held) != vciCount || !slices.Equal(cifIDs(region), held) || s.h.store.n.Load() != vciCount {
		s.tb.Errorf("the held import ended as %s with %q after %d writes: %s", state, held, s.h.store.n.Load(), region)
	}
	s.h.clean("the held import")
}

// exit runs one way an upload ends. With held, the test has the guard from the
// moment the staging file is locked: create holds the guard until then.
func (s *cifState) exit(name string, held bool) string {
	var before func(context.Context, int) error
	var entered chan struct{}
	file := cifZip(s.tb, 0)
	switch name {
	case "unreadable archive":
		file = bytes.Repeat([]byte("no zip "), 1000)
	case "failed store write":
		before = cifFailAt(2)
	case "stopped component":
		before, entered, _ = cifHold()
	}
	h := cifStart(s.tb, 0, before)
	kind, form, at := h.form(file)
	r, w := io.Pipe()
	type result struct {
		a   cifAnswer
		err error
	}
	answered := make(chan result, 1)
	go func() {
		a, err := h.send(http.MethodPost, "", kind, r)
		r.CloseWithError(errors.New("answered"))
		answered <- result{a, err}
	}()
	half := at + len(file)/2
	lssMust(w.Write(form[:half]))
	cifUntil(s.tb, "the staging file", func() bool { return len(h.files()) == 1 })
	release := func() {}
	if held {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		guard := lssMust(fsx.Lock(ctx, h.dir+".lock"))
		cancel()
		release = sync.OnceFunc(func() { lssOK(guard.Unlock()) })
		defer release()
	}
	if name != "broken upload" {
		lssMust(w.Write(form[half:]))
	}
	w.Close()
	got := <-answered
	lssOK(got.err)
	end := fmt.Sprintf("%d %q", got.a.code, got.a.reason)
	switch name {
	case "broken upload":
		cifUntil(s.tb, "the broken upload to let go", func() bool { _, state := h.region(); return state == "" })
	case "stopped component":
		cifEntered(s.tb, entered)
		h.fiber.Dispose()
		end += fmt.Sprintf(", then %d", lssMust(h.send(http.MethodGet, "", "", nil)).code)
	default:
		region, state := h.ended()
		end += ", " + state
		if strings.Contains(region, "could not be removed") {
			end += " with a copy left"
		}
	}
	h.clean(name)
	return end + fmt.Sprintf(", %d sessions", len(h.ids()))
}

var cifEnds = map[string]string{
	"broken upload":      `400 "", 0 sessions`,
	"unreadable archive": `200 "", failed, 0 sessions`,
	"failed store write": `200 "", failed, 1 sessions`,
	"stopped component":  `200 "", then 404, 1 sessions`,
	"finished import":    `200 "", done, 3 sessions`,
}

func (s *cifState) exits() {
	for _, name := range s.cases {
		s.ends[name] = [2]string{s.exit(name, false), s.exit(name, true)}
		s.tb.Logf("%s: %q", name, s.ends[name])
	}
}

func (s *cifState) sameEnds() {
	for _, name := range s.cases {
		if want := cifEnds[name]; want == "" || s.ends[name] != [2]string{want, want} {
			s.tb.Errorf("%s ended as %q, want %q in both", name, s.ends[name], want)
		}
	}
}

func (s *cifState) sweptAtStart() {
	s.h = cifStart(s.tb, 0, nil, "dead.zip")
	s.h.region()
	s.h.clean("the start")
}

func (s *cifState) refusedBodies(table *godog.Table) error {
	return s.tb.run(func() {
		export := cifZip(s.tb, 0)
		kind, form, _ := s.h.form(export)
		moreKind, more, _ := s.h.form(export, "padding")
		tail := append(bytes.Clone(form), bytes.Repeat([]byte("x"), 128<<10)...)
		for _, row := range table.Rows[1:] {
			name, want := row.Cells[0].Value, lssMust(strconv.Atoi(row.Cells[1].Value))
			var a cifAnswer
			switch name {
			case "a further part after the file":
				a = s.h.upload(moreKind, more, false)
			case "cut off before its closing boundary":
				a = s.h.upload(kind, form[:len(form)-20], false)
			case "a whole form and bytes beyond the limit, no declared length":
				a = s.h.upload(kind, tail, false)
			case "a whole form and bytes beyond the limit, with declared length":
				a = s.h.upload(kind, tail, true)
			default:
				s.tb.Fatalf("no body for %q", name)
			}
			if a.code != want {
				s.tb.Errorf("%s = %d %q, want %d", name, a.code, a.reason, want)
			}
			s.h.untouched(name)
		}
	})
}

func (s *cifState) bytesWithinTheLimit() {
	kind, form, _ := s.h.form(cifZip(s.tb, 0))
	s.imports("a form followed by bytes within the limit", kind, append(form, bytes.Repeat([]byte("x"), 1<<10)...))
}

// ---- the security review ----

var (
	cifItem     = regexp.MustCompile(`(?m)^P-284 item \((\d)\): (pass|fail)\b`)
	cifCite     = regexp.MustCompile(`([\w./-]+\.(?:go|yml|js)):(\d+)`)
	cifTestName = regexp.MustCompile(`\bTest[A-Z]\w+`)
)

func (s *cifState) readPR(n int, title string) {
	gh := func(v any, path string) {
		code, so, se, err := ldrExec(2*time.Minute, ".", ldrGitEnv(), "gh", "api", "repos/"+alrSlug+"/pulls/"+path)
		lssOK(err)
		if code != 0 {
			s.tb.Fatalf("fail (preflight: service:github-test-repo): gh api: exit %d\n%s", code, fsdTail(se, 10))
		}
		lssOK(json.Unmarshal([]byte(so), v))
	}
	var pr struct {
		Merged bool
		Merge  string `json:"merge_commit_sha"`
		Body   string
		Head   struct{ SHA string }
	}
	gh(&pr, strconv.Itoa(n))
	gh(&s.reviews, strconv.Itoa(n)+"/reviews?per_page=100")
	if !pr.Merged || pr.Merge != cifSquash {
		s.tb.Fatalf("#%d: merged %t as %s, want %s", n, pr.Merged, pr.Merge, cifSquash)
	}
	s.git = alrGit{dir: lssMust(alrGit{dir: "."}.line("rev-parse", "--show-toplevel"))}
	lssMust(s.git.out("fetch", "--no-tags", "--quiet", "origin", "main", fmt.Sprintf("refs/pull/%d/head", n)))
	s.body, s.head = "\n"+strings.ReplaceAll(pr.Body, "\r\n", "\n"), pr.Head.SHA
	_, block, ok := strings.Cut(s.body, "\n## "+title+"\n")
	if !ok {
		s.tb.Fatalf("#%d has no block %q", n, title)
	}
	s.block, _, _ = strings.Cut(block, "\n## ")
}

// cifPaths is the paths of a block's file list.
func cifPaths(block string) (files []string) {
	for _, l := range fsdLines(block) {
		if strings.HasPrefix(l, "src/harness/internal/") || strings.HasPrefix(l, "tools/harness-gate/") {
			files = append(files, l)
		}
	}
	return files
}

func (s *cifState) reviewID(base, commit string, files []string) string {
	g := s.git
	g.in = lssMust(s.git.out(append([]string{"diff", "-U0", base, commit, "--"}, files...)...))
	id, _, _ := strings.Cut(lssMust(g.line("patch-id", "--verbatim")), " ")
	s.tb.Logf("review id of %s over %d files: %s", commit, len(files), id)
	return id
}

func (s *cifState) base(commit string) string {
	return lssMust(s.git.line("merge-base", cifSquash+"^", commit))
}

// completion is the first parent of the first commit by Forge's review crew after
// the reviewed one, or the head when there is none (P-202 (12)).
func (s *cifState) completion() string {
	for _, l := range lssMust(s.git.lines("log", "--first-parent", "--reverse", "--format=%H %ae", s.passed.Commit+".."+s.head)) {
		if sha, crew := strings.CutSuffix(l, " forge-architect@local"); crew {
			return lssMust(s.git.line("rev-parse", sha+"^"))
		}
	}
	return s.head
}

func (s *cifState) computeIDs() {
	if s.files = cifPaths(s.block); len(s.files) != 16 {
		s.tb.Fatalf("the block lists %d files", len(s.files))
	}
	i := slices.IndexFunc(s.reviews, func(r pcgReview) bool { return r.ID == cifReview })
	if i < 0 {
		s.tb.Fatalf("no review %d", cifReview)
	}
	s.passed = s.reviews[i]
	s.idReviewed = s.reviewID(s.base(s.passed.Commit), s.passed.Commit, s.files)
	head := s.completion()
	s.idHead = s.reviewID(s.base(head), head, s.files)
}

// sound is why r is no independent COMMENT review that passes items 1 to n, each
// with a line or a test of the reviewed commit under it.
func (s *cifState) sound(r pcgReview, files []string, n int) error {
	at := cifItem.FindAllStringSubmatchIndex(r.Body, -1)
	if r.State != "COMMENTED" || !strings.Contains(r.Body, "independent reviewer agent") || len(at) != n {
		return fmt.Errorf("review %d is %s with %d items, or names no independent reviewer agent", r.ID, r.State, len(at))
	}
	for i, m := range at {
		if k := r.Body[m[2]:m[3]]; k != strconv.Itoa(i+1) || r.Body[m[4]:m[5]] != "pass" {
			return fmt.Errorf("review %d: item %d is %q", r.ID, i+1, r.Body[m[0]:m[1]])
		}
		end := len(r.Body)
		if i+1 < n {
			end = at[i+1][0]
		}
		evidence, held := r.Body[m[1]:end], 0
		for _, c := range cifCite.FindAllStringSubmatch(evidence, -1) {
			j := slices.IndexFunc(files, func(f string) bool { return f == c[1] || strings.HasSuffix(f, "/"+c[1]) })
			if j < 0 {
				continue
			}
			src := lssMust(s.git.out("show", r.Commit+":"+files[j]))
			if line := lssMust(strconv.Atoi(c[2])); line < 1 || line > strings.Count(src, "\n")+1 {
				return fmt.Errorf("review %d, item %d cites %s, which is not at its commit", r.ID, i+1, c[0])
			}
			held++
		}
		for _, name := range cifTestName.FindAllString(evidence, -1) {
			if lssMust(s.git.yes("grep", "-q", "func "+name+"(", r.Commit, "--", "src/harness")) {
				held++
			}
		}
		if held == 0 {
			return fmt.Errorf("review %d, item %d names no line and no test of its commit", r.ID, i+1)
		}
	}
	return nil
}

func (s *cifState) soundReview(id int64, n int) {
	if s.passed.ID != id {
		s.tb.Fatalf("read review %d, want %d", s.passed.ID, id)
	}
	lssOK(s.sound(s.passed, s.files, n))
}

func (s *cifState) beforeLanes() {
	var first time.Time
	started := regexp.MustCompile(`(?m)^started: (\S+)\r?$`)
	for _, lane := range []string{"win", "wsl"} {
		names := lssMust(filepath.Glob(filepath.Join(s.git.dir, filepath.FromSlash(cifRuns), lane+"-"+alr7(cifEvidence)+"-*.txt")))
		if len(names) == 0 {
			s.tb.Fatalf("no %s lane record of %s", lane, cifEvidence)
		}
		for _, name := range names {
			b := string(lssMust(os.ReadFile(name)))
			m := started.FindStringSubmatch(b)
			if m == nil || !strings.Contains(b, "commit: "+cifEvidence) {
				continue // a test run alone, not a lane
			}
			at := lssMust(time.Parse(time.RFC3339, m[1]))
			s.tb.Logf("%s started %s", filepath.Base(name), m[1])
			if first.IsZero() || at.Before(first) {
				first = at
			}
		}
	}
	if first.IsZero() || !s.passed.At.Before(first) {
		s.tb.Errorf("the review was submitted %s and the first lane started %s", s.passed.At, first)
	}
}

func (s *cifState) coversCompletion() {
	if s.idReviewed == "" || s.idReviewed != s.idHead || strings.Count(s.block, s.idReviewed) < 2 || !strings.Contains(s.block, strconv.Itoa(cifReview)) {
		s.tb.Errorf("the ids are %s and %s; the block: %s", s.idReviewed, s.idHead, s.block)
	}
}

// coversMerge is P-202 (13): Forge's fix after the completion changed reviewed
// files, so the review that covers the merge is a later one.
func (s *cifState) coversMerge(n int) {
	block := pcgSection(s.body, "Security review after the merge (P-284)")
	files := cifPaths(block)
	for _, f := range s.files {
		if !slices.Contains(files, f) {
			s.tb.Errorf("the block after the merge does not list %s", f)
		}
	}
	// Every non-test Go file and bundle the merge changed is in the list (P-284 (8)).
	for _, f := range lssMust(s.git.changed(cifSquash+"^", cifSquash)) {
		if strings.HasSuffix(f, "_test.go") || !strings.HasSuffix(f, ".go") && !strings.HasSuffix(f, ".yml") {
			continue
		}
		if !slices.Contains(files, f) {
			s.tb.Errorf("the block after the merge does not list %s", f)
		}
	}
	merged := s.reviewID(cifSquash+"^", cifSquash, files)
	var last pcgReview
	for _, r := range s.reviews {
		if cifItem.MatchString(r.Body) && r.At.After(last.At) {
			last = r
		}
	}
	lssOK(s.sound(last, files, n))
	reviewed := s.reviewID(s.base(last.Commit), last.Commit, files)
	if !last.At.After(s.passed.At) || reviewed != merged {
		s.tb.Errorf("review %d of %s has the id %s, the squash commit %s", last.ID, last.Commit, reviewed, merged)
	}
	for _, want := range []string{cifSquash, merged, last.Commit, fmt.Sprintf("covered by review %d", last.ID)} {
		if !strings.Contains(block, want) {
			s.tb.Errorf("the block after the merge does not say %q", want)
		}
	}
}

// ---- without the bundle ----

func (s *cifState) listRoutes() {
	s.routes = s.web.routes.List()
	sh := lssMust(shell.Key.Get(s.web.ctx))
	p := access.OwnerPrincipal()
	s.nav = sh.RenderRegion(context.Background(), ui.Req{Lang: "en", Principal: ui.Principal{Kind: p.Kind, ID: p.ID}},
		shell.RegionNav, shell.Scope{}, ui.SafeHTML{}).String()
}

func (s *cifState) nothingMounted() {
	if len(s.routes) == 0 || !strings.Contains(s.nav, "<") {
		s.tb.Fatalf("the web profile has %d routes and the navigation %q", len(s.routes), s.nav)
	}
	for _, r := range s.routes {
		if strings.HasPrefix(r.Name, "chatimport.") || strings.Contains(r.Pattern, chatimport.Path) {
			s.tb.Errorf("the route %s %s is mounted", r.Name, r.Pattern)
		}
	}
	if strings.Contains(s.nav, "chat-import") {
		s.tb.Errorf("the navigation has the entry: %s", s.nav)
	}
	cifNoStaging(s.tb, s.web.root)
}

func cifNoStaging(tb *pfoTB, root string) {
	lssOK(filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasPrefix(d.Name(), chatimport.StagingDir) {
			tb.Errorf("%s exists", path)
		}
		if errors.Is(err, fs.ErrNotExist) {
			return nil // a running host's temporary file
		}
		return err
	}))
}

func (s *cifState) goldens(name string) {
	boot := filepath.Join("..", "..", "..", "internal", "boot")
	for file, want := range map[string]bool{
		filepath.Join(boot, "catalog", "testdata", "catalog.golden"):                    true,
		filepath.Join(boot, "profile", "bundles", "testdata", "composed", "web.golden"): false,
	} {
		if b := lssMust(os.ReadFile(file)); len(b) == 0 || bytes.Contains(b, []byte(name)) != want {
			s.tb.Errorf("%s names %s: %t, want %t", file, name, !want, want)
		}
	}
}

func (s *cifState) commandImports() {
	h := vciNewHome(s.tb)
	v := &vciState{tb: s.tb}
	v.fixture()
	if r := h.dsh(v.zip("export.zip", 0)); r.code != output.OK || len(h.list()) != vciCount {
		s.tb.Errorf("dsh import chat exited %d and the home holds %d sessions:\n%s", r.code, len(h.list()), r.all)
	}
	cifNoStaging(s.tb, h.layout.Root())
}

func InitializeScenario_inspector_timeline_recall_and_chat_import_chat_import_upload_form_and_bundle(ctx *godog.ScenarioContext) {
	s := &cifState{tb: &pfoTB{TB: cifSuiteT}, answers: map[string]cifAnswer{}, ends: map[string][2]string{}}
	lssTB = s.tb
	new(mcrTrace).register(ctx, cifKW)
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		return c, errors.Join(err, s.tb.end())
	})
	step := func(text string, f func()) { ctx.Step("^"+text+"$", func() error { return s.tb.run(f) }) }

	ctx.Step(`^(?:the browser test )?"(Test\w+)" of "([^"]+)" passes, which .+$`, func(test, pkg string) error {
		return s.tb.run(func() { s.owned(test, pkg) })
	})

	step(`a composition with "x\.chatimport" on`, func() { s.h = cifStart(s.tb, 0, nil) })
	step(`a guest and a share viewer request "chatimport\.status" and "chatimport\.upload"`, s.othersAsk)
	ctx.Step(`^each answer is (\d+)$`, func(code int) error { return s.tb.run(func() { s.allAnswered(code) }) })
	step(`nothing is staged and no session is written`, s.nothingStaged)
	step(`only the owner's navigation shows the entry, and the owner's page answers 200`, s.ownersEntry)

	ctx.Step(`^a host whose "maxArchiveBytes" is (\d+) (MiB|KiB)$`, func(n int64, unit string) error {
		return s.tb.run(func() { s.limited(n, map[string]int64{"MiB": 1 << 20, "KiB": 1 << 10}[unit]) })
	})
	ctx.Step(`^an upload with no declared length sends a file part of (\d+) MiB$`, func(n int) error { return s.tb.run(func() { s.overLimit(n) }) })
	ctx.Step(`^the answer is (\d+)$`, func(code int) error { return s.tb.run(func() { s.refusedAs(code) }) })
	ctx.Step(`^the staging file reached the limit and never held more than (\d+) MiB$`, func(n int64) error { return s.tb.run(func() { s.neverOver(n) }) })
	step(`the staging folder is empty and no import was started`, func() { s.h.untouched("the cut upload") })
	step(`an export of exactly 1 MiB is imported`, s.exactLimit)

	step(`a synthetic export of three conversations and a store that fails at the third`, func() { s.h = cifStart(s.tb, 0, cifFailAt(3)) })
	step(`it is imported through the form`, s.importedByForm)
	ctx.Step(`^the status region ends as "([^"]+)" and names the error$`, func(state string) error { return s.tb.run(func() { s.endsNamingTheError(state) }) })
	ctx.Step(`^it lists exactly the (\d+) sessions that the store holds$`, func(n int) error { return s.tb.run(func() { s.listsStored(n) }) })
	step(`a later request for the page shows the same result`, func() {
		if again, _ := s.h.region(); again != s.region {
			s.tb.Errorf("the region was %s and is %s", s.region, again)
		}
	})

	step(`a form import held inside its second conversation`, s.heldImport)
	step(`three more uploads arrive in turn`, s.threeMore)
	ctx.Step(`^the one within the limit gets (\d+) "([^"]+)" and the two over it, with and without a declared length, get (\d+)$`,
		func(busy int, reason string, large int) error {
			return s.tb.run(func() { s.busyAnswers(busy, reason, large) })
		})
	step(`after each there is no second staging file, operation or session`, func() {
		if len(s.answers) != 3 || len(s.h.files()) != 1 || len(s.h.ids()) != 1 || s.h.store.n.Load() != 2 {
			s.tb.Errorf("after %d uploads: files %q, %d sessions", len(s.answers), s.h.files(), len(s.h.ids()))
		}
	})
	step(`the held import then ends with its full result`, s.heldEnds)

	ctx.Step(`^the cases of an upload that ends, each with the guard free and with another holder on it:$`, func(t *godog.Table) error {
		for _, row := range t.Rows {
			s.cases = append(s.cases, row.Cells[0].Value)
		}
		return nil
	})
	step(`each case ends`, s.exits)
	step(`the staging folder is empty and the slot is free in both, with the same answer and result`, s.sameEnds)
	step(`a file put there before the component starts is gone when its routes answer`, s.sweptAtStart)

	ctx.Step(`^the staging code's remove function is replaced and its time lowered only inside "([^"]+)"$`, func(pkg string) error {
		return s.tb.run(func() { lssMust(os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(pkg), "staging_test.go"))) })
	})
	ctx.Step(`^these uploads are sent, each is refused as follows, starts no operation, writes no session, leaves no file and keeps no slot:$`, s.refusedBodies)
	step(`a whole form followed by bytes within the limit is imported`, s.bytesWithinTheLimit)
	ctx.Step(`^the real pipeline on a test server of "([^"]+)"$`, func(pkg string) error {
		return s.tb.run(func() { lssMust(os.Stat(filepath.Join("..", "..", "..", filepath.FromSlash(pkg), "pipeline_test.go"))) })
	})
	step(`the built "dsh" with its test hooks`, func() { lssMust(os.Stat(dshbin.Path(s.tb, "testhook"))) })

	ctx.Step(`^the merged pull request (\d+), its reviews and its "([^"]+)" block$`, func(n int, title string) error { return s.tb.run(func() { s.readPR(n, title) }) })
	step(`the review ids over the block's files are computed`, s.computeIDs)
	ctx.Step(`^review (\d+) is one COMMENT review by the independent reviewer agent with a pass and evidence for each of the (\d+) items$`,
		func(id int64, n int) error { return s.tb.run(func() { s.soundReview(id, n) }) })
	step(`it was submitted before the first lane of the final evidence commit started`, s.beforeLanes)
	step(`the review id at its commit equals the one at the completion head, as the block says`, s.coversCompletion)
	ctx.Step(`^a later review of all (\d+) items passes on a commit whose review id equals the squash commit's, as the block after the merge says$`,
		func(n int) error { return s.tb.run(func() { s.coversMerge(n) }) })

	step(`a browser that passes the preflight`, func() { browser.Require(s.tb) })

	step(`the shipped web profile as it is, started on a temp home`, func() { s.web = lssBoot(s.tb, false) })
	step(`its routes and navigation are listed`, s.listRoutes)
	step(`neither a chat import route nor the entry exists, and no staging folder is created`, s.nothingMounted)
	ctx.Step(`^the catalogue golden has "([^"]+)" and the composed web golden does not$`, func(name string) error { return s.tb.run(func() { s.goldens(name) }) })
	step(`the built "dsh import chat" still imports the synthetic export and makes no staging folder`, s.commandImports)
}

func TestE2E_inspector_timeline_recall_and_chat_import_chat_import_upload_form_and_bundle(t *testing.T) {
	var err error
	if cifKW, err = mcrKeywords(cifFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	cifSuiteT, cifOwned = t, map[string]*cifRun{}
	suite := godog.TestSuite{
		Name:                "inspector_timeline_recall_and_chat_import_chat_import_upload_form_and_bundle",
		ScenarioInitializer: InitializeScenario_inspector_timeline_recall_and_chat_import_chat_import_upload_form_and_bundle,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{cifFeature},
			TestingT: t,
			Strict:   true,
			// The steps print the trace Forge reads.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the chat import upload form and bundle scenarios failed")
	}
}

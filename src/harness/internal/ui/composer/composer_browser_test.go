//go:build scenario

package composer_test

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/access builds the access service and owner principal that gate the host/web routes the browser signs into; neither scenario nor launcher exposes them
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/assets mounts the host's asset component so the page loads the real served scripts and styles under test
	hostassets "github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/listen listen.Peer is the type the in-process host/web server's peer resolver returns to name the scenario's owner
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/host/web serves the page and routes under test in process through the product's own web server, config and response types
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session creates the session the page under test renders, through the product session service
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session/query builds the query service the page under test reads sessions through
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/session/store/sqlite opens the embedded SQLite store under t.TempDir() that backs the session the page renders
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui registers the composer's templates and request (ui.Register, Req, SafeHTML, Template) on the page under test
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/composer the component under test: its island, form, routes and draft store are mounted in the browser
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/keyhelp serves the keymap page whose device controls rebind the composer's chords in the browser
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keyhelp"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/keys the keymap registry and preference the composer's newline and submit chords are read from
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/keys"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/prefs defines the in-memory preference store the keymap preference is read from
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	//lint:ignore scenarioimport R3 component scenario (architecture.md sec. 6.5, P-1a): internal/ui/shell the shell that hosts the composer island, its regions and page scripts on the page under test
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
)

type scenarioOwner struct{}

func (scenarioOwner) ID() string                  { return "p1" }
func (scenarioOwner) Principal() access.Principal { return access.OwnerPrincipal() }
func (scenarioOwner) Context() context.Context    { return context.Background() }
func (scenarioOwner) FormToken() string           { return "form-p1" }

var (
	pageView = ui.Register[template.HTML]("composer.test.page",
		template.Must(ui.Template("composer.test").Parse(`{{define "composer.test.page"}}{{.}}{{end}}`)))
)

// rig is the page server's switches and what it saw.
type rig struct {
	mu    sync.Mutex
	posts []url.Values
	// shortcuts is each post's X-Dsh-Shortcut, the key that sent it ("" for none).
	shortcuts []string
	// slowSave holds the next draft save until the page that sent it has left
	// (its reload's GET reached the server), at most slowFor, before the host
	// sees it; saves counts the draft saves the server received.
	slowSave atomic.Bool
	saves    atomic.Int32
	// landed is closed once the slow save has reached the host; the session
	// page is not served while a slow save is out.
	landed chan struct{}
	// gone is closed when a GET of the session page arrives: the page that
	// sent the slow save has left.
	gone chan struct{}
	// uploaded receives each file name posted to the upload route, which
	// answers its chip once release is closed.
	uploaded chan string
	release  chan struct{}
	// slowView holds the answer to the next read of composer.view, made at
	// once, until viewGo is closed; viewHeld is closed once it is held.
	slowView atomic.Bool
	viewHeld chan struct{}
	viewGo   chan struct{}
	// failView answers every read of composer.view 503 while set.
	failView atomic.Bool
	// slowModule holds the answer to the next GET of the vendored "lexical"
	// module until moduleGo is closed; moduleHeld is closed once it is held.
	slowModule atomic.Bool
	moduleHeld chan struct{}
	moduleGo   chan struct{}
	// failModule answers the next GET of that module 404.
	failModule atomic.Bool
	// keys is the registry whose table the page carries.
	keys *keys.Registry
}

// slowFor bounds a slow save's wait for its page to leave: the 2 s the save
// was once held for plus the 15 s the test waits on a stored draft.
const slowFor = 17 * time.Second

func (r *rig) held() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.landed
}

// left returns gone, made on first use.
func (r *rig) left() chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gone == nil {
		r.gone = make(chan struct{})
	}
	return r.gone
}

// leave closes gone once.
func (r *rig) leave() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gone == nil {
		r.gone = make(chan struct{})
	}
	select {
	case <-r.gone:
	default:
		close(r.gone)
	}
}

func (r *rig) sent() []url.Values {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]url.Values(nil), r.posts...)
}

// keyed is the X-Dsh-Shortcut of each post, in order.
func (r *rig) keyed() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.shortcuts...)
}

// within polls fact (scenario.Poll) for at most d and reports whether it held.
// Callers pass the old deadline plus the interval the replaced loop slept.
func within(t *testing.T, d time.Duration, fact func() bool) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	return scenario.Poll(ctx, fact) == nil
}

// registry is ui.keys' registry as the product composes it: its own Defaults
// (composer.send on Ctrl+Enter among them) and the composer's Commands, with
// the owner's stored rebinding of the line break to Ctrl+J.
func registry(t *testing.T) *keys.Registry {
	km, err := prefs.Define(prefs.NewMemory(), keys.KeymapPref, keys.Keymap{})
	if err != nil {
		t.Fatal(err)
	}
	r := keys.New(km)
	for _, c := range append(append([]keys.Command(nil), keys.Defaults...), composer.Commands...) {
		if _, err := r.Add(c); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Rebind(context.Background(), access.OwnerPrincipal(), composer.CommandNewline, "Ctrl+J"); err != nil {
		t.Fatal(err)
	}
	return r
}

// composerPage serves GET /sessions/s1, a page holding the composer island over
// store, with the shell's real island loader, ui.keys' dispatcher script and
// the #ui-keys table of registry. The prompt route is a stand-in that records
// each post's fields and answers 303 to the session page.
func composerPage(t *testing.T, store *composer.Store) (*httptest.Server, *rig) {
	return composerPageWith(t, store, false)
}

// composerPageWith is composerPage; with lexical the vendored Lexical modules
// join the page's import map, so the island mounts its editor, and GET
// /sessions/s1/completions/mention answers one file (session.complete's
// shape; host/routes/sessions tests the route itself).
func composerPageWith(t *testing.T, store *composer.Store, lexical bool) (*httptest.Server, *rig) {
	bg := context.Background()
	root := scenario.Tree(t)
	st, err := sqlite.Open(bg, filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close(bg) })
	h, err := session.NewService(root, st, session.Config{}).Create(bg, nil,
		session.CreateOptions{Header: session.Header{ID: "s1", Cwd: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close(bg) })
	var origin string
	routes := web.New(web.Config{}, web.Options{Resolver: access.Stores{Sessions: query.New(st)},
		Origin: func() string { return origin },
		Peer:   func(*http.Request) (listen.Peer, bool) { return scenarioOwner{}, true }})
	s := shell.New(shell.WithRoutes(routes))
	reg := registry(t)
	page := web.Route{Name: "test.session", Method: http.MethodGet, Pattern: "/sessions/{sid}",
		Access: access.On(access.Session("sid")), Kind: web.Page,
		Handle: func(rq *web.Request) web.Response {
			f, err := composer.NewForm(rq, store, nil)
			if err != nil {
				return &web.Problem{Status: http.StatusInternalServerError}
			}
			return web.View(pageView, template.HTML(composer.Element(rq.Context(), s, rq.Env(), f).String()))
		}}
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := web.Key.Provide(ctx, routes); err != nil {
			return err
		}
		if _, err := access.Key.Provide(ctx, access.NewService(ctx)); err != nil {
			return err
		}
		scripts := append(shell.PageScripts(), keys.Script())
		if lexical {
			scripts = append(scripts, composer.Libraries()...)
		}
		if _, err := routes.Scripts(ctx, scripts...); err != nil {
			return err
		}
		if err := s.Declare(ctx, shell.Region{Name: shell.RegionHead, Kind: shell.List}); err != nil {
			return err
		}
		if err := s.Contribute(ctx, keys.Head()); err != nil {
			return err
		}
		if err := s.Declare(ctx, shell.Region{Name: shell.RegionKeys, Kind: shell.One}); err != nil {
			return err
		}
		if err := s.Contribute(ctx, shell.Contribution{Region: shell.RegionKeys, ID: "test.keys",
			Render: func(ctx context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
				return reg.Table(ctx, rq)
			}}); err != nil {
			return err
		}
		if err := s.AddIsland(ctx, composer.Island()); err != nil {
			return err
		}
		if err := s.AddIsland(ctx, shell.UploadIsland()); err != nil {
			return err
		}
		if _, err := routes.Handle(ctx, composer.Routes(store, nil, nil, s, t.Logf)...); err != nil {
			return err
		}
		_, err := routes.Handle(ctx, page, keyhelp.KeymapRoute(reg))
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	if af, err := root.Use(hostassets.Component, cordis.None{}); err != nil || af.Wait() != nil {
		t.Fatal(err, af.Wait())
	}
	routes.SetLayout(s.Render)
	n := &rig{landed: make(chan struct{}), uploaded: make(chan string, 4), release: make(chan struct{}),
		viewHeld: make(chan struct{}), viewGo: make(chan struct{}),
		moduleHeld: make(chan struct{}), moduleGo: make(chan struct{}), keys: reg}
	close(n.landed)
	module := lexicalURL(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/sessions/s1/draft" {
			n.saves.Add(1)
			if n.slowSave.CompareAndSwap(true, false) {
				// The save lands even though the page that sent it has gone.
				select {
				case <-n.left():
				case <-time.After(slowFor):
				}
				routes.ServeHTTP(w, r.WithContext(context.WithoutCancel(r.Context())))
				close(n.held())
				return
			}
		}
		if r.Method == http.MethodGet && r.URL.Path == "/sessions/s1/composer" && n.failView.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/sessions/s1/composer" && n.slowView.CompareAndSwap(true, false) {
			// Read now, answered late: the answer is the revision as it was.
			rec := httptest.NewRecorder()
			routes.ServeHTTP(rec, r)
			close(n.viewHeld)
			select {
			case <-n.viewGo:
			case <-r.Context().Done():
				return
			}
			for k, v := range rec.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == module {
			if n.failModule.CompareAndSwap(true, false) {
				http.NotFound(w, r)
				return
			}
			if n.slowModule.CompareAndSwap(true, false) {
				close(n.moduleHeld)
				select {
				case <-n.moduleGo:
				case <-r.Context().Done():
					return
				}
			}
		}
		if r.Method == http.MethodGet && r.URL.Path == "/sessions/s1" {
			n.leave()
			<-n.held()
		}
		if lexical && r.Method == http.MethodGet && r.URL.Path == "/sessions/s1/completions/mention" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"trigger":"mention","groups":[{"name":"files","candidates":[{"kind":"file","token":"@src/main.go","label":"src/main.go"}]}]}`))
			return
		}
		if lexical && r.Method == http.MethodGet && r.URL.Path == "/sessions/s1/completions/command" {
			// One command, /review, offered for any prefix of its name.
			cs := ``
			if strings.HasPrefix("review", r.URL.Query().Get("q")) {
				cs = `{"kind":"command","token":"/review","label":"review"}`
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"trigger":"command","groups":[{"name":"commands","candidates":[` + cs + `]}]}`))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/sessions/s1/prompt" {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			n.mu.Lock()
			n.posts = append(n.posts, r.PostForm)
			n.shortcuts = append(n.shortcuts, r.Header.Get("X-Dsh-Shortcut"))
			n.mu.Unlock()
			http.Redirect(w, r, "/sessions/s1", http.StatusSeeOther)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/sessions/s1/uploads" {
			_, fh, err := r.FormFile("file")
			if err != nil || r.FormValue("_token") != "form-p1" {
				http.Error(w, "bad upload", http.StatusBadRequest)
				return
			}
			n.uploaded <- fh.Filename
			<-n.release
			// As session.upload does: the stored file is listed on the draft.
			if err := (composer.Hook{S: store}).Attached(r.Context(), access.OwnerPrincipal(), "s1", "att-"+fh.Filename, fh.Filename); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"attachments":[{"ref":"att-` + fh.Filename + `","name":"` + fh.Filename + `"}]}`))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/sessions/s1/attachments" {
			// As session.attach does: a ref the session holds is listed on the
			// draft again, no bytes posted; "att-gone" no longer verifies.
			if err := r.ParseForm(); err != nil || r.PostForm.Get("_token") != "form-p1" || r.PostForm.Has("file") {
				http.Error(w, "bad attach", http.StatusBadRequest)
				return
			}
			ref, name := r.PostForm.Get("ref"), r.PostForm.Get("name")
			n.uploaded <- "ref:" + ref
			<-n.release
			if ref == "att-gone" {
				http.Error(w, "the stored object does not verify", http.StatusUnprocessableEntity)
				return
			}
			if err := (composer.Hook{S: store}).Attached(r.Context(), access.OwnerPrincipal(), "s1", ref, name); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"attachments":[{"ref":"` + ref + `","name":"` + name + `"}]}`))
			return
		}
		routes.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv, n
}

// lexicalURL is where the page's import map sends the island's import of
// "lexical".
func lexicalURL(t *testing.T) string {
	t.Helper()
	for _, s := range composer.Libraries() {
		if s.Specifier == "lexical" {
			return s.URL
		}
	}
	t.Fatal(`composer.Libraries has no "lexical" module`)
	return ""
}

// The composer island in a real Chromium (C77, ui-chat.md §6.1): typed text is
// saved as the draft at its revision with no send and is there after a reload;
// a key pressed while an input method composes is left alone; the line break
// follows #ui-keys (rebound to Ctrl+J here); and Enter sends the form with the
// draft's request id and the revision its last save stored. An edit left in
// flight by a reload is restored; Ctrl+Enter (composer.send) also sends.
func TestComposerIslandInABrowser(t *testing.T) {
	store := composer.NewMemory()
	srv, n := composerPage(t, store)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	ready := func() {
		t.Helper()
		if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
			t.Fatal(err)
		}
	}
	value := func() string {
		t.Helper()
		v, err := scenario.Eval[string](b, `document.querySelector('#composer-text').value`)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	stored := func(want string) composer.Draft {
		t.Helper()
		var d composer.Draft
		if !within(t, 15*time.Second+50*time.Millisecond, func() bool {
			var err error
			d, err = store.Get(context.Background(), access.OwnerPrincipal(), "s1")
			if err != nil {
				t.Fatal(err)
			}
			return d.Text == want
		}) {
			t.Fatalf("stored draft %+v, want text %q", d, want)
		}
		return d
	}
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	ready()
	first, _ := store.Get(context.Background(), access.OwnerPrincipal(), "s1")
	if err := b.SendKeys("#composer-text", "unsent words"); err != nil {
		t.Fatal(err)
	}
	saved := stored("unsent words")
	if saved.Rev <= first.Rev || saved.RequestID != first.RequestID {
		t.Fatalf("saved %+v from %+v, want a later revision of the same draft", saved, first)
	}
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	ready()
	if v := value(); v != "unsent words" {
		t.Fatalf("after a reload the composer holds %q, want the unsent text", v)
	}

	// An edit made while a save is in flight, then a reload before it is saved:
	// the host has only the earlier save, and the page restores the edit and
	// saves it over that save, with no conflict shown.
	n.mu.Lock()
	n.landed = make(chan struct{})
	n.gone = make(chan struct{})
	n.mu.Unlock()
	n.slowSave.Store(true)
	before := n.saves.Load()
	if _, err := scenario.Eval[bool](b, `(() => { const t = document.querySelector('#composer-text'); t.focus(); t.setSelectionRange(t.value.length, t.value.length); return true; })()`); err != nil {
		t.Fatal(err)
	}
	if err := b.SendKeys("#composer-text", " first"); err != nil {
		t.Fatal(err)
	}
	if !within(t, 15*time.Second+20*time.Millisecond, func() bool { return n.saves.Load() != before }) {
		t.Fatal("no draft save started")
	}
	if err := b.SendKeys("#composer-text", " latest"); err != nil {
		t.Fatal(err)
	}
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	ready()
	if v := value(); v != "unsent words first latest" {
		t.Fatalf("after leaving during a save the composer holds %q, want the latest edit", v)
	}
	stored("unsent words first latest")
	if s, err := b.Text(".composer-strip"); err == nil && s != "" {
		t.Fatalf("the composer shows %q after restoring its own edit, want no conflict", s)
	}
	if _, err := scenario.Eval[bool](b, `(() => { const t = document.querySelector('#composer-text'); t.value = 'unsent words'; t.dispatchEvent(new Event('input', { bubbles: true })); return true; })()`); err != nil {
		t.Fatal(err)
	}
	stored("unsent words")

	composing, err := scenario.Eval[bool](b, `(() => {
		const t = document.querySelector('#composer-text');
		t.focus();
		t.setSelectionRange(t.value.length, t.value.length);
		const e = new KeyboardEvent('keydown', { key: 'Enter', isComposing: true, bubbles: true, cancelable: true });
		return t.dispatchEvent(e);
	})()`)
	if err != nil {
		t.Fatal(err)
	}
	if !composing || len(n.sent()) != 0 {
		t.Fatalf("Enter while composing: not cancelled = %v, %d posts; want it left to the input method", composing, len(n.sent()))
	}
	for _, chord := range []string{`{ key: 'Enter', shiftKey: true }`, `{ key: 'j', ctrlKey: true }`} {
		if _, err := scenario.Eval[bool](b, `document.querySelector('#composer-text').dispatchEvent(new KeyboardEvent('keydown', Object.assign(`+chord+`, { bubbles: true, cancelable: true })))`); err != nil {
			t.Fatal(err)
		}
	}
	if v := value(); v != "unsent words\n" {
		t.Fatalf("after Shift+Enter and Ctrl+J the composer holds %q, want one line break (Ctrl+J, as #ui-keys rebinds it)", v)
	}
	if len(n.sent()) != 0 {
		t.Fatalf("%d posts before Enter, want none", len(n.sent()))
	}
	if err := b.SendKeys("#composer-text", "more"); err != nil {
		t.Fatal(err)
	}
	last := stored("unsent words\nmore")
	if err := b.SendKeys("#composer-text", "\r"); err != nil {
		t.Fatal(err)
	}
	// The count below is the check; a send that never arrives fails it.
	within(t, 15*time.Second+50*time.Millisecond, func() bool { return len(n.sent()) > 0 })
	got := n.sent()
	if len(got) != 1 {
		t.Fatalf("Enter sent %d posts, want 1", len(got))
	}
	p := got[0]
	// A form submission sends a textarea's line breaks as CRLF (HTML §4.10.21.8).
	if strings.ReplaceAll(p.Get("text"), "\r\n", "\n") != "unsent words\nmore" || p.Get("requestId") != first.RequestID || p.Get("_token") != "form-p1" {
		t.Fatalf("Enter posted %v, want the text without a break, the draft's request id %s and the form token", p, first.RequestID)
	}
	if rev := p.Get("rev"); rev == "" || rev != strconv.FormatUint(last.Rev, 10) {
		t.Fatalf("Enter posted rev %q, want the last saved revision %d", rev, last.Rev)
	}
	// The send names the key that made it, for shell usage counting (C175).
	if k := n.keyed(); len(k) != 1 || k[0] != composer.CommandSubmit {
		t.Fatalf("Enter posted X-Dsh-Shortcut %q, want [%s]", k, composer.CommandSubmit)
	}

	// ui.keys' own composer.send (Ctrl+Enter, pressed as a person does) sends
	// too, on the page the send redirected to.
	ready()
	if _, err := scenario.Eval[bool](b, `(document.querySelector('#composer-text').focus(), true)`); err != nil {
		t.Fatal(err)
	}
	if err := b.PressChord("Ctrl+Enter"); err != nil {
		t.Fatal(err)
	}
	within(t, 15*time.Second+50*time.Millisecond, func() bool { return len(n.sent()) >= 2 })
	if got := n.sent(); len(got) != 2 || got[1].Get("requestId") != first.RequestID {
		t.Fatalf("Ctrl+Enter: posts %v, want a second send of the draft", got)
	}
	if k := n.keyed(); len(k) != 2 || k[1] != "composer.send" {
		t.Fatalf("Ctrl+Enter posted X-Dsh-Shortcut %q, want composer.send second", k)
	}
	// The send's redirect loads a page; close only once it has.
	ready()
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// The composer says it is ready only once the Lexical editor is laid over the
// textarea: laying it moves Send, so a click aimed before it lands elsewhere.
// While a module the editor needs is still loading there is no data-ready.
func TestComposerIsReadyOnlyOnceTheEditorIsLaid(t *testing.T) {
	srv, n := composerPageWith(t, composer.NewMemory(), true)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	state := func() string {
		t.Helper()
		v, err := scenario.Eval[string](b, `(() => { const c = document.querySelector('dsh-composer'); return 'wired=' + !!c.form + ' ready=' + c.dataset.ready + ' editor=' + !!c.querySelector('#composer-editor'); })()`)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	n.slowModule.Store(true)
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-n.moduleHeld:
	case <-time.After(15 * time.Second):
		t.Fatal("the island did not ask for the lexical module")
	}
	// The island asks for the module as it connects, so it has connected by
	// the time this is evaluated.
	if got, want := state(), "wired=true ready=undefined editor=false"; got != want {
		t.Fatalf("while the lexical module is held the composer is %q, want %q", got, want)
	}
	close(n.moduleGo)
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"]`); err != nil {
		t.Fatal(err)
	}
	if got, want := state(), "wired=true ready=yes editor=true"; got != want {
		t.Fatalf("once ready the composer is %q, want %q", got, want)
	}
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// Where a Lexical module does not load, the textarea is the composer, and it
// still becomes ready: what waits on data-ready is not left waiting.
func TestComposerIsReadyWithoutTheEditor(t *testing.T) {
	srv, n := composerPageWith(t, composer.NewMemory(), true)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	n.failModule.Store(true)
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea#composer-text`); err != nil {
		t.Fatal(err)
	}
	if n.failModule.Load() {
		t.Fatal("the composer became ready without asking for the lexical module")
	}
	editor, err := scenario.Eval[bool](b, `!!document.querySelector('#composer-editor')`)
	if err != nil {
		t.Fatal(err)
	}
	if editor {
		t.Fatal("the editor is laid though the lexical module answered 404")
	}
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// DH-D-UICHAT-2 and -3 (TC-29 browser half, DH-ADR-21): in the Lexical island, "@"
// opens the mention menu; Enter picks the file as a chip in the text (and does
// not send), the textarea and the saved draft carry its token, and undo takes
// the chip back out, leaving the "@" typed.
func TestComposerChipsInTheLexicalIsland(t *testing.T) {
	store := composer.NewMemory()
	srv, n := composerPageWith(t, store, true)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	eval := func(js string) bool {
		t.Helper()
		ok, err := scenario.Eval[bool](b, js)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	stored := func(want string) {
		t.Helper()
		var d composer.Draft
		if !within(t, 15*time.Second, func() bool {
			d, _ = store.Get(context.Background(), access.OwnerPrincipal(), "s1")
			return d.Text == want
		}) {
			t.Fatalf("stored draft %q, want %q", d.Text, want)
		}
	}
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] #composer-editor[contenteditable="true"]`); err != nil {
		t.Fatal(err)
	}
	if err := b.SendKeys("#composer-editor", "see @"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`#composer-menu [role="option"][aria-selected="true"][data-token="@src/main.go"]`); err != nil {
		t.Fatal(err)
	}
	if err := b.PressChord("Enter"); err != nil {
		t.Fatal(err)
	}
	chip := `(() => { const c = document.querySelectorAll('#composer-editor [data-chip]'); return c.length === 1 && c[0].dataset.chip === '@src/main.go' && c[0].textContent === '@src/main.go' && document.querySelector('#composer-menu').hidden && document.querySelector('#composer-text').value === 'see @src/main.go '; })()`
	if !within(t, 10*time.Second, func() bool { return eval(chip) }) {
		v, _ := scenario.Eval[string](b, `document.querySelector('#composer-editor').innerText + ' | ' + document.querySelector('#composer-text').value`)
		t.Fatalf("after picking the file the composer holds %q, want one chip @src/main.go", v)
	}
	stored("see @src/main.go ")
	if got := n.sent(); len(got) != 0 {
		t.Fatalf("Enter on the menu sent %v", got)
	}
	if err := b.PressChord("Ctrl+z"); err != nil {
		t.Fatal(err)
	}
	gone := `(() => !document.querySelector('#composer-editor [data-chip]') && document.querySelector('#composer-text').value === 'see @')()`
	if !within(t, 10*time.Second, func() bool { return eval(gone) }) {
		v, _ := scenario.Eval[string](b, `document.querySelector('#composer-editor').innerText + ' | ' + document.querySelector('#composer-text').value`)
		t.Fatalf("after undo the composer holds %q, want the chip gone and %q", v, "see @")
	}
	stored("see @")
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// A draft's chips come back from its text on a reload: a command picked as the
// first word and an attachment's chip. Deleting the attachment's chip takes the
// upload off the draft, so the next reload lists it no more, and the command
// chip stays one token while the text after it is edited (DH-D-UICHAT-2).
func TestComposerChipsAfterAReload(t *testing.T) {
	store := composer.NewMemory()
	who := access.OwnerPrincipal()
	if err := (composer.Hook{S: store}).Attached(context.Background(), who, "s1", "att-a.txt", "a.txt"); err != nil {
		t.Fatal(err)
	}
	d, _ := store.Get(context.Background(), who, "s1")
	if _, err := store.Save(context.Background(), who, "s1", "/review [a.txt](dsh-attachment:att-a.txt) more", d.Rev, d.RequestID); err != nil {
		t.Fatal(err)
	}
	srv, _ := composerPageWith(t, store, true)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	eval := func(js string) bool {
		t.Helper()
		ok, err := scenario.Eval[bool](b, js)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	holds := func(what, js string) {
		t.Helper()
		if !within(t, 10*time.Second, func() bool { return eval(js) }) {
			v, _ := scenario.Eval[string](b, `[...document.querySelectorAll('#composer-editor [data-chip]')].map((c) => c.dataset.chip).join(',') + ' | ' + document.querySelector('#composer-text').value`)
			t.Fatalf("%s: the composer holds %q", what, v)
		}
	}
	open := func() {
		t.Helper()
		if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
			t.Fatal(err)
		}
		if err := b.WaitVisible(`dsh-composer[data-ready="yes"] #composer-editor[contenteditable="true"]`); err != nil {
			t.Fatal(err)
		}
	}
	chips := func(want ...string) string {
		return `(() => { const c = [...document.querySelectorAll('#composer-editor [data-chip]')].map((c) => c.dataset.chip); return JSON.stringify(c) === '["` + strings.Join(want, `","`) + `"]'; })()`
	}
	open()
	holds("restored", chips("/review", "[a.txt](dsh-attachment:att-a.txt)"))
	// The caret at the end: five Backspaces take " more", the sixth the chip.
	eval(`(() => { const e = document.querySelector('#composer-editor'); e.focus(); const s = getSelection(); s.selectAllChildren(e); s.collapseToEnd(); return true; })()`)
	for range 6 {
		if err := b.PressChord("Backspace"); err != nil {
			t.Fatal(err)
		}
	}
	holds("chip deleted", `document.querySelector('#composer-text').value === '/review ' && !document.querySelector('#composer-attachments li')`)
	if !within(t, 15*time.Second, func() bool {
		d, _ = store.Get(context.Background(), who, "s1")
		return d.Text == "/review " && len(d.Attachments) == 0
	}) {
		t.Fatalf("stored draft %+v, want the text without the chip and no attachment", d)
	}
	open()
	holds("reloaded", chips("/review")+` && !document.querySelector('#composer-attachments li')`)
	eval(`(() => { const e = document.querySelector('#composer-editor'); e.focus(); const s = getSelection(); s.selectAllChildren(e); s.collapseToEnd(); return true; })()`)
	if err := b.SendKeys("#composer-editor", "now"); err != nil {
		t.Fatal(err)
	}
	holds("edited after the command", chips("/review")+` && document.querySelector('#composer-text').value === '/review now'`)
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// A "/" query restored unfinished is text, not a command chip: typing on
// completes it from the menu, and only the pick makes the chip. A command
// word the host does not offer stays text even with a space after it.
func TestComposerUnfinishedCommandAfterAReload(t *testing.T) {
	b, srv, _, holds, chips, store := chipRig(t, "/rev")
	holds("restored", chips()+` && document.querySelector('#composer-text').value === '/rev'`)
	if err := b.SendKeys("#composer-editor", "iew"); err != nil {
		t.Fatal(err)
	}
	holds("menu", `!document.querySelector('#composer-menu').hidden && document.querySelector('#composer-menu [role=option]').dataset.token === '/review'`)
	if err := b.PressChord("Enter"); err != nil {
		t.Fatal(err)
	}
	holds("picked", chips("/review")+` && document.querySelector('#composer-text').value === '/review '`)
	who := access.OwnerPrincipal()
	var d composer.Draft
	if !within(t, 15*time.Second, func() bool {
		d, _ = store.Get(context.Background(), who, "s1")
		return d.Text == "/review "
	}) {
		t.Fatalf("stored draft %+v, want the picked command", d)
	}
	holds("saved", `(() => { const c = document.querySelector('dsh-composer'); return !c.dirty && !c.saving && !c.syncing && document.querySelector('form.composer-form').dataset.rev === '`+strconv.FormatUint(d.Rev, 10)+`'; })()`)
	if d2, _ := store.Get(context.Background(), who, "s1"); d2.Rev != d.Rev {
		t.Fatalf("draft moved on to %+v after the page settled at %+v", d2, d)
	}
	if _, err := store.Save(context.Background(), who, "s1", "/rev more", d.Rev, d.RequestID); err != nil {
		t.Fatal(err)
	}
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	holds("unknown command", `document.querySelector('#composer-text').value === '/rev more' && `+chips())
	// The host's answer for "rev" has landed by now; it made no chip.
	time.Sleep(time.Second)
	holds("still no chip", chips())
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// Taking an attachment's chip out and sending at once, before the autosave,
// sends the message with the upload detached, so it does not go with it.
// Where fetch gets no answer the browser posts the form itself, and that
// post says the same.
func TestComposerSendRightAfterAChipIsDeleted(t *testing.T) {
	for _, fallback := range []bool{false, true} {
		t.Run(map[bool]string{false: "fetch", true: "native"}[fallback], func(t *testing.T) {
			sendRightAfterAChipIsDeleted(t, fallback)
		})
	}
}

func sendRightAfterAChipIsDeleted(t *testing.T, fallback bool) {
	b, _, rg, holds, _, _ := chipRig(t, "hi [a.txt](dsh-attachment:att-a.txt)")
	if fallback {
		if _, err := scenario.Eval[bool](b, `(() => { const f = window.fetch; window.fetch = (u, o) => (o && o.method === 'POST' && String(u).endsWith('/prompt') ? Promise.reject(new TypeError('offline')) : f(u, o)); return true; })()`); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.PressChord("Backspace"); err != nil {
		t.Fatal(err)
	}
	if err := b.PressChord("Enter"); err != nil {
		t.Fatal(err)
	}
	if !within(t, 10*time.Second, func() bool { return len(rg.sent()) == 1 }) {
		holds("sent", `false`)
	}
	if p := rg.sent()[0]; p.Get("detach") != "att-a.txt" || strings.Contains(p.Get("text"), "dsh-attachment") {
		t.Fatalf("sent %v, want the text without the chip and detach=att-a.txt", p)
	}
	// The send's answer leads to the session page again.
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] #composer-editor[contenteditable="true"]`); err != nil {
		t.Fatal(err)
	}
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// chipRig opens a Lexical composer page whose draft holds text and lists one
// upload, a.txt, with the caret at the end of the editor.
func chipRig(t *testing.T, text string) (*scenario.Browser, *httptest.Server, *rig, func(what, js string), func(want ...string) string, *composer.Store) {
	t.Helper()
	store := composer.NewMemory()
	who := access.OwnerPrincipal()
	if err := (composer.Hook{S: store}).Attached(context.Background(), who, "s1", "att-a.txt", "a.txt"); err != nil {
		t.Fatal(err)
	}
	d, _ := store.Get(context.Background(), who, "s1")
	if _, err := store.Save(context.Background(), who, "s1", text, d.Rev, d.RequestID); err != nil {
		t.Fatal(err)
	}
	srv, rg := composerPageWith(t, store, true)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	eval := func(js string) bool {
		t.Helper()
		ok, err := scenario.Eval[bool](b, js)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	holds := func(what, js string) {
		t.Helper()
		if !within(t, 10*time.Second, func() bool { return eval(js) }) {
			v, _ := scenario.Eval[string](b, `[...document.querySelectorAll('#composer-editor [data-chip]')].map((c) => c.dataset.chip).join(',') + ' | ' + document.querySelector('#composer-text').value`)
			t.Fatalf("%s: the composer holds %q", what, v)
		}
	}
	chips := func(want ...string) string {
		return `(() => { const c = [...document.querySelectorAll('#composer-editor [data-chip]')].map((c) => c.dataset.chip); return JSON.stringify(c) === '` + chipJSON(want) + `'; })()`
	}
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] #composer-editor[contenteditable="true"]`); err != nil {
		t.Fatal(err)
	}
	eval(`(() => { const e = document.querySelector('#composer-editor'); e.focus(); const s = getSelection(); s.selectAllChildren(e); s.collapseToEnd(); return true; })()`)
	return b, srv, rg, holds, chips, store
}

func chipJSON(want []string) string {
	if len(want) == 0 {
		return `[]`
	}
	return `["` + strings.Join(want, `","`) + `"]`
}

// The composer's <dsh-upload> in a real Chromium (DH-D-UICORE-8,
// DH-T-UICORE-14 browser half): on a draft with no attachments, a file pasted
// in the message is posted to session.upload with the form token while Send
// is held, and its chip shows in the (until then hidden) attachment list with
// no reload; a file dropped on the composer follows. Neither sends a message.
func TestComposerUploadsPastedAndDroppedFiles(t *testing.T) {
	store := composer.NewMemory()
	srv, n := composerPage(t, store)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	eval := func(js string) bool {
		ok, err := scenario.Eval[bool](b, js)
		return err == nil && ok
	}
	if !within(t, 15*time.Second, func() bool {
		return eval(`!!(customElements.get('dsh-upload') && document.querySelector('dsh-upload').wired)`)
	}) {
		t.Fatal("<dsh-upload> was not loaded around the composer's upload form")
	}
	if !eval(`(() => { const ul = document.querySelector('#composer-attachments'); return !!ul && ul.hidden && ul.children.length === 0; })()`) {
		t.Fatal("an empty draft has no hidden #composer-attachments list for the first chip")
	}
	file := func(name string) string {
		return `(() => { const d = new DataTransfer(); d.items.add(new File(['hello'], '` + name + `', { type: 'text/plain' })); return d; })()`
	}
	if !eval(`(() => { const e = new ClipboardEvent('paste', { clipboardData: ` + file("a.txt") + `, bubbles: true, cancelable: true }); return !document.querySelector('#composer-text').dispatchEvent(e); })()`) {
		t.Fatal("the paste of a file was not taken")
	}
	select {
	case got := <-n.uploaded:
		if got != "a.txt" {
			t.Fatalf("uploaded %q, want a.txt", got)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the pasted file was not posted to session.upload")
	}
	if !eval(`document.querySelector('#composer-send').disabled && document.querySelector('dsh-upload').hasAttribute('busy')`) {
		t.Fatal("Send is not held while the upload is in flight")
	}
	close(n.release)
	chips := func(want string) {
		t.Helper()
		js := `(() => { const ul = document.querySelector('#composer-attachments'); return !ul.hidden && Array.from(ul.querySelectorAll('li[data-ref]'), (li) => li.textContent).join(',') === '` + want + `' && !document.querySelector('#composer-send').disabled; })()`
		if !within(t, 15*time.Second, func() bool { return eval(js) }) {
			h, _ := scenario.Eval[string](b, `document.querySelector('#composer').outerHTML`)
			t.Fatalf("chips not %q with Send released: %s", want, h)
		}
	}
	chips("a.txt")
	if !eval(`(() => { const e = new DragEvent('drop', { dataTransfer: ` + file("b.txt") + `, bubbles: true, cancelable: true }); return !document.querySelector('#composer').dispatchEvent(e); })()`) {
		t.Fatal("the drop of a file was not taken")
	}
	chips("a.txt,b.txt")
	if len(n.sent()) != 0 {
		t.Fatalf("uploading sent %d messages, want none", len(n.sent()))
	}

	// Upload then edit: each upload moved the draft to a new revision, which
	// the composer takes, so the next save lands with no conflict shown.
	bg := context.Background()
	draft := func(fact func(composer.Draft) bool) composer.Draft {
		t.Helper()
		var d composer.Draft
		if !within(t, 15*time.Second, func() bool {
			var err error
			d, err = store.Get(bg, access.OwnerPrincipal(), "s1")
			return err == nil && fact(d)
		}) {
			t.Fatalf("stored draft %+v never matched", d)
		}
		return d
	}
	if err := b.SendKeys("#composer-text", "see files"); err != nil {
		t.Fatal(err)
	}
	draft(func(d composer.Draft) bool { return d.Text == "see files" && len(d.Attachments) == 2 })
	if s, err := b.Text(".composer-strip"); err == nil && s != "" {
		t.Fatalf("saving after an upload shows %q, want no conflict", s)
	}

	// Upload then send: the send carries the revision the last upload stored,
	// so the host clears exactly the text sent.
	if !eval(`(() => { const e = new DragEvent('drop', { dataTransfer: ` + file("c.txt") + `, bubbles: true, cancelable: true }); return !document.querySelector('#composer').dispatchEvent(e); })()`) {
		t.Fatal("the drop of a file was not taken")
	}
	chips("a.txt,b.txt,c.txt")
	last := draft(func(d composer.Draft) bool { return len(d.Attachments) == 3 })
	if err := b.SendKeys("#composer-text", "\r"); err != nil {
		t.Fatal(err)
	}
	within(t, 15*time.Second, func() bool { return len(n.sent()) > 0 })
	got := n.sent()
	if len(got) != 1 || got[0].Get("text") != "see files" || got[0].Get("rev") != strconv.FormatUint(last.Rev, 10) {
		t.Fatalf("sent %v, want the text at the last upload's revision %d", got, last.Rev)
	}
	cleared, err := store.Clear(bg, access.OwnerPrincipal(), "s1", got[0].Get("requestId"), last.Rev)
	if err != nil || !cleared {
		t.Fatalf("clearing the sent draft: cleared %v, %v; want the sent text cleared", cleared, err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// A gallery file dropped on the composer is staged by reference
// (DH-ADR-UICHAT-9) as a job of <dsh-upload>'s queue: while session.attach
// answers late, the element is busy and Send is held, so a send submitted at
// once posts nothing; once staged its chip shows and the composer reads the
// revision the attach stored, so Send carries it. A ref whose object no longer
// verifies is refused in its row, lists nothing and releases Send.
func TestComposerHoldsSendWhileAReferenceStages(t *testing.T) {
	store := composer.NewMemory()
	srv, n := composerPage(t, store)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	eval := func(js string) bool {
		ok, err := scenario.Eval[bool](b, js)
		return err == nil && ok
	}
	if !within(t, 15*time.Second, func() bool {
		return eval(`!!(customElements.get('dsh-upload') && document.querySelector('dsh-upload').wired)`)
	}) {
		t.Fatal("<dsh-upload> was not loaded")
	}
	eval(`(() => { window.busyEvents = []; document.querySelector('dsh-upload').addEventListener('dsh:upload-busy', (e) => window.busyEvents.push(e.detail.busy)); return true; })()`)
	bg := context.Background()
	draft := func(fact func(composer.Draft) bool) composer.Draft {
		t.Helper()
		var d composer.Draft
		if !within(t, 15*time.Second, func() bool {
			var err error
			d, err = store.Get(bg, access.OwnerPrincipal(), "s1")
			return err == nil && fact(d)
		}) {
			t.Fatalf("stored draft %+v never matched", d)
		}
		return d
	}
	if err := b.SendKeys("#composer-text", "see shot"); err != nil {
		t.Fatal(err)
	}
	draft(func(d composer.Draft) bool { return d.Text == "see shot" })
	drop := func(ref, name string) {
		t.Helper()
		js := `(() => { const d = new DataTransfer(); d.setData('application/x-dsh-attachment', JSON.stringify({ref: '` + ref + `', name: '` + name + `'})); ` +
			`const e = new DragEvent('drop', { dataTransfer: d, bubbles: true, cancelable: true }); return !document.querySelector('#composer').dispatchEvent(e); })()`
		if !eval(js) {
			t.Fatalf("the drop of %s was not taken", ref)
		}
		select {
		case got := <-n.uploaded:
			if got != "ref:"+ref {
				t.Fatalf("posted %q to session.attach, want ref:%s", got, ref)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("the dropped %s was not posted to session.attach", ref)
		}
	}
	drop("att-r1", "shot.png")
	if !eval(`document.querySelector('#composer-send').disabled && document.querySelector('dsh-upload').hasAttribute('busy') && JSON.stringify(window.busyEvents) === '[true]'`) {
		v, _ := scenario.Eval[string](b, `JSON.stringify(window.busyEvents) + ' ' + document.querySelector('#composer-send').disabled`)
		t.Fatalf("Send is not held while the reference stages: %s", v)
	}
	// Send at once: the form is submitted while the reference stages.
	if !eval(`(() => { document.querySelector('#composer-send').form.requestSubmit(); return true; })()`) {
		t.Fatal("the immediate send could not be submitted")
	}
	close(n.release)
	released := `(() => { const ul = document.querySelector('#composer-attachments'); return !ul.hidden && Array.from(ul.querySelectorAll('li[data-ref]'), (li) => li.dataset.ref).join(',') === 'att-r1' && !document.querySelector('#composer-send').disabled && !document.querySelector('dsh-upload').hasAttribute('busy'); })()`
	if !within(t, 15*time.Second, func() bool { return eval(released) }) {
		h, _ := scenario.Eval[string](b, `document.querySelector('#composer').outerHTML`)
		t.Fatalf("the staged reference's chip did not show with Send released: %s", h)
	}
	staged := draft(func(d composer.Draft) bool { return len(d.Attachments) == 1 && d.Attachments[0].Ref == "att-r1" })
	if got := n.sent(); len(got) != 0 {
		t.Fatalf("a send submitted while the reference staged posted %v, want nothing", got)
	}

	// The same file dropped again is listed once, as on the draft.
	drop("att-r1", "shot.png")
	if !within(t, 15*time.Second, func() bool {
		return eval(released + ` && JSON.stringify(window.busyEvents) === '[true,false,true,false]'`)
	}) {
		h, _ := scenario.Eval[string](b, `document.querySelector('#composer').outerHTML`)
		t.Fatalf("the reference dropped twice is not listed once: %s", h)
	}
	staged = draft(func(d composer.Draft) bool { return len(d.Attachments) == 1 && d.Rev > staged.Rev })

	drop("att-gone", "old.png")
	refused := `(() => Array.from(document.querySelectorAll('dsh-upload .upload-error'), (s) => s.textContent).some((s) => s.includes('422')) && !document.querySelector('dsh-upload').hasAttribute('busy') && !document.querySelector('#composer-send').disabled)()`
	if !within(t, 15*time.Second, func() bool { return eval(refused) }) {
		h, _ := scenario.Eval[string](b, `document.querySelector('#composer').outerHTML`)
		t.Fatalf("the unverifiable reference was not refused in its row: %s", h)
	}
	if !eval(`JSON.stringify(window.busyEvents) === '[true,false,true,false,true,false]' && document.querySelectorAll('#composer-attachments li[data-ref]').length === 1`) {
		v, _ := scenario.Eval[string](b, `JSON.stringify(window.busyEvents)`)
		t.Fatalf("the refused reference listed a chip or left the queue busy (busy events %s)", v)
	}
	if d := draft(func(composer.Draft) bool { return true }); len(d.Attachments) != 1 || d.Rev != staged.Rev {
		t.Fatalf("the refused reference changed the draft to %+v, want %+v", d, staged)
	}

	if err := b.SendKeys("#composer-text", "\r"); err != nil {
		t.Fatal(err)
	}
	within(t, 15*time.Second, func() bool { return len(n.sent()) > 0 })
	got := n.sent()
	if len(got) != 1 || got[0].Get("text") != "see shot" || got[0].Get("rev") != strconv.FormatUint(staged.Rev, 10) {
		t.Fatalf("sent %v, want the text once at the staged reference's revision %d", got, staged.Rev)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// A gallery file dropped again while it is staged (DH-ADR-UICHAT-9) stays one
// attachment: the page lists its ref once and the text holds one chip, as the
// draft does. Dropped again after its chip was deleted, before the autosave
// took it off the draft, it gets its chip back and stays staged.
func TestComposerStagesAReferenceOnce(t *testing.T) {
	const chip = "[a.txt](dsh-attachment:att-a.txt)"
	b, _, rg, holds, chips, store := chipRig(t, "hi "+chip)
	close(rg.release)
	holds("upload island", `!!(customElements.get('dsh-upload') && document.querySelector('dsh-upload').wired)`)
	drop := `(() => { const d = new DataTransfer(); d.setData('application/x-dsh-attachment', JSON.stringify({ref: 'att-a.txt', name: 'a.txt'})); ` +
		`return !document.querySelector('#composer').dispatchEvent(new DragEvent('drop', { dataTransfer: d, bubbles: true, cancelable: true })); })()`
	once := chips(chip) + ` && document.querySelectorAll('#composer-attachments li').length === 1 && document.querySelector('#composer-attachments li').dataset.ref === 'att-a.txt'`
	settled := ` && (() => { const c = document.querySelector('dsh-composer'); return !c.dirty && !c.saving && !c.syncing && !c.unsynced && !document.querySelector('dsh-upload').hasAttribute('busy') && !document.querySelector('dsh-upload .upload-queue li'); })()`
	again := func(what, js string) {
		t.Helper()
		if ok, err := scenario.Eval[bool](b, js); err != nil || !ok {
			t.Fatalf("%s: the drop was not taken (%v)", what, err)
		}
		select {
		case <-rg.uploaded:
		case <-time.After(15 * time.Second):
			t.Fatalf("%s: the drop was not posted to session.attach", what)
		}
		holds(what, once+settled)
		d, err := store.Get(context.Background(), access.OwnerPrincipal(), "s1")
		if err != nil || len(d.Attachments) != 1 || strings.Count(d.Text, chip) != 1 {
			t.Fatalf("%s: stored draft %+v, %v; want one attachment and one chip", what, d, err)
		}
	}
	again("dropped again", drop)

	// Delete the chip and drop in one step, so no autosave runs in between.
	holds("caret", `(() => { const e = document.querySelector('#composer-editor'); e.focus(); const s = getSelection(); s.selectAllChildren(e); s.collapseToEnd(); return true; })()`)
	again("dropped after its chip was deleted", `(() => { const t = document.querySelector('#composer-text'); t.value = 'hi '; t.dispatchEvent(new Event('input', { bubbles: true })); return `+drop+`; })()`)
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// An upload's revision read that answers late (DH-D-UICORE-8): an edit typed
// while it is out is saved after it, never before, so the late answer cannot
// put back a revision that save moved past; the stored text and Send carry
// the latest revision and the host clears what was sent.
func TestUploadRevisionReadThatAnswersLate(t *testing.T) {
	store := composer.NewMemory()
	srv, n := composerPage(t, store)
	close(n.release)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	eval := func(js string) bool {
		ok, err := scenario.Eval[bool](b, js)
		return err == nil && ok
	}
	if !within(t, 15*time.Second, func() bool {
		return eval(`!!(customElements.get('dsh-upload') && document.querySelector('dsh-upload').wired)`)
	}) {
		t.Fatal("<dsh-upload> was not loaded")
	}
	n.slowView.Store(true)
	if !eval(`(() => { const d = new DataTransfer(); d.items.add(new File(['hi'], 'a.txt', { type: 'text/plain' })); return !document.querySelector('#composer').dispatchEvent(new DragEvent('drop', { dataTransfer: d, bubbles: true, cancelable: true })); })()`) {
		t.Fatal("the drop of a file was not taken")
	}
	select {
	case <-n.viewHeld:
	case <-time.After(15 * time.Second):
		t.Fatal("the upload's revision read never reached the host")
	}
	if err := b.SendKeys("#composer-text", "late edit"); err != nil {
		t.Fatal(err)
	}
	bg := context.Background()
	stored := func() bool {
		d, err := store.Get(bg, access.OwnerPrincipal(), "s1")
		return err == nil && d.Text == "late edit"
	}
	// Room for a save racing the held read to land (it must not).
	within(t, 4*time.Second, stored)
	close(n.viewGo)
	if !within(t, 15*time.Second, stored) {
		t.Fatal("the edit typed while the read was out was never saved")
	}
	d, err := store.Get(bg, access.OwnerPrincipal(), "s1")
	if err != nil || len(d.Attachments) != 1 {
		t.Fatalf("stored draft %+v, %v; want the text and one attachment", d, err)
	}
	want := strconv.FormatUint(d.Rev, 10)
	if !within(t, 15*time.Second, func() bool {
		return eval(`document.querySelector('#composer-form').elements.rev.value === '` + want + `'`)
	}) {
		t.Fatalf("the composer did not keep the stored revision %s", want)
	}
	if s, err := b.Text(".composer-strip"); err == nil && s != "" {
		t.Fatalf("the late read shows %q, want no conflict", s)
	}
	if err := b.SendKeys("#composer-text", "\r"); err != nil {
		t.Fatal(err)
	}
	within(t, 15*time.Second, func() bool { return len(n.sent()) > 0 })
	got := n.sent()
	if len(got) != 1 || got[0].Get("text") != "late edit" || got[0].Get("rev") != want {
		t.Fatalf("sent %v, want the text at revision %s", got, want)
	}
	if cleared, err := store.Clear(bg, access.OwnerPrincipal(), "s1", got[0].Get("requestId"), d.Rev); err != nil || !cleared {
		t.Fatalf("clearing the sent draft: %v, %v", cleared, err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// A key's send that waits (C175): Ctrl+Enter pressed while a draft save is
// still out is held until the save lands, and the post it then makes still
// names composer.send in X-Dsh-Shortcut, though keys.js has long finished its
// keydown by then.
func TestDeferredSendNamesItsShortcut(t *testing.T) {
	srv, n := composerPage(t, composer.NewMemory())
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	eval := func(js string) bool {
		ok, err := scenario.Eval[bool](b, js)
		return err == nil && ok
	}
	n.mu.Lock()
	n.landed = make(chan struct{})
	n.gone = make(chan struct{})
	n.mu.Unlock()
	n.slowSave.Store(true)
	before := n.saves.Load()
	if err := b.SendKeys("#composer-text", "held send"); err != nil {
		t.Fatal(err)
	}
	if !within(t, 15*time.Second, func() bool { return n.saves.Load() != before }) {
		t.Fatal("no draft save started")
	}
	if !eval(`(document.querySelector('#composer-text').focus(), true)`) {
		t.Fatal("the composer text could not take focus")
	}
	if err := b.PressChord("Ctrl+Enter"); err != nil {
		t.Fatal(err)
	}
	if !within(t, 5*time.Second, func() bool { return eval(`!!document.querySelector('dsh-composer').sending`) }) {
		t.Fatal("Ctrl+Enter did not start a send")
	}
	// The send is held on the save: nothing may arrive while it is out.
	if within(t, 2*time.Second, func() bool { return len(n.sent()) > 0 }) {
		t.Fatalf("Ctrl+Enter sent %v while the draft save was out, want it held", n.sent())
	}
	n.leave()
	if !within(t, 15*time.Second, func() bool { return len(n.sent()) > 0 }) {
		t.Fatal("the held send never reached the host")
	}
	if got, k := n.sent(), n.keyed(); len(got) != 1 || got[0].Get("text") != "held send" || len(k) != 1 || k[0] != "composer.send" {
		t.Fatalf("held send posted %v with X-Dsh-Shortcut %q, want the text named composer.send", got, k)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// An upload's revision read that fails (DH-D-UICORE-8): the composer says so
// and holds Send, a submit meanwhile sends nothing, and the read is retried;
// once it succeeds the message goes at the latest revision and the host
// clears exactly what was sent.
func TestUploadRevisionReadThatFails(t *testing.T) {
	store := composer.NewMemory()
	srv, n := composerPage(t, store)
	close(n.release)
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
		t.Fatal(err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	eval := func(js string) bool {
		ok, err := scenario.Eval[bool](b, js)
		return err == nil && ok
	}
	if !within(t, 15*time.Second, func() bool {
		return eval(`!!(customElements.get('dsh-upload') && document.querySelector('dsh-upload').wired)`)
	}) {
		t.Fatal("<dsh-upload> was not loaded")
	}
	if err := b.SendKeys("#composer-text", "with file"); err != nil {
		t.Fatal(err)
	}
	bg := context.Background()
	if !within(t, 15*time.Second, func() bool {
		d, err := store.Get(bg, access.OwnerPrincipal(), "s1")
		return err == nil && d.Text == "with file"
	}) {
		t.Fatal("the text was not saved")
	}
	n.failView.Store(true)
	if !eval(`(() => { const d = new DataTransfer(); d.items.add(new File(['hi'], 'a.txt', { type: 'text/plain' })); return !document.querySelector('#composer').dispatchEvent(new DragEvent('drop', { dataTransfer: d, bubbles: true, cancelable: true })); })()`) {
		t.Fatal("the drop of a file was not taken")
	}
	failing := `(() => { const s = document.querySelector('.composer-strip'); return s.textContent === s.dataset.unsynced && document.querySelector('#composer-send').disabled; })()`
	if !within(t, 15*time.Second, func() bool { return eval(failing) }) {
		h, _ := scenario.Eval[string](b, `document.querySelector('#composer').outerHTML`)
		t.Fatalf("a failed revision read is not said with Send held: %s", h)
	}
	eval(`(() => { document.querySelector('#composer-form').requestSubmit(); return true; })()`)
	if within(t, 3*time.Second, func() bool { return len(n.sent()) > 0 }) {
		t.Fatalf("a submit while the revision is unknown sent %v", n.sent())
	}
	if !eval(failing) {
		t.Fatal("the refused submit cleared the failure")
	}
	n.failView.Store(false)
	d, err := store.Get(bg, access.OwnerPrincipal(), "s1")
	if err != nil || len(d.Attachments) != 1 {
		t.Fatalf("stored draft %+v, %v; want one attachment", d, err)
	}
	want := strconv.FormatUint(d.Rev, 10)
	if !within(t, 30*time.Second, func() bool {
		return eval(`(() => { const f = document.querySelector('#composer-form'); return f.elements.rev.value === '` + want + `' && !document.querySelector('#composer-send').disabled && document.querySelector('.composer-strip').textContent === '' && document.querySelector('dsh-composer').dataset.ready === 'yes'; })()`)
	}) {
		t.Fatalf("the retried read did not take revision %s and release Send", want)
	}
	if err := b.SendKeys("#composer-text", "\r"); err != nil {
		t.Fatal(err)
	}
	within(t, 15*time.Second, func() bool { return len(n.sent()) > 0 })
	got := n.sent()
	if len(got) != 1 || got[0].Get("text") != "with file" || got[0].Get("rev") != want {
		t.Fatalf("sent %v, want the text at revision %s", got, want)
	}
	if cleared, err := store.Clear(bg, access.OwnerPrincipal(), "s1", got[0].Get("requestId"), d.Rev); err != nil || !cleared {
		t.Fatalf("clearing the sent draft: %v, %v", cleared, err)
	}
	if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
		t.Fatal(err)
	}
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

// Shortcuts rebound on this device through the keymap page's own controls
// (DH-D-UIKIT-8, DH-E-UIKIT-4) in a real Chromium: Record takes the keys typed;
// a chord another command of the scope holds is refused with that command
// named beside the row, a free one is shown as this device's and kept across a
// reload, and the composer then sends on it and not on the default. Reset is
// refused while another command holds the default here, then restores it. An
// unreadable record is left as it is, editing is withdrawn and only "reset this
// device's shortcuts" is offered.
func TestDeviceShortcutOverrides(t *testing.T) {
	srv, n := composerPage(t, composer.NewMemory())
	b := scenario.OpenBrowserWithin(t, filepath.Join(t.TempDir(), "profile"), 2*time.Minute)
	row := func(id string) string { return "#keymap-" + strings.NewReplacer(".", "-", " ", "-").Replace(id) }
	send, newline := row("composer.send"), row(composer.CommandNewline)
	run := func(js string) string {
		t.Helper()
		v, err := scenario.Eval[string](b, js)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	is := func(js string) bool {
		ok, err := scenario.Eval[bool](b, js)
		return err == nil && ok
	}
	keymap := func() {
		t.Helper()
		if err := b.Navigate(srv.URL + keyhelp.KeymapRoutePattern); err != nil {
			t.Fatal(err)
		}
		if !within(t, 15*time.Second, func() bool {
			return is(`!!document.getElementById('keymap')`) && is(`document.readyState === 'complete'`)
		}) {
			t.Fatal("the keymap page did not load")
		}
	}
	shown := func(sel string) bool { return is(`!document.querySelector('` + sel + `').hidden`) }
	label := func(name string) string {
		return run(`document.getElementById('keymap').getAttribute('data-label-` + name + `')`)
	}
	note := func(r string) string { return run(`document.querySelector('` + r + `-note').textContent`) }
	// record clicks the row's Record and types chord, as a person does.
	record := func(r, chord string) string {
		t.Helper()
		if err := b.Click(r + "-record"); err != nil {
			t.Fatal(err)
		}
		if !within(t, 5*time.Second, func() bool {
			return is(`document.querySelector('` + r + `-record').getAttribute('aria-pressed') === 'true'`)
		}) {
			t.Fatalf("%s Record did not start recording", r)
		}
		if err := b.PressChord(chord); err != nil {
			t.Fatal(err)
		}
		if !within(t, 5*time.Second, func() bool { return !is(`document.querySelector('` + r + `-record').hasAttribute('aria-pressed')`) }) {
			t.Fatalf("%s took no chord from %s", r, chord)
		}
		return note(r)
	}
	// press types chord in the message and reports whether a send followed.
	press := func(chord string) bool {
		t.Helper()
		if err := b.Navigate(srv.URL + "/sessions/s1"); err != nil {
			t.Fatal(err)
		}
		if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
			t.Fatal(err)
		}
		if err := b.Click("#composer-text"); err != nil {
			t.Fatal(err)
		}
		before := len(n.sent())
		if err := b.PressChord(chord); err != nil {
			t.Fatal(err)
		}
		sent := within(t, 3*time.Second, func() bool { return len(n.sent()) > before })
		if sent {
			if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
				t.Fatal(err)
			}
		}
		return sent
	}

	keymap()
	if !shown(send+"-record") || shown(send+"-reset") || shown(send+"-device") || shown("#keymap-unreadable") {
		t.Fatal("with no device record the rows offer Record only")
	}
	nlLabel := run(`document.querySelector('` + newline + ` label').textContent`)
	if got, want := record(send, "Ctrl+J"), label("clash")+nlLabel; got != want {
		t.Fatalf("recording the line break's chord says %q, want %q", got, want)
	}
	if shown(send + "-device") {
		t.Fatal("a refused chord was kept")
	}
	if got := record(send, "Alt+S"); got != "" {
		t.Fatalf("recording a free chord says %q", got)
	}
	keymap()
	if got, want := run(`document.querySelector('`+send+`-device').textContent`), label("device")+"Alt+S"; !shown(send+"-device") || got != want || !shown(send+"-reset") {
		t.Fatalf("after a reload the row shows %q (reset shown %v), want %q", got, shown(send+"-reset"), want)
	}
	if press("Ctrl+Enter") {
		t.Fatal("the default Ctrl+Enter still sends after this device rebound it")
	}
	if !press("Alt+S") {
		t.Fatal("Alt+S, recorded on this device, does not send")
	}

	// The host keymap changes under the device binding: the line break is
	// rebound to Alt+S for the principal. On this device Alt+S stays Send's,
	// and the line break's row says it gave way, naming Send.
	if err := n.keys.Rebind(context.Background(), access.OwnerPrincipal(), composer.CommandNewline, "Alt+S"); err != nil {
		t.Fatal(err)
	}
	keymap()
	sendLabel := run(`document.querySelector('` + send + ` label').textContent`)
	if got, want := note(newline), label("shadowed")+sendLabel; got != want {
		t.Fatalf("the line break's row says %q after the host gave it this device's Alt+S, want %q", got, want)
	}
	if !press("Alt+S") {
		t.Fatal("Alt+S no longer sends after the host keymap gave it to another command")
	}
	if err := n.keys.Rebind(context.Background(), access.OwnerPrincipal(), composer.CommandNewline, "Ctrl+J"); err != nil {
		t.Fatal(err)
	}

	// The default Ctrl+Enter is free here now: another command takes it, and
	// Reset is refused while it holds it, naming it.
	keymap()
	if got := record(newline, "Ctrl+Enter"); got != "" {
		t.Fatalf("recording the freed default says %q", got)
	}
	if err := b.Click(send + "-reset"); err != nil {
		t.Fatal(err)
	}
	if got, want := note(send), label("clash")+nlLabel; got != want || !shown(send+"-device") {
		t.Fatalf("Reset while the line break holds the default says %q, want %q with the override kept", got, want)
	}
	for _, r := range []string{newline, send} {
		if err := b.Click(r + "-reset"); err != nil {
			t.Fatal(err)
		}
		if note(r) != "" || shown(r+"-device") || shown(r+"-reset") {
			t.Fatalf("%s Reset left %q", r, note(r))
		}
	}
	if !press("Ctrl+Enter") {
		t.Fatal("Ctrl+Enter does not send after the reset")
	}

	run(`(() => { localStorage.setItem('dsh.keys', '{not json'); return ''; })()`)
	keymap()
	if !shown("#keymap-unreadable") || shown(send+"-record") || run(`localStorage.getItem('dsh.keys')`) != "{not json" {
		t.Fatal("an unreadable record is not said, editing is not withdrawn, or the record was rewritten")
	}
	if !press("Ctrl+Enter") {
		t.Fatal("the default does not apply over an unreadable record")
	}
	keymap()
	if err := b.Click("#keymap-reset-all"); err != nil {
		t.Fatal(err)
	}
	if shown("#keymap-unreadable") || !shown(send+"-record") || is(`localStorage.getItem('dsh.keys') !== null`) {
		t.Fatal("resetting this device's shortcuts did not restore editing")
	}
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

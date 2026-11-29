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
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	hostassets "github.com/smartpcr/agent-plugin/src/harness/internal/host/assets"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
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
	keysView = ui.Register[string]("composer.test.keys",
		template.Must(ui.Template("composer.test").Parse(`{{define "composer.test.keys"}}{{.}}{{end}}`)))
)

// reboundKeys is a #ui-keys table that keeps Enter on send and moves the line
// break to Ctrl+J.
const reboundKeys = `{"version":1,"commands":[` +
	`{"id":"composer.submit","scope":"composer","chord":"Enter","default":"Enter"},` +
	`{"id":"composer.newline","scope":"composer","chord":"Ctrl+J","default":"Shift+Enter"}]}`

// composerPage serves GET /sessions/s1, a page holding the composer island over
// store, with the shell's real island loader and the #ui-keys table above. The
// prompt route is a stand-in that records each post's fields and answers 303 to
// the session page.
func composerPage(t *testing.T, store *composer.Store) (*httptest.Server, func() []url.Values) {
	bg := context.Background()
	root := testkit.Tree(t)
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
		if _, err := routes.Scripts(ctx, shell.PageScripts()...); err != nil {
			return err
		}
		if err := s.Declare(ctx, shell.Region{Name: shell.RegionKeys, Kind: shell.One}); err != nil {
			return err
		}
		if err := s.Contribute(ctx, shell.Contribution{Region: shell.RegionKeys, ID: "test.keys",
			Render: func(_ context.Context, rq ui.Req, _ shell.Scope, _ ui.SafeHTML) (ui.SafeHTML, error) {
				return keysView.HTML(rq, reboundKeys)
			}}); err != nil {
			return err
		}
		if err := s.AddIsland(ctx, composer.Island()); err != nil {
			return err
		}
		if _, err := routes.Handle(ctx, composer.Routes(store, nil, s, t.Logf)...); err != nil {
			return err
		}
		_, err := routes.Handle(ctx, page)
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	if af, err := root.Use(hostassets.Component, cordis.None{}); err != nil || af.Wait() != nil {
		t.Fatal(err, af.Wait())
	}
	routes.SetLayout(s.Render)
	var mu sync.Mutex
	var posts []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/sessions/s1/prompt" {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			posts = append(posts, r.PostForm)
			mu.Unlock()
			http.Redirect(w, r, "/sessions/s1", http.StatusSeeOther)
			return
		}
		routes.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	origin = srv.URL
	return srv, func() []url.Values {
		mu.Lock()
		defer mu.Unlock()
		return append([]url.Values(nil), posts...)
	}
}

// The composer island in a real Chromium (C77, ui-chat.md §6.1): typed text is
// saved as the draft at its revision with no send and is there after a reload;
// a key pressed while an input method composes is left alone; the line break
// follows #ui-keys (rebound to Ctrl+J here); and Enter sends the form with the
// draft's request id and the revision its last save stored.
func TestComposerIslandInABrowser(t *testing.T) {
	browser.Require(t)
	store := composer.NewMemory()
	srv, posts := composerPage(t, store)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	b, err := browser.New(ctx, filepath.Join(t.TempDir(), "profile"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	ready := func() {
		t.Helper()
		if err := b.WaitVisible(`dsh-composer[data-ready="yes"] textarea`); err != nil {
			t.Fatal(err)
		}
	}
	value := func() string {
		t.Helper()
		v, err := browser.Eval[string](b, `document.querySelector('#composer-text').value`)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	stored := func(want string) composer.Draft {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for {
			d, err := store.Get(context.Background(), access.OwnerPrincipal(), "s1")
			if err != nil {
				t.Fatal(err)
			}
			if d.Text == want {
				return d
			}
			if time.Now().After(deadline) {
				t.Fatalf("stored draft %+v, want text %q", d, want)
			}
			time.Sleep(50 * time.Millisecond)
		}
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

	composing, err := browser.Eval[bool](b, `(() => {
		const t = document.querySelector('#composer-text');
		t.focus();
		t.setSelectionRange(t.value.length, t.value.length);
		const e = new KeyboardEvent('keydown', { key: 'Enter', isComposing: true, bubbles: true, cancelable: true });
		return t.dispatchEvent(e);
	})()`)
	if err != nil {
		t.Fatal(err)
	}
	if !composing || len(posts()) != 0 {
		t.Fatalf("Enter while composing: not cancelled = %v, %d posts; want it left to the input method", composing, len(posts()))
	}
	for _, chord := range []string{`{ key: 'Enter', shiftKey: true }`, `{ key: 'j', ctrlKey: true }`} {
		if _, err := browser.Eval[bool](b, `document.querySelector('#composer-text').dispatchEvent(new KeyboardEvent('keydown', Object.assign(`+chord+`, { bubbles: true, cancelable: true })))`); err != nil {
			t.Fatal(err)
		}
	}
	if v := value(); v != "unsent words\n" {
		t.Fatalf("after Shift+Enter and Ctrl+J the composer holds %q, want one line break (Ctrl+J, as #ui-keys rebinds it)", v)
	}
	if len(posts()) != 0 {
		t.Fatalf("%d posts before Enter, want none", len(posts()))
	}
	if err := b.SendKeys("#composer-text", "more"); err != nil {
		t.Fatal(err)
	}
	last := stored("unsent words\nmore")
	if err := b.SendKeys("#composer-text", "\r"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for len(posts()) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	got := posts()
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
	if err := b.Err(); err != nil {
		t.Fatal(err)
	}
}

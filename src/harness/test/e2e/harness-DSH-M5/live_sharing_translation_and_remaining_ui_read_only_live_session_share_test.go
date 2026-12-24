//go:build e2e

// Stage 10.1, read only live session share (M5-TC-41, M5-TC-42, P-42, P-205). The
// scenarios drive the shipped web profile booted in this process, a dsh web process
// built from this checkout, two Chrome profiles, the share registry on a fake clock
// and the egress census checks.
package e2e

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	routes "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/sessions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/clock"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	webkit "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/nav"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/sessionshare"
)

const (
	lssFeature = "live_sharing_translation_and_remaining_ui_read_only_live_session_share.feature"
	lssGoldens = "../../../internal/x/sessionshare/testdata"
	lssEgress  = "src/harness/internal/archtest/testdata/egress"
	// The stage's pull request and its head commit: #918 was squash-merged, so
	// its head still differs from main by exactly the stage.
	lssPull = "refs/pull/918/head"
	lssHead = "a6b97ebec483a67c02f18769a29234204be7ae71"
)

var (
	lssOuterT *testing.T
	lssTB     *pfoTB // the running scenario's, for lssMust
	lssBG     = context.Background()

	// lssViewerOps are the plan's five named operations, sorted.
	lssViewerOps = []string{"session.attachment", "session.follow", "session.history", "session.open", "share.status"}
	// lssPublic is every route that needs no principal, and what it answers an
	// unknown asset or invitation: another one is one more way in.
	lssPublic = map[string]int{"assets.file": http.StatusNotFound, "share.join": http.StatusNotFound}
	// lssForms are forms each admitted action accepts from the owner, so that a
	// refusal is never the form's.
	lssForms = map[string]url.Values{
		"keys.rebind":   {"command": {composer.CommandSubmit}, "chord": {"Alt+Enter"}},
		"nav.entries":   {"id": {"ui.schedule"}, "hide": {"on"}},
		"side.entries":  {"id": {"term"}, "hide": {"on"}},
		"ui.appearance": {"appearance": {"dark"}, "size": {"20"}, "font": {"serif"}},
	}

	lssWildcard    = regexp.MustCompile(`\{([^{}.]*)(\.\.\.)?\}`)
	lssContentHash = regexp.MustCompile(`/[0-9a-f]{16}-`)
	lssRequestID   = regexp.MustCompile(`"requestId":"[^"]*"`)
	lssPageToken   = regexp.MustCompile(web.HeaderToken + `&#34;:&#34;([^&]+)&#34;`)
	lssPageTab     = regexp.MustCompile(web.HeaderTab + `&#34;:&#34;([^&]+)&#34;`)
	lssLaunchLink  = regexp.MustCompile(`https?://[^\s"'<>]+/\?token=[A-Za-z0-9_\-]+`)
	lssLinkSecret  = regexp.MustCompile(`([?&](?:token|invite)=)[^\s"'&<>]+`)
	lssRefusalID   = regexp.MustCompile("[0-9a-f]{16}")
	lssControls    = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)
)

// lssMust is v, or the end of the running step.
func lssMust[T any](v T, err error) T {
	if err != nil {
		_, file, line, _ := runtime.Caller(1)
		lssTB.Fatalf("%s:%d: %s", filepath.Base(file), line, lssPublishable(err.Error()))
	}
	return v
}

func lssOK(err error) { lssMust(0, err) }

// lssPublishable is text without the secret of any sign-in or invitation link:
// the suite's output is quoted in a pull request.
func lssPublishable(text string) string {
	return lssLinkSecret.ReplaceAllString(lssControls.ReplaceAllString(text, ""), "${1}<removed>")
}

// lssPublishableErr is err, or its publishable text where that differs.
func lssPublishableErr(err error) error {
	if err == nil {
		return nil
	}
	if text := lssPublishable(err.Error()); text != err.Error() {
		return errors.New(text)
	}
	return err
}

// lssSteps registers steps whose errors are publishable, whatever message they
// quote. A hook could not do it: godog reports the handler's own error as well.
type lssSteps struct{ *godog.ScenarioContext }

// Step registers handler, which returns only an error.
func (c lssSteps) Step(expr string, handler any) {
	f := reflect.ValueOf(handler)
	c.ScenarioContext.Step(expr, reflect.MakeFunc(f.Type(), func(in []reflect.Value) []reflect.Value {
		out := f.Call(in)
		err, _ := out[0].Interface().(error)
		err = lssPublishableErr(err)
		out[0] = reflect.ValueOf(&err).Elem()
		return out
	}).Interface())
}

// lssHostTB is the scenario's TB for a real host, whose log the launcher prints
// at the end with the launch link in it.
type lssHostTB struct{ *pfoTB }

func (t lssHostTB) Logf(f string, a ...any) { t.pfoTB.Logf("%s", lssPublishable(fmt.Sprintf(f, a...))) }

// lssSoon waits up to 30 s of wall time for ok.
func lssSoon(ok func() bool) bool {
	ctx, cancel := context.WithTimeout(lssBG, 30*time.Second)
	defer cancel()
	return procwait.Poll(ctx, ok) == nil
}

func lssClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// ---- A dsh web host and its browsers ---------------------------------------

// lssUser is one signed-in browser: its cookie, form token and tab id.
type lssUser struct {
	ck         *http.Cookie
	token, tab string
}

// lssHost is a dsh web host: the shipped web profile in this process, or a real
// process (then ctx, signIn and db are unset).
type lssHost struct {
	tb           *pfoTB
	ctx          *cordis.Context
	routes       *web.Routes
	root, origin string
	signIn       auth.Service
	db           kv.DB
	client       *http.Client
	shares       int
}

func lssClient(tb *pfoTB) *http.Client {
	c := &http.Client{Transport: &http.Transport{}, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	tb.Cleanup(c.CloseIdleConnections)
	return c
}

// lssBoot boots the shipped web profile on a temp home, with x.session-share
// inserted as the owner's layer does when sharing is set.
func lssBoot(tb *pfoTB, sharing bool) *lssHost {
	homeDir := temphome.Dir(tb)
	root := filepath.Dir(homeDir)
	needs := []string{listen.Key.Name(), web.Key.Name(), auth.Key.Name(), session.Key.Name(), shell.Key.Name(), kv.DBKey.Name()}
	insert := "- insert:\n    - id: probe\n      name: x.capture\n"
	if sharing {
		needs = append(needs, sessionshare.Key.Name())
		insert += "    - id: share\n      name: " + sessionshare.Name + "\n"
	}
	overlay := filepath.Join(root, "overlay.yml")
	temphome.Write(tb, overlay, insert+"- id: host.listen\n  name: host.listen\n  merge:\n    port: 0\n"+
		"- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n    print: false\n")
	captured := make(chan *cordis.Context, 1)
	capture := catalog.Item{Name: "x.capture", Component: cordis.Define("x.capture", func(c *cordis.Context, _ struct{}) error {
		captured <- c
		return nil
	}, cordis.WithInject(needs...))}
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts := boot.Options{
		Request: launch.Request{Args: []string{"dsh", profile.Web}, Cwd: root, Home: homeDir, Profile: profile.Web, Overlays: []string{overlay}},
		Profile: lssMust(profile.Lookup(profile.Web)), Catalog: lssMust(catalog.Build(append(builtin.Sets(), []catalog.Item{capture})...)),
		App: app, Stderr: &stderr,
	}
	done := make(chan int, 1)
	go func() { done <- boot.Run(lssBG, opts); close(done) }()
	tb.Cleanup(func() {
		app.Stop(launch.Requested, output.OK)
		for range done {
		}
	})
	select {
	case <-app.Ready():
	case status := <-done:
		tb.Fatalf("dsh web ended with %d before it was ready:\n%s", status, stderr.String())
	case <-time.After(2 * time.Minute):
		tb.Fatalf("dsh web was never ready:\n%s", stderr.String())
	}
	h := &lssHost{tb: tb, ctx: <-captured, root: root, client: lssClient(tb)}
	h.origin = lssMust(listen.Key.Get(h.ctx)).Origin()
	h.routes, h.signIn, h.db = lssMust(web.Key.Get(h.ctx)), lssMust(auth.Key.Get(h.ctx)), lssMust(kv.DBKey.Get(h.ctx))
	return h
}

// ask sends one request as u's browser, from the host's own origin. A change
// carries u's form token and form, an upload the file form names. It answers the
// status and the body; a stream's body is left out.
func (h *lssHost) ask(kind web.Kind, method, path, accept string, u lssUser, form url.Values) (int, string) {
	var body io.Reader
	contentType := "application/x-www-form-urlencoded"
	if kind == web.Upload {
		var mp bytes.Buffer
		mw := multipart.NewWriter(&mp)
		_ = mw.WriteField(web.TokenField, u.token)
		_, _ = io.WriteString(lssMust(mw.CreateFormFile("file", form.Get("name")+".txt")), form.Get("body"))
		_ = mw.Close()
		body, contentType = &mp, mw.FormDataContentType()
	} else if method != http.MethodGet {
		v := url.Values{web.TokenField: {u.token}}
		maps.Copy(v, form)
		body = strings.NewReader(v.Encode())
	}
	req := lssMust(http.NewRequest(method, h.origin+path, body))
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Origin", h.origin)
	req.Header.Set("Accept", accept)
	if u.ck != nil {
		req.AddCookie(u.ck)
	}
	resp := lssMust(h.client.Do(req))
	defer resp.Body.Close()
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return resp.StatusCode, ""
	}
	return resp.StatusCode, string(lssMust(io.ReadAll(resp.Body)))
}

func (h *lssHost) get(path string, u lssUser) (int, string) {
	return h.ask(web.Page, http.MethodGet, path, "application/json", u, nil)
}

func (h *lssHost) change(method, path string, u lssUser, form url.Values) (int, string) {
	return h.ask(web.Action, method, path, "application/json", u, form)
}

// page is the HTML page at path, which must open for u.
func (h *lssHost) page(path string, u lssUser) string {
	code, body := h.ask(web.Page, http.MethodGet, path, "text/html", u, nil)
	if code != http.StatusOK {
		h.tb.Fatalf("GET %s: %d, want the page", path, code)
	}
	return body
}

// enter follows a sign-in or invitation link and answers the browser that got the
// cookie named name, with the envelope of the page of "shared".
func (h *lssHost) enter(link, name string) lssUser {
	resp := lssMust(h.client.Get(link))
	resp.Body.Close()
	i := slices.IndexFunc(resp.Cookies(), func(c *http.Cookie) bool { return c.Name == name })
	if i < 0 {
		h.tb.Fatalf("the link answered %d and set no cookie %s", resp.StatusCode, name)
	}
	u := lssUser{ck: &http.Cookie{Name: name, Value: resp.Cookies()[i].Value}}
	page := h.page("/sessions/shared", u)
	tok, tab := lssPageToken.FindStringSubmatch(page), lssPageTab.FindStringSubmatch(page)
	if tok == nil || tab == nil {
		h.tb.Fatal("the page carries no form token or tab id")
	}
	u.token, u.tab = html.UnescapeString(tok[1]), html.UnescapeString(tab[1])
	return u
}

func (h *lssHost) owner(link string) lssUser { return h.enter(link, auth.CookieName(h.origin)) }

func (h *lssHost) join(invite string) lssUser {
	return h.enter(invite, auth.CookieName(h.origin)+"-"+sessionshare.PrincipalKind)
}

// share shares sid for an hour as the owner.
func (h *lssHost) share(sid string, owner lssUser) sessionshare.Created {
	h.shares++
	code, body := h.change(http.MethodPost, "/sessions/"+sid+"/shares", owner,
		url.Values{"lifetime": {"60"}, "acknowledged": {"true"}, "requestId": {fmt.Sprintf("share-%d", h.shares)}})
	var c sessionshare.Created
	if err := json.Unmarshal([]byte(body), &c); code != http.StatusOK || err != nil || c.Invite == "" {
		h.tb.Fatalf("sharing %s: %d %s", sid, code, lssPublishable(body))
	}
	return c
}

func (h *lssHost) workspace(owner lssUser) string {
	code, body := h.change(http.MethodPost, "/workspaces", owner, url.Values{"path": {h.tb.TempDir()}})
	var ws struct{ ID string }
	if code != http.StatusOK || json.Unmarshal([]byte(body), &ws) != nil || ws.ID == "" {
		h.tb.Fatalf("registering the owner's workspace: %d %s", code, body)
	}
	return ws.ID
}

func (h *lssHost) session(id string) session.Handle {
	s := lssMust(lssMust(session.Key.Get(h.ctx)).Create(lssBG, nil, session.CreateOptions{Header: session.Header{ID: id, Cwd: h.tb.TempDir()}}))
	h.tb.Cleanup(func() { _ = s.Close(lssBG) })
	return s
}

func lssSay(h session.Handle, role vocab.Role, id, text string) {
	m := lssMust(vocab.RestoreMessage(id, role, nil, vocab.TextBlock(text)))
	draft, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m})
	if role == vocab.RoleAssistant {
		draft, err = event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})
	}
	lssMust(h.Append(lssBG, lssMust(draft, err)))
}

// lssFollowing is an open follow stream and what it has delivered.
type lssFollowing struct {
	got   testkit.Buffer
	ended chan struct{}
}

// follow opens the follow stream of "shared" from its first record as u's page
// does, until the scenario ends.
func (h *lssHost) follow(u lssUser) *lssFollowing {
	ctx, cancel := context.WithCancel(lssBG)
	req := lssMust(http.NewRequestWithContext(ctx, http.MethodGet, h.origin+"/sessions/shared/live?after=0&tab="+url.QueryEscape(u.tab), nil))
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Origin", h.origin)
	req.AddCookie(u.ck)
	resp, err := (&http.Client{Transport: h.client.Transport}).Do(req)
	if err != nil {
		cancel()
		h.tb.Fatal(err)
	}
	f := &lssFollowing{ended: make(chan struct{})}
	go func() {
		defer close(f.ended)
		defer resp.Body.Close()
		_, _ = io.Copy(&f.got, resp.Body)
	}()
	h.tb.Cleanup(func() { cancel(); <-f.ended })
	if ct := resp.Header.Get("Content-Type"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(ct, "text/event-stream") {
		h.tb.Fatalf("session.follow: %d %s, want an open stream", resp.StatusCode, ct)
	}
	return f
}

func (h *lssHost) shows(f *lssFollowing, text string) {
	if !lssSoon(func() bool { return strings.Contains(f.got.String(), text) }) {
		h.tb.Fatalf("the follow stream never delivered %q:\n%s", text, f.got.String())
	}
}

// files is every configuration layer file under the host's root. The records
// under run\ are the running host's own.
func (h *lssHost) files() map[string]string {
	out := map[string]string{}
	lssOK(filepath.WalkDir(h.root, func(name string, d os.DirEntry, err error) error {
		if d != nil && d.IsDir() && d.Name() == "run" {
			return filepath.SkipDir
		}
		if err != nil || d.IsDir() || !slices.Contains([]string{".yml", ".yaml", ".toml", ".json", ".jsonl"}, filepath.Ext(name)) {
			return err
		}
		b, err := os.ReadFile(name)
		out[name] = string(b)
		return err
	}))
	if len(out) == 0 {
		h.tb.Fatal("the host has no configuration file: comparing them proves nothing")
	}
	return out
}

// rows is every column of every row q answers; none fails the step.
func (h *lssHost) rows(q string, args ...any) string {
	var out strings.Builder
	lssOK(h.db.ReadTx(lssBG, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(lssBG, q, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		cols, err := rows.Columns()
		if err != nil {
			return err
		}
		for rows.Next() {
			row, into := make([]sql.NullString, len(cols)), make([]any, len(cols))
			for i := range row {
				into[i] = &row[i]
			}
			if err := rows.Scan(into...); err != nil {
				return err
			}
			for i, c := range cols {
				fmt.Fprintf(&out, "%s=%q ", c, row[i].String)
			}
			out.WriteByte('\n')
		}
		return rows.Err()
	}))
	if out.Len() == 0 {
		h.tb.Fatalf("the store holds nothing for %s %v", q, args)
	}
	return out.String()
}

func (h *lssHost) stored() string {
	return h.rows(`SELECT * FROM kv WHERE namespace = ? ORDER BY key`, prefs.Namespace)
}

func (h *lssHost) journal() string {
	return h.rows(`SELECT * FROM sessions WHERE id = 'shared'`) +
		h.rows(`SELECT e.* FROM events e JOIN sessions s ON s.uid = e.session WHERE s.id = 'shared' ORDER BY e.seq`)
}

// lssAnswer is what one route answered the viewer.
type lssAnswer struct {
	in   web.Info
	sid  string
	code int
	body string
}

func (a lssAnswer) public() bool { return a.in.Access.Kind() == access.RulePublic }

// operation reports a viewer operation on the shared session. The sweep asks for
// an attachment no message references, so session.attachment is not one here.
func (a lssAnswer) operation() bool {
	return a.sid == "shared" && a.in.Name != "session.attachment" && slices.Contains(lssViewerOps, a.in.Name)
}

func (a lssAnswer) String() string { return a.in.Name + " " + a.in.Method + " on " + a.sid }

// sweep requests every route as viewer on "shared" and the workspace wid, and
// each that names a session on "other" too.
func (h *lssHost) sweep(viewer lssUser, wid string) (out []lssAnswer) {
	for _, in := range h.routes.List() {
		for _, sid := range []string{"shared", "other"} {
			if sid == "other" && !slices.Contains(in.Params, "sid") {
				continue
			}
			path := lssWildcard.ReplaceAllStringFunc(in.Pattern, func(w string) string {
				switch lssWildcard.FindStringSubmatch(w)[1] {
				case "sid":
					return sid
				case "wid":
					return wid
				}
				return "x"
			})
			if in.Method == http.MethodGet {
				path += "?tab=sweep" // a stream answers 400 without its tab
			}
			code, body := h.ask(in.Kind, in.Method, path, "application/json", viewer, lssForms[in.Name])
			out = append(out, lssAnswer{in: in, sid: sid, code: code, body: body})
		}
	}
	return out
}

// lssDenied checks the access refusal: 403 with access/denied, never 404 and never
// the forgery check's 403.
func lssDenied(tb *pfoTB, what string, code int, body string) {
	var problem struct{ Code string }
	if err := json.Unmarshal([]byte(body), &problem); err != nil || code != http.StatusForbidden || problem.Code != "access/denied" {
		tb.Errorf("%s: %d %s, want 403 access/denied", what, code, body)
	}
}

// ---- The scenarios' state --------------------------------------------------

// lssFiles are the attachments of the seeded home: one a message of shared refers
// to, one only a message of other does, and one no message does.
type lssFiles struct{ sent, elsewhere, staged string }

type lssState struct {
	tb            *pfoTB
	h             *lssHost
	owner, viewer lssUser
	log           session.Handle
	wid           string
	refs          lssFiles
	answers       []lssAnswer
	live          *lssFollowing
	invite        string

	layout               home.Layout
	port                 string
	proc                 *launcher.Host
	history              map[string]string
	a, b                 sessionshare.Created
	second               lssUser // the viewer of share B
	stops                [2]int
	ended, again         sessionshare.AuditRow
	files                map[string]string
	preferences, journal string

	hub     stream.Hub
	sources *lssSources
	conns   map[string]*lssConn

	bare, marked     string
	unshared, listed string

	work     chan func()
	answered chan error
	closers  []func()
	reg      *sessionshare.Registry
	tokens   map[string]string
	shares   []sessionshare.Share
	streams  []*lssConn
	before   []sessionshare.Share
	errs     []error

	chrome map[string]*browser.Browser

	bad     []string
	found   map[string][2][]string
	files26 []lssFile
	entries map[string][]string // by entry name: its package, then its imports
	dsh     []archtest.Dialer
	tagged  []archtest.Dialer
	repo    string
	diff    string
}

// lssGolden compares got with a committed golden byte for byte: no line ending or
// trailing newline is normalized (.gitattributes keeps the goldens LF).
func lssGolden(dir, name, got string) error {
	want, err := os.ReadFile(filepath.Join(filepath.FromSlash(dir), name))
	if err != nil {
		return err
	}
	if !bytes.Equal([]byte(got), want) {
		return fmt.Errorf("the render differs from %s:\n got %q\nwant %q", name, got, want)
	}
	return nil
}

func (s *lssState) sayBoth(h session.Handle, id, ask, answer string) {
	lssSay(h, vocab.RoleUser, id+"-u", ask)
	lssSay(h, vocab.RoleAssistant, id+"-a", answer)
}

// ---- Viewer access table ---------------------------------------------------

func (s *lssState) sharedProduct() error {
	return s.tb.run(func() {
		s.h = lssBoot(s.tb, true)
		logs := map[string]session.Handle{"shared": s.h.session("shared"), "other": s.h.session("other")}
		s.owner = s.h.owner(lssMust(s.h.signIn.Mint()))
		s.wid = s.h.workspace(s.owner)
		upload := func(sid, name, body string) string {
			code, got := s.h.ask(web.Upload, http.MethodPost, "/sessions/"+sid+"/uploads", "application/json", s.owner, url.Values{"name": {name}, "body": {body}})
			ref := regexp.MustCompile(`"ref":"([^"]+)"`).FindStringSubmatch(got)
			if code != http.StatusOK || ref == nil {
				s.tb.Fatalf("uploading %s: %d %s", name, code, got)
			}
			return ref[1]
		}
		s.refs = lssFiles{sent: upload("shared", "sent", "was sent"), elsewhere: upload("other", "elsewhere", "another session's"), staged: upload("shared", "staged", "never sent")}
		s.sayBoth(logs["shared"], "shared", "see [sent.txt](dsh-attachment:"+s.refs.sent+")", "an answer")
		s.sayBoth(logs["other"], "other", "see [elsewhere.txt](dsh-attachment:"+s.refs.elsewhere+")", "an answer")
		for _, l := range logs {
			lssOK(l.Close(lssBG))
		}
		s.viewer = s.h.join(s.h.share("shared", s.owner).Invite)
	})
}

func (s *lssState) sweeps() error {
	return s.tb.run(func() { s.answers = s.h.sweep(s.viewer, s.wid) })
}

func (s *lssState) operationsServed() error {
	return s.tb.run(func() {
		served := []string{}
		for _, a := range s.answers {
			if !a.public() && a.code < 400 {
				served = append(served, a.String())
			}
		}
		// session.attachment is served for the referenced attachment, in its own step.
		want := []string{"session.follow GET on shared", "session.history GET on shared", "session.open GET on shared", "share.status GET on shared"}
		slices.Sort(served)
		if !slices.Equal(served, want) {
			s.tb.Errorf("the viewer is served %q, want %q", served, want)
		}
	})
}

func (s *lssState) refused() error {
	return s.tb.run(func() {
		seen := map[string]bool{}
		for _, a := range s.answers {
			if a.public() || a.operation() {
				continue
			}
			seen[a.in.Name+" "+a.sid] = true
			lssDenied(s.tb, a.String(), a.code, a.body)
		}
		must := []string{"product.stop shared", "auth.sign-out shared", "session.attachment shared"}
		for _, op := range lssViewerOps {
			must = append(must, op+" other")
		}
		for _, want := range must {
			if !seen[want] {
				s.tb.Errorf("%s was never requested", want)
			}
		}
	})
}

func (s *lssState) accessGolden(name string) error {
	public := map[string]int{}
	var lines []string
	for _, a := range s.answers {
		line := a.in.Name + " " + a.in.Method + " " + lssContentHash.ReplaceAllString(a.in.Pattern, "/{hash}-") + " "
		if a.public() {
			public[a.in.Name] = a.code
			line += "public"
		} else {
			line += fmt.Sprintf("%s:%d", a.sid, a.code)
		}
		lines = append(lines, line)
	}
	if !maps.Equal(public, lssPublic) {
		return fmt.Errorf("the public routes answer %v, want %v", public, lssPublic)
	}
	slices.Sort(lines)
	return lssGolden(lssGoldens, name, "# M5-TC-41: the share-viewer over every registered route of the composed web product\n"+
		"# (shared: its session; other: another session; public: no principal needed). A session's\n"+
		"# attachment is 403 here because no message references the ref the sweep asks for.\n"+
		"# viewer operations: "+strings.Join(lssViewerOps, " ")+"\n"+strings.Join(lines, "\n")+"\n")
}

func (s *lssState) readsSent() error {
	return s.tb.run(func() {
		if code, body := s.h.get("/sessions/shared/attachments/"+s.refs.sent, s.viewer); code != http.StatusOK || body != "was sent" {
			s.tb.Errorf("the referenced attachment: %d %q, want 200 %q", code, body, "was sent")
		}
	})
}

// refusedAttachments also checks that the refusal does not tell an attachment of
// the owner's from one that does not exist. As the answers are the same, the owner
// first reads both refused attachments: the host has them, and refuses the viewer.
func (s *lssState) refusedAttachments() error {
	return s.tb.run(func() {
		for path, want := range map[string]string{
			"/sessions/shared/attachments/" + s.refs.staged:   "never sent",
			"/sessions/other/attachments/" + s.refs.elsewhere: "another session's",
		} {
			if code, body := s.h.get(path, s.owner); code != http.StatusOK || body != want {
				s.tb.Errorf("the owner's GET %s: %d %q, want 200 %q", path, code, body, want)
			}
		}
		bodies := map[string]bool{}
		for name, ref := range map[string]string{"another session's": s.refs.elsewhere, "the unreferenced": s.refs.staged, "an unknown": strings.Repeat("0", len(s.refs.staged))} {
			code, body := s.h.get("/sessions/shared/attachments/"+ref, s.viewer)
			lssDenied(s.tb, name+" attachment", code, body)
			bodies[lssRequestID.ReplaceAllString(body, "")] = true
		}
		if len(bodies) != 1 {
			s.tb.Errorf("the refusals differ: %q", slices.Collect(maps.Keys(bodies)))
		}
	})
}

func (s *lssState) refusedBeforeHandler() error {
	return s.tb.run(func() {
		for name, rule := range map[string]access.Rule{"owner": access.Owner(access.Session("sid")), "on": access.On(access.Session("sid")), "admitted": access.Admitted()} {
			var ran atomic.Int32
			path := "/lss/" + name
			if name != "admitted" {
				path += "/{sid}"
			}
			lssMust(s.h.routes.Handle(s.h.ctx, web.Route{Name: "lss." + name, Method: http.MethodPost, Pattern: path, Access: rule, Kind: web.Action,
				Handle: func(*web.Request) web.Response { ran.Add(1); return web.NoContent() }}))
			at := strings.ReplaceAll(path, "{sid}", "shared")
			code, body := s.h.change(http.MethodPost, at, s.viewer, nil)
			lssDenied(s.tb, "the viewer on a new "+name+" route", code, body)
			if n := ran.Load(); n != 0 {
				s.tb.Errorf("the handler of the %s route ran %d times for the viewer", name, n)
			}
			if code, body := s.h.change(http.MethodPost, at, s.owner, nil); code != http.StatusNoContent || ran.Load() != 1 {
				s.tb.Errorf("the owner on the %s route: %d %s after %d runs, want 204 after one", name, code, body, ran.Load())
			}
		}
	})
}

// ---- A real host -----------------------------------------------------------

func (s *lssState) seededHome() error {
	return s.tb.run(func() {
		s.layout = temphome.New(s.tb)
		st := lssMust(sqlite.OpenHome(lssBG, s.layout))
		defer func() { lssOK(st.Close(lssBG)) }()
		files := routes.StoreAttachments(lssMust(attachments.New(lssMust(blob.New(s.layout)), attachments.Config{})), lssMust(routes.OpenOwners(lssBG, st)))
		save := func(sid session.ID, name, body string) string {
			return lssMust(files.Save(lssBG, sid, name, strings.NewReader(body))).Ref
		}
		s.refs = lssFiles{sent: save("shared", "sent.txt", "was sent"), elsewhere: save("other", "elsewhere.txt", "another session's"), staged: save("shared", "staged.txt", "never sent")}
		tree := cordis.New()
		defer tree.Dispose()
		svc := session.NewService(tree, st, session.Config{})
		for id, ref := range map[string]string{"shared": s.refs.sent, "other": s.refs.elsewhere} {
			h := lssMust(svc.Create(lssBG, nil, session.CreateOptions{Header: session.Header{ID: id, Cwd: s.tb.TempDir()}}))
			s.sayBoth(h, id, "see [a file](dsh-attachment:"+ref+")", "an answer in the "+id+" session")
			lssOK(h.Close(lssBG))
		}
		lssMust(lssMust(composer.Open(lssBG, st)).Attach(lssBG, access.OwnerPrincipal(), "shared", composer.Attachment{Ref: s.refs.staged, Name: "staged.txt"}))
		temphome.UserLayer(s.tb, s.layout.Root(), "- insert:\n    - id: share\n      name: "+sessionshare.Name+"\n")
	})
}

func (s *lssState) realHost() error {
	return s.tb.run(func() {
		l := lssMust(net.Listen("tcp", "127.0.0.1:0"))
		s.port = strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
		lssOK(l.Close())
		// The same composition booted in this process names every route to request.
		s.start(lssBoot(s.tb, true).routes)
	})
}

// start starts the built dsh web on the seeded home and port, on a terminal (it
// prints its launch link nowhere else), and signs the owner in.
func (s *lssState) start(table *web.Routes) {
	root := s.layout.Root()
	s.proc = launcher.Spawn(lssHostTB{s.tb}, launcher.Program{
		Argv: []string{dshbin.Program(s.tb, webkit.TermHost), dshbin.Path(s.tb), "--home", root, "web", "--port", s.port, "--no-open"},
		Env:  []string{"DSH_HOME=" + root},
	})
	ctx, cancel := context.WithTimeout(lssBG, 2*time.Minute)
	defer cancel()
	link := ""
	if err := procwait.Poll(ctx, func() bool {
		link = lssLaunchLink.FindString(lssControls.ReplaceAllString(s.proc.Stderr.String(), ""))
		return link != "" || lssClosed(s.proc.Process.Exited())
	}); err != nil || link == "" {
		s.tb.Fatalf("dsh web printed no launch link (exited %v): %v", lssClosed(s.proc.Process.Exited()), err)
	}
	origin, _, _ := strings.Cut(link, "/?token=")
	if want := "http://127.0.0.1:" + s.port; origin != want {
		s.tb.Fatalf("dsh web listens on %s, want %s", origin, want)
	}
	s.h = &lssHost{tb: s.tb, routes: table, root: root, origin: origin, client: lssClient(s.tb)}
	s.owner = s.h.owner(link)
}

func (s *lssState) ownerHistory(sid string) string {
	page := s.h.page("/sessions/"+sid+"/events", s.owner)
	if !strings.Contains(page, "an answer in the "+sid+" session") {
		s.tb.Fatalf("the owner's history of %s lacks its seeded answer:\n%s", sid, page)
	}
	return page
}

func (s *lssState) workspaceAndShare() error {
	return s.tb.run(func() {
		s.wid = s.h.workspace(s.owner)
		s.viewer = s.h.join(s.h.share("shared", s.owner).Invite)
		s.recordHome()
	})
}

// recordHome keeps what the refused requests must leave as it is.
func (s *lssState) recordHome() {
	s.history = map[string]string{"shared": s.ownerHistory("shared"), "other": s.ownerHistory("other")}
	s.files = s.h.files()
}

func (s *lssState) opensAndFollows() error {
	return s.tb.run(func() {
		for _, path := range []string{"/sessions/shared", "/sessions/shared/events"} {
			if got := s.h.page(path, s.viewer); !strings.Contains(got, "an answer in the shared session") {
				s.tb.Errorf("the viewer's %s lacks the seeded answer", path)
			}
		}
		s.live = s.h.follow(s.viewer)
	})
}

func (s *lssState) deliversSeeded() error {
	return s.tb.run(func() { s.h.shows(s.live, "an answer in the shared session") })
}

func (s *lssState) readsSentAndStatus() error {
	return errors.Join(s.readsSent(), s.tb.run(func() {
		if code, body := s.h.get("/sessions/shared/share/status", s.viewer); code != http.StatusOK {
			s.tb.Errorf("share.status: %d %s, want 200", code, body)
		}
	}))
}

func (s *lssState) stillServed() error {
	return s.tb.run(func() {
		if exited := lssClosed(s.proc.Process.Exited()); exited || lssClosed(s.live.ended) {
			s.tb.Errorf("after the refusals: process exited %v, stream ended %v", exited, lssClosed(s.live.ended))
		}
		s.h.page("/sessions/shared", s.viewer)
	})
}

func (s *lssState) homeUnchanged() error {
	return s.tb.run(func() {
		for sid, before := range s.history {
			if now := s.ownerHistory(sid); now != before {
				s.tb.Errorf("the refusals changed the owner's history of %s:\n%s\nwas\n%s", sid, now, before)
			}
		}
		if now := s.h.files(); !maps.Equal(now, s.files) {
			s.tb.Error("the refusals changed the configuration layers")
		}
	})
}

// audit reads a share's audit row as another process on the home does.
func (s *lssState) audit(id sessionshare.ID) sessionshare.AuditRow {
	st := lssMust(sqlite.OpenHome(lssBG, s.layout))
	defer func() { _ = st.Close(lssBG) }()
	r := lssMust(sessionshare.New(lssBG, st, sessionshare.Options{Origin: "http://127.0.0.1:1"}))
	defer func() { _ = r.Close(lssBG) }()
	return s.auditRow(r, id)
}

func (s *lssState) auditRow(r *sessionshare.Registry, id sessionshare.ID) sessionshare.AuditRow {
	rows := lssMust(r.Audit(lssBG))
	i := slices.IndexFunc(rows, func(row sessionshare.AuditRow) bool { return row.Share == id })
	if i < 0 {
		s.tb.Fatalf("share %s has no audit row in %+v", id, rows)
	}
	return rows[i]
}

// workspaceAndTwoShares makes A's viewer the one the sweep's steps speak of.
func (s *lssState) workspaceAndTwoShares() error {
	return s.tb.run(func() {
		s.wid = s.h.workspace(s.owner)
		s.a, s.b = s.h.share("shared", s.owner), s.h.share("shared", s.owner)
		s.viewer, s.second = s.h.join(s.a.Invite), s.h.join(s.b.Invite)
		s.recordHome()
	})
}

func (s *lssState) stopsTwice() error {
	return s.tb.run(func() {
		for i, row := range []*sessionshare.AuditRow{&s.ended, &s.again} {
			s.stops[i], _ = s.h.change(http.MethodDelete, "/sessions/shared/shares/"+string(s.a.Share.ID), s.owner, nil)
			*row = s.audit(s.a.Share.ID)
		}
	})
}

func (s *lssState) sameStop() error {
	return s.tb.run(func() {
		if s.stops != [2]int{http.StatusNoContent, http.StatusNoContent} {
			s.tb.Errorf("the stops answered %v, want 204 twice", s.stops)
		}
		if s.ended.Reason != "stopped" || s.ended.Ended.IsZero() || s.ended.StoppedBy == "" {
			s.tb.Errorf("A's audit row after the first stop: %+v", s.ended)
		}
		if s.again != s.ended {
			s.tb.Errorf("the second stop changed A's audit row to %+v from %+v", s.again, s.ended)
		}
		if code, _ := s.h.get("/sessions/shared", s.viewer); code != http.StatusUnauthorized {
			s.tb.Errorf("A's viewer after the stop: %d, want 401", code)
		}
	})
}

func (s *lssState) streamEnded() error {
	return s.tb.run(func() {
		if !lssSoon(func() bool { return lssClosed(s.live.ended) }) || !strings.Contains(s.live.got.String(), "event: revoked\n") {
			s.tb.Errorf("A's follow stream after the stop: ended %v with\n%s", lssClosed(s.live.ended), s.live.got.String())
		}
	})
}

func (s *lssState) restarts() error {
	return s.tb.run(func() {
		s.h.page("/sessions/shared", s.second)
		if row := s.audit(s.b.Share.ID); !row.Open() || row.Joined.IsZero() {
			s.tb.Fatalf("B before the restart: %+v, want it live and joined", row)
		}
		lssOK(s.proc.Stop())
		s.start(s.h.routes)
	})
}

func (s *lssState) noLiveShare() error {
	return s.tb.run(func() {
		if code, body := s.h.get("/shares", s.owner); code != http.StatusOK || strings.TrimSpace(body) != "[]" {
			s.tb.Errorf("GET /shares: %d %s, want no live share", code, body)
		}
	})
}

func (s *lssState) hostStopped(reason string) error {
	return s.tb.run(func() {
		if row := s.audit(s.b.Share.ID); string(row.Reason) != reason || row.Ended.IsZero() {
			s.tb.Errorf("B's audit row: %+v, want it ended %q", row, reason)
		}
		if row := s.audit(s.a.Share.ID); row != s.ended {
			s.tb.Errorf("the restart changed A's audit row to %+v from %+v", row, s.ended)
		}
	})
}

func (s *lssState) oldCookie() error {
	return s.tb.run(func() {
		if code, body := s.h.get("/sessions/shared", s.second); code != http.StatusUnauthorized {
			s.tb.Errorf("B's old cookie: %d %s, want 401", code, body)
		}
	})
}

func (s *lssState) oldLink() error {
	return s.tb.run(func() {
		refusal := func(link string) string {
			resp := lssMust(s.h.client.Get(link))
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusNotFound || len(resp.Cookies()) != 0 {
				s.tb.Errorf("a link that admits nobody: %d with %d cookies, want 404 and none", resp.StatusCode, len(resp.Cookies()))
			}
			return lssRefusalID.ReplaceAllString(string(lssMust(io.ReadAll(resp.Body))), "")
		}
		if spent, unknown := refusal(s.b.Invite), refusal(s.h.origin+sessionshare.JoinPath+"?invite=unknown"); spent != unknown {
			s.tb.Errorf("B's link and an unknown one are refused differently:\n%s\nand\n%s", spent, unknown)
		}
	})
}

// ---- The stream hub --------------------------------------------------------

// lssWire is the page end of an event stream.
type lssWire struct{ testkit.Buffer }

func (*lssWire) Flush() error { return nil }

type lssConn struct {
	*stream.Connection
	wire *lssWire
}

func (c *lssConn) revokedLast() bool {
	return errors.Is(c.Err(), stream.ErrRevoked) && strings.HasSuffix(c.wire.String(), "event: revoked\ndata: \n\n")
}

// lssAllowing lets every principal through an On rule.
type lssAllowing struct{ access.Service }

func (lssAllowing) Decide(context.Context, access.Principal, string, []access.Resource) access.Decision {
	return access.Decision{Allowed: true}
}

// lssSources records each subscription by "<topic> <principal ID>".
type lssSources struct {
	mu   sync.Mutex
	subs map[string][]stream.Subscription
}

func (r *lssSources) source(topic string, rule access.Rule) stream.Source {
	return stream.Source{Topic: topic, Access: rule, Open: func(sub stream.Subscription) error {
		id := topic + " " + sub.Principal().ID
		r.mu.Lock()
		r.subs[id] = append(r.subs[id], sub)
		r.mu.Unlock()
		lssWrite(sub, topic, "baseline of "+topic)
		return nil
	}}
}

func lssWrite(sub stream.Subscription, topic, text string) {
	sub.Replace("#"+topic, func() (ui.SafeHTML, error) { return ui.FromSanitizer([]byte("<p>" + text + "</p>")), nil })
}

func (r *lssSources) open(id string) (all int, live []stream.Subscription) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, sub := range r.subs[id] {
		if !lssClosed(sub.Context().Done()) {
			live = append(live, sub)
		}
	}
	return len(r.subs[id]), live
}

func (s *lssState) hubWithSources(admitted, granted string) error {
	return s.tb.run(func() {
		s.sources, s.conns = &lssSources{subs: map[string][]stream.Subscription{}}, map[string]*lssConn{}
		s.hub = stream.New(stream.Options{Access: lssAllowing{access.NewService(nil)}})
		tree := testkit.Tree(s.tb)
		for topic, rule := range map[string]access.Rule{admitted: access.Admitted(), granted: access.On()} {
			f := lssMust(tree.Apply("source."+topic, func(c *cordis.Context) error { return s.hub.Register(c, s.sources.source(topic, rule)) }))
			lssOK(f.Wait())
		}
	})
}

func (s *lssState) policyLets(granted string) error {
	if d := (lssAllowing{}).Decide(lssBG, access.Principal{Kind: access.KindShareViewer}, "stream."+granted, nil); !d.Allowed {
		return errors.New("the policy refuses the share viewer")
	}
	return nil
}

func (s *lssState) connect(name, kind string, rule access.Rule) {
	p, w := access.Principal{Kind: kind, ID: name}, &lssWire{}
	c := lssMust(s.hub.Connect(lssBG, stream.Request{Tab: s.hub.NewTab(p).ID(), Peer: name, TLS: true, Kind: stream.KindSession,
		Principal: p, Session: "s1", Writer: w, Access: rule, Action: "session.follow"}))
	s.tb.Cleanup(c.Close)
	s.conns[name] = &lssConn{c, w}
}

// recheck re-checks access and waits until each source named has been opened n
// times. A re-check opens every source again, in topic order, so by then it has
// also decided on the source "admitted".
func (s *lssState) recheck(n int, ids ...string) {
	s.hub.Recheck(nil)
	if !lssSoon(func() bool {
		return !slices.ContainsFunc(ids, func(id string) bool { all, _ := s.sources.open(id); return all < n })
	}) {
		s.tb.Fatalf("the re-check did not open %q again", ids)
	}
}

func (s *lssState) bothOpen() error {
	return s.tb.run(func() {
		s.connect("viewer", access.KindShareViewer, access.On())
		s.connect("guest", "guest", access.On())
		if !lssSoon(func() bool {
			return strings.Contains(s.conns["viewer"].wire.String(), "baseline of granted") &&
				strings.Contains(s.conns["guest"].wire.String(), "baseline of granted") && strings.Contains(s.conns["guest"].wire.String(), "baseline of admitted")
		}) {
			s.tb.Fatalf("before the re-check the viewer got\n%s\nand the guest\n%s", s.conns["viewer"].wire.String(), s.conns["guest"].wire.String())
		}
		s.recheck(2, "granted viewer", "granted guest")
	})
}

func (s *lssState) admittedForGuestOnly(topic string) error {
	return s.tb.run(func() {
		viewer, _ := s.sources.open(topic + " viewer")
		guest, live := s.sources.open(topic + " guest")
		if viewer != 0 || guest != 2 || len(live) != 1 {
			s.tb.Errorf("%s was opened %d times for the viewer and %d for the guest (%d live), want 0, and 2 with one live", topic, viewer, guest, len(live))
		}
		if got := s.conns["viewer"].wire.String(); strings.Contains(got, topic) {
			s.tb.Errorf("%s wrote to the viewer:\n%s", topic, got)
		}
	})
}

// keepsSources writes through each source once more, so what arrives was sent on
// the stream after the re-check.
func (s *lssState) keepsSources(granted string) error {
	return s.tb.run(func() {
		for name, topics := range map[string][]string{"viewer": {granted}, "guest": {granted, "admitted"}} {
			c := s.conns[name]

			for _, topic := range topics {
				_, live := s.sources.open(topic + " " + name)
				if len(live) != 1 {
					s.tb.Fatalf("the %s has %d live subscriptions of %s, want one", name, len(live), topic)
				}
				lssWrite(live[0], topic, "later "+topic)
				if !lssSoon(func() bool { return strings.Contains(c.wire.String(), "later "+topic) }) {
					s.tb.Errorf("after the re-check %s delivers nothing to the %s", topic, name)
				}
			}
			if lssClosed(c.Done()) {
				s.tb.Errorf("the re-check ended the %s's stream: %v", name, c.Err())
			}
		}
	})
}

func (s *lssState) admittedStreams() error {
	return s.tb.run(func() {
		s.connect("viewer admitted", access.KindShareViewer, access.Admitted())
		s.connect("guest admitted", "guest", access.Admitted())
		s.recheck(2, "granted guest admitted")
		if !lssSoon(func() bool {
			a, _ := s.sources.open("granted viewer")
			b, _ := s.sources.open("granted guest")
			return a == 3 && b == 3
		}) {
			s.tb.Fatal("the second re-check did not reach the streams already open")
		}
	})
}

func (s *lssState) viewerRevoked() error {
	return s.tb.run(func() {
		c := s.conns["viewer admitted"]
		if !lssSoon(func() bool { return lssClosed(c.Done()) }) || !c.revokedLast() {
			s.tb.Errorf("the viewer's admitted stream: ended %v with %v after\n%s", lssClosed(c.Done()), c.Err(), c.wire.String())
		}
	})
}

func (s *lssState) othersOpen() error {
	return s.tb.run(func() {
		for _, name := range []string{"guest admitted", "viewer", "guest"} {
			if c := s.conns[name]; lssClosed(c.Done()) {
				s.tb.Errorf("the stream %q ended: %v", name, c.Err())
			}
		}
		for _, name := range []string{"viewer", "viewer admitted"} {
			if n, _ := s.sources.open("admitted " + name); n != 0 {
				s.tb.Errorf("the admitted source was opened %d times on the stream %q", n, name)
			}
		}
	})
}

// ---- The admitted routes ---------------------------------------------------

func (s *lssState) followedProduct() error {
	return s.tb.run(func() {
		s.h = lssBoot(s.tb, true)
		s.log = s.h.session("shared")
		s.sayBoth(s.log, "first", "a question", "an answer")
		s.owner = s.h.owner(lssMust(s.h.signIn.Mint()))
		s.viewer = s.h.join(s.h.share("shared", s.owner).Invite)
		s.live = s.h.follow(s.viewer)
		s.h.shows(s.live, "an answer")
	})
}

// storedPrefs stores one preference of each: the owner's by its own request, the
// viewer's directly, since no request of a viewer's can.
func (s *lssState) storedPrefs() error {
	return s.tb.run(func() {
		if code, body := s.h.change(http.MethodPost, "/ui/appearance", s.owner, url.Values{"appearance": {"light"}, "size": {"16"}, "font": {"serif"}}); code >= 400 {
			s.tb.Fatalf("the owner's appearance: %d %s", code, body)
		}
		viewer := lssMust(sessionshare.Key.Get(s.h.ctx)).List("shared")[0].Principal()
		st := lssMust(prefs.Open(lssBG, s.h.db))
		lssOK(lssMust(prefs.Define(st, "lss.viewer", "")).Set(lssBG, viewer, "before"))
		s.snapshot()
		if !strings.Contains(s.preferences, url.PathEscape(viewer.ID)) {
			s.tb.Fatalf("no preference of the viewer %s is stored:\n%s", viewer.ID, s.preferences)
		}
	})
}

func (s *lssState) snapshot() {
	s.preferences, s.journal, s.files = s.h.stored(), s.h.journal(), s.h.files()
}

func (s *lssState) unchanged() error {
	return s.tb.run(func() {
		if now := s.h.stored(); now != s.preferences {
			s.tb.Errorf("the stored preferences changed to\n%s\nfrom\n%s", now, s.preferences)
		}
		if now := s.h.journal(); now != s.journal {
			s.tb.Errorf("the shared session changed to\n%s\nfrom\n%s", now, s.journal)
		}
		if now := s.h.files(); !maps.Equal(now, s.files) {
			s.tb.Error("the configuration layers changed")
		}
	})
}

func (s *lssState) admittedAsked(table *godog.Table) error {
	return s.tb.run(func() {
		s.answers = nil
		var names, want []string
		for _, in := range s.h.routes.List() {
			if in.Access.Kind() == access.RuleAdmitted {
				names = append(names, in.Name)
				code, body := s.h.ask(in.Kind, in.Method, in.Pattern, "application/json", s.viewer, lssForms[in.Name])
				s.answers = append(s.answers, lssAnswer{in: in, sid: "shared", code: code, body: body})
			}
		}
		for _, r := range table.Rows[1:] {
			want = append(want, r.Cells[0].Value)
		}
		if slices.Sort(names); !slices.Equal(names, want) {
			s.tb.Errorf("the admitted routes are %q, want %q", names, want)
		}
	})
}

func (s *lssState) eachRefused() error {
	return s.tb.run(func() {
		for _, a := range s.answers {
			lssDenied(s.tb, a.String(), a.code, a.body)
		}
	})
}

func (s *lssState) stillFollows() error {
	return s.tb.run(func() {
		s.h.page("/sessions/shared", s.viewer)
		lssSay(s.log, vocab.RoleAssistant, "later", "said after the refusals")
		s.h.shows(s.live, "said after the refusals")
		if lssClosed(s.live.ended) {
			s.tb.Error("a refusal ended the viewer's stream")
		}
		lssOK(s.log.Close(lssBG))
		s.snapshot()
	})
}

func (s *lssState) unloaded() error {
	return s.tb.run(func() {
		issued := lssUser{ck: lssMust(s.h.signIn.Issue(lssBG, access.Principal{Kind: access.KindShareViewer, ID: "issued"}, time.Hour))}
		// Its form token, which no page a sign-in without a share can open would hold.
		lssOK(lssMust(listen.Key.Get(s.h.ctx)).Mount(s.h.ctx, listen.Mount{Prefix: "/lss-token", Serve: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := listen.PeerFrom(r.Context())
			_, _ = io.WriteString(w, "token="+p.FormToken())
		})}))
		_, body := s.h.get("/lss-token", issued)
		if issued.token = strings.TrimPrefix(body, "token="); issued.token == "" || issued.token == body {
			s.tb.Fatalf("the issued sign-in has no form token: %d bytes answered", len(body))
		}
		s.h.ctx.Registry().Remove(sessionshare.Component)
		if slices.ContainsFunc(s.h.routes.List(), func(in web.Info) bool { return strings.HasPrefix(in.Name, "share.") }) {
			s.tb.Fatal("x.session-share is still loaded")
		}
		code, body := s.h.change(http.MethodPost, "/ui/appearance", issued, lssForms["ui.appearance"])
		s.answers = append(s.answers[:0], lssAnswer{in: web.Info{Name: "ui.appearance", Method: http.MethodPost}, sid: "no session, once unloaded", code: code, body: body})
	})
}

func (s *lssState) refusedUnchanged() error { return errors.Join(s.eachRefused(), s.unchanged()) }

func (s *lssState) ownerSucceeds() error {
	return s.tb.run(func() {
		signOut := func(a, b web.Info) int { // last: it ends the owner's sign-in
			return strings.Compare(strconv.FormatBool(a.Name == "auth.sign-out"), strconv.FormatBool(b.Name == "auth.sign-out"))
		}
		asked := 0
		for _, in := range slices.SortedFunc(slices.Values(s.h.routes.List()), signOut) {
			if in.Access.Kind() != access.RuleAdmitted {
				continue
			}
			asked++
			if in.Name == "auth.sign-out" {
				now := s.h.stored()
				for _, id := range []string{"dark", "Alt+Enter", "ui.schedule", "term"} {
					if strings.Contains(s.preferences, id) || !strings.Contains(now, id) {
						s.tb.Errorf("the owner's %q is not newly stored:\n%s", id, now)
					}
				}
			}
			if code, body := s.h.ask(in.Kind, in.Method, in.Pattern, "application/json", s.owner, lssForms[in.Name]); code >= 400 {
				s.tb.Errorf("the owner's %s: %d %s", in.Name, code, body)
			}
		}
		if asked != 8 {
			s.tb.Errorf("the owner asked %d admitted routes, want 8", asked)
		}
	})
}

// ---- The session list ------------------------------------------------------

type lssLister query.Listing

func (l lssLister) ListByProject(context.Context, query.ListOptions) (query.Listing, error) {
	return query.Listing(l), nil
}

// lssReads are the reading records of list.golden: a1, a2, b1 and b2 read to their
// last record, the others never opened.
type lssReads struct{}

func (lssReads) Unread(_ string, sid session.ID, head event.Seq) bool {
	return head > 0 && !slices.Contains([]session.ID{"a1", "a2", "b1", "b2"}, sid)
}
func (lssReads) Opened(context.Context, string, session.ID, event.Seq) error { return nil }
func (lssReads) Subscribe(func()) func()                                     { return func() {} }

func lssGroup(ws workspace.Workspace, sessions ...query.Entry) query.Group {
	for i := range sessions {
		sessions[i].Workspace = string(ws.ID)
	}
	return query.Group{Workspace: ws, Sessions: sessions}
}

func lssEntry(id, preview string, events event.Seq) query.Entry {
	return query.Entry{ID: session.ID(id), Events: events, Summary: views.ListSummary{Preview: preview}}
}

var (
	lssNavList = lssLister{Groups: []query.Group{
		lssGroup(workspace.Workspace{ID: "w1", Path: "/src/alpha", Title: "alpha"}, lssEntry("a1", "fix the <build>", 4), lssEntry("a2", "write docs", 6), lssEntry("a3", "", 2)),
		lssGroup(workspace.Workspace{ID: "w2", Path: "/src/beta"}, lssEntry("b1", "review & merge", 3), lssEntry("b2", "整理日志", 8), lssEntry("b3", "ship it", 5)),
	}}
	lssTwoList = lssLister{Groups: []query.Group{
		lssGroup(workspace.Workspace{ID: "w1", Path: "/src/alpha", Title: "alpha"}, lssEntry("s1", "work on s1", 1), lssEntry("s2", "work on s2", 1)),
	}}
)

// lssNav is the session list over l with its rows marked by what the product's
// shell holds in nav.session.mark.
func lssNav(h *lssHost, l lssLister, d nav.Deps) *nav.Nav {
	sh := lssMust(shell.Key.Get(h.ctx))
	d.Sessions = func() (nav.Lister, bool) { return l, true }
	d.Access = func() (access.Service, bool) { return access.NewService(nil), true }
	d.Marks = func(ctx context.Context, rq ui.Req, sid session.ID) ui.SafeHTML {
		return sh.RenderRegion(ctx, rq, "nav.session.mark", shell.Scope{Session: string(sid)}, ui.SafeHTML{})
	}
	return nav.New(d)
}

func (s *lssState) navGoldenList(h *lssHost) string {
	n := 0
	list := lssNav(h, lssNavList, nav.Deps{
		Running:   func(sid session.ID) bool { return slices.Contains([]session.ID{"a1", "a2", "b2"}, sid) },
		Pending:   func() []session.ID { return []session.ID{"a1", "b1"} },
		Reads:     lssReads{},
		RequestID: func() string { n++; return fmt.Sprintf("req-%d", n) },
	})
	var out strings.Builder
	for _, lang := range ui.Langs {
		rq := ui.Req{Lang: lang, Principal: ui.Principal{Kind: access.KindOwner}, FormToken: "form-p1"}
		fmt.Fprintf(&out, "-- %s --\n%s\n", lang, lssMust(list.Render(lssBG, rq, shell.Scope{Session: "a2"}, ui.SafeHTML{})).String())
	}
	return out.String()
}

func (s *lssState) twoList(h *lssHost) string {
	list := lssNav(h, lssTwoList, nav.Deps{RequestID: func() string { return "req" }})
	return lssMust(list.Render(lssBG, ui.Req{Lang: "en", Principal: ui.Principal{Kind: access.KindOwner}, FormToken: "form"}, shell.Scope{}, ui.SafeHTML{})).String()
}

// twoLists checks that the fixtures are the lists the scenario names: none of the
// golden's sessions is one of the two.
func (s *lssState) twoLists(golden, first, second string) error {
	ids := func(l lssLister) (out []string) {
		for _, g := range l.Groups {
			for _, e := range g.Sessions {
				out = append(out, string(e.ID))
			}
		}
		return out
	}
	if got := ids(lssTwoList); !slices.Equal(got, []string{first, second}) {
		return fmt.Errorf("the list of two holds %q", got)
	}
	if got := ids(lssNavList); slices.Contains(got, first) || slices.Contains(got, second) {
		return fmt.Errorf("the list of %s holds a session of the two: %q", golden, got)
	}
	return nil
}

func (s *lssState) listsWithoutSharing() error {
	return s.tb.run(func() {
		h := lssBoot(s.tb, false)
		if slices.ContainsFunc(h.routes.List(), func(in web.Info) bool { return strings.HasPrefix(in.Name, "share.") }) {
			s.tb.Fatal("x.session-share is composed")
		}
		s.listed, s.bare = s.navGoldenList(h), s.twoList(h)
	})
}

func (s *lssState) navGolden(name string) error {
	return lssGolden("../../../internal/ui/nav/testdata", name, s.listed)
}

func (s *lssState) listsWithShare(sid string) error {
	return s.tb.run(func() {
		h := lssBoot(s.tb, true)
		for _, id := range []string{"shared", "s1", "s2"} {
			h.session(id)
		}
		owner := h.owner(lssMust(h.signIn.Mint()))
		s.unshared = s.twoList(h)
		h.share(sid, owner)
		s.listed, s.marked = s.navGoldenList(h), s.twoList(h)
	})
}

// markGolden adds the newline that ends the golden file, which is not part of the
// list's HTML.
func (s *lssState) markGolden(name string) error {
	return lssGolden(lssGoldens, name, s.marked+"\n")
}

func (s *lssState) onlyRowMarked(sid string) error {
	mark := ` <span class="nav-marks"><span class="share-mark" data-share-mark="` + sid + `">Shared read-only</span></span>`
	if s.unshared != s.bare {
		return errors.New("composing session sharing changed the list before any share")
	}
	if strings.Count(s.marked, mark) != 1 || strings.Replace(s.marked, mark, "", 1) != s.bare {
		return fmt.Errorf("the marked list differs by more than the mark:\n%s\nwas\n%s", s.marked, s.bare)
	}
	at := strings.Index(s.marked, mark)
	if row := strings.LastIndex(s.marked[:at], `href="/sessions/`); !strings.HasPrefix(s.marked[row:], `href="/sessions/`+sid+`"`) {
		return fmt.Errorf("the mark is not in the row of %s:\n%s", sid, s.marked)
	}
	return nil
}

// ---- The registry on a fake clock ------------------------------------------

type lssPeer struct{}

func (lssPeer) ID() string                  { return "owner-1" }
func (lssPeer) Principal() access.Principal { return access.OwnerPrincipal() }
func (lssPeer) Context() context.Context    { return lssBG }
func (lssPeer) FormToken() string           { return "" }

// bubble opens a fake clock for the scenario. The clock's body waits for work on a
// channel made outside it, so no time passes between one step and the next.
func (s *lssState) bubble() {
	s.work, s.answered = make(chan func()), make(chan error)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		clock.Run(lssOuterT, func(*testing.T) {
			for f := range s.work {
				s.answered <- s.tb.run(f)
			}
		})
	}()
	s.tb.Cleanup(func() {
		err := s.timed(func() {
			for _, f := range slices.Backward(s.closers) {
				f()
			}
		})
		close(s.work)
		<-ended
		lssOK(err)
	})
}

// timed runs f, a step's body, on the fake clock.
func (s *lssState) timed(f func()) error {
	s.work <- f
	return <-s.answered
}

func (s *lssState) advance(d time.Duration) error { return s.timed(func() { clock.Advance(d) }) }

func (s *lssState) registry(db kv.DB, o sessionshare.Options) {
	o.Origin = "http://127.0.0.1:4100"
	s.reg = lssMust(sessionshare.New(lssBG, db, o))
	s.closers = append(s.closers, func() { lssOK(s.reg.Close(lssBG)) })
}

func (s *lssState) create() (sessionshare.Share, string, error) {
	sh, inv, err := s.reg.Create(lssBG, lssPeer{}, sessionshare.CreateRequest{Session: "s1", Lifetime: time.Hour, Acknowledged: true})
	if err != nil {
		if !inv.IsZero() {
			s.tb.Error("a refused share gave an invitation")
		}
		return sh, "", err
	}
	return sh, lssMust(url.Parse(inv.URL())).Query().Get("invite"), nil
}

func (s *lssState) homeDB() kv.DB {
	st := lssMust(sqlite.OpenHome(lssBG, temphome.New(s.tb)))
	s.tb.Cleanup(func() { lssOK(st.Close(lssBG)) })
	return st
}

func (s *lssState) invitations(names ...string) error {
	var db kv.DB
	if err := s.tb.run(func() { db = s.homeDB(); s.bubble() }); err != nil {
		return err
	}
	return s.timed(func() {
		s.registry(db, sessionshare.Options{})
		s.tokens = map[string]string{}
		for _, name := range names {
			sh, token, err := s.create()
			lssOK(err)
			s.tokens[name], s.shares = token, append(s.shares, sh)
		}
	})
}

func (s *lssState) threeInvitations(a, b, c string) error { return s.invitations(a, b, c) }

func (s *lssState) redeem(name string) (sessionshare.Share, error) {
	return s.reg.Redeem(lssBG, s.tokens[name])
}

func (s *lssState) redeemedTwice(name string) error {
	return s.timed(func() {
		sh, err := s.redeem(name)
		s.before, s.errs = []sessionshare.Share{sh}, []error{err}
		_, err = s.redeem(name)
		s.errs = append(s.errs, err)
	})
}

func (s *lssState) secondFails(reason string) error {
	return s.timed(func() {
		if sh := s.before[0]; s.errs[0] != nil || sh.ID != s.shares[0].ID || sh.State != sessionshare.Joined {
			s.tb.Errorf("the first redemption: %+v, %v; want share %s joined", sh, s.errs[0], s.shares[0].ID)
		}
		if !herr.Has(s.errs[1], herr.Reason(reason)) {
			s.tb.Errorf("the second redemption: %v, want %s", s.errs[1], reason)
		}
		if row := s.auditRow(s.reg, s.shares[0].ID); !row.Open() || row.Joined.IsZero() {
			s.tb.Errorf("the first share's audit row: %+v, want it joined and live", row)
		}
	})
}

func (s *lssState) minutesLess(n int) error {
	return s.advance(time.Duration(n)*time.Minute - time.Nanosecond)
}
func (s *lssState) nanosecond() error { return s.advance(time.Nanosecond) }

func (s *lssState) stillRedeemed(name string) error {
	return s.timed(func() {
		if sh, err := s.redeem(name); err != nil || sh.State != sessionshare.Joined {
			s.tb.Errorf("redeeming %q within its 15 minutes: %+v, %v", name, sh, err)
		}
	})
}

func (s *lssState) lapsed(name, reason, end string) error {
	return s.timed(func() {
		if _, err := s.redeem(name); !herr.Has(err, herr.Reason(reason)) {
			s.tb.Errorf("redeeming %q after 15 minutes: %v, want %s", name, err, reason)
		}
		clock.Settle()
		if row := s.auditRow(s.reg, s.shares[2].ID); string(row.Reason) != end || !row.Joined.IsZero() {
			s.tb.Errorf("its audit row: %+v, want it ended %q and never joined", row, end)
		}
		live := s.reg.List("")
		if len(live) != 2 || slices.ContainsFunc(live, func(sh sessionshare.Share) bool { return sh.ID == s.shares[2].ID }) {
			s.tb.Errorf("the live shares are %+v, want the two joined", live)
		}
	})
}

func (s *lssState) liveShares(n int) error {
	var db kv.DB
	if err := s.tb.run(func() { db = s.homeDB(); s.bubble() }); err != nil {
		return err
	}
	return s.timed(func() {
		svc := access.NewService(nil)
		// MaxAge is past the hour, so nothing but a share's end closes a stream.
		s.hub = stream.New(stream.Options{Config: web.Config{MaxAge: 2 * time.Hour}, Access: svc})
		s.registry(db, sessionshare.Options{OnEnd: func(sh sessionshare.Share) {
			p := sh.Principal()
			svc.Invalidate(&p)
			s.hub.Recheck(&p)
		}})
		lssOK(svc.RegisterPolicy(nil, sessionshare.PrincipalKind, s.reg))
		for range n {
			sh, token, err := s.create()
			lssOK(err)
			lssMust(s.reg.Redeem(lssBG, token))
			viewer, w := sh.Principal(), &lssWire{}
			c := lssMust(s.hub.Connect(lssBG, stream.Request{Tab: s.hub.NewTab(viewer).ID(), Peer: string(sh.ID), Kind: stream.KindSession,
				Principal: viewer, Session: "s1", Access: access.On(access.Session("sid")), Action: "session.follow",
				Resources: []access.Resource{{Kind: access.ResourceSession, ID: "s1"}}, Writer: w}))
			s.closers = append(s.closers, c.Close)
			s.shares, s.streams = append(s.shares, sh), append(s.streams, &lssConn{c, w})
		}
		s.before = s.reg.List("")
	})
}

func (s *lssState) closedStreams() (n int) {
	clock.Settle()
	for _, c := range s.streams {
		if lssClosed(c.Done()) {
			n++
		}
	}
	return n
}

func (s *lssState) ninth() error {
	return s.timed(func() { _, _, err := s.create(); s.errs = []error{err} })
}

func (s *lssState) capRefused(reason string, limit int) error {
	if err := s.errs[0]; !herr.Has(err, herr.Reason(reason)) || !regexp.MustCompile(`\b`+strconv.Itoa(limit)+`\b`).MatchString(err.Error()) {
		return fmt.Errorf("the ninth share: %v, want %s naming the cap of %d", err, reason, limit)
	}
	return nil
}

func (s *lssState) asTheyWere(n int) error {
	return s.timed(func() {
		if now := s.reg.List(""); len(now) != n || !reflect.DeepEqual(now, s.before) {
			s.tb.Errorf("the live shares are %+v, want them as they were: %+v", now, s.before)
		}
		if closed := s.closedStreams(); closed != 0 {
			s.tb.Errorf("the refusal closed %d streams", closed)
		}
	})
}

func (s *lssState) hourLess() error { return s.advance(time.Hour - time.Nanosecond) }

func (s *lssState) streamsClosed(want int) error {
	return s.timed(func() {
		if n := s.closedStreams(); n != want {
			s.tb.Fatalf("%d of %d streams have closed, want %d", n, len(s.streams), want)
		}
		for i, c := range s.streams {
			if want > 0 && !c.revokedLast() {
				s.tb.Errorf("stream %d ended with %v after %q", i, c.Err(), c.wire.String())
			}
		}
	})
}

func (s *lssState) allOpen() error   { return s.streamsClosed(0) }
func (s *lssState) allClosed() error { return s.streamsClosed(len(s.streams)) }

func (s *lssState) auditExpired(n int, reason string) error {
	return s.timed(func() {
		if rows := lssMust(s.reg.Audit(lssBG)); len(rows) != n || len(s.shares) != n {
			s.tb.Errorf("%d audit rows for %d shares, want %d", len(rows), len(s.shares), n)
		}
		for _, sh := range s.shares {
			if row := s.auditRow(s.reg, sh.ID); string(row.Reason) != reason || !row.Ended.Equal(sh.Until) || row.StoppedBy != "" {
				s.tb.Errorf("audit row %+v, want it ended %q at %v by nobody", row, reason, sh.Until)
			}
		}
	})
}

// ---- Two Chrome profiles ---------------------------------------------------

func (s *lssState) twoProfiles() error {
	return s.tb.run(func() {
		s.h = lssBoot(s.tb, true)
		s.log = s.h.session("shared")
		lssSay(s.log, vocab.RoleUser, "u1", "before the share")
		browser.Require(s.tb)
		s.chrome = map[string]*browser.Browser{}
		for _, who := range []string{"owner", "viewer"} {
			ctx, cancel := context.WithTimeout(lssBG, 3*time.Minute)
			s.tb.Cleanup(cancel)
			b := lssMust(browser.New(ctx, filepath.Join(s.tb.TempDir(), who)))
			s.tb.Cleanup(func() { lssOK(b.Close()) })
			s.chrome[who] = b
		}
	})
}

// becomes waits up to 20 s in who's page until the script condition cond holds.
func (s *lssState) becomes(who, cond string) {
	if !lssMust(browser.Eval[bool](s.chrome[who], `new Promise(done => {
		const end = Date.now() + 20000;
		const look = () => (`+cond+`) ? done(true) : Date.now() > end ? done(false) : setTimeout(look, 50);
		look();
	})`)) {
		s.tb.Fatalf("the %s's page never came to %s:\n%s", who, cond, lssMust(s.chrome[who].Text("body")))
	}
}

func (s *lssState) sharesFromPage() error {
	return s.tb.run(func() {
		owner := s.chrome["owner"]
		lssOK(owner.Navigate(lssMust(s.h.signIn.Mint())))
		lssOK(owner.Navigate(s.h.origin + "/sessions/shared"))
		lssOK(owner.WaitVisible("#share-action"))
		// The action is a link until the page's scripts have run.
		s.becomes("owner", `document.readyState === "complete" && !!window.htmx`)
		// htmx binds what it swapped in once the swap settles.
		const settled = `!document.querySelector(".htmx-request, .htmx-added, .htmx-settling, .htmx-swapping")`
		s.becomes("owner", settled)
		// Clicked in one script: the stream's first header update may replace the link.
		lssMust(browser.Eval[bool](owner, `document.querySelector("#share-action").click(), true`))
		lssOK(owner.WaitVisible("#share-acknowledged"))
		s.becomes("owner", settled)
		lssOK(owner.Click("#share-acknowledged"))
		lssOK(owner.Click("#share-create-submit"))
		lssOK(owner.WaitVisible("#share-invite-link"))
		s.invite = lssMust(browser.Eval[string](owner, `document.querySelector("#share-invite-link").value`))
		lssOK(owner.WaitVisible(".share-badge"))
		s.becomes("owner", settled)
		lssOK(owner.Click("#share-panel-close"))
		if at := lssMust(browser.Eval[string](owner, `location.pathname`)); at != "/sessions/shared" || !strings.HasPrefix(s.invite, s.h.origin+"/") {
			s.tb.Fatalf("sharing left the owner at %s with an invitation of another host: %v", at, !strings.HasPrefix(s.invite, s.h.origin+"/"))
		}
		lssOK(s.chrome["viewer"].Navigate(s.invite))
		lssOK(s.chrome["viewer"].WaitVisible("#share-banner"))
		s.becomes("viewer", `document.body.innerText.includes("before the share")`)
	})
}

func (s *lssState) showsNewEvents() error {
	return s.tb.run(func() {
		viewer := s.chrome["viewer"]
		lssMust(browser.Eval[bool](viewer, `window.sameDocument = true`))
		s.sayBoth(s.log, "live", "sent while watched", "answered while watched")
		for _, text := range []string{"sent while watched", "answered while watched"} {
			s.becomes("viewer", `document.body.innerText.includes("`+text+`")`)
		}
		if !lssMust(browser.Eval[bool](viewer, `window.sameDocument === true`)) {
			s.tb.Error("the viewer's page was reloaded")
		}
	})
}

func (s *lssState) count(who, sel string) int {
	return lssMust(browser.Eval[int](s.chrome[who], `document.querySelectorAll(`+strconv.Quote(sel)+`).length`))
}

// noControls checks the owner's page too, so that an absence is the viewer's and
// not a renamed control.
func (s *lssState) noControls(table *godog.Table) error {
	return s.tb.run(func() {
		for _, r := range table.Rows[1:] {
			sel := r.Cells[0].Value
			if owner, viewer := s.count("owner", sel), s.count("viewer", sel); owner == 0 || viewer != 0 {
				s.tb.Errorf("%s: %d on the owner's page and %d on the viewer's, want some and none", sel, owner, viewer)
			}
		}
	})
}

// onlyServedAddresses requests every address an attribute of the viewer's page
// holds, so markup for a refused route fails whoever draws it.
func (s *lssState) onlyServedAddresses() error {
	return s.tb.run(func() {
		viewer := s.chrome["viewer"]
		// The console is judged before these requests, which are the test's.
		s.bad = viewer.Evidence().ConsoleErrors
		if n := s.count("viewer", `[hx-post="`+auth.SignOutPath+`"]`); n != 0 {
			s.tb.Errorf("the viewer's page has %d sign-out controls", n)
		}
		got := lssMust(browser.Eval[[]string](viewer, `Promise.all([...document.querySelectorAll("*")]
			.flatMap(e => [...e.attributes]).filter(a => a.value.startsWith("/")).map(async a => {
				if (["action", "formaction", "hx-post", "hx-put", "hx-patch", "hx-delete"].includes(a.name)) return "changes " + a.name + "=" + a.value;
				const stop = new AbortController(), r = await fetch(a.value, {signal: stop.signal});
				stop.abort();
				return r.status + " " + a.name + "=" + a.value;
			}))`))
		if len(got) == 0 {
			s.tb.Error("the viewer's page holds no address: the check proves nothing")
		}
		for _, line := range got {
			if !strings.HasPrefix(line, "200 ") {
				s.tb.Errorf("the viewer's page has an address the host does not serve it: %s", line)
			}
		}
	})
}

func (s *lssState) quietConsole() error {
	if len(s.bad) != 0 {
		return fmt.Errorf("the viewer's console shows %q", s.bad)
	}
	return nil
}

// ---- The egress census -----------------------------------------------------

const (
	lssClaim    = "never dials: inbound routes"
	lssViewSrc  = "package view\n\nimport \"net/http\"\n\nfunc serve(w http.ResponseWriter, r *http.Request) {}\n"
	lssViewTest = "package view\n\nimport \"net/http\"\n\nvar client *http.Client\n"
)

type lssFile struct{ refused, src string }

func lssPackage(name string) string { return archtest.HarnessModule + "/" + name }

func lssOne(bad []string, names ...string) error {
	if len(bad) != 1 {
		return fmt.Errorf("violations %q, want exactly one", bad)
	}
	for _, name := range names {
		if !strings.Contains(bad[0], name) {
			return fmt.Errorf("violation %q does not name %q", bad[0], name)
		}
	}
	return nil
}

// checkSource runs the source check over files of internal/x/view beside an
// unrelated package that does dial.
func (s *lssState) checkSource(supply string, files map[string]string) []string {
	tree := fstest.MapFS{"internal/other/other.go": {Data: []byte("package other\n\nimport \"net\"\n\nvar _ net.Conn\n")}}
	for name, src := range files {
		tree["internal/x/view/"+name] = &fstest.MapFile{Data: []byte(src)}
	}
	return lssMust(archtest.NeverDialsSources(tree, []archtest.CensusEntry{{Package: lssPackage("internal/x/view"), Supply: supply, Line: 1}}))
}

func (s *lssState) nothing() error { return nil }

func (s *lssState) eachEntry(table *godog.Table) error {
	s.found, s.entries = map[string][2][]string{}, map[string][]string{}
	for _, r := range table.Rows[1:] {
		name, pkg, also, supply := r.Cells[0].Value, lssPackage(r.Cells[1].Value), r.Cells[2].Value, r.Cells[3].Value
		imports := []string{"net/http"}
		if also != "" {
			imports = append(imports, also)
		}
		graph := archtest.DialCapable([]archtest.Package{{ImportPath: pkg, Imports: imports}})
		census := []archtest.CensusEntry{{Package: pkg, Supply: supply, Line: 1}}
		s.entries[name] = append([]string{pkg}, imports...)
		s.found[name] = [2][]string{archtest.CheckCensus(graph, census), archtest.CheckSenders(nil, graph, census)}
	}
	return nil
}

func (s *lssState) passesBoth(name string) error {
	if got := s.found[name]; len(s.found) != 12 || len(got[0])+len(got[1]) != 0 {
		return fmt.Errorf("%q of %d entries gives %q, want nothing of 12", name, len(s.found), got)
	}
	return nil
}

func (s *lssState) othersFail() error {
	var errs []error
	for name, checks := range s.found {
		for i, bad := range checks {
			if err := lssOne(bad, s.entries[name][0], "names no permit kind"); name != "true claim" && err != nil {
				errs = append(errs, fmt.Errorf("%s, check %d: %w", name, i, err))
			}
		}
	}
	return errors.Join(errs...)
}

func (s *lssState) coversDialers(except string) error {
	var got []string
	for _, entry := range s.entries {
		got = append(got, entry[2:]...)
	}
	return lssDialers(got, except)
}

func lssDialers(got []string, except string) error {
	want := slices.DeleteFunc(slices.Clone(archtest.DialPackages), func(p string) bool { return p == except })
	slices.Sort(got)
	if slices.Sort(want); !slices.Equal(got, want) {
		return fmt.Errorf("the cases import %q, want each of %q", got, want)
	}
	return nil
}

func (s *lssState) listsKinds(name string, n int) error {
	if len(archtest.PermitKinds) != n {
		return fmt.Errorf("there are %d permit kinds, want %d", len(archtest.PermitKinds), n)
	}
	return errors.Join(lssOne(s.found[name][0], strings.Join(archtest.PermitKinds, ", ")), lssOne(s.found[name][1], strings.Join(archtest.PermitKinds, ", ")))
}

func (s *lssState) claims(pkg, supply string) error {
	if pkg != "internal/x/view" || supply != lssClaim {
		return fmt.Errorf("the tree holds internal/x/view claiming %q", lssClaim)
	}
	return nil
}

func (s *lssState) claimIs(supply string) error { return s.claims("internal/x/view", supply) }

func (s *lssState) readsTree(files map[string]string) error {
	return s.tb.run(func() { s.bad = s.checkSource(lssClaim, files) })
}

func (s *lssState) readsOnly(name string) error {
	return s.readsTree(map[string]string{name: map[string]string{"view.go": lssViewSrc, "view_test.go": lssViewTest}[name]})
}
func (s *lssState) readsBoth() error {
	return s.readsTree(map[string]string{"view.go": lssViewSrc, "view_test.go": lssViewTest})
}
func (s *lssState) readsNone() error { return s.readsTree(nil) }
func (s *lssState) readsTagged() error {
	return s.readsTree(map[string]string{"view.go": lssViewSrc, "view_tagged.go": "//go:build special\n\npackage view\n\nimport \"net\"\n\nvar _ net.Conn\n"})
}

func (s *lssState) noViolation() error {
	if len(s.bad) != 0 {
		return fmt.Errorf("violations %q, want none", s.bad)
	}
	return nil
}

func (s *lssState) oneNaming(pkg string) error { return lssOne(s.bad, lssPackage(pkg)) }
func (s *lssState) oneNamingBoth(pkg, used string) error {
	return lssOne(s.bad, lssPackage(pkg), "uses "+used+" ")
}

func (s *lssState) eachFile(table *godog.Table) error {
	return s.tb.run(func() {
		s.found = map[string][2][]string{}
		var dialers []string
		for i, r := range table.Rows[1:] {
			tag, imp, uses, refused := r.Cells[0].Value, strings.ReplaceAll(r.Cells[1].Value, "<harness>", archtest.HarnessModule), r.Cells[2].Value, strings.ReplaceAll(r.Cells[3].Value, "<harness>", archtest.HarnessModule)
			src := "package view\n\nimport " + imp + "\n"
			if tag != "" {
				src = "//go:build " + tag + "\n\n" + src
			}
			if uses != "" {
				src += "\nvar _ " + uses + "\n"
			}
			if tag == "" && slices.Contains(archtest.DialPackages, refused) {
				dialers = append(dialers, refused)
			}
			s.files26 = append(s.files26, lssFile{refused, src})
			s.found[strconv.Itoa(i)] = [2][]string{s.checkSource(lssClaim, map[string]string{"view.go": lssViewSrc, "more.go": src})}
		}
		lssOK(lssDialers(dialers, "net/http"))
	})
}

func (s *lssState) eachFileFails(n int, pkg string) error {
	var errs []error
	if len(s.files26) != n {
		errs = append(errs, fmt.Errorf("%d files were checked, want %d", len(s.files26), n))
	}
	for i, f := range s.files26 {
		if err := lssOne(s.found[strconv.Itoa(i)][0], lssPackage(pkg), "uses "+f.refused+" "); err != nil {
			errs = append(errs, fmt.Errorf("file %d (%s): %w", i+1, f.refused, err))
		}
	}
	return errors.Join(errs...)
}

func (s *lssState) sameWithKind(refused, kind string) error {
	i := slices.IndexFunc(s.files26, func(f lssFile) bool { return f.refused == refused })
	if i < 0 {
		return fmt.Errorf("no file uses %s", refused)
	}
	return s.tb.run(func() {
		got := s.checkSource(lssClaim+", sent under "+kind, map[string]string{"view.go": lssViewSrc, "more.go": s.files26[i].src})
		if want := s.found[strconv.Itoa(i)][0]; !slices.Equal(got, want) {
			s.tb.Errorf("naming %s gives %q, want %q", kind, got, want)
		}
	})
}

func (s *lssState) graphs(pkg, base, tagged string) error {
	s.dsh = archtest.DialCapable([]archtest.Package{{ImportPath: lssPackage(pkg), Imports: []string{base}}})
	s.tagged = archtest.DialCapable([]archtest.Package{{ImportPath: lssPackage(pkg), Imports: []string{base, tagged}}})
	return nil
}

func (s *lssState) graphChecks() error {
	s.bad = append(archtest.CheckCensus(s.dsh, []archtest.CensusEntry{{Package: lssPackage("internal/x/view"), Supply: lssClaim, Line: 1}}),
		archtest.CheckSenders(s.dsh, s.tagged, nil)...)
	return nil
}

func (s *lssState) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"--no-pager", "-C", s.repo}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

func (s *lssState) pullHead(int) error {
	return s.tb.run(func() {
		s.repo = lssMust(filepath.Abs("../../../../.."))
		for ref, spec := range map[string]string{"origin/main": "+refs/heads/main:refs/remotes/origin/main", lssHead: lssPull} {
			if _, err := s.git("rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
				lssMust(s.git("fetch", "--quiet", "origin", spec))
			}
			lssMust(s.git("rev-parse", "--verify", ref+"^{commit}"))
		}
	})
}

func (s *lssState) runCensusTests() error {
	cmd := exec.Command("go", "-C", "src/harness", "test", "-v", "-count=1", "-run", "Census|Sender", "./internal/archtest")
	cmd.Dir, cmd.Env = s.repo, append(os.Environ(), "GOWORK=off")
	out, err := cmd.CombinedOutput()
	s.marked, s.errs = string(out), []error{err}
	return nil
}

func (s *lssState) censusTestsPass() error {
	if s.errs[0] != nil || strings.Contains(s.marked, "--- SKIP") {
		return fmt.Errorf("the census tests: %v\n%s", s.errs[0], s.marked)
	}
	for _, name := range []string{"TestEgressCensus", "TestSendersHoldAKindInEveryGraph", "TestSenderWithoutPermitKindFailsTheCensus"} {
		if !strings.Contains(s.marked, "--- PASS: "+name+" ") {
			return fmt.Errorf("%s did not run:\n%s", name, s.marked)
		}
	}
	return nil
}

func (s *lssState) readDiff() error {
	return s.tb.run(func() { s.diff = lssMust(s.git("diff", "origin/main..."+lssHead, "--", lssEgress)) })
}

// onlyAdded also keeps the added line for the next step.
func (s *lssState) onlyAdded(pkg string) error {
	var changed []string
	for line := range strings.Lines(s.diff) {
		line = strings.TrimRight(line, "\r\n")
		if len(line) < 2 || line[0] != '+' && line[0] != '-' || line[1] == '#' || strings.HasPrefix(line, "+++ ") || strings.HasPrefix(line, "--- ") {
			continue
		}
		changed = append(changed, line)
	}
	if len(changed) != 1 || !strings.HasPrefix(changed[0], "+"+lssPackage(pkg)+"\t") {
		return fmt.Errorf("the pull request changes the census entries %q, want only %s added", changed, pkg)
	}
	s.listed = changed[0][1:]
	return nil
}

func (s *lssState) supplyHolds(prefix, never string) error {
	return s.tb.run(func() {
		for at, text := range map[string]string{
			"the pull request's head": s.listed,
			"this checkout":           string(lssMust(os.ReadFile(filepath.Join(s.repo, filepath.FromSlash(lssEgress), "census.golden")))),
		} {
			entries := lssMust(archtest.ParseCensus(strings.NewReader(text + "\n")))
			i := slices.IndexFunc(entries, func(e archtest.CensusEntry) bool { return e.Package == lssPackage("internal/x/sessionshare") })
			if i < 0 || !strings.HasPrefix(entries[i].Supply, prefix) || strings.Contains(entries[i].Supply, never) {
				s.tb.Errorf("at %s the entry is %d of %+v, want a supply that starts %q without %q", at, i, entries, prefix, never)
			}
		}
	})
}

func InitializeScenario_live_sharing_translation_and_remaining_ui_read_only_live_session_share(sc *godog.ScenarioContext) {
	ctx := lssSteps{sc}
	s := &lssState{tb: &pfoTB{TB: lssOuterT}}
	lssTB = s.tb
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if end := lssPublishableErr(s.tb.end()); end != nil {
			fmt.Printf("  teardown: %s\n", strings.ReplaceAll(end.Error(), "\n", "\n    | "))
			return c, errors.Join(err, fmt.Errorf("teardown: %w", end))
		}
		return c, err
	})
	(&woiTrace{}).register(sc)

	ctx.Step(`^the composed web product with sessions "shared" and "other" and a live share of "shared" joined by a viewer$`, s.sharedProduct)
	ctx.Step(`^the viewer requests every registered route, with the host's Origin and the viewer's form token$`, s.sweeps)
	ctx.Step(`^exactly the five viewer operations are served, on the shared session only$`, s.operationsServed)
	ctx.Step(`^every other route that needs a principal is refused with 403 "access/denied"$`, s.refused)
	ctx.Step(`^the access table equals its golden "([^"]+)" byte for byte$`, s.accessGolden)
	ctx.Step(`^the viewer reads the attachment the shared transcript references$`, s.readsSent)
	ctx.Step(`^the viewer is refused an attachment another session references, one no message references and an unknown one, all alike$`, s.refusedAttachments)
	ctx.Step(`^a new route under each rule refuses the viewer before its handler runs, and serves the owner$`, s.refusedBeforeHandler)

	ctx.Step(`^a home seeded with sessions "shared" and "other" and three attachments$`, s.seededHome)
	ctx.Step(`^a real dsh web process on that home with session sharing on$`, s.realHost)
	ctx.Step(`^the owner has a workspace and a live share of "shared", which a viewer has joined over HTTP$`, s.workspaceAndShare)
	ctx.Step(`^the viewer opens the session, reads its history and follows it from its first record$`, s.opensAndFollows)
	ctx.Step(`^the follow stream delivers the messages seeded after that record$`, s.deliversSeeded)
	ctx.Step(`^the viewer reads the attachment the shared session references, and its share status$`, s.readsSentAndStatus)
	ctx.Step(`^the viewer requests every other route on the shared session, the other session and the owner's workspace, with the stream open$`, s.sweeps)
	ctx.Step(`^every one of those requests is refused with 403 "access/denied", stopping the product and signing out included$`, s.refused)
	ctx.Step(`^the other session's attachment and the unreferenced one are refused through the shared session$`, s.refusedAttachments)
	ctx.Step(`^the process still runs, the stream is still open and the viewer still opens the session$`, s.stillServed)
	ctx.Step(`^the owner's history of both sessions and the configuration layers are byte-identical to before$`, s.homeUnchanged)

	ctx.Step(`^a stream hub with a source "([^"]+)" under the Admitted rule and a source "([^"]+)" under an On rule$`, s.hubWithSources)
	ctx.Step(`^an access policy that lets a share viewer and a guest use the source "([^"]+)"$`, s.policyLets)
	ctx.Step(`^the share viewer and the guest each open a stream and the hub re-checks access$`, s.bothOpen)
	ctx.Step(`^the source "([^"]+)" was opened for the guest only and wrote nothing to the viewer$`, s.admittedForGuestOnly)
	ctx.Step(`^the viewer keeps the source "([^"]+)" and an open stream, and the guest keeps both sources$`, s.keepsSources)
	ctx.Step(`^each opens a stream whose own rule is Admitted and the hub re-checks access again$`, s.admittedStreams)
	ctx.Step(`^the viewer's new stream ends as revoked with the event "revoked" last$`, s.viewerRevoked)
	ctx.Step(`^the guest's new stream and both first streams stay open$`, s.othersOpen)

	ctx.Step(`^the composed web product with a live share of "shared" that a viewer follows$`, s.followedProduct)
	ctx.Step(`^the owner and the viewer each have stored preferences$`, s.storedPrefs)
	ctx.Step(`^the viewer requests each admitted route:$`, s.admittedAsked)
	ctx.Step(`^each is refused with 403 "access/denied"$`, s.eachRefused)
	ctx.Step(`^the stored preferences, the shared session and the configuration layers are byte-identical to before$`, s.unchanged)
	ctx.Step(`^the viewer still follows the session$`, s.stillFollows)
	ctx.Step(`^session sharing is unloaded and a share viewer signed in by the test sets its appearance$`, s.unloaded)
	ctx.Step(`^that request is refused with 403 "access/denied" and changes nothing$`, s.refusedUnchanged)
	ctx.Step(`^the owner's same requests succeed and are stored$`, s.ownerSucceeds)

	ctx.Step(`^the session list of the nav golden "([^"]+)" and a list of the two sessions "([^"]+)" and "([^"]+)"$`, s.twoLists)
	ctx.Step(`^the lists render for the owner without session sharing composed$`, s.listsWithoutSharing)
	ctx.Step(`^the nav golden's list equals "([^"]+)" byte for byte$`, s.navGolden)
	ctx.Step(`^the lists render for the owner with session sharing composed and a live share of "([^"]+)"$`, s.listsWithShare)
	ctx.Step(`^the list of two sessions equals its golden "([^"]+)" byte for byte$`, s.markGolden)
	ctx.Step(`^only the row of "([^"]+)" differs, by the mark alone$`, s.onlyRowMarked)
	ctx.Step(`^the nav golden's list, whose sessions are not shared, still equals "([^"]+)" byte for byte$`, s.navGolden)

	ctx.Step(`^a share registry on a fake clock with invitations "([^"]+)", "([^"]+)" and "([^"]+)"$`, s.threeInvitations)
	ctx.Step(`^"([^"]+)" is redeemed twice$`, s.redeemedTwice)
	ctx.Step(`^the first redemption joins its share and the second fails with "([^"]+)"$`, s.secondFails)
	ctx.Step(`^(\d+) minutes pass less one nanosecond$`, s.minutesLess)
	ctx.Step(`^"([^"]+)" can still be redeemed$`, s.stillRedeemed)
	ctx.Step(`^one nanosecond passes$`, s.nanosecond)
	ctx.Step(`^redeeming "([^"]+)" fails with "([^"]+)" and its share has ended as "([^"]+)"$`, s.lapsed)

	ctx.Step(`^(\d+) live shares of 1 hour on a fake clock, each with an open viewer stream$`, s.liveShares)
	ctx.Step(`^the owner creates a ninth share$`, s.ninth)
	ctx.Step(`^it is refused with "([^"]+)", naming the cap of (\d+)$`, s.capRefused)
	ctx.Step(`^the (\d+) shares and their streams are as they were$`, s.asTheyWere)
	ctx.Step(`^1 hour passes less one nanosecond$`, s.hourLess)
	ctx.Step(`^every viewer stream is still open$`, s.allOpen)
	ctx.Step(`^every viewer stream has closed as revoked$`, s.allClosed)
	ctx.Step(`^each of the (\d+) audit rows records "([^"]+)" at its share's end$`, s.auditExpired)

	ctx.Step(`^the owner has a workspace and two live shares A and B of "shared", each joined over HTTP, A by the viewer$`, s.workspaceAndTwoShares)
	ctx.Step(`^the owner stops share A twice$`, s.stopsTwice)
	ctx.Step(`^both stops answer the same and A's audit row keeps its first end as "stopped"$`, s.sameStop)
	ctx.Step(`^the stop ended the follow stream the viewer of A held as revoked$`, s.streamEnded)
	ctx.Step(`^the process ends with B live and a second one starts on the same home and port$`, s.restarts)
	ctx.Step(`^the owner's list of live shares is empty$`, s.noLiveShare)
	ctx.Step(`^B's audit row records "([^"]+)" and A's is unchanged$`, s.hostStopped)
	ctx.Step(`^B's old viewer cookie answers 401 for the session page$`, s.oldCookie)
	ctx.Step(`^B's invitation link shows the one refusal page$`, s.oldLink)

	ctx.Step(`^the composed web product with a live session and two Chrome profiles$`, s.twoProfiles)
	ctx.Step(`^the owner shares the session from its page and the second profile redeems the invitation$`, s.sharesFromPage)
	ctx.Step(`^the second browser shows new transcript events without a reload$`, s.showsNewEvents)
	ctx.Step(`^its page holds none of these controls, each of which the owner's page has:$`, s.noControls)
	ctx.Step(`^its page holds no sign-out and no address the host refuses to the viewer$`, s.onlyServedAddresses)
	ctx.Step(`^its console shows no error$`, s.quietConsole)

	ctx.Step(`^an in-memory graph with one dialer at a time and its census entry$`, s.nothing)
	ctx.Step(`^the census check and the sender check read each entry:$`, s.eachEntry)
	ctx.Step(`^the entry "([^"]+)" passes both checks$`, s.passesBoth)
	ctx.Step(`^every other entry gives exactly one violation in each check, naming its package$`, s.othersFail)
	ctx.Step(`^the entries cover every dial package besides "([^"]+)"$`, s.coversDialers)
	ctx.Step(`^the violation of "([^"]+)" lists the (\d+) permit kinds$`, s.listsKinds)

	ctx.Step(`^an in-memory source tree with an unrelated package and "([^"]+)", which claims "([^"]+)"$`, s.claims)
	ctx.Step(`^the source check reads the tree with only "([^"]+)"$`, s.readsOnly)
	ctx.Step(`^the source check reads the tree with "view.go" and a "view_test.go" that names http.Client$`, s.readsBoth)
	ctx.Step(`^the source check reads the tree without the package's directory$`, s.readsNone)
	ctx.Step(`^it gives no violation$`, s.noViolation)
	ctx.Step(`^it gives exactly one violation, naming "([^"]+)"$`, s.oneNaming)
	ctx.Step(`^the source check reads the tree with "view.go" and each of these files in turn:$`, s.eachFile)
	ctx.Step(`^each of the (\d+) files gives exactly one violation, naming "([^"]+)" and what is refused$`, s.eachFileFails)
	ctx.Step(`^the "([^"]+)" file gives the same violation when the claim also names "([^"]+)"$`, s.sameWithKind)

	ctx.Step(`^"([^"]+)" imports only "([^"]+)" in the dsh graph and also "([^"]+)" in a tagged graph$`, s.graphs)
	ctx.Step(`^its census entry is "([^"]+)"$`, s.claimIs)
	ctx.Step(`^the census check reads the dsh graph and the sender check reads both graphs$`, s.graphChecks)
	ctx.Step(`^neither gives a violation$`, s.noViolation)
	ctx.Step(`^the source check reads the tree with "view.go" and a tagged file that imports "net"$`, s.readsTagged)
	ctx.Step(`^it gives exactly one violation, naming "([^"]+)" and "([^"]+)"$`, s.oneNamingBoth)

	ctx.Step(`^the head of the stage's pull request (\d+), with origin/main fetched$`, s.pullHead)
	ctx.Step(`^the census and sender tests of internal/archtest run uncached on this checkout$`, s.runCensusTests)
	ctx.Step(`^they exit 0 and none is skipped$`, s.censusTestsPass)
	ctx.Step(`^the pull request's change of the egress census is read against origin/main$`, s.readDiff)
	ctx.Step(`^"([^"]+)" is the only entry added, and no other entry is changed or removed$`, s.onlyAdded)
	ctx.Step(`^its supply starts with "([^"]+)" and holds no "([^"]+)", at the pull request's head and on this checkout$`, s.supplyHolds)
}

func TestE2E_live_sharing_translation_and_remaining_ui_read_only_live_session_share(t *testing.T) {
	lssOuterT = t
	// The "open in" routes are registered only on a desktop not reached through
	// SSH; the access table holds them whatever machine runs the suite.
	for _, name := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		t.Setenv(name, "")
	}
	t.Setenv("DISPLAY", ":0")
	var err error
	if woiKW, err = woiKeywords(lssFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "live_sharing_translation_and_remaining_ui_read_only_live_session_share",
		ScenarioInitializer: InitializeScenario_live_sharing_translation_and_remaining_ui_read_only_live_session_share,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"live_sharing_translation_and_remaining_ui_read_only_live_session_share.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace; godog's own report would repeat it out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the read only live session share scenarios failed")
	}
}

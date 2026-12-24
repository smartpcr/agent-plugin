package sessionshare_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/composer"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/sessionshare"
)

// viewerGolden is the committed viewer access table (M5-TC-41).
const viewerGolden = "viewer_access"

// admittedForms are the forms the sweep submits to the actions any signed-in
// owner may do to its own preferences: each is one the route accepts from the
// owner, so a refusal is never the form's (P-42 (2)).
var admittedForms = map[string]url.Values{
	"auth.sign-out": {},
	"keys.rebind":   {"command": {composer.CommandSubmit}, "chord": {"Alt+Enter"}},
	"nav.entries":   {"id": {navEntry}, "hide": {"on"}},
	"side.entries":  {"id": {"term"}, "hide": {"on"}},
	"ui.appearance": {"appearance": {"dark"}, "size": {"20"}, "font": {"serif"}},
}

// navEntry is a hideable entry of the navigation column (ui/work/schedules).
const navEntry = "ui.schedule"

// publicRoutes is the closed list of routes that need no principal, and what
// each answers the sweep's request: an unknown asset, an unknown invitation.
// Another public route is one more way in, so it fails here until it is judged.
var publicRoutes = map[string]int{"assets.file": http.StatusNotFound, "share.join": http.StatusNotFound}

// contentHash is a module's content hash in its path: the table names the route,
// not the build of its script.
var contentHash = regexp.MustCompile(`/[0-9a-f]{16}-`)

// shortT roots a temp home in a short directory: host.launch binds a Unix
// socket under the home, whose path length is limited.
type shortT struct{ *testing.T }

func (t shortT) TempDir() string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dvs")
	if err != nil {
		t.Fatalf("short temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// product is the shipped web profile booted on a temp home with x.session-share
// inserted, as the owner's layer does, and its services captured.
type product struct {
	ctx    *cordis.Context
	routes *web.Routes
	root   string
	origin string
	signIn auth.Service
	db     kv.DB
	client *http.Client
	shares int // the shares p.create has asked for
}

func bootWeb(t *testing.T) *product {
	t.Helper()
	def, err := profile.Lookup(profile.Web)
	if err != nil {
		t.Fatal(err)
	}
	homeDir := temphome.Dir(shortT{t})
	root := filepath.Dir(homeDir)
	overlay := filepath.Join(root, "overlay.yml")
	temphome.Write(t, overlay, "- insert:\n    - id: share\n      name: "+sessionshare.Name+"\n    - id: probe\n      name: x.capture\n"+
		"- id: host.listen\n  name: host.listen\n  merge:\n    port: 0\n"+
		"- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n    print: false\n")
	captured := make(chan *cordis.Context, 1)
	capture := catalog.Item{Name: "x.capture", Component: cordis.Define("x.capture", func(c *cordis.Context, _ struct{}) error {
		l, err := listen.Key.Get(c)
		if err != nil {
			return err
		}
		// /probe answers the calling browser's form token.
		if err := l.Mount(c, listen.Mount{Prefix: "/probe", Serve: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, _ := listen.PeerFrom(r.Context())
			_, _ = io.WriteString(w, p.FormToken())
		})}); err != nil {
			return err
		}
		select {
		case captured <- c:
		default:
		}
		return nil
	}, cordis.WithInject(listen.Key.Name(), web.Key.Name(), auth.Key.Name(), session.Key.Name(), sessionshare.Key.Name(), kv.DBKey.Name()))}
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{capture})...)
	if err != nil {
		t.Fatal(err)
	}
	app := launch.NewApp()
	var stderr testkit.Buffer
	opts := boot.Options{
		Request: launch.Request{Args: []string{"dsh", profile.Web}, Cwd: root, Home: homeDir, Profile: profile.Web, Overlays: []string{overlay}},
		Profile: def, Catalog: cat, App: app, Stderr: &stderr,
	}
	done := make(chan int, 1)
	var wg sync.WaitGroup
	t.Cleanup(wg.Wait)
	wg.Add(1)
	go func() {
		defer wg.Done()
		done <- boot.Run(context.Background(), opts)
	}()
	t.Cleanup(func() { app.Stop(launch.Requested, output.OK) })
	select {
	case <-app.Ready():
	case status := <-done:
		t.Fatalf("web ended with %d before ready:\n%s", status, stderr.String())
	case <-time.After(2 * time.Minute):
		t.Fatalf("web never reached ready:\n%s", stderr.String())
	}
	p := &product{ctx: <-captured, root: root}
	l := must(listen.Key.Get(p.ctx))
	p.origin = l.Origin()
	p.routes = must(web.Key.Get(p.ctx))
	p.signIn = must(auth.Key.Get(p.ctx))
	p.db = must(kv.DBKey.Get(p.ctx))
	p.client = newClient(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("host log:\n%s", stderr.String())
		}
	})
	return p
}

// newClient is a browser's HTTP client: it follows no redirect.
func newClient(t *testing.T) *http.Client {
	c := &http.Client{Transport: &http.Transport{}, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(c.CloseIdleConnections)
	return c
}

// send is one request as cookie; a state-changing one carries the caller's form
// token and comes from the origin. It answers the status and the body.
func (p *product) send(t *testing.T, method, path string, cookie *http.Cookie, token string) (int, string) {
	t.Helper()
	return p.sendKind(t, web.Page, method, path, cookie, token, nil)
}

// sendKind is send for a route of kind: an Upload carries a multipart body with
// one file, any other state-changing request form. Each carries the host's origin,
// so it is refused for its access and never for forgery.
func (p *product) sendKind(t *testing.T, kind web.Kind, method, path string, cookie *http.Cookie, token string, form url.Values) (int, string) {
	t.Helper()
	var body io.Reader
	contentType := "application/x-www-form-urlencoded"
	switch {
	case kind == web.Upload:
		var mp bytes.Buffer
		mw := multipart.NewWriter(&mp)
		_ = mw.WriteField(web.TokenField, token)
		fw := must(mw.CreateFormFile("file", "probe.txt"))
		_, _ = fw.Write([]byte("probe"))
		_ = mw.Close()
		body, contentType = &mp, mw.FormDataContentType()
	case method != http.MethodGet && method != http.MethodHead:
		v := url.Values{web.TokenField: {token}}
		maps.Copy(v, form)
		body = strings.NewReader(v.Encode())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req := must(http.NewRequestWithContext(ctx, method, p.origin+path, body))
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Origin", p.origin)
	req.Header.Set("Accept", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	// A stream stays open: its status is all the table needs.
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return resp.StatusCode, ""
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<12))
	return resp.StatusCode, string(b)
}

// denied checks that an answer is the access refusal: a 403 problem whose code is
// access/denied, not 404 and not the forgery check's 403.
func denied(t *testing.T, what string, code int, body string) {
	t.Helper()
	var problem struct{ Code string }
	if err := json.Unmarshal([]byte(body), &problem); err != nil {
		t.Errorf("%s: %d with a body that is not a problem: %v: %s", what, code, err, body)
	} else if code != http.StatusForbidden || problem.Code != web.CodeDenied {
		t.Errorf("%s: %d %s, want 403 %s", what, code, body, web.CodeDenied)
	}
}

var (
	pageToken = regexp.MustCompile(web.HeaderToken + `&#34;:&#34;([^&]+)&#34;`)
	pageTab   = regexp.MustCompile(web.HeaderTab + `&#34;:&#34;([^&]+)&#34;`)
)

// envelope is the form token and the tab id of the page the host served, which
// its scripts send with each request.
func envelope(t *testing.T, page string) (token, tab string) {
	t.Helper()
	tok, tb := pageToken.FindStringSubmatch(page), pageTab.FindStringSubmatch(page)
	if tok == nil || tb == nil {
		t.Fatal("the page carries no form token or tab id in its hx-headers")
	}
	return html.UnescapeString(tok[1]), html.UnescapeString(tb[1])
}

// following is an open follow stream and what it has delivered.
type following struct {
	got   testkit.Buffer
	ended chan struct{}
}

// follow opens the follow stream at path as cookie's browser, until t ends.
func (p *product) follow(t *testing.T, path string, cookie *http.Cookie) *following {
	t.Helper()
	ctx, cancel := context.WithCancel(bg)
	req := must(http.NewRequestWithContext(ctx, http.MethodGet, p.origin+path, nil))
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Origin", p.origin)
	req.AddCookie(cookie)
	resp, err := (&http.Client{Transport: p.client.Transport}).Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	f := &following{ended: make(chan struct{})}
	go func() {
		defer close(f.ended)
		defer resp.Body.Close()
		_, _ = io.Copy(&f.got, resp.Body)
	}()
	t.Cleanup(func() { cancel(); <-f.ended })
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("GET %s: %d %s, want an open stream", path, resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return f
}

// shows waits for the stream to deliver text.
func (f *following) shows(t *testing.T, text string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(bg, 30*time.Second)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool { return strings.Contains(f.got.String(), text) }); err != nil {
		t.Errorf("the follow stream never delivered %q: %v\n%s", text, err, f.got.String())
	}
}

// open reports whether the stream is still open.
func (f *following) open() bool {
	select {
	case <-f.ended:
		return false
	default:
		return true
	}
}

func (p *product) token(t *testing.T, cookie *http.Cookie) string {
	t.Helper()
	if p.ctx == nil { // a real process has no /probe
		token, _ := envelope(t, p.page(t, "/sessions/shared", cookie))
		return token
	}
	_, b := p.send(t, http.MethodGet, "/probe", cookie, "")
	return b
}

// post submits form as cookie from the host's own origin.
func (p *product) post(t *testing.T, path string, cookie *http.Cookie, form url.Values) (int, string) {
	t.Helper()
	req := must(http.NewRequest(http.MethodPost, p.origin+path, strings.NewReader(form.Encode())))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", p.origin)
	req.Header.Set("Accept", "application/json")
	req.AddCookie(cookie)
	resp := must(p.client.Do(req))
	defer resp.Body.Close()
	return resp.StatusCode, string(must(io.ReadAll(resp.Body)))
}

// page is the HTML page at path as cookie's browser gets it.
func (p *product) page(t *testing.T, path string, cookie *http.Cookie) string {
	t.Helper()
	req := must(http.NewRequest(http.MethodGet, p.origin+path, nil))
	req.Header.Set("Accept", "text/html")
	req.AddCookie(cookie)
	resp := must(p.client.Do(req))
	defer resp.Body.Close()
	b := must(io.ReadAll(resp.Body))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %d", path, resp.StatusCode)
	}
	return string(b)
}

// session creates the session id and answers its writer.
func (p *product) session(t *testing.T, id string) session.Handle {
	t.Helper()
	return must(must(session.Key.Get(p.ctx)).Create(context.Background(), nil, session.CreateOptions{Header: session.Header{ID: id, Cwd: t.TempDir()}}))
}

// say appends the message id of text to h's log, as the user or the model.
func say(t *testing.T, h session.Handle, role vocab.Role, id, text string) {
	t.Helper()
	m := must(vocab.RestoreMessage(id, role, nil, vocab.TextBlock(text)))
	if role == vocab.RoleAssistant {
		must(h.Append(context.Background(), must(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m}))))
		return
	}
	must(h.Append(context.Background(), must(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: m}))))
}

// signInOwner signs a browser in as the owner: its cookie and form token.
func (p *product) signInOwner(t *testing.T) (*http.Cookie, string) {
	t.Helper()
	return p.signInBy(t, must(p.signIn.Mint()))
}

// signInBy is signInOwner by the launch link the host printed.
func (p *product) signInBy(t *testing.T, link string) (*http.Cookie, string) {
	t.Helper()
	resp := must(p.client.Get(link))
	resp.Body.Close()
	for _, ck := range resp.Cookies() {
		if ck.Name == auth.CookieName(p.origin) {
			owner := &http.Cookie{Name: ck.Name, Value: ck.Value}
			return owner, p.token(t, owner)
		}
	}
	t.Fatalf("owner sign-in: %d set no cookie", resp.StatusCode)
	return nil, ""
}

// join redeems an invitation: the viewer's cookie and form token.
func (p *product) join(t *testing.T, link string) (*http.Cookie, string) {
	t.Helper()
	resp := must(p.client.Get(link))
	resp.Body.Close()
	for _, ck := range resp.Cookies() {
		if resp.StatusCode == http.StatusOK && ck.Name == auth.CookieName(p.origin)+"-"+sessionshare.PrincipalKind {
			viewer := &http.Cookie{Name: ck.Name, Value: ck.Value, Expires: ck.Expires, MaxAge: ck.MaxAge}
			return viewer, p.token(t, viewer)
		}
	}
	t.Fatalf("share.join: %d, no viewer cookie", resp.StatusCode)
	return nil, ""
}

// create posts the create form at path as the owner and answers the invitation.
func (p *product) create(t *testing.T, path string, owner *http.Cookie, token string) string {
	t.Helper()
	return p.share(t, path, owner, token).Invite
}

// share is create's whole answer.
func (p *product) share(t *testing.T, path string, owner *http.Cookie, token string) sessionshare.Created {
	t.Helper()
	p.shares++
	code, body := p.post(t, path, owner, url.Values{web.TokenField: {token}, "lifetime": {"60"}, "acknowledged": {"true"}, "requestId": {fmt.Sprintf("share-%d", p.shares)}})
	var c sessionshare.Created
	if err := json.Unmarshal([]byte(body), &c); code != http.StatusOK || err != nil || c.Invite == "" {
		t.Fatalf("share.create: %d %s", code, body)
	}
	return c
}

var wildcard = regexp.MustCompile(`\{([^{}.]*)(\.\.\.)?\}`)

// path fills pattern: {sid} is sid, {wid} is wid, any other wildcard an unknown value.
func path(pattern, sid, wid string) string {
	_, p, _ := strings.Cut(pattern, " ")
	if p == "" {
		p = pattern
	}
	return wildcard.ReplaceAllStringFunc(p, func(w string) string {
		switch wildcard.FindStringSubmatch(w)[1] {
		case "sid":
			return sid
		case "wid":
			return wid
		}
		return "x"
	})
}

// requestID is the part of a refusal that differs from one request to the next.
var requestID = regexp.MustCompile(`"requestId":"[^"]*"`)

// M5-TC-41: over the composed web product, a share-viewer is allowed exactly
// the routes of the viewer operations on its shared session; every other
// registered route that is not public answers it 403, every route of another
// session too, and an upload the shared transcript never referenced is not
// served. The table is testdata/viewer_access.golden.
//
//dsh:test DH-T-XSHARE-3
func TestViewerAccessOverEveryRegisteredRoute(t *testing.T) {
	// The "open in" routes are registered only on a desktop that is not reached
	// through SSH; the table holds them whatever machine runs the test.
	for _, name := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		t.Setenv(name, "")
	}
	t.Setenv("DISPLAY", ":0")
	p := bootWeb(t)
	legacyWriter := p.session(t, "shared")
	if err := p.session(t, "other").Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	owner, ownerToken := p.signInOwner(t)

	// The owner's workspace: a viewer is refused on it, not told it is unknown.
	wcode, wbody := p.post(t, "/workspaces", owner, url.Values{web.TokenField: {ownerToken}, "path": {t.TempDir()}})
	var ws struct{ ID string }
	if wcode != http.StatusOK || json.Unmarshal([]byte(wbody), &ws) != nil || ws.ID == "" {
		t.Fatalf("POST /workspaces: %d %s", wcode, wbody)
	}
	wid := ws.ID

	uploadTo := func(sid, name, body string) string {
		t.Helper()
		var mp bytes.Buffer
		mw := multipart.NewWriter(&mp)
		_ = mw.WriteField(web.TokenField, ownerToken)
		fw := must(mw.CreateFormFile("file", name))
		_, _ = fw.Write([]byte(body))
		_ = mw.Close()
		up := must(http.NewRequest(http.MethodPost, p.origin+"/sessions/"+sid+"/uploads", &mp))
		up.Header.Set("Content-Type", mw.FormDataContentType())
		up.Header.Set("Origin", p.origin)
		up.Header.Set("Accept", "application/json")
		up.AddCookie(owner)
		upResp := must(p.client.Do(up))
		upBody := must(io.ReadAll(upResp.Body))
		upResp.Body.Close()
		ref := regexp.MustCompile(`"ref":"([^"]+)"`).FindStringSubmatch(string(upBody))
		if upResp.StatusCode != http.StatusOK || ref == nil {
			t.Fatalf("upload: %d %s", upResp.StatusCode, upBody)
		}
		return ref[1]
	}
	upload := func(name, body string) string { t.Helper(); return uploadTo("shared", name, body) }
	elsewhere := uploadTo("other", "elsewhere.txt", "another session's")
	// The owner stages one upload and never sends it, and sends another in a
	// message, so the shared transcript references that one.
	staged := upload("staged.txt", "never sent")
	if code, _ := p.send(t, http.MethodGet, "/sessions/shared/attachments/"+staged, owner, ""); code != http.StatusOK {
		t.Fatalf("the owner reads its staged upload: %d", code)
	}
	// An upload a message carried before the sent record existed: the journal
	// holds the message, the record nothing.
	legacy := upload("legacy.txt", "sent before")
	say(t, legacyWriter, vocab.RoleUser, "legacy", "[legacy.txt](dsh-attachment:"+legacy+")")
	// Words that hold a ref, but no attachment of it, reference nothing.
	mentioned := upload("mentioned.txt", "only named")
	say(t, legacyWriter, vocab.RoleUser, "mention", "do not open "+mentioned+", dsh-attachment:"+mentioned+" or [it](dsh-attachment:"+mentioned+"0)")
	if err := legacyWriter.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	sent := upload("sent.txt", "was sent")
	if code, body := p.post(t, "/sessions/shared/prompt", owner, url.Values{web.TokenField: {ownerToken}, "requestId": {"sweep-send"},
		"text": {"see [sent.txt](dsh-attachment:" + sent + ")"}}); code != http.StatusOK {
		t.Fatalf("session.prompt with an attachment: %d %s", code, body)
	}

	page := func(path string, ck *http.Cookie) string { t.Helper(); return p.page(t, path, ck) }
	// The owner creates the share from the session page: its Share action opens
	// the panel, whose form is the create.
	before := page("/sessions/shared", owner)
	action := regexp.MustCompile(`id="share-action"[^>]*hx-get="([^"]+)"`).FindStringSubmatch(before)
	if action == nil || strings.Contains(before, `class="share-badge"`) {
		t.Fatalf("the owner's unshared session page has no Share action, or has a badge")
	}
	create := regexp.MustCompile(`id="share-create" method="post" action="([^"]+)"`).FindStringSubmatch(page(action[1], owner))
	if create == nil {
		t.Fatalf("the Share action %s opens no create form", action[1])
	}
	viewer, viewerToken := p.join(t, p.create(t, create[1], owner, ownerToken))

	// The one refusal: it does not tell an upload of the owner's from one that
	// does not exist.
	unknown := strings.Repeat("0", len(staged))
	refusals := map[string]string{}
	for name, ref := range map[string]string{"staged": staged, "another session's": elsewhere, "only named": mentioned, "unknown": unknown} {
		code, body := p.send(t, http.MethodGet, "/sessions/shared/attachments/"+ref, viewer, "")
		denied(t, "the viewer reads the "+name+" upload", code, body)
		refusals[requestID.ReplaceAllString(body, "")] = name
	}
	if len(refusals) != 1 {
		t.Errorf("the refusals of the viewer's uploads differ: %q", refusals)
	}
	if code, body := p.send(t, http.MethodGet, "/sessions/shared/attachments/"+sent, viewer, ""); code != http.StatusOK || body != "was sent" {
		t.Errorf("the viewer reads an upload the transcript references: %d %q, want 200 %q", code, body, "was sent")
	}
	for range 2 {
		if code, body := p.send(t, http.MethodGet, "/sessions/shared/attachments/"+legacy, viewer, ""); code != http.StatusOK || body != "sent before" {
			t.Errorf("the viewer reads an upload a message sent before the record references: %d %q, want 200", code, body)
		}
	}
	code, body := p.send(t, http.MethodGet, "/sessions/shared/attachments/"+staged, viewer, "")
	denied(t, "after the journal fallback, the viewer reads the staged upload", code, body)

	// The rendered surfaces (DH-D-XSHARE-2): the owner's session page carries the
	// badge with its stop control, the panel the exposure statement of exactly
	// the viewer's operations, the share list the audit row; the viewer's page
	// carries the banner and no stop control.
	if got := page("/sessions/shared", owner); !strings.Contains(got, `class="share-badge"`) || !strings.Contains(got, "data-share-stop=") {
		t.Errorf("the owner's session page has no share badge with a stop control")
	}
	// The session list marks the shared session's row only, for the owner only.
	// The list's index follows the journal, so the row can arrive after the send.
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && !strings.Contains(page("/sessions/shared", owner), `href="/sessions/shared"`); {
	}
	if got := page("/sessions/shared", owner); strings.Count(got, "data-share-mark=") != 1 || !strings.Contains(got, `data-share-mark="shared"`) {
		t.Errorf("the owner's session list does not mark exactly the shared session: %d marks, row listed %v",
			strings.Count(got, "data-share-mark="), strings.Contains(got, `href="/sessions/shared"`))
	}
	if got := page("/sessions/shared", viewer); strings.Contains(got, "data-share-mark=") {
		t.Errorf("the viewer's page carries a session list mark")
	}
	panel := page("/sessions/shared/share", owner)
	for _, op := range ViewerOps() {
		if !strings.Contains(panel, `data-op="`+op+`"`) {
			t.Errorf("the exposure statement does not list %s", op)
		}
	}
	if n := strings.Count(panel, "data-op="); n != len(ViewerOps()) {
		t.Errorf("the exposure statement lists %d operations, want %d", n, len(ViewerOps()))
	}
	if !strings.Contains(panel, `id="share-acknowledged"`) || !strings.Contains(panel, `class="share-not-redacted"`) {
		t.Errorf("the create form has no acknowledgement under the not-redacted statement")
	}
	if got := page("/shares", owner); !strings.Contains(got, `id="share-audit"`) || !regexp.MustCompile(`<td class="share-creator">[^<]+</td>`).MatchString(got) {
		t.Errorf("the share list shows no audit row with its creator")
	}
	// A share another host process on this home holds is shown to the owner
	// read-only: no stop control this process could not honour.
	const servedAt = "http://127.0.0.1:1"
	other := must(sessionshare.New(context.Background(), must(kv.DBKey.Get(p.ctx)), sessionshare.Options{Origin: servedAt}))
	foreign, _, err := other.Create(context.Background(), ownerPeer, sessionshare.CreateRequest{Session: "shared", Lifetime: time.Hour, Acknowledged: true})
	if err != nil {
		t.Fatal(err)
	}
	got := page("/sessions/shared", owner)
	if !strings.Contains(got, `data-share-readonly="`+string(foreign.ID)+`"`) || strings.Contains(got, `data-share-stop="`+string(foreign.ID)+`"`) {
		t.Errorf("the owner's page does not show the other process's share %s read-only", foreign.ID)
	}
	// The badge names the listener that serves it, where the owner can stop it.
	if want := `data-share-readonly="` + string(foreign.ID) + `">held by the dsh process at ` + servedAt + `; stop it there</span>`; !strings.Contains(got, want) {
		t.Errorf("the other process's share is shown without its listener, want %s", want)
	}
	// A stop asked of this process is refused, and the share lives on.
	foreignStop := "/sessions/shared/shares/" + string(foreign.ID)
	if code, body := p.send(t, http.MethodDelete, foreignStop, owner, ownerToken); code != http.StatusConflict || !strings.Contains(body, string(sessionshare.ReasonElsewhere)) || !strings.Contains(body, " "+servedAt+";") {
		t.Errorf("stopping the other process's live share: %d %s, want 409 %s naming %s", code, body, sessionshare.ReasonElsewhere, servedAt)
	}
	if live := other.List("shared"); len(live) != 1 || live[0].ID != foreign.ID {
		t.Errorf("after the refused stop the other process holds %+v, want %s", live, foreign.ID)
	}
	if err := other.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if code, body := p.send(t, http.MethodDelete, foreignStop, owner, ownerToken); code != http.StatusNoContent {
		t.Errorf("stopping the other process's ended share: %d %s, want 204", code, body)
	}
	if got := page("/sessions/shared", owner); strings.Contains(got, `data-share-readonly="`+string(foreign.ID)+`"`) {
		t.Errorf("the other process's share %s is still shown after it ended", foreign.ID)
	}
	if got := page("/sessions/shared", viewer); !strings.Contains(got, `id="share-banner"`) || strings.Contains(got, "data-share-stop=") {
		t.Errorf("the viewer's page has no banner, or a stop control")
	}
	// The viewer's page is the transcript alone: no navigation, composer or link
	// to a page it may not open. The owner's page draws each of them.
	ownerPage, viewerPage := page("/sessions/shared", owner), page("/sessions/shared", viewer)
	for _, control := range []string{`id="nav-find"`, `id="nav-list"`, `action="/sessions"`, `action="/nav/entries"`, `href="/sessions/`, `id="dirpick-open"`, `id="composer"`, `class="traj-link"`,
		`<form`, `<a class="brand"`, `id="theme-menu"`, `id="keymap-open"`, `&#34;commands&#34;:[{`, `href="/settings`} {
		if !strings.Contains(ownerPage, control) {
			t.Errorf("the owner's page has no %s: the check of the viewer's page proves nothing", control)
		}
		if strings.Contains(viewerPage, control) {
			t.Errorf("the viewer's page has the control %s", control)
		}
	}
	// Every address an attribute of the viewer's page holds, a link, an htmx control,
	// a script, an island's module or a stream, is one the host answers it, so markup
	// for a refused route fails here whoever draws it.
	drawn := regexp.MustCompile(`\s([a-z][a-z-]*)="(/[^"]*)"`).FindAllStringSubmatch(viewerPage, -1)
	if len(drawn) == 0 {
		t.Error("no link was found on the viewer's page")
	}
	for _, m := range drawn {
		attr, at := m[1], html.UnescapeString(m[2])
		if slices.Contains([]string{"action", "formaction", "hx-post", "hx-put", "hx-patch", "hx-delete"}, attr) {
			t.Errorf("the viewer's page has %s=%s", attr, at)
		} else if code, _ := p.send(t, http.MethodGet, at, viewer, ""); code != http.StatusOK {
			t.Errorf("the viewer's page has %s=%s, which answers it %d", attr, at, code)
		}
	}
	if !regexp.MustCompile(`<nav id="nav"[^>]* hidden></nav>`).MatchString(viewerPage) {
		t.Errorf("the viewer's page draws the navigation column")
	}

	if token, _ := envelope(t, viewerPage); token != viewerToken {
		t.Error("the viewer's page carries another form token than its sign-in's")
	}
	lines := p.sweep(t, viewer, viewerToken, wid)
	if code, _ := p.send(t, http.MethodGet, "/sessions/shared", viewer, ""); code != http.StatusOK {
		t.Errorf("the viewer after the sweep: %d, want its page still", code)
	}
	golden.Assert(t, viewerGolden, "# M5-TC-41: the share-viewer over every registered route of the composed web product\n"+
		"# (shared: its session; other: another session; public: no principal needed). A session's\n"+
		"# attachment is 403 here because no message references the ref the sweep asks for.\n"+
		"# viewer operations: "+strings.Join(ViewerOps(), " ")+"\n"+strings.Join(lines, "\n")+"\n")
}

// sweep requests every route of p.routes as the share viewer of the session
// "shared", a route that names a session again on "other", and answers the
// access table's lines, sorted. A route that is neither a viewer operation on its
// session nor public is refused 403 access/denied, every admitted route included.
func (p *product) sweep(t *testing.T, viewer *http.Cookie, token, wid string) []string {
	t.Helper()
	var lines []string
	public := map[string]bool{}
	for _, in := range p.routes.List() {
		pattern := contentHash.ReplaceAllString(in.Pattern, "/{hash}-")
		for _, sid := range []string{"shared", "other"} {
			if sid == "other" && !slices.Contains(in.Params, "sid") {
				continue
			}
			target := path(in.Pattern, sid, wid)
			if in.Method == http.MethodGet {
				// A stream needs its browser tab (host/stream): without one it
				// answers 400 before it serves.
				target += "?tab=sweep"
			}
			code, body := p.sendKind(t, in.Kind, in.Method, target, viewer, token, admittedForms[in.Name])
			if in.Access.Kind() == access.RulePublic {
				want, ok := publicRoutes[in.Name]
				if !ok || sid != "shared" {
					t.Errorf("%s %s is public, and not on the closed list of public routes", in.Name, pattern)
				} else if code != want {
					t.Errorf("public %s %s: %d, want %d", in.Method, pattern, code, want)
				}
				public[in.Name] = true
				lines = append(lines, fmt.Sprintf("%s %s %s public", in.Name, in.Method, pattern))
				continue
			}
			if sid == "shared" && slices.Contains(ViewerOps(), in.Name) && in.Name != sessionshare.OpSessionAttachment {
				// A viewer operation on its session is served, not merely past
				// the access check.
				if code != http.StatusOK {
					t.Errorf("viewer %s %s on its session: %d %s, want 200", in.Method, target, code, body)
				}
			} else {
				denied(t, "viewer "+in.Name+" "+in.Method+" "+target, code, body)
			}
			lines = append(lines, fmt.Sprintf("%s %s %s %s:%d", in.Name, in.Method, pattern, sid, code))
		}
	}
	for name := range publicRoutes {
		if !public[name] {
			t.Errorf("the public route %s is not registered", name)
		}
	}
	slices.Sort(lines)
	return lines
}

// P-42 (2): a share viewer is refused what every other signed-in person may do to
// its own preferences and sign-in, and a refusal changes nothing: the stored
// preferences, the shared session and the configuration files are the same bytes
// before and after, and the viewer still follows the session. The kind decides,
// so the refusal holds once x.session-share is unloaded. The owner's same
// requests succeed.
//
//dsh:test DH-T-XSHARE-3
func TestViewerIsRefusedTheAdmittedRoutesAndChangesNothing(t *testing.T) {
	p := bootWeb(t)
	h := p.session(t, "shared")
	say(t, h, vocab.RoleUser, "u1", "a question")
	say(t, h, vocab.RoleAssistant, "a1", "an answer")
	owner, ownerToken := p.signInOwner(t)
	viewer, _ := p.join(t, p.create(t, "/sessions/shared/shares", owner, ownerToken))
	// The owner holds a preference already, so there is a row to change.
	if code, body := p.post(t, "/ui/appearance", owner, url.Values{web.TokenField: {ownerToken}, "appearance": {"light"}, "size": {"16"}, "font": {"serif"}}); code >= 400 {
		t.Fatalf("the owner's appearance: %d %s", code, body)
	}
	token, tab := envelope(t, p.page(t, "/sessions/shared", viewer))
	live := p.follow(t, "/sessions/shared/live?after=0&tab="+tab, viewer)
	live.shows(t, "an answer")

	stored := func() string {
		return p.rows(t, `SELECT * FROM kv WHERE namespace = ? ORDER BY key`, prefs.Namespace)
	}
	files, journal, preferences := p.files(t), p.journal(t, "shared"), stored()
	same := func(when string) {
		t.Helper()
		if now := stored(); now != preferences {
			t.Errorf("%s the stored preferences changed:\n%s", when, golden.Diff(preferences, now))
		}
		if now := p.files(t); !maps.Equal(now, files) {
			t.Errorf("%s the configuration files changed:\nbefore %v\nafter  %v", when, slices.Sorted(maps.Keys(files)), slices.Sorted(maps.Keys(now)))
		}
		if now := p.journal(t, "shared"); now != journal {
			t.Errorf("%s the shared session's journal changed:\n%s", when, golden.Diff(journal, now))
		}
	}

	var admitted []web.Info
	for _, in := range p.routes.List() {
		if in.Access.Kind() == access.RuleAdmitted {
			admitted = append(admitted, in)
		}
	}
	names := make([]string, len(admitted))
	for i, in := range admitted {
		names[i] = in.Name
		code, body := p.sendKind(t, in.Kind, in.Method, in.Pattern, viewer, token, admittedForms[in.Name])
		denied(t, "viewer "+in.Name, code, body)
	}
	slices.Sort(names)
	if want := []string{"auth.sign-out", "keys.rebind", "nav.entries", "side.entries", "ui.appearance", "ui.frame.dsh-terminal", "ui.keymap", "ui.shortcuts"}; !slices.Equal(names, want) {
		t.Errorf("the admitted routes are %q, want %q", names, want)
	}
	same("after the viewer's requests")
	// The viewer is still signed in and its stream still delivers.
	p.page(t, "/sessions/shared", viewer)
	say(t, h, vocab.RoleAssistant, "a2", "said after the refusals")
	live.shows(t, "said after the refusals")
	if !live.open() {
		t.Error("the viewer's follow stream ended at a refusal")
	}
	if err := h.Close(bg); err != nil {
		t.Fatal(err)
	}
	journal = p.journal(t, "shared")

	issued := must(p.signIn.Issue(bg, access.Principal{Kind: access.KindShareViewer, ID: "issued"}, time.Hour))
	issuedToken := p.token(t, issued)
	p.ctx.Registry().Remove(sessionshare.Component)
	if slices.ContainsFunc(p.routes.List(), func(in web.Info) bool { return strings.HasPrefix(in.Name, "share.") }) {
		t.Fatal("x.session-share is still loaded")
	}
	dark := maps.Clone(admittedForms["ui.appearance"])
	code, body := p.sendKind(t, web.Action, http.MethodPost, "/ui/appearance", issued, issuedToken, dark)
	denied(t, "a share viewer with x.session-share unloaded", code, body)
	same("after the unload")

	for _, in := range admitted {
		if in.Name == "auth.sign-out" {
			continue
		}
		if code, body := p.sendKind(t, in.Kind, in.Method, in.Pattern, owner, ownerToken, admittedForms[in.Name]); code >= 400 {
			t.Errorf("the owner's %s: %d %s", in.Name, code, body)
		}
	}
	if stored() == preferences {
		t.Error("the owner's requests stored nothing: the comparison above proves nothing")
	}
	if code, body := p.sendKind(t, web.Action, http.MethodPost, auth.SignOutPath, owner, ownerToken, nil); code >= 400 {
		t.Errorf("the owner's sign-out: %d %s", code, body)
	}
}

// journal is every stored column of the session id's row and of its events, in
// order: what the SQLite store holds of it.
func (p *product) journal(t *testing.T, id string) string {
	t.Helper()
	return p.rows(t, `SELECT * FROM sessions WHERE id = ?`, id) +
		p.rows(t, `SELECT e.* FROM events e JOIN sessions s ON s.uid = e.session WHERE s.id = ? ORDER BY e.seq`, id)
}

// rows is every row q answers, a line each; none fails t.
func (p *product) rows(t *testing.T, q string, args ...any) string {
	t.Helper()
	var out strings.Builder
	if err := p.db.ReadTx(bg, func(tx *sql.Tx) error {
		n, err := dump(&out, tx, q, args...)
		if err == nil && n == 0 {
			t.Fatalf("the store holds nothing for %s %v", q, args)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// dump writes q's rows to out, one line each, and answers how many.
func dump(out *strings.Builder, tx *sql.Tx, q string, args ...any) (int, error) {
	rows, err := tx.QueryContext(bg, q, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	n := 0
	for ; rows.Next(); n++ {
		row, into := make([]sql.NullString, len(cols)), make([]any, len(cols))
		for i := range row {
			into[i] = &row[i]
		}
		if err := rows.Scan(into...); err != nil {
			return n, err
		}
		for i, c := range cols {
			fmt.Fprintf(out, "%s=%q ", c, row[i].String)
		}
		out.WriteByte('\n')
	}
	return n, rows.Err()
}

// An expiring share ends the follow stream the viewer is reading, at its time
// and not before, over the composed host; the audit row records expired and the
// viewer's cookie opens nothing afterwards.
//
//dsh:test DH-T-XSHARE-3
func TestExpiryClosesTheViewersFollowStream(t *testing.T) {
	p := bootWeb(t)
	if err := p.session(t, "shared").Close(bg); err != nil {
		t.Fatal(err)
	}
	reg := must(sessionshare.Key.Get(p.ctx))
	ended := make(chan struct{})
	if _, err := sessionshare.Changed.On(p.ctx, func(_ *cordis.Context, sh sessionshare.Share) error {
		if sh.State == sessionshare.Ended {
			close(ended)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sh, inv, err := reg.Create(bg, ownerPeer, sessionshare.CreateRequest{Session: "shared", Lifetime: 5 * time.Second, Acknowledged: true})
	if err != nil {
		t.Fatal(err)
	}
	viewer, _ := p.join(t, inv.URL())

	ctx, cancel := context.WithDeadline(bg, sh.Until.Add(30*time.Second))
	defer cancel()
	req := must(http.NewRequestWithContext(ctx, http.MethodGet, p.origin+"/sessions/shared/live?tab=expiry", nil))
	req.Header.Set("Accept", "text/event-stream")
	req.AddCookie(viewer)
	client := &http.Client{Transport: p.client.Transport}
	resp := must(client.Do(req))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("the viewer's follow stream: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if _, err := resp.Body.Read(make([]byte, 1)); err != nil {
		t.Fatalf("the follow stream sent nothing before the share expired: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	at := time.Now()
	if ctx.Err() != nil {
		t.Fatalf("the follow stream was still open 30s after the share's end at %s", sh.Until)
	}
	if at.Before(sh.Until) {
		t.Errorf("the follow stream closed %s before the share's end", sh.Until.Sub(at))
	}
	// The stream closes before the row is written (the end denies first); the
	// change is raised after.
	select {
	case <-ended:
	case <-ctx.Done():
		t.Fatal("the expired share's end was never raised")
	}
	row := auditRow(t, reg, sh.ID)
	if row.Reason != sessionshare.Expired || row.Ended.Before(sh.Until) || row.StoppedBy != "" {
		t.Errorf("audit row %+v, want ended %q at or after %s by nobody", row, sessionshare.Expired, sh.Until)
	}
	p.refused(t, viewer, true)
	// The browser still holds the cookie then, so its reload is told why.
	if keep := time.Until(viewer.Expires); keep < 30*time.Minute || viewer.MaxAge < int(keep/time.Second) {
		t.Errorf("the viewer's cookie outlives the share by %s, MaxAge %d; want the browser to keep it", keep, viewer.MaxAge)
	}
}

// refused checks that ck's browser is refused the shared session, by a page that
// says the share ended exactly when ended is true.
func (p *product) refused(t *testing.T, ck *http.Cookie, ended bool) {
	t.Helper()
	req := must(http.NewRequest(http.MethodGet, p.origin+"/sessions/shared", nil))
	req.Header.Set("Accept", "text/html")
	req.AddCookie(ck)
	resp := must(p.client.Do(req))
	defer resp.Body.Close()
	body := string(must(io.ReadAll(resp.Body)))
	if resp.StatusCode != http.StatusUnauthorized || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Errorf("the viewer's reload: %d %s, want a 401 page", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if got := strings.Contains(body, "This share has ended."); got != ended {
		t.Errorf("the viewer's reload says the share ended: %v, want %v:\n%s", got, ended, body)
	}
}

// The browser of a stopped share is told that it ended. A viewer the host signed
// out of a live share, and a cookie this host never issued, get the plain refusal.
//
//dsh:test DH-T-XSHARE-3
func TestAnEndedShareSaysSo(t *testing.T) {
	p := bootWeb(t)
	if err := p.session(t, "shared").Close(bg); err != nil {
		t.Fatal(err)
	}
	owner, ownerToken := p.signInOwner(t)
	stopped, _ := p.join(t, p.create(t, "/sessions/shared/shares", owner, ownerToken))
	reg := must(sessionshare.Key.Get(p.ctx))
	id := reg.List("shared")[0].ID
	if code, body := p.send(t, http.MethodDelete, "/sessions/shared/shares/"+string(id), owner, ownerToken); code != http.StatusNoContent {
		t.Fatalf("stop: %d %s", code, body)
	}
	p.refused(t, stopped, true)

	left, _ := p.join(t, p.create(t, "/sessions/shared/shares", owner, ownerToken))
	viewing := reg.List("shared")[0].Principal()
	if n, err := p.signIn.SignOutPrincipals(bg, viewing.Kind, viewing.ID); n != 1 || err != nil {
		t.Fatalf("signing the viewer out: %d, %v", n, err)
	}
	p.refused(t, left, false)
	p.refused(t, &http.Cookie{Name: stopped.Name, Value: left.Value + "x"}, false)
	p.refused(t, &http.Cookie{Name: owner.Name, Value: stopped.Value}, false)
}

// files is the content of every configuration layer and journal file under the
// product's root.
func (p *product) files(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := filepath.WalkDir(p.root, func(name string, d os.DirEntry, err error) error {
		// The runtime records under run/ are the host's own, renewed as it runs.
		if d != nil && d.IsDir() && d.Name() == "run" {
			return filepath.SkipDir
		}
		if err != nil || d.IsDir() || !slices.Contains([]string{".yml", ".yaml", ".toml", ".json", ".jsonl"}, filepath.Ext(name)) {
			return err
		}
		b, err := os.ReadFile(name)
		out[name] = string(b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("no configuration file under the product's root")
	}
	return out
}

// ViewerOps are ViewerRole's actions, sorted.
func ViewerOps() []string {
	ops := slices.Clone(sessionshare.ViewerRole().Actions)
	slices.Sort(ops)
	return ops
}

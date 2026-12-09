package sessionshare_test

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/sessionshare"
)

var update = flag.Bool("update", false, "rewrite testdata/viewer_access.golden")

// viewerGolden is the committed viewer access table (M5-TC-42).
const viewerGolden = "testdata/viewer_access.golden"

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
	origin string
	signIn auth.Service
	client *http.Client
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
	}, cordis.WithInject(listen.Key.Name(), web.Key.Name(), auth.Key.Name(), session.Key.Name(), sessionshare.Key.Name()))}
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
	p := &product{ctx: <-captured}
	l := must(listen.Key.Get(p.ctx))
	p.origin = l.Origin()
	p.routes = must(web.Key.Get(p.ctx))
	p.signIn = must(auth.Key.Get(p.ctx))
	p.client = &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	t.Cleanup(p.client.CloseIdleConnections)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("host log:\n%s", stderr.String())
		}
	})
	return p
}

// send is one request as cookie; a state-changing one carries the caller's form
// token and comes from the origin. It answers the status and the body.
func (p *product) send(t *testing.T, method, path string, cookie *http.Cookie, token string) (int, string) {
	t.Helper()
	return p.sendKind(t, web.Page, method, path, cookie, token)
}

// sendKind is send for a route of kind: an Upload carries a multipart body with
// one file, so the request reaches the access decision.
func (p *product) sendKind(t *testing.T, kind web.Kind, method, path string, cookie *http.Cookie, token string) (int, string) {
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
		body = strings.NewReader(url.Values{web.TokenField: {token}}.Encode())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req := must(http.NewRequestWithContext(ctx, method, p.origin+path, body))
	if body != nil {
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Origin", p.origin)
	}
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
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<12))
	return resp.StatusCode, string(b)
}

func (p *product) token(t *testing.T, cookie *http.Cookie) string {
	t.Helper()
	_, b := p.send(t, http.MethodGet, "/probe", cookie, "")
	return b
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

// M5-TC-42: over the composed web product, a share-viewer is allowed exactly
// the routes of the viewer operations on its shared session; every other
// registered route that is not public answers it 403, every route of another
// session too, and an upload the shared transcript never referenced is not
// served. The table is testdata/viewer_access.golden.
//
//dsh:test DH-T-XSHARE-3
func TestViewerAccessOverEveryRegisteredRoute(t *testing.T) {
	p := bootWeb(t)
	sessions := must(session.Key.Get(p.ctx))
	for _, id := range []session.ID{"shared", "other"} {
		h, err := sessions.Create(context.Background(), nil, session.CreateOptions{Header: session.Header{ID: string(id), Cwd: t.TempDir()}})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	resp := must(p.client.Get(must(p.signIn.Mint())))
	resp.Body.Close()
	var owner *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == auth.CookieName(p.origin) {
			owner = &http.Cookie{Name: ck.Name, Value: ck.Value}
		}
	}
	if owner == nil {
		t.Fatalf("owner sign-in: %d set no cookie", resp.StatusCode)
	}
	ownerToken := p.token(t, owner)

	// The owner's workspace: a viewer is refused on it, not told it is unknown.
	wform := url.Values{web.TokenField: {ownerToken}, "path": {t.TempDir()}}
	wreq := must(http.NewRequest(http.MethodPost, p.origin+"/workspaces", strings.NewReader(wform.Encode())))
	wreq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	wreq.Header.Set("Origin", p.origin)
	wreq.Header.Set("Accept", "application/json")
	wreq.AddCookie(owner)
	wresp := must(p.client.Do(wreq))
	wbody := must(io.ReadAll(wresp.Body))
	wresp.Body.Close()
	var ws struct{ ID string }
	if wresp.StatusCode != http.StatusOK || json.Unmarshal(wbody, &ws) != nil || ws.ID == "" {
		t.Fatalf("POST /workspaces: %d %s", wresp.StatusCode, wbody)
	}
	wid := ws.ID

	// The owner stages an upload in the shared session and never sends it.
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	_ = mw.WriteField(web.TokenField, ownerToken)
	fw := must(mw.CreateFormFile("file", "staged.txt"))
	_, _ = fw.Write([]byte("never sent"))
	_ = mw.Close()
	up := must(http.NewRequest(http.MethodPost, p.origin+"/sessions/shared/uploads", &mp))
	up.Header.Set("Content-Type", mw.FormDataContentType())
	up.Header.Set("Origin", p.origin)
	up.Header.Set("Accept", "application/json")
	up.AddCookie(owner)
	upResp := must(p.client.Do(up))
	upBody := must(io.ReadAll(upResp.Body))
	upResp.Body.Close()
	staged := regexp.MustCompile(`"ref":"([^"]+)"`).FindStringSubmatch(string(upBody))
	if upResp.StatusCode != http.StatusOK || staged == nil {
		t.Fatalf("upload: %d %s", upResp.StatusCode, upBody)
	}
	if code, _ := p.send(t, http.MethodGet, "/sessions/shared/attachments/"+staged[1], owner, ""); code != http.StatusOK {
		t.Fatalf("the owner reads its staged upload: %d", code)
	}

	form := url.Values{web.TokenField: {ownerToken}, "lifetime": {"60"}, "acknowledged": {"true"}, "requestId": {"sweep"}}
	creq := must(http.NewRequest(http.MethodPost, p.origin+"/sessions/shared/shares", strings.NewReader(form.Encode())))
	creq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	creq.Header.Set("Origin", p.origin)
	creq.Header.Set("Accept", "application/json")
	creq.AddCookie(owner)
	cresp := must(p.client.Do(creq))
	cbody := must(io.ReadAll(cresp.Body))
	cresp.Body.Close()
	invite := regexp.MustCompile(`"invite":"([^"]+)"`).FindStringSubmatch(string(cbody))
	if cresp.StatusCode != http.StatusOK || invite == nil {
		t.Fatalf("share.create: %d %s", cresp.StatusCode, cbody)
	}
	jresp := must(p.client.Get(strings.ReplaceAll(invite[1], `\u0026`, "&")))
	jresp.Body.Close()
	var viewer *http.Cookie
	for _, ck := range jresp.Cookies() {
		if ck.Name == auth.CookieName(p.origin)+"-"+sessionshare.PrincipalKind {
			viewer = &http.Cookie{Name: ck.Name, Value: ck.Value}
		}
	}
	if jresp.StatusCode != http.StatusSeeOther || viewer == nil {
		t.Fatalf("share.join: %d, viewer cookie %v", jresp.StatusCode, viewer)
	}
	viewerToken := p.token(t, viewer)

	if code, _ := p.send(t, http.MethodGet, "/sessions/shared/attachments/"+staged[1], viewer, ""); code != http.StatusNotFound {
		t.Errorf("the viewer reads an upload the transcript never referenced: %d, want 404", code)
	}

	// The rendered surfaces (DH-D-XSHARE-2): the owner's session page carries the
	// badge with its stop control, the panel the exposure statement of exactly
	// the viewer's operations, the share list the audit row; the viewer's page
	// carries the banner and no stop control.
	page := func(path string, ck *http.Cookie) string {
		t.Helper()
		req := must(http.NewRequest(http.MethodGet, p.origin+path, nil))
		req.Header.Set("Accept", "text/html")
		req.AddCookie(ck)
		resp := must(p.client.Do(req))
		defer resp.Body.Close()
		b := must(io.ReadAll(resp.Body))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d", path, resp.StatusCode)
		}
		return string(b)
	}
	if got := page("/sessions/shared", owner); !strings.Contains(got, `class="share-badge"`) || !strings.Contains(got, "data-share-stop=") {
		t.Errorf("the owner's session page has no share badge with a stop control")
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
	if got := page("/shares", owner); !strings.Contains(got, `id="share-audit"`) || !strings.Contains(got, "data-share=") {
		t.Errorf("the share list shows no audit row")
	}
	if got := page("/sessions/shared", viewer); !strings.Contains(got, `id="share-banner"`) || strings.Contains(got, "data-share-stop=") {
		t.Errorf("the viewer's page has no banner, or a stop control")
	}

	named := ViewerOps()
	var lines []string
	// A route every admitted principal may use (signing its own browser out) is
	// requested last: it ends the viewer's browser session.
	list := p.routes.List()
	slices.SortStableFunc(list, func(a, b web.Info) int {
		return cmpBool(a.Access.Kind() == access.RuleAdmitted, b.Access.Kind() == access.RuleAdmitted)
	})
	for _, in := range list {
		public := in.Access.Kind() == access.RulePublic || in.Access.Kind() == access.RuleAdmitted
		for _, sid := range []string{"shared", "other"} {
			if sid == "other" && !slices.Contains(in.Params, "sid") {
				continue
			}
			code, _ := p.sendKind(t, in.Kind, in.Method, path(in.Pattern, sid, wid), viewer, viewerToken)
			got := "403"
			if code != http.StatusForbidden {
				got = "allowed"
			}
			switch {
			case public:
				if sid == "shared" {
					lines = append(lines, fmt.Sprintf("%s %s %s %s", in.Name, in.Method, in.Pattern, in.Access.Kind()))
				}
				continue
			case sid == "shared" && slices.Contains(named, in.Name) && in.Name != sessionshare.OpSessionAttachment:
				if got != "allowed" {
					t.Errorf("viewer %s %s on its session: %d, want allowed", in.Method, in.Pattern, code)
				}
			case sid == "shared" && in.Name == sessionshare.OpSessionAttachment:
				// The unknown ref is 404 past the access check.
				if code != http.StatusNotFound {
					t.Errorf("viewer %s %s: %d, want 404 (an unreferenced ref)", in.Method, in.Pattern, code)
				}
			default:
				if code != http.StatusForbidden {
					t.Errorf("viewer %s %s on session %s: %d, want 403", in.Method, in.Pattern, sid, code)
				}
			}
			lines = append(lines, fmt.Sprintf("%s %s %s %s:%s", in.Name, in.Method, in.Pattern, sid, got))
		}
	}
	slices.Sort(lines)
	text := "# M5-TC-42: the share-viewer over every registered route of the composed web product\n" +
		"# (shared: its session; other: another session; public: no principal needed;\n# admitted: any signed-in principal on its own state only: its sign-out, keymap and preferences)\n" +
		"# viewer operations: " + strings.Join(named, " ") + "\n" + strings.Join(lines, "\n") + "\n"
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(viewerGolden, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(viewerGolden)
	if err != nil {
		t.Fatalf("%v (run with -update to write it)", err)
	}
	if got := strings.ReplaceAll(string(want), "\r\n", "\n"); got != text {
		t.Errorf("the viewer access table differs from %s:\n%s", viewerGolden, text)
	}
}

func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

// ViewerOps are ViewerRole's actions, sorted.
func ViewerOps() []string {
	ops := slices.Clone(sessionshare.ViewerRole().Actions)
	slices.Sort(ops)
	return ops
}

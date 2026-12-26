package builtin_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// catalogueLayer is the user layer of the DH-S-23 process proofs: the keyless
// llm.replay route over scenario, the attachment store, and a two-entry model
// catalogue (C87) whose entries both name that route. The standard preset loses
// its tools, so a replayed turn ends on its one reply.
func catalogueLayer(t *testing.T, scenario, requests string) string {
	t.Helper()
	return fmt.Sprintf(`- insert:
    - id: replay
      name: llm.replay
      config:
        scenario: %s
        requests: %s
        route: replay
        model: replay
    - id: attach
      name: storage.attachments
    - id: catalogue
      name: llm.catalogue
      config:
        default: vendor/model-a
        entries:
          - {id: vendor/model-a, route: replay, model: replay, wire: anthropic-messages, displayName: Model A, contextWindow: 200000, images: {maxImages: 4, maxBytes: 8388608, maxEdge: 4096}}
          - {id: vendor/model-b, route: replay, model: replay, wire: openai-chat, displayName: Model B, contextWindow: 8000}
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
`, jsonQuote(t, scenario), jsonQuote(t, requests))
}

// noisePNG is a PNG of random pixels at least min bytes long: noise does not
// compress, so its size is close to width*height*4.
func noisePNG(t *testing.T, min int) []byte {
	t.Helper()
	side := 1
	for side*side*4 < min+min/8 {
		side++
	}
	r := rand.New(rand.NewPCG(23, 13))
	img := image.NewNRGBA(image.Rect(0, 0, side, side))
	for i := range img.Pix {
		img.Pix[i] = byte(r.Uint32())
	}
	img.Set(0, 0, color.NRGBA{A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	if b.Len() < min {
		t.Fatalf("the noise PNG is %d bytes, want at least %d", b.Len(), min)
	}
	return b.Bytes()
}

// DH-S-23 23.13 (H-2, H-3; service:dsh-process): the release dsh serving the
// SDK over stdio on a temp home refuses the inexact route vendor/model- with
// llm/unknown-route, and admits a 2 MB inline PNG sent with vendor/model-a: the
// home's blob store holds the image once, under one name, and the session's
// stored log (modernc SQLite) references that one blob.
func TestReleaseSDKCatalogueAndInlineImage(t *testing.T) {
	root := t.TempDir()
	h := temphome.New(t)
	requests := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(requests, ".keep"), "")
	temphome.UserLayer(t, h.Root(), catalogueLayer(t, replayScenario(t, root), requests))
	work := filepath.Join(root, "work")
	writeFile(t, filepath.Join(work, ".keep"), "")

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var stderr syncBuffer
	c, err := sdk.Start(ctx, sdk.Options{Bin: dshbin.Path(t), Home: h.Root(), Dir: work, Stderr: &stderr,
		Env: releaseHome(root, "DSH_HOME="+h.Root()), ClientInfo: protocol.Implementation{Name: "dh-s-23", Version: "1"}})
	if err != nil {
		t.Fatalf("start: %v\nstderr:\n%s", err, stderr.String())
	}
	closed := false
	defer func() {
		if !closed {
			_ = c.Close(context.WithoutCancel(ctx))
		}
	}()
	if !c.Info().Capabilities.Images {
		t.Errorf("initialize reports no image capability: %+v", c.Info().Capabilities)
	}

	if _, err := c.Create(ctx, sdk.CreateOptions{Cwd: work, Model: &protocol.ModelRoute{Provider: "vendor/model-"}}); err == nil || !strings.Contains(err.Error(), "unknown-route") {
		t.Fatalf("Create(vendor/model-) = %v, want llm/unknown-route\nstderr:\n%s", err, stderr.String())
	}
	s, err := c.Create(ctx, sdk.CreateOptions{Cwd: work, Model: &protocol.ModelRoute{Provider: "vendor/model-a"}})
	if err != nil {
		t.Fatalf("Create(vendor/model-a): %v\nstderr:\n%s", err, stderr.String())
	}
	data := noisePNG(t, 2<<20)
	// Run, not Prompt: Prompt returns on admission, and the Close below then
	// disposed the turn wherever it had got to, so whether the stored log held
	// the turn's user message (a second row citing the image) was a race.
	if _, err := s.Run(ctx, sdk.Input{Content: []protocol.ContentBlock{
		{Type: "text", Text: "describe the image"},
		{Type: "image", MimeType: "image/png", Name: "big.png", Data: base64.StdEncoding.EncodeToString(data)},
	}}); err != nil {
		t.Fatalf("Run with a %d-byte inline PNG: %v\nstderr:\n%s", len(data), err, stderr.String())
	}
	if err := c.Close(ctx); err != nil {
		t.Logf("close: %v", err)
	}
	closed = true

	blobs := filepath.Join(h.Root(), "blobs", "v1")
	names := regularFiles(t, filepath.Join(blobs, attachments.NamesDir))
	if len(names) != 1 || filepath.Base(names[0]) != "big.png" {
		t.Fatalf("the attachment names are %v, want one big.png", names)
	}
	digest := filepath.Base(filepath.Dir(names[0]))
	var objects []string
	for _, p := range regularFiles(t, blobs) {
		if !strings.HasPrefix(p, filepath.Join(blobs, attachments.NamesDir)+string(filepath.Separator)) {
			objects = append(objects, p)
		}
	}
	if len(objects) != 1 || !strings.Contains(objects[0], digest) {
		t.Errorf("the blob store holds %v, want the one object %s", objects, digest)
	}
	// The finished turn cites the one blob from exactly two rows, each by
	// reference: the inbox's admission of the message and the turn's user
	// message. No row carries the image's bytes inline.
	inline := base64.StdEncoding.EncodeToString(data[:96])
	var refs []string
	for _, line := range sessionLog(t, home.New(h.Root()), s.ID) {
		if strings.Contains(line, inline) {
			t.Errorf("a stored row carries the image inline: %.300s", line)
		}
		if strings.Contains(line, digest) {
			refs = append(refs, line)
		}
	}
	ref := `\"media_type\":\"image/png\",\"ref\":\"file:` + digest + `\"`
	if len(refs) != 2 || !strings.Contains(refs[0], `"type":"agent/inbox/spliced"`) || !strings.Contains(refs[1], `"type":"user/message"`) ||
		!strings.Contains(refs[0], ref) || !strings.Contains(refs[1], ref) {
		t.Errorf("the session's stored rows referencing blob %s are %q, want its inbox admission and its user message, each citing it as an image/png ref", digest, refs)
	}
}

// syncBuffer is a bytes.Buffer safe for the child's stderr writer and the test.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// shortTB roots temp directories in a short directory of their own.
type shortTB struct{ testing.TB }

func (t shortTB) TempDir() string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dsh23")
	if err != nil {
		t.Fatalf("short temp dir: %v", err)
	}
	t.Cleanup(func() {
		// A just-stopped dsh (or, on Windows, a scanner) may still hold a file.
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for range 40 {
			if os.RemoveAll(dir) == nil {
				return
			}
			<-tick.C
		}
	})
	return dir
}

// removeHome removes the home dir when the test ends, waiting up to a minute for
// it: Windows may release a stopped dsh's hold on dsh.db later than the two
// seconds temphome allows. Call it right after temphome.New and before anything
// starts on the home, so it runs after the host is stopped and before temphome's
// own check (P-222 (3)).
func removeHome(t testing.TB, dir string) {
	t.Helper()
	t.Cleanup(func() {
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		deadline := time.NewTimer(time.Minute)
		defer deadline.Stop()
		for {
			err := os.RemoveAll(dir)
			if err == nil {
				return
			}
			select {
			case <-deadline.C:
				t.Errorf("the home %s is still held after a minute: %v", dir, err)
				return
			case <-tick.C:
			}
		}
	})
}

// A home whose dsh.db is held for 4 s after the test's body, longer than
// temphome waits, is still removed and fails nothing.
func TestRemoveHomeWaitsForAHeldDatabase(t *testing.T) {
	var root string
	held := false
	released := make(chan error, 1)
	t.Run("held", func(t *testing.T) {
		h := temphome.New(t)
		root = h.Root()
		removeHome(t, h.Root())
		f, err := os.Create(h.DB())
		if err != nil {
			t.Fatal(err)
		}
		// Registered last, so it runs first: the 4 s start as the body ends.
		t.Cleanup(func() {
			time.AfterFunc(4*time.Second, func() { released <- f.Close() })
		})
		held = true
	})
	if !held {
		return // The subtest failed before it held the file: nothing will be released.
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("the home %s survives its test (%v)", root, err)
	}
	if err := <-released; err != nil {
		t.Errorf("release dsh.db: %v", err)
	}
}

// launchLink is the sign-in link dsh web prints on its terminal.
var (
	launchLink = regexp.MustCompile(`https?://[^\s"'<>]+/\?token=[A-Za-z0-9_\-]+`)
	formToken  = regexp.MustCompile(`name="_token" value="([^"]+)"`)
)

// webClient is a loopback HTTP client signed in to one dsh web.
type webClient struct {
	t       *testing.T
	origin  string
	token   string
	cookies []*http.Cookie
	c       *http.Client
}

func (w *webClient) do(method, path string, form url.Values) (int, string) {
	w.t.Helper()
	var body io.Reader
	if form != nil {
		form.Set("_token", w.token)
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, w.origin+path, body)
	if err != nil {
		w.t.Fatal(err)
	}
	if path != "/" {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("Accept-Language", "en")
	for _, c := range w.cookies {
		req.AddCookie(c)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", w.origin)
	}
	resp, err := w.c.Do(req)
	if err != nil {
		w.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// DH-S-23 23.13 (H-5; service:dsh-process, service:loopback-http): the release
// dsh web on a loopback port, with two catalogue routes, lists exactly the
// catalogue, answers PUT /sessions/{sid}/model with an unknown id 400 naming
// the id, and takes a catalogued id.
func TestReleaseWebServesTheCatalogue(t *testing.T) {
	root := t.TempDir()
	// dsh web binds its control socket under <home>/run: a home under a short
	// directory keeps that path inside the 108-byte Unix socket address limit.
	h := temphome.New(shortTB{t})
	removeHome(t, h.Root())
	requests := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(requests, ".keep"), "")
	temphome.UserLayer(t, h.Root(), catalogueLayer(t, replayScenario(t, root), requests))
	// The link is for this client alone: the host hands none to a desktop browser.
	temphome.Layer(t, h.Root(), "web", "- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n")
	work := filepath.Join(root, "work")
	writeFile(t, filepath.Join(work, ".keep"), "")

	host := launcher.Spawn(t, launcher.Program{
		Argv: []string{dshbin.Program(t, web.TermHost), dshbin.Path(t), "--home", h.Root(), "web", "--port", "0", "--no-open"},
		Env:  releaseHome(root, "DSH_HOME="+h.Root()),
	})
	link := ""
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	deadline := time.NewTimer(2 * time.Minute)
	defer deadline.Stop()
	for waiting := true; waiting; {
		if link = launchLink.FindString(host.Stderr.String() + host.Stdout.String()); link != "" {
			break
		}
		select {
		case <-host.Process.Exited():
			t.Fatalf("dsh web exited before printing a launch link:\n%s\n%s", host.Stdout.String(), host.Stderr.String())
		case <-deadline.C:
			waiting = false
		case <-tick.C:
		}
	}
	if link == "" {
		t.Fatalf("dsh web printed no launch link:\n%s", host.Stderr.String())
	}
	origin, _, _ := strings.Cut(link, "/?token=")
	if !strings.HasPrefix(origin, "http://127.0.0.1:") {
		t.Fatalf("dsh web listens on %s, not IPv4 loopback", origin)
	}
	w := &webClient{t: t, origin: origin, c: &http.Client{Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	resp, err := w.c.Get(link)
	if err != nil {
		t.Fatalf("sign in: %v", err)
	}
	resp.Body.Close()
	// The sign-in cookie is Secure; a browser sends it to a loopback origin
	// over http, Go's cookie jar does not, so the client carries it itself.
	w.cookies = resp.Cookies()
	if len(w.cookies) == 0 {
		t.Fatalf("sign in (%d) set no cookie", resp.StatusCode)
	}
	code, page := w.do(http.MethodGet, "/", nil)
	m := formToken.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("the signed-in page (%d) carries no form token:\n%s", code, page)
	}
	w.token = m[1]

	code, body := w.do(http.MethodGet, "/models", nil)
	var list struct {
		Default string `json:"default"`
		Models  []struct {
			ID, DisplayName, Model, Wire string
			ContextWindow                int
			Images                       bool
		} `json:"models"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(body), &list) != nil {
		t.Fatalf("GET /models: %d %s", code, body)
	}
	got := fmt.Sprintf("%s|%+v", list.Default, list.Models)
	want := "vendor/model-a|[{ID:vendor/model-a DisplayName:Model A Model:replay Wire:anthropic-messages ContextWindow:200000 Images:true} " +
		"{ID:vendor/model-b DisplayName:Model B Model:replay Wire:openai-chat ContextWindow:8000 Images:false}]"
	if got != want {
		t.Errorf("GET /models = %s\nwant the catalogue %s", got, want)
	}

	code, body = w.do(http.MethodPost, "/workspaces", url.Values{"path": {work}})
	var ws struct{ ID string }
	if code != http.StatusOK || json.Unmarshal([]byte(body), &ws) != nil || ws.ID == "" {
		t.Fatalf("POST /workspaces: %d %s", code, body)
	}
	code, body = w.do(http.MethodPost, "/sessions", url.Values{"workspace": {ws.ID}, "requestId": {"dh-s-23"}})
	var created struct{ Session string }
	if code != http.StatusOK || json.Unmarshal([]byte(body), &created) != nil || created.Session == "" {
		t.Fatalf("POST /sessions: %d %s", code, body)
	}
	path := "/sessions/" + url.PathEscape(created.Session) + "/model"
	code, body = w.do(http.MethodPut, path, url.Values{"model": {"vendor/model-"}})
	var p struct{ Code, Detail string }
	_ = json.Unmarshal([]byte(body), &p)
	if code != http.StatusBadRequest || !strings.Contains(p.Detail, strconv.Quote("vendor/model-")) {
		t.Errorf("PUT model vendor/model-: %d %s, want 400 naming the id", code, body)
	}
	if code, body = w.do(http.MethodPut, path, url.Values{"model": {"vendor/model-b"}}); code != http.StatusOK {
		t.Errorf("PUT model vendor/model-b: %d %s, want 200", code, body)
	}
	if _, err := os.Stat(h.DB()); err != nil {
		t.Errorf("the home has no session database: %v", err)
	}
}

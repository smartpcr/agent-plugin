//go:build e2e

package e2e

// Stage provider-held-open-closure-and-storage-guarded-batch (harness:DSH-M4,
// impl.md DH-S-23 steps 23.13 and 23.14). Every scenario runs real processes:
// the release dsh over SDK stdio, the release dsh web on a loopback port, and
// the testhook dsh under dsh-scenario-driver (the DH-E-STORAGE-2 runner) on a
// scratch home. Nothing is skipped.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// phsOuterT is the test running the suite; scenario-scoped TBs wrap it.
var phsOuterT *testing.T

// phsBuildDir holds the binaries built once per suite run.
var phsBuildDir string

const (
	phsStep      = 2 * time.Minute // one driver verb or one SDK call
	phsReady     = time.Minute     // a serve or dsh web becoming reachable
	phsDriverPkg = "./internal/testkit/scenariodriver/cmd/dsh-scenario-driver"
)

// ---------------------------------------------------------------------------
// Scenario-scoped testing.TB: launcher and temphome register cleanups on it,
// which run when the scenario ends; a Fatal becomes the failing step's error.
// ---------------------------------------------------------------------------

type phsFatal struct{}

type phsTB struct {
	testing.TB
	tmp string // when set, TempDir creates under it and registers no cleanup

	mu       sync.Mutex
	cleanups []func()
	errs     []string
}

func (t *phsTB) Helper() {}

func (t *phsTB) Cleanup(f func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, f)
}

// TempDir is short (dsh web binds a Unix socket under its home) and removed
// with retries, since a just-stopped dsh may still hold a file on Windows.
func (t *phsTB) TempDir() string {
	dir, err := os.MkdirTemp(t.tmp, "phs")
	if err != nil {
		t.Fatal(err)
	}
	if t.tmp == "" {
		t.Cleanup(func() { phsRemoveAll(dir) })
	}
	return dir
}

func (t *phsTB) Error(args ...any)            { t.record(fmt.Sprint(args...)) }
func (t *phsTB) Errorf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)) }
func (t *phsTB) Fail()                        { t.record("failed") }
func (t *phsTB) FailNow()                     { t.record("failed"); panic(phsFatal{}) }
func (t *phsTB) Fatal(args ...any)            { t.record(fmt.Sprint(args...)); panic(phsFatal{}) }
func (t *phsTB) Fatalf(f string, args ...any) { t.record(fmt.Sprintf(f, args...)); panic(phsFatal{}) }
func (t *phsTB) Skip(args ...any)             { t.Fatal("skip is not allowed in a required scenario") }
func (t *phsTB) Skipf(f string, args ...any)  { t.Fatal("skip is not allowed in a required scenario") }
func (t *phsTB) SkipNow()                     { t.Fatal("skip is not allowed in a required scenario") }
func (t *phsTB) Skipped() bool                { return false }
func (t *phsTB) Setenv(k, v string)           { t.Fatal("Setenv is not allowed in a godog scenario") }
func (t *phsTB) Failed() bool                 { t.mu.Lock(); defer t.mu.Unlock(); return len(t.errs) > 0 }
func (t *phsTB) record(msg string)            { t.mu.Lock(); defer t.mu.Unlock(); t.errs = append(t.errs, msg) }

func (t *phsTB) err() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(t.errs, "; "))
}

func (t *phsTB) close() {
	t.mu.Lock()
	cs := t.cleanups
	t.cleanups = nil
	t.mu.Unlock()
	for i := len(cs) - 1; i >= 0; i-- {
		cs[i]()
	}
}

func phsRemoveAll(dir string) {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for range 40 {
		if os.RemoveAll(dir) == nil {
			return
		}
		<-tick.C
	}
}

// phsTry runs f, turning a Fatal of tb into an error.
func phsTry(tb *phsTB, f func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(phsFatal); !ok {
				panic(r)
			}
			err = tb.err()
		}
	}()
	if err := f(); err != nil {
		return err
	}
	return tb.err()
}

// ---------------------------------------------------------------------------
// Builds, once per suite run.
// ---------------------------------------------------------------------------

var (
	phsBuildMu sync.Mutex
	phsBuilt   = map[string]string{}
)

// phsBuild builds pkg of the harness module with tags once per suite run and
// verifies the binary's embedded build tags.
func phsBuild(pkg string, tags ...string) (string, error) {
	phsBuildMu.Lock()
	defer phsBuildMu.Unlock()
	key := pkg + "|" + strings.Join(tags, ",")
	if p, ok := phsBuilt[key]; ok {
		return p, nil
	}
	mod, err := dshbin.ModuleDir()
	if err != nil {
		return "", err
	}
	tb := &phsTB{TB: phsOuterT, tmp: phsBuildDir}
	var p string
	if err := phsTry(tb, func() error {
		p = launcher.Build(tb, mod, pkg, tags...)
		return nil
	}); err != nil {
		return "", err
	}
	if err := dshbin.Verify(p, tags); err != nil {
		return "", err
	}
	phsBuilt[key] = p
	return p, nil
}

// ---------------------------------------------------------------------------
// Shared fixtures: the catalogue layer over the keyless llm.replay route.
// ---------------------------------------------------------------------------

func phsWrite(path, text string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o600)
}

func phsQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// phsReplayScenario writes an llm.replay scenario of one "noted" reply.
func phsReplayScenario(dir string) (string, error) {
	sc := filepath.Join(dir, "scenario")
	if err := phsWrite(filepath.Join(sc, "scenario.json"), `{"profile":"headless","input":"hello","recording":"authored","route":"replay","model":"replay"}`+"\n"); err != nil {
		return "", err
	}
	return sc, phsWrite(filepath.Join(sc, "session.jsonl"),
		`{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}`+"\n"+
			`{"seq":0,"time":"<time>","type":"assistant/message","pv":4,"op":1,"data":"{\"message\":{\"blocks\":[{\"kind\":\"text\",\"text\":{\"text\":\"noted\"}}],\"id\":\"<msg:1>\",\"role\":\"assistant\"},\"request_digest\":\"<digest:1>\",\"served_by\":\"replay\"}"}`+"\n")
}

// phsCatalogueLayer is the user layer: llm.replay, the attachment store and a
// two-entry llm.catalogue whose entries name the replay route; the standard
// preset loses its tools, so a turn ends on its one reply.
func phsCatalogueLayer(scenario, requests, a, b, def string) string {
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
        default: %s
        entries:
          - {id: %s, route: replay, model: replay, wire: anthropic-messages, displayName: Model A, contextWindow: 200000, images: {maxImages: 4, maxBytes: 8388608, maxEdge: 4096}}
          - {id: %s, route: replay, model: replay, wire: openai-chat, displayName: Model B, contextWindow: 8000}
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
`, phsQuote(scenario), phsQuote(requests), phsQuote(def), phsQuote(a), phsQuote(b))
}

// phsReleaseEnv points every per-user config root into dir and blanks the
// credentials, so the release dsh reads nothing of the gate host's user.
func phsReleaseEnv(dir string, extra ...string) []string {
	var env []string
	for _, n := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"} {
		env = append(env, n+"="+filepath.Join(dir, strings.ToLower(n)))
	}
	for _, n := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN"} {
		env = append(env, n+"=")
	}
	return append(env, extra...)
}

// phsCatalogueHome writes a temp home with the catalogue layer and a workspace.
func (s *phsState) phsCatalogueHome(a, b, def string) error {
	s.root = s.t.TempDir()
	s.home = temphome.New(s.t)
	requests := filepath.Join(s.root, "requests")
	if err := phsWrite(filepath.Join(requests, ".keep"), ""); err != nil {
		return err
	}
	sc, err := phsReplayScenario(s.root)
	if err != nil {
		return err
	}
	temphome.UserLayer(s.t, s.home.Root(), phsCatalogueLayer(sc, requests, a, b, def))
	s.work = filepath.Join(s.root, "work")
	return phsWrite(filepath.Join(s.work, ".keep"), "")
}

func phsRegularFiles(dir string) ([]string, error) {
	var got []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.Type().IsRegular() {
			got = append(got, p)
		}
		return nil
	})
	return got, err
}

// phsBlobObjects are the home's blob object files (not the name links).
func phsBlobObjects(root string) ([]string, error) {
	blobs := filepath.Join(root, "blobs", "v1")
	all, err := phsRegularFiles(blobs)
	if err != nil {
		return nil, err
	}
	names := filepath.Join(blobs, attachments.NamesDir) + string(filepath.Separator)
	var out []string
	for _, p := range all {
		if !strings.HasPrefix(p, names) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, nil
}

func phsSessionLog(h home.Layout, session string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st, err := sqlite.Open(ctx, h.DB())
	if err != nil {
		return nil, err
	}
	var log bytes.Buffer
	err = st.Export(ctx, &log, session, sqlite.ExportOptions{})
	if cerr := st.Close(ctx); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimSpace(log.String()), "\n"), nil
}

// phsNoisePNG is a PNG of random pixels at least min bytes long.
func phsNoisePNG(min int) ([]byte, error) {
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
		return nil, err
	}
	if b.Len() < min {
		return nil, fmt.Errorf("the noise PNG is %d bytes, want at least %d", b.Len(), min)
	}
	return b.Bytes(), nil
}

type phsSyncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *phsSyncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *phsSyncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// ---------------------------------------------------------------------------
// State
// ---------------------------------------------------------------------------

type phsState struct {
	t    *phsTB
	root string
	home home.Layout
	work string

	// SDK scenario.
	client    *sdk.Harness
	stderr    phsSyncBuffer
	inexact   error
	session   string
	pngDigest string

	// Web scenario.
	webHost  *launcher.Host
	wc       *phsWebClient
	catA     string
	catB     string
	listCode int
	listBody string
	putPath  string
	putCode  int
	putBody  string

	// STORAGE-2 scenario.
	dsh, driver string
	serves      []*launcher.Host
	serve       *launcher.Host
	bystander   string
	byEvents    store.Seq
	before      phsListing
	parent      string
	fork        string
	sent        string
	firstImages []string
	orphan      string
}

func (s *phsState) guard(f func() error) error { return phsTry(s.t, f) }

// ---------------------------------------------------------------------------
// Scenario: SDK refuses an inexact route and admits an inline image
// ---------------------------------------------------------------------------

func (s *phsState) sdkServing(a, b string) error {
	return s.guard(func() error {
		bin, err := phsBuild(dshbin.DshPackage)
		if err != nil {
			return err
		}
		if err := s.phsCatalogueHome(a, b, a); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), phsReady)
		defer cancel()
		c, err := sdk.Start(ctx, sdk.Options{Bin: bin, Home: s.home.Root(), Dir: s.work, Stderr: &s.stderr,
			Env: phsReleaseEnv(s.root, "DSH_HOME="+s.home.Root()), ClientInfo: protocol.Implementation{Name: "phs-e2e", Version: "1"}})
		if err != nil {
			return fmt.Errorf("start the SDK: %v\nstderr:\n%s", err, s.stderr.String())
		}
		s.client = c
		if !c.Info().Capabilities.Images {
			return fmt.Errorf("initialize reports no image capability: %+v", c.Info().Capabilities)
		}
		return nil
	})
}

func (s *phsState) startWithRoute(route string) error {
	ctx, cancel := context.WithTimeout(context.Background(), phsStep)
	defer cancel()
	ses, err := s.client.Create(ctx, sdk.CreateOptions{Cwd: s.work, Model: &protocol.ModelRoute{Provider: route}})
	if err == nil {
		return fmt.Errorf("Create(%s) started session %s, want a refusal", route, ses.ID)
	}
	s.inexact = err
	return nil
}

func (s *phsState) startAndPromptPNG(route, name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), phsStep)
	defer cancel()
	ses, err := s.client.Create(ctx, sdk.CreateOptions{Cwd: s.work, Model: &protocol.ModelRoute{Provider: route}})
	if err != nil {
		return fmt.Errorf("Create(%s): %v\nstderr:\n%s", route, err, s.stderr.String())
	}
	s.session = ses.ID
	data, err := phsNoisePNG(2 << 20)
	if err != nil {
		return err
	}
	// Run, not Prompt: Prompt returns once the input is queued, and a close
	// before the turn starts leaves only the inbox row in the log.
	if _, err := ses.Run(ctx, sdk.Input{Content: []protocol.ContentBlock{
		{Type: "text", Text: "describe the image"},
		{Type: "image", MimeType: "image/png", Name: name, Data: base64.StdEncoding.EncodeToString(data)},
	}}); err != nil {
		return fmt.Errorf("Run with a %d-byte inline PNG: %v\nstderr:\n%s", len(data), err, s.stderr.String())
	}
	// Close so the log is durable and the home is free for the store reads.
	err = s.client.Close(ctx)
	s.client = nil
	if err != nil {
		s.t.Logf("close: %v", err)
	}
	return nil
}

func (s *phsState) firstStartFails(code string) error {
	if s.inexact == nil || !strings.Contains(s.inexact.Error(), code) {
		return fmt.Errorf("the inexact start failed with %v, want %s", s.inexact, code)
	}
	return nil
}

func (s *phsState) blobStoreHoldsOne(name string) error {
	blobs := filepath.Join(s.home.Root(), "blobs", "v1")
	names, err := phsRegularFiles(filepath.Join(blobs, attachments.NamesDir))
	if err != nil {
		return err
	}
	if len(names) != 1 || filepath.Base(names[0]) != name {
		return fmt.Errorf("the attachment names are %v, want one %s", names, name)
	}
	s.pngDigest = filepath.Base(filepath.Dir(names[0]))
	objects, err := phsBlobObjects(s.home.Root())
	if err != nil {
		return err
	}
	if len(objects) != 1 || !strings.Contains(objects[0], s.pngDigest) {
		return fmt.Errorf("the blob store holds %v, want the one object %s", objects, s.pngDigest)
	}
	return nil
}

func (s *phsState) logReferencesOneBlob(mime string) error {
	lines, err := phsSessionLog(s.home, s.session)
	if err != nil {
		return err
	}
	// A prompt that reaches the session before its turn starts is also recorded
	// as an agent/inbox/spliced row naming the same reference, so the check is
	// on the one blob and the one user message, not on the number of rows.
	var refs, messages []string
	for _, l := range lines {
		for _, m := range phsFileRef.FindAllStringSubmatch(l, -1) {
			if !slices.Contains(refs, m[1]) {
				refs = append(refs, m[1])
			}
		}
		if strings.Contains(l, `"type":"user/message"`) && strings.Contains(l, s.pngDigest) {
			messages = append(messages, l)
		}
	}
	if !slices.Equal(refs, []string{s.pngDigest}) {
		return fmt.Errorf("the stored log of %s references blobs %v, want only %s", s.session, refs, s.pngDigest)
	}
	if len(messages) != 1 || strings.Count(messages[0], s.pngDigest) != 1 || !strings.Contains(messages[0], mime) {
		return fmt.Errorf("the user messages of %s referencing blob %s are %q, want one %s image row", s.session, s.pngDigest, messages, mime)
	}
	return nil
}

var phsFileRef = regexp.MustCompile(`file:([0-9a-f]{64})`)

// ---------------------------------------------------------------------------
// Scenario: Web host serves the catalogue
// ---------------------------------------------------------------------------

var (
	phsLaunchLink = regexp.MustCompile(`https?://[^\s"'<>]+/\?token=[A-Za-z0-9_\-]+`)
	phsFormToken  = regexp.MustCompile(`name="_token" value="([^"]+)"`)
)

type phsWebClient struct {
	origin  string
	token   string
	cookies []*http.Cookie
	c       *http.Client
}

func (w *phsWebClient) do(method, path string, form url.Values) (int, string, error) {
	var body io.Reader
	if form != nil {
		form.Set("_token", w.token)
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, w.origin+path, body)
	if err != nil {
		return 0, "", err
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
		return 0, "", fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

func (s *phsState) webServing(a, b, def string) error {
	return s.guard(func() error {
		bin, err := phsBuild(dshbin.DshPackage)
		if err != nil {
			return err
		}
		term, err := phsBuild(web.TermHost)
		if err != nil {
			return err
		}
		if err := s.phsCatalogueHome(a, b, def); err != nil {
			return err
		}
		s.catA, s.catB = a, b
		temphome.Layer(s.t, s.home.Root(), "web", "- id: host.launch\n  name: host.launch\n  merge:\n    open: false\n")
		s.webHost = launcher.Spawn(s.t, launcher.Program{
			Argv: []string{term, bin, "--home", s.home.Root(), "web", "--port", "0", "--no-open"},
			Env:  phsReleaseEnv(s.root, "DSH_HOME="+s.home.Root()),
		})
		return nil
	})
}

func (s *phsState) clientSignedIn() error {
	link := ""
	deadline := time.Now().Add(phsReady)
	for link == "" {
		link = phsLaunchLink.FindString(s.webHost.Stderr.String() + s.webHost.Stdout.String())
		if link != "" {
			break
		}
		if s.webHost.Await(100 * time.Millisecond) {
			return fmt.Errorf("dsh web exited before printing a launch link:\n%s\n%s", s.webHost.Stdout.String(), s.webHost.Stderr.String())
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("dsh web printed no launch link within %s:\n%s", phsReady, s.webHost.Stderr.String())
		}
	}
	origin, _, _ := strings.Cut(link, "/?token=")
	if !strings.HasPrefix(origin, "http://127.0.0.1:") {
		return fmt.Errorf("dsh web listens on %s, not IPv4 loopback", origin)
	}
	w := &phsWebClient{origin: origin, c: &http.Client{Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	resp, err := w.c.Get(link)
	if err != nil {
		return fmt.Errorf("sign in: %v", err)
	}
	resp.Body.Close()
	// The sign-in cookie is Secure; Go's jar does not send it over http, so the
	// client carries it itself, as a browser does for a loopback origin.
	w.cookies = resp.Cookies()
	if len(w.cookies) == 0 {
		return fmt.Errorf("sign in (%d) set no cookie", resp.StatusCode)
	}
	code, page, err := w.do(http.MethodGet, "/", nil)
	if err != nil {
		return err
	}
	m := phsFormToken.FindStringSubmatch(page)
	if m == nil {
		return fmt.Errorf("the signed-in page (%d) carries no form token", code)
	}
	w.token = m[1]
	s.wc = w
	return nil
}

func (s *phsState) getModelList() (err error) {
	s.listCode, s.listBody, err = s.wc.do(http.MethodGet, "/models", nil)
	return err
}

func (s *phsState) createSessionAndPut(model string) error {
	code, body, err := s.wc.do(http.MethodPost, "/workspaces", url.Values{"path": {s.work}})
	if err != nil {
		return err
	}
	var ws struct{ ID string }
	if code != http.StatusOK || json.Unmarshal([]byte(body), &ws) != nil || ws.ID == "" {
		return fmt.Errorf("POST /workspaces: %d %s", code, body)
	}
	code, body, err = s.wc.do(http.MethodPost, "/sessions", url.Values{"workspace": {ws.ID}, "requestId": {"phs-e2e"}})
	if err != nil {
		return err
	}
	var created struct{ Session string }
	if code != http.StatusOK || json.Unmarshal([]byte(body), &created) != nil || created.Session == "" {
		return fmt.Errorf("POST /sessions: %d %s", code, body)
	}
	s.putPath = "/sessions/" + url.PathEscape(created.Session) + "/model"
	s.putCode, s.putBody, err = s.wc.do(http.MethodPut, s.putPath, url.Values{"model": {model}})
	return err
}

func (s *phsState) listEqualsCatalogue(def string) error {
	var list struct {
		Default string `json:"default"`
		Models  []struct {
			ID, DisplayName, Model, Wire string
			ContextWindow                int
			Images                       bool
		} `json:"models"`
	}
	if s.listCode != http.StatusOK || json.Unmarshal([]byte(s.listBody), &list) != nil {
		return fmt.Errorf("GET /models: %d %s", s.listCode, s.listBody)
	}
	got := fmt.Sprintf("%s|%+v", list.Default, list.Models)
	want := fmt.Sprintf("%s|[{ID:%s DisplayName:Model A Model:replay Wire:anthropic-messages ContextWindow:200000 Images:true} "+
		"{ID:%s DisplayName:Model B Model:replay Wire:openai-chat ContextWindow:8000 Images:false}]", def, s.catA, s.catB)
	if got != want {
		return fmt.Errorf("GET /models = %s\nwant the catalogue %s", got, want)
	}
	return nil
}

func (s *phsState) putReturns400Naming(id string) error {
	var p struct{ Code, Detail string }
	_ = json.Unmarshal([]byte(s.putBody), &p)
	if s.putCode != http.StatusBadRequest || !strings.Contains(p.Detail, strconv.Quote(id)) {
		return fmt.Errorf("PUT model %s: %d %s, want 400 naming the id", id, s.putCode, s.putBody)
	}
	return nil
}

func (s *phsState) putKnownReturns200(model string) error {
	code, body, err := s.wc.do(http.MethodPut, s.putPath, url.Values{"model": {model}})
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("PUT model %s: %d %s, want 200", model, code, body)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Guarded DH-E-STORAGE-2 on a scratch home
// ---------------------------------------------------------------------------

var (
	phsSessionLine = regexp.MustCompile(`(?m)^session=(\S+)\s*$`)
	phsSeenLine    = regexp.MustCompile(`(?m)^image_seen=true\s*$`)
	phsSentLine    = regexp.MustCompile(`(?m)^image_sha256=([0-9a-f]{64})\s*$`)
	phsObjectLine  = regexp.MustCompile(`(?m)^object=(.+?)\s*$`)
	phsImageLine   = regexp.MustCompile(`(?m)^image=(.+?)\s*$`)
)

// phsListing is the scratch home's sessions (id -> stored events) and blob
// object files.
type phsListing struct {
	sessions map[string]store.Seq
	objects  []string
}

func phsList(h home.Layout) (phsListing, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	l := phsListing{sessions: map[string]store.Seq{}}
	st, err := sqlite.Open(ctx, h.DB())
	if err != nil {
		return l, err
	}
	defer st.Close(ctx)
	q := store.Query{Limit: store.MaxPage}
	for {
		page, err := st.List(ctx, q)
		if err != nil {
			return l, err
		}
		for _, sum := range page.Summaries {
			l.sessions[sum.Header.ID] = sum.NextSeq
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	l.objects, err = phsBlobObjects(h.Root())
	return l, err
}

// driver runs one dsh-scenario-driver verb and wants exit 0.
func (s *phsState) driverRun(args ...string) (string, error) {
	var h *launcher.Host
	var rerr error
	if err := phsTry(s.t, func() error {
		h, rerr = launcher.Run(s.t, phsStep, launcher.Program{Argv: append([]string{s.driver}, args...), Env: []string{"DSH_BIN=" + s.dsh}})
		return nil
	}); err != nil {
		return "", err
	}
	out := h.Stdout.String() + h.Stderr.String()
	if rerr != nil {
		return out, fmt.Errorf("%v: %v\n%s", args, rerr, out)
	}
	if code := h.Process.ExitCode(); code != 0 {
		return out, fmt.Errorf("%v: exit %d\n%s", args, code, out)
	}
	return out, nil
}

// startServe starts a driver serve of proc over the testhook dsh in the
// foreground; session verbs wait for it with --await-serve.
func (s *phsState) startServe(proc string, args ...string) error {
	return phsTry(s.t, func() error {
		argv := append([]string{s.driver, "serve", "--home", s.home.Root(), "--proc", proc, "--bin", s.dsh}, args...)
		h := launcher.Spawn(s.t, launcher.Program{Argv: argv, Env: []string{"DSH_BIN=" + s.dsh}})
		s.serves = append(s.serves, h)
		s.serve = h
		return nil
	})
}

// killServe kills proc's dsh without a clean stop and waits for its serve.
func (s *phsState) killServe(proc string, h *launcher.Host) error {
	if _, err := s.driverRun("kill", "--home", s.home.Root(), "--proc", proc); err != nil {
		return err
	}
	if !h.Await(phsReady) {
		return fmt.Errorf("serve %s did not exit after the kill:\n%s\n%s", proc, h.Stdout.String(), h.Stderr.String())
	}
	return nil
}

func phsMatch(re *regexp.Regexp, what, out string) (string, error) {
	m := re.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("%s printed no %s:\n%s", what, re, out)
	}
	return m[1], nil
}

func phsSent(what, out string) (string, error) {
	if !phsSeenLine.MatchString(out) {
		return "", fmt.Errorf("%s: the model request did not carry the image:\n%s", what, out)
	}
	return phsMatch(phsSentLine, what, out)
}

func (s *phsState) images(session string) ([]string, error) {
	out, err := s.driverRun("images", "--home", s.home.Root(), "--session", session)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, m := range phsImageLine.FindAllStringSubmatch(out, -1) {
		paths = append(paths, m[1])
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s references no image:\n%s", session, out)
	}
	return paths, nil
}

func (s *phsState) scratchHomeWithBystander() error {
	return s.guard(func() error {
		var err error
		if s.dsh, err = phsBuild(dshbin.DshPackage, "testhook"); err != nil {
			return err
		}
		if s.driver, err = phsBuild(phsDriverPkg, "testhook", "e2e"); err != nil {
			return err
		}
		s.home = temphome.New(s.t)
		if err := home.Ensure(s.home); err != nil {
			return err
		}
		if err := s.startServe("by", "--replay", "1"); err != nil {
			return err
		}
		out, err := s.driverRun("create", "--home", s.home.Root(), "--proc", "by", "--await-serve", "--text", "bystander")
		if err != nil {
			return err
		}
		if s.bystander, err = phsMatch(phsSessionLine, "the bystander create", out); err != nil {
			return err
		}
		if err := s.killServe("by", s.serve); err != nil {
			return err
		}
		if s.before, err = phsList(s.home); err != nil {
			return err
		}
		n, ok := s.before.sessions[s.bystander]
		if !ok || n == 0 || len(s.before.sessions) != 1 {
			return fmt.Errorf("the before-listing is %v, want the one bystander %s with events", s.before.sessions, s.bystander)
		}
		s.byEvents = n
		return nil
	})
}

func (s *phsState) runnerServing() error {
	return s.startServe("s2", "--replay", "8", "--insert", "storage.testkit-upload-hold")
}

func (s *phsState) sessionWithImageAndFork() error {
	out, err := s.driverRun("create", "--home", s.home.Root(), "--proc", "s2", "--await-serve", "--gen-jpeg", "1", "--text", "What is in this photo?", "--sent")
	if err != nil {
		return err
	}
	if s.parent, err = phsMatch(phsSessionLine, "attaching the image", out); err != nil {
		return err
	}
	if s.sent, err = phsSent("the first request", out); err != nil {
		return err
	}
	if s.firstImages, err = s.images(s.parent); err != nil {
		return err
	}
	out, err = s.driverRun("fork", "--home", s.home.Root(), "--session", s.parent)
	if err != nil {
		return err
	}
	if s.fork, err = phsMatch(regexp.MustCompile(`(?m)^fork=(\S+)\s*$`), "forking", out); err != nil {
		return err
	}
	if s.fork == s.parent {
		return fmt.Errorf("the fork has the parent's id %s", s.fork)
	}
	return nil
}

func (s *phsState) killMidUpload() error {
	out, err := s.driverRun("upload-begin", "--home", s.home.Root(), "--proc", "s2", "--session", s.parent, "--gen-jpeg", "2", "--text", "And this one?")
	if err != nil {
		return err
	}
	if s.orphan, err = phsMatch(phsObjectLine, "beginning the second upload", out); err != nil {
		return err
	}
	if _, err := os.Stat(s.orphan); err != nil || slices.Contains(s.firstImages, s.orphan) {
		return fmt.Errorf("the held upload's object %s is not a newly published file (%v; first %v)", s.orphan, err, s.firstImages)
	}
	return s.killServe("s2", s.serve)
}

func (s *phsState) restartAndAsk() error {
	if err := s.runnerServing(); err != nil {
		return err
	}
	out, err := s.driverRun("resume", "--home", s.home.Root(), "--proc", "s2", "--await-serve", "--session", s.parent, "--text", "Where was the photo taken?", "--sent")
	if err != nil {
		return err
	}
	got, err := phsSent("the follow-up after the restart", out)
	if err != nil {
		return err
	}
	if got != s.sent {
		return fmt.Errorf("the follow-up after the restart sent image bytes %s, the first request %s", got, s.sent)
	}
	after, err := s.images(s.parent)
	if err != nil {
		return err
	}
	if !slices.Equal(after, s.firstImages) {
		return fmt.Errorf("the session references %v after the interrupted upload, want %v", after, s.firstImages)
	}
	return nil
}

func (s *phsState) deleteParentAndCollect() error {
	if _, err := s.driverRun("close", "--home", s.home.Root(), "--proc", "s2", "--session", s.parent); err != nil {
		return err
	}
	if _, err := s.driverRun("delete", "--home", s.home.Root(), "--session", s.parent); err != nil {
		return err
	}
	_, err := s.driverRun("maintain", "--home", s.home.Root())
	return err
}

func (s *phsState) attachmentReadable() error {
	refs, err := s.images(s.fork)
	if err != nil {
		return err
	}
	if slices.Contains(refs, s.orphan) {
		return fmt.Errorf("the child references the interrupted upload's object %s", s.orphan)
	}
	for _, p := range refs {
		data, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("the child's attachment %s is unreadable: %v", p, err)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) == s.sent {
			return nil
		}
	}
	return fmt.Errorf("none of the child's attachments %v holds the bytes %s the first request sent", refs, s.sent)
}

func (s *phsState) childOpens() error {
	out, err := s.driverRun("resume", "--home", s.home.Root(), "--proc", "s2", "--await-serve", "--session", s.fork, "--text", "Where was the photo taken?", "--sent")
	if err != nil {
		return err
	}
	got, err := phsSent("the child's request", out)
	if err != nil {
		return err
	}
	if got != s.sent {
		return fmt.Errorf("the child sent image bytes %s, the first request %s", got, s.sent)
	}
	return nil
}

func (s *phsState) orphanCollected() error {
	if _, err := os.Stat(s.orphan); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("collection left the interrupted upload's object %s: %v", s.orphan, err)
	}
	return nil
}

func (s *phsState) listingDiffersOnlyByRun() error {
	if err := s.killServe("s2", s.serve); err != nil {
		return err
	}
	after, err := phsList(s.home)
	if err != nil {
		return err
	}
	// Sessions: the bystander untouched, the deleted parent gone, the child the
	// only new row.
	if n, ok := after.sessions[s.bystander]; !ok || n != s.byEvents {
		return fmt.Errorf("the bystander %s has %d events after the run (present %v), want %d", s.bystander, n, ok, s.byEvents)
	}
	var added []string
	for id := range after.sessions {
		if _, ok := s.before.sessions[id]; !ok {
			added = append(added, id)
		}
	}
	for id := range s.before.sessions {
		if _, ok := after.sessions[id]; !ok {
			return fmt.Errorf("the run removed session %s, which it did not create", id)
		}
	}
	if !slices.Equal(added, []string{s.fork}) {
		return fmt.Errorf("the run added sessions %v, want only its child %s (parent %s deleted)", added, s.fork, s.parent)
	}
	// Blob objects: the before set plus the run's one surviving attachment.
	var newObjects []string
	for _, p := range after.objects {
		if !slices.Contains(s.before.objects, p) {
			newObjects = append(newObjects, p)
		}
	}
	for _, p := range s.before.objects {
		if !slices.Contains(after.objects, p) {
			return fmt.Errorf("the run removed blob object %s, which it did not create", p)
		}
	}
	if len(newObjects) != 1 || !strings.Contains(newObjects[0], s.sent) {
		return fmt.Errorf("the run added blob objects %v, want only its attachment %s", newObjects, s.sent)
	}
	return nil
}

// stopServes ends every serve a scenario started, before the TB cleanups.
func (s *phsState) stopServes() {
	for _, h := range s.serves {
		if h.Await(0) {
			continue
		}
		if s.home.Root() != "" {
			_, _ = s.driverRun("kill", "--home", s.home.Root(), "--proc", "s2")
			_, _ = s.driverRun("kill", "--home", s.home.Root(), "--proc", "by")
		}
		if !h.Await(phsReady) {
			_ = h.Stop()
		}
	}
	s.serves = nil
}

// ---------------------------------------------------------------------------
// Registration
// ---------------------------------------------------------------------------

func InitializeScenario_core_session_and_context_parity_provider_held_open_closure_and_storage_guarded_batch(ctx *godog.ScenarioContext) {
	s := &phsState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if phsOuterT == nil {
			return c, errors.New("the suite must run from TestE2E_core_session_and_context_parity_provider_held_open_closure_and_storage_guarded_batch")
		}
		*s = phsState{t: &phsTB{TB: phsOuterT}}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, stepErr error) (context.Context, error) {
		if s.client != nil {
			cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			_ = s.client.Close(cctx)
			cancel()
		}
		s.stopServes()
		cerr := phsTry(s.t, func() error { s.t.close(); return nil })
		if stepErr != nil {
			return c, nil
		}
		return c, cerr
	})

	ctx.Step(`^the release dsh serving the SDK over stdio on a temp home whose catalogue holds "([^"]*)" and "([^"]*)"$`, s.sdkServing)
	ctx.Step(`^a client starts a session with route "([^"]*)"$`, s.startWithRoute)
	ctx.Step(`^a client starts a session with route "([^"]*)" and prompts it with a 2 MB inline PNG named "([^"]*)"$`, s.startAndPromptPNG)
	ctx.Step(`^the first start fails with "([^"]*)"$`, s.firstStartFails)
	ctx.Step(`^the home's blob store holds one object, named "([^"]*)"$`, s.blobStoreHoldsOne)
	ctx.Step(`^the second session's stored attachment row references that one blob as "([^"]*)"$`, s.logReferencesOneBlob)

	ctx.Step(`^the release dsh web on loopback whose catalogue holds "([^"]*)" and "([^"]*)" with default "([^"]*)"$`, s.webServing)
	ctx.Step(`^a loopback HTTP client signed in through the launch link$`, s.clientSignedIn)
	ctx.Step(`^the client gets the model list$`, s.getModelList)
	ctx.Step(`^the client creates a session and puts model "([^"]*)" on it$`, s.createSessionAndPut)
	ctx.Step(`^the model list equals the catalogue with default "([^"]*)"$`, s.listEqualsCatalogue)
	ctx.Step(`^the put returns 400 naming "([^"]*)"$`, s.putReturns400Naming)
	ctx.Step(`^putting model "([^"]*)" on the same session returns 200$`, s.putKnownReturns200)

	ctx.Step(`^a scratch home holding one bystander session, listed before the run$`, s.scratchHomeWithBystander)
	ctx.Step(`^the guarded runner serving a testhook dsh with the upload hold on that home$`, s.runnerServing)
	ctx.Step(`^a session with an attached 20 megapixel JPEG and a forked child$`, s.sessionWithImageAndFork)
	ctx.Step(`^the runner kills dsh while the session's second upload is held mid-write$`, s.killMidUpload)
	ctx.Step(`^the runner restarts dsh and asks the session about the image$`, s.restartAndAsk)
	ctx.Step(`^the runner deletes the forked parent and runs collection$`, s.deleteParentAndCollect)
	ctx.Step(`^the attachment is readable through the child$`, s.attachmentReadable)
	ctx.Step(`^the child still opens and its request carries the attachment's bytes$`, s.childOpens)
	ctx.Step(`^the interrupted upload's object was collected$`, s.orphanCollected)
	ctx.Step(`^the after-listing differs from the before-listing only by the run's own rows$`, s.listingDiffersOnlyByRun)
}

func TestE2E_core_session_and_context_parity_provider_held_open_closure_and_storage_guarded_batch(t *testing.T) {
	phsOuterT = t
	dir, err := os.MkdirTemp("", "phsbin")
	if err != nil {
		t.Fatal(err)
	}
	phsBuildDir = dir
	t.Cleanup(func() {
		phsBuildMu.Lock()
		phsBuilt = map[string]string{}
		phsBuildMu.Unlock()
		phsRemoveAll(dir)
	})
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_core_session_and_context_parity_provider_held_open_closure_and_storage_guarded_batch,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"core_session_and_context_parity_provider_held_open_closure_and_storage_guarded_batch.feature"},
			TestingT: t,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}

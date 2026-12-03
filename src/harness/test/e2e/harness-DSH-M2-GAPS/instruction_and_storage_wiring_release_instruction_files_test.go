//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/instructions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/auth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
)

// rifWithin bounds one release dsh run, its whole tree included.
const rifWithin = 2 * time.Minute

// rifFakeRoute is the keyless route of the in-process boot (profiles_test.go's
// fakeRoute): an x.route item registering it on llm.runtime.
const rifFakeRoute vocab.RouteID = "fake"

// rifT is the suite's test; temp dirs and cleanups of every scenario hang off it.
var rifT *testing.T

var (
	rifBuildOnce sync.Once
	rifDsh       string
	rifBuildErr  error
)

// rifTB hands the suite's test to the test kit, turning a kit fatal into a
// panic rifTry returns as the step's error.
type rifTB struct{ testing.TB }

type rifFatal struct{ msg string }

func (t rifTB) Fatal(args ...any)                 { panic(rifFatal{fmt.Sprint(args...)}) }
func (t rifTB) Fatalf(format string, args ...any) { panic(rifFatal{fmt.Sprintf(format, args...)}) }
func (t rifTB) FailNow()                          { panic(rifFatal{"FailNow"}) }
func (t rifTB) Helper()                           {}

func rifTry(f func(tb testing.TB)) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fe, ok := r.(rifFatal)
			if !ok {
				panic(r)
			}
			err = errors.New(fe.msg)
		}
	}()
	f(rifTB{rifT})
	return nil
}

// rifWorld is the state of one scenario.
type rifWorld struct {
	mod string

	golden, printed string
	cmdOut          string
	cmdCode         int

	root, workdir, requests, layer string
	webLayer                       string
	env                            []string
	agentsMD                       string

	out       string
	code      int
	web       *rifWeb
	second    string
	bothAlive bool
	session   string
	key       string
	srv       *httptest.Server
	srvMu     sync.Mutex
	srvCalls  []string

	// in-process boot
	app    *launch.Control
	done   <-chan int
	stderr testkit.Buffer
	tree   []loader.EntryOptions
	probed chan error
	stdinW *io.PipeWriter

	mounted map[string][]string
	defs    []profile.Definition
}

func (w *rifWorld) path(rel string) string { return filepath.Join(w.mod, filepath.FromSlash(rel)) }

func rifLF(b []byte) string { return strings.ReplaceAll(string(b), "\r\n", "\n") }

func rifQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

func rifWrite(p, text string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(text), 0o600)
}

// rifReleaseFlags is GOFLAGS without any -tags entry, so a child go command
// builds the release variant.
func rifReleaseFlags() string {
	var keep []string
	for _, f := range strings.Fields(os.Getenv("GOFLAGS")) {
		if !strings.HasPrefix(f, "-tags") && !strings.HasPrefix(f, "--tags") {
			keep = append(keep, f)
		}
	}
	return "GOFLAGS=" + strings.Join(keep, " ")
}

func (w *rifWorld) goCmd(env []string, args ...string) (string, int, error) {
	cmd := exec.Command("go", args...)
	cmd.Dir = w.mod
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(out), exit.ExitCode(), nil
	}
	if err != nil {
		return string(out), -1, err
	}
	return string(out), 0, nil
}

// rifHomeEnv is the environment of a release run with every home a fresh
// subdirectory of root and no model key, so no user instruction file exists.
func rifHomeEnv(root string) []string {
	var env []string
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"} {
		env = append(env, name+"="+filepath.Join(root, strings.ToLower(name)))
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "DEEPSEEK_API_KEY", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN"} {
		env = append(env, name+"=")
	}
	return env
}

// --- catalogue lists the new release items ---------------------------------

func (w *rifWorld) theTreeWithNoTags() error {
	for _, rel := range []string{"internal/boot/builtin/context.go", "internal/boot/builtin/routes.go", "internal/boot/catalog/testdata/catalog.golden"} {
		if _, err := os.Stat(w.path(rel)); err != nil {
			return fmt.Errorf("the stage's %s is missing: %w", rel, err)
		}
	}
	return nil
}

func (w *rifWorld) theCatalogTestCompares() error {
	raw, err := os.ReadFile(w.path("internal/boot/catalog/testdata/catalog.golden"))
	if err != nil {
		return err
	}
	w.golden = rifLF(raw)
	c, err := builtin.Catalog()
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := c.Print(&out); err != nil {
		return err
	}
	w.printed = rifLF(out.Bytes())
	w.cmdOut, w.cmdCode, err = w.goCmd([]string{rifReleaseFlags()}, "test", "-run", "^TestCatalogListsComponentsByName$", "-v", "./internal/boot/catalog/")
	return err
}

func (w *rifWorld) theGoldenHasOneRowEach(table *godog.Table) error {
	for _, row := range table.Rows {
		name := strings.TrimSpace(row.Cells[0].Value)
		n := 0
		for _, line := range strings.Split(w.golden, "\n") {
			if f := strings.Fields(line); len(f) > 0 && f[0] == name {
				n++
			}
		}
		if n != 1 {
			return fmt.Errorf("catalog.golden has %d %s rows, want exactly 1", n, name)
		}
	}
	return nil
}

func (w *rifWorld) thePrintedEqualsTheGolden() error {
	if strings.TrimRight(w.printed, "\n") != strings.TrimRight(w.golden, "\n") {
		return fmt.Errorf("the release catalogue printed:\n%s\nwant catalog.golden:\n%s", w.printed, w.golden)
	}
	return nil
}

func (w *rifWorld) theGoldenTestPasses() error {
	if w.cmdCode != 0 || !strings.Contains(w.cmdOut, "--- PASS: TestCatalogListsComponentsByName") {
		return fmt.Errorf("TestCatalogListsComponentsByName exit %d:\n%s", w.cmdCode, w.cmdOut)
	}
	return nil
}

// --- release dsh runs -------------------------------------------------------

func (w *rifWorld) aReleaseDsh() error {
	rifBuildOnce.Do(func() {
		rifBuildErr = rifTry(func(tb testing.TB) { rifDsh = launcher.Build(tb, w.mod, dshbin.DshPackage) })
		if rifBuildErr == nil {
			rifBuildErr = dshbin.Verify(rifDsh, nil)
		}
	})
	if rifBuildErr != nil {
		return rifBuildErr
	}
	// A short root: dsh web binds <home>/run/web-<hash>.sock, and under
	// t.TempDir (named after this suite's long test name) that path exceeds the
	// 108-byte limit of a Unix socket address.
	root, err := os.MkdirTemp("", "rif")
	if err != nil {
		return err
	}
	rifT.Cleanup(func() { _ = os.RemoveAll(root) })
	w.root = root
	w.workdir = filepath.Join(w.root, "work")
	w.env = rifHomeEnv(w.root)
	return os.MkdirAll(w.workdir, 0o700)
}

func (w *rifWorld) aWorkdirWithAgentsMD(text string) error {
	w.agentsMD = filepath.Join(w.workdir, "AGENTS.md")
	return rifWrite(w.agentsMD, text+"\n")
}

func (w *rifWorld) aWorkdirWithNoInstructionFile() error {
	if err := rifWrite(filepath.Join(w.workdir, "README.md"), "no instructions here\n"); err != nil {
		return err
	}
	// Every home exists and is empty, so the user-global chain is established
	// as present-but-without-files rather than merely absent.
	for _, e := range w.env {
		name, dir, _ := strings.Cut(e, "=")
		if dir == "" || strings.HasSuffix(name, "KEY") || strings.HasSuffix(name, "TOKEN") {
			continue
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		if len(ents) != 0 {
			return fmt.Errorf("the user chain home %s=%s is not empty: holds %s", name, dir, ents[0].Name())
		}
	}
	// No directory from the workdir up to the volume root holds a file the
	// project chain may read, so a missing block is due to the missing file.
	d := instructions.Default()
	names := append(append([]string(nil), d.Candidates...), d.LocalCandidates...)
	names = append(names, filepath.Join(".github", "copilot-instructions.md"))
	for dir := w.workdir; ; {
		for _, n := range names {
			if p := filepath.Join(dir, n); rifExists(p) {
				return fmt.Errorf("the workdir chain holds the instruction file %s", p)
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return nil
}

func rifExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// rifScenario writes an authored replay scenario of n text answers under dir.
func rifScenario(dir string, n int) (string, error) {
	sc := filepath.Join(dir, "scenario")
	if err := rifWrite(filepath.Join(sc, "scenario.json"), `{"profile":"headless","input":"hello","recording":"authored","route":"replay","model":"replay"}`+"\n"); err != nil {
		return "", err
	}
	log := `{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}` + "\n"
	for i := 1; i <= n; i++ {
		log += fmt.Sprintf(`{"seq":%d,"time":"<time>","type":"assistant/message","pv":4,"op":1,"data":"{\"message\":{\"blocks\":[{\"kind\":\"text\",\"text\":{\"text\":\"noted\"}}],\"id\":\"<msg:%d>\",\"role\":\"assistant\"},\"request_digest\":\"<digest:%d>\",\"served_by\":\"replay\"}"}`, i-1, i, i) + "\n"
	}
	return sc, rifWrite(filepath.Join(sc, "session.jsonl"), log)
}

// aReplayLayer writes llm.replay over an n-reply scenario with the standard
// preset's unbuilt fs.tools and shellexec.tools removed (bundles/headless.yml's
// null-merge form) so one reply ends a turn: the headless layer selects the
// replay route on cli.headless, the web layer offers it on host.conversation.
func (w *rifWorld) aReplayLayer(n int) error {
	sc, err := rifScenario(w.root, n)
	if err != nil {
		return err
	}
	w.requests = filepath.Join(w.root, "requests")
	if err := os.MkdirAll(w.requests, 0o700); err != nil {
		return err
	}
	common := fmt.Sprintf(`- insert:
    - id: replay
      name: llm.replay
      config:
        scenario: %s
        requests: %s
        route: replay
        model: replay
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
`, rifQuote(sc), rifQuote(w.requests))
	w.layer = filepath.Join(w.root, "layer.yml")
	w.webLayer = filepath.Join(w.root, "web-layer.yml")
	if err := rifWrite(w.webLayer, common+`- id: host.conversation
  name: host.conversation
  merge:
    route: replay
    models: [replay]
`); err != nil {
		return err
	}
	return rifWrite(w.layer, common+`- id: cli.headless
  name: cli.headless
  merge:
    route: replay
    model: replay
`)
}

func (w *rifWorld) headless(layer string, args ...string) error {
	var h *launcher.Host
	var err error
	if terr := rifTry(func(tb testing.TB) {
		h, err = launcher.Run(tb, rifWithin, launcher.Program{
			Argv: append([]string{rifDsh, "--layer", layer, "headless", "--json"}, args...),
			Dir:  w.workdir, Env: w.env, MaxOutput: 4 << 20,
		})
	}); terr != nil {
		return terr
	}
	w.out = h.Stdout.String() + h.Stderr.String()
	if err != nil {
		return fmt.Errorf("%v\n%s", err, w.out)
	}
	w.code = h.Process.ExitCode()
	return nil
}

func (w *rifWorld) headlessRunsOneTurn(text string) error { return w.headless(w.layer, text) }

func (w *rifWorld) theHeadlessProcessExits0() error {
	if w.code != 0 {
		return fmt.Errorf("exit %d:\n%s", w.code, w.out)
	}
	return nil
}

func (w *rifWorld) request(n int) (string, error) {
	b, err := os.ReadFile(filepath.Join(w.requests, fmt.Sprintf("%03d.json", n)))
	if err != nil {
		return "", fmt.Errorf("requests/%03d.json: %w", n, err)
	}
	return string(b), nil
}

func (w *rifWorld) request0HasNoBlock() error {
	r, err := w.request(0)
	if err != nil {
		return err
	}
	if strings.Contains(r, "<instructions>") {
		return fmt.Errorf("requests/000.json carries an instructions block:\n%s", r)
	}
	return nil
}

func (w *rifWorld) theRunResultNamesASession() error {
	for _, line := range strings.Split(w.out, "\n") {
		var r struct{ Type, Session string }
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &r) == nil && r.Type == "run/result" && r.Session != "" {
			return nil
		}
	}
	return fmt.Errorf("no run/result line with a session:\n%s", w.out)
}

// --- two scripted turns in one release dsh web process ----------------------

// rifTerminalEnv names the dsh binary this test binary runs on a pseudo-terminal
// when it is re-executed as the terminal host: host.launch prints the launch
// link only on a character device (host/launch/component.go terminal).
const rifTerminalEnv = "DSH_E2E_RIF_TERMINAL_HOST"

func init() {
	if bin := os.Getenv(rifTerminalEnv); bin != "" {
		os.Exit(rifHostTerminal(bin, os.Args[1:]))
	}
}

func rifWithoutTerminalHost(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		if !strings.HasPrefix(kv, rifTerminalEnv+"=") {
			out = append(out, kv)
		}
	}
	return out
}

var (
	rifLaunchLink = regexp.MustCompile(`https?://[^\s"'<>]+/\?token=[A-Za-z0-9_\-]+`)
	rifControl    = regexp.MustCompile(`\x1b(\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)
	rifFormToken  = regexp.MustCompile(`name="` + web.TokenField + `"[^>]*?value="([^"]+)"|value="([^"]+)"[^>]*?name="` + web.TokenField + `"`)
)

// rifWeb is one signed-in release dsh web process.
type rifWeb struct {
	host   *launcher.Host
	origin string
	client *http.Client
	cookie *http.Cookie
	token  string
}

func (s *rifWeb) output() string {
	return s.host.Stdout.String() + rifControl.ReplaceAllString(s.host.Stderr.String(), "")
}

func (s *rifWeb) alive() bool {
	select {
	case <-s.host.Process.Exited():
		return false
	default:
		return true
	}
}

// do sends one request as the signed-in owner; a form carries the form token
// and every request the listener's Origin, as the page's own forms do.
func (s *rifWeb) do(method, path string, form url.Values) (int, string, error) {
	var body io.Reader
	if form != nil {
		form.Set(web.TokenField, s.token)
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, s.origin+path, body)
	if err != nil {
		return 0, "", err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("Origin", s.origin)
	req.AddCookie(s.cookie)
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), err
}

func (s *rifWeb) post(path string, form url.Values, into any) error {
	code, body, err := s.do(http.MethodPost, path, form)
	if err != nil {
		return err
	}
	if code/100 != 2 {
		return fmt.Errorf("POST %s answered %d:\n%s\ndsh web:\n%s", path, code, body, s.output())
	}
	if into != nil {
		if err := json.Unmarshal([]byte(body), into); err != nil {
			return fmt.Errorf("POST %s answered %q: %w", path, body, err)
		}
	}
	return nil
}

// startWeb starts the release dsh as `dsh web --port 0 --no-open` over the
// web replay layer on a pseudo-terminal this test binary hosts, and signs the
// owner in through the launch link it prints.
func (w *rifWorld) startWeb() (*rifWeb, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	var s rifWeb
	if terr := rifTry(func(tb testing.TB) {
		s.host = launcher.Spawn(tb, launcher.Program{
			Argv: []string{self, "--home", filepath.Join(w.root, "dsh_home"), "--layer", w.webLayer, "web", "--port", "0", "--no-open"},
			Dir:  w.workdir, Env: append(slices.Clone(w.env), rifTerminalEnv+"="+rifDsh), MaxOutput: 4 << 20,
		})
	}); terr != nil {
		return nil, terr
	}
	w.web = &s
	ctx, cancel := context.WithTimeout(context.Background(), rifWithin)
	defer cancel()
	var link string
	if err := procwait.Poll(ctx, func() bool {
		link = rifLaunchLink.FindString(rifControl.ReplaceAllString(s.host.Stderr.String(), ""))
		return link != "" || !s.alive()
	}); err != nil || link == "" {
		return nil, fmt.Errorf("dsh web printed no launch link (alive=%v, %v):\n%s", s.alive(), err, s.output())
	}
	s.origin, _, _ = strings.Cut(link, "/?token=")
	if !strings.HasPrefix(s.origin, "http://127.0.0.1:") {
		return nil, fmt.Errorf("dsh web listens on %s, not IPv4 loopback", s.origin)
	}
	s.client = &http.Client{Transport: &http.Transport{}, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := s.client.Get(link)
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	for _, ck := range resp.Cookies() {
		if ck.Name == auth.CookieName(s.origin) {
			s.cookie = &http.Cookie{Name: ck.Name, Value: ck.Value}
		}
	}
	if s.cookie == nil {
		return nil, fmt.Errorf("sign-in through the launch link answered %d and set no session cookie", resp.StatusCode)
	}
	code, page, err := s.do(http.MethodGet, "/", nil)
	if err != nil {
		return nil, err
	}
	m := rifFormToken.FindStringSubmatch(page)
	if m == nil {
		return nil, fmt.Errorf("GET / answered %d with no %s field:\n%s", code, web.TokenField, page)
	}
	s.token = m[1] + m[2]
	return &s, nil
}

// awaitRequest waits for requests/<n>.json to hold a whole JSON body while
// the one dsh web process is still running.
func (w *rifWorld) awaitRequest(n int) error {
	p := filepath.Join(w.requests, fmt.Sprintf("%03d.json", n))
	ctx, cancel := context.WithTimeout(context.Background(), rifWithin)
	defer cancel()
	if err := procwait.Poll(ctx, func() bool {
		b, err := os.ReadFile(p)
		return (err == nil && json.Valid(b)) || !w.web.alive()
	}); err != nil {
		return fmt.Errorf("requests/%03d.json: %w\n%s", n, err, w.web.output())
	}
	if !w.web.alive() {
		return fmt.Errorf("dsh web exited before requests/%03d.json was written:\n%s", n, w.web.output())
	}
	return nil
}

func (w *rifWorld) prompt(id, text string) error {
	return w.web.post("/sessions/"+url.PathEscape(w.session)+"/prompt", url.Values{"requestId": {id}, "text": {text}}, nil)
}

// webRunsFirstTurn registers the workdir as a workspace, creates a session in
// it with the standard preset on the replay route, and sends the first turn.
func (w *rifWorld) webRunsFirstTurn(text string) error {
	s, err := w.startWeb()
	if err != nil {
		return err
	}
	var ws struct{ ID string }
	if err := s.post("/workspaces", url.Values{"path": {w.workdir}}, &ws); err != nil {
		return err
	}
	var created struct{ Session string }
	if err := s.post("/sessions", url.Values{"workspace": {ws.ID}, "preset": {agentpreset.Standard},
		"route": {"replay"}, "model": {"replay"}, "requestId": {"create-1"}}, &created); err != nil {
		return err
	}
	if w.session = created.Session; w.session == "" {
		return errors.New("session.create answered no session")
	}
	if err := w.prompt("turn-1", text); err != nil {
		return err
	}
	if err := w.awaitRequest(0); err != nil {
		return err
	}
	return nil
}

// webRewritesAndRunsAgain rewrites AGENTS.md, waits out util.watch's settle
// (100 ms by default, as the impl's same-process test does), sends the second
// turn to the same session of the same process, and stops the process once a
// settle past requests/001.json shows no further request.
func (w *rifWorld) webRewritesAndRunsAgain(text, again string) error {
	if err := rifWrite(w.agentsMD, text+"\n"); err != nil {
		return err
	}
	// Readiness allowance, not an observed fact: the release dsh web reports no
	// watch notice outside its process (the instructions reconciler only marks
	// the chain dirty, and nothing reaches the log until the next step), so the
	// test cannot see that the rewrite was noticed. It holds the same 2 s the
	// sleep did, ending early only if dsh web exits. The operator accepted this
	// allowance (e2e-unobservable-readiness); a follow-up story adds an
	// observable watch notice so this can wait on it instead.
	w.settle(2*time.Second, func() bool { return false })
	if err := w.prompt("turn-2", again); err != nil {
		return err
	}
	if err := w.awaitRequest(1); err != nil {
		return err
	}
	// Hold the 1 s window for a further request, ending it early when one
	// (requests/002.json) appears or dsh web exits.
	next := filepath.Join(w.requests, "002.json")
	w.settle(time.Second, func() bool {
		_, err := os.Stat(next)
		return err == nil
	})
	w.bothAlive = w.web.alive()
	_ = w.web.host.Stop()
	w.out = w.web.output()
	w.second = filepath.Join(w.requests, "001.json")
	return nil
}

// settle holds a window of d and returns once it has passed, or earlier when
// seen holds or the dsh web process exits; the caller judges what happened.
func (w *rifWorld) settle(d time.Duration, seen func() bool) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	// Poll's error is the window passing with nothing seen: the expected case.
	_ = procwait.Poll(ctx, func() bool { return seen() || !w.web.alive() })
}

func (w *rifWorld) oneWebProcessServedBoth() error {
	if !w.bothAlive {
		return fmt.Errorf("the dsh web process did not outlive both turns:\n%s", w.out)
	}
	entries, err := os.ReadDir(w.requests)
	if err != nil {
		return err
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"000.json", "001.json"}) {
		return fmt.Errorf("the one process wrote requests %v, want [000.json 001.json]", names)
	}
	return nil
}

func (w *rifWorld) requestHasBlockWith(text string) error {
	r, err := w.request(0)
	if err != nil {
		return err
	}
	if !strings.Contains(r, "<instructions>") || !strings.Contains(r, text) {
		return fmt.Errorf("requests/000.json lacks an instructions block with %q:\n%s", text, r)
	}
	return nil
}

func (w *rifWorld) secondRequest() (string, error) {
	b, err := os.ReadFile(w.second)
	if err != nil {
		return "", fmt.Errorf("the second turn's request: %w", err)
	}
	return string(b), nil
}

func (w *rifWorld) request1HasBlockWith(text string) error {
	r, err := w.secondRequest()
	if err != nil {
		return err
	}
	if !strings.Contains(r, "<instructions>") || !strings.Contains(r, text) {
		return fmt.Errorf("requests/001.json lacks an instructions block with %q:\n%s", text, r)
	}
	if !strings.Contains(r, `"text":"again"`) || !strings.Contains(r, `"text":"hello"`) {
		return fmt.Errorf("requests/001.json is not turn two of the session:\n%s", r)
	}
	return nil
}

// request1Lacks checks the newest instructions block: turn one's baseline block
// stays in the session's history, and turn two adds its own after the new user
// message.
func (w *rifWorld) request1Lacks(again, text string) error {
	r, err := w.secondRequest()
	if err != nil {
		return err
	}
	last := strings.LastIndex(r, "<instructions>")
	msg := strings.LastIndex(r, `"text":`+rifQuote(again))
	if last < 0 || msg < 0 || last < msg {
		return fmt.Errorf("requests/001.json's newest instructions block (at %d) does not follow its %q message (at %d):\n%s", last, again, msg, r)
	}
	block := r[last:]
	if end := strings.Index(block, "</instructions>"); end >= 0 {
		block = block[:end]
	}
	if strings.Contains(block, text) {
		return fmt.Errorf("requests/001.json's newest instructions block still carries %q:\n%s", text, block)
	}
	return nil
}

// theStandardRevisionWasUsable: no run reports a preset issue, both requests
// carry a block produced by context.instructions (mounted only as the standard
// preset's child), and the stored session records the standard preset.
func (w *rifWorld) theStandardRevisionWasUsable() error {
	first, err := w.request(0)
	if err != nil {
		return err
	}
	second, err := w.secondRequest()
	if err != nil {
		return err
	}
	for i, r := range []string{first, second} {
		if !strings.Contains(r, `"producers":["`+builtin.InstructionsName+`"]`) {
			return fmt.Errorf("turn %d's request has no block produced by %s:\n%s", i+1, builtin.InstructionsName, r)
		}
	}
	// w.out is the web process's whole output after both turns, so one check
	// covers each turn.
	if strings.Contains(w.out, "agentpreset/") {
		return fmt.Errorf("a run reports a preset issue:\n%s", w.out)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := sqlite.Open(ctx, home.New(filepath.Join(w.root, "dsh_home")).DB())
	if err != nil {
		return err
	}
	var log bytes.Buffer
	err = st.Export(ctx, &log, w.session, sqlite.ExportOptions{})
	if cerr := st.Close(ctx); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	header, _, _ := strings.Cut(log.String(), "\n")
	var h struct {
		Session struct{ Preset string } `json:"session"`
	}
	if err := json.Unmarshal([]byte(header), &h); err != nil {
		return fmt.Errorf("export header %q: %w", header, err)
	}
	if h.Session.Preset != agentpreset.Standard {
		return fmt.Errorf("session %s records preset %q, want %s", w.session, h.Session.Preset, agentpreset.Standard)
	}
	return nil
}

// --- C-3 members mount in a release headless boot ---------------------------

func (w *rifWorld) theReleaseCataloguePlusFakeRoute() error { return nil }

func (w *rifWorld) bootProcessLaunchesHeadless() error {
	def, err := profile.Lookup(profile.Headless)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "dshrif-")
	if err != nil {
		return err
	}
	rifT.Cleanup(func() { _ = os.RemoveAll(dir) })
	homeDir := filepath.Join(dir, "home")
	w.probed = make(chan error, 1)
	var cat *catalog.Catalog
	if terr := rifTry(func(tb testing.TB) {
		transport := fakemodel.NewTransport(tb)
		route := catalog.Item{Name: "x.route", Component: cordis.Define("x.route", func(ctx *cordis.Context, _ cordis.None) error {
			rt, err := llm.RuntimeKey.Get(ctx)
			if err != nil {
				return err
			}
			_, err = ctx.Effect("x.route", func() (cordis.Disposer, error) {
				reg, err := rt.Register("x.route", llm.Route{ID: rifFakeRoute, Models: []llm.Model{{Name: fakemodel.ModelName}}, Adapter: fakemodel.NewAdapter(transport)})
				if err != nil {
					return nil, err
				}
				return func() error { reg.Close(); return nil }, nil
			})
			return err
		}, cordis.WithInject(llm.RuntimeKey.Name()))}
		probe := catalog.Item{Name: "x.probe", Component: cordis.Define("x.probe", func(ctx *cordis.Context, _ cordis.None) error {
			reg, err := views.Key.Get(ctx)
			if err == nil && reg == nil {
				err = errors.New("session.views resolved to nil")
			}
			w.probed <- err
			return nil
		}, cordis.WithInject(views.Key.Name()))}
		cat, err = catalog.Build(append(builtin.Sets(), []catalog.Item{route, probe})...)
	}); terr != nil {
		return terr
	}
	if err != nil {
		return err
	}
	overlay := filepath.Join(dir, "route.yml")
	if err := rifWrite(overlay, "- insert:\n    - id: route\n      name: x.route\n    - id: probe\n      name: x.probe\n"); err != nil {
		return err
	}
	w.app = launch.NewApp()
	in, pw := io.Pipe()
	w.stdinW = pw
	opts := boot.Options{
		Request: launch.Request{Args: []string{"dsh", def.Name}, Cwd: dir, Home: homeDir, Profile: def.Name, Overlays: []string{overlay}},
		Profile: def,
		Catalog: cat,
		Steps:   rifComposed{tree: &w.tree},
		App:     w.app,
		Stderr:  &w.stderr,
		Stdio:   &launch.Stdio{In: in, Out: io.Discard},
	}
	done := make(chan int, 1)
	w.done = done
	go func() { done <- boot.Process(context.Background(), opts) }()
	return nil
}

// rifComposed are the real steps, keeping the composed tree.
type rifComposed struct {
	boot.Real
	tree *[]loader.EntryOptions
}

func (c rifComposed) Compose(ctx context.Context, s *boot.State) error {
	err := c.Real.Compose(ctx, s)
	*c.tree = s.Composed
	return err
}

func (w *rifWorld) theRunReachesReady() error {
	select {
	case <-w.app.Ready():
		return nil
	case status := <-w.done:
		w.done = nil
		return fmt.Errorf("headless ended with %d before ready:\n%s", status, w.stderr.String())
	case <-time.After(rifWithin):
		return fmt.Errorf("headless never reached ready:\n%s", w.stderr.String())
	}
}

func (w *rifWorld) theComposedTreeMounts(table *godog.Table) error {
	mounted, disabled := map[string]bool{}, map[string]bool{}
	var walk func([]loader.EntryOptions)
	walk = func(es []loader.EntryOptions) {
		for _, e := range es {
			if e.Disabled || e.DisabledExpr != "" {
				disabled[e.Name] = true
			} else {
				mounted[e.Name] = true
			}
			walk(e.Children)
		}
	}
	walk(w.tree)
	for _, row := range table.Rows {
		name := strings.TrimSpace(row.Cells[0].Value)
		if !mounted[name] {
			return fmt.Errorf("the headless tree does not mount %s", name)
		}
		if disabled[name] {
			return fmt.Errorf("the headless tree holds a disabled %s entry", name)
		}
	}
	return nil
}

func (w *rifWorld) viewsResolvesFromTheProbe() error {
	select {
	case err := <-w.probed:
		if err != nil {
			return fmt.Errorf("the probe could not read %s: %w", views.Key.Name(), err)
		}
		return nil
	case <-time.After(10 * time.Second):
		return errors.New("the probe never mounted")
	}
}

func (w *rifWorld) theRunStopsWith0() error {
	w.app.Stop(launch.Completed, output.OK)
	select {
	case status := <-w.done:
		w.done = nil
		if status != output.OK {
			return fmt.Errorf("headless stopped with %d, want %d:\n%s", status, output.OK, w.stderr.String())
		}
		return nil
	case <-time.After(rifWithin):
		return fmt.Errorf("headless did not stop:\n%s", w.stderr.String())
	}
}

// --- core composition --------------------------------------------------------

func (w *rifWorld) coreIsAComposition() error {
	if !slices.ContainsFunc(profile.Definitions(), func(d profile.Definition) bool { return d.Name == profile.Core }) {
		return errors.New("profile.Definitions has no core")
	}
	if _, err := profile.Lookup(profile.Core); err == nil {
		return errors.New("profile.Lookup launches core; want a composition only")
	}
	return nil
}

func (w *rifWorld) coreIsComposed() error {
	defs := profile.Definitions()
	i := slices.IndexFunc(defs, func(d profile.Definition) bool { return d.Name == profile.Core })
	var err error
	w.mounted, err = profile.Mounted(defs[i : i+1])
	return err
}

func (w *rifWorld) coreNames(table *godog.Table) error {
	for _, row := range table.Rows {
		name := strings.TrimSpace(row.Cells[0].Value)
		if len(w.mounted[name]) == 0 {
			return fmt.Errorf("core does not mount %s (mounted: %v)", name, w.mounted)
		}
	}
	return nil
}

func rifCatalogNames() ([]string, error) {
	c, err := builtin.Catalog()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, it := range c.Items() {
		names = append(names, it.Name)
	}
	return names, nil
}

func (w *rifWorld) coveragePasses() error {
	names, err := rifCatalogNames()
	if err != nil {
		return err
	}
	return profile.Coverage(names)
}

func (w *rifWorld) noItemMountedAndOptional() error {
	optional, err := profile.Optional()
	if err != nil {
		return err
	}
	for _, it := range optional {
		if where := w.mounted[it.Name]; len(where) > 0 {
			return fmt.Errorf("%s is listed in optional.yml and mounted by %v", it.Name, where)
		}
	}
	return nil
}

// --- llm.deepseek through a layer --------------------------------------------

const rifDeepSeekReply = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"%s\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

func (w *rifWorld) aLoopbackServer(reply string) error {
	w.srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.srvMu.Lock()
		w.srvCalls = append(w.srvCalls, r.Method+" "+r.URL.Path+" key="+r.Header.Get("x-api-key"))
		w.srvMu.Unlock()
		rw.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(rw, rifDeepSeekReply, reply)
	}))
	if !strings.HasPrefix(w.srv.URL, "http://127.0.0.1:") {
		return fmt.Errorf("the test server is not on loopback: %s", w.srv.URL)
	}
	return nil
}

// implementation-plan.md and E2E-G6-07 require the key to come from the
// human.secrets env backend, but the release build has only the file store.
// This step stores the key in an isolated file store under the run's temp home
// so the model route can still be exercised. That substitution is not an
// approved waiver: secretsRefusesBackend fails the scenario as open/deviated
// until the env backend ships or the operator approves the substitution and the
// plan and scenario documents are updated.
func (w *rifWorld) aRandomTestKeyStored(name string) error {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	w.key = "dshtest-" + hex.EncodeToString(b)
	ref, err := secret.Parse(name)
	if err != nil {
		return err
	}
	layout := home.New(filepath.Join(w.root, "dsh_home"))
	if err := home.Ensure(layout); err != nil {
		return err
	}
	store := secret.NewStore(file.New(layout.Secrets(), file.Options{}))
	_, err = store.Set(context.Background(), ref, secret.NewValue(w.key), "")
	return err
}

func (w *rifWorld) aDeepSeekLayerRuns(key, text string) error {
	layer := filepath.Join(w.root, "deepseek.yml")
	if err := rifWrite(layer, fmt.Sprintf(`- insert:
    - id: deepseek
      name: llm.deepseek
      config:
        baseURL: %[1]s
        key: %[2]s
    - id: human.secrets
      name: human.secrets
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[1]s
- id: cli.headless
  name: cli.headless
  merge:
    route: deepseek-official
    model: deepseek-chat
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
`, rifQuote(w.srv.URL), rifQuote(key))); err != nil {
		return err
	}
	if err := rifWrite(filepath.Join(w.workdir, "README.md"), "x\n"); err != nil {
		return err
	}
	return w.headless(layer, text)
}

func (w *rifWorld) theServerReceivedOne(call string) error {
	w.srvMu.Lock()
	defer w.srvMu.Unlock()
	if want := call + " key=" + w.key; len(w.srvCalls) != 1 || w.srvCalls[0] != want {
		return fmt.Errorf("server calls = %q, want exactly one %q", w.srvCalls, want)
	}
	return nil
}

func (w *rifWorld) theRunReturned(text string) error {
	if !strings.Contains(w.out, `"text":`+rifQuote(text)) {
		return fmt.Errorf("the run did not return %q:\n%s", text, w.out)
	}
	return nil
}

func (w *rifWorld) theOutputHidesTheKey() error {
	if strings.Contains(w.out, w.key) {
		return fmt.Errorf("the run's output shows the test key:\n%s", w.out)
	}
	return nil
}

// secretsRefusesBackend runs release headless with a layer selecting backend on
// human.secrets and the test key in its secret://dshtest/deepseek-key env
// name. It records the release evidence (the launch fails on the backend
// before any model call) and then fails as an open deviation: E2E-G6-07
// requires the env backend, so a refusal must not count as a pass.
func (w *rifWorld) secretsRefusesBackend(backend string) error {
	layer := filepath.Join(w.root, "secrets-"+backend+".yml")
	if err := rifWrite(layer, fmt.Sprintf(`- insert:
    - id: human.secrets
      name: human.secrets
      config:
        backend: %s
`, rifQuote(backend))); err != nil {
		return err
	}
	calls := len(w.srvCalls)
	env := w.env
	w.env = append(slices.Clone(env), "DSHTEST_DEEPSEEK_KEY="+w.key)
	defer func() { w.env = env }()
	if err := w.headless(layer, "ping"); err != nil {
		return err
	}
	want := fmt.Sprintf("backend %q is not built; the backends are file, keychain and auto", backend)
	if w.code == 0 || !strings.Contains(w.out, want) {
		return fmt.Errorf("release headless with human.secrets backend %q exit %d, want a refusal %q:\n%s", backend, w.code, want, w.out)
	}
	w.srvMu.Lock()
	defer w.srvMu.Unlock()
	if len(w.srvCalls) != calls {
		return fmt.Errorf("the refused launch reached the model server: %q", w.srvCalls[calls:])
	}
	return fmt.Errorf("E2E-G6-07 open/deviated: implementation-plan.md and e2e-scenarios.md require the test key through the human.secrets %q backend, but release refuses it (%q); the file-store substitution has no operator approval and the documents do not state it", backend, want)
}

func rifDefinitions() []profile.Definition {
	defs := profile.Definitions()
	for _, d := range profile.Builtins() {
		if !slices.ContainsFunc(defs, func(o profile.Definition) bool { return o.Name == d.Name }) {
			defs = append(defs, d)
		}
	}
	return defs
}

func (w *rifWorld) noProfileHas(name string) error {
	mounted, err := profile.Mounted(rifDefinitions())
	if err != nil {
		return err
	}
	if where := mounted[name]; len(where) > 0 {
		return fmt.Errorf("%s is mounted by %v", name, where)
	}
	return nil
}

// --- default profiles still mount no model route -----------------------------

func (w *rifWorld) everyShippedProfileAndPreset() error {
	w.defs = rifDefinitions()
	for _, want := range []string{profile.Core, profile.SDK, profile.Headless, profile.Web} {
		if !slices.ContainsFunc(w.defs, func(d profile.Definition) bool { return d.Name == want }) {
			return fmt.Errorf("profile %s is not shipped", want)
		}
	}
	if len(agentpreset.ShippedNames()) == 0 {
		return errors.New("no shipped presets")
	}
	return nil
}

func (w *rifWorld) theyAreResolved() error {
	if _, err := builtin.Catalog(); err != nil {
		return err
	}
	var err error
	w.mounted, err = profile.Mounted(w.defs)
	if err == nil && len(w.mounted) == 0 {
		err = errors.New("the shipped profiles mount nothing")
	}
	return err
}

func (w *rifWorld) noneMountsOrNames(table *godog.Table) error {
	presets, err := agentpreset.ShippedAll()
	if err != nil {
		return err
	}
	for _, row := range table.Rows {
		name := strings.TrimSpace(row.Cells[0].Value)
		if where := w.mounted[name]; len(where) > 0 {
			return fmt.Errorf("%s is mounted by %v", name, where)
		}
		for _, p := range presets {
			for key, c := range p.Children {
				if key == name || (c != nil && c.Component == name) {
					return fmt.Errorf("shipped preset %s has a %s child", p.ID, name)
				}
			}
		}
	}
	return nil
}

func (w *rifWorld) cleanup() {
	if w.app != nil && w.done != nil {
		w.app.Stop(launch.Requested, output.OK)
		select {
		case <-w.done:
		case <-time.After(30 * time.Second):
		}
	}
	if w.stdinW != nil {
		_ = w.stdinW.Close()
	}
	if w.srv != nil {
		w.srv.Close()
	}
	if w.web != nil {
		_ = w.web.host.Stop()
		w.web.client.CloseIdleConnections()
	}
}

func InitializeScenario_instruction_and_storage_wiring_release_instruction_files(ctx *godog.ScenarioContext) {
	w := &rifWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		mod, err := dshbin.ModuleDir()
		*w = rifWorld{mod: mod}
		return c, err
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		w.cleanup()
		return c, nil
	})

	ctx.Step(`^this stage's tree with no build tags$`, w.theTreeWithNoTags)
	ctx.Step(`^TestCatalogListsComponentsByName compares the release catalogue with catalog\.golden$`, w.theCatalogTestCompares)
	ctx.Step(`^catalog\.golden has exactly one row each for:$`, w.theGoldenHasOneRowEach)
	ctx.Step(`^the release catalogue printed in-process equals catalog\.golden$`, w.thePrintedEqualsTheGolden)
	ctx.Step(`^the catalogue golden test passes with no build tags$`, w.theGoldenTestPasses)

	ctx.Step(`^a release dsh built with no tags$`, w.aReleaseDsh)
	ctx.Step(`^a temp workdir whose AGENTS\.md holds "([^"]*)"$`, w.aWorkdirWithAgentsMD)
	ctx.Step(`^a temp workdir with no instruction file and empty user chain homes$`, w.aWorkdirWithNoInstructionFile)
	ctx.Step(`^an llm\.replay layer of (\d+) scripted repl(?:y|ies) whose requests dir is a temp dir$`, w.aReplayLayer)
	ctx.Step(`^one release dsh web process runs a standard-preset session in the workdir with the turn "([^"]*)"$`, w.webRunsFirstTurn)
	ctx.Step(`^AGENTS\.md is rewritten to "([^"]*)" and the same process runs the turn "([^"]*)"$`, w.webRewritesAndRunsAgain)
	ctx.Step(`^the one dsh web process served both turns and wrote exactly two requests$`, w.oneWebProcessServedBoth)
	ctx.Step(`^requests/000\.json contains an instructions block with "([^"]*)"$`, w.requestHasBlockWith)
	ctx.Step(`^requests/001\.json contains an instructions block with "([^"]*)"$`, w.request1HasBlockWith)
	ctx.Step(`^requests/001\.json's newest instructions block follows its "([^"]*)" message and does not contain "([^"]*)"$`, w.request1Lacks)
	ctx.Step(`^the standard preset revision was usable$`, w.theStandardRevisionWasUsable)
	ctx.Step(`^release dsh headless --json runs one turn "([^"]*)" in the workdir$`, w.headlessRunsOneTurn)
	ctx.Step(`^the headless process exits 0$`, w.theHeadlessProcessExits0)
	ctx.Step(`^requests/000\.json has no instructions block$`, w.request0HasNoBlock)
	ctx.Step(`^the run/result line names a session$`, w.theRunResultNamesASession)

	ctx.Step(`^the release catalogue plus the keyless fake-route item and a probe of session\.views$`, w.theReleaseCataloguePlusFakeRoute)
	ctx.Step(`^boot\.Process launches the launchable headless profile on a temp home$`, w.bootProcessLaunchesHeadless)
	ctx.Step(`^the run reaches ready$`, w.theRunReachesReady)
	ctx.Step(`^the composed tree mounts, none disabled:$`, w.theComposedTreeMounts)
	ctx.Step(`^session\.views resolves from the probe item's context$`, w.viewsResolvesFromTheProbe)
	ctx.Step(`^the run stops with status 0$`, w.theRunStopsWith0)

	ctx.Step(`^profile\.Definitions has a core composition that profile\.Lookup does not launch$`, w.coreIsAComposition)
	ctx.Step(`^the core definition's bundles are composed statically against the release catalogue$`, w.coreIsComposed)
	ctx.Step(`^the core composition names:$`, w.coreNames)
	ctx.Step(`^profile\.Coverage passes for the release catalogue$`, w.coveragePasses)
	ctx.Step(`^no item is both mounted by core and listed in optional\.yml$`, w.noItemMountedAndOptional)

	ctx.Step(`^a loopback Anthropic Messages server scripted with the reply "([^"]*)"$`, w.aLoopbackServer)
	ctx.Step(`^a random test key stored under "([^"]*)" in the run home's human\.secrets store$`, w.aRandomTestKeyStored)
	ctx.Step(`^a layer inserts llm\.deepseek with baseURL the loopback URL and key "([^"]*)" and headless runs one turn "([^"]*)"$`, w.aDeepSeekLayerRuns)
	ctx.Step(`^the loopback server received exactly one "([^"]*)" carrying the test key$`, w.theServerReceivedOne)
	ctx.Step(`^the run returned the scripted text "([^"]*)"$`, w.theRunReturned)
	ctx.Step(`^the run's output does not show the test key$`, w.theOutputHidesTheKey)
	ctx.Step(`^with no layer no shipped profile's composed tree has an "([^"]*)" entry$`, w.noProfileHas)
	ctx.Step(`^the release human\.secrets refuses an "([^"]*)" backend as not built, so the file store is the only release backend$`, w.secretsRefusesBackend)

	ctx.Step(`^every shipped profile and preset$`, w.everyShippedProfileAndPreset)
	ctx.Step(`^they are resolved against the release catalogue$`, w.theyAreResolved)
	ctx.Step(`^none mounts or names as a preset child:$`, w.noneMountsOrNames)
}

func TestE2E_instruction_and_storage_wiring_release_instruction_files(t *testing.T) {
	rifT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_instruction_and_storage_wiring_release_instruction_files,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"instruction_and_storage_wiring_release_instruction_files.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the release instruction files scenarios failed")
	}
}

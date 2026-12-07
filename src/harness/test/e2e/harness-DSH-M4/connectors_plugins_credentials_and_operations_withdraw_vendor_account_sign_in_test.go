//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/inventory"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
)

var (
	wvaOuterT   *testing.T
	wvaHook     string // the testhook dsh, built once per suite
	wvaTermHost string // internal/testkit/web/testdata/termhost
)

const wvaWithin = 2 * time.Minute

// wvaKey is the route key the scenarios supply; it is not, and never was, a
// real credential.
const wvaKey = "sk-wva-e2e-route-key-3f9a"

// wvaCallback is the sign-in callback path the withdrawn account route served.
const wvaCallback = "/oauth/callback"

var wvaImported = regexp.MustCompile(`imported (ses_[0-9a-f]+)`)

// ---------------------------------------------------------------------------
// Scenario state
// ---------------------------------------------------------------------------

type wvaState struct {
	cleanups []func()

	root string
	home string
	env  []string

	// sign-in surface
	configs map[string]wvaConfig
	host    *launcher.Host
	codes   map[string]int
	booted  map[string]wvaBooted

	// mount
	vendor *wvaVendor
	out    string

	// older log
	logRel string
	log    []byte
	id     string

	// the key route's listing and image frames, as the stage 6.5 suite reads them
	kva kvaState
}

func (s *wvaState) cleanup(f func()) { s.cleanups = append(s.cleanups, f) }

func (s *wvaState) close() {
	s.kva.close()
	for i := len(s.cleanups) - 1; i >= 0; i-- {
		s.cleanups[i]()
	}
	s.cleanups = nil
}

// dsh runs the testhook dsh on the temp home with args and returns its exit
// code and output.
func (s *wvaState) dsh(dir string, args ...string) (int, string, error) {
	h, err := launcher.Run(wvaOuterT, wvaWithin, launcher.Program{
		Argv: append([]string{wvaHook, "--home", s.home}, args...),
		Dir:  dir, Env: s.env, MaxOutput: 4 << 20,
	})
	var out string
	if h != nil {
		out = h.Stdout.String() + h.Stderr.String()
	}
	if err != nil {
		return 0, out, fmt.Errorf("dsh %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return h.Process.ExitCode(), out, nil
}

func (s *wvaState) realDshOnTempHome() error {
	if wvaHook == "" || wvaTermHost == "" {
		return errors.New("the testhook dsh was not built")
	}
	// A short root: the web host's control socket must fit a Unix socket name.
	root, err := os.MkdirTemp("", "dshwv")
	if err != nil {
		return err
	}
	s.root, s.home = root, filepath.Join(root, "home")
	s.cleanup(func() {
		// A stopped host's files can stay locked briefly on Windows.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = procwait.Poll(ctx, func() bool { return os.RemoveAll(root) == nil })
	})
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME"} {
		s.env = append(s.env, name+"="+filepath.Join(root, strings.ToLower(name)))
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN", "DSH_DEEPSEEK_API_KEY", "DEEPSEEK_API_KEY"} {
		s.env = append(s.env, name+"=")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: No vendor sign-in surface
// ---------------------------------------------------------------------------

// wvaConfig is what dsh config show --json prints of a composed profile.
type wvaConfig struct {
	Profile string `json:"profile"`
	Entries []struct {
		ID     string         `json:"id"`
		Name   string         `json:"name"`
		Config map[string]any `json:"config"`
	} `json:"entries"`
}

func (s *wvaState) listProfiles(_ string) error {
	s.configs = map[string]wvaConfig{}
	names := profile.Names()
	for _, want := range []string{"web", "headless"} {
		if !slices.Contains(names, want) {
			return fmt.Errorf("the shipped profiles %q lack %s", names, want)
		}
	}
	for _, p := range names {
		code, out, err := s.dsh("", "config", "show", p, "--json", "--defaults")
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("dsh config show %s exits %d:\n%s", p, code, out)
		}
		var c wvaConfig
		if err := json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &c); err != nil {
			return fmt.Errorf("dsh config show %s printed no configuration: %v\n%s", p, err, out)
		}
		if c.Profile != p || len(c.Entries) == 0 {
			return fmt.Errorf("dsh config show %s listed profile %q with %d entries", p, c.Profile, len(c.Entries))
		}
		s.configs[p] = c
	}
	return nil
}

func (s *wvaState) noComponent(name string) error {
	for p, c := range s.configs {
		for _, e := range c.Entries {
			if e.ID == name || e.Name == name || strings.HasPrefix(e.Name, name+".") {
				return fmt.Errorf("profile %s lists %s (entry %s)", p, e.Name, e.ID)
			}
		}
	}
	return nil
}

// wvaCredentialKind reports the path of a credential or billing setting whose
// value is kind, anywhere in v.
func wvaCredentialKind(v any, kind, path string) string {
	switch v := v.(type) {
	case map[string]any:
		for k, c := range v {
			l := strings.ToLower(k)
			if s, ok := c.(string); ok && s == kind && (strings.Contains(l, "credential") || strings.Contains(l, "billing")) {
				return path + "." + k
			}
			if hit := wvaCredentialKind(c, kind, path+"."+k); hit != "" {
				return hit
			}
		}
	case []any:
		for i, c := range v {
			if hit := wvaCredentialKind(c, kind, fmt.Sprintf("%s[%d]", path, i)); hit != "" {
				return hit
			}
		}
	}
	return ""
}

func (s *wvaState) noCredentialKind(kind string) error {
	for p, c := range s.configs {
		for _, e := range c.Entries {
			if hit := wvaCredentialKind(e.Config, kind, e.ID); hit != "" {
				return fmt.Errorf("profile %s configures credential kind %q at %s", p, kind, hit)
			}
		}
	}
	return nil
}

// startWeb runs dsh web on the temp home, exchanges its launch link for a
// session cookie and asks the host for the withdrawn sign-in callback and for
// its page.
func (s *wvaState) startWeb() error {
	layer := filepath.Join(s.root, "no-open.yaml")
	if err := os.WriteFile(layer, []byte(uhpNoOpen), 0o600); err != nil {
		return err
	}
	s.host = launcher.Spawn(wvaOuterT, launcher.Program{
		Argv: []string{wvaTermHost, wvaHook, "--home", s.home, "--layer", layer, "web", "--port", "0", "--no-open"},
		Env:  s.env,
	})
	s.cleanup(func() {
		if err := s.host.Stop(); err != nil {
			wvaOuterT.Logf("stopping dsh web: %v", err)
		}
	})
	link := ""
	deadline := time.Now().Add(wvaWithin)
	for link == "" {
		if link = uhpLaunchLink.FindString(uhpPlain(s.host.Stderr.String())); link != "" {
			break
		}
		select {
		case <-s.host.Process.Exited():
			return fmt.Errorf("dsh web exited before printing its launch link:\n%s", uhpRedact(uhpPlain(s.host.Stdout.String()+s.host.Stderr.String())))
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("dsh web printed no launch link within %s:\n%s", wvaWithin, uhpRedact(uhpPlain(s.host.Stderr.String())))
		}
	}
	origin, _, _ := strings.Cut(link, "/?token=")
	if !strings.HasPrefix(origin, "http://127.0.0.1:") {
		return fmt.Errorf("dsh web listens on %s, not IPv4 loopback", origin)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return err
	}
	c := &http.Client{Jar: jar, Timeout: time.Minute}
	get := func(path string) (int, []byte, error) {
		resp, err := c.Get(origin + path)
		if err != nil {
			return 0, nil, errors.New("GET " + strings.SplitN(path, "?", 2)[0] + " failed") // err may quote the token
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, body, err
	}
	code, body, err := get(link[len(origin):])
	if err != nil {
		return err
	}
	if code != http.StatusOK || uhpFormToken.FindStringSubmatch(html.UnescapeString(string(body))) == nil {
		return fmt.Errorf("the launch-link exchange answered %d with no form token", code)
	}
	s.codes = map[string]int{}
	for _, path := range []string{wvaCallback + "?code=wva&state=wva", "/"} {
		code, _, err := get(path)
		if err != nil {
			return err
		}
		s.codes["GET "+strings.SplitN(path, "?", 2)[0]] = code
	}
	return nil
}

func (s *wvaState) webAnswers(gone string, goneCode int, live string, liveCode int) error {
	if s.codes[gone] != goneCode || s.codes[live] != liveCode {
		return fmt.Errorf("the web host answered %v; want %s %d and %s %d", s.codes, gone, goneCode, live, liveCode)
	}
	return nil
}

// wvaBooted is what one shipped profile's running tree serves, read by a probe
// mounted in that tree while it runs.
type wvaBooted struct {
	// components are the component rows of the host.inventory projection:
	// "id (name)" of each active composed entry.
	components []string
	// routes are the host.web route table as "METHOD pattern (name)"; routeTable
	// is false when the tree provides no route table (headless).
	routes     []string
	routeTable bool
	// credentials is the credential kind each llm.runtime route sends now
	// ("(none)" when it names none).
	credentials map[string]string
	// refs are the secret references the configuration named.
	refs []string
	// configured are "path=value" of every credential or billing setting in the
	// live configuration of an active entry.
	configured []string
}

// wvaNoScope refuses every delegated scope, so an in-process tree never asks
// the developer's user service manager for one (boot.Options.UserManager).
type wvaNoScope struct{}

func (wvaNoScope) DelegateScope(context.Context, string, int) error {
	return errors.New("no user service manager in the e2e suite")
}

func (s *wvaState) catalogueLacks(name string) error {
	cat, err := catalog.Build(builtin.Sets()...)
	if err != nil {
		return err
	}
	if _, err := cat.Lookup(name); err == nil {
		return fmt.Errorf("the built-in catalogue still resolves %s", name)
	}
	return nil
}

// wvaBootLayer is the user layer of one in-process boot: the API-key route on
// the fake vendor (credential left to its default) with model requests
// consented to it, plus, per profile, the carrier's settings.
func wvaBootLayer(name, vendor, canary, route string) string {
	switch name {
	case profile.Headless:
		return fmt.Sprintf(`- insert:
    - id: deepseek
      name: llm.deepseek
      config:
        baseURL: %[1]s
    - id: human.secrets
      name: human.secrets
    - id: sandbox.local
      name: sandbox.local
      config:
        canaryDir: %[2]s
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
    route: %[3]s
    model: deepseek-chat
`, kvaJSON(vendor), kvaJSON(canary), kvaJSON(route))
	default:
		return fmt.Sprintf(`- insert:
    - id: deepseek
      name: llm.deepseek
      config:
        baseURL: %[1]s
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request:
        enabled: true
        endpoint: %[1]s
- id: host.listen
  name: host.listen
  merge:
    port: 0
- id: host.launch
  name: host.launch
  merge:
    open: false
    print: false
`, kvaJSON(vendor))
	}
}

// bootProfile boots the shipped profile name in this process through boot.Run,
// with the binary's catalogue plus a probe, on the temp home, and lists what
// its running tree serves. A headless tree is listed mid-turn: the fake vendor
// holds the model reply until the listing is taken.
func (s *wvaState) bootProfile(name, route string) error {
	if route != "deepseek-official" {
		return fmt.Errorf("route %s is not the vendor route", route)
	}
	if s.vendor == nil {
		return errors.New("no fake vendor")
	}
	def, err := profile.Lookup(name)
	if err != nil {
		return err
	}
	work := filepath.Join(s.root, "boot-"+name)
	canary := filepath.Join(s.root, "boot-canary-"+name)
	for _, d := range []string{s.home, work, canary} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if err := kvaWrite(filepath.Join(work, "README.md"), "x\n"); err != nil {
		return err
	}
	layer := filepath.Join(s.root, "boot-"+name+".yml")
	if err := kvaWrite(layer, wvaBootLayer(name, s.vendor.srv.URL, canary, route)); err != nil {
		return err
	}
	captured := make(chan *cordis.Context, 1)
	probe := catalog.Item{Name: "x.wva-probe", Component: cordis.Define("x.wva-probe", func(c *cordis.Context, _ struct{}) error {
		select {
		case captured <- c:
		default:
		}
		return nil
	}, cordis.WithInject(llm.RuntimeKey.Name(), secret.Key.Name()))}
	probeLayer := filepath.Join(s.root, "boot-probe-"+name+".yml")
	if err := kvaWrite(probeLayer, "- insert:\n    - id: wva-probe\n      name: x.wva-probe\n"); err != nil {
		return err
	}
	cat, err := catalog.Build(append(builtin.Sets(), []catalog.Item{probe})...)
	if err != nil {
		return err
	}

	hold := make(chan struct{})
	s.vendor.setHold(hold)
	var once sync.Once
	release := func() { once.Do(func() { close(hold); s.vendor.setHold(nil) }) }
	app := launch.NewApp()
	stderr := &testkit.Buffer{}
	stdout := &testkit.Buffer{}
	var words []string
	if name == profile.Headless {
		// --json: no terminal answerer, so the run never opens the console.
		words = []string{"--json", "say hi"}
	}
	opts := boot.Options{
		Request: launch.Request{
			Args: append([]string{"dsh", name}, words...), Cwd: work, Home: s.home, Profile: name,
			Overlays: []string{layer, probeLayer}, Words: words,
			Environ: append(slices.DeleteFunc(slices.Clone(s.env), func(e string) bool { return strings.HasPrefix(e, "DEEPSEEK_API_KEY=") }),
				"DEEPSEEK_API_KEY="+wvaKey),
		},
		Profile:     def,
		Catalog:     cat,
		App:         app,
		Stderr:      stderr,
		Stdio:       &launch.Stdio{In: strings.NewReader(""), Out: stdout},
		UserManager: wvaNoScope{},
	}
	done := make(chan int, 1)
	go func() { done <- boot.Run(context.Background(), opts) }()
	ended := false
	defer func() {
		release()
		app.Stop(launch.Requested, output.OK)
		if !ended {
			select {
			case <-done:
			case <-time.After(wvaWithin):
				wvaOuterT.Errorf("the in-process %s tree did not end within %s:\n%s", name, wvaWithin, stderr.String())
			}
		}
	}()
	log := func() string {
		return strings.ReplaceAll(stderr.String()+stdout.String(), wvaKey, "<key>")
	}

	select {
	case <-app.Ready():
	case code := <-done:
		ended = true
		return fmt.Errorf("%s ended with %d before ready:\n%s", name, code, log())
	case <-time.After(wvaWithin):
		return fmt.Errorf("%s never reached ready:\n%s", name, log())
	}
	var c *cordis.Context
	select {
	case c = <-captured:
	case <-time.After(30 * time.Second):
		return fmt.Errorf("the probe never mounted in the %s tree:\n%s", name, log())
	}
	if name == profile.Headless {
		// The turn is in flight once the vendor holds its model request: the
		// whole tree is mounted and stays up until release.
		ctx, cancel := context.WithTimeout(context.Background(), wvaWithin)
		code := 0
		err := procwait.Poll(ctx, func() bool {
			select {
			case code = <-done:
				ended = true
				return true
			default:
			}
			return slices.ContainsFunc(s.vendor.seen(), func(l string) bool { return strings.HasPrefix(l, "POST /v1/messages ") })
		})
		cancel()
		if ended {
			return fmt.Errorf("the headless run ended with %d before its model request (vendor calls %q):\n%s", code, s.vendor.seen(), log())
		}
		if err != nil {
			return fmt.Errorf("the headless turn sent no model request: %v (vendor calls %q):\n%s", err, s.vendor.seen(), log())
		}
	}
	b, err := wvaList(c)
	if err != nil {
		return fmt.Errorf("%s: %w\n%s", name, err, log())
	}
	if s.booted == nil {
		s.booted = map[string]wvaBooted{}
	}
	s.booted[name] = b
	return nil
}

// wvaList reads, from the probe's context in a running tree, the components the
// host.inventory projection lists, the host.web route table, the credential
// kind of every llm.runtime route, the named secret references and the live
// credential settings of the active entries.
func wvaList(c *cordis.Context) (wvaBooted, error) {
	b := wvaBooted{credentials: map[string]string{}}
	for _, e := range inventory.New(c).List() {
		if e.Kind == inventory.KindComponent && e.Component != "wva-probe" {
			b.components = append(b.components, e.Component+" ("+e.Name+")")
		}
	}
	if len(b.components) == 0 {
		return b, errors.New("the inventory of the running tree lists no component")
	}
	if routes, ok := web.Key.Lookup(c); ok && routes != nil {
		b.routeTable = true
		for _, in := range routes.List() {
			b.routes = append(b.routes, in.Method+" "+in.Pattern+" ("+in.Name+")")
		}
	}
	rt, err := llm.RuntimeKey.Get(c)
	if err != nil {
		return b, err
	}
	for _, id := range rt.Routes() {
		kind := "(none)"
		if cred, ok := rt.Credential(context.Background(), id); ok {
			kind = cred.Kind
		}
		b.credentials[string(id)] = kind
	}
	st, err := secret.Key.Get(c)
	if err != nil {
		return b, err
	}
	for _, r := range st.References() {
		b.refs = append(b.refs, r.String())
	}
	ld, ok := loader.Key.Lookup(c)
	if !ok || ld == nil {
		return b, errors.New("the running tree provides no loader")
	}
	for _, e := range ld.Entries() {
		opts := ld.Options(e)
		if opts.Group || !ld.Active(e) || len(opts.Config) == 0 {
			continue
		}
		var v any
		if err := json.Unmarshal(opts.Config, &v); err != nil {
			return b, fmt.Errorf("entry %s: config: %w", e.ID(), err)
		}
		b.configured = append(b.configured, wvaCredentialSettings(v, e.ID())...)
	}
	return b, nil
}

// wvaCredentialSettings is "path=value" of every string credential or billing
// setting anywhere in v.
func wvaCredentialSettings(v any, path string) []string {
	var out []string
	switch v := v.(type) {
	case map[string]any:
		for k, c := range v {
			l := strings.ToLower(k)
			if s, ok := c.(string); ok && (strings.Contains(l, "credential") || strings.Contains(l, "billing")) {
				out = append(out, path+"."+k+"="+s)
			}
			out = append(out, wvaCredentialSettings(c, path+"."+k)...)
		}
	case []any:
		for i, c := range v {
			out = append(out, wvaCredentialSettings(c, fmt.Sprintf("%s[%d]", path, i))...)
		}
	}
	return out
}

func (s *wvaState) bootedTree(name string) (wvaBooted, error) {
	b, ok := s.booted[name]
	if !ok {
		return b, fmt.Errorf("the %s profile was not booted", name)
	}
	return b, nil
}

func (s *wvaState) bootedNoComponent(name, component string) error {
	b, err := s.bootedTree(name)
	if err != nil {
		return err
	}
	for _, c := range b.components {
		id, n, _ := strings.Cut(strings.TrimSuffix(c, ")"), " (")
		if id == component || n == component || strings.HasPrefix(n, component+".") {
			return fmt.Errorf("the running %s tree lists %s", name, c)
		}
	}
	return nil
}

// wvaSignIn are the fragments of a vendor sign-in route's pattern or name.
// The host's own launch-token session routes (/auth/sign-out, auth.*)
// predate the vendor account and stay; they are not vendor sign-in.
var wvaSignIn = []string{wvaCallback, "/oauth", "oauth", "callback", "authz", "authorization", "account", "sign-in", "signin"}

func (s *wvaState) bootedNoCallbackRoute(name string) error {
	b, err := s.bootedTree(name)
	if err != nil {
		return err
	}
	for _, r := range b.routes {
		l := strings.ToLower(r)
		for _, frag := range wvaSignIn {
			if strings.Contains(l, frag) {
				return fmt.Errorf("the running %s tree serves the sign-in route %s", name, r)
			}
		}
	}
	return nil
}

func (s *wvaState) bootedNoCredentialKind(name, kind string) error {
	b, err := s.bootedTree(name)
	if err != nil {
		return err
	}
	for id, k := range b.credentials {
		if k == kind {
			return fmt.Errorf("the running %s tree's route %s sends the %q credential kind", name, id, kind)
		}
	}
	for _, r := range b.refs {
		if strings.HasSuffix(r, "/"+kind) {
			return fmt.Errorf("the running %s tree's configuration names the %s grant %s", name, kind, r)
		}
	}
	for _, c := range b.configured {
		if strings.HasSuffix(c, "="+kind) {
			return fmt.Errorf("the running %s tree configures %s", name, c)
		}
	}
	return nil
}

func (s *wvaState) bootedRouteCredential(name, route, kind string) error {
	b, err := s.bootedTree(name)
	if err != nil {
		return err
	}
	if got, ok := b.credentials[route]; !ok || got != kind {
		return fmt.Errorf("the running %s tree's routes send %v; want %s with %q", name, b.credentials, route, kind)
	}
	return nil
}

func (s *wvaState) bootedWebRoute(name, want string) error {
	b, err := s.bootedTree(name)
	if err != nil {
		return err
	}
	if !b.routeTable || !slices.ContainsFunc(b.routes, func(r string) bool { return strings.HasPrefix(r, want+" (") }) {
		return fmt.Errorf("the running %s tree's route table (%v) lacks %s: %q", name, b.routeTable, want, b.routes)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Account credential refused at mount
// ---------------------------------------------------------------------------

// wvaVendor records every request and answers a model request with one short
// text reply.
type wvaVendor struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []string
	// hold, when set, delays every model reply until it closes, so a booted
	// headless tree stays up mid-turn while its listing is taken.
	hold chan struct{}
}

func (s *wvaState) recordingVendor() error {
	v := &wvaVendor{}
	v.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		v.mu.Lock()
		v.calls = append(v.calls, r.Method+" "+r.URL.Path+" key="+r.Header.Get("x-api-key"))
		hold := v.hold
		v.mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, kvaTextReply)
	}))
	s.cleanup(v.srv.Close)
	s.vendor = v
	return nil
}

func (v *wvaVendor) seen() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]string(nil), v.calls...)
}

func (v *wvaVendor) setHold(c chan struct{}) {
	v.mu.Lock()
	v.hold = c
	v.mu.Unlock()
}

// headlessMount runs one headless turn whose layer mounts route on the fake
// vendor with credential kind cred; the route's key is in DEEPSEEK_API_KEY, so
// only the kind decides whether the route mounts.
func (s *wvaState) headlessMount(route, cred string) error {
	if route != "deepseek-official" {
		return fmt.Errorf("route %s is not the vendor route", route)
	}
	canary := filepath.Join(s.root, "canary-"+cred)
	workdir := filepath.Join(s.root, "work-"+cred)
	for _, d := range []string{canary, workdir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	if err := kvaWrite(filepath.Join(workdir, "README.md"), "x\n"); err != nil {
		return err
	}
	layer := filepath.Join(s.root, "deepseek-"+cred+".yml")
	if err := kvaWrite(layer, fmt.Sprintf(`- insert:
    - id: deepseek
      name: llm.deepseek
      config:
        baseURL: %[1]s
        credential: %[3]s
    - id: human.secrets
      name: human.secrets
    - id: sandbox.local
      name: sandbox.local
      config:
        canaryDir: %[2]s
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
    route: %[4]s
    model: deepseek-chat
`, kvaJSON(s.vendor.srv.URL), kvaJSON(canary), kvaJSON(cred), kvaJSON(route))); err != nil {
		return err
	}
	env := append(slices.Clone(s.env), "DEEPSEEK_API_KEY="+wvaKey)
	h, err := launcher.Run(wvaOuterT, wvaWithin, launcher.Program{
		Argv: []string{wvaHook, "--home", s.home, "--layer", layer, "headless", "--json", "say hi"},
		Dir:  workdir, Env: env, MaxOutput: 4 << 20,
	})
	s.out = ""
	if h != nil {
		s.out = h.Stdout.String() + h.Stderr.String()
	}
	if err != nil {
		return fmt.Errorf("%v\n%s", err, s.out)
	}
	if strings.Contains(s.out, wvaKey) {
		return errors.New("the run's output shows the route's key")
	}
	return nil
}

func (s *wvaState) mountRefused(kind, reason string) error {
	refusal := regexp.MustCompile(`deepseek \(llm\.deepseek\)[^\n]*failed: [^\n]*` + regexp.QuoteMeta(reason) + `[^\n]*"` + regexp.QuoteMeta(kind) + `"`)
	if !refusal.MatchString(s.out) {
		return fmt.Errorf("no refusal of the %q route naming %s:\n%s", kind, reason, s.out)
	}
	return nil
}

func (s *wvaState) vendorRecordsNothing() error {
	if calls := s.vendor.seen(); len(calls) != 0 {
		return fmt.Errorf("the fake vendor recorded %q for a refused route", calls)
	}
	return nil
}

func (s *wvaState) keyRouteMounts() error {
	if strings.Contains(s.out, "kind-withdrawn") || strings.Contains(s.out, "deepseek (llm.deepseek) at") {
		return fmt.Errorf("the api-key route did not mount:\n%s", s.out)
	}
	if want := "POST /v1/messages key=" + wvaKey; !slices.Contains(s.vendor.seen(), want) {
		return fmt.Errorf("vendor calls = %q, want one %q", s.vendor.seen(), want)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Scenario: Older logs still load and the key route is unchanged
// ---------------------------------------------------------------------------

func (s *wvaState) committedLog(rel string) error {
	b, err := os.ReadFile(filepath.Join(kvaModuleRel, filepath.FromSlash(rel)))
	if err != nil {
		return fmt.Errorf("the committed log %s: %w", rel, err)
	}
	s.logRel, s.log = rel, b
	return nil
}

func (s *wvaState) logNamesKind(version int, typ, kind string) error {
	header := fmt.Appendf(nil, `"type":%q,"pv":%d,`, typ, version)
	named := fmt.Appendf(nil, `\"kind\":\"%s\"`, kind)
	for _, line := range bytes.Split(s.log, []byte("\n")) {
		if bytes.Contains(line, header) && bytes.Contains(line, named) {
			return nil
		}
	}
	return fmt.Errorf("%s holds no version %d %s event naming the %q credential kind", s.logRel, version, typ, kind)
}

func (s *wvaState) importLog(_ string) error {
	code, out, err := s.dsh("", "session", "import", filepath.Join(kvaModuleRel, filepath.FromSlash(s.logRel)))
	if err != nil {
		return err
	}
	m := wvaImported.FindStringSubmatch(out)
	if code != 0 || m == nil {
		return fmt.Errorf("dsh session import exits %d:\n%s", code, out)
	}
	s.id = m[1]
	return nil
}

func (s *wvaState) rebuildReplays(_, _ string) error {
	code, out, err := s.dsh("", "store", "rebuild", "--session", s.id)
	if err != nil {
		return err
	}
	if code != 0 || !strings.Contains(out, "rebuilt 1 session(s)") {
		return fmt.Errorf("dsh store rebuild exits %d:\n%s", code, out)
	}
	code, out, err = s.dsh("", "store", "rebuild", "--session", s.id, "--verify", "--json")
	if err != nil {
		return err
	}
	var v struct {
		Sessions    int   `json:"sessions"`
		Differences []any `json:"differences"`
		Conflicts   []any `json:"conflicts"`
	}
	if i := strings.Index(out, "{"); code != 0 || i < 0 || json.Unmarshal([]byte(out[i:]), &v) != nil || v.Sessions != 1 || len(v.Differences)+len(v.Conflicts) != 0 {
		return fmt.Errorf("dsh store rebuild --verify exits %d:\n%s", code, out)
	}
	return nil
}

func (s *wvaState) exportsByteForByte(_ string) error {
	path := filepath.Join(s.root, "export.jsonl")
	code, out, err := s.dsh("", "session", "export", s.id, "--out", path)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("dsh session export exits %d:\n%s", code, out)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, s.log) {
		return fmt.Errorf("the exported log differs from %s:\n--- got\n%s\n--- want\n%s", s.logRel, got, s.log)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Godog wiring
// ---------------------------------------------------------------------------

func InitializeScenario_connectors_plugins_credentials_and_operations_withdraw_vendor_account_sign_in(ctx *godog.ScenarioContext) {
	s := &wvaState{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if wvaOuterT == nil || wvaHook == "" {
			return c, errors.New("the suite must run from TestE2E_connectors_plugins_credentials_and_operations_withdraw_vendor_account_sign_in")
		}
		*s = wvaState{}
		return c, nil
	})
	ctx.After(func(c context.Context, _ *godog.Scenario, _ error) (context.Context, error) {
		s.close()
		return c, nil
	})

	ctx.Step(`^a real testhook dsh on a temp home with no provider keys$`, s.realDshOnTempHome)
	ctx.Step(`^the built-in catalogue resolves no "([^"]+)" component$`, s.catalogueLacks)
	ctx.Step(`^the "([^"]+)" profile boots in-process on the temp home with route "([^"]+)" on the fake vendor$`, s.bootProfile)
	ctx.Step(`^the booted "([^"]+)" tree lists no "([^"]+)" component$`, s.bootedNoComponent)
	ctx.Step(`^the booted "([^"]+)" tree serves no sign-in callback route$`, s.bootedNoCallbackRoute)
	ctx.Step(`^the booted "([^"]+)" tree lists no "([^"]+)" credential kind$`, s.bootedNoCredentialKind)
	ctx.Step(`^the booted "([^"]+)" tree serves route "([^"]+)" with the "([^"]+)" credential kind$`, s.bootedRouteCredential)
	ctx.Step(`^the booted "([^"]+)" tree serves the web route "([^"]+)"$`, s.bootedWebRoute)
	ctx.Step(`^every shipped profile's composed configuration is listed with "([^"]+)"$`, s.listProfiles)
	ctx.Step(`^no profile lists a "([^"]+)" component$`, s.noComponent)
	ctx.Step(`^no profile configures the "([^"]+)" credential kind$`, s.noCredentialKind)
	ctx.Step(`^the web profile is started on the temp home and its launch link is exchanged$`, s.startWeb)
	ctx.Step(`^the web host answers "([^"]+)" with (\d+) while it answers "([^"]+)" with (\d+)$`, s.webAnswers)

	ctx.Step(`^a recording httptest fake vendor$`, s.recordingVendor)
	ctx.Step(`^a headless dsh run mounts route "([^"]+)" on the fake vendor with credential "([^"]+)"$`, s.headlessMount)
	ctx.Step(`^the route's entry fails to mount with an error naming the "([^"]+)" credential kind and "([^"]+)"$`, s.mountRefused)
	ctx.Step(`^the fake vendor records no request$`, s.vendorRecordsNothing)
	ctx.Step(`^the route's entry mounts and the fake vendor records a model request carrying the route's key$`, s.keyRouteMounts)

	ctx.Step(`^the committed session log "([^"]+)" written before the removal$`, s.committedLog)
	ctx.Step(`^the log holds a version (\d+) "([^"]+)" event naming the "([^"]+)" credential kind$`, s.logNamesKind)
	ctx.Step(`^the log is imported with "([^"]+)"$`, s.importLog)
	ctx.Step(`^"([^"]+)" replays it without error and "([^"]+)" finds no difference$`, s.rebuildReplays)
	ctx.Step(`^"([^"]+)" writes the log back byte for byte$`, s.exportsByteForByte)
	ctx.Step(`^an httptest fake vendor with listing, image input and rate-limit responses$`, func() error { return s.kva.fakeVendor() })
	ctx.Step(`^the vendor's API key is held in a keychain-wrapped store$`, func() error { return s.kva.vendorKeyInKeychainStore() })
	ctx.Step(`^the vendor provider reads the model listing$`, func() error { return s.kva.readListing() })
	ctx.Step(`^the listing request is a keyed "([^"]+)"$`, func(line string) error { return s.kva.listingRequestKeyed(line) })
	ctx.Step(`^the listing frame equals the recorded frame "([^"]+)"$`, func(rel string) error { return s.kva.listingEqualsGolden(rel) })
	ctx.Step(`^the vendor provider sends an image to a text-only model and then to an image model the vendor rate-limits once$`, func() error { return s.kva.imageExchange() })
	ctx.Step(`^the text-only model is refused "([^"]+)" before any request$`, func(code string) error { return s.kva.textOnlyRefused(code) })
	ctx.Step(`^the image request and back-off equal the recorded frames "([^"]+)"$`, func(rel string) error { return s.kva.imageEqualsGolden(rel) })
}

// TestE2E_connectors_plugins_credentials_and_operations_withdraw_vendor_account_sign_in
// runs the stage 6.12 scenarios (DH-ADR-41): no sign-in surface on the real dsh,
// the account kind refused at mount, and an older log that still loads while
// the key route's frames are unchanged.
func TestE2E_connectors_plugins_credentials_and_operations_withdraw_vendor_account_sign_in(t *testing.T) {
	wvaOuterT = t
	wvaHook = launcher.Build(t, kvaModuleRel, "./cmd/dsh", "testhook")
	wvaTermHost = launcher.Build(t, kvaModuleRel, "./internal/testkit/web/testdata/termhost")
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_connectors_plugins_credentials_and_operations_withdraw_vendor_account_sign_in,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"connectors_plugins_credentials_and_operations_withdraw_vendor_account_sign_in.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("withdraw vendor-account sign-in scenarios failed")
	}
}

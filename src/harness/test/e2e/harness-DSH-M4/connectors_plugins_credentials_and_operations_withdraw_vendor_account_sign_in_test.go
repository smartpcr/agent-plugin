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

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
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

// ---------------------------------------------------------------------------
// Scenario: Account credential refused at mount
// ---------------------------------------------------------------------------

// wvaVendor records every request and answers a model request with one short
// text reply.
type wvaVendor struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []string
}

func (s *wvaState) recordingVendor() error {
	v := &wvaVendor{}
	v.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		v.mu.Lock()
		v.calls = append(v.calls, r.Method+" "+r.URL.Path+" key="+r.Header.Get("x-api-key"))
		v.mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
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

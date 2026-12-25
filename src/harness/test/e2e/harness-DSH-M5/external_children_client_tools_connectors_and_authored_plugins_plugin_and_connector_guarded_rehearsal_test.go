//go:build e2e

package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	pluginstool "github.com/smartpcr/agent-plugin/src/harness/internal/boot/plugins/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/mcp/oauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/stream"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/query"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/fakeoauth"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubplugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	webkit "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/prompt"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/connectionspage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/settings"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/toolcard"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/plugin/host"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// The e2e suite of Stage 5.10 (DH-S-52, P-213, P-214). The sign-out scenarios
// drive the code itself: mcp.fleet with its accounts behind the host listener,
// the connections page's own routes, and a stored session that is the tool log.
// The trace and the scenario's testing.TB are woiTrace and pfoTB of the sibling
// suites.

const (
	pcgFeature = "external_children_client_tools_connectors_and_authored_plugins_plugin_and_connector_guarded_rehearsal.feature"
	pcgBranch  = "ws/harness-DSH-M5/phase-external-children-client-tools-connectors-and-authored-plugins-stage-plugin-and-connector-guarded-rehearsal-e2e"

	// Stage 5.10's pull request, its squash commit on main, and the commit the
	// passing review and the live rehearsal are of.
	pcgPR       = 935
	pcgSquash   = "7e021f31c0771d92e66462e3332ab6e0d201a5d4"
	pcgReviewed = "4eb7e2622941586afa2b3f7a7ee2bf22814e5c9f"
	pcgRecord   = "docs/stories/harness-DSH-M5/evidence/runs/DH-S-52-guarded-wsl-4eb7e26.txt"

	// pcgDraft is the description of this stage's own pull request before it
	// exists. It is not committed, so it never stands in for GitHub's.
	pcgDraft      = ".forge/pr-description.md"
	pcgAfterMerge = "Security review after the merge (P-214)"

	// What names the signed-in route's model and the hosted service. With the
	// first unset the record stands in, and the step says so; with the second
	// unset the hosted scenario is not registered (pcgTags).
	pcgRoute     = "DSH_SCENARIO_CLAUDE_CODE_MODEL"
	pcgHostedURL = "DSH_HOSTED_OAUTH_MCP_URL"
	pcgKey       = "secret://dshtest/attach-key"

	pcgRefused  = "mcp/authorization-required"
	pcgAccess   = "pcg-canary-access"
	pcgDriver   = "TestHostedAccountDriver"
	pcgRequired = pcgDriver + "/connect," + pcgDriver + "/settings"
	pcgNoBin    = "required scenario skipped: DSH_BIN is not set: the built dsh (listed in DSH_REQUIRE_SCENARIOS)"
)

// pcgFiles are the files of P-214 (7): P-37's, the change's own, and
// fleet.go, which the change needed.
var pcgFiles = append(slices.Clone(malP37Files),
	"src/harness/internal/connect/mcp/conn/errors.go",
	"src/harness/internal/connect/mcp/fleet/fleet.go",
	"src/harness/internal/tools/service.go",
	"src/harness/internal/tools/core/core.go",
	"src/harness/internal/tools/core/pipeline.go",
	"src/harness/internal/ui/connectionspage/accounts.go",
	"src/harness/internal/ui/connectionspage/page.go",
	"src/harness/internal/ui/toolcard/toolcard.go")

var (
	pcgOuterT *testing.T
	pcgTool   = strings.Repeat("t", 60)
	pcgLong   = strings.Repeat("a", 45)
	pcgNames  = map[string]string{"web": "web", "A": pcgLong, "B": pcgLong + "_b", "C": strings.Repeat("c", 44), "L": strings.Repeat("l", 64)}
	pcgRoot   = func() string { p, _ := filepath.Abs("../../../../.."); return p }()

	// What several scenarios use is made once per run of the suite.
	pcgTmp  string
	pcgBins map[string]string
	pcgRuns map[string]*pcgRun
	pcgSeen *browser.Info
)

type pcgRun struct {
	code int
	out  string // stdout, then stderr
}

// pcgOwner allows every ask once; during runs while the ask waits.
type pcgOwner struct {
	human.Registry
	asks   atomic.Int32
	during func()
}

func (o *pcgOwner) Ask(context.Context, human.Item) (human.Answer, human.Actor, error) {
	o.asks.Add(1)
	if o.during != nil {
		o.during()
	}
	return human.Answer{Outcome: human.OutcomeAllowedOnce}, human.Actor{Channel: "tui", Name: "ana"}, nil
}

// pcgHost is one started host: mcp.fleet with OAuth servers behind the
// listener, and the connections page's routes over it.
type pcgHost struct {
	root   *cordis.Context
	iss    *fakeoauth.Issuer
	store  *secret.Store
	gate   *sharing.Gate
	owner  *pcgOwner
	logs   *cordis.MemoryExporter
	tools  tools.Service
	scopes scope.Table
	accts  *mcp.Accounts
	health *mcp.Health
	deps   settings.Deps
	page   *httptest.Server
	count  string // the file the stub servers count their tool calls in
}

// pcgCall is one call and what it left behind.
type pcgCall struct {
	id, server, name string
	res              tools.Result
	events           []string
	asks, sent       int
}

type pcgState struct {
	cpjState

	web             *pcgWeb
	record, section []string // the rehearsal's record, and one test's lines of it

	entries map[string]*pcgRun
	last    *pcgRun

	host    *pcgHost
	cases   map[string]*pcgHost
	answers map[string]string
	held    tools.StepView
	after   []string // the tools offered after the withdrawal
	limited scope.Key
	calls   []pcgCall

	layout home.Layout
	store  *sqlite.Store
	sess   session.Handle
	query  *query.Service
	tr     *transcript.Service
	n      int
	drawn  []string

	git     alrGit
	reviews []pcgReview
	review  pcgReview
	body    string // the pull request's description
	merged  time.Time
	ids     [2]string
}

// step is a step's body as a godog step.
func (s *pcgState) step(f func()) func() error { return func() error { return s.tb.run(f) } }

func (s *pcgState) wait(what string, ok func() bool) {
	if err := pfoPoll(ok); err != nil {
		s.tb.Fatalf("waiting for %s: %v", what, err)
	}
}

func (s *pcgState) need(ok bool, f string, a ...any) {
	if !ok {
		s.tb.Errorf(f, a...)
	}
}

// ---- An attach on dsh web, consented to in Chrome ---------------------------

// pcgWeb is dsh web of the checkout on a scratch home, driven from the installed
// Chrome. Its model is a stand-in on loopback that makes the call a step names;
// everything after that choice is dsh's own.
type pcgWeb struct {
	home     home.Layout
	src      string // the plugin directory the attach names
	host     *launcher.Host
	page     *browser.Browser
	origin   string
	sessions []string
	asked    []string // the text of each approval the owner allowed
	config   map[string]string
	plugins  map[string]string
	source   map[string]string

	mu      sync.Mutex
	call    []string // the model's next tool call: its name and arguments
	n       int
	offered []string // the tools the last request declared
}

func (w *pcgWeb) serve(rw http.ResponseWriter, r *http.Request) {
	var req struct {
		Tools []struct{ Function struct{ Name string } }
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	reply := model.ChatText("Done.")
	// A request without tools (a title) takes no call.
	if len(req.Tools) > 0 {
		w.offered = nil
		for _, t := range req.Tools {
			w.offered = append(w.offered, t.Function.Name)
		}
		if w.call != nil {
			w.n++
			reply, w.call = mapcToolCall(fmt.Sprintf("call_%d", w.n), w.call[0], w.call[1]), nil
		}
	}
	for k, v := range reply.Header {
		rw.Header()[k] = v
	}
	_, _ = io.WriteString(rw, reply.Body)
}

// filesOf maps every path under dir to its bytes, and a directory to "".
func (s *pcgState) filesOf(dir string) map[string]string {
	out := map[string]string{}
	s.must(filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		var b []byte
		if !d.IsDir() {
			if b, err = os.ReadFile(p); err != nil {
				return err
			}
		}
		out[filepath.ToSlash(rel)] = string(b)
		return nil
	}))
	return out
}

func pcgPaths(files map[string]string) []string { return slices.Sorted(maps.Keys(files)) }

// pcgStub is the plugin's program, on the PATH of the host only.
const pcgStub = "stub-plugin"

// pluginDir is a scratch plugin directory: the text its tool answers with, and a
// manifest that requests caps and names the stub's program, which the host finds
// on its PATH as DH-E-EXT-3's finds its interpreter. The program is not in the
// directory, whose files the attach copies: the first start of a new executable
// is slow on Windows, and it would be spent out of the sandbox's launch limit.
func (s *pcgState) pluginDir(caps []plugin.Capability) string {
	bin := s.build(pcgStub, "src/harness", stubplugin.Package)
	opts := stubplugin.Options{Name: "stub", Version: "1.0.0", TextFile: "greeting.txt"}
	src := filepath.Join(s.tb.TempDir(), "stub")
	temphome.Write(s.tb, filepath.Join(src, opts.TextFile), pcgGreeting)
	raw, err := json.Marshal(plugin.Manifest{Format: plugin.ManifestFormat, Name: plugin.ID(opts.Name), Version: opts.Version, Protocol: plugin.ProtocolPlugin,
		ProtocolVersions: []int{1}, Capabilities: caps, Run: plugin.Run{Command: pcgStub, Args: opts.Flags()}})
	s.must(err)
	temphome.Write(s.tb, filepath.Join(src, plugin.ManifestFile), string(raw))
	// Its first start, which ends at once for want of input.
	_, err = s.run(time.Minute, bin, "-name", opts.Name)
	s.must(err)
	return src
}

func (s *pcgState) webHost() {
	kit := &mapcTB{TB: s.tb}
	s.tb.Cleanup(func() {
		if err := kit.end(); err != nil {
			s.tb.Errorf("%v", err)
		}
	})
	// Before the host starts, so that Chrome does not start beside a new program.
	s.chrome()
	w := &pcgWeb{home: temphome.New(s.tb)}
	s.web = w
	caps := slices.Clone(mapcOffer)
	if runtime.GOOS == "windows" {
		// A Windows restricted token cannot deny the network, so the plugin asks for it.
		caps = append(caps, plugin.Capability{Name: plugin.CapNetOutbound})
	}
	var creator string
	s.must(kit.run(func() { creator = mapcCreatorDecl(kit) }))
	w.src = s.pluginDir(caps)
	root := w.home.Root()
	temphome.Write(s.tb, profile.LayerPath(root, profile.Web), "# the owner's layer: an attach never edits it\n[]\n")
	// The parent of the approved copies is there before, as in DH-E-EXT-3.
	s.must(os.MkdirAll(filepath.Join(root, "plugins", "attached"), 0o700))

	endpoint := httptest.NewServer(http.HandlerFunc(w.serve))
	s.tb.Cleanup(endpoint.Close)
	layer := filepath.Join(s.tb.TempDir(), "run.yml")
	temphome.Write(s.tb, layer, fmt.Sprintf(`- id: host.launch
  name: host.launch
  merge: {open: false}
- insert:
    - id: keyed
      name: %s
      config: {baseURL: %q, key: %q, models: [gpt-test]}
    - id: preset.creator
      name: agent.preset
      config:
%s
- id: host.conversation
  merge: {route: openai-chat, models: [gpt-test]}
- id: sharing
  name: host.sharing
  merge:
    kinds:
      model-request: {enabled: true, endpoint: %q}
`, builtin.OpenAIChatName, endpoint.URL+"/v1", pcgKey, creator, endpoint.URL))
	w.config, w.plugins, w.source = s.filesOf(w.home.Config()), s.filesOf(filepath.Join(root, "plugins")), s.filesOf(w.src)

	w.host = launcher.Spawn(lssHostTB{s.tb}, launcher.Program{
		Argv: []string{s.build("termhost", "src/harness", webkit.TermHost), s.build("dsh", "src/harness", "./cmd/dsh"), "--home", root, "--layer", layer, "web", "--port", "0", "--no-open"},
		Env: append(mapcIsolated(s.tb.TempDir()), "DSH_HOME="+root,
			"PATH="+filepath.Dir(pcgBins[pcgStub])+string(os.PathListSeparator)+os.Getenv("PATH"), secret.MustParse(pcgKey).EnvName()+"=dshtest-attach"),
	})
	link := ""
	s.wait("the launch link", func() bool {
		link = lssLaunchLink.FindString(lssControls.ReplaceAllString(w.host.Stderr.String(), ""))
		return link != ""
	})
	w.origin, _, _ = strings.Cut(link, "/?token=")
	// The page's calls have no deadline of their own; a scenario takes under a minute.
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	s.tb.Cleanup(cancel)
	dir := filepath.Join(s.tb.TempDir(), "chrome")
	page, err := pcgWithin(pcgChromeLimit, "starting Chrome", func() (*browser.Browser, error) { return browser.New(ctx, dir) })
	s.must(err)
	w.page = page
	s.tb.Cleanup(func() {
		if _, err := pcgWithin(pcgChromeLimit, "Chrome's end", func() (struct{}, error) { return struct{}{}, page.Close() }); err != nil {
			s.tb.Errorf("closing Chrome: %v", err)
		}
	})
	s.must(w.page.Navigate(link))
	for range 2 {
		w.sessions = append(w.sessions, s.newSession(s.tb.TempDir()))
	}
}

const pcgToken = `JSON.parse(document.body.getAttribute('hx-headers') || '{}')['X-DSH-Token']`

// newSession starts a session of the creator preset in dir from the page.
func (s *pcgState) newSession(dir string) string {
	arg, _ := json.Marshal(dir)
	got, err := browser.Eval[string](s.web.page, `(async (dir) => {
  const post = async (path, body) => (await fetch(path, {method: 'POST', body: new URLSearchParams(body), headers: {'X-DSH-Token': `+pcgToken+`, 'Accept': 'application/json'}})).text();
  const workspace = JSON.parse(await post('/workspaces', {path: dir})).id;
  return post('/sessions', {workspace, preset: 'creator', route: 'openai-chat', model: 'gpt-test', requestId: 'pcg-' + Date.now()});
})(`+string(arg)+`)`)
	s.must(err)
	var made struct{ Session string }
	if json.Unmarshal([]byte(got), &made) != nil || made.Session == "" {
		s.tb.Fatalf("the page started no creator session: %s", lssPublishable(got))
	}
	return made.Session
}

// events are the session's stored events, read as another process on the home.
func (s *pcgState) events(sid string) []event.Record {
	ctx := context.Background()
	st, err := sqlite.OpenHome(ctx, s.web.home)
	s.must(err)
	defer func() { s.must(st.Close(ctx)) }()
	o, err := query.New(st).Observe(ctx, session.ID(sid), query.Window{Limit: 1000})
	s.must(err)
	return o.Events
}

func pcgOf(evs []event.Record, typ string) []string {
	var out []string
	for _, e := range evs {
		if e.Type == typ {
			out = append(out, e.Payload)
		}
	}
	return out
}

const pcgPending = `section.ia[data-state="pending"]`

// act does one key or mouse action. The live page may redraw the element after
// the driver found it; Chrome then refuses the node before any key or press is
// sent, so only that refusal is tried again and nothing is done twice.
func (s *pcgState) act(do func() error) {
	var err error
	s.wait("an element the page has not redrawn", func() bool {
		err = do()
		return err == nil || !strings.Contains(err.Error(), "Could not find node with given id")
	})
	s.must(err)
}

// turn prompts the session from its page; the model answers with one call of
// tool. The owner allows each approval the page shows. It returns the call's
// result.
func (s *pcgState) turn(sid, tool, args string) string {
	w := s.web
	from := len(s.events(sid))
	w.mu.Lock()
	w.call = []string{tool, args}
	w.mu.Unlock()
	s.must(w.page.Navigate(w.origin + "/sessions/" + sid))
	s.wait("the composer", func() bool {
		ok, err := browser.Eval[bool](w.page, woiComposer)
		return err == nil && ok
	})
	s.act(func() error { return w.page.SendKeys("#composer-text", "Make the call.") })
	s.act(func() error { return w.page.Click("#composer-send") })
	var evs []event.Record
	seen := ""
	s.wait("the end of the turn that calls "+tool, func() bool {
		card, err := browser.Eval[[]string](w.page, `[...document.querySelectorAll('`+pcgPending+`')].slice(0, 1).flatMap((c) => [c.id || c.textContent, c.textContent])`)
		if err == nil && len(card) == 2 && card[0] != seen {
			seen = card[0]
			w.asked = append(w.asked, card[1])
			s.act(func() error { return w.page.Click(pcgPending + ` button[value="allowed-once"]`) })
			return false
		}
		evs = s.events(sid)[from:]
		// A reader sees a turn still open as interrupted.
		ends := pcgOf(evs, event.TurnEndType.Name())
		return len(ends) == 1 && strings.Contains(ends[0], `"completed"`)
	})
	got := pcgOf(evs, event.ToolResult.Name())
	if len(got) != 1 {
		s.tb.Fatalf("the turn left %d tool results, want one: %q", len(got), got)
	}
	s.tb.Logf("%s answered %s", tool, fsdTail(got[0], 1))
	return got[0]
}

func (s *pcgState) attaches() {
	args, _ := json.Marshal(map[string]string{"action": "attach", "dir": s.web.src})
	got := s.turn(s.web.sessions[0], pluginstool.ToolName, string(args))
	if n := len(pcgOf(s.events(s.web.sessions[0]), host.AttachedType.Name())); n != 1 || !strings.Contains(got, `\"attached\":`) {
		s.tb.Fatalf("the log holds %d plugin-host/attached; the attach answered %s", n, got)
	}
	s.need(maps.Equal(s.filesOf(s.web.home.Config()), s.web.config), "the attach changed the home's configuration")
}

func (s *pcgState) consentShown() {
	if len(s.web.asked) != 1 {
		s.tb.Fatalf("the page asked %d times, want once: %q", len(s.web.asked), s.web.asked)
	}
	s.tb.Logf("the consent read: %s", strings.Join(strings.Fields(s.web.asked[0]), " "))
	for _, want := range []string{"plugin stub", "sha256:", "command " + pcgStub + " ", plugin.CapToolsOffer} {
		s.need(strings.Contains(s.web.asked[0], want), "the consent does not show %q", want)
	}
}

const pcgGreeting = "hello from a model-written plugin"

func (s *pcgState) greets() {
	got := s.turn(s.web.sessions[0], mapcGreet, "{}")
	s.need(strings.Contains(got, pcgGreeting), "%s answered %s", mapcGreet, got)
}

// onlyThere asks the second session, whose own calls reach no plugin.
func (s *pcgState) onlyThere() {
	second := s.web.sessions[1]
	list := s.turn(second, pluginstool.ToolName, `{"action":"list"}`)
	s.need(!strings.Contains(list, "stub") && strings.Contains(list, "done"), "the second session lists %s", list)
	s.need(slices.Contains(s.web.offered, pluginstool.ToolName) && !slices.Contains(s.web.offered, mapcGreet), "the second session is offered %q", s.web.offered)
	got := s.turn(second, mapcGreet, "{}")
	s.need(strings.Contains(got, string(tools.CodeNotStarted)) && !strings.Contains(got, pcgGreeting), "the second session's call answered %s", got)
	s.need(len(pcgOf(s.events(second), host.AttachedType.Name())) == 0, "the second session holds an attachment")
}

// profileSame compares this run's bytes, once while the plugin is attached and
// once after the host has stopped.
func (s *pcgState) profileSame() {
	w := s.web
	layer, err := filepath.Rel(w.home.Config(), profile.LayerPath(w.home.Root(), profile.Web))
	s.must(err)
	layer = filepath.ToSlash(layer)
	for _, when := range []string{"while the plugin is attached", "after the host stopped"} {
		if when == "after the host stopped" {
			s.must(w.host.Stop())
		}
		now := s.filesOf(w.home.Config())
		s.need(now[layer] != "" && maps.Equal(now, w.config), "%s the configuration is %q, was %q", when, now, w.config)
		s.tb.Logf("%s %s holds the same %d bytes (SHA-256 %x)", when, layer, len(now[layer]), sha256.Sum256([]byte(now[layer])))
	}
}

func (s *pcgState) copies() map[string]string {
	return s.filesOf(filepath.Join(s.web.home.Root(), "plugins", "attached"))
}

func (s *pcgState) copyMade() {
	got := map[string]string{}
	for p, b := range s.copies() {
		if m := regexp.MustCompile(`/stub/code/[0-9a-f]{64}/(.+)$`).FindStringSubmatch("/" + p); m != nil {
			got[m[1]] = b
		}
	}
	s.need(maps.Equal(got, s.web.source), "the approved copy holds %q, the plugin directory %q", pcgPaths(got), pcgPaths(s.web.source))
	s.tb.Logf("the home holds %q", pcgPaths(s.copies()))
}

func (s *pcgState) sourceChanges() {
	temphome.Write(s.tb, filepath.Join(s.web.src, "greeting.txt"), "changed after the consent")
	s.greets()
}

// sessionEnds deletes the first session from the second one's page: a session's
// own page leaves as soon as it is gone, which can be before the answer is read.
func (s *pcgState) sessionEnds() {
	first := s.web.sessions[0]
	s.must(s.web.page.Navigate(s.web.origin + "/sessions/" + s.web.sessions[1]))
	code, err := browser.Eval[int](s.web.page, `fetch('/sessions/`+first+`', {method: 'DELETE', headers: {'X-DSH-Token': `+pcgToken+`, 'Accept': 'application/json'}}).then((r) => r.status)`)
	s.must(err)
	s.need(code/100 == 2, "ending the session answered %d", code)
}

// copyDropped: deleting a session takes its log with it, so what is left to see
// is the store without the session and the home without the copy.
func (s *pcgState) copyDropped() {
	ctx := context.Background()
	st, err := sqlite.OpenHome(ctx, s.web.home)
	s.must(err)
	defer func() { s.must(st.Close(ctx)) }()
	_, err = query.New(st).Observe(ctx, session.ID(s.web.sessions[0]), query.Window{})
	s.need(err != nil && strings.Contains(err.Error(), "session/not-found"), "the store answers %v for the ended session", err)
	s.wait("the removal of the approved copy", func() bool { return len(s.copies()) == 0 })
	s.tb.Logf("the store answers %v; plugins/attached holds %q", err, pcgPaths(s.copies()))
}

func (s *pcgState) listingsSame() {
	s.must(s.web.host.Stop())
	for dir, before := range map[string]map[string]string{filepath.Join(s.web.home.Root(), "plugins"): s.web.plugins, s.web.src: s.web.source} {
		after := pcgPaths(s.filesOf(dir))
		s.need(slices.Equal(after, pcgPaths(before)), "%s lists %q, before %q", filepath.Base(dir), after, pcgPaths(before))
		s.tb.Logf("%s lists %q before and after", filepath.Base(dir), after)
	}
}

// ---- The live rehearsal's record -------------------------------------------

func (s *pcgState) readRecord() {
	b, err := os.ReadFile(filepath.Join(pcgRoot, filepath.FromSlash(pcgRecord)))
	s.must(err)
	b = []byte(strings.ReplaceAll(string(b), "\r\n", "\n"))
	if !plpSealed(b) {
		s.tb.Fatalf("%s does not end in the SHA-256 of its text", pcgRecord)
	}
	s.record = strings.Split(string(b), "\n")
	for _, l := range []string{"commit: " + pcgReviewed, "tree: clean (git status --porcelain --untracked-files=all is empty)",
		"Run kind: rehearsal", "preflight: claude-code answered a real prompt", "harness-gate: PASSED all 6 gates", "exit: 0"} {
		s.need(slices.Contains(s.record, l), "the record has no line %q", l)
	}
	s.git = alrGit{dir: pcgRoot}
	s.fetch(pcgReviewed)
	diff, err := s.git.changed(pcgReviewed, pcgSquash, "src", ":(exclude)src/harness/test/e2e")
	s.must(err)
	s.need(len(diff) == 0, "the code changed between the record's commit and the merge: %q", diff)
	s.tb.Logf("read the sealed record of the live run at %s", alr7(pcgReviewed))
}

// routeProved is the part of id that the stand-in model cannot prove: the same
// scenario with the signed-in Claude Code. With the route's model named it runs
// here (it needs Linux and fails elsewhere); without, the sealed record of the
// stage's own run on the merged code stands for it, and the step says so.
func (s *pcgState) routeProved(id string) error {
	return s.tb.run(func() {
		if os.Getenv(pcgRoute) != "" {
			name := map[string]string{"DH-E-BOOT-5": "TestAgentAttachesAPluginAfterConsent", "DH-E-EXT-3": "TestAuthoredPluginNeedsApprovalToRun"}[id]
			s.scenarios(id, "^"+name+"$", id, true, 45*time.Minute)
			s.onlyPassed(name)
			s.reportRows(id)
			return
		}
		s.tb.Logf("%s is not set, so no signed-in Claude Code runs here", pcgRoute)
		s.readRecord()
		end := slices.IndexFunc(s.record, func(l string) bool {
			return strings.Contains(l, `: {"kind":"scenario","id":"`+id+`","result":"passed","build":"`) && strings.Contains(l, `"os":"linux"`)
		})
		if end < 0 {
			s.tb.Fatalf("no passed report row of %s in the record", id)
		}
		start := end
		for start > 0 && !strings.HasPrefix(s.record[start-1], "--- ") {
			start--
		}
		s.section = s.record[start : end+2]
		s.tb.Logf("%s", s.evidence(`^(--- PASS: Test\w+ \(.*\))$`))
		s.tb.Logf("%s", s.evidence(`evidence: versions: (Claude Code \d\S+; Chromium \d\S+; Python \S+)$`))
		s.need(s.evidence(`evidence: attached copies after: \[(.*)\]$`) == "", "the approved copy outlived its session")
		s.need(!strings.Contains(strings.Join(s.section, "\n"), "--- FAIL"), "the record holds a failure")
	})
}

// evidence is the first group of re in the scenario's lines, which hold it once.
func (s *pcgState) evidence(re string) string {
	m := regexp.MustCompile(`(?m)`+re).FindAllStringSubmatch(strings.Join(s.section, "\n"), -1)
	if len(m) != 1 {
		s.tb.Fatalf("%d lines of the record match %s, want one", len(m), re)
	}
	return m[0][1]
}

// hostedPassed needs the two hosted scenarios themselves to have passed.
func (s *pcgState) hostedPassed() {
	s.onlyPassed("TestConnectionsSectionLinksAHostedAccount", "TestHostedAccountLinkedUsedAndUnlinked")
	s.reportRows("DH-E-CONNECT-3", "DH-E-UISET-5")
}

// hostedDropped needs the rehearsal to have dropped both: a run on the stub is
// never their result (P-6, P-214 (11)).
func (s *pcgState) hostedDropped() {
	s.readRecord()
	for _, id := range []string{"DH-E-CONNECT-3", "DH-E-UISET-5"} {
		s.need(slices.Contains(s.record, "require: "+id+" on the wsl lane: dropped (environment unavailable: hosted-oauth-mcp)"), "%s is not dropped in the record", id)
	}
}

// ---- Programs built from the checkout --------------------------------------

// run runs one program from the repository's root in the lane's environment. Past
// limit its whole process tree is killed and the error holds subprocess/deadline;
// an exit other than 0 is an error too.
func (s *pcgState) run(limit time.Duration, argv ...string) (string, error) {
	env := subprocess.Env(ldrGoEnv())
	bin, err := subprocess.Lookup(argv[0], env)
	if err != nil {
		return "", err
	}
	res, err := subprocess.Run(context.Background(), subprocess.Spec{Argv: append([]string{bin}, argv[1:]...), Dir: pcgRoot, Env: env,
		Launch: sandbox.Trusted("the suite's own programs")}, subprocess.RunOptions{Timeout: limit})
	out := string(res.Stdout.Bytes) + string(res.Stderr.Bytes)
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d", res.ExitCode)
	}
	if err != nil {
		err = fmt.Errorf("%s: %w\n%s", strings.Join(argv, " "), err, fsdTail(out, 30))
	}
	return out, err
}

// build builds pkg of the module mod once per suite, outside the repository. A
// `go build` was seen to write its output on a loaded Windows host and never
// return, so each try has a limit.
func (s *pcgState) build(name, mod, pkg string) string {
	if pcgBins[name] == "" {
		out, err := pcgTries(3, func(n int) (string, error) {
			out := filepath.Join(pcgTmp, fmt.Sprintf("%s-%d", name, n), name)
			if runtime.GOOS == "windows" {
				out += ".exe"
			}
			_, err := s.run(3*time.Minute, "go", "-C", mod, "build", "-o", out, pkg)
			if err != nil {
				s.tb.Logf("build %d of %s: %v", n, name, err)
			}
			return out, err
		})
		s.must(err)
		pcgBins[name] = out
	}
	return pcgBins[name]
}

// pcgTries makes at most most tries; only one killed at its limit gets another.
func pcgTries(most int, try func(n int) (string, error)) (string, error) {
	for n := 1; ; n++ {
		out, err := try(n)
		if n == most || !herr.Has(err, subprocess.ReasonDeadline) {
			return out, err
		}
	}
}

// pcgChromeLimit bounds what the kit leaves unbounded: it limits Chrome's start
// to browser.StartTimeout, then waits for as long as Chrome takes to end.
const pcgChromeLimit = time.Minute

const pcgFound = "browser.Require found "

// chrome is the Chrome that passed the preflight, which is made once per suite.
// browser.Require runs in a process of its own: a Chrome that does not end after
// it fails the scenario at the limit, and is killed with that process.
func (s *pcgState) chrome() browser.Info {
	if pcgSeen == nil {
		exe, err := os.Executable()
		s.must(err)
		out, err := s.run(pcgChromeLimit, exe, "-test.v", "-test.count=1", "-test.run=^TestPcgChromePassesThePreflight$")
		s.must(err)
		_, found, _ := strings.Cut(out, pcgFound)
		found, _, _ = strings.Cut(found, "\n")
		var info browser.Info
		s.must(json.Unmarshal([]byte(found), &info))
		pcgSeen = &info
	}
	s.tb.Logf("Chrome %s", pcgSeen.Version)
	return *pcgSeen
}

// pcgWithin is do's answer, or an error once limit has passed without one.
func pcgWithin[T any](limit time.Duration, what string, do func() (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	got := make(chan answer, 1)
	go func() {
		v, err := do()
		got <- answer{v, err}
	}()
	select {
	case a := <-got:
		return a.v, a.err
	case <-time.After(limit):
		var none T
		return none, fmt.Errorf("%s: no answer within %s", what, limit)
	}
}

func (s *pcgState) driverReady() {
	s.chrome()
	s.build("dsh", "src/harness", "./cmd/dsh")
}

// scenarios runs the scenario tests of run once per suite with the ids of
// required required, so one that does not run fails.
func (s *pcgState) scenarios(key, run, required string, withBin bool, limit time.Duration) {
	if pcgRuns[key] == nil {
		set := []string{"DSH_BROWSER=" + s.chrome().Path, "DSH_REQUIRE_SCENARIOS=" + required}
		if withBin {
			set = append(set, "DSH_BIN="+s.build("dsh", "src/harness", "./cmd/dsh"))
		}
		env := slices.DeleteFunc(ldrGoEnv(), func(kv string) bool {
			k, _, _ := strings.Cut(strings.ToUpper(kv), "=")
			return k == "COPILOT_SDK_AUTH_TOKEN" || k == "DSH_BIN" || strings.Contains(run, pcgDriver) && strings.HasPrefix(k, "DSH_HOSTED_OAUTH_MCP_")
		})
		at := time.Now()
		code, so, se, err := ldrExec(limit+time.Minute, pcgRoot, fsdEnv(env, set...), "go", "-C", "src/harness", "test", "-tags", "scenario",
			"-v", "-count=1", "-timeout", limit.String(), "-run", run, "./internal/testkit/scenarios")
		s.must(err)
		pcgRuns[key] = &pcgRun{code, so + se}
		s.tb.Logf("%s: exit %d after %.0fs", key, code, time.Since(at).Seconds())
	} else {
		s.tb.Logf("%s: the run an earlier scenario of this suite made", key)
	}
	s.last = pcgRuns[key]
}

// driver is P-214 (11)'s command, run once with DSH_BIN and once without.
func (s *pcgState) driver(withBin bool) {
	s.scenarios(fmt.Sprintf("driver bin=%v", withBin), "^"+pcgDriver+"$", pcgRequired, withBin, 20*time.Minute)
}

// hosted runs both hosted scenarios on the configured service, where the
// account's holder approves in the browser.
func (s *pcgState) hosted() {
	s.scenarios("hosted", "^(TestHostedAccountLinkedUsedAndUnlinked|TestConnectionsSectionLinksAHostedAccount)$", "DH-E-CONNECT-3,DH-E-UISET-5", true, 65*time.Minute)
}

// lines are the first groups of re in the last run's output.
func (s *pcgState) lines(re string) []string {
	var out []string
	for _, m := range regexp.MustCompile(`(?m)`+re).FindAllStringSubmatch(s.last.out, -1) {
		out = append(out, m[1])
	}
	return out
}

func (s *pcgState) authorisations() {
	s.need(s.last.code == 0, "the run exits %d:\n%s", s.last.code, fsdTail(s.last.out, 40))
	app := "dsh check"
	if os.Getenv(pcgHostedURL) != "" {
		app = os.Getenv("DSH_HOSTED_OAUTH_MCP_APP")
	}
	listed := fmt.Sprintf("%q", []string{app})
	after, left := s.lines(`evidence: authorisations after link: (.*)$`), s.lines(`evidence: authorisations after unlink: (.*)$`)
	s.need(slices.Equal(after, []string{listed, listed}) && slices.Equal(left, []string{"[]", "[]"}),
		"the service listed %q after link and %q after unlink", after, left)
}

func (s *pcgState) noCredentialShown() {
	got := s.lines(`\(3\) the menu shows: (.*)$`)
	s.need(len(got) == 1 && strings.Contains(got[0], "secret/not-configured"), "the menu shows %q", got)
	s.tb.Logf("the menu shows %q", got)
}

func (s *pcgState) onlyPassed(want ...string) {
	got := s.lines(`^ *--- PASS: (\S+)`)
	slices.Sort(got)
	if s.last.code != 0 || !slices.Equal(got, want) || strings.Contains(s.last.out, "--- SKIP:") {
		s.tb.Fatalf("exit %d with PASS lines %q, want %q and no skip:\n%s", s.last.code, got, want, fsdTail(s.last.out, 40))
	}
}

// reportRows needs one passed row of the built dsh for each id, and no other.
func (s *pcgState) reportRows(ids ...string) {
	b, err := os.ReadFile(pcgBins["dsh"])
	s.must(err)
	sum := sha256.Sum256(b)
	want := hex.EncodeToString(sum[:])
	rows := s.lines(`scenario report .*?: (\{"kind":"scenario".*\})$`)
	var got []string
	for _, r := range rows {
		var row struct{ ID, Result, Build string }
		s.must(json.Unmarshal([]byte(r), &row))
		s.need(row.Result == "passed" && row.Build == want, "row %+v, want passed for %s", row, want)
		s.tb.Logf("%s %s, build %s", row.ID, row.Result, row.Build)
		got = append(got, row.ID)
	}
	slices.Sort(got)
	s.need(slices.Equal(got, ids), "report rows of %q, want %q", got, ids)
}

func (s *pcgState) driverSignOut() {
	got := s.lines(`(after sign-out the view answers .*)$`)
	if len(got) != 1 || !strings.Contains(got[0], "The service accepted the revocation.") || !strings.Contains(got[0], "(revocation accepted)") ||
		!strings.Contains(got[0], `a call "`+pcgRefused+`: `) {
		s.tb.Fatalf("the driver logged %q", got)
	}
	s.tb.Logf("%s", got[0])
}

func (s *pcgState) driverRefused() {
	n := strings.Count(s.last.out, pcgNoBin)
	fails := s.lines(`^ *--- FAIL: (\S+/\S+)`)
	slices.Sort(fails)
	s.need(s.last.code == 1 && n == 2 && slices.Equal(fails, strings.Split(pcgRequired, ",")) && !strings.Contains(s.last.out, "--- SKIP:"),
		"exit %d, %d refusals, failed %q:\n%s", s.last.code, n, fails, fsdTail(s.last.out, 20))
}

// ---- The rehearsal entry (P-213) -------------------------------------------

func (s *pcgState) entry(stage, runs string) error {
	return s.tb.run(func() {
		s.entries = map[string]*pcgRun{}
		for _, run := range regexp.MustCompile(`\w+`).FindAllString(strings.ReplaceAll(runs, " and ", " "), -1) {
			code, so, se, err := ldrExec(time.Minute, pcgRoot, ldrGoEnv(), pcgBins["harness-gate"], "entry", "--story", "harness:DSH-M5",
				"--stage", stage, "--run", run, "--root", "tools/harness-gate/closure/testdata/m5/unbuilt")
			s.must(err)
			s.last = &pcgRun{code, so + se}
			s.entries[run] = s.last
			s.tb.Logf("%s %s: exit %d\n    |   %s", stage, run, code, strings.ReplaceAll(strings.TrimSpace(so+se), "\n", "\n    |   "))
		}
	})
}

func (s *pcgState) entryNames(run string, code int, kind, stages string) error {
	return s.tb.run(func() {
		s.last = s.entries[run]
		re := map[string]string{"not counted": `^not counted: DH-S-\d+: (.*)$`, "refused": `^  - DH-S-\d+: (.*)$`}[kind]
		var got []string
		for _, l := range s.lines(re) {
			got = append(got, regexp.MustCompile(`DH-S-(\d+)`).FindStringSubmatch(l)[1])
		}
		slices.Sort(got)
		s.need(s.last.code == code && slices.Equal(got, strings.Split(stages, ", ")), "exit %d naming %q, want %d naming %s", s.last.code, got, code, stages)
		s.need((kind == "refused") != strings.Contains(s.last.out, "admitted"), "a %s run and its admission disagree", kind)
	})
}

// ---- A host with OAuth servers ---------------------------------------------

func (s *pcgState) start(o fakeoauth.Options, servers ...string) *pcgHost {
	o.ClientID, o.AccessTokens = "dsh", []string{pcgAccess}
	h := &pcgHost{iss: fakeoauth.New(s.tb, o), owner: &pcgOwner{}, logs: &cordis.MemoryExporter{}, count: filepath.Join(s.tb.TempDir(), "calls")}
	cfg := mcp.Config{Servers: map[string]mcp.ServerConfig{}, DeferAbove: -1}
	for _, name := range servers {
		// CrashFrom is never reached: it makes the stub count its calls.
		srv := stubmcp.HTTPOAuth(s.tb, stubmcp.Options{Named: []string{pcgTool}, CrashFrom: 1 << 30, CountFile: h.count}, h.iss.URL, h.iss.Valid)
		cfg.Servers[name] = mcp.ServerConfig{URL: srv.HTTP.URL, OAuth: &mcp.OAuthConfig{Issuer: h.iss.URL, ClientID: "dsh"}}
	}
	h.root = cordis.New()
	h.root.Loggers().ClearExporters()
	h.root.Loggers().AddExporter(h.logs)
	s.tb.Cleanup(h.root.Dispose)
	dir := filepath.Join(s.tb.TempDir(), "secrets")
	h.store = secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)}))
	h.gate = sharing.New(pcgSharing(true), nil)
	out := egress.New(egress.Config{})
	s.tb.Cleanup(out.CloseIdleConnections)

	s.mounted(h.root.Use(scope.Component, cordis.None{}))
	s.mounted(h.root.Use(core.Component, cordis.None{}))
	s.mounted(h.root.Use(prompt.Component, prompt.Config{}))
	for _, provide := range []func() error{
		func() error {
			_, err := approval.Key.Provide(h.root, approval.New(approval.Config{Registry: h.owner}))
			return err
		},
		func() error {
			_, err := sandbox.ResolverKey.Provide(h.root, sandbox.Resolver(&sandboxtest.Resolver{}))
			return err
		},
		func() error {
			_, err := sandbox.ServiceKey.Provide(h.root, sandbox.Service(pfoTrusted{}))
			return err
		},
		func() error { _, err := secret.Key.Provide(h.root, h.store); return err },
		func() error { _, err := sharing.Key.Provide(h.root, h.gate); return err },
		func() error { _, err := egress.Key.Provide(h.root, out); return err },
	} {
		s.must(provide())
	}
	s.mounted(h.root.Use(listen.Component, listen.Config{Port: new(uint16(0))}))
	s.mounted(h.root.Use(access.Component, cordis.None{}))
	s.mounted(h.root.Use(web.Component, web.Config{}))
	s.mounted(h.root.Use(mcp.Component, cfg))
	s.mounted(h.root.Inject([]string{tools.Key.Name(), scope.TableKey.Name(), mcp.AccountsKey.Name(), mcp.HealthKey.Name()}, func(c *cordis.Context) (err error) {
		var errs [4]error
		h.tools, errs[0] = tools.Key.Get(c)
		h.scopes, errs[1] = scope.TableKey.Get(c)
		h.accts, errs[2] = mcp.AccountsKey.Get(c)
		h.health, errs[3] = mcp.HealthKey.Get(c)
		return errors.Join(errs[:]...)
	}))

	h.deps = settings.Deps{
		MCP:      func() ([]mcp.ServerHealth, bool) { return h.health.Servers(), true },
		Accounts: func() (connectionspage.Accounts, bool) { return h.accts, true },
		Hosted:   h.accts.Connectors,
		Audit:    func(string, ...any) {},
	}
	var origin string
	routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin },
		Peer: func(*http.Request) (listen.Peer, bool) { return woiPeer{access.OwnerPrincipal()}, true }})
	s.mounted(testkit.Tree(s.tb).Apply("routes", func(ctx *cordis.Context) error {
		_, err := routes.Handle(ctx, settings.ConnectionAccountRoutes(h.deps)...)
		return err
	}))
	h.page = httptest.NewServer(routes)
	s.tb.Cleanup(h.page.Close)
	origin = h.page.URL
	s.wait("the servers' first starts", func() bool {
		rows := h.health.Servers()
		return len(rows) == len(servers) && !slices.ContainsFunc(rows, func(r mcp.ServerHealth) bool { return r.Err == nil })
	})
	return h
}

func pcgSharing(on bool) sharing.Config {
	return sharing.Config{Kinds: map[sharing.Kind]sharing.Setting{sharing.MCP: {Enabled: on, Endpoint: "127.0.0.1"}}}
}

// press posts a button of the connections page as the owner.
func (s *pcgState) press(h *pcgHost, server, button string) string {
	form := url.Values{web.TokenField: {woiToken}}
	rq, err := http.NewRequest(http.MethodPost, h.page.URL+"/connections/"+server+"/"+button, strings.NewReader(form.Encode()))
	s.must(err)
	rq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rq.Header.Set("Origin", h.page.URL)
	rq.Header.Set("HX-Request", "true")
	resp, err := h.page.Client().Do(rq)
	s.must(err)
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	s.must(err)
	if resp.StatusCode != http.StatusOK {
		s.tb.Fatalf("%s of %s answers %d: %s", button, server, resp.StatusCode, b)
	}
	return string(b)
}

// link links server through the page, the issuer and the listener's callback.
func (s *pcgState) link(h *pcgHost, server string) {
	href := regexp.MustCompile(`id="account-` + server + `-authorize" href="([^"]+)"`)
	var auth []string
	s.wait("the authorization link of "+server, func() bool {
		auth = href.FindStringSubmatch(s.press(h, server, "authorize"))
		return auth != nil
	})
	back, err := h.iss.Approve(html.UnescapeString(auth[1]))
	s.must(err)
	browser := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := browser.Get(back.String())
	s.must(err)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		s.tb.Fatalf("the callback of %s answers %d, want 303", server, resp.StatusCode)
	}
	s.wait("the tools of "+server, func() bool { return slices.Contains(s.offered(h), mcp.ToolName(server, "echo")) })
}

func (s *pcgState) stepOf(h *pcgHost, k scope.Key) tools.StepView {
	v, err := h.tools.Resolve(context.Background(), tools.Target{Agent: agent.Ref{Session: "s1", Incarnation: 1}, Scope: k})
	s.must(err)
	s.tb.Cleanup(v.Release)
	return v
}

func (s *pcgState) offered(h *pcgHost) []string {
	v, err := h.tools.Resolve(context.Background(), tools.Target{Agent: agent.Ref{Session: "s1", Incarnation: 1}})
	s.must(err)
	defer v.Release()
	return pcgOffered(v)
}

func pcgOffered(v tools.StepView) []string {
	var out []string
	for _, d := range slices.Concat(tools.Declared(v), tools.Undisclosed(v)) {
		out = append(out, d.Name())
	}
	return out
}

func (s *pcgState) signOut(h *pcgHost, server string) string {
	b := s.press(h, server, "sign-out")
	if !strings.Contains(b, `data-outcome="unlinked" data-revocation="accepted"`) && s.cases == nil {
		s.tb.Fatalf("sign-out of %s answers:\n%s", server, b)
	}
	return b
}

func (s *pcgState) sent(h *pcgHost) int {
	b, _ := os.ReadFile(h.count)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

// ---- The stored session, which is the tool log ------------------------------

func (s *pcgState) openSession() {
	ctx := context.Background()
	create := s.n == 0
	if create {
		s.layout = temphome.New(s.tb)
	}
	root := cordis.New()
	root.Loggers().ClearExporters()
	s.tb.Cleanup(root.Dispose)
	st, err := sqlite.OpenHome(ctx, s.layout)
	s.must(err)
	svc := session.NewService(root, st, session.Config{})
	if create {
		s.sess, err = svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: "s1", Cwd: s.tb.TempDir()}})
	} else {
		s.sess, _, err = svc.Open(ctx, nil, "s1", session.OpenOptions{})
	}
	s.must(err)
	s.store, s.query = st, query.New(st)
	s.tr = transcript.New(transcript.Options{Query: func() (*query.Service, bool) { return s.query, true }})
	_, err = s.tr.Define(toolcard.Def())
	s.must(err)
	if create {
		s.tb.Cleanup(s.closeSession)
		turn, err := event.TurnStartType.Draft(event.TurnStart{Turn: 1})
		s.must(err)
		step, err := event.StepStartType.Draft(event.StepStart{Turn: 1, Step: 1})
		s.must(err)
		s.append(turn, step)
	}
}

func (s *pcgState) closeSession() {
	s.must(s.sess.Close(context.Background()))
	s.must(s.store.Close(context.Background()))
}

func (s *pcgState) append(ds ...event.Draft) {
	_, err := s.sess.AppendGroup(context.Background(), ds)
	s.must(err)
}

// asks appends the model's request to call name and returns the call's id.
func (s *pcgState) asks(name string) string {
	s.n++
	id := fmt.Sprintf("c%d", s.n)
	d, err := event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{
		Message: s.say("a"+id, vocab.ToolUseBlock(id, name, json.RawMessage(`{"text":"hi"}`)))})
	s.must(err)
	s.append(d)
	return id
}

func (s *pcgState) logged() []event.Record {
	o, err := s.query.Observe(context.Background(), "s1", query.Window{Limit: 1000})
	s.must(err)
	return o.Events
}

// call calls name in step v and keeps the call with what it left behind.
func (s *pcgState) call(h *pcgHost, v tools.StepView, server, name string) pcgCall {
	if s.sess == nil {
		s.openSession()
	}
	c := pcgCall{id: s.asks(name), server: server, name: name}
	before, asks, sent := len(s.logged()), int(h.owner.asks.Load()), s.sent(h)
	res, err := h.tools.ExecuteBatch(context.Background(), tools.Batch{View: v, Log: s.sess,
		Calls: []tools.CallRequest{{ID: c.id, Name: name, Arguments: `{"text":"hi"}`}}})
	s.must(err)
	c.res, c.asks, c.sent = res.Results[0], int(h.owner.asks.Load())-asks, s.sent(h)-sent
	for _, ev := range s.logged()[before:] {
		c.events = append(c.events, ev.Type)
	}
	s.calls = append(s.calls, c)
	s.tb.Logf("%s: %s at %s; logged %q, asked %d, sent %d", name, cmpOr(string(c.res.Code), "answered"), c.res.Stage, c.events, c.asks, c.sent)
	return c
}

func (c pcgCall) logs(typ string) int {
	n := 0
	for _, e := range c.events {
		if e == typ {
			n++
		}
	}
	return n
}

func (c pcgCall) refusedFor(stage tools.Stage) error {
	want := pcgRefused + `: MCP server "` + c.server + `" needs its account linked; nothing was sent`
	if c.res.Text != want || c.res.Code != pcgRefused || c.res.Stage != stage || !c.res.IsError {
		return fmt.Errorf("%s answers %q at %s, want %q at %s", c.name, c.res.Text, c.res.Stage, want, stage)
	}
	return nil
}

func (s *pcgState) card(id string) string {
	p, err := s.tr.Page(context.Background(), ui.Req{Lang: "en", Tab: "t1"}, "s1")
	s.must(err)
	return pcgCard(s.tb, p.Main.String(), id)
}

// pcgCard is the one card of call id in the page, cut at the next call's.
func pcgCard(tb testing.TB, page, id string) string {
	parts := strings.Split(page, `data-call="`+id+`"`)
	if len(parts) != 2 {
		tb.Fatalf("%d cards of call %s", len(parts)-1, id)
	}
	c, _, _ := strings.Cut(parts[1], `data-call="`)
	return c
}

// ---- Sign-out outcomes -----------------------------------------------------

func (s *pcgState) linkedCases() {
	ctx := context.Background()
	unset := func(h *pcgHost) {
		for _, tok := range []string{"access", "refresh"} {
			s.must(h.store.Unset(ctx, secret.MustParse("secret://mcp/web/g1/"+tok)))
		}
	}
	off := func(h *pcgHost) {
		h.gate.Configure(pcgSharing(false))
		s.wait("the accounts without their issuer client", func() bool {
			a := h.accts.Accounts(ctx)
			return len(a) == 1 && a[0].Phase == oauth.Unavailable
		})
	}
	notJSON := func(h *pcgHost) {
		_, err := h.store.Set(ctx, secret.MustParse("secret://mcp/web/grant"), secret.NewValue("not json"), secret.AnyRevision)
		s.must(err)
	}
	s.cases = map[string]*pcgHost{}
	for name, c := range map[string]struct {
		o      fakeoauth.Options
		breaks func(*pcgHost)
	}{
		"issuer accepts":         {},
		"issuer answers 503":     {o: fakeoauth.Options{RevokeStatus: http.StatusServiceUnavailable}},
		"sharing off":            {breaks: off},
		"saved tokens gone":      {breaks: unset},
		"grant not JSON":         {breaks: notJSON},
		"no revocation endpoint": {o: fakeoauth.Options{NoRevoke: true}},
	} {
		h := s.start(c.o, "web")
		s.link(h, "web")
		s.need(h.iss.Valid(pcgAccess) && h.iss.Counts().Revocations == 0, "%s: the account is not freshly linked", name)
		if c.breaks != nil {
			c.breaks(h)
		}
		s.cases[name] = h
	}
}

func (s *pcgState) signsOutCases() {
	s.answers = map[string]string{}
	for name, h := range s.cases {
		s.answers[name] = s.signOut(h, "web")
	}
}

func (s *pcgState) outcomes(t *godog.Table) error {
	return s.tb.run(func() {
		s.need(len(t.Rows) == len(s.cases)+1, "%d cases for %d rows", len(s.cases), len(t.Rows)-1)
		for _, r := range t.Rows[1:] {
			name, revocation, reason, requests := r.Cells[0].Value, r.Cells[1].Value, r.Cells[2].Value, r.Cells[3].Value
			a, n := s.answers[name], s.cases[name].iss.Counts().Revocations
			s.need(strings.Contains(a, `id="account-web-answer" role="status" data-outcome="unlinked" data-revocation="`+revocation+`"`), "%s: want %s in\n%s", name, revocation, a)
			s.need(strconv.Itoa(n) == requests, "%s: the issuer counts %d revocation requests, want %s", name, n, requests)
			s.need(revocation == "failed" == (reason != ""), "%s: the table gives no reason", name)
			if reason != "" {
				s.need(strings.Contains(a, "The revocation was not confirmed: <code>"+reason+"</code>."), "%s: no reason %s in\n%s", name, reason, a)
			}
			var warned []string
			for _, m := range s.cases[name].logs.Messages() {
				if m.Level == cordis.LevelWarn && strings.Contains(m.Text, "revocation") {
					warned = append(warned, m.Text)
				}
			}
			s.tb.Logf("%s: %s %s, %d requests, warnings %q", name, revocation, reason, n, warned)
			if reason == "" {
				s.need(len(warned) == 0, "%s: warned %q", name, warned)
			} else {
				s.need(len(warned) == 1 && strings.HasSuffix(warned[0], "revocation failed server=web reason="+reason), "%s: warned %q, want one with web and %s only", name, warned, reason)
			}
		}
	})
}

func (s *pcgState) advice() {
	for name, a := range s.answers {
		if strings.Contains(a, `data-revocation="failed"`) {
			s.need(strings.Contains(a, "</code>. Remove the authorization at the service."), "%s: no advice in\n%s", name, a)
		}
	}
}

func (s *pcgState) nothingTold() {
	for name, h := range s.cases {
		text := s.answers[name]
		for _, m := range h.logs.Messages() {
			text += "\n" + m.Text
		}
		for _, hidden := range []string{pcgAccess, "refresh-", fakeoauth.RefusedText} {
			s.need(!strings.Contains(text, hidden), "%s: the answer or the log holds %q", name, hidden)
		}
	}
}

func (s *pcgState) storesEmpty() {
	for name, h := range s.cases {
		left, err := h.store.Stored(context.Background())
		s.need(err == nil && len(left) == 0, "%s: the store keeps %v (%v)", name, left, err)
	}
}

// warnings is checked row by row in outcomes; here the total must agree.
func (s *pcgState) warnings() {
	n := 0
	for _, h := range s.cases {
		for _, m := range h.logs.Messages() {
			if strings.Contains(m.Text, "revocation failed") {
				n++
			}
		}
	}
	s.need(n == 4, "%d warnings of a failed revocation, want four", n)
}

// ---- Calls after a sign-out ------------------------------------------------

func pcgList(letters string) []string {
	var out []string
	for _, l := range strings.Split(letters, ", ") {
		out = append(out, pcgNames[l])
	}
	return out
}

func (s *pcgState) unlinkedHost(letters string) error {
	return s.tb.run(func() { s.host = s.start(fakeoauth.Options{}, pcgList(letters)...) })
}

func (s *pcgState) linkedHost(letters string) error {
	return s.tb.run(func() {
		s.host = s.start(fakeoauth.Options{}, pcgList(letters)...)
		for _, server := range pcgList(letters) {
			s.link(s.host, server)
		}
		s.answersNow(pcgList(letters)[0], "echo")
		s.calls = nil
	})
}

// answersNow makes a call that must reach its server.
func (s *pcgState) answersNow(server, raw string) {
	name := mcp.ToolName(server, raw)
	c := s.call(s.host, s.stepOf(s.host, scope.Key{}), server, name)
	if c.res.IsError || c.sent != 1 || c.asks != 1 {
		s.tb.Fatalf("%s: %+v", name, c)
	}
}

func (s *pcgState) echoCalls() {
	name := mcp.ToolName("web", "echo")
	s.need(slices.Contains(pcgOffered(s.held), name), "the held step does not offer %s", name)
	s.call(s.host, s.held, "web", name)
	s.call(s.host, s.stepOf(s.host, scope.Key{}), "web", name)
	s.withdrawn("web")
	v := s.stepOf(s.host, scope.Key{})
	s.after = pcgOffered(v)
	s.call(s.host, v, "web", name)
}

func (s *pcgState) withdrawn(server string) {
	s.wait("the withdrawal of "+server, func() bool {
		got := s.offered(s.host)
		return !slices.Contains(got, mcp.ToolName(server, "echo")) && !slices.Contains(got, mcp.ToolName(server, pcgTool))
	})
}

func (s *pcgState) eachRefused(n int, stage, _ string) error {
	return s.tb.run(func() {
		s.need(len(s.calls) == n, "%d calls, want %d", len(s.calls), n)
		s.refusedAt(tools.Stage(stage), s.calls)
	})
}

func (s *pcgState) refusedAt(stage tools.Stage, calls []pcgCall) {
	s.need(len(calls) > 0, "no call was made")
	for _, c := range calls {
		if err := c.refusedFor(stage); err != nil {
			s.tb.Error(err)
		}
	}
}

func (s *pcgState) neverStarted() {
	for _, c := range s.calls {
		s.need(slices.Equal(c.events, []string{event.ToolResult.Name()}) && c.asks == 0 && c.sent == 0,
			"%s logged %q, asked %d times and sent %d calls", c.name, c.events, c.asks, c.sent)
	}
}

func (s *pcgState) rowShows(server, code, not string) error {
	return s.tb.run(func() {
		row := regexp.MustCompile(`(?s)<p [^>]*id="mcp-` + server + `-reason">(.*?)</p>`)
		var got string
		s.wait("the row's reason", func() bool {
			h, err := settings.ConnectionCards(context.Background(), ui.Req{Lang: "en", FormToken: woiToken}, s.host.deps)
			s.must(err)
			m := row.FindStringSubmatch(h.String())
			if m != nil {
				got = m[1]
			}
			return strings.Contains(got, code)
		})
		s.need(!strings.Contains(got, not), "the row reads %q", got)
		s.tb.Logf("the row reads %q", html.UnescapeString(got))
	})
}

func (s *pcgState) raced() {
	name := mcp.ToolName("web", "echo")
	s.host.owner.during = func() { s.signOut(s.host, "web") }
	s.call(s.host, s.stepOf(s.host, scope.Key{}), "web", name)
}

func (s *pcgState) onRecord() {
	c := s.calls[0]
	for typ, want := range map[string]int{event.ToolCall.Name(): 1, approval.AskedType.Name(): 1, approval.DecidedType.Name(): 1, event.ToolResult.Name(): 1} {
		s.need(c.logs(typ) == want, "%d %s records, want %d", c.logs(typ), typ, want)
	}
	s.need(c.asks == 1, "the owner was asked %d times", c.asks)
}

func (s *pcgState) cardDrawn(state, code string) error {
	return s.tb.run(func() {
		card := s.card(s.calls[0].id)
		s.need(strings.HasPrefix(card, ` data-state="`+state+`"`) && strings.Contains(card, code), "the card reads\n%s", card)
	})
}

func (s *pcgState) cutName() {
	name := mcp.ToolName(pcgNames["B"], pcgTool)
	s.need(regexp.MustCompile(`^mcp__`+pcgLong+`__[0-9a-f]{12}$`).MatchString(name), "B's tool is named %s", name)
	s.need(len(pcgNames["L"]) == 64 && slices.Contains(s.offered(s.host), name), "%s is not offered", name)
}

func (s *pcgState) signsOut(letters string) error {
	return s.tb.run(func() {
		for _, server := range pcgList(letters) {
			s.signOut(s.host, server)
			s.withdrawn(server)
		}
	})
}

func (s *pcgState) callsLong(letters string) error {
	return s.tb.run(func() {
		s.calls = nil
		for _, server := range pcgList(letters) {
			s.call(s.host, s.stepOf(s.host, scope.Key{}), server, mcp.ToolName(server, pcgTool))
		}
	})
}

func (s *pcgState) callsFour() {
	s.must(s.callsLong("B, L, C"))
	s.call(s.host, s.stepOf(s.host, scope.Key{}), pcgLong, "mcp__"+pcgLong+"__echo")
}

func (s *pcgState) notRegistered(calls []pcgCall) {
	for _, c := range calls {
		want := `tools/not-started: "` + c.name + `" is not a registered tool`
		s.need(c.res.Text == want && c.res.Code == tools.CodeNotStarted && c.res.Stage == tools.StageResolve, "%s answers %q, want %q", c.name, c.res.Text, want)
	}
}

func (s *pcgState) restricted(name string) error {
	return s.tb.run(func() {
		a, err := s.host.scopes.New(s.host.root, "restricted")
		s.must(err)
		_, err = s.host.tools.Restrict(a.Ctx(), tools.Filter{Deny: []string{name}})
		s.must(err)
		s.limited = a.Key()
	})
}

func (s *pcgState) callsUntold(first, second, third string) error {
	return s.tb.run(func() {
		s.call(s.host, s.stepOf(s.host, s.limited), "", first)
		s.call(s.host, s.stepOf(s.host, scope.Key{}), "", second)
		s.call(s.host, s.stepOf(s.host, scope.Key{}), "", third)
	})
}

func (s *pcgState) told(name, server string) error {
	return s.tb.run(func() {
		if err := s.call(s.host, s.stepOf(s.host, scope.Key{}), server, name).refusedFor(tools.StageResolve); err != nil {
			s.tb.Error(err)
		}
	})
}

// ---- The transcript --------------------------------------------------------

func (s *pcgState) storedRefusals() {
	s.openSession()
	for _, r := range [][3]string{
		{"mcp__web__echo", `{"code":"mcp/authorization-required","stage":"resolve","by":"mcp.fleet/account"}`, pcgRefused + `: MCP server "web" needs its account linked; nothing was sent`},
		{"nosuch", `{"code":"tools/not-started","stage":"resolve"}`, `tools/not-started: "nosuch" is not a registered tool`},
	} {
		id := s.asks(r[0])
		m, err := vocab.RestoreMessage("r"+id, vocab.RoleTool, &vocab.Source{Kind: "tool", Producers: []string{"tools"}, Data: json.RawMessage(r[1])},
			vocab.ToolResultBlock(id, true, vocab.TextPart(r[2])))
		s.must(err)
		d, err := event.ToolResult.Draft(event.Append(), event.ToolResultPayload{Message: m, CallID: id, IsError: true})
		s.must(err)
		s.append(d)
	}
}

func (s *pcgState) drawnTwice() {
	var live []stream.Event
	for _, r := range s.logged() {
		if r.Type == event.ToolResult.Name() {
			live = append(live, stream.Event{Name: stream.EventSession, ID: fmt.Sprintf("s1:%d", r.Seq), Record: r})
		}
	}
	page := s.tr.Events(ui.Req{Lang: "en", Tab: "t1"}, live).String()
	s.drawn = []string{pcgCard(s.tb, page, "c1"), pcgCard(s.tb, page, "c2")}
	s.closeSession()
	s.openSession()
	s.drawn = append(s.drawn, s.card("c1"), s.card("c2"))
}

func (s *pcgState) sameState() {
	for i, c := range s.drawn {
		s.need(strings.HasPrefix(c, ` data-state="not-started"`), "card %d reads\n%s", i, c)
	}
}

// ---- The security review ---------------------------------------------------

type pcgReview struct {
	ID     int64     `json:"id"`
	State  string    `json:"state"`
	Body   string    `json:"body"`
	Commit string    `json:"commit_id"`
	At     time.Time `json:"submitted_at"`
}

func (s *pcgState) gh(v any, args ...string) {
	code, so, se, err := ldrExec(2*time.Minute, pcgRoot, ldrGitEnv(), "gh", args...)
	s.must(err)
	if code != 0 {
		s.tb.Fatalf("fail (preflight: service:github-test-repo): gh %s: exit %d\n%s", strings.Join(args, " "), code, fsdTail(se, 10))
	}
	if v != nil {
		s.must(json.Unmarshal([]byte(so), v))
	}
}

// fetchFrom makes commit reachable, from pull request pr's head when it is not.
func (s *pcgState) fetchFrom(pr int, commit string) {
	if ok, _ := s.git.yes("cat-file", "-e", commit+"^{commit}"); !ok {
		_, err := s.git.out("fetch", "--no-tags", "--quiet", "origin", fmt.Sprintf("refs/pull/%d/head", pr))
		s.must(err)
		_, err = s.git.out("cat-file", "-e", commit+"^{commit}")
		s.must(err)
	}
}

func (s *pcgState) fetch(commit string) { s.fetchFrom(pcgPR, commit) }

// description is P-87 (3) (c)'s: the body with each pointer line replaced by the
// evidence comment it names.
func (s *pcgState) description(pr int, body string) string {
	return regexp.MustCompile(`(?m)^Evidence comment (\d+): (.*)$`).ReplaceAllStringFunc(strings.ReplaceAll(body, "\r\n", "\n"), func(l string) string {
		id, heading, _ := strings.Cut(strings.TrimPrefix(l, "Evidence comment "), ": ")
		var c struct {
			Issue string `json:"issue_url"`
			Body  string
		}
		s.gh(&c, "api", fmt.Sprintf("repos/%s/issues/comments/%s", alrSlug, id))
		text := strings.ReplaceAll(c.Body, "\r\n", "\n")
		s.need(strings.HasSuffix(c.Issue, fmt.Sprintf("/issues/%d", pr)) && strings.HasPrefix(text, heading), "#%d's pointer %q names a comment of %s", pr, l, c.Issue)
		return text
	})
}

func (s *pcgState) pullRequest() {
	s.gh(nil, "auth", "status")
	var pr struct {
		Merged bool
		At     time.Time `json:"merged_at"`
		Body   string
		Merge  string `json:"merge_commit_sha"`
		Head   struct{ SHA string }
	}
	api := fmt.Sprintf("repos/%s/pulls/%d", alrSlug, pcgPR)
	s.gh(&pr, "api", api)
	s.gh(&s.reviews, "api", api+"/reviews?per_page=100")
	s.git, s.body, s.merged = alrGit{dir: pcgRoot}, s.description(pcgPR, pr.Body), pr.At
	s.must(func() error { _, err := s.git.out("fetch", "--no-tags", "--quiet", "origin", "main"); return err }())
	s.fetch(pr.Head.SHA)
	onMain, err := s.git.yes("merge-base", "--is-ancestor", pcgSquash, "origin/main")
	s.must(err)
	if !pr.Merged || pr.Merge != pcgSquash || !onMain {
		s.tb.Fatalf("#%d: merged %v as %s, on main %v; want %s", pcgPR, pr.Merged, pr.Merge, onMain, pcgSquash)
	}
	s.ids[1] = pr.Head.SHA
}

// reviewID is P-214 (9)'s id of the reviewed files' diff from base to commit.
func (s *pcgState) reviewID(base, commit string) string {
	diff, err := s.git.out(append([]string{"diff", "-U0", base, commit, "--"}, pcgFiles...)...)
	s.must(err)
	id, err := alrGit{dir: pcgRoot, in: diff}.line("patch-id", "--verbatim")
	s.must(err)
	id, _, _ = strings.Cut(id, " ")
	s.tb.Logf("review id of %s: %s", commit, id)
	return id
}

func (s *pcgState) base(commit string) string {
	b, err := s.git.line("merge-base", "origin/main", commit)
	s.must(err)
	return b
}

var pcgItem = regexp.MustCompile(`(?m)^P-214 item \((\d)\): (pass|fail)\b(.*)$`)

func (r pcgReview) items(verdict string) []string {
	var out []string
	for _, m := range pcgItem.FindAllStringSubmatch(r.Body, -1) {
		if m[2] == verdict {
			out = append(out, m[1])
		}
	}
	return out
}

func (r pcgReview) passes() bool {
	return slices.Equal(r.items("pass"), []string{"1", "2", "3", "4", "5", "6"})
}

// readReviews takes the last review with six passes as the passing one.
func (s *pcgState) readReviews(squash bool) func() {
	return func() {
		for _, r := range s.reviews {
			if r.passes() && r.At.After(s.review.At) {
				s.review = r
			}
		}
		if s.review.ID == 0 {
			s.tb.Fatal("no review passes all six items")
		}
		s.tb.Logf("review %d of %s", s.review.ID, s.review.Commit)
		s.fetch(s.review.Commit)
		head := s.ids[1]
		s.ids[0] = s.reviewID(s.base(s.review.Commit), s.review.Commit)
		if squash {
			s.ids[1] = s.reviewID(pcgSquash+"^", pcgSquash)
			return
		}
		// P-202 (12): the completion head is the last commit before Forge's fixes.
		log, err := s.git.lines("log", "--format=%H %ae", s.base(head)+".."+head)
		s.must(err)
		for len(log) > 1 && strings.HasSuffix(log[0], " forge-architect@local") {
			log = log[1:]
		}
		head, _, _ = strings.Cut(log[0], " ")
		s.ids[1] = s.reviewID(s.base(head), head)
	}
}

// sound is why r is no passing COMMENT review by an independent reviewer agent
// with evidence at commit for each item, or which later one of all fails an item.
func (s *pcgState) sound(r pcgReview, all []pcgReview, commit string) error {
	if r.State != "COMMENTED" || !strings.Contains(strings.ToLower(r.Body), "independent reviewer agent") || !r.passes() || len(r.items("fail")) > 0 {
		return fmt.Errorf("review %d is %s, passes items %q and fails %q, or names no independent reviewer agent", r.ID, r.State, r.items("pass"), r.items("fail"))
	}
	cite, test := regexp.MustCompile(`(src/harness/\S+\.go):(\d+)`), regexp.MustCompile(`\bTest\w+`)
	for _, m := range pcgItem.FindAllStringSubmatch(r.Body, -1) {
		if c := cite.FindStringSubmatch(m[3]); c != nil {
			src, err := s.git.out("show", commit+":"+c[1])
			if line, _ := strconv.Atoi(c[2]); err != nil || line < 1 || line > strings.Count(src, "\n") {
				return fmt.Errorf("item (%s) cites %s, which %s does not hold: %v", m[1], c[0], commit, err)
			}
			continue
		}
		name := test.FindString(m[3])
		if name == "" {
			return fmt.Errorf("item (%s) names no line and no test: %s", m[1], m[0])
		}
		if found, err := s.git.yes("grep", "-q", "func "+name+"(", commit, "--", "src/harness"); err != nil || !found {
			return fmt.Errorf("item (%s) names %s, which %s does not hold: %v", m[1], name, commit, err)
		}
	}
	for _, later := range all {
		if later.At.After(r.At) && len(later.items("fail")) > 0 {
			return fmt.Errorf("the later review %d fails items %q", later.ID, later.items("fail"))
		}
	}
	return nil
}

func (s *pcgState) reviewSound() {
	s.must(s.sound(s.review, s.reviews, s.review.Commit))
	s.tb.Logf("each item of review %d has its evidence at %s", s.review.ID, s.review.Commit)
}

func (s *pcgState) idsEqual() {
	s.need(s.ids[0] != "" && s.ids[0] == s.ids[1], "not approved: the review ids are %q; the reviewed code is not this code, which is a plan gap (P-214 (9))", s.ids)
}

// pcgSection is the text under the level-3 heading title.
func pcgSection(body, title string) string {
	_, rest, ok := strings.Cut("\n"+strings.ReplaceAll(body, "\r\n", "\n"), "\n### "+title+"\n")
	if !ok {
		return ""
	}
	rest, _, _ = strings.Cut(rest, "\n### ")
	return rest
}

func (s *pcgState) reviewBlock() {
	b := pcgSection(s.body, "Security review (P-214)")
	var files []string
	for _, m := range regexp.MustCompile("(?m)^- `(src/[^`]+)`$").FindAllStringSubmatch(b, -1) {
		files = append(files, m[1])
	}
	want := slices.Clone(pcgFiles)
	slices.Sort(files)
	slices.Sort(want)
	s.need(slices.Equal(files, want), "the block names the files %q, want %q", files, want)
	for i := 1; i <= 6; i++ {
		s.need(strings.Contains(b, fmt.Sprintf("(%d) ", i)), "the block does not give item (%d)", i)
	}
	s.need(strings.Contains(b, "Forge's review crew") && strings.Contains(b, s.ids[0]), "the block lacks Forge's review crew or the review id")
	if m := regexp.MustCompile(`(?i)sign-?off by|human|operator`).FindString(b); m != "" {
		s.tb.Errorf("the block asks for a person: %q", m)
	}
}

// coversMerge is why neither case of P-214 (9) holds for description, which is
// the e2e pull request's, and its reviews. Equal ids: the passing review covers
// the merge. Different ids: a replacing review of the squash commit does.
func (s *pcgState) coversMerge(description string, reviews []pcgReview) error {
	if s.ids[0] == "" || s.ids[1] == "" {
		return fmt.Errorf("not approved: a review id is empty: %q", s.ids)
	}
	want := fmt.Sprintf("covered by review %d", s.review.ID)
	if s.ids[0] != s.ids[1] {
		first := "P-214 review of " + pcgSquash
		var r pcgReview
		for _, v := range reviews {
			line, _, _ := strings.Cut(strings.ReplaceAll(v.Body, "\r\n", "\n"), "\n")
			if line == first && v.At.After(s.merged) && v.At.After(r.At) {
				r = v
			}
		}
		if r.ID == 0 {
			return fmt.Errorf("not approved: the review ids are %q and no review after the merge begins %q; raise a plan gap (P-214 (9))", s.ids, first)
		}
		if holds, err := s.git.yes("merge-base", "--is-ancestor", pcgSquash, r.Commit); err != nil || !holds {
			return fmt.Errorf("not approved: the commit %s of review %d does not hold the squash commit (%v)", r.Commit, r.ID, err)
		}
		if err := s.sound(r, reviews, pcgSquash); err != nil {
			return fmt.Errorf("not approved: %w", err)
		}
		want = fmt.Sprintf("replaced by review %d", r.ID)
	}
	block := pcgSection(description, pcgAfterMerge)
	said := regexp.MustCompile(`(?:covered|replaced) by review \d+|not approved`).FindAllString(block, -1)
	// Equal ids are in the block twice, once for each commit.
	rest := strings.Replace(block, s.ids[0], "", 1)
	if !slices.Equal(said, []string{want}) || !strings.Contains(block, pcgSquash) || rest == block || !strings.Contains(rest, s.ids[1]) {
		return fmt.Errorf("the *%s* block says %q; want %q, the squash commit and the review ids %q:\n%s", pcgAfterMerge, said, want, s.ids, block)
	}
	return nil
}

// ownBlock checks this stage's own pull request. Before it exists, its
// description is the file the reply quotes under "PR description blocks"
// (P-87 (1), (3)); with neither there is nothing to accept.
func (s *pcgState) ownBlock() {
	var prs []struct {
		Number int
		Body   string
	}
	s.gh(&prs, "pr", "list", "--repo", alrSlug, "--head", pcgBranch, "--state", "all", "--json", "number,body")
	if len(prs) == 0 {
		b, err := os.ReadFile(filepath.Join(pcgRoot, filepath.FromSlash(pcgDraft)))
		if err != nil {
			s.tb.Fatalf("this stage has no pull request and no description for one: %v", err)
		}
		s.must(s.coversMerge(string(b), nil))
		s.tb.Logf("this stage has no pull request yet; checked the description it is to have, %s:\n%s", pcgDraft, pcgSection(strings.ReplaceAll(string(b), "\r\n", "\n"), pcgAfterMerge))
		return
	}
	var reviews []pcgReview
	n := prs[0].Number
	s.gh(&reviews, "api", fmt.Sprintf("repos/%s/pulls/%d/reviews?per_page=100", alrSlug, n))
	for _, r := range reviews {
		s.fetchFrom(n, r.Commit)
	}
	s.must(s.coversMerge(s.description(n, prs[0].Body), reviews))
	s.tb.Logf("checked the description and the %d reviews of #%d", len(reviews), n)
}

func InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_plugin_and_connector_guarded_rehearsal(ctx *godog.ScenarioContext) {
	s := &pcgState{cpjState: cpjState{woiState: woiState{tb: &pfoTB{TB: pcgOuterT}}}}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if end := s.tb.end(); end != nil {
			fmt.Printf("  teardown: %s\n", strings.ReplaceAll(end.Error(), "\n", "\n    | "))
			return c, errors.Join(err, fmt.Errorf("teardown: %w", end))
		}
		return c, err
	})
	(&woiTrace{}).register(ctx)

	ctx.Step(`^dsh web of the checkout on a scratch home with the owner's profile layer, open in the installed Chrome$`, s.step(s.webHost))
	ctx.Step(`^two creator sessions on a stand-in model on loopback, and a scratch plugin dir$`, s.step(func() {
		s.need(len(s.web.sessions) == 2 && s.web.source["greeting.txt"] == pcgGreeting, "%d sessions, and the plugin dir holds %q", len(s.web.sessions), pcgPaths(s.web.source))
	}))
	ctx.Step(`^the first session's agent asks to attach the plugin and the owner allows it on the page$`, s.step(s.attaches))
	ctx.Step(`^the page asked once, showing the plugin's name, digest, command and capability$`, s.step(s.consentShown))
	ctx.Step(`^the plugin's tool answers in the first session$`, s.step(s.greets))
	ctx.Step(`^the second session lists no plugin, is not offered its tool and cannot call it$`, s.step(s.onlyThere))
	ctx.Step(`^the profile bytes after the attach and after the host stopped are the bytes from before$`, s.step(s.profileSame))
	ctx.Step(`^the approved copy in the home holds the plugin dir's files, byte for byte$`, s.step(s.copyMade))
	ctx.Step(`^after a change of the plugin dir the tool still answers from the approved copy$`, s.step(s.sourceChanges))
	ctx.Step(`^the owner ends the first session from the second one's page$`, s.step(s.sessionEnds))
	ctx.Step(`^the store no longer holds that session and the home no longer holds the approved copy$`, s.step(s.copyDropped))
	ctx.Step(`^both plugin dir listings after equal the listings before$`, s.step(s.listingsSame))
	ctx.Step(`^"([^"]+)" passed with the signed-in Claude Code: here when its model is named, else in the sealed record of the merged code$`, s.routeProved)

	ctx.Step(`^dsh built from the checkout and the installed Chrome$`, s.step(s.driverReady))
	ctx.Step(`^the hosted driver runs the steps of DH-E-CONNECT-3 and DH-E-UISET-5 with no hosted service configured for it$`, s.step(func() { s.driver(true) }))
	ctx.Step(`^in both the (?:service|stub) lists the authorisation after link and none after unlink$`, s.step(s.authorisations))
	ctx.Step(`^DH-E-CONNECT-3 and DH-E-UISET-5 run on the configured hosted service$`, s.step(s.hosted))
	ctx.Step(`^the web provider's menu shows that it has no credential$`, s.step(s.noCredentialShown))
	ctx.Step(`^both hosted scenarios passed on the configured service$`, s.step(s.hostedPassed))
	ctx.Step(`^the rehearsal's record has DH-E-CONNECT-3 and DH-E-UISET-5 as dropped, for want of the hosted service$`, s.step(s.hostedDropped))
	ctx.Step(`^it exits 0 with a PASS line for the test and both parts and no SKIP line$`, s.step(func() { s.onlyPassed(append([]string{pcgDriver}, strings.Split(pcgRequired, ",")...)...) }))
	ctx.Step(`^both report rows read passed for the SHA-256 of that dsh$`, s.step(func() { s.reportRows(strings.Split(pcgRequired, ",")...) }))
	ctx.Step(`^the call after sign-out needs authorization and the view says the service accepted the revocation$`, s.step(s.driverSignOut))
	ctx.Step(`^the driver runs again with only DSH_BIN unset$`, s.step(func() { s.driver(false) }))
	ctx.Step(`^it exits 1 naming both parts as required and DSH_BIN as not set$`, s.step(s.driverRefused))

	ctx.Step(`^the harness-gate program and the fixture "unbuilt"$`, s.step(func() { s.build("harness-gate", "tools/harness-gate", ".") }))
	ctx.Step(`^entry runs for "([^"]+)" as (.+)$`, s.entry)
	ctx.Step(`^the "([^"]+)" run exits (\d) with a "([^"]+)" line for exactly DH-S-([\d, ]+)$`, s.entryNames)
	ctx.Step(`^the "([^"]+)" run exits (\d) naming "([^"]+)" and "([^"]+)"$`, func(run string, code int, a, b string) error {
		return s.tb.run(func() {
			s.last = s.entries[run]
			s.need(s.last.code == code && strings.Contains(s.last.out, a) && strings.Contains(s.last.out, b), "exit %d:\n%s", s.last.code, s.last.out)
		})
	})
	ctx.Step(`^it prints neither "([^"]+)" nor "([^"]+)"$`, func(a, b string) error {
		return s.tb.run(func() {
			s.need(!strings.Contains(s.last.out, a) && !strings.Contains(s.last.out, b), "it prints:\n%s", s.last.out)
		})
	})

	ctx.Step(`^a linked account "web" on a stub server and issuer for each case of P-214$`, s.step(s.linkedCases))
	ctx.Step(`^the owner signs out on the connections page in each case$`, s.step(s.signsOutCases))
	ctx.Step(`^each answer is unlinked with these outcomes and requests to the issuer:$`, s.outcomes)
	ctx.Step(`^each failed answer shows its reason code and the advice to remove the authorization at the service$`, s.step(s.advice))
	ctx.Step(`^no answer and no host log holds a token or the issuer's text$`, s.step(s.nothingTold))
	ctx.Step(`^no grant or token is left in the secret store$`, s.step(s.storesEmpty))
	ctx.Step(`^the host log has one warning for each failed case, with the server's name and the code only$`, s.step(s.warnings))

	ctx.Step(`^a host with the linked server "([^"]+)", whose echo tool an agent has called$`, s.linkedHost)
	ctx.Step(`^a host with the linked servers "([^"]+)", each publishing a tool with a 60-character name$`, s.linkedHost)
	ctx.Step(`^a started host with the servers "([^"]+)" configured and none linked$`, s.unlinkedHost)
	ctx.Step(`^a step of the agent that resolved its tools before the sign-out$`, s.step(func() { s.held = s.stepOf(s.host, scope.Key{}) }))
	ctx.Step(`^the owner signs out of "([^"]+)"$`, func(server string) error { return s.tb.run(func() { s.signOut(s.host, server) }) })
	ctx.Step(`^the tool is called by that step, by a new step and by a step resolved after the withdrawal$`, s.step(s.echoCalls))
	ctx.Step(`^each of the (\d) calls is refused at "([^"]+)" for the account of "([^"]+)"$`, s.eachRefused)
	ctx.Step(`^each left one tool/result and no tool/call, asked for no approval and reached no server$`, s.step(s.neverStarted))
	ctx.Step(`^the step resolved after the withdrawal was not offered the tool$`, s.step(func() {
		s.need(!slices.Contains(s.after, "mcp__web__echo"), "it was offered %q", s.after)
	}))
	ctx.Step(`^the row of "([^"]+)" shows "([^"]+)" and not "([^"]+)"$`, s.rowShows)
	ctx.Step(`^the owner links "([^"]+)" again$`, func(server string) error { return s.tb.run(func() { s.link(s.host, server) }) })
	ctx.Step(`^the same call succeeds$`, s.step(func() { s.answersNow("web", "echo") }))
	ctx.Step(`^the agent calls the tool, the owner signs out while the approval waits, and then approves$`, s.step(s.raced))
	ctx.Step(`^the session log holds one tool/call, one approval and one tool/result for it$`, s.step(s.onRecord))
	ctx.Step(`^its card is drawn as "([^"]+)" with the code "([^"]+)"$`, s.cardDrawn)
	ctx.Step(`^the stub server received no tool call$`, s.step(func() { s.need(s.calls[0].sent == 0, "it received %d", s.calls[0].sent) }))

	ctx.Step(`^the public name of B's tool is "mcp__", A's name, "__" and 12 hex digits$`, s.step(s.cutName))
	ctx.Step(`^the owner signs out of "([^"]+)" and their tools are withdrawn$`, s.signsOut)
	ctx.Step(`^the long-named tools of "([^"]+)" are called$`, s.callsLong)
	ctx.Step(`^each call is refused at "([^"]+)" for the account of its own server$`, func(stage string) error {
		return s.tb.run(func() { s.refusedAt(tools.Stage(stage), s.calls) })
	})
	ctx.Step(`^the long-named tool of A still answers$`, s.step(func() { s.answersNow(pcgLong, pcgTool) }))
	ctx.Step(`^the long-named tools of "B, L, C" and the echo tool of A are called$`, s.step(s.callsFour))
	ctx.Step(`^the calls for B and L are not started and name no server$`, s.step(func() { s.notRegistered(s.calls[:2]) }))
	ctx.Step(`^the calls for C and A are refused for the account of their own server$`, s.step(func() { s.refusedAt(tools.StageResolve, s.calls[2:]) }))
	ctx.Step(`^an agent whose restriction does not admit "([^"]+)" and an agent with none$`, s.restricted)
	ctx.Step(`^the first calls "([^"]+)" and the second calls "([^"]+)" and "([^"]+)"$`, s.callsUntold)
	ctx.Step(`^each of the three is answered only that its name is not a registered tool$`, s.step(func() { s.notRegistered(s.calls) }))
	ctx.Step(`^the agent with no restriction is told that "([^"]+)" needs the account of "([^"]+)"$`, s.told)

	ctx.Step(`^a stored session with one result of "mcp/authorization-required" and one of "tools/not-started", both at stage resolve$`, s.step(s.storedRefusals))
	ctx.Step(`^the transcript draws both live and again after the session is reopened$`, s.step(s.drawnTwice))
	ctx.Step(`^each time both cards have the same not-started state$`, s.step(s.sameState))
	ctx.Step(`^each time the first card shows "([^"]+)"$`, func(code string) error {
		return s.tb.run(func() {
			s.need(strings.Contains(s.drawn[0], code) && strings.Contains(s.drawn[2], code), "the cards read\n%s\n%s", s.drawn[0], s.drawn[2])
		})
	})

	ctx.Step(`^a signed-in gh and the stage's merged pull request with its history$`, s.step(s.pullRequest))
	ctx.Step(`^its reviews and the review ids of the reviewed commit and of the completion head are read$`, s.step(s.readReviews(false)))
	ctx.Step(`^its reviews and the review ids of the reviewed commit and of the squash commit on main are read$`, s.step(s.readReviews(true)))
	ctx.Step(`^one COMMENT review by an independent reviewer agent passes all six items, each with evidence at its commit, and no later review holds a fail line$`, s.step(s.reviewSound))
	ctx.Step(`^both review ids are equal and not empty$`, s.step(s.idsEqual))
	ctx.Step(`^the description's block names the files, the six items and Forge's review crew, and asks for no human sign-off$`, s.step(s.reviewBlock))
	ctx.Step(`^the ids are equal and this stage's own pull request says covered by that review, or it holds a sound review of the squash commit and says replaced by it$`, s.step(s.ownBlock))
}

// pcgTags leaves out the hosted scenario when no service is configured, and the
// one that reports it as dropped when one is.
func pcgTags(hostedURL string) string {
	if hostedURL == "" {
		return "~@hosted"
	}
	return "~@hosted-dropped"
}

func TestE2E_external_children_client_tools_connectors_and_authored_plugins_plugin_and_connector_guarded_rehearsal(t *testing.T) {
	pcgOuterT = t
	pcgBins, pcgRuns, pcgSeen = map[string]string{}, map[string]*pcgRun{}, nil
	var err error
	if woiKW, err = woiKeywords(pcgFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	if pcgTmp, err = os.MkdirTemp("", "pcg-"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pfoPoll(func() bool { return os.RemoveAll(pcgTmp) == nil }); err != nil {
			t.Errorf("removing %s: %v", pcgTmp, err)
		}
	})
	hostedURL := os.Getenv(pcgHostedURL)
	if hostedURL == "" {
		fmt.Printf("Dropped (P-6; environment unavailable: hosted-oauth-mcp): the @hosted scenario does not run; set %s to run it.\n", pcgHostedURL)
	}
	suite := godog.TestSuite{
		Name:                "external_children_client_tools_connectors_and_authored_plugins_plugin_and_connector_guarded_rehearsal",
		ScenarioInitializer: InitializeScenario_external_children_client_tools_connectors_and_authored_plugins_plugin_and_connector_guarded_rehearsal,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"external_children_client_tools_connectors_and_authored_plugins_plugin_and_connector_guarded_rehearsal.feature"},
			TestingT: t,
			Strict:   true,
			Tags:     pcgTags(hostedURL),
			// The steps print the trace; godog's own report would repeat it out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the plugin and connector guarded rehearsal scenarios failed")
	}
}

func TestPcgTheHostedScenarioIsRegisteredOnlyWithAService(t *testing.T) {
	const hosted, dropped = "Hosted MCP authorisation created and revoked", "Hosted MCP authorisation: dropped, driver checked on the stub"
	for url, want := range map[string]string{"": dropped, "https://mcp.example": hosted} {
		features, err := godog.TestSuite{Options: &godog.Options{Paths: []string{pcgFeature}, Tags: pcgTags(url)}}.RetrieveFeatures()
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, f := range features {
			for _, p := range f.Pickles {
				if strings.HasPrefix(p.Name, "Hosted MCP authorisation") {
					got = append(got, p.Name)
				}
			}
		}
		if !slices.Equal(got, []string{want}) {
			t.Errorf("with the service %q the suite runs %q, want only %q", url, got, want)
		}
	}
}

// TestPcgChromePassesThePreflight is also the process chrome starts.
func TestPcgChromePassesThePreflight(t *testing.T) {
	info, err := json.Marshal(browser.Require(t))
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("%s%s\n", pcgFound, info)
}

func TestPcgAChromeThatDoesNotEndFailsByName(t *testing.T) {
	never := make(chan struct{})
	defer close(never)
	_, err := pcgWithin(10*time.Millisecond, "Chrome's end", func() (int, error) { <-never; return 0, nil })
	if err == nil || !strings.Contains(err.Error(), "Chrome's end: no answer within 10ms") {
		t.Errorf("a wait with no answer ended with %v", err)
	}
	refused := errors.New("refused")
	if got, err := pcgWithin(time.Minute, "", func() (int, error) { return 7, refused }); got != 7 || !errors.Is(err, refused) {
		t.Errorf("an answer came back as %d and %v", got, err)
	}
}

func TestPcgOnlyABuildThatHangsIsTriedAgain(t *testing.T) {
	hung := fmt.Errorf("go build: %w", herr.New(subprocess.ReasonDeadline, "killed"))
	broken := errors.New("exit 1")
	for name, c := range map[string]struct {
		tries []error
		made  int
	}{
		"hung once":     {[]error{hung, nil}, 2},
		"hung always":   {[]error{hung, hung, hung}, 3},
		"does not pass": {[]error{broken}, 1},
	} {
		made := 0
		_, err := pcgTries(3, func(n int) (string, error) { made = n; return "", c.tries[n-1] })
		if want := c.tries[c.made-1]; made != c.made || !errors.Is(err, want) {
			t.Errorf("%s: %d tries ended with %v, want %d and %v", name, made, err, c.made, want)
		}
	}
}

// The merge of #935 is the equal case, so these cases hold the other one and what
// each must refuse. Commits, files and lines are the repository's.
func TestPcgAMergeNoReviewCoversIsRefused(t *testing.T) {
	const cited = "src/harness/internal/connect/mcp/conn/errors.go:1"
	merged := time.Date(2026, 12, 24, 11, 15, 52, 0, time.UTC)
	first := "P-214 review of " + pcgSquash
	review := func(id int64, after time.Duration, first, sixth, evidence string) pcgReview {
		b := first + "\nBy an independent reviewer agent.\n"
		for i, verdict := range []string{"pass", "pass", "pass", "pass", "pass", sixth} {
			b += fmt.Sprintf("P-214 item (%d): %s %s\n", i+1, verdict, evidence)
		}
		return pcgReview{ID: id, State: "COMMENTED", Body: b, Commit: pcgSquash, At: merged.Add(after)}
	}
	good := review(7, time.Hour, first, "pass", cited)
	without := good
	without.Commit = pcgSquash + "^"
	block := func(id, outcome string) string {
		return "## [e2e]\n\n### " + pcgAfterMerge + "\n\n- `" + pcgSquash + "`\n- `aaa`\n- `" + id + "`\n- " + outcome + "\n\n### Next\n"
	}
	replaced := block("bbb", "replaced by review 7")
	for name, c := range map[string]struct {
		id, description string
		reviews         []pcgReview
		refused         string // empty: accepted
	}{
		"equal ids":                    {"aaa", block("aaa", "covered by review 5"), nil, ""},
		"equal ids, no block":          {"aaa", "## [e2e]\n", nil, "block says []"},
		"equal ids, another review":    {"aaa", block("aaa", "covered by review 6"), nil, "block says"},
		"equal ids, two outcomes":      {"aaa", block("aaa", "covered by review 5; not approved"), nil, "block says"},
		"an empty id":                  {"", block("", "covered by review 5"), nil, "a review id is empty"},
		"replaced":                     {"bbb", replaced, []pcgReview{good}, ""},
		"replaced, block says covered": {"bbb", block("bbb", "covered by review 5"), []pcgReview{good}, "block says"},
		"different ids, no review":     {"bbb", replaced, nil, "no review after the merge"},
		"a review of another commit":   {"bbb", replaced, []pcgReview{review(7, time.Hour, "P-214 review of "+pcgReviewed, "pass", cited)}, "no review after the merge"},
		"a review before the merge":    {"bbb", replaced, []pcgReview{review(7, -time.Hour, first, "pass", cited)}, "no review after the merge"},
		"a commit without the merge":   {"bbb", replaced, []pcgReview{without}, "does not hold the squash commit"},
		"an item fails":                {"bbb", replaced, []pcgReview{review(7, time.Hour, first, "fail", cited)}, `fails ["6"]`},
		"evidence that is not there":   {"bbb", replaced, []pcgReview{review(7, time.Hour, first, "pass", cited+"00000")}, "does not hold"},
		"no evidence":                  {"bbb", replaced, []pcgReview{review(7, time.Hour, first, "pass", "looks right")}, "names no line and no test"},
		"a later review fails an item": {"bbb", replaced, []pcgReview{good, review(8, 2*time.Hour, "a second look", "fail", cited)}, "the later review 8"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &pcgState{git: alrGit{dir: pcgRoot}, ids: [2]string{"aaa", c.id}, review: pcgReview{ID: 5}, merged: merged}
			err := s.coversMerge(c.description, c.reviews)
			if c.refused == "" && err != nil || c.refused != "" && (err == nil || !strings.Contains(err.Error(), c.refused)) {
				t.Errorf("got %v, want a refusal with %q (none when empty)", err, c.refused)
			}
		})
	}
}

//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/listen"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/openpath"
	openinroute "github.com/smartpcr/agent-plugin/src/harness/internal/host/routes/openin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/workspace"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	weblane "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/web"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/entries"
	openinui "github.com/smartpcr/agent-plugin/src/harness/internal/ui/openin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/prefs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/sessionpanel"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/shell"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/work"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// The e2e suite of Stage 3.5 (DH-D-HOST-9, DH-D-UISIDE-9). open_in.feature runs
// the stage's own tests by name; this suite drives the code itself. Its
// testing.TB is pfoTB, whose failures end the running step.

const (
	woiFeature = "senders_uploads_importer_and_updater_workspace_open_in_and_session_panel_closure.feature"
	woiGoldens = "../../../internal/ui/openin/testdata"
	woiCreator = "../../../internal/boot/agentpreset/presets/creator.yml"
	woiToken   = "form-1"
	woiSecret  = "woi-canary-secret"
	woiSession = session.ID("ses_0000000000000000000000000000e35a")
	// woiWait bounds each wait on the page or on a started program.
	woiWait = 60 * time.Second
)

// woiNoSSH, appended to an environment, hides an SSH login the suite is run
// from: "open in" is offered only outside one.
var woiNoSSH = []string{"SSH_CONNECTION=", "SSH_CLIENT=", "SSH_TTY="}

// woiOuterT is the suite's *testing.T, which names the test to the kit.
var woiOuterT *testing.T

// woiEditor is the fake catalogue's program: it notes the arguments it was
// started with in the folder it was given, and ends when "stop" appears there.
const woiEditor = `package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	dir := os.Args[len(os.Args)-1]
	f := filepath.Join(dir, fmt.Sprintf("opened-%d", os.Getpid()))
	if os.WriteFile(f+".tmp", []byte(strings.Join(os.Args[1:], "\n")), 0o600) != nil || os.Rename(f+".tmp", f) != nil {
		os.Exit(3)
	}
	for range 1200 {
		if _, err := os.Stat(filepath.Join(dir, "stop")); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}
`

type woiPeer struct{ p access.Principal }

func (p woiPeer) ID() string                  { return p.p.ID }
func (p woiPeer) Principal() access.Principal { return p.p }
func (woiPeer) Context() context.Context      { return context.Background() }
func (woiPeer) FormToken() string             { return woiToken }

type woiWorkspaces struct{}

func (woiWorkspaces) Resolve(_ context.Context, _ access.From, v string) ([]access.Resource, error) {
	return []access.Resource{{Kind: "workspace", ID: v}}, nil
}

// woiRunning is a started application that has not ended.
type woiRunning struct{}

func (woiRunning) Exited() <-chan struct{} { return nil }
func (woiRunning) ExitCode() int           { return -1 }

// woiAnswer is one answer of the "open in" route.
type woiAnswer struct {
	path, body, reason string
	status             int
}

type woiState struct {
	tb *pfoTB

	catalogue []openpath.Entry
	locator   string
	start     func(context.Context, subprocess.Spec) (openpath.Process, error)
	started   []subprocess.Spec
	srv       *httptest.Server
	ws        string // the folder of workspace W
	answers   []woiAnswer
	opener    *openpath.Opener
	direct    []error // the opener's own answers, without the route's check

	renders map[string]string // golden name to render
	differ  []string

	home, work string
	in         *weblane.Instance
	created    session.ID
}

// ---- The opener behind its route ------------------------------------------

func (s *woiState) fakeCatalogue(app string) error {
	return s.tb.run(func() {
		src := s.tb.TempDir()
		s.must(os.WriteFile(filepath.Join(src, "editor.go"), []byte(woiEditor), 0o600))
		exe := launcher.Build(s.tb, src, "./editor.go")
		dir, err := workspace.Resolve(filepath.Dir(exe))
		s.must(err)
		s.locator = filepath.Join(dir, filepath.Base(exe))
		s.catalogue = []openpath.Entry{{App: openpath.App{ID: app, Label: "Editor", Kind: openpath.Editor}, Files: []string{s.locator}}}
	})
}

func (s *woiState) fakeStarter() error {
	s.start = func(_ context.Context, spec subprocess.Spec) (openpath.Process, error) {
		s.started = append(s.started, spec)
		return woiRunning{}, nil
	}
	return nil
}

// registeredWorkspace registers a workspace and serves the real route over the
// real opener, with the fakes in place of the machine's catalogue and starter.
func (s *woiState) registeredWorkspace(id string) error {
	return s.tb.run(func() {
		dir, err := workspace.Resolve(s.tb.TempDir())
		s.must(err)
		s.ws = filepath.Join(dir, "w")
		for _, d := range []string{filepath.Join(s.ws, "sub"), s.ws + "-old"} {
			s.must(os.MkdirAll(d, 0o755))
		}
		s.opener = openpath.New(openpath.Options{
			Config: openpath.Config{LaunchWatch: time.Millisecond}, Local: func() bool { return true }, GOOS: "linux",
			Environ:   slices.Concat(os.Environ(), woiNoSSH, []string{"DISPLAY=:0", "ANTHROPIC_API_KEY=" + woiSecret, "DSH_TOKEN=" + woiSecret}),
			Catalogue: s.catalogue, Start: s.start,
			Workspaces: func(context.Context) ([]workspace.Workspace, error) {
				return []workspace.Workspace{{ID: id, Path: s.ws}}, nil
			},
		})
		root := testkit.Tree(s.tb)
		var origin string
		routes := web.New(web.Config{}, web.Options{Origin: func() string { return origin }, Resolver: woiWorkspaces{},
			Peer: func(*http.Request) (listen.Peer, bool) { return woiPeer{access.OwnerPrincipal()}, true }})
		s.mounted(root.Apply("fakes", func(ctx *cordis.Context) error {
			if _, err := openpath.Key.Provide(ctx, s.opener); err != nil {
				return err
			}
			if _, err := web.Key.Provide(ctx, routes); err != nil {
				return err
			}
			if _, err := prefs.Key.Provide(ctx, prefs.NewMemory()); err != nil {
				return err
			}
			choice, err := prefs.Declare(ctx, openinui.ChoicePref, "")
			if err != nil {
				return err
			}
			_, err = openinui.ChoiceKey.Provide(ctx, choice)
			return err
		}))
		s.mounted(root.Use(openinroute.Component, cordis.None{}))
		s.srv = httptest.NewServer(routes)
		s.tb.Cleanup(s.srv.Close)
		origin = s.srv.URL
	})
}

func (s *woiState) must(err error) {
	if err != nil {
		s.tb.Fatal(err)
	}
}

func (s *woiState) mounted(f *cordis.Fiber, err error) {
	s.must(err)
	s.must(f.Wait())
}

// open asks the route to open dir of workspace W in app, as the owner's page does.
func (s *woiState) open(app, dir string) woiAnswer {
	form := url.Values{"_token": {woiToken}}
	rq, err := http.NewRequest(http.MethodPost, s.srv.URL+openinui.OpenPath("W", app, dir), strings.NewReader(form.Encode()))
	s.must(err)
	rq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rq.Header.Set("Origin", s.srv.URL)
	rq.Header.Set("Accept", web.MediaProblem)
	resp, err := s.srv.Client().Do(rq)
	s.must(err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	s.must(err)
	a := woiAnswer{path: dir, status: resp.StatusCode, body: string(b)}
	var p web.Problem
	if json.Unmarshal(b, &p) == nil {
		a.reason = p.Reason
	}
	return a
}

func (s *woiState) ownerOpens(_, app string) error {
	return s.tb.run(func() {
		if a := s.open(app, s.ws); a.status != http.StatusOK {
			s.tb.Fatalf("open %s in %s: %d %s", s.ws, app, a.status, a.body)
		}
	})
}

func (s *woiState) oneDetached() error {
	if len(s.started) != 1 {
		return fmt.Errorf("the starter recorded %d Specs, want 1", len(s.started))
	}
	if !s.started[0].Detach {
		return errors.New("the recorded Spec has Detach false")
	}
	return nil
}

func (s *woiState) argv(string) error {
	if got, want := s.started[0].Argv, []string{s.locator, s.ws}; !slices.Equal(got, want) {
		return fmt.Errorf("argv %q, want %q", got, want)
	}
	return nil
}

func (s *woiState) nullStreams() error {
	if sp := s.started[0]; sp.Stdin != nil || sp.Stdout != nil || sp.Stderr != nil {
		return fmt.Errorf("streams %v, %v, %v; want the null device (nil) for each", sp.Stdin, sp.Stdout, sp.Stderr)
	}
	return nil
}

func (s *woiState) noCredentials() error {
	env := s.started[0].Env
	if !slices.Contains(env, "DISPLAY=:0") {
		return fmt.Errorf("the application did not get the desktop's own variables: %q", env)
	}
	for _, e := range env {
		if name, _, _ := strings.Cut(e, "="); strings.Contains(e, woiSecret) || strings.HasPrefix(strings.ToUpper(name), "DSH_") {
			return fmt.Errorf("the application is given the host's %s", name)
		}
	}
	return nil
}

// noRegistryEntry gives the recorded Spec to the real starter while a registry
// holds every tree this process starts, and starts the same program again as an
// ordinary child: the registry must hold the second and not the first.
func (s *woiState) noRegistryEntry() error {
	return s.tb.run(func() {
		reg := subprocess.NewRegistry()
		defer reg.Adopt()()
		var app, child *subprocess.Process
		ctx, cancel := context.WithTimeout(context.Background(), woiWait)
		defer cancel()
		defer func() {
			if err := os.WriteFile(filepath.Join(s.ws, "stop"), nil, 0o600); err != nil {
				s.tb.Error(err)
			}
			for _, p := range []*subprocess.Process{app, child} {
				if p == nil {
					continue
				}
				select {
				case <-p.Exited():
				case <-ctx.Done():
					s.tb.Errorf("the started program %d did not end", p.Pid())
				}
			}
		}()
		var err error
		app, err = subprocess.Start(ctx, s.started[0])
		s.must(err)
		plain := s.started[0]
		plain.Detach = false
		child, err = subprocess.Start(ctx, plain)
		s.must(err)
		for _, p := range []*subprocess.Process{app, child} {
			note := filepath.Join(s.ws, fmt.Sprintf("opened-%d", p.Pid()))
			var got []byte
			if procwait.Poll(ctx, func() bool { got, err = os.ReadFile(note); return err == nil }) != nil {
				s.tb.Fatalf("the program %d did not start: %v", p.Pid(), err)
			}
			if string(got) != s.ws {
				s.tb.Fatalf("the program %d was given %q, want only %q", p.Pid(), got, s.ws)
			}
		}
		live := reg.Live()
		if !slices.Contains(live, child) {
			s.tb.Fatal("the registry does not hold the ordinary child, so it proves nothing about the application")
		}
		if slices.Contains(live, app) || len(live) != 1 {
			s.tb.Fatalf("the registry holds %d trees, want only the ordinary child", len(live))
		}
		if !app.Detached() || app.Owner().Kind != subprocess.Detached {
			s.tb.Fatalf("the application's tree has an owner: %+v", app.Owner())
		}
	})
}

func (s *woiState) asksUnregistered(app string, paths *godog.Table) error {
	return s.tb.run(func() {
		dirs := map[string]string{
			"the folder above the workspace":           filepath.Dir(s.ws),
			"a folder whose name starts with W's":      s.ws + "-old",
			"a path that leaves the workspace with ..": s.ws + string(filepath.Separator) + ".." + string(filepath.Separator) + "w-old",
			"a folder that does not exist":             filepath.Join(s.ws, "missing"),
		}
		for _, r := range paths.Rows[1:] {
			dir, ok := dirs[r.Cells[0].Value]
			if !ok {
				s.tb.Fatalf("no path for %q", r.Cells[0].Value)
			}
			s.answers = append(s.answers, s.open(app, dir))
			s.direct = append(s.direct, s.opener.Open(context.Background(), access.OwnerPrincipal(), app, dir))
		}
	})
}

func (s *woiState) eachFails(reason string) error {
	if len(s.answers) == 0 {
		return errors.New("no request was made")
	}
	for _, a := range s.answers {
		if a.reason != reason || a.status != http.StatusUnprocessableEntity {
			return fmt.Errorf("open %s: %d %q, want 422 %s: %s", a.path, a.status, a.reason, reason, a.body)
		}
	}
	for i, err := range s.direct {
		if !herr.Has(err, herr.Reason(reason)) {
			return fmt.Errorf("the opener answers %v for %s, want %s", err, s.answers[i].path, reason)
		}
	}
	return nil
}

func (s *woiState) recordedNothing() error {
	if len(s.started) != 0 {
		return fmt.Errorf("the starter recorded %d Specs, the first %q", len(s.started), s.started[0].Argv)
	}
	return nil
}

func (s *woiState) insideOpens(_, app string) error {
	return s.tb.run(func() {
		sub := filepath.Join(s.ws, "sub")
		if a := s.open(app, sub); a.status != http.StatusOK || len(s.started) != 1 || !slices.Equal(s.started[0].Argv, []string{s.locator, sub}) {
			s.tb.Fatalf("open %s: %d %s; started %d", sub, a.status, a.body, len(s.started))
		}
	})
}

// ---- The panel's renders ---------------------------------------------------

// woiApps is the catalogue and workspace the committed goldens were drawn with.
type woiApps struct{}

func (woiApps) Apps(context.Context) ([]openpath.App, error) {
	return []openpath.App{{ID: "editor", Label: "Editor <1>", Kind: openpath.Editor},
		{ID: "term", Label: "Terminal", Kind: openpath.Terminal}, {ID: "files", Label: "Files", Kind: openpath.FileManager}}, nil
}

func (woiApps) Locate(_ context.Context, dir string) (workspace.Workspace, string, error) {
	return workspace.Workspace{ID: "w 1", Path: "/home/ada/src/app"}, dir, nil
}

func (s *woiState) rendered(golden string, who ui.Principal) error {
	return s.tb.run(func() {
		root, sh := testkit.Tree(s.tb), shell.New()
		routes := web.New(web.Config{}, web.Options{Peer: func(*http.Request) (listen.Peer, bool) { return nil, false }})
		s.mounted(root.Apply("host", func(ctx *cordis.Context) error {
			for _, r := range []web.Route{
				{Name: openinui.RouteOpen, Pattern: "/workspaces/{wid}/open-in/{app}", Access: access.Owner(access.Workspace("wid"), access.Opaque("app"))},
				{Name: entries.RouteCreate, Pattern: "/plugins/create", Access: access.Owner()},
			} {
				r.Method, r.Kind, r.Handle = http.MethodPost, web.Action, func(*web.Request) web.Response { return web.Go("/") }
				if _, err := routes.Handle(ctx, r); err != nil {
					return err
				}
			}
			if _, err := shell.Key.Provide(ctx, sh); err != nil {
				return err
			}
			if _, err := web.Key.Provide(ctx, routes); err != nil {
				return err
			}
			if _, err := prefs.Key.Provide(ctx, prefs.NewMemory()); err != nil {
				return err
			}
			return sh.Declare(ctx, shell.Region{Name: shell.RegionHeader, Kind: shell.List})
		}))
		s.mounted(root.Use(sessionpanel.Component, cordis.None{}))
		s.mounted(root.Apply("openin", func(ctx *cordis.Context) error {
			return work.Contribute(ctx, sh, openinui.Contributions(openinui.Deps{
				Opener: func() (openinui.Opener, bool) { return woiApps{}, true },
				Folder: func(context.Context, session.ID) (string, error) { return "/home/ada/src/app/web", nil },
				Routes: func() *web.Routes { return routes },
			}))
		}))
		if s.renders == nil {
			s.renders = map[string]string{}
		}
		s.renders[golden] = sh.RenderRegion(context.Background(), ui.Req{Lang: "en", Principal: who, FormToken: woiToken},
			shell.RegionHeader, shell.Scope{Session: "s1"}, ui.SafeHTML{}).String()
	})
}

func (s *woiState) renderedForOwner() error {
	return s.rendered("panel_owner", ui.Principal{Kind: access.KindOwner})
}

func (s *woiState) renderedForLAN() error {
	return s.rendered("panel_lan", ui.Principal{Kind: "guest", ID: "lan-1"})
}

func (s *woiState) compareGoldens() error {
	norm := func(t string) string { return strings.TrimRight(strings.ReplaceAll(t, "\r\n", "\n"), "\n") }
	for _, name := range []string{"panel_owner", "panel_lan"} {
		want, err := os.ReadFile(filepath.Join(filepath.FromSlash(woiGoldens), name+".golden"))
		if err != nil {
			return err
		}
		if got := s.renders[name]; got == "" || norm(got) != norm(string(want)) {
			s.differ = append(s.differ, fmt.Sprintf("%s:\n got %s\nwant %s", name, got, want))
		}
	}
	return nil
}

func (s *woiState) goldensEqual() error {
	if len(s.differ) != 0 {
		return fmt.Errorf("renders differ from their goldens: %s", strings.Join(s.differ, "\n"))
	}
	return nil
}

func (s *woiState) onlyOwnerContains(text string) error {
	// Any case, so a reworded heading cannot hide the section from the LAN check.
	has := func(name string) bool {
		return strings.Contains(strings.ToLower(s.renders[name]), strings.ToLower(text))
	}
	if own, lan := has("panel_owner"), has("panel_lan"); !own || lan {
		return fmt.Errorf("%q: owner's render %v, LAN principal's %v; want true, false", text, own, lan)
	}
	return nil
}

func (s *woiState) onlyOwnerForms() error { return s.onlyOwnerContains("/open-in/") }

// ---- dsh web in Chrome -----------------------------------------------------

// withSessions runs f on the sessions stored in the home, while no host runs.
func (s *woiState) withSessions(f func(session.Service) error) {
	ctx := context.Background()
	st, err := sqlite.OpenHome(ctx, home.New(s.home))
	s.must(err)
	root := cordis.New()
	root.Loggers().ClearExporters()
	err = f(session.NewService(root, st, session.Config{}))
	root.Dispose()
	s.must(errors.Join(err, st.Close(ctx)))
}

// seed puts the owner's session on the home: in the work folder, on the
// standard preset, its next model the replay's.
func (s *woiState) seed(svc session.Service) error {
	ctx := context.Background()
	h, err := svc.Create(ctx, nil, session.CreateOptions{Header: session.Header{ID: string(woiSession), Cwd: s.work, Preset: "standard"}})
	if err != nil {
		return err
	}
	d, err := agent.SelectionType.Draft(agent.SelectionRecord{Selection: agent.ModelSelection{Route: "replay", Model: "replay"}, Source: agent.SourceSelect})
	if err == nil {
		_, err = h.Append(ctx, d)
	}
	return errors.Join(err, h.Close(ctx))
}

// recording is a replay in dir whose one answer the owner's first message gets.
func (s *woiState) recording(dir string) string {
	m, err := vocab.RestoreMessage("m1", vocab.RoleAssistant, nil, vocab.TextBlock("Ready."))
	s.must(err)
	data, err := json.Marshal(map[string]any{"message": m, "request_digest": "authored", "usage": map[string]int{"input": 1, "output": 1, "total": 2}})
	s.must(err)
	line, err := json.Marshal(map[string]any{"seq": 0, "type": "assistant/message", "pv": 4, "data": string(data)})
	s.must(err)
	s.must(os.MkdirAll(dir, 0o755))
	s.must(os.WriteFile(filepath.Join(dir, "session.jsonl"), []byte("{\"dsh_export\":1}\n"+string(line)+"\n"), 0o600))
	return dir
}

// releaseHost starts dsh web as an operator configures it: the web profile
// declares only the standard preset, so a layer adds the shipped creator.
func (s *woiState) releaseHost(app string) error {
	return s.tb.run(func() {
		// Short paths: the home holds a Unix socket.
		base, err := workspace.Resolve(s.tb.TempDir())
		s.must(err)
		s.home, s.work = filepath.Join(base, "h"), filepath.Join(base, "w")
		s.must(home.Ensure(home.New(s.home)))
		s.must(os.MkdirAll(s.work, 0o700))
		s.withSessions(s.seed)
		creator, err := os.ReadFile(filepath.FromSlash(woiCreator))
		s.must(err)
		// The application is this test's own binary, a program every machine
		// running the suite has; nothing starts it.
		exe, err := os.Executable()
		s.must(err)
		layer := filepath.Join(base, "operator.yml")
		text := "- insert:\n    - id: preset.creator\n      name: agent.preset\n      config:\n" +
			regexp.MustCompile(`(?m)^(.)`).ReplaceAllString(strings.ReplaceAll(string(creator), "\r\n", "\n"), "        $1") +
			"- id: dirbrowse.local\n  merge:\n    roots: [" + strconv.Quote(base) + "]\n" +
			"- id: host.openpath\n  merge:\n    apps:\n      - id: " + app + "\n        label: E2E App\n        kind: editor\n        command: ['" + filepath.ToSlash(exe) + "']\n"
		s.must(os.WriteFile(layer, []byte(text), 0o600))
		env := slices.Clone(woiNoSSH)
		if os.Getenv("DISPLAY") == "" {
			env = append(env, "DISPLAY=:0") // Linux offers "open in" only with a display; nothing is drawn on it
		}
		s.in = weblane.Start(s.tb, weblane.Options{Home: s.home, Replay: s.recording(filepath.Join(base, "rec")), Layers: []string{layer}, Env: env})
	})
}

// waitFor waits until expr holds on the page.
func (s *woiState) waitFor(what, expr string) {
	ctx, cancel := context.WithTimeout(context.Background(), woiWait)
	defer cancel()
	var last error
	if procwait.Poll(ctx, func() bool {
		ok, err := browser.Eval[bool](s.in.Browser, `(() => { try { return !!(`+expr+`); } catch (_) { return false; } })()`)
		last = err
		return err == nil && ok
	}) != nil {
		at, _ := browser.Eval[string](s.in.Browser, `location.pathname + ': ' + document.body.innerText.replace(/\s+/g, ' ').slice(0, 600)`)
		s.tb.Fatalf("waited %v for %s (%v); page %s", woiWait, what, last, at)
	}
}

// woiComposer holds once the session's composer takes text and its live stream
// is open; the composer upgrades only when it is on screen.
const woiComposer = `(document.querySelector('dsh-composer')?.scrollIntoView({block: 'end'}), !!document.querySelector('dsh-composer[data-ready="yes"] #composer-text') && document.querySelector('#ui-state')?.dataset.state === 'live')`

func (s *woiState) openSession() {
	s.must(s.in.Browser.Navigate(s.in.URL + "/sessions/" + string(woiSession)))
	s.waitFor("the session's composer and live stream", woiComposer)
}

func (s *woiState) signedIn() error {
	return s.tb.run(func() {
		b := s.in.Browser
		s.must(b.Viewport(1440, 900))
		s.must(b.Navigate(s.in.SignIn))
		s.openSession()
		// A turn makes the session resident, with the folder "open in" opens.
		s.must(b.SendKeys("#composer-text", "Are you ready?"))
		s.must(b.Click("#composer-send"))
		s.waitFor("the answered turn", `document.querySelector('#transcript').textContent.includes('Ready.') && [...document.querySelectorAll('#transcript .t-turn')].every((n) => !!n.dataset.reason) && `+woiComposer)
		status, err := browser.Eval[int](b, `fetch('/workspaces', {method: 'POST', credentials: 'same-origin', body: new URLSearchParams({_token: document.querySelector('input[name="_token"]').value, path: `+strconv.Quote(s.work)+`})}).then((a) => a.status)`)
		if err != nil || status >= 400 {
			s.tb.Fatalf("register the workspace %s: %d, %v", s.work, status, err)
		}
		s.openSession()
	})
}

func (s *woiState) opensPanel() error {
	return s.tb.run(func() {
		s.must(s.in.Browser.Click("#session-panel-toggle"))
		s.waitFor("the open session panel", `document.querySelector('#session-panel').matches(':popover-open')`)
	})
}

func (s *woiState) listsCatalogue(app string) error {
	return s.tb.run(func() {
		s.waitFor("the applications in the panel", `document.querySelector('#session-panel .openin-apps [data-app] button').getBoundingClientRect().height > 0`)
		read := func(expr string) []string {
			v, err := browser.Eval[string](s.in.Browser, expr)
			s.must(err)
			var l []string
			s.must(json.Unmarshal([]byte(v), &l))
			return l
		}
		drawn := read(`JSON.stringify([...document.querySelectorAll('#session-panel .openin-apps [data-app]')].filter((e) => e.querySelector('button').getBoundingClientRect().height > 0).map((e) => e.dataset.app + ' ' + e.dataset.kind + ' ' + e.querySelector('.k-button-label').textContent))`)
		served := read(`fetch('/open-in', {credentials: 'same-origin'}).then((a) => a.json()).then((l) => JSON.stringify(l.map((a) => a.id + ' ' + a.kind + ' ' + a.label)))`)
		if !slices.Equal(drawn, served) || !slices.Contains(drawn, app+" editor E2E App") {
			s.tb.Fatalf("the panel lists %q, the catalogue %q; want them equal, with %s", drawn, served, app)
		}
		s.tb.Logf("open in: %q", drawn)
	})
}

func (s *woiState) pressesCreate(label string) error {
	return s.tb.run(func() {
		const button = `#session-panel form[data-route="plugins.create"] button`
		got, err := s.in.Browser.Text(button)
		s.must(err)
		if strings.TrimSpace(got) != label {
			s.tb.Fatalf("the panel's button reads %q, want %q", got, label)
		}
		s.must(s.in.Browser.Click(button))
	})
}

func (s *woiState) landsOnNew() error {
	return s.tb.run(func() {
		s.waitFor("a new session with a first draft", `/^\/sessions\/[^\/]+$/.test(location.pathname) && location.pathname !== '/sessions/`+string(woiSession)+`' && document.querySelector('#composer-text').value.startsWith('Create a plugin that')`)
		id, err := browser.Eval[string](s.in.Browser, `decodeURIComponent(location.pathname.slice('/sessions/'.length))`)
		s.must(err)
		s.created = session.ID(id)
	})
}

func (s *woiState) pageShowsPreset(preset string) error {
	return s.tb.run(func() {
		q := strconv.Quote(preset)
		s.waitFor("the preset on the new session's page", `document.querySelector('[data-preset=`+q+`]') !== null || [...document.querySelectorAll('option[value=`+q+`]')].some((e) => e.selected)`)
	})
}

// storedPreset reads both sessions from the home of the host that noTripwires,
// the step before it, stopped.
func (s *woiState) storedPreset(preset string) error {
	return s.tb.run(func() {
		s.withSessions(func(svc session.Service) error {
			for id, want := range map[session.ID]string{s.created: preset, woiSession: "standard"} {
				r, release, err := svc.OpenRead(context.Background(), id)
				if err != nil {
					return err
				}
				h := r.Header()
				release()
				if h.Preset != want {
					return fmt.Errorf("session %s has the preset %q, want %q", id, h.Preset, want)
				}
				if real, err := workspace.Resolve(h.Cwd); err != nil || real != s.work {
					return fmt.Errorf("session %s is in %q (%v), want the workspace %q", id, h.Cwd, err, s.work)
				}
			}
			return nil
		})
	})
}

// noTripwires makes the first call of Stop, which records its failures on the
// running step: a page error or a failed host stop is this step's failure.
func (s *woiState) noTripwires() error {
	return s.tb.run(func() {
		if w := s.in.Stop(); !w.Empty() {
			s.tb.Fatalf("tripwires fired: %+v", w)
		}
	})
}

// ---- The step trace --------------------------------------------------------

// woiKW is each scenario's step keywords in feature order: godog's steps carry none.
var woiKW map[string][]string

func woiKeywords(feature string) (map[string][]string, error) {
	b, err := os.ReadFile(feature)
	if err != nil {
		return nil, err
	}
	m, cur := map[string][]string{}, ""
	for l := range strings.Lines(string(b)) {
		l = strings.TrimSpace(l)
		if n, ok := strings.CutPrefix(l, "Scenario: "); ok {
			cur = n
		} else if k, _, ok := strings.Cut(l, " "); ok && cur != "" && slices.Contains([]string{"Given", "When", "Then", "And", "But"}, k) {
			m[cur] = append(m[cur], k)
		}
	}
	return m, nil
}

// woiTrace prints each step and its outcome, and fails a scenario unless every
// step of the feature was printed in order and ended "-> done.".
type woiTrace struct {
	name    string
	want    []*godog.Step
	started int
	done    []string // the steps that ended "-> done.", in order
	at      time.Time
	failed  bool
}

func (tr *woiTrace) register(ctx *godog.ScenarioContext) {
	ctx.Before(func(c context.Context, sc *godog.Scenario) (context.Context, error) {
		*tr = woiTrace{name: sc.Name, want: sc.Steps}
		fmt.Printf("Scenario: %s\n", sc.Name)
		if len(woiKW[sc.Name]) != len(sc.Steps) {
			return c, fmt.Errorf("trace check: %d keywords for %d steps", len(woiKW[sc.Name]), len(sc.Steps))
		}
		return c, nil
	})
	ctx.StepContext().Before(func(c context.Context, st *godog.Step) (context.Context, error) {
		if tr.failed || tr.started >= len(woiKW[tr.name]) {
			return c, nil
		}
		fmt.Printf("  %s %s\n", woiKW[tr.name][tr.started], st.Text)
		tr.started++
		tr.at = time.Now()
		return c, nil
	})
	ctx.StepContext().After(func(c context.Context, st *godog.Step, status godog.StepResultStatus, err error) (context.Context, error) {
		if tr.failed {
			return c, nil
		}
		d := time.Since(tr.at).Seconds()
		if err == nil && status == godog.StepPassed {
			fmt.Printf("  -> done. (%.3fs)\n", d)
			tr.done = append(tr.done, st.Text)
			return c, nil
		}
		tr.failed = true
		if err == nil {
			err = fmt.Errorf("step %s", status)
		}
		first, rest, more := strings.Cut(err.Error(), "\n")
		fmt.Printf("  -> error: %s (%.3fs)\n", first, d)
		if more {
			fmt.Printf("    | %s\n", strings.ReplaceAll(rest, "\n", "\n    | "))
		}
		return c, nil
	})
	ctx.After(func(c context.Context, sc *godog.Scenario, err error) (context.Context, error) {
		if err != nil {
			return c, err
		}
		if !slices.EqualFunc(tr.done, tr.want, func(got string, st *godog.Step) bool { return got == st.Text }) {
			return c, fmt.Errorf("trace check: %d of %d steps of %q ended done, in order", len(tr.done), len(tr.want), sc.Name)
		}
		return c, nil
	})
}

func InitializeScenario_senders_uploads_importer_and_updater_workspace_open_in_and_session_panel_closure(ctx *godog.ScenarioContext) {
	s := &woiState{tb: &pfoTB{TB: woiOuterT}}
	ctx.After(func(c context.Context, _ *godog.Scenario, err error) (context.Context, error) {
		if end := s.tb.end(); end != nil {
			fmt.Printf("  teardown: %s\n", strings.ReplaceAll(end.Error(), "\n", "\n    | "))
			return c, errors.Join(err, fmt.Errorf("teardown: %w", end))
		}
		return c, err
	})
	(&woiTrace{}).register(ctx)

	ctx.Step(`^a fake catalogue that offers "([^"]+)"$`, s.fakeCatalogue)
	ctx.Step(`^a fake subprocess starter that records each Spec$`, s.fakeStarter)
	ctx.Step(`^a registered workspace "([^"]+)"$`, s.registeredWorkspace)
	ctx.Step(`^the owner opens workspace "([^"]+)" in "([^"]+)"$`, s.ownerOpens)
	ctx.Step(`^the starter recorded one Spec with Detach true$`, s.oneDetached)
	ctx.Step(`^its argv is the catalogue's locator and the folder of workspace "([^"]+)", and nothing else$`, s.argv)
	ctx.Step(`^its standard streams are the null device$`, s.nullStreams)
	ctx.Step(`^its environment holds none of the host's credentials$`, s.noCredentials)
	ctx.Step(`^an application started from that Spec has no Registry entry$`, s.noRegistryEntry)

	ctx.Step(`^the owner asks for "([^"]+)" on each path that is not in a registered workspace:$`, s.asksUnregistered)
	ctx.Step(`^each request fails "([^"]+)"$`, s.eachFails)
	ctx.Step(`^the starter recorded nothing$`, s.recordedNothing)
	ctx.Step(`^a folder inside workspace "([^"]+)" still opens in "([^"]+)"$`, s.insideOpens)

	ctx.Step(`^the session panel rendered for the local owner$`, s.renderedForOwner)
	ctx.Step(`^the same session panel rendered for a LAN principal$`, s.renderedForLAN)
	ctx.Step(`^both renders are compared with their committed goldens$`, s.compareGoldens)
	ctx.Step(`^both renders equal their goldens$`, s.goldensEqual)
	ctx.Step(`^only the owner's render contains "([^"]+)"$`, s.onlyOwnerContains)
	ctx.Step(`^only the owner's render contains a form that opens an application$`, s.onlyOwnerForms)

	ctx.Step(`^a release build of dsh web with the shipped creator preset and an operator application "([^"]+)"$`, s.releaseHost)
	ctx.Step(`^the owner signed in with Chrome, in a session whose folder is a registered workspace$`, s.signedIn)
	ctx.Step(`^the owner opens the session panel$`, s.opensPanel)
	ctx.Step(`^"Open in" lists exactly the applications of the host's catalogue, "([^"]+)" among them$`, s.listsCatalogue)
	ctx.Step(`^the owner presses "([^"]+)"$`, s.pressesCreate)
	ctx.Step(`^the browser lands on a new session with a first draft$`, s.landsOnNew)
	ctx.Step(`^the page shows the new session's preset "([^"]+)"$`, s.pageShowsPreset)
	ctx.Step(`^the stored session's preset is "([^"]+)"$`, s.storedPreset)
	ctx.Step(`^the page raised no error and the host stopped cleanly$`, s.noTripwires)
}

func TestE2E_senders_uploads_importer_and_updater_workspace_open_in_and_session_panel_closure(t *testing.T) {
	woiOuterT = t
	var err error
	if woiKW, err = woiKeywords(woiFeature); err != nil {
		t.Fatalf("read the feature's step keywords: %v", err)
	}
	suite := godog.TestSuite{
		Name:                "senders_uploads_importer_and_updater_workspace_open_in_and_session_panel_closure",
		ScenarioInitializer: InitializeScenario_senders_uploads_importer_and_updater_workspace_open_in_and_session_panel_closure,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"senders_uploads_importer_and_updater_workspace_open_in_and_session_panel_closure.feature"},
			TestingT: t,
			Strict:   true,
			// The steps print the trace; godog's own report would repeat it out of order.
			Output: io.Discard,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the workspace open in and session panel scenarios failed")
	}
}

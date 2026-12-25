package hooks_test

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent/driver"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/scope"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/memstore"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/procwait"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubhook"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/policy"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/shellexec"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/hooks/dialect"
)

// refusing is a sandbox seam with no backend: a confined hook cannot start.
type refusing struct{ sandbox.Service }

func (refusing) Prepare(context.Context, sandbox.Policy, []string) (sandbox.Launch, error) {
	return sandbox.Launch{}, herr.New(sandbox.CodeUnavailable, "no backend")
}

// plant is a process with the x.hooks component mounted over real registries, a
// scripted model and one agent, lead, in the project directory.
type plant struct {
	*rig
	project  string
	sessions session.Service
	agents   agent.Registry
	hooks    hooks.Service
	fiber    *cordis.Fiber
	lead     agent.Handle
}

// unowned is a session the agent registry holds, for reading only.
type unowned struct{ session.Session }

func (unowned) Close(context.Context) error { return nil }

func newPlant(t *testing.T, project string, box sandbox.Service, cfg hooks.Config, turns ...fakemodel.Turn) *plant {
	t.Helper()
	return newPlantOn(t, memstore.New(), project, box, cfg, turns...)
}

// newPlantOn keeps the sessions in st.
func newPlantOn(t *testing.T, st store.Store, project string, box sandbox.Service, cfg hooks.Config, turns ...fakemodel.Turn) *plant {
	t.Helper()
	dirs := workdirtest.New()
	for _, id := range []session.ID{"lead", "child"} {
		dirs.Set(id, project, project)
	}
	return newPlantIn(t, st, world{dirs: dirs, resolver: func(*plant) sandbox.Resolver {
		return &sandboxtest.Resolver{Default: sandbox.WorkspaceWrite, Workdir: dirs}
	}}, project, box, cfg, turns...)
}

// world is where a plant's sessions take their directory and policy from.
type world struct {
	dirs     workdir.Lookup
	resolver func(*plant) sandbox.Resolver
	// folder and workdir are set when the driver attaches each session to a real
	// working-directory service, and detaches it at the session's end.
	folder  *views.Registry
	workdir driver.Workdir
}

// newPlantIn is newPlantOn in the world w.
func newPlantIn(t *testing.T, st store.Store, w world, project string, box sandbox.Service, cfg hooks.Config, turns ...fakemodel.Turn) *plant {
	t.Helper()
	p := &plant{rig: &rig{t: t, root: cordis.New()}, project: project}
	t.Cleanup(p.root.Dispose)
	for _, c := range []*cordis.Component{scope.Component, core.Component} {
		must(0, must(p.root.Use(c, cordis.None{})).Wait())
	}
	var svc tools.Service
	must(0, must(p.root.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		svc, err = tools.Key.Get(c)
		return err
	})).Wait())
	must(svc.Register(p.root, tools.Define(tools.Spec[struct{}, string]{Name: "mark", Description: "Mark.",
		Run: func(context.Context, struct{}, tools.Run) (string, error) { p.bodies.Add(1); return "marked", nil }})))
	must(svc.Register(p.root, tools.Define(tools.Spec[struct{}, string]{Name: "fail", Description: "Fail.",
		Run: func(context.Context, struct{}, tools.Run) (string, error) {
			return "", herr.New("test/broke", "it broke")
		}})))
	p.agents = agent.NewRegistry(p.root)
	var sessions session.Config
	if w.folder != nil {
		sessions.Folder = w.folder
	}
	p.sessions = session.NewService(p.root, st, sessions)
	must(session.StoreKey.Provide(p.root, st))
	must(session.Key.Provide(p.root, p.sessions))
	must(agent.Agents.Provide(p.root, p.agents))
	must(workdir.Key.Provide(p.root, w.dirs))
	must(sandbox.ResolverKey.Provide(p.root, w.resolver(p)))
	must(sandbox.ServiceKey.Provide(p.root, box))
	models := llm.New()
	fakemodel.Register(t, models, "r/a", fakemodel.NewTransport(t, turns...))
	// The working-directory guard is filed in the agent's scope, so the scopes come
	// from the table the tools service layers by.
	var scopes scope.Table
	must(0, must(p.root.Inject([]string{scope.TableKey.Name()}, func(c *cordis.Context) (err error) {
		scopes, err = scope.TableKey.Get(c)
		return err
	})).Wait())
	must(p.agents.SetFactory(p.root, must(driver.NewFactory(driver.FactoryOptions{Context: p.root, Scopes: scopes,
		Models: spy{models, p.rig}, Tools: svc, Prompt: prompter{}, Sessions: p.sessions, Workdir: w.workdir}))))
	cfg.Bash = must(gitBash(t)(shellexec.LocalHost(os.Environ()))).Path
	p.fiber = must(p.root.Use(hooks.Component, cfg))
	must(0, p.fiber.Wait())
	must(0, must(p.root.Inject([]string{hooks.Key.Name()}, func(c *cordis.Context) (err error) {
		p.hooks, err = hooks.Key.Get(c)
		return err
	})).Wait())
	p.lead = must(p.agents.Create(p.root, agent.CreateOptions{Session: "lead", Cwd: project, Model: agent.ModelSelection{Route: "r/a"}}))
	s, ok := p.sessions.Get("lead")
	if !ok {
		t.Fatal("lead has no session")
	}
	p.sess = unowned{s}
	return p
}

// ask sends lead a prompt and waits for its turn to end.
func (p *plant) ask(text string) {
	p.t.Helper()
	must(agent.Send(p.t.Context(), p.lead.Agent(), agent.ListNextTurn, agent.InboxMessage{Source: agent.SourceUser, Text: text}))
	ctx, cancel := context.WithTimeout(p.t.Context(), 60*time.Second)
	defer cancel()
	must(0, agent.WaitIdle(ctx, p.lead.Agent()))
}

// invoked are the audit events of lead: each hook run's source and confinement.
func (p *plant) invoked() (out []hooks.Invoked) {
	p.t.Helper()
	for _, ev := range must(p.sess.Read(context.Background(), 0, 0)) {
		if ev.Type() == hooks.InvokedType.Name() {
			out = append(out, must(hooks.InvokedType.As(ev)))
		}
	}
	return out
}

// pluginRoot is a directory holding the stub as stub-hook.
func pluginRoot(t *testing.T) string {
	t.Helper()
	dir, name := t.TempDir(), "stub-hook"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	must(0, os.WriteFile(filepath.Join(dir, name), must(os.ReadFile(stubhook.Build(t))), 0o700))
	return dir
}

// An existing Claude Code settings.json fires its hooks at the nine points of a
// scripted session with a child agent; what each hook read is the golden.
//
//dsh:test DH-T-XHOOKS-5
func TestClaudeCodeFileFiresAtNinePoints(t *testing.T) {
	project, plugin := t.TempDir(), pluginRoot(t)
	model := agent.ModelSelection{Route: "r/a"}
	p := newPlant(t, project, refusing{}, hooks.Config{
		Sources: []hooks.Source{{Dialect: dialect.ClaudeCode, Path: must(filepath.Abs("testdata/.claude/settings.json")),
			PluginRoot: plugin, Confine: hooks.ConfineNone}},
		ToolAliases: map[string]string{"mark": "Mark"}},
		fakemodel.Calls(fakemodel.Tool("c1", "mark", "{}")), fakemodel.Calls(fakemodel.Tool("c2", "fail", "{}")),
		fakemodel.Reply("all done"), fakemodel.Reply("child done"))
	events := filepath.Join(plugin, "events")
	count := func(point string) int {
		return len(slices.DeleteFunc(stubhook.Records(t, events), func(r stubhook.Record) bool {
			return !strings.Contains(r.Stdin, `"hook_event_name":"`+point+`"`)
		}))
	}
	p.ask("go")
	m := subagent.New(p.agents, subagent.WithSessions(p.sessions), subagent.WithInteractions(human.New()),
		subagent.WithSandbox(&sandboxtest.Resolver{Default: sandbox.WorkspaceWrite}))
	act := must(m.Start(p.root, subagent.Spec{Session: "child", Creator: p.lead.Agent().Ref(), Prompt: "help", Model: &model}))
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	must(act.Result(ctx))
	procwait.Until(ctx, t, func() bool { return count("SubagentStop") == 1 })
	must(0, p.lead.Dispose(ctx))
	procwait.Until(ctx, t, func() bool { return count("SessionEnd") == 2 })

	// The subagent points run beside the child's own, so the golden is ordered by
	// session and point; the runs of one point keep their order.
	order := []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "PostToolUseFailure", "Stop", "SubagentStart", "SubagentStop", "SessionEnd"}
	type line struct {
		Event   string `json:"hook_event_name"`
		Session string `json:"session_id"`
		text    string
	}
	var lines []line
	for _, r := range stubhook.Records(t, events) {
		if !strings.HasSuffix(r.Stdin, "}\n") {
			t.Errorf("%q is not one line", r.Stdin)
		}
		if must(filepath.EvalSymlinks(r.Dir)) != must(filepath.EvalSymlinks(project)) || r.Project != project {
			t.Errorf("a hook ran in %s for project %s, want %s", r.Dir, r.Project, project)
		}
		var l line
		must(0, json.Unmarshal([]byte(r.Stdin), &l))
		quoted := must(json.Marshal(project))
		l.text = strings.ReplaceAll(r.Stdin, string(quoted), `"<project>"`)
		lines = append(lines, l)
	}
	slices.SortStableFunc(lines, func(a, b line) int {
		return cmp.Or(-strings.Compare(a.Session, b.Session), slices.Index(order, a.Event)-slices.Index(order, b.Event))
	})
	var got strings.Builder
	for _, l := range lines {
		got.WriteString(l.text)
	}
	for _, point := range order {
		if count(point) == 0 {
			t.Errorf("nothing fired at %s", point)
		}
	}
	golden.Assert(t, "nine_points", got.String())
}

// noting is a sandbox seam that notes the policy of each start and runs the program
// as it is.
type noting struct {
	sandbox.Service
	mu  sync.Mutex
	got []sandbox.Policy
}

func (n *noting) Prepare(_ context.Context, p sandbox.Policy, _ []string) (sandbox.Launch, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.got = append(n.got, p)
	return sandbox.Untrusted("the test notes the policy"), nil
}

// A confined SessionEnd hook runs although the session's working directory is
// detached by then, also when it is the session's only hook. Its policy is the
// session's, and never wider than the mode the session ended in.
//
//dsh:test DH-T-XHOOKS-5
func TestConfinedSessionEndRunsAfterTheDirectoryIsDetached(t *testing.T) {
	for name, c := range map[string]struct {
		mode sandbox.Mode
		// before runs between SessionStart and the session's end.
		before func(*plant, *policy.Resolver)
		turns  []fakemodel.Turn
		want   sandbox.Mode
	}{
		"workspace-write": {mode: sandbox.WorkspaceWrite, want: sandbox.WorkspaceWrite},
		"narrowed after the last event": {mode: sandbox.DangerFullAccess, want: sandbox.WorkspaceWrite,
			before: func(_ *plant, r *policy.Resolver) { must(0, r.SetMode(t.Context(), "lead", sandbox.WorkspaceWrite)) }},
		"clamped at the last event": {mode: sandbox.WorkspaceWrite, want: sandbox.ReadOnly, turns: []fakemodel.Turn{fakemodel.Reply("done")},
			before: func(p *plant, r *policy.Resolver) {
				release := must(r.Clamp("lead", sandbox.ReadOnly))
				p.ask("go")
				release()
			}},
	} {
		t.Run(name, func(t *testing.T) {
			project := must(filepath.EvalSymlinks(t.TempDir()))
			path := filepath.Join(t.TempDir(), "hooks.json")
			writeAt(t, path, hooks.SessionEnd, "cat >ended")
			folds := views.New()
			dirs := must(workdir.New(folds, local.New()))
			box := &noting{}
			var resolver *policy.Resolver
			p := newPlantIn(t, memstore.New(), world{dirs: dirs, folder: folds, workdir: dirs, resolver: func(p *plant) sandbox.Resolver {
				resolver = must(policy.New(policy.Config{DefaultMode: c.mode}, policy.Deps{Owner: p.root, Sessions: p.sessions, Workdir: dirs, FS: local.New()}))
				return resolver
			}}, project, box, hooks.Config{Sources: []hooks.Source{{Dialect: dialect.ClaudeCode, Path: path}}}, c.turns...)
			root := must(must(dirs.Access("lead")).Root())
			if c.before != nil {
				c.before(p, resolver)
			}
			must(0, p.lead.Dispose(t.Context()))

			if _, err := dirs.Access("lead"); !herr.Has(err, workdir.CodeUnavailable) {
				t.Fatalf("the directory is still attached: %v", err)
			}
			if in, err := os.ReadFile(filepath.Join(project, "ended")); err != nil || !strings.Contains(string(in), `"hook_event_name":"SessionEnd"`) {
				t.Errorf("the hook read %q: %v", in, err)
			}
			if len(box.got) != 1 || box.got[0].Mode() != c.want {
				t.Fatalf("policies %+v, want one of mode %s", box.got, c.want)
			}
			if roots := box.got[0].WriteRoots(); c.want == sandbox.WorkspaceWrite && (len(roots) != 1 || roots[0].Path != root) {
				t.Errorf("write roots %+v, want %s", roots, root)
			}
		})
	}
}

// write puts a hook file with one PreToolUse command in dir and returns its path
// and digest.
func write(t *testing.T, path, line string) hooks.Digest {
	t.Helper()
	return writeAt(t, path, hooks.PreToolUse, line)
}

// writeAt is write for the point at.
func writeAt(t *testing.T, path string, at hooks.Point, line string) hooks.Digest {
	t.Helper()
	b := must(json.Marshal(map[string]any{"hooks": map[string]any{string(at): []any{map[string]any{
		"hooks": []any{map[string]any{"type": "command", "command": line}}}}}}))
	must(0, os.MkdirAll(filepath.Dir(path), 0o700))
	must(0, os.WriteFile(path, b, 0o600))
	sum := sha256.Sum256(b)
	return hooks.Digest(hex.EncodeToString(sum[:]))
}

// calls scripts n turns that each call mark once.
func calls(n int) (ts []fakemodel.Turn) {
	for i := range n {
		ts = append(ts, fakemodel.Calls(fakemodel.Tool(fmt.Sprintf("c%d", i), "mark", "{}")), fakemodel.Reply("done"))
	}
	return ts
}

// Only the source that says confine: none runs outside the sandbox: with no
// backend the other's hook cannot start, which denies the call. Both are audited.
//
//dsh:test DH-T-XHOOKS-5
func TestConfineNoneIsPerSource(t *testing.T) {
	dir := t.TempDir()
	free, held := filepath.Join(dir, "free.json"), filepath.Join(dir, "held.json")
	write(t, free, "exit 0")
	write(t, held, "exit 0")
	p := newPlant(t, dir, refusing{}, hooks.Config{Sources: []hooks.Source{
		{Dialect: dialect.ClaudeCode, Path: free, Confine: hooks.ConfineNone}, {Dialect: dialect.Codex, Path: held}}}, calls(1)...)
	p.ask("go")
	if p.bodies.Load() != 0 || !strings.Contains(p.sent(1), "hooks/start-failed") {
		t.Errorf("the tool ran %d times; the model was told %s", p.bodies.Load(), p.sent(1))
	}
	got := map[string]string{}
	for _, in := range p.invoked() {
		got[filepath.Base(in.Source)] = in.Confine
		t.Logf("hook/invoked %s", must(json.Marshal(in)))
	}
	if len(got) != 2 || got["free.json"] != "none" || got["held.json"] != "session" {
		t.Errorf("confinements %v", got)
	}
}

// A handler without a command is recorded under its place in the file: a start
// failure that denies the call.
func TestHandlerWithoutCommandIsRecorded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	write(t, path, " ")
	p := newPlant(t, dir, refusing{}, hooks.Config{Sources: []hooks.Source{{Dialect: dialect.ClaudeCode, Path: path}}}, calls(1)...)
	p.ask("go")
	in, out := p.results()
	want := path + "#PreToolUse[0].hooks[0]"
	if len(in) != 1 || len(out) != 1 || in[0].Handler != want || out[0].Handler != want ||
		out[0].Failure != hooks.FailureStart || out[0].Decision != "deny" || p.bodies.Load() != 0 {
		t.Errorf("invoked %+v, results %+v, the tool ran %d times", in, out, p.bodies.Load())
	}
}

// A source that asks for it gets the session's export for the time of the run;
// another source's transcript_path is empty.
func TestTranscriptIsWrittenForTheSourceThatAsks(t *testing.T) {
	dir := t.TempDir()
	with, without := filepath.Join(dir, "with.json"), filepath.Join(dir, "without.json")
	write(t, with, `in=$(cat); p=${in#*'"transcript_path":"'}; p=${p%%'"'*}; printf %s "$p" >path; cp "${p//'\\'//}" copy`)
	write(t, without, "cat >plain")
	layout := home.New(filepath.Join(t.TempDir(), "home"))
	must(0, home.Ensure(layout))
	st := must(sqlite.Open(t.Context(), layout.DB()))
	t.Cleanup(func() { must(0, st.Close(context.Background())) })
	p := newPlantOn(t, st, dir, refusing{}, hooks.Config{Sources: []hooks.Source{
		{Dialect: dialect.ClaudeCode, Path: with, Confine: hooks.ConfineNone, Transcript: true},
		{Dialect: dialect.ClaudeCode, Path: without, Confine: hooks.ConfineNone}}}, calls(2)...)

	// Without a home there is no place for the file, and the hook fails.
	p.ask("first")
	if p.bodies.Load() != 0 || !strings.Contains(p.sent(1), "no home directory") {
		t.Errorf("the tool ran %d times; the model was told %s", p.bodies.Load(), p.sent(1))
	}
	must(home.Key.Provide(p.root, layout))
	p.ask("the second prompt")
	if p.bodies.Load() != 1 {
		_, out := p.results()
		t.Fatalf("the tool ran %d times; results %+v", p.bodies.Load(), out)
	}
	read := func(name string) string { return string(must(os.ReadFile(filepath.Join(dir, name)))) }
	if text := read("copy"); !strings.Contains(text, "the second prompt") || !strings.Contains(text, `"dsh_export_end"`) {
		t.Errorf("the hook read %q", text)
	}
	left := must(os.ReadDir(filepath.Join(layout.Cache(), hooks.TranscriptDir)))
	if path := read("path"); !strings.Contains(path, hooks.TranscriptDir) || len(left) != 0 {
		t.Errorf("the transcript was %s; left %v", path, left)
	}
	if text := read("plain"); !strings.Contains(text, `"transcript_path":""`) {
		t.Errorf("the other source read %s", text)
	}
}

// A project's hook file runs nothing before an owner approves its bytes, runs
// under the session's sandbox after, and stops at one changed byte.
//
//dsh:test DH-T-XHOOKS-5
func TestProjectFileRunsOnlyApprovedBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".claude", "settings.json")
	digest := write(t, path, "exit 0")
	cfg := hooks.Config{DiscoverProject: true}
	p := newPlant(t, dir, refusing{}, cfg, calls(3)...)
	step := func(what string, bodies int32, runs int, trust hooks.Trust) {
		t.Helper()
		p.ask("go")
		if n := len(p.invoked()); p.bodies.Load() != bodies || n != runs {
			t.Errorf("%s: the tool ran %d times, want %d; %d hook runs, want %d", what, p.bodies.Load(), bodies, n, runs)
		}
		if s := p.hooks.Sources(); len(s) != 1 || s[0].Trust != trust || !s[0].Project || s[0].Confine != hooks.ConfineSession {
			t.Errorf("%s: sources %+v", what, s)
		}
	}
	step("before approval", 1, 0, hooks.TrustUntrusted)

	cfg.Bash = must(gitBash(t)(shellexec.LocalHost(os.Environ()))).Path
	cfg.Trusted = []hooks.Trusted{{Path: path, SHA256: digest}}
	must(0, p.fiber.Update(cfg, true))
	// The approved hook runs, but confined: this process has no sandbox, so the
	// call is denied and never runs the hook as the user.
	step("approved", 1, 1, hooks.TrustApproved)
	if in := p.invoked()[0]; in.Confine != "session" || in.Source != path {
		t.Errorf("invoked %+v", in)
	}

	must(0, os.WriteFile(path, append(must(os.ReadFile(path)), ' '), 0o600))
	step("one byte more", 2, 1, hooks.TrustUntrusted)

	for name, d := range map[string]hooks.Digest{"the old digest": digest, "no digest": ""} {
		if err := p.hooks.Trust(t.Context(), path, d); !herr.Has(err, hooks.CodeTrust) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := p.hooks.Trust(t.Context(), filepath.Join(dir, "other.json"), digest); !herr.Has(err, hooks.CodeTrust) {
		t.Errorf("an unknown file: %v", err)
	}
}

// An edited operator file is read again, and one that can no longer be read keeps
// guarding: the prompt is refused, not waved through.
//
//dsh:test DH-T-XHOOKS-5
func TestEditedFileIsReadAgain(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	write(t, path, "echo 'first rule' >&2; exit 2")
	p := newPlant(t, dir, refusing{}, hooks.Config{Sources: []hooks.Source{{Dialect: dialect.Codex, Path: path, Confine: hooks.ConfineNone}}}, calls(2)...)
	p.ask("go")
	if p.bodies.Load() != 0 || !strings.Contains(p.sent(1), "first rule") {
		t.Errorf("the tool ran %d times; the model was told %s", p.bodies.Load(), p.sent(1))
	}
	write(t, path, "exit 0")
	p.ask("go")
	if p.bodies.Load() != 1 {
		t.Errorf("after the edit the tool ran %d times", p.bodies.Load())
	}
	for name, spoil := range map[string]func() error{
		"not JSON": func() error { return os.WriteFile(path, []byte("{"), 0o600) },
		"gone":     func() error { return os.Remove(path) },
	} {
		must(0, spoil())
		p.ask("go")
		if e := p.end(); e.Kind != event.ReasonBlocked || !strings.Contains(e.Detail, "hooks/start-failed") {
			t.Errorf("%s: the turn ended %+v", name, e)
		}
		if s := p.hooks.Sources(); len(s) != 1 || len(s[0].Diagnostics) != 1 {
			t.Errorf("%s: sources %+v", name, s)
		}
		must(0, os.WriteFile(path, []byte("{}"), 0o600))
	}
}

// The zero configuration is valid, and a setting that would not guard as written is
// refused.
func TestConfigValidate(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "hooks.json")
	if err := (hooks.Config{}).Validate(); err != nil {
		t.Error(err)
	}
	for name, c := range map[string]hooks.Config{
		"dialect":   {Sources: []hooks.Source{{Path: abs}}},
		"path":      {Sources: []hooks.Source{{Dialect: dialect.Codex, Path: "hooks.json"}}},
		"confine":   {Sources: []hooks.Source{{Dialect: dialect.Codex, Path: abs, Confine: "off"}}},
		"digest":    {Trusted: []hooks.Trusted{{Path: abs, SHA256: "abc"}}},
		"onFailure": {OnFailure: "allow"},
		"limit":     {MaxParallel: -1},
	} {
		if c.Validate() == nil {
			t.Errorf("a bad %s was accepted", name)
		}
	}
}

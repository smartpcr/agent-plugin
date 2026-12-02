package builtin_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/agentpreset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
)

// releaseHome is the environment of a release dsh run with every home at dir's
// subdirectories (so two runs share DSH_HOME) and no model key.
func releaseHome(dir string, extra ...string) []string {
	var env []string
	for _, name := range []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "CLAUDE_CONFIG_DIR", "COPILOT_HOME", "DSH_HOME"} {
		env = append(env, name+"="+filepath.Join(dir, strings.ToLower(name)))
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN"} {
		env = append(env, name+"=")
	}
	return append(env, extra...)
}

// headlessRun runs the release `dsh --layer layer headless --json args...` in
// workdir with env and returns its exit code and output.
func headlessRun(t *testing.T, workdir, layer string, env []string, args ...string) (int, string) {
	t.Helper()
	h, err := launcher.Run(t, releaseWithin, launcher.Program{
		Argv: append([]string{dshbin.Path(t), "--layer", layer, "headless", "--json"}, args...),
		Dir:  workdir, Env: env, MaxOutput: 4 << 20,
	})
	out := h.Stdout.String() + h.Stderr.String()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return h.Process.ExitCode(), out
}

// jsonQuote is s as a JSON string, which is also a YAML scalar.
func jsonQuote(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// writeFile writes text to p, creating its directory.
func writeFile(t *testing.T, p, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// replayScenario writes an authored one-reply scenario (a text answer, no tool
// call) under dir and returns its path.
func replayScenario(t *testing.T, dir string) string {
	t.Helper()
	sc := filepath.Join(dir, "scenario")
	writeFile(t, filepath.Join(sc, "scenario.json"), `{"profile":"headless","input":"hello","recording":"authored","route":"replay","model":"replay"}`+"\n")
	writeFile(t, filepath.Join(sc, "session.jsonl"),
		`{"dsh_export":1,"session":{"id":"<session:1>","created_at":"<time>","cwd":"<workspace>","preset":"standard"},"inherited":0}`+"\n"+
			`{"seq":0,"time":"<time>","type":"assistant/message","pv":4,"op":1,"data":"{\"message\":{\"blocks\":[{\"kind\":\"text\",\"text\":{\"text\":\"noted\"}}],\"id\":\"<msg:1>\",\"role\":\"assistant\"},\"request_digest\":\"<digest:1>\",\"served_by\":\"replay\"}"}`+"\n")
	return sc
}

// replayLayer writes the test layer of one release run: llm.replay over
// scenario writing its requests to requests, selected by cli.headless, and the
// standard preset's fs.tools and shellexec.tools removed (bundles/headless.yml's
// null-merge form), so the agent has no tool and the one reply ends the turn.
func replayLayer(t *testing.T, dir, scenario, requests string) string {
	t.Helper()
	text := fmt.Sprintf(`- insert:
    - id: replay
      name: llm.replay
      config:
        scenario: %s
        requests: %s
        route: replay
        model: replay
- id: cli.headless
  name: cli.headless
  merge:
    route: replay
    model: replay
- id: preset.standard
  name: agent.preset
  merge:
    children:
      shellexec.tools: null
      fs.tools: null
`, jsonQuote(t, scenario), jsonQuote(t, requests))
	p := filepath.Join(dir, "layer.yml")
	writeFile(t, p, text)
	return p
}

// readRequest is requests/000.json of a run.
func readRequest(t *testing.T, requests string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(requests, "000.json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// resultSession is the session id of a --json run's run/result line.
func resultSession(t *testing.T, out string) string {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		var r struct{ Type, Session string }
		if json.Unmarshal([]byte(line), &r) == nil && r.Type == "run/result" && r.Session != "" {
			return r.Session
		}
	}
	t.Fatalf("no run/result line:\n%s", out)
	return ""
}

// K13, G6 of DSH-M2-GAPS: a dsh built with no tags sends the working
// directory's AGENTS.md in an <instructions> block. An edit seen by the same
// live agent is boot's TestReleaseLiveAgentSeesAnExternalInstructionEdit.
func TestReleaseInstructionFilesReachTheModel(t *testing.T) {
	root := t.TempDir()
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "AGENTS.md"), "T1: always answer in haiku.\n")
	req := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(req, ".keep"), "")
	code, out := headlessRun(t, workdir, replayLayer(t, root, replayScenario(t, root), req), releaseHome(root), "hello")
	if code != 0 || strings.Contains(out, "agentpreset/") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if r := readRequest(t, req); !strings.Contains(r, "<instructions>") || !strings.Contains(r, "T1: always answer in haiku.") {
		t.Fatalf("the request lacks the AGENTS.md block:\n%s", r)
	}
}

// K13: with no config the user-global chain is read: $DSH_HOME/AGENTS.md (the
// launch's home), then ~/.agents/AGENTS.md, before the project's file.
func TestReleaseUserInstructionChain(t *testing.T) {
	root := t.TempDir()
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "AGENTS.md"), "PROJECT-RULE\n")
	user := "HOME"
	if runtime.GOOS == "windows" {
		user = "USERPROFILE"
	}
	writeFile(t, filepath.Join(root, strings.ToLower(user), ".agents", "AGENTS.md"), "AGENTS-HOME-RULE\n")
	// The home is made private first, as a launch would; a file written into a
	// fresh directory would leave it with inherited access.
	layout := home.New(filepath.Join(root, "dsh_home"))
	if err := home.Ensure(layout); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(layout.Root(), "AGENTS.md"), "DSH-HOME-RULE\n")
	req := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(req, ".keep"), "")
	code, out := headlessRun(t, workdir, replayLayer(t, root, replayScenario(t, root), req), releaseHome(root), "hello")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	r := readRequest(t, req)
	at := func(text string) int {
		i := strings.Index(r, text)
		if i < 0 {
			t.Fatalf("the request lacks %q:\n%s", text, r)
		}
		return i
	}
	if d, a, p := at("DSH-HOME-RULE"), at("AGENTS-HOME-RULE"), at("PROJECT-RULE"); !(d < a && a < p) {
		t.Errorf("the chain is out of order (dsh home %d, agents home %d, project %d):\n%s", d, a, p, r)
	}
}

// K13: with no instruction file in the workdir or the user homes the request
// has no <instructions> block and the turn succeeds.
func TestReleaseNoInstructionFileNoBlock(t *testing.T) {
	root := t.TempDir()
	workdir := filepath.Join(root, "work")
	writeFile(t, filepath.Join(workdir, "README.md"), "no instructions here\n")
	req := filepath.Join(root, "requests")
	writeFile(t, filepath.Join(req, ".keep"), "")
	code, out := headlessRun(t, workdir, replayLayer(t, root, replayScenario(t, root), req), releaseHome(root), "hello")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if r := readRequest(t, req); strings.Contains(r, "<instructions>") {
		t.Fatalf("the request carries an instructions block:\n%s", r)
	}
}

// K13 and K16: against the release catalogue the shipped standard preset
// resolves persona, context.instructions and fs.tools (in the release build
// since Stage 2.2), and its one issue is the unbuilt shellexec.tools child, so
// the preset is broken by default and a change to the shipped defaults shows
// here.
func TestReleaseStandardPresetChildren(t *testing.T) {
	std, err := agentpreset.Shipped(agentpreset.Standard)
	if err != nil {
		t.Fatal(err)
	}
	got := standardIssues(t, std)
	text := strings.Join(got, "\n")
	for _, child := range []string{"persona", builtin.InstructionsName, "fs.tools"} {
		if strings.Contains(text, "children."+child+":") {
			t.Errorf("standard's %s child has an issue:\n%s", child, text)
		}
	}
	if len(got) != 1 || !strings.Contains(text, "children.shellexec.tools:") || !strings.Contains(text, "unknown component") {
		t.Errorf("standard's issues = %q, want exactly the unknown shellexec.tools", got)
	}
}

// K16 (E2E-G7-08): composing the committed DH-E-STORAGE-6 seed layer over the
// headless profile's bundles gives the standard preset entry the fs.tools child
// and leaves it with no issue against the release catalogue, so the registry
// installs it usable; without the layer standard has no fs.tools. The build
// stays covered, with one optional.yml row for each spill item the layer
// inserts (the attachment store and fs.tools are mounted by bundles/minimal.yml,
// so they have none), and the layer inserts nothing else.
func TestStorage6SeedLayerMakesStandardUsable(t *testing.T) {
	def, err := profile.Lookup(profile.Headless)
	if err != nil {
		t.Fatal(err)
	}
	bundles, err := profile.BundleLayers(def)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("..", "..", "..", "test", "replay", "testdata", "storage6-seed", "layer.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	seed, issues, err := profile.ParseLayer("storage6-seed", path, data)
	if err != nil || len(issues) != 0 {
		t.Fatalf("the seed layer: %v, %v", issues, err)
	}
	without := composedStandard(t, def, bundles)
	if _, ok := without.Children["fs.tools"]; ok {
		t.Fatalf("standard has fs.tools without the seed layer: %v", without.Children)
	}
	std := composedStandard(t, def, append(slices.Clone(bundles), seed))
	if _, ok := std.Children["fs.tools"]; !ok {
		t.Fatalf("standard with the seed layer has no fs.tools child: %v", std.Children)
	}
	if got := standardIssues(t, std); len(got) != 0 {
		t.Fatalf("standard with the seed layer has issues %q, want none", got)
	}

	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, it := range cat.Items() {
		names = append(names, it.Name)
	}
	if err := profile.Coverage(names); err != nil {
		t.Fatal(err)
	}
	optional, err := profile.Optional()
	if err != nil {
		t.Fatal(err)
	}
	inserted := []string{builtin.AttachmentsName, builtin.SpillName, builtin.SpillPolicyName}
	for _, name := range []string{builtin.SpillName, builtin.SpillPolicyName} {
		if n := countRows(optional, name); n != 1 {
			t.Errorf("optional.yml has %d rows for %s, want 1", n, name)
		}
	}
	// The minimal bundle mounts the attachment store and fs.tools (read_image), so
	// the coverage check above holds them as mounted, not listed.
	for _, name := range []string{builtin.AttachmentsName, "fs.tools"} {
		if n := countRows(optional, name); n != 0 {
			t.Errorf("optional.yml has %d rows for %s, which bundles/minimal.yml mounts; want 0", n, name)
		}
	}
	var got []string
	for _, op := range seed.Ops {
		for _, e := range op.Entries {
			got = append(got, e.Name)
		}
	}
	if slices.Sort(got); !slices.Equal(got, inserted) {
		t.Errorf("the seed layer inserts %v, want %v", got, inserted)
	}
}

// composedStandard is the standard preset declaration of def composed from
// layers.
func composedStandard(t *testing.T, def profile.Definition, layers []loader.Layer) agentpreset.Declaration {
	t.Helper()
	tree, issues, err := profile.Compose(def, layers)
	if err != nil {
		t.Fatal(err)
	}
	// The bundles' merges of entries other profiles hold are issues here too;
	// only the seed layer's own are failures.
	for _, is := range issues {
		if strings.Contains(fmt.Sprint(is), "storage6-seed") {
			t.Fatalf("the seed layer composes with issue %v", is)
		}
	}
	for _, e := range tree {
		if e.ID == "preset.standard" && e.Name == "agent.preset" {
			d, err := agentpreset.ParseDeclaration("preset.standard", e.Config, agentpreset.Standard)
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
	}
	t.Fatal("the composed tree has no preset.standard entry")
	return agentpreset.Declaration{}
}

// standardIssues is the static issues of decl as the default preset against the
// release catalogue.
func standardIssues(t *testing.T, decl agentpreset.Declaration) []string {
	t.Helper()
	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, is := range agentpreset.Validate(agentpreset.Config{Default: decl.ID}, []agentpreset.Declaration{decl}, cat) {
		got = append(got, fmt.Sprint(is))
	}
	return got
}

func countRows(rows []profile.OptionalItem, name string) int {
	n := 0
	for _, r := range rows {
		if r.Name == name {
			n++
		}
	}
	return n
}

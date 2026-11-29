//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/profile"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/headless"
	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/claudestandin/standin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// ccrModel is the model the selection layer names; the text fixture's client
// reports it too.
const ccrModel = "claude-sonnet-4-5"

// ccrWithin bounds one run of the release dsh, its whole tree included.
const ccrWithin = 2 * time.Minute

// ccrT is the suite's test: the temp homes, temp dirs, builds and launched trees
// of every scenario hang off it and are removed when the suite ends.
var ccrT *testing.T

// The release dsh (no tags) and claude-standin (-tags e2e), built once per suite.
var (
	ccrBuildOnce sync.Once
	ccrDsh       string
	ccrStandin   string
	ccrBuildErr  error
)

// ccrTB is the suite's test handed to the test kit (launcher, temphome): a kit
// fatal becomes a panic that ccrTry turns into the step's error, so it never
// calls FailNow on the parent test from a scenario's subtest goroutine.
type ccrTB struct{ testing.TB }

type ccrFatal struct{ msg string }

func (t ccrTB) Fatal(args ...any)                 { panic(ccrFatal{fmt.Sprint(args...)}) }
func (t ccrTB) Fatalf(format string, args ...any) { panic(ccrFatal{fmt.Sprintf(format, args...)}) }
func (t ccrTB) FailNow()                          { panic(ccrFatal{"FailNow"}) }
func (t ccrTB) Helper()                           {}

// ccrTry runs f with the kit's test, returning a kit fatal as an error.
func ccrTry(f func(tb testing.TB)) (err error) {
	defer func() {
		if r := recover(); r != nil {
			fe, ok := r.(ccrFatal)
			if !ok {
				panic(r)
			}
			err = errors.New(fe.msg)
		}
	}()
	f(ccrTB{ccrT})
	return nil
}

// ccrWorld is the state of one scenario.
type ccrWorld struct {
	mod string

	golden  string
	printed string

	host   *launcher.Host
	root   string
	record string
	result struct{ Type, Session string }

	literals, calls []string
	kinds           []string
	resolver        sandbox.Resolver

	mounted map[string][]string

	cmdOut  string
	cmdCode int
}

func (w *ccrWorld) path(rel string) string { return filepath.Join(w.mod, filepath.FromSlash(rel)) }

// ccrGo runs the go tool in the module directory with extra env, returning its
// combined output and exit code.
func (w *ccrWorld) ccrGo(env []string, args ...string) (string, int, error) {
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

func ccrLF(b []byte) string { return strings.ReplaceAll(string(b), "\r\n", "\n") }

// ccrReleaseFlags is GOFLAGS without any -tags entry, so a child go command sees
// the release build (no tags) and keeps the caller's other flags.
func ccrReleaseFlags() string {
	var keep []string
	for _, f := range strings.Fields(os.Getenv("GOFLAGS")) {
		if !strings.HasPrefix(f, "-tags") && !strings.HasPrefix(f, "--tags") {
			keep = append(keep, f)
		}
	}
	return "GOFLAGS=" + strings.Join(keep, " ")
}

// --- release catalogue lists the route -------------------------------------

func (w *ccrWorld) aTreeWithTheStageApplied() error {
	if _, err := os.Stat(w.path("internal/boot/builtin/routes.go")); err != nil {
		return fmt.Errorf("the stage's routes.go is missing: %w", err)
	}
	return nil
}

func (w *ccrWorld) theCatalogTestRunsAgainstTheGolden() error {
	raw, err := os.ReadFile(w.path("internal/boot/catalog/testdata/catalog.golden"))
	if err != nil {
		return err
	}
	w.golden = ccrLF(raw)
	c, err := builtin.Catalog()
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := c.Print(&out); err != nil {
		return err
	}
	w.printed = ccrLF(out.Bytes())
	// The committed DH-T-BOOT-3 test, in a child go test with no build tags.
	w.cmdOut, w.cmdCode, err = w.ccrGo([]string{ccrReleaseFlags()}, "test", "-run", "^TestCatalogListsComponentsByName$", "./internal/boot/catalog/")
	return err
}

func (w *ccrWorld) theGoldenHasOneRouteRow(name, testkit string) error {
	var n int
	for _, line := range strings.Split(w.golden, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		switch f[0] {
		case name:
			n++
		case testkit:
			return fmt.Errorf("catalog.golden has a %s row: %q", testkit, line)
		}
	}
	if n != 1 {
		return fmt.Errorf("catalog.golden has %d %s rows, want exactly 1:\n%s", n, name, w.golden)
	}
	return nil
}

func (w *ccrWorld) thePrintedCatalogueEqualsTheGolden() error {
	if strings.TrimRight(w.printed, "\n") != strings.TrimRight(w.golden, "\n") {
		return fmt.Errorf("the release catalogue printed:\n%s\nwant catalog.golden:\n%s", w.printed, w.golden)
	}
	return nil
}

func (w *ccrWorld) theCatalogueTestPasses() error {
	if w.cmdCode != 0 || !strings.Contains(w.cmdOut, "ok") {
		return fmt.Errorf("TestCatalogListsComponentsByName exit %d:\n%s", w.cmdCode, w.cmdOut)
	}
	if strings.Contains(w.cmdOut, "no tests to run") {
		return fmt.Errorf("TestCatalogListsComponentsByName did not run:\n%s", w.cmdOut)
	}
	return nil
}

// --- a release dsh answers a turn on the route -----------------------------

func (w *ccrWorld) theReleaseBinaries(tag string) error {
	if tag != "-tags e2e" {
		return fmt.Errorf("unexpected stand-in tags %q", tag)
	}
	ccrBuildOnce.Do(func() {
		ccrBuildErr = ccrTry(func(tb testing.TB) {
			ccrDsh = launcher.Build(tb, w.mod, dshbin.DshPackage)
			ccrStandin = launcher.Build(tb, w.mod, "./internal/testkit/claudestandin/cmd/claude-standin", "e2e")
		})
		if ccrBuildErr == nil {
			ccrBuildErr = dshbin.Verify(ccrDsh, nil)
		}
	})
	if ccrBuildErr != nil {
		return ccrBuildErr
	}
	if ccrDsh == "" || ccrStandin == "" {
		return errors.New("the release dsh or claude-standin was not built")
	}
	return nil
}

// selectionLayer expands the committed testdata/claude-code-select.yml with the
// stand-in, the fixture, the model and route, and writes it to a temp file.
func (w *ccrWorld) selectionLayer(route string) (string, error) {
	raw, err := os.ReadFile(w.path("internal/boot/builtin/testdata/claude-code-select.yml"))
	if err != nil {
		return "", err
	}
	fixture := w.path("internal/llm/provider/claudecode/testdata/text.jsonl")
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	text := strings.NewReplacer(`"{program}"`, q(ccrStandin), `"{fixture}"`, q(fixture), `"{model}"`, q(ccrModel)).Replace(string(raw))
	if !strings.Contains(text, "route: claude-code") {
		return "", errors.New("the committed selection layer does not merge route: claude-code")
	}
	if route != "claude-code" {
		text = strings.Replace(text, "route: claude-code", "route: "+q(route), 1)
	}
	if strings.Contains(text, `"{`) {
		return "", fmt.Errorf("the selection layer keeps a placeholder:\n%s", text)
	}
	p := filepath.Join(ccrT.TempDir(), "claude-code-select.yml")
	return p, os.WriteFile(p, []byte(text), 0o600)
}

func (w *ccrWorld) dshHeadlessRuns(route string) error {
	layer, err := w.selectionLayer(route)
	if err != nil {
		return err
	}
	if err := ccrTry(func(tb testing.TB) { w.root = temphome.New(tb).Root() }); err != nil {
		return err
	}
	w.record = ccrT.TempDir()
	env := []string{
		standin.RecordEnv + "=" + w.record,
		"DSH_HOME=" + w.root,
		"HOME=" + ccrT.TempDir(),
		"XDG_CONFIG_HOME=" + ccrT.TempDir(),
		"CLAUDE_CONFIG_DIR=" + ccrT.TempDir(),
		"COPILOT_HOME=" + ccrT.TempDir(),
		"ANTHROPIC_API_KEY=", "CLAUDE_CODE_OAUTH_TOKEN=", "DEEPSEEK_API_KEY=", "OPENAI_API_KEY=",
	}
	if terr := ccrTry(func(tb testing.TB) {
		w.host, err = launcher.Run(tb, ccrWithin, launcher.Program{
			Argv:      []string{ccrDsh, "--home", w.root, "--layer", layer, "headless", "--json", "say ready"},
			Dir:       ccrT.TempDir(),
			Env:       env,
			MaxOutput: 4 << 20,
		})
	}); terr != nil {
		return terr
	}
	if err != nil {
		return fmt.Errorf("%v\nstdout:\n%s\nstderr:\n%s", err, w.host.Stdout.String(), w.host.Stderr.String())
	}
	return nil
}

func (w *ccrWorld) outputs() string {
	return "stdout:\n" + w.host.Stdout.String() + "\nstderr:\n" + w.host.Stderr.String()
}

func (w *ccrWorld) theProcessExits0() error {
	if c := w.host.Process.ExitCode(); c != 0 {
		return fmt.Errorf("exit %d\n%s", c, w.outputs())
	}
	return nil
}

func (w *ccrWorld) theLastLineIsARunResult() error {
	lines := strings.Split(strings.TrimSpace(w.host.Stdout.String()), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &w.result); err != nil {
		return fmt.Errorf("the last stdout line is not JSON (%v):\n%s", err, w.outputs())
	}
	if w.result.Type != "run/result" || w.result.Session == "" {
		return fmt.Errorf("the last stdout line is %+v, want a run/result with a session:\n%s", w.result, w.outputs())
	}
	return nil
}

func (w *ccrWorld) stdoutCarries(text string) error {
	if !strings.Contains(w.host.Stdout.String(), text) {
		return fmt.Errorf("stdout lacks %q:\n%s", text, w.outputs())
	}
	return nil
}

func (w *ccrWorld) theStandinRecorded() error {
	if _, err := os.Stat(filepath.Join(w.record, "seen.json")); err != nil {
		return fmt.Errorf("the stand-in recorded no run: %w", err)
	}
	return nil
}

// exportSession reads the run's session back from <home>/dsh.db.
func (w *ccrWorld) exportSession() ([]struct{ Type, Data string }, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := sqlite.Open(ctx, home.New(w.root).DB())
	if err != nil {
		return nil, err
	}
	var log bytes.Buffer
	err = st.Export(ctx, &log, w.result.Session, sqlite.ExportOptions{})
	if cerr := st.Close(ctx); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	var evs []struct{ Type, Data string }
	for _, line := range strings.Split(strings.TrimSpace(log.String()), "\n") {
		var ev struct{ Type, Data string }
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return nil, fmt.Errorf("export line %q: %w", line, err)
		}
		evs = append(evs, ev)
	}
	return evs, nil
}

func (w *ccrWorld) theRequestHeaderNamesRoute(route string) error {
	evs, err := w.exportSession()
	if err != nil {
		return err
	}
	for _, ev := range evs {
		if ev.Type != "request/header" {
			continue
		}
		var d struct{ Route string }
		if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
			return err
		}
		if d.Route == route {
			return nil
		}
	}
	return fmt.Errorf("no request/header of session %s names route %s: %+v", w.result.Session, route, evs)
}

func (w *ccrWorld) theSessionSelectsRouteAndModel(route string) error {
	evs, err := w.exportSession()
	if err != nil {
		return err
	}
	for _, ev := range evs {
		if ev.Type != "model/selection" {
			continue
		}
		var d struct{ Selection struct{ Route, Model string } }
		if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
			return err
		}
		if d.Selection.Route == route && d.Selection.Model == ccrModel {
			return nil
		}
	}
	return fmt.Errorf("no model/selection of session %s names route %s with model %s: %+v", w.result.Session, route, ccrModel, evs)
}

// --- selection is the cli.headless route config ----------------------------

func (w *ccrWorld) theProcessExitsNonZero() error {
	if w.host.Process.ExitCode() == 0 {
		return fmt.Errorf("an unknown route exited 0\n%s", w.outputs())
	}
	return nil
}

func (w *ccrWorld) theOutputNamesTheRoute(route string) error {
	if !strings.Contains(w.host.Stdout.String()+w.host.Stderr.String(), route) {
		return fmt.Errorf("the refusal does not name %s\n%s", route, w.outputs())
	}
	return nil
}

func (w *ccrWorld) theStandinWasNeverStarted() error {
	entries, err := os.ReadDir(w.record)
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return fmt.Errorf("the stand-in started for an unknown route: %v", entries)
	}
	return nil
}

func (w *ccrWorld) parseRefusesTheFlag(words, flag string) error {
	_, err := headless.Parse(strings.Fields(words))
	if err == nil {
		return fmt.Errorf("Parse(%s) succeeded; headless grew a %s flag", words, flag)
	}
	if !output.IsUsage(err) || string(herr.Kind(err)) != "cli/usage" || !strings.Contains(err.Error(), flag) {
		return fmt.Errorf("Parse(%s) = %v (kind %q), want a cli/usage error naming %s", words, err, herr.Kind(err), flag)
	}
	return nil
}

// --- only claude-code runs unconfined --------------------------------------

var (
	ccrUnconfinedLiteral = regexp.MustCompile(`UnconfinedHelpers\s*:`)
	ccrUnconfinedAssign  = regexp.MustCompile(`\.UnconfinedHelpers\s*=[^=]`)
	ccrPolicyDir         = "internal/world/sandbox/policy/"
	ccrResolverCall      = regexp.MustCompile(`HelperResolver\(([^)]*)\)`)
)

func (w *ccrWorld) theReleaseCatalogue() error {
	c, err := builtin.Catalog()
	if err != nil {
		return err
	}
	if _, ok := c.Resolve(builtin.ClaudeCodeName); !ok {
		return fmt.Errorf("the release catalogue lacks %s", builtin.ClaudeCodeName)
	}
	return nil
}

// enumerate scans every source file of this module the release ./cmd/dsh (no
// tags) compiles in for a policy UnconfinedHelpers field and ops.HelperResolver
// calls, then reads the keys of the map the release item passes.
func (w *ccrWorld) enumerate() error {
	out, code, err := w.ccrGo([]string{ccrReleaseFlags()}, "list", "-buildvcs=false", "-deps", "-f", "{{.Module}}|{{.Dir}}|{{join .GoFiles \",\"}}", "./cmd/dsh")
	if err != nil || code != 0 {
		return fmt.Errorf("go list: %v (exit %d)\n%s", err, code, out)
	}
	var routesFile string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		mod, rest, _ := strings.Cut(sc.Text(), "|")
		dir, files, _ := strings.Cut(rest, "|")
		if !strings.HasPrefix(mod, dshbin.Module) || files == "" {
			continue
		}
		for _, f := range strings.Split(files, ",") {
			p := filepath.Join(dir, f)
			src, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			r, err := filepath.Rel(w.mod, p)
			if err != nil {
				return err
			}
			rel := filepath.ToSlash(r)
			// policy.New copies its own Config field; every other assignment counts.
			assigns := !strings.HasPrefix(rel, ccrPolicyDir) && ccrUnconfinedAssign.Match(src)
			if ccrUnconfinedLiteral.Match(src) || assigns {
				w.literals = append(w.literals, rel)
			}
			for _, m := range ccrResolverCall.FindAllSubmatch(src, -1) {
				w.calls = append(w.calls, rel+": "+string(m[1]))
			}
			if rel == "internal/boot/builtin/routes.go" {
				routesFile = p
			}
		}
	}
	slices.Sort(w.calls)
	if routesFile == "" {
		return errors.New("the release dsh does not compile in internal/boot/builtin/routes.go")
	}
	w.kinds, err = ccrMapKeys(routesFile, "unconfinedHelpers")
	if err != nil {
		return err
	}
	root := cordis.New()
	ccrT.Cleanup(root.Dispose)
	m := map[string]string{}
	for _, k := range w.kinds {
		m[k] = "the compiled-in reason"
	}
	w.resolver, err = ops.HelperResolver(root, m)
	return err
}

// ccrMapKeys evaluates the keys of the package-level map literal named name in
// file: a string literal or string(claudecode.RouteID).
func ccrMapKeys(file, name string) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		return nil, err
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			continue
		}
		for _, s := range g.Specs {
			vs := s.(*ast.ValueSpec)
			for i, id := range vs.Names {
				if id.Name != name || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.CompositeLit)
				if !ok {
					return nil, fmt.Errorf("%s is not a map literal", name)
				}
				var keys []string
				for _, el := range lit.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						return nil, fmt.Errorf("%s has a non key-value element", name)
					}
					k, err := ccrEvalKey(kv.Key)
					if err != nil {
						return nil, err
					}
					keys = append(keys, k)
				}
				slices.Sort(keys)
				return keys, nil
			}
		}
	}
	return nil, fmt.Errorf("%s declares no %s", file, name)
}

func ccrEvalKey(e ast.Expr) (string, error) {
	switch x := e.(type) {
	case *ast.BasicLit:
		return strconv.Unquote(x.Value)
	case *ast.CallExpr:
		if fn, ok := x.Fun.(*ast.Ident); ok && fn.Name == "string" && len(x.Args) == 1 {
			if sel, ok := x.Args[0].(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "claudecode" && sel.Sel.Name == "RouteID" {
					return string(claudecode.RouteID), nil
				}
			}
		}
	}
	return "", fmt.Errorf("an unconfinedHelpers key is not a constant this test can evaluate: %T", e)
}

func (w *ccrWorld) theOnlyLiteralFileIs(file string) error {
	if !slices.Equal(w.literals, []string{file}) {
		return fmt.Errorf("release files setting UnconfinedHelpers = %q, want [%s]", w.literals, file)
	}
	return nil
}

func (w *ccrWorld) theOnlyCallerIsTheItem() error {
	want := []string{
		"internal/boot/builtin/routes.go: ctx, unconfinedHelpers",
		"internal/world/fs/ops/helper.go: owner *cordis.Context, unconfined map[string]string",
	}
	if !slices.Equal(w.calls, want) {
		return fmt.Errorf("release HelperResolver uses = %q, want %q", w.calls, want)
	}
	return nil
}

func (w *ccrWorld) theKindsEqual(kind string) error {
	if !slices.Equal(w.kinds, []string{kind}) || string(claudecode.RouteID) != kind {
		return fmt.Errorf("compiled-in unconfined helper kinds = %q, want [%s]", w.kinds, kind)
	}
	return nil
}

func (w *ccrWorld) otherKindsAreRefused() error {
	ctx := context.Background()
	for _, kind := range []string{"mcp", "bash", "pwsh", "lsp", "copilot", "testkit-claude-code", "claude-code-x", "Claude-Code", ""} {
		_, err := w.resolver.ForHelper(ctx, sandbox.HelperRequest{Session: "s", Kind: kind, Unconfined: true})
		if herr.Kind(err) != sandbox.CodeUnavailable {
			return fmt.Errorf("kind %q unconfined: %v, want %s", kind, err, sandbox.CodeUnavailable)
		}
	}
	return nil
}

func (w *ccrWorld) theKindRunsUnconfined(kind string) error {
	p, err := w.resolver.ForHelper(context.Background(), sandbox.HelperRequest{Session: "s", Kind: kind, Unconfined: true})
	if err != nil {
		return fmt.Errorf("%s unconfined: %w", kind, err)
	}
	if p.Mode() != sandbox.DangerFullAccess {
		return fmt.Errorf("%s unconfined mode = %s, want %s", kind, p.Mode(), sandbox.DangerFullAccess)
	}
	return nil
}

// --- default profiles send nothing off the machine -------------------------

func ccrDefinitions() []profile.Definition {
	defs := profile.Definitions()
	for _, d := range profile.Builtins() {
		if !slices.ContainsFunc(defs, func(o profile.Definition) bool { return o.Name == d.Name }) {
			defs = append(defs, d)
		}
	}
	return defs
}

func (w *ccrWorld) theEmbeddedBundles() error {
	if len(profile.BundleNames()) == 0 || len(ccrDefinitions()) == 0 {
		return errors.New("no embedded bundles or profiles")
	}
	return nil
}

func (w *ccrWorld) everyProfileIsResolved() error {
	defs := ccrDefinitions()
	for _, want := range []string{profile.Core, profile.SDK, profile.SDKMinimal, profile.Headless} {
		if !slices.ContainsFunc(defs, func(d profile.Definition) bool { return d.Name == want }) {
			return fmt.Errorf("profile %s is not shipped", want)
		}
	}
	var err error
	w.mounted, err = profile.Mounted(defs)
	if err != nil {
		return err
	}
	if len(w.mounted) == 0 {
		return errors.New("the shipped profiles mount nothing")
	}
	return nil
}

func (w *ccrWorld) noneMounts(name string) error {
	if where, ok := w.mounted[name]; ok {
		return fmt.Errorf("%s is mounted by %v", name, where)
	}
	return nil
}

func (w *ccrWorld) noBundleNames(name string) error {
	bundles := profile.BundleNames()
	if !slices.Contains(bundles, "base") {
		return fmt.Errorf("bundles %v lack base", bundles)
	}
	for _, b := range bundles {
		layer, err := profile.Bundle(b)
		if err != nil {
			return err
		}
		tree, _, _ := loader.Compose([]loader.Layer{layer})
		raw, err := json.Marshal(tree)
		if err != nil {
			return err
		}
		if bytes.Contains(raw, []byte(strconv.Quote(name))) {
			return fmt.Errorf("bundle %s names %s:\n%s", b, name, raw)
		}
	}
	return nil
}

func (w *ccrWorld) optionalHasARow(name string) error {
	optional, err := profile.Optional()
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(optional, func(it profile.OptionalItem) bool { return it.Name == name }) {
		return fmt.Errorf("%s has no optional.yml row", name)
	}
	return nil
}

func (w *ccrWorld) coveragePasses() error {
	c, err := builtin.Catalog()
	if err != nil {
		return err
	}
	var names []string
	for _, it := range c.Items() {
		names = append(names, it.Name)
	}
	return profile.Coverage(names)
}

// --- claudecode tests unchanged in behaviour -------------------------------

func (w *ccrWorld) theTestsDriveTheStandin() error {
	src, err := os.ReadFile(w.path("internal/llm/provider/claudecode/standin_test.go"))
	if err != nil {
		return err
	}
	if !bytes.Contains(src, []byte(`"`+dshbin.Module+`/internal/testkit/claudestandin/standin"`)) || !bytes.Contains(src, []byte("standin.Main()")) {
		return errors.New("the claudecode tests do not drive testkit/claudestandin/standin")
	}
	return nil
}

func (w *ccrWorld) theFixturesMatchTheGolden(golden string) error {
	raw, err := os.ReadFile(filepath.FromSlash(golden))
	if err != nil {
		return err
	}
	want := map[string]string{}
	for _, line := range strings.Split(ccrLF(raw), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sum, name, ok := strings.Cut(line, "  ")
		if !ok {
			return fmt.Errorf("bad golden line %q", line)
		}
		want[name] = sum
	}
	dir := w.path("internal/llm/provider/claudecode/testdata")
	for _, name := range slices.Sorted(maps.Keys(want)) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("pre-stage fixture %s: %w", name, err)
		}
		h := sha256.Sum256([]byte(ccrLF(b)))
		if got := hex.EncodeToString(h[:]); got != want[name] {
			return fmt.Errorf("fixture %s changed: sha256 %s, want %s", name, got, want[name])
		}
	}
	return nil
}

func (w *ccrWorld) goTestRunsTheClaudecodeTests() error {
	var err error
	w.cmdOut, w.cmdCode, err = w.ccrGo([]string{"CGO_ENABLED=1"}, "test", "-race", "-shuffle=on", "-v", "./internal/llm/provider/claudecode/...")
	return err
}

func (w *ccrWorld) theRunExits0() error {
	if w.cmdCode != 0 {
		return fmt.Errorf("go test exit %d:\n%s", w.cmdCode, w.cmdOut)
	}
	return nil
}

func (w *ccrWorld) everyPreExistingTestPasses(table *godog.Table) error {
	for _, row := range table.Rows {
		name := strings.TrimSpace(row.Cells[0].Value)
		if !regexp.MustCompile(`(?m)^--- PASS: ` + regexp.QuoteMeta(name) + ` \(`).MatchString(w.cmdOut) {
			return fmt.Errorf("%s did not pass:\n%s", name, w.cmdOut)
		}
		if regexp.MustCompile(`(?m)--- (FAIL|SKIP): ` + regexp.QuoteMeta(name) + `\b`).MatchString(w.cmdOut) {
			return fmt.Errorf("%s failed or skipped:\n%s", name, w.cmdOut)
		}
	}
	return nil
}

func InitializeScenario_model_routes_and_replay_claude_code_release_route(ctx *godog.ScenarioContext) {
	w := &ccrWorld{}
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		mod, err := dshbin.ModuleDir()
		*w = ccrWorld{mod: mod}
		return c, err
	})

	ctx.Step(`^a tree with the claude-code release route stage applied$`, w.aTreeWithTheStageApplied)
	ctx.Step(`^TestCatalogListsComponentsByName runs against catalog\.golden with no build tags$`, w.theCatalogTestRunsAgainstTheGolden)
	ctx.Step(`^the golden contains exactly one "([^"]*)" row and no "([^"]*)" row$`, w.theGoldenHasOneRouteRow)
	ctx.Step(`^the release catalogue printed in-process equals the golden$`, w.thePrintedCatalogueEqualsTheGolden)
	ctx.Step(`^the catalogue test passes$`, w.theCatalogueTestPasses)

	ctx.Step(`^a dsh built with no tags and claude-standin built with "([^"]*)"$`, w.theReleaseBinaries)
	ctx.Step(`^dsh headless --json "say ready" runs with the selection layer for route "([^"]*)"$`, w.dshHeadlessRuns)
	ctx.Step(`^the process exits 0$`, w.theProcessExits0)
	ctx.Step(`^the last stdout line is a run/result with a session id$`, w.theLastLineIsARunResult)
	ctx.Step(`^stdout carries the fixture's assistant text "([^"]*)"$`, w.stdoutCarries)
	ctx.Step(`^the stand-in recorded the run$`, w.theStandinRecorded)
	ctx.Step(`^the session exported from the home's dsh\.db has a request header naming route "([^"]*)"$`, w.theRequestHeaderNamesRoute)
	ctx.Step(`^the exported session selects route "([^"]*)" with the layer's model$`, w.theSessionSelectsRouteAndModel)

	ctx.Step(`^the process exits non-zero$`, w.theProcessExitsNonZero)
	ctx.Step(`^the output names the unknown route "([^"]*)"$`, w.theOutputNamesTheRoute)
	ctx.Step(`^the stand-in was never started$`, w.theStandinWasNeverStarted)
	ctx.Step(`^headless\.Parse of "([^"]*)" returns a cli/usage error naming "([^"]*)"$`, w.parseRefusesTheFlag)

	ctx.Step(`^the release catalogue$`, w.theReleaseCatalogue)
	ctx.Step(`^the resolver-enumeration collects every compiled-in UnconfinedHelpers key of the release dsh$`, w.enumerate)
	ctx.Step(`^the only release file setting UnconfinedHelpers is "([^"]*)"$`, w.theOnlyLiteralFileIs)
	ctx.Step(`^the only release caller of ops\.HelperResolver is the llm\.claude-code item$`, w.theOnlyCallerIsTheItem)
	ctx.Step(`^the set of compiled-in unconfined helper kinds equals "([^"]*)"$`, w.theKindsEqual)
	ctx.Step(`^a release resolver refuses every other helper kind unconfined$`, w.otherKindsAreRefused)
	ctx.Step(`^a release resolver lets "([^"]*)" run unconfined with full access$`, w.theKindRunsUnconfined)

	ctx.Step(`^the embedded bundles and presets$`, w.theEmbeddedBundles)
	ctx.Step(`^every shipped profile and preset is resolved against the release catalogue$`, w.everyProfileIsResolved)
	ctx.Step(`^none mounts "([^"]*)"$`, w.noneMounts)
	ctx.Step(`^no shipped bundle names "([^"]*)"$`, w.noBundleNames)
	ctx.Step(`^optional\.yml has a row for "([^"]*)"$`, w.optionalHasARow)
	ctx.Step(`^profile\.Coverage passes for the release catalogue$`, w.coveragePasses)

	ctx.Step(`^the claudecode package tests now drive testkit/claudestandin$`, w.theTestsDriveTheStandin)
	ctx.Step(`^the claudecode fixtures match the pre-stage golden "([^"]*)"$`, w.theFixturesMatchTheGolden)
	ctx.Step(`^go test runs \./internal/llm/provider/claudecode/\.\.\. under race and shuffle$`, w.goTestRunsTheClaudecodeTests)
	ctx.Step(`^the run exits 0$`, w.theRunExits0)
	ctx.Step(`^every pre-existing claudecode test passes$`, w.everyPreExistingTestPasses)
}

func TestE2E_model_routes_and_replay_claude_code_release_route(t *testing.T) {
	ccrT = t
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_model_routes_and_replay_claude_code_release_route,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"model_routes_and_replay_claude_code_release_route.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("the claude-code release route scenarios failed")
	}
}

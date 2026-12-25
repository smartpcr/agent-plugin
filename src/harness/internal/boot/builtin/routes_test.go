package builtin

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/provider/claudecode"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/ops"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/browsercdp"
)

// unconfinedLiteral and helperResolverCall find, in a Go source, a
// policy.Config UnconfinedHelpers field set and a call of ops.HelperResolver.
var (
	unconfinedLiteral  = regexp.MustCompile(`UnconfinedHelpers\s*:`)
	helperResolverCall = regexp.MustCompile(`HelperResolver\(([^)]*)\)`)
)

// bootClaudeCode uses the llm.claude-code component with cfg on a tree that
// provides a runtime and an empty secret store, returning the runtime and the
// use's error.
func bootClaudeCode(t *testing.T, cfg ClaudeCodeConfig) (*llm.Runtime, error) {
	t.Helper()
	return bootClaudeCodeWith(t, secret.NewStore(), cfg)
}

// bootClaudeCodeWith is bootClaudeCode over store.
func bootClaudeCodeWith(t *testing.T, store *secret.Store, cfg ClaudeCodeConfig) (*llm.Runtime, error) {
	t.Helper()
	root := testkit.Tree(t)
	rt := llm.New()
	if _, err := llm.RuntimeKey.Provide(root, rt); err != nil {
		t.Fatal(err)
	}
	if _, err := secret.Key.Provide(root, store); err != nil {
		t.Fatal(err)
	}
	f, err := root.Use(claudeCode, cfg)
	if err == nil {
		err = f.Wait()
	}
	return rt, err
}

// llm.claude-code registers the claude-code route on the runtime, and refuses a
// relative program or temp directory, a negative cap and a secret name in env
// before registering anything.
func TestClaudeCodeItemRegistersTheRoute(t *testing.T) {
	abs, err := filepath.Abs("claude")
	if err != nil {
		t.Fatal(err)
	}
	rt, err := bootClaudeCode(t, ClaudeCodeConfig{Program: abs, Models: []string{"m"}, MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	if routes := rt.Routes(); !slices.Contains(routes, claudecode.RouteID) {
		t.Fatalf("routes = %v, want %s", routes, claudecode.RouteID)
	}
	for name, cfg := range map[string]ClaudeCodeConfig{
		"relative program": {Program: "claude"},
		"relative tempDir": {TempDir: "tmp"},
		"negative cap":     {MaxConcurrent: -1},
		"secret env":       {Env: map[string]string{"GH_TOKEN": "x"}},
	} {
		rt, err := bootClaudeCode(t, cfg)
		if err == nil || !strings.Contains(err.Error(), ClaudeCodeName) {
			t.Errorf("%s: %v, want a refusal naming %s", name, err, ClaudeCodeName)
		}
		if slices.Contains(rt.Routes(), claudecode.RouteID) {
			t.Errorf("%s: the route was registered", name)
		}
	}
}

// llm.claude-code refuses, in env, the variable of a reference the managed store
// holds even when configuration never names it and its name is not
// credential-shaped: the item names the stored references before checking env,
// so nothing is registered.
func TestClaudeCodeRefusesAStoredSecretNameInEnv(t *testing.T) {
	l := home.New(filepath.Join(t.TempDir(), "home"))
	if err := home.Ensure(l); err != nil {
		t.Fatal(err)
	}
	managed := file.New(l.Secrets(), file.Options{})
	ref := secret.MustParse("secret://deploy/host")
	if _, err := managed.Set(context.Background(), ref, secret.NewValue("v"), secret.AnyRevision); err != nil {
		t.Fatal(err)
	}
	// A fresh store over the seeded file: only NameStored can tell it DEPLOY_HOST.
	store := secret.NewStore(managed)
	name := ref.EnvName()
	if name != "DEPLOY_HOST" || secret.SecretShaped(name) || store.IsSecretName(name) {
		t.Fatalf("%s must be a stored-only secret name before boot", name)
	}
	rt, err := bootClaudeCodeWith(t, store, ClaudeCodeConfig{Env: map[string]string{name: "x"}})
	if err == nil || !strings.Contains(err.Error(), ClaudeCodeName) || !strings.Contains(err.Error(), name) {
		t.Fatalf("env %s: %v, want a refusal naming %s and %s", name, err, ClaudeCodeName, name)
	}
	if slices.Contains(rt.Routes(), claudecode.RouteID) {
		t.Fatal("the route was registered")
	}
	// An env name the store does not hold still boots over the same store.
	if _, err := bootClaudeCodeWith(t, store, ClaudeCodeConfig{Env: map[string]string{"DEPLOY_MODE": "x"}}); err != nil {
		t.Fatalf("env DEPLOY_MODE: %v", err)
	}
}

// llm.claude-code's env is set in name order, and a secret name -- here
// credential-shaped -- is refused, so configuration never hands the client a
// secret; a model of claudecode.Models keeps its efforts.
func TestClaudeCodeEnvAndModels(t *testing.T) {
	store := secret.NewStore()
	env, err := claudeCodeEnv(map[string]string{"STANDIN_FIXTURE": "/f", "A_MODE": "x"}, store)
	if err != nil || !slices.Equal(env, []string{"A_MODE=x", "STANDIN_FIXTURE=/f"}) {
		t.Fatalf("env = %q, %v", env, err)
	}
	if _, err := claudeCodeEnv(map[string]string{"ANTHROPIC_API_KEY": "k"}, store); err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Fatalf("a secret name in env: %v, want a refusal naming it", err)
	}
	if claudeCodeModels(nil) != nil {
		t.Fatal("no models is not the route default")
	}
	known := claudecode.Models[0]
	got := claudeCodeModels([]string{known.Name, "other"})
	if len(got) != 2 || !reflect.DeepEqual(got[0], known) || got[1].Name != "other" {
		t.Fatalf("models = %+v", got)
	}
}

// TestReleaseUnconfinedHelpersAreClaudeCodeOnly (INV-G2): across every package
// the release dsh (./cmd/dsh, no build tags) compiles in, the only resolver given
// unconfined helper kinds is ops.HelperResolver, its only callers are this
// package's llm.claude-code item, whose kinds are exactly {claude-code}, and
// x.browser.cdp (DH-ADR-XCUA-2), which passes a resolver of its own its one kind
// {browser-cdp}. Each resolver refuses any other kind unconfined, the other's
// included.
func TestReleaseUnconfinedHelpersAreClaudeCodeOnly(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go toolchain on PATH")
	}
	cmd := exec.Command("go", "list", "-deps", "-f", "{{.Module}}|{{.Dir}}|{{join .GoFiles \",\"}}", "./cmd/dsh")
	cmd.Dir = filepath.Join("..", "..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	var literals, calls []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		mod, rest, _ := strings.Cut(line, "|")
		dir, files, _ := strings.Cut(rest, "|")
		if !strings.HasPrefix(mod, "github.com/smartpcr/agent-plugin/src/harness") || files == "" {
			continue
		}
		for _, f := range strings.Split(files, ",") {
			p := filepath.Join(dir, f)
			src, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			rel := filepath.ToSlash(p[strings.Index(filepath.ToSlash(p), "/internal/")+1:])
			if unconfinedLiteral.Match(src) {
				literals = append(literals, rel)
			}
			for _, m := range helperResolverCall.FindAllSubmatch(src, -1) {
				calls = append(calls, rel+": "+string(m[1]))
			}
		}
	}
	if want := []string{"internal/world/fs/ops/helper.go"}; !slices.Equal(literals, want) {
		t.Errorf("release files setting UnconfinedHelpers = %q, want %q", literals, want)
	}
	slices.Sort(calls)
	if want := []string{
		"internal/boot/builtin/routes.go: ctx, unconfinedHelpers",
		"internal/world/fs/ops/helper.go: owner *cordis.Context, unconfined map[string]string",
		"internal/x/browsercdp/component.go: ctx, unconfinedHelpers",
	}; !slices.Equal(calls, want) {
		t.Errorf("release HelperResolver uses = %q, want %q", calls, want)
	}
	if kinds := slices.Sorted(maps.Keys(unconfinedHelpers)); !slices.Equal(kinds, []string{string(claudecode.RouteID)}) || claudecode.RouteID != "claude-code" {
		t.Errorf("compiled-in unconfined helper kinds = %q, want [claude-code]", kinds)
	}

	root := cordis.New()
	t.Cleanup(root.Dispose)
	ctx := context.Background()
	claude, err := ops.HelperResolver(root, unconfinedHelpers)
	if err != nil {
		t.Fatal(err)
	}
	cdp, err := browsercdp.Resolver(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		r    sandbox.Resolver
		own  string
	}{{"claude-code", claude, string(claudecode.RouteID)}, {"browser-cdp", cdp, browsercdp.HelperKind}} {
		for _, kind := range []string{"mcp", "lsp", "", string(claudecode.RouteID), browsercdp.HelperKind} {
			p, err := c.r.ForHelper(ctx, sandbox.HelperRequest{Session: "s", Kind: kind, Unconfined: true})
			switch {
			case kind == c.own && (err != nil || p.Mode() != sandbox.DangerFullAccess):
				t.Errorf("%s unconfined through its own resolver: %s, %v", kind, p.Mode(), err)
			case kind != c.own && herr.Kind(err) != sandbox.CodeUnavailable:
				t.Errorf("%q unconfined through %s's resolver: %v, want %s", kind, c.name, err, sandbox.CodeUnavailable)
			}
		}
	}
	// The browser's launch is reported unconfined, by name.
	plan, err := browsercdp.Planner(cdp)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Confinement().State != sandbox.StateUnconfined || !strings.Contains(plan.Reason(), browsercdp.HelperKind) {
		t.Errorf("the browser's launch reports %v, reason %q", plan.Confinement(), plan.Reason())
	}
}

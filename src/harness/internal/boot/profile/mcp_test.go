package profile

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/loader"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/builtin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// DH-ADR-CONNECT-2 through a shipped tree: a server configured on the web
// profile's mcp.fleet entry is prepared by the local sandbox seam that base
// mounts (operator decision mcp-sandbox-seam-in-base). Where a backend passed its probe the
// server connects confined; where none did (Windows has no backend) the start is
// refused with sandbox/unavailable and the server never runs unconfined.
func TestWebProfileConfinesConfiguredMCPServers(t *testing.T) {
	bin := buildStubMCP(t) // built first, so its directory outlives the server
	cat, err := builtin.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	def, err := Lookup(Web)
	if err != nil {
		t.Fatal(err)
	}
	layers, err := BundleLayers(def)
	if err != nil {
		t.Fatal(err)
	}
	tree, _, err := Compose(def, layers)
	if err != nil && herr.Kind(err) != ReasonMissingRequired {
		t.Fatalf("web: %v", err)
	}
	entries := map[string]loader.EntryOptions{}
	walkEntries(tree, nil, func(e loader.EntryOptions, _ []loader.EntryOptions) { entries[e.ID] = e })
	e, ok := entries["mcp.fleet"]
	if !ok {
		t.Fatal("web mounts no mcp.fleet")
	}
	if _, ok := entries["sandbox.local"]; !ok {
		t.Fatal("web mounts no sandbox.local: a configured server has no seam to confine it")
	}
	if e.Config, err = json.Marshal(map[string]any{"servers": map[string]any{"stub": map[string]any{"command": []string{bin}}}}); err != nil {
		t.Fatal(err)
	}

	root, ldr := loaderTree(t, cat)
	// The fleet looks the resolver and seam up rather than injecting them, so its
	// injected providers are joined by the tree's own sandbox entries.
	var deps []loader.EntryOptions
	for _, x := range []loader.EntryOptions{e, entries["sandbox.policy"], entries["sandbox.local"]} {
		for _, d := range append(providers(cat, x, entries), x) {
			if d.ID != e.ID && !slices.ContainsFunc(deps, func(have loader.EntryOptions) bool { return have.ID == d.ID }) {
				deps = append(deps, d)
			}
		}
	}
	if err := ldr.Apply(append(deps, e)); err != nil {
		t.Fatalf("mcp.fleet does not load over the web tree: %v", err)
	}
	ldr.WaitAll()
	var seam sandbox.Service
	for deadline := time.Now().Add(20 * time.Second); seam == nil; time.Sleep(20 * time.Millisecond) {
		seam, _ = sandbox.ServiceKey.Lookup(root)
		if seam == nil && time.Now().After(deadline) {
			t.Fatal("the tree's sandbox.local provided no sandbox seam")
		}
	}
	svc, err := tools.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	echo := func() bool {
		return slices.ContainsFunc(svc.Catalogue(), func(c tools.Entry) bool { return c.Name == "mcp__stub__echo" })
	}
	if slices.ContainsFunc(seam.Describe(context.Background()), func(s sandbox.Status) bool { return s.Available }) {
		for deadline := time.Now().Add(20 * time.Second); !echo(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("a backend passed its probe, but the confined server never connected")
			}
		}
		return
	}
	r, err := sandbox.ResolverKey.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	p, err := r.ForHelper(context.Background(), sandbox.HelperRequest{Kind: "mcp"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := seam.Prepare(context.Background(), p, []string{bin}); herr.Kind(err) != sandbox.CodeUnavailable {
		t.Fatalf("the seam with no backend prepared %v; want %s", err, sandbox.CodeUnavailable)
	}
	time.Sleep(2 * time.Second)
	if echo() {
		t.Fatal("no backend passed its probe, yet the server started: it ran unconfined")
	}
}

// buildStubMCP compiles testkit/stubmcp's program. The stubmcp and launcher
// helpers reach this package through testkit/temphome, so the build is repeated
// here over the same sanctioned spawner.
func buildStubMCP(t *testing.T) string {
	t.Helper()
	const pkg = "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp/cmd/stub-mcp"
	env := subprocess.Env(os.Environ())
	gobin, err := subprocess.Lookup("go", env)
	if err != nil {
		t.Fatalf("no go toolchain: %v", err)
	}
	out := filepath.Join(t.TempDir(), "stub-mcp")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	var output testkit.Buffer
	p, err := subprocess.Start(t.Context(), subprocess.Spec{Argv: []string{gobin, "build", "-o", out, pkg}, Dir: ".", Env: env, Stdout: &output, Stderr: &output, Grace: time.Second, Launch: sandbox.Trusted("profile test: go build of the MCP stub")})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Wait(); err != nil || p.ExitCode() != 0 {
		t.Fatalf("go build %s: %v (exit %d)\n%s", pkg, err, p.ExitCode(), output.String())
	}
	return out
}

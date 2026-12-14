package browsermcp

import (
	"context"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir/workdirtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubmcp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
)

// capture is the browser service, keeping the provider registered with it.
type capture struct {
	browser.Service
	p browser.Provider
}

func (c *capture) Register(p browser.Provider) (func(), error) {
	c.p = p
	return c.Service.Register(p)
}

// Mounted, the component starts each server without the variables the secret
// store names, though no credential pattern matches them; a plain variable
// still reaches it. The stub lists a tool env_NAME for each variable it got.
func TestComponentWithholdsNamedSecrets(t *testing.T) {
	const ref, named, plain = "secret://browsermcp/test-pat", "BROWSERMCP_TEST_PAT", "BROWSERMCP_TEST_PLAIN"
	t.Setenv(named, "ghp-dummy-never-leaks")
	t.Setenv(plain, "1")
	bin := stubmcp.Build(t)
	seam, err := browser.New(browser.Options{})
	if err != nil {
		t.Fatal(err)
	}
	svc := &capture{Service: seam}
	store := secret.NewStore()
	store.Name(secret.MustParse(ref))
	dirs := workdirtest.New()
	dir := t.TempDir()
	dirs.Set("s1", dir, dir)

	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	for _, provide := range []func() error{
		func() error { _, err := browser.Key.Provide(root, svc); return err },
		func() error { _, err := egress.Key.Provide(root, egress.New(egress.Config{})); return err },
		func() error { _, err := sharing.Key.Provide(root, sharing.New(sharing.Config{}, nil)); return err },
		func() error {
			g, err := sharing.Key.Get(root)
			if err != nil {
				return err
			}
			_, err = sharing.ConfiguredKey.Provide(root, g)
			return err
		},
		func() error { _, err := workdir.Key.Provide(root, workdir.Lookup(dirs)); return err },
		func() error { _, err := secret.Key.Provide(root, store); return err },
	} {
		if err := provide(); err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(Component, Config{Recipe: "playwright", Command: bin, Args: []string{"-env-tools", named + "," + plain}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	p, ok := svc.p.(*Provider)
	if !ok {
		t.Fatalf("the component registered %T, want *Provider", svc.p)
	}
	b, err := p.Open(t.Context(), browser.OpenRequest{Session: agent.Ref{Session: "s1", Incarnation: 1}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close(context.Background()) })
	var got []string
	for _, tl := range p.fleet.Tools(b.(*session).name) {
		got = append(got, tl.Name)
	}
	if slices.Contains(got, "env_"+named) || !slices.Contains(got, "env_"+plain) {
		t.Fatalf("server lists %v, want env_%s and not env_%s, which the store names", got, plain, named)
	}
}

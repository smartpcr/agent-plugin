// Package forgetest mounts the x/forge registry over a temp home database, for
// the tests of its providers and consumers.
package forgetest

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/forge"
)

// Proxy is the proxy the mounted egress service resolved.
const Proxy = "http://proxy.example:3128"

// Mount returns the registry, with provider loaded under cfg and a secret store
// that knows the names of secrets.
func Mount(t *testing.T, provider *cordis.Component, cfg any, secrets ...secret.Ref) forge.Service {
	t.Helper()
	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "dsh.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	root := testkit.Tree(t)
	eg, _, err := egress.Resolve(func(name string) (string, bool) { return Proxy, name == "HTTPS_PROXY" }, egress.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := egress.Key.Provide(root, eg); err != nil {
		t.Fatal(err)
	}
	store := secret.NewStore()
	store.Name(secrets...)
	if _, err := secret.Key.Provide(root, store); err != nil {
		t.Fatal(err)
	}
	if _, err := kv.DBKey.Provide(root, kv.DB(db)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		component *cordis.Component
		cfg       any
	}{{forge.Component, forge.Config{}}, {provider, cfg}} {
		f, err := root.Use(c.component, c.cfg)
		if err == nil {
			err = f.Wait()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := forge.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

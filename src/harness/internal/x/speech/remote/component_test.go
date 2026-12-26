package remote_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/sharing"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/speechstub"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/egress"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/core"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/remote"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/speech/wave"
)

// deps is a tree with the registry, egress and a gate that permits speech audio
// to origin, and with store when it is set.
func deps(t *testing.T, origin string, store *secret.Store) (*cordis.Context, *core.Registry) {
	t.Helper()
	reg, err := core.New(core.Config{DefaultProvider: remote.DefaultID}, nil)
	if err != nil {
		t.Fatal(err)
	}
	root := testkit.Tree(t)
	f, err := root.Apply("deps", func(ctx *cordis.Context) error {
		if _, err := speech.Key.Provide(ctx, speech.Service(reg)); err != nil {
			return err
		}
		if _, err := egress.Key.Provide(ctx, egress.New(egress.Config{})); err != nil {
			return err
		}
		if store != nil {
			if _, err := secret.Key.Provide(ctx, store); err != nil {
				return err
			}
		}
		_, err := sharing.Key.Provide(ctx, sharing.New(shared(origin, true), nil))
		return err
	})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	return root, reg
}

// Mounted, the credential is a reference the secret store resolves at each call:
// a value changed in the store is the one the next request carries, and a removed
// entry takes its provider out of the registry.
func TestMountedCredentialIsResolvedAtEachCall(t *testing.T) {
	ep := speechstub.NewEndpoint(t)
	dir := filepath.Join(t.TempDir(), "secrets")
	store := secret.NewStore(file.New(dir, file.Options{Keys: keychain.Key(keychain.NewMemory(), dir)}))
	ref := secret.MustParse("secret://speech/token")
	root, reg := deps(t, ep.Origin(), store)
	f, err := root.Use(remote.Component, remote.Config{URL: ep.URL(), Credential: ref.String()})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	send := func() error {
		_, err := reg.Transcribe(t.Context(), speech.Request{WAV: wave.Silence(time.Second)})
		return err
	}
	if err := send(); !herr.Has(err, speech.ReasonUnavailable) || len(ep.Requests()) != 0 {
		t.Fatalf("a credential the store does not hold: %v after %d requests", err, len(ep.Requests()))
	}
	rev := ""
	for i, token := range []string{"first-token", "second-token"} {
		if rev, err = store.Set(t.Context(), ref, secret.NewValue(token), rev); err != nil {
			t.Fatal(err)
		}
		if err := send(); err != nil {
			t.Fatal(err)
		}
		if got := ep.Requests()[i].Authorization; got != "Bearer "+token {
			t.Errorf("request %d carries %q, want the value the store holds now", i, got)
		}
	}
	f.Dispose()
	if err := send(); !herr.Has(err, speech.ReasonUnknownProvider) {
		t.Fatalf("after the entry is removed: %v", err)
	}
}

// A configured credential with no secret store mounted leaves the provider
// unavailable, and nothing is sent without it; a malformed reference or a refused
// address stops the entry.
func TestMountedWithoutItsCredentialSendsNothing(t *testing.T) {
	ep := speechstub.NewEndpoint(t)
	root, reg := deps(t, ep.Origin(), nil)
	for name, cfg := range map[string]remote.Config{
		"malformed reference": {URL: ep.URL(), Credential: "../token"},
		"refused address":     {URL: "http://speech.example"},
	} {
		if f, err := root.Use(remote.Component, cfg); err == nil && f.Wait() == nil {
			t.Errorf("%s: the entry mounted", name)
		}
	}
	if n := len(reg.Catalog().Providers); n != 0 {
		t.Fatalf("a refused entry registered %d providers", n)
	}
	f, err := root.Use(remote.Component, remote.Config{URL: ep.URL(), Credential: "secret://speech/token"})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	if reg.Catalog().Usable() {
		t.Error("the provider is usable without its credential")
	}
	if _, err := reg.Transcribe(t.Context(), speech.Request{WAV: wave.Silence(time.Second)}); !herr.Has(err, speech.ReasonUnavailable) || len(ep.Requests()) != 0 {
		t.Fatalf("without its credential: %v after %d requests", err, len(ep.Requests()))
	}
}

// Unloading the entry cancels the request in flight.
func TestUnloadEndsTheRequestInFlight(t *testing.T) {
	origin, arrived := silent(t)
	root, reg := deps(t, origin, nil)
	f, err := root.Use(remote.Component, remote.Config{URL: origin, Timeout: 20 * time.Second})
	if err != nil || f.Wait() != nil {
		t.Fatal(err, f.Wait())
	}
	done, finished := make(chan error, 1), make(chan struct{})
	t.Cleanup(func() { <-finished }) // the test's context, done by then, ends the call
	go func() {
		defer close(finished)
		_, err := reg.Transcribe(t.Context(), speech.Request{WAV: wave.Silence(time.Second)})
		done <- err
	}()
	select {
	case <-arrived:
	case err := <-done:
		t.Fatalf("the call ended before the unload: %v", err)
	}
	f.Dispose()
	if err := <-done; outer(err) != speech.ReasonUnavailable {
		t.Errorf("a call cut by the unload: %v, want speech/unavailable", err)
	}
}

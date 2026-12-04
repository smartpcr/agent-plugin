package file_test

import (
	"context"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/file"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// mountSecrets mounts human.secrets (file backend) on a fresh home, with launch
// as boot's launch environment snapshot when it is not nil.
func mountSecrets(t *testing.T, launch map[string]string) (*secret.Store, home.Layout) {
	t.Helper()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	layout := home.New(t.TempDir())
	if err := home.Ensure(layout); err != nil {
		t.Fatal(err)
	}
	if _, err := home.Key.Provide(root, layout); err != nil {
		t.Fatal(err)
	}
	if launch != nil {
		look := secret.Lookup(func(n string) (string, bool) { v, ok := launch[n]; return v, ok })
		if _, err := secret.LaunchKey.Provide(root, look); err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(file.Component, file.Config{Backend: file.BackendFile})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	s, err := secret.Key.Get(root)
	if err != nil {
		t.Fatal(err)
	}
	return s, layout
}

// A reference the managed store lacks resolves from the launch environment
// (interaction-credentials.md DH-ADR-HUMAN-7: store, then launch environment).
func TestComponentResolvesAnEnvOnlyReferenceFromTheLaunchSnapshot(t *testing.T) {
	ref, err := secret.Parse("secret://scenario/extkey")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := mountSecrets(t, map[string]string{ref.EnvName(): "from-launch"})
	v, origin, err := s.Resolve(context.Background(), ref)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if origin != "env" || v.Reveal() != "from-launch" {
		t.Errorf("Resolve = (%q from %q), want from-launch from env", v.Reveal(), origin)
	}
}

// The managed store outranks the launch environment.
func TestComponentPrefersTheManagedStoreOverTheLaunchSnapshot(t *testing.T) {
	ref, err := secret.Parse("secret://scenario/extkey")
	if err != nil {
		t.Fatal(err)
	}
	s, layout := mountSecrets(t, map[string]string{ref.EnvName(): "from-launch"})
	managed := file.New(layout.Secrets(), file.Options{})
	if _, err := managed.Set(context.Background(), ref, secret.NewValue("from-store"), ""); err != nil {
		t.Fatalf("Set: %v", err)
	}
	v, origin, err := s.Resolve(context.Background(), ref)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if origin != file.Origin || v.Reveal() != "from-store" {
		t.Errorf("Resolve = (%q from %q), want from-store from %s", v.Reveal(), origin, file.Origin)
	}
}

// Without boot's snapshot the store resolves only what it holds.
func TestComponentWithoutALaunchSnapshotReadsOnlyTheStore(t *testing.T) {
	ref, err := secret.Parse("secret://scenario/extkey")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(ref.EnvName(), "process-only")
	s, _ := mountSecrets(t, nil)
	if v, origin, err := s.Resolve(context.Background(), ref); err == nil {
		t.Errorf("Resolve = (%q from %q), want an error: no source holds it", v.Reveal(), origin)
	}
}

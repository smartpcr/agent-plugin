//go:build !dsh_testupdatekey

package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// Scenario: Untagged build refuses the test key (P-15). This file builds only without
// dsh_testupdatekey, like release.yml's harness-gate: a test-key release signed with the
// committed test key exits 1 naming publish/test-key-untagged, never calls the
// update-metadata step, and leaves none of the four files in the release directory.
func TestPublishUntaggedRefusesTestKey(t *testing.T) {
	testKey, err := os.ReadFile(filepath.Join("publish", "testdata", "updatekey", "test.key"))
	if err != nil {
		t.Fatal(err)
	}
	dist, err := filepath.Abs(filepath.Join("publish", "testdata", "candidate"))
	if err != nil {
		t.Fatal(err)
	}
	saved := publishUpdateMetadata
	t.Cleanup(func() { publishUpdateMetadata = saved })
	calls := 0
	publishUpdateMetadata = func(u publish.UpdateMetadata) func(context.Context, string, *publish.Candidate) ([]publish.Asset, error) {
		return func(ctx context.Context, d string, c *publish.Candidate) ([]publish.Asset, error) {
			calls++
			return u.Write(ctx, d, c)
		}
	}
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	t.Setenv(publish.UpdateKeyEnv, string(testKey))

	release := t.TempDir()
	out, evidence := filepath.Join(release, "out"), filepath.Join(release, "evidence")
	var stdout, stderr strings.Builder
	code := run(t.Context(), []string{"publish", "--root", t.TempDir(), "--version", "1.2.3", "--commit", strings.Repeat("a", 40),
		"--dist", dist, "--out", out, "--evidence", evidence, "--release-kind", "test-key", "--channel", "stable"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stdout.String(), publish.CodeTestKeyUntagged) {
		t.Fatalf("exit %d, want 1 naming %s:\n%s%s", code, publish.CodeTestKeyUntagged, stdout.String(), stderr.String())
	}
	if calls != 0 {
		t.Errorf("the update-metadata step was called %d times", calls)
	}
	if err := filepath.WalkDir(release, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != release {
			if slices.Contains(publish.UpdateMetadataFiles, d.Name()) {
				t.Errorf("wrote update metadata %s", p)
			} else {
				t.Errorf("wrote %s before refusing", p)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("inspect release directory %s: %v", release, err)
	}
}

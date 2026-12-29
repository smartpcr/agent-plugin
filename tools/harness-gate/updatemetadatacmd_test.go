package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// "harness-gate update-metadata" writes a test-key feed and its two refused copies in a
// dsh_testupdatekey build only; any other build refuses the test key, and no key fails
// closed, both before anything is written.
func TestUpdateMetadataCommand(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("publish", "testdata", "updatekey", "test.key"))
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(key string, args ...string) (int, string) {
		t.Setenv(publish.UpdateKeyEnv, key)
		var out bytes.Buffer
		code := run(t.Context(), append([]string{"update-metadata"}, args...), &out, &out)
		return code, out.String()
	}
	if code, out := invoke(string(raw), "--version", "1.2.4"); code != 2 || !strings.Contains(out, "--dir are required") {
		t.Errorf("without --dir: exit %d %s", code, out)
	}
	root := t.TempDir()
	dir, tampered, foreign := filepath.Join(root, "good"), filepath.Join(root, "tampered"), filepath.Join(root, "foreign")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	archive := publish.CandidateArchive("1.2.4", "linux/amd64")
	if err := os.WriteFile(filepath.Join(dir, archive), []byte("archive"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"--version", "1.2.4", "--dir", dir, "--tampered", tampered, "--foreign", foreign}
	if code, out := invoke("", args...); code != 1 || !strings.Contains(out, publish.CodeUpdateKeyMissing) {
		t.Errorf("without a key: exit %d %s", code, out)
	}
	code, out := invoke(string(raw), args...)
	if !publish.TestUpdateKeyBuild {
		if code != 1 || !strings.Contains(out, publish.CodeTestKeyUntagged) {
			t.Errorf("an untagged build: exit %d %s", code, out)
		}
		if _, err := os.Stat(tampered); err == nil {
			t.Error("a refused run wrote the tampered copy")
		}
		return
	}
	if code != 0 || !strings.Contains(out, archive) {
		t.Fatalf("exit %d %s", code, out)
	}
	for _, d := range []string{dir, tampered, foreign} {
		for _, f := range append([]string{archive}, publish.UpdateMetadataFiles...) {
			if _, err := os.Stat(filepath.Join(d, f)); err != nil {
				t.Error(err)
			}
		}
	}
}

package pysuite

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// fingerprintFile is the harness module's tracked copy of the package fingerprint
// (see inputs_test.go there): the installed-wheel test in that module cannot see
// edits to this tree through Go's test cache, so it keys on this file instead.
var fingerprintFile = filepath.Join("..", "..", "harness", "internal", "release", "pywheel", "testdata", "pysdk-sources.sha256")

// fingerprint renders "<sha256>  <slash path>" per file of dir, sorted, caches and
// bundles left out; the same format as the harness side computes.
func fingerprint(dir string) (string, error) {
	var lines []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (d.Name() == "__pycache__" || d.Name() == "_bin"):
			return filepath.SkipDir
		case d.IsDir():
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		lines = append(lines, fmt.Sprintf("%x  %s", sha256.Sum256(b), filepath.ToSlash(rel)))
		return nil
	})
	sort.Strings(lines)
	return strings.Join(lines, "\n") + "\n", err
}

// Given an edit to the Python package, when this module's tests run (Go's cache
// reruns them because they read the package), then the harness module's copy of
// the fingerprint must match, so its installed-wheel test reruns too.
// DSH_UPDATE_PYSDK_FINGERPRINT=1 rewrites the copy.
func TestPackageFingerprintIsCurrent(t *testing.T) {
	got, err := fingerprint("dsh_sdk")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DSH_UPDATE_PYSDK_FINGERPRINT") == "1" {
		if err := os.WriteFile(fingerprintFile, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(fingerprintFile)
	if err != nil {
		t.Fatalf("%v (write it with DSH_UPDATE_PYSDK_FINGERPRINT=1)", err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != got {
		t.Fatalf("%s is stale against dsh_sdk; rewrite it with DSH_UPDATE_PYSDK_FINGERPRINT=1 go -C src/sdk test ./python/", fingerprintFile)
	}
}

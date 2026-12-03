package pywheel

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// fingerprintFile lists the SHA-256 of every file of the Python package. Go's test
// cache keys a result only on files inside this module, and the package lives in
// the src/sdk module, so this tracked copy stands in for it: the src/sdk suite
// fails while it is stale, and rewriting it invalidates the install test here.
var fingerprintFile = filepath.Join("testdata", "pysdk-sources.sha256")

// sourcesFingerprint renders the fingerprint of the package tree at dir: one
// "<sha256>  <slash path>" line per file, sorted, caches and bundles left out.
func sourcesFingerprint(dir string) (string, error) {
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

// trackInputs makes the install test's cached result depend on what it installs:
// the Python package (through the fingerprint) and every Go and embedded file the
// dsh binary is built from (read here, so the cache records them).
func trackInputs(t *testing.T) {
	t.Helper()
	want, err := os.ReadFile(fingerprintFile)
	if err != nil {
		t.Fatal(err)
	}
	got, err := sourcesFingerprint(sourcesDir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != got {
		t.Fatalf("%s is stale against %s; rewrite it with DSH_UPDATE_PYSDK_FINGERPRINT=1 go -C src/sdk test ./python/", fingerprintFile, sourcesDir)
	}
	cmd := exec.Command("go", "list", "-deps", "-f",
		`{{if not .Standard}}{{range .GoFiles}}{{$.Dir}}/{{.}}{{"\n"}}{{end}}{{range .EmbedFiles}}{{$.Dir}}/{{.}}{{"\n"}}{{end}}{{end}}`, "./cmd/dsh")
	cmd.Dir = moduleRoot
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/dsh: %v", err)
	}
	files := append(strings.Fields(string(out)), filepath.Join(moduleRoot, "go.mod"), filepath.Join(moduleRoot, "go.sum"))
	for _, f := range files {
		if _, err := os.ReadFile(f); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

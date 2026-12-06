package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/protoschema"
)

// repoRoot is the repository root, relative to this package.
var repoRoot = filepath.Join("..", "..", "..", "..", "..", "..", "..")

// genref run on a root holding only the committed schema file writes the
// reference page, the TypeScript client, the Python wire module and its golden,
// each equal to its committed copy; it refuses a missing root argument, extra
// arguments and a root without the schema file.
func TestRunWritesTheCommittedFiles(t *testing.T) {
	schema, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(protoschema.SchemaFile)))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	in := filepath.Join(root, filepath.FromSlash(protoschema.SchemaFile))
	if err := os.MkdirAll(filepath.Dir(in), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(in, schema, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{root}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{protoschema.ReferenceFile, protoschema.TypeScriptFile, protoschema.PythonFile, protoschema.PythonGolden} {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil {
			t.Fatalf("%s was not written: %v", name, err)
		}
		want, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from its committed copy (run %s)", name, protoschema.Regenerate)
		}
	}

	for _, args := range [][]string{nil, {root, "extra"}} {
		if err := run(args); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("run(%q) = %v, want the usage error", args, err)
		}
	}
	if err := run([]string{t.TempDir()}); !os.IsNotExist(err) {
		t.Errorf("run on a root without the schema file = %v, want a not-exist error", err)
	}
}

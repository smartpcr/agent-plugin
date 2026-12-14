package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/protoschema"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/tsgen"
)

// repoRoot is the repository root, relative to this package.
var repoRoot = filepath.Join("..", "..", "..", "..", "..", "..", "..")

// tsgen run on a root holding only the committed schema file writes the generated
// client files into the client directory; it refuses a missing root argument,
// extra arguments and a root without the schema file.
func TestRunWritesTheClient(t *testing.T) {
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
	f, err := protoschema.Load(schema)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range tsgen.Generate(f) {
		got, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(tsgen.Dir), name))
		if err != nil || string(got) != string(want) {
			t.Errorf("%s was not written as rendered: %v", name, err)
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

// main returns once run succeeds, and panics when run fails, so go generate
// reports a failed directive.
func TestMainPanicsOnlyWhenRunFails(t *testing.T) {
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
	args := os.Args
	t.Cleanup(func() { os.Args = args })

	os.Args = []string{"tsgen", root}
	if p := callMain(); p != nil {
		t.Fatalf("main on a valid root panicked: %v", p)
	}
	os.Args = []string{"tsgen"}
	if p := callMain(); p != "tsgen failed" {
		t.Fatalf("main without a root: panic %v, want \"tsgen failed\"", p)
	}
}

// callMain runs main and returns what it panicked with, nil when it returned.
func callMain() (p any) {
	defer func() { p = recover() }()
	main()
	return nil
}

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/release/pywheel"
)

// sources is the committed dsh_sdk package, relative to this package.
var sources = filepath.Join("..", "..", "..", "..", "..", "..", "sdk", "python", "dsh_sdk")

// The command writes the pure wheel for --target any, which reads back as the
// pure wheel; it refuses an unknown flag, an unknown target, a bad version, an
// out directory it cannot create, and --target all without the platform binaries.
func TestRunWritesThePureWheel(t *testing.T) {
	out := filepath.Join(t.TempDir(), "wheels")
	if err := run([]string{"--version", "1.2.3", "--target", "any", "--sources", sources, "--license", "", "--out", out}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !strings.HasSuffix(entries[0].Name(), "-py3-none-any.whl") {
		t.Fatalf("wrote %v, want one pure wheel", entries)
	}
	pure, _ := pywheel.Lookup("any")
	if err := pywheel.Verify(filepath.Join(out, entries[0].Name()), pure); err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"unknown flag":   {"--nope"},
		"unknown target": {"--version", "1.2.3", "--target", "plan9_mips", "--out", t.TempDir()},
		"bad version":    {"--version", "one", "--target", "any", "--sources", sources, "--license", "", "--out", t.TempDir()},
		"uncreatable":    {"--version", "1.2.3", "--target", "any", "--out", filepath.Join(file, "wheels")},
		"no binaries":    {"--version", "1.2.3", "--target", "all", "--binaries", t.TempDir(), "--sources", sources, "--license", "", "--out", t.TempDir()},
	} {
		if err := run(args); err == nil {
			t.Errorf("%s: run(%q) succeeded", name, args)
		}
	}
}

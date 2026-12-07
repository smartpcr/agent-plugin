package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/release/catalogs"
)

// The command writes every catalogue into the -out directory, creating it, and
// what it writes equals the committed files; an unknown flag is refused before
// anything is written, and an -out it cannot create fails the run.
func TestRunWritesTheCataloguesIntoOut(t *testing.T) {
	out := filepath.Join(t.TempDir(), "reference")
	if err := run([]string{"-out", out}); err != nil {
		t.Fatal(err)
	}
	var files []catalogs.File
	err := filepath.WalkDir(out, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(out, path)
		files = append(files, catalogs.File{Name: filepath.ToSlash(rel), Data: data})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 7 {
		t.Fatalf("run wrote %d files, want the index and six catalogues", len(files))
	}
	for _, bad := range compare(committed, files) {
		t.Error(bad)
	}

	unwritten := filepath.Join(t.TempDir(), "unwritten")
	if err := run([]string{"-nope", "-out", unwritten}); err == nil {
		t.Error("run accepted an unknown flag")
	}
	if _, err := os.Stat(unwritten); !os.IsNotExist(err) {
		t.Errorf("a refused run created its -out directory: %v", err)
	}

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"-out", filepath.Join(file, "reference")}); err == nil {
		t.Error("run wrote under a regular file")
	}
}

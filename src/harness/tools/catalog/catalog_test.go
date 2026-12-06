package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/release/catalogs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// committed is the committed catalogues' directory.
var committed = filepath.FromSlash("../../../../" + catalogs.Dir)

// DH-D-TOOLCHAIN-7 (DH-ADR-TOOLCHAIN-10): the six catalogues regenerated from
// the registries of this build equal the committed files byte for byte, and a
// fake tool added to the registry's rows makes the tools catalogue differ.
//
//dsh:test DH-T-TOOLCHAIN-10
func TestCataloguesEqualCommittedFiles(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	src, err := catalogs.Live(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files, err := catalogs.Render(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 7 {
		t.Fatalf("rendered %d files, want the index and six catalogues", len(files))
	}
	for _, f := range files {
		want, err := os.ReadFile(filepath.Join(committed, f.Name))
		if err != nil {
			t.Errorf("%s: %v; run go -C src/harness generate ./tools/catalog", f.Name, err)
			continue
		}
		if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), f.Data) {
			t.Errorf("%s differs from the registries of this build; run go -C src/harness generate ./tools/catalog", f.Name)
		}
	}
	if len(src.Tools) == 0 || len(src.Events) == 0 || len(src.Items) == 0 || src.Commands == "" || src.Persisted == "" {
		t.Fatalf("a source is empty: %d tools, %d events, %d items", len(src.Tools), len(src.Events), len(src.Items))
	}

	fake := src
	fake.Tools = append(append([]tools.Entry(nil), src.Tools...), tools.Entry{Name: "zz_fake_tool", Description: "A fake tool."})
	again, err := catalogs.Render(fake)
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range again {
		if differs := !bytes.Equal(f.Data, files[i].Data); differs != (f.Name == catalogs.ToolsFile) {
			t.Errorf("with a fake tool %s differs: %v; only %s should", f.Name, differs, catalogs.ToolsFile)
		}
	}
	if !bytes.Contains(again[1].Data, []byte("## zz_fake_tool")) {
		t.Error("the tools catalogue does not list the fake tool")
	}
}

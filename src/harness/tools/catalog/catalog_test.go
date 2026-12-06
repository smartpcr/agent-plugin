package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/release/catalogs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// committed is the committed catalogues' directory.
var committed = filepath.FromSlash("../../../../" + catalogs.Dir)

// compare names each file of files whose committed copy under dir is missing or
// differs in any byte; the repository stores text with LF (.gitattributes), so
// no line ending is normalised.
func compare(dir string, files []catalogs.File) []string {
	var bad []string
	for _, f := range files {
		want, err := os.ReadFile(filepath.Join(dir, f.Name))
		switch {
		case err != nil:
			bad = append(bad, fmt.Sprintf("%s: %v", f.Name, err))
		case !bytes.Equal(want, f.Data):
			bad = append(bad, f.Name+" differs from the registries of this build")
		}
	}
	return bad
}

// fakeIn is the fixture tool's input.
type fakeIn struct {
	Text string `json:"text"`
}

// fixture is a composition entry that registers one tool through the tool
// registry, as a shipped component does.
var fixture = catalog.Item{Name: "x.catalogue-fixture", Component: cordis.Define("x.catalogue-fixture", func(c *cordis.Context, _ cordis.None) error {
	svc, err := tools.Key.Get(c)
	if err != nil {
		return err
	}
	_, err = svc.Register(c, tools.Define(tools.Spec[fakeIn, string]{
		Name: "zz_fake_tool", Description: "A fake tool.",
		Run: func(_ context.Context, in fakeIn, _ tools.Run) (string, error) { return in.Text, nil },
	}))
	return err
}, cordis.WithInject(tools.Key.Name()))}

// DH-D-TOOLCHAIN-7 (DH-ADR-TOOLCHAIN-10): the six catalogues regenerated from
// the registries of this build equal the committed files byte for byte, and a
// tool registered by a fixture entry of the launch makes the tools catalogue,
// and only it, differ.
//
//dsh:test DH-T-TOOLCHAIN-10
func TestCataloguesEqualCommittedFiles(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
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
	for _, bad := range compare(committed, files) {
		t.Errorf("%s; run go -C src/harness generate ./tools/catalog", bad)
	}
	if len(src.Tools) == 0 || len(src.Events) == 0 || len(src.Items) == 0 || src.Commands == "" || src.Persisted == "" {
		t.Fatalf("a source is empty: %d tools, %d events, %d items", len(src.Tools), len(src.Events), len(src.Items))
	}

	withFake, err := catalogs.Live(ctx, fixture)
	if err != nil {
		t.Fatal(err)
	}
	again, err := catalogs.Render(withFake)
	if err != nil {
		t.Fatal(err)
	}
	for i, f := range again {
		if differs := !bytes.Equal(f.Data, files[i].Data); differs != (f.Name == catalogs.ToolsFile) {
			t.Errorf("with a fixture tool %s differs: %v; only %s should", f.Name, differs, catalogs.ToolsFile)
		}
		if f.Name == catalogs.ToolsFile && !bytes.Contains(f.Data, []byte("## zz_fake_tool")) {
			t.Error("the tools catalogue does not list the tool the fixture registered")
		}
	}
}

// The comparison is byte for byte: a committed file with CRLF line ends, one
// changed byte or a missing file is reported; an equal one is not.
func TestCompareIsByteForByte(t *testing.T) {
	dir := t.TempDir()
	files := []catalogs.File{
		{Name: "same.md", Data: []byte("a\nb\n")},
		{Name: "crlf.md", Data: []byte("a\nb\n")},
		{Name: "byte.md", Data: []byte("a\nb\n")},
		{Name: "missing.md", Data: []byte("a\n")},
	}
	for name, data := range map[string]string{"same.md": "a\nb\n", "crlf.md": "a\r\nb\r\n", "byte.md": "a\nc\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bad := strings.Join(compare(dir, files), "\n")
	for _, name := range []string{"crlf.md", "byte.md", "missing.md"} {
		if !strings.Contains(bad, name) {
			t.Errorf("%s is not reported: %q", name, bad)
		}
	}
	if strings.Contains(bad, "same.md") {
		t.Errorf("an equal file is reported: %q", bad)
	}
}

//go:build scenario

package scenarios

import (
	"archive/zip"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chatFixture zips the importer's synthetic export with each entry of change in the
// place of its own; an empty one is left out.
func chatFixture(t *testing.T, file string, change map[string]string) {
	t.Helper()
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z := zip.NewWriter(f)
	src := os.DirFS(filepath.FromSlash("../../x/chatimport/testdata/export"))
	if err := fs.WalkDir(src, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(src, name)
		if text, ok := change[name]; ok {
			if b = []byte(text); text == "" {
				return nil
			}
		}
		w, werr := z.Create(name)
		if err == nil && werr == nil {
			_, err = w.Write(b)
		}
		if werr != nil {
			return werr
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
}

// DH-E-XINSPECT-4's preflight finds the three kinds of conversation in an export,
// names what one lacks, and quotes none of its text.
func TestChatExportPreflight(t *testing.T) {
	const search, files = "chat_sessions/conv-search.json", "chat_sessions/conv-files.json"
	file := filepath.Join(t.TempDir(), "export.zip")
	chatFixture(t, file, nil)
	export, err := chatExport(file)
	if err != nil || len(export) != 3 {
		t.Fatalf("the synthetic export reads as %d conversations: %v", len(export), err)
	}
	c := export["conv-search"]
	if c.Link != "https://tides.example/lisbon?d=1" || c.Other != "anearlieranswerthepersonregenerated" || c.Question != "whenishightideinlisbon" || c.Shown == "" {
		t.Errorf("conv-search reads as %+v", c)
	}
	if !export["conv-files"].Image || export["conv-turns"].Image || export["conv-turns"].Question != "" {
		t.Errorf("conv-files reads as %+v, conv-turns as %+v", export["conv-files"], export["conv-turns"])
	}
	for name, tc := range map[string]struct {
		change map[string]string
		want   string
	}{
		"no manifest":                   {map[string]string{"manifest.json": ""}, "no manifest.json"},
		"another format":                {map[string]string{"manifest.json": `{"export_format_version": 4}`}, `format "4"`},
		"no index":                      {map[string]string{"chat_session_index.json": ""}, "no chat_session_index.json"},
		"an unreadable index":           {map[string]string{"chat_session_index.json": `"private words"`}, "does not read"},
		"no search and no second reply": {map[string]string{search: `{"messages": []}`}, "has a regenerated reply"},
		"no image":                      {map[string]string{files: "private words"}, "has an image"},
		"an image the archive lacks":    {map[string]string{"chat_sessions/conv-files_files/f1_dot.png": ""}, "has an image"},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "export.zip")
			chatFixture(t, file, tc.change)
			if _, err := chatExport(file); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private words") {
				t.Errorf("the preflight says %v, want %q", err, tc.want)
			}
		})
	}
	if err := os.WriteFile(file, []byte("not an archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := chatExport(file); err == nil || !strings.Contains(err.Error(), "does not open as a ZIP") {
		t.Errorf("a file that is no ZIP: %v", err)
	}
}

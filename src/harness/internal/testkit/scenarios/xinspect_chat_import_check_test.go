//go:build scenario

package scenarios

import (
	"archive/zip"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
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

// DH-E-XINSPECT-4's preflight reads the conversations of an export, names what is
// wrong with a file that is none, and quotes none of its text.
func TestChatExportPreflight(t *testing.T) {
	const search = "chat_sessions/conv-search.json"
	file := filepath.Join(t.TempDir(), "export.zip")
	chatFixture(t, file, nil)
	export, listed, err := chatExport(file)
	if err != nil || len(export) != 3 || listed != 3 {
		t.Fatalf("the synthetic export reads as %d conversations of %d: %v", len(export), listed, err)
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
		"no manifest":         {map[string]string{"manifest.json": ""}, "no manifest.json"},
		"another format":      {map[string]string{"manifest.json": `{"export_format_version": 4}`}, `format "4"`},
		"no index":            {map[string]string{"chat_session_index.json": ""}, "no chat_session_index.json"},
		"an unreadable index": {map[string]string{"chat_session_index.json": `"private words"`}, "does not read"},
		"an empty index":      {map[string]string{"chat_session_index.json": `[]`}, "lists no conversation"},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "export.zip")
			chatFixture(t, file, tc.change)
			if _, _, err := chatExport(file); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private words") {
				t.Errorf("the preflight says %v, want %q", err, tc.want)
			}
		})
	}
	// What does not read, or names an image the archive lacks, has no such feature.
	chatFixture(t, file, map[string]string{search: "private words", "chat_sessions/conv-files_files/f1_dot.png": ""})
	if export, listed, err := chatExport(file); err != nil || len(export) != 2 || listed != 3 || export["conv-files"].Image {
		t.Errorf("an export with a broken conversation reads as %d of %d, %v", len(export), listed, err)
	}
	if err := os.WriteFile(file, []byte("not an archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := chatExport(file); err == nil || !strings.Contains(err.Error(), "does not open as a ZIP") {
		t.Errorf("a file that is no ZIP: %v", err)
	}
	if _, _, err := chatExport(file + "-gone"); err == nil || strings.Contains(err.Error(), "-gone") {
		t.Errorf("a missing file: %v, want an error without its path", err)
	}
}

// The preflight chooses three different conversations of the plan's E, one for each
// feature, or refuses and names the choice that is missing.
func TestChatExportChoice(t *testing.T) {
	export := func(of map[string]string) map[string]chatConversation {
		out := map[string]chatConversation{}
		for id, has := range of {
			c := chatConversation{ID: id, Image: strings.Contains(has, "i")}
			if strings.Contains(has, "s") {
				c.Link = "https://tides.example/"
			}
			if strings.Contains(has, "r") {
				c.Shown, c.Other = "shown", "other"
			}
			out[id] = c
		}
		return out
	}
	for name, tc := range map[string]struct {
		has     map[string]string // the features of each conversation: i, s and r
		skipped string
		listed  int
		want    chatChoice
		refused string
	}{
		"one feature each":                  {has: map[string]string{"a": "i", "b": "s", "c": "r"}, listed: 3, want: chatChoice{"a", "b", "c"}},
		"one with two features":             {has: map[string]string{"a": "is", "b": "i", "c": "r"}, listed: 3, want: chatChoice{"b", "a", "c"}},
		"two with all three":                {has: map[string]string{"a": "is", "b": "sr"}, listed: 2, refused: "a regenerated reply"},
		"only a skipped one has a search":   {has: map[string]string{"a": "i", "b": "s", "c": "r"}, skipped: "b", listed: 3, refused: "a web search"},
		"one the plan does not account for": {has: map[string]string{"a": "i", "b": "s", "c": "r"}, listed: 4, refused: "the index lists 4"},
	} {
		t.Run(name, func(t *testing.T) {
			var plan chatPlan
			for _, id := range slices.Sorted(maps.Keys(tc.has)) {
				if id == tc.skipped {
					plan.Skipped = append(plan.Skipped, chatSkip{id, "chatimport/malformed"})
					continue
				}
				plan.Conversations = append(plan.Conversations, struct{ Conversation, Status, Title string }{id, "import", ""})
			}
			got, err := chatChoose(plan, export(tc.has), tc.listed)
			if tc.refused == "" && (err != nil || got != tc.want) {
				t.Errorf("the choice is %+v, %v; want %+v", got, err, tc.want)
			}
			if tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)) {
				t.Errorf("the choice is %+v, %v; want a refusal naming %q", got, err, tc.refused)
			}
		})
	}
}

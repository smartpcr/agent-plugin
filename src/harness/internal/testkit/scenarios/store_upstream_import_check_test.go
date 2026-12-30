//go:build scenario

package scenarios

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// DH-E-STORE-3's preflight classifies a session by its header, whatever its
// file is called.
func TestStore3RootReadsTheHeaders(t *testing.T) {
	header := func(id, version string) string {
		return `{"type":"session","version":` + version + `,"id":"` + id + `","createdAt":"2025-01-01T00:00:00Z"}` + "\n"
	}
	four, older := map[string]string{"new/session.v4.jsonl": header("new", "4")}, map[string]string{"old/session.v3.jsonl": header("old", "3")}
	for _, c := range []struct {
		name        string
		files       []map[string]string
		want, older []string
		err         string
	}{
		{"one of each", []map[string]string{four, older}, []string{"new"}, []string{"old"}, ""},
		{"a richer root", []map[string]string{four, older, {"child/session.v4.jsonl": header("child", "4"), "compacted/session.v4.jsonl": header("compacted", "4")}},
			[]string{"child", "compacted", "new"}, []string{"old"}, ""},
		{"format 3 under the v4 name", []map[string]string{four, {"old/session.v4.jsonl": header("old", "3")}}, []string{"new"}, []string{"old"}, ""},
		{"the newest generation decides", []map[string]string{four, older, {"new/session.v3.jsonl": header("new", "3")}}, []string{"new"}, []string{"old"}, ""},
		{"only format 3 under the v4 name", []map[string]string{{"old/session.v4.jsonl": header("old", "3")}}, nil, nil, "holds 0 sessions"},
		{"no older one", []map[string]string{four}, nil, nil, "0 older ones"},
		{"no header", []map[string]string{four, older, {"bad/session.v4.jsonl": `{"type":"turn/start"}` + "\n"}}, nil, nil, "no session header"},
		{"a newer format", []map[string]string{four, older, {"bad/session.v5.jsonl": header("bad", "5")}}, nil, nil, "says format 5"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "up")
			write := func(p, text string) {
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, files := range c.files {
				for name, text := range files {
					write(filepath.Join(root, "--work--", filepath.FromSlash(name)), text)
				}
			}
			for _, id := range []string{"new", "child", "compacted"} {
				write(filepath.Join(root+".export", id+".json"), `[{"role":"user","text":"hi"}]`)
			}
			want, old, err := store3Root(root)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("error %v, want one naming %q", err, c.err)
				}
				return
			}
			if got := slices.Sorted(maps.Keys(want)); err != nil || !slices.Equal(got, c.want) || !slices.Equal(old, c.older) {
				t.Errorf("format 4 %q, older %q, %v; want %q and %q", got, old, err, c.want, c.older)
			}
		})
	}
}

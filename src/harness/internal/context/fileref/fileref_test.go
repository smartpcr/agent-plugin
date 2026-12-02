package fileref_test

import (
	"context"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/fileref"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/fstest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
)

func abs(p string) string {
	p = filepath.FromSlash(p)
	if runtime.GOOS == "windows" {
		return `C:` + p
	}
	return p
}

//dsh:test DH-T-CONTEXT-9
func TestMentionGrammar(t *testing.T) {
	text := `see @src/main.go, and @"docs/a b.md" then mail me@example.com; ` +
		`compare dsh-session:s-1. or [the plan](dsh-session:s_2) and @ alone @"open`
	got := fileref.Parse(text)
	want := []fileref.Mention{
		{Kind: fileref.KindFile, Value: "src/main.go"},
		{Kind: fileref.KindFile, Value: "docs/a b.md"},
		{Kind: fileref.KindSession, Value: "s-1"},
		{Kind: fileref.KindSession, Value: "s_2", Label: "the plan"},
	}
	if len(got) != len(want) {
		t.Fatalf("mentions = %+v, want %d", got, len(want))
	}
	for i, m := range got {
		if m.Kind != want[i].Kind || m.Value != want[i].Value || m.Label != want[i].Label {
			t.Errorf("mention %d = %+v, want %+v", i, m, want[i])
		}
	}
	if s := text[got[1].Start:got[1].End]; s != `@"docs/a b.md"` {
		t.Errorf("span of quoted mention = %q", s)
	}
	if s := text[got[3].Start:got[3].End]; s != `[the plan](dsh-session:s_2)` {
		t.Errorf("span of session link = %q", s)
	}
}

func FuzzMentionRoundTrip(f *testing.F) {
	for _, s := range []string{"a.go", "dir/a b.go", `q"uote`, `back\slash`, "end.", "x)", "日本/語.txt"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		if p == "" || slices.Contains([]rune(p), '\n') {
			return
		}
		text := "look at " + fileref.Format(p) + " now"
		got := fileref.Parse(text)
		if len(got) == 0 || got[0].Kind != fileref.KindFile || got[0].Value != p {
			t.Fatalf("Parse(%q) = %+v, want file %q first", text, got, p)
		}
		for _, m := range fileref.Parse(p) {
			if m.Start < 0 || m.End > len(p) || m.Start >= m.End {
				t.Fatalf("bad span %+v in %q", m, p)
			}
		}
	})
}

func seed(t *testing.T, files ...string) *fstest.MemFS {
	t.Helper()
	m := fstest.NewMemFS()
	for _, f := range files {
		if _, err := m.Write(context.Background(), fs.Ref{Path: abs("/w/" + f)}, []byte("x"), fs.NoGuard, sandboxtest.Policy(sandbox.DangerFullAccess)); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func paths(cs []fileref.Candidate) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Path)
	}
	return out
}

//dsh:test DH-T-CONTEXT-9
func TestIndexRanksAndExcludes(t *testing.T) {
	m := seed(t, "README.md", "src/main.go", "src/mainline.txt", "src/util/domain.go", "node_modules/x/main.go", "docs/a b.md")
	ix, err := fileref.Build(context.Background(), m, abs("/w"), fileref.Default())
	if err != nil {
		t.Fatal(err)
	}
	if ix.Truncated() {
		t.Fatal("small tree reported truncated")
	}
	got, _ := ix.List("main")
	if len(got) == 0 || got[0].Path != "src/main.go" {
		t.Fatalf("List(main) = %v, want src/main.go first", paths(got))
	}
	for _, c := range got {
		if c.Path == "node_modules/x/main.go" {
			t.Fatal("excluded directory was indexed")
		}
	}
	all, _ := ix.List("")
	if want := []string{"README.md", "docs/", "src/", "docs/a b.md", "src/main.go", "src/mainline.txt", "src/util/", "src/util/domain.go"}; !slices.Equal(paths(all), want) {
		t.Fatalf("List() = %v, want %v", paths(all), want)
	}
	for _, c := range all {
		if c.Path == "docs/a b.md" && c.Mention != `@"docs/a b.md"` {
			t.Errorf("mention of spaced path = %q", c.Mention)
		}
	}
}

//dsh:test DH-T-CONTEXT-9
func TestIndexIsBounded(t *testing.T) {
	m := seed(t, "a.go", "b.go", "c/d.go", "c/e.go")
	cfg := fileref.Default()
	cfg.MaxEntries, cfg.MaxResults = 3, 2
	ix, err := fileref.Build(context.Background(), m, abs("/w"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if ix.Len() != 3 || !ix.Truncated() {
		t.Fatalf("Len = %d truncated = %v, want 3 and true", ix.Len(), ix.Truncated())
	}
	got, truncated := ix.List("")
	if len(got) != 2 || !truncated {
		t.Fatalf("List() = %v (truncated %v), want 2 and true", paths(got), truncated)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := fileref.Build(ctx, m, abs("/w"), cfg); err == nil {
		t.Fatal("cancelled build succeeded")
	}
}

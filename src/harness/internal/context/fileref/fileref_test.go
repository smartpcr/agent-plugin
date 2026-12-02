package fileref_test

import (
	"context"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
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

func write(t *testing.T, m *fstest.MemFS, name, content string) {
	t.Helper()
	if _, err := m.Write(context.Background(), fs.Ref{Path: abs("/w/" + name)}, []byte(content), fs.NoGuard, sandboxtest.Policy(sandbox.DangerFullAccess)); err != nil {
		t.Fatal(err)
	}
}

// DH-T-CONTEXT-9 (DH-ADR-CONTEXT-9): candidates honour the ignore files of
// each walked directory, for it and below: globs, a trailing slash for
// directories, a leading slash anchoring to the file's directory, and !
// re-including. An ignored directory is not walked.
//
//dsh:test DH-T-CONTEXT-9
func TestIndexHonoursIgnoreFiles(t *testing.T) {
	m := seed(t, "a.log", "keep.log", "out/x.go", "root-only.txt", "sub/root-only.txt", "sub/secret/k.go", "sub/z.go", "sub/deep/b.tmp")
	write(t, m, ".gitignore", "# build output\n*.log\nout/\n!keep.log\n/root-only.txt\r\n")
	write(t, m, "sub/.ignore", "secret/\n**/*.tmp\n")
	ix, err := fileref.Build(context.Background(), m, abs("/w"), fileref.Default())
	if err != nil {
		t.Fatal(err)
	}
	all, _ := ix.List("")
	want := []string{".gitignore", "keep.log", "sub/", "sub/.ignore", "sub/deep/", "sub/root-only.txt", "sub/z.go"}
	if !slices.Equal(paths(all), want) {
		t.Fatalf("List() = %v, want %v", paths(all), want)
	}
}

// DH-T-CONTEXT-9 (DH-ADR-CONTEXT-9): bracket classes match one character of
// the class ([!...] outside it, - as a range or, first, literally), and a
// backslash makes a leading *, # or the next character literal rather than a
// wildcard or a comment.
//
//dsh:test DH-T-CONTEXT-9
func TestIgnoreClassesAndEscapes(t *testing.T) {
	m := seed(t, "file1.txt", "file9.txt", "fileA.txt", "a.md", "#notes", "b1.go", "bb.go", "x-y.txt", "xzy.txt")
	write(t, m, ".gitignore", "file[0-9].txt\n\\*.md\n\\#notes\nb[!0-9].go\nx[-]y.txt\n")
	ix, err := fileref.Build(context.Background(), m, abs("/w"), fileref.Default())
	if err != nil {
		t.Fatal(err)
	}
	all, _ := ix.List("")
	want := []string{".gitignore", "a.md", "b1.go", "fileA.txt", "xzy.txt"}
	if !slices.Equal(paths(all), want) {
		t.Fatalf("List() = %v, want %v", paths(all), want)
	}
}

// DH-T-CONTEXT-9 (DH-ADR-CONTEXT-9): the provider's index follows fs.Observed.
// A created, deleted or newly ignored path rebuilds it on the next use; a read
// of an indexed file and a change outside the root keep the same index.
//
//dsh:test DH-T-CONTEXT-9
func TestProviderFollowsObservations(t *testing.T) {
	ctx := context.Background()
	m := seed(t, "a.go")
	c := cordis.New()
	t.Cleanup(c.Dispose)
	p, err := fileref.NewProvider(m, abs("/w"), fileref.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Mount(c); err != nil {
		t.Fatal(err)
	}
	index := func() *fileref.Index {
		t.Helper()
		ix, err := p.Index(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ix
	}
	listed := func(ix *fileref.Index) []string { all, _ := ix.List(""); return paths(all) }
	observe := func(op fs.Op, name string, present bool) {
		fs.Observed.Notify(c, fs.Observation{Op: op, Target: fs.Target{Key: fs.TargetKey(name), Display: abs("/w/" + name)}, Present: present})
	}

	first := index()
	observe(fs.OpRead, "a.go", true)
	fs.Observed.Notify(c, fs.Observation{Op: fs.OpWrite, Target: fs.Target{Display: abs("/elsewhere/c.go")}, Present: true})
	if index() != first {
		t.Fatal("a read of an indexed file or a change outside the root rebuilt the index")
	}

	write(t, m, "b.go", "x")
	observe(fs.OpWrite, "b.go", true)
	if got := listed(index()); !slices.Equal(got, []string{"a.go", "b.go"}) {
		t.Fatalf("after creating b.go: %v", got)
	}

	write(t, m, ".gitignore", "b.go\n")
	observe(fs.OpWrite, ".gitignore", true)
	if got := listed(index()); !slices.Equal(got, []string{".gitignore", "a.go"}) {
		t.Fatalf("after ignoring b.go: %v", got)
	}

	if _, err := m.Delete(ctx, fs.Ref{Path: abs("/w/a.go")}, fs.NoGuard, sandboxtest.Policy(sandbox.DangerFullAccess)); err != nil {
		t.Fatal(err)
	}
	observe(fs.OpDelete, "a.go", false)
	if got := listed(index()); !slices.Equal(got, []string{".gitignore"}) {
		t.Fatalf("after deleting a.go: %v", got)
	}
}

// The service lists the directory it is named on each call, so a session whose
// working directory changes lists the new one, and keeps every listed
// directory current from fs.Observed while mounted.
func TestServiceListsTheNamedDirectory(t *testing.T) {
	ctx := context.Background()
	m := seed(t, "a.go")
	if _, err := m.Write(ctx, fs.Ref{Path: abs("/v/z.go")}, []byte("x"), fs.NoGuard, sandboxtest.Policy(sandbox.DangerFullAccess)); err != nil {
		t.Fatal(err)
	}
	c := cordis.New()
	t.Cleanup(c.Dispose)
	svc, err := fileref.NewService(m, fileref.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Mount(c); err != nil {
		t.Fatal(err)
	}
	list := func(root, q string) []string {
		t.Helper()
		l, err := svc.List(ctx, abs(root), q)
		if err != nil {
			t.Fatal(err)
		}
		if l.Truncated {
			t.Fatalf("%s: truncated", root)
		}
		return paths(l.Candidates)
	}
	if got := list("/w", ""); !slices.Equal(got, []string{"a.go"}) {
		t.Fatalf("/w = %v", got)
	}
	if got := list("/v", ""); !slices.Equal(got, []string{"z.go"}) {
		t.Fatalf("after the directory changed to /v: %v", got)
	}
	write(t, m, "b.go", "x")
	fs.Observed.Notify(c, fs.Observation{Op: fs.OpWrite, Target: fs.Target{Key: fs.TargetKey("b.go"), Display: abs("/w/b.go")}, Present: true})
	if got := list("/w", "b"); !slices.Equal(got, []string{"b.go"}) {
		t.Fatalf("/w after creating b.go: %v", got)
	}
	if _, err := svc.List(ctx, "w", ""); err == nil {
		t.Fatal("a relative directory was listed")
	}
}

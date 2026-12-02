package wsfiles_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/wsfiles"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

// counting records the largest ReadDir limit asked for.
type counting struct {
	fs.FS
	maxLimit int
}

func (c *counting) ReadDir(ctx context.Context, r fs.Ref, limit int) ([]fs.DirEntry, bool, error) {
	c.maxLimit = max(c.maxLimit, limit)
	return c.FS.ReadDir(ctx, r, limit)
}

// linkAt reports the path name as a symbolic link.
type linkAt struct {
	fs.FS
	name string
}

func (l linkAt) Stat(ctx context.Context, r fs.Ref) (fs.Info, error) {
	if r.Path == l.name {
		return fs.Info{Exists: true, Type: fs.TypeSymlink}, nil
	}
	return l.FS.Stat(ctx, r)
}

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantCode(t *testing.T, what string, err error, code herr.Reason) {
	t.Helper()
	if herr.Kind(err) != code {
		t.Fatalf("%s: err = %v, want %s", what, err, code)
	}
}

// A listing asks for MaxEntries+1 rows and never more, answers them sorted and
// says more were left out.
func TestListIsBoundedAndSorted(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"d", "c", "b", "a", ".hidden"} {
		write(t, root, n, n)
	}
	c := &counting{FS: local.New()}
	svc := wsfiles.New(c, wsfiles.Config{MaxEntries: 3})
	l, err := svc.List(context.Background(), root, "")
	if err != nil {
		t.Fatal(err)
	}
	if c.maxLimit != 4 || len(l.Entries) != 3 || !l.More {
		t.Fatalf("limit %d, %d entries, more %v; want 4, 3, true", c.maxLimit, len(l.Entries), l.More)
	}
	for i := 1; i < len(l.Entries); i++ {
		if l.Entries[i-1].Name > l.Entries[i].Name {
			t.Fatalf("entries not sorted: %+v", l.Entries)
		}
	}
	all, err := wsfiles.New(local.New(), wsfiles.Config{}).List(context.Background(), root, ".")
	if err != nil || all.More || len(all.Entries) != 5 || !all.Entries[0].Hidden {
		t.Fatalf("whole listing = %+v, %v", all, err)
	}
}

// A preview pages by line and byte bounds, cuts a giant line at a rune and
// refuses binary, oversized and non-regular files.
func TestTextPagesAndRefusals(t *testing.T) {
	root := t.TempDir()
	write(t, root, "five.txt", "one\ntwo\nthree\nfour\nfive\n")
	write(t, root, "giant.txt", strings.Repeat("é", 20)+"\nnext\n")
	write(t, root, "bin.dat", "a\x00b")
	write(t, root, "big.txt", strings.Repeat("x", 100))
	write(t, root, "sub/in.txt", "in")
	svc := wsfiles.New(local.New(), wsfiles.Config{MaxLines: 2, MaxBytes: 15, MaxFileBytes: 64})
	ctx := context.Background()

	page, err := svc.Text(ctx, root, "five.txt", 2)
	if err != nil || page.Total != 5 || len(page.Lines) != 2 || page.Lines[0].N != 2 || page.Lines[0].Text != "two" || !page.More || page.Version == "" {
		t.Fatalf("page from 2 = %+v, %v", page, err)
	}
	if last, _ := svc.Text(ctx, root, "five.txt", 5); last.More || len(last.Lines) != 1 || last.Lines[0].Text != "five" {
		t.Fatalf("last page = %+v", last)
	}
	g, err := svc.Text(ctx, root, "giant.txt", 1)
	if err != nil || len(g.Lines) != 1 || !g.Lines[0].Cut || len(g.Lines[0].Text) != 14 || !g.More {
		t.Fatalf("giant line = %+v, %v; want one line cut at 14 bytes", g, err)
	}
	_, err = svc.Text(ctx, root, "bin.dat", 1)
	wantCode(t, "binary", err, fs.CodeNotText)
	_, err = svc.Text(ctx, root, "big.txt", 1)
	wantCode(t, "over MaxFileBytes", err, fs.CodeTooLarge)
	_, err = svc.Text(ctx, root, "sub", 1)
	wantCode(t, "a directory", err, fs.CodeNotRegularFile)
	_, err = svc.Text(ctx, root, "nope.txt", 1)
	wantCode(t, "missing", err, fs.CodeNotFound)

	d, err := svc.Open(ctx, root, "sub/in.txt")
	if err != nil || d.Name != "in.txt" || !strings.HasPrefix(d.ETag, `"`) {
		t.Fatalf("open = %+v, %v", d, err)
	}
	if b, _ := io.ReadAll(d.Body); string(b) != "in" {
		t.Fatalf("download body = %q", b)
	}
}

// Nothing outside the session's directory is reached: not by a climb, an
// absolute path, nor through a symbolic link.
func TestReadsStayInTheSessionDirectory(t *testing.T) {
	base := t.TempDir()
	root, outside := filepath.Join(base, "root"), filepath.Join(base, "outside")
	write(t, root, "ok.txt", "ok")
	write(t, outside, "secret.txt", "secret")
	svc := wsfiles.New(local.New(), wsfiles.Config{})
	ctx := context.Background()
	for _, p := range []string{"../outside/secret.txt", filepath.Join(outside, "secret.txt"), "/etc/passwd", `..\outside\secret.txt`} {
		_, err := svc.Text(ctx, root, p, 1)
		wantCode(t, p, err, fs.CodeInvalidPath)
	}
	_, err := svc.List(ctx, root, "..")
	wantCode(t, "list ..", err, fs.CodeInvalidPath)

	// A provider reporting a link anywhere on the path is refused, on any OS.
	linky := wsfiles.New(linkAt{FS: local.New(), name: "sub"}, wsfiles.Config{})
	_, err = linky.Text(ctx, root, "sub/x.txt", 1)
	wantCode(t, "a reported link", err, fs.CodeSandboxDenied)

	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	_, err = svc.Open(ctx, root, "link/secret.txt")
	wantCode(t, "through a link", err, fs.CodeSandboxDenied)
	_, err = svc.List(ctx, root, "link")
	wantCode(t, "list a link", err, fs.CodeSandboxDenied)
	res, err := svc.Search(ctx, root, "secret", wsfiles.SearchOptions{})
	if err != nil || len(res.Hits) != 0 {
		t.Fatalf("search followed a link: %+v, %v", res, err)
	}
}

// A search matches names and lines, skips hidden and excluded paths unless
// asked, and stops at its result and entry bounds.
func TestSearchIsBounded(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "needle one\nhay\nneedle two\n")
	write(t, root, "sub/needle.go", "x")
	write(t, root, ".git/config", "needle")
	write(t, root, "vendor/v.txt", "needle")
	ctx := context.Background()
	svc := wsfiles.New(local.New(), wsfiles.Config{})

	res, err := svc.Search(ctx, root, "needle", wsfiles.SearchOptions{Exclude: []string{"vendor"}})
	if err != nil || res.More || len(res.Hits) != 3 {
		t.Fatalf("search = %+v, %v; want a.txt:1, a.txt:3 and sub/needle.go", res, err)
	}
	if res, _ := svc.Search(ctx, root, "needle", wsfiles.SearchOptions{Hidden: true}); len(res.Hits) != 5 {
		t.Fatalf("with hidden = %+v, want 5 hits", res)
	}
	capped := wsfiles.New(local.New(), wsfiles.Config{Search: wsfiles.SearchConfig{MaxResults: 2}})
	if res, _ := capped.Search(ctx, root, "needle", wsfiles.SearchOptions{}); len(res.Hits) != 2 || !res.More {
		t.Fatalf("capped results = %+v", res)
	}
	few := wsfiles.New(local.New(), wsfiles.Config{Search: wsfiles.SearchConfig{MaxEntries: 1}})
	if res, _ := few.Search(ctx, root, "needle", wsfiles.SearchOptions{Hidden: true}); !res.More {
		t.Fatalf("an entry-capped search = %+v, want more", res)
	}
}

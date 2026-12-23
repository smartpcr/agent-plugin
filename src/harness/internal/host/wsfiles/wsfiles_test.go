package wsfiles_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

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

	page, err := svc.Text(ctx, root, "five.txt", 2, 0)
	if err != nil || page.Total != 5 || len(page.Lines) != 2 || page.Lines[0].N != 2 || page.Lines[0].Text != "two" || !page.More || page.Version == "" {
		t.Fatalf("page from 2 = %+v, %v", page, err)
	}
	if last, _ := svc.Text(ctx, root, "five.txt", 5, 0); last.More || len(last.Lines) != 1 || last.Lines[0].Text != "five" {
		t.Fatalf("last page = %+v", last)
	}
	g, err := svc.Text(ctx, root, "giant.txt", 1, 0)
	if err != nil || len(g.Lines) != 1 || !g.Lines[0].Cut || len(g.Lines[0].Text) != 14 || !g.More {
		t.Fatalf("giant line = %+v, %v; want one line cut at 14 bytes", g, err)
	}
	_, err = svc.Text(ctx, root, "bin.dat", 1, 0)
	wantCode(t, "binary", err, fs.CodeNotText)
	_, err = svc.Text(ctx, root, "big.txt", 1, 0)
	wantCode(t, "over MaxFileBytes", err, fs.CodeTooLarge)
	_, err = svc.Text(ctx, root, "sub", 1, 0)
	wantCode(t, "a directory", err, fs.CodeNotRegularFile)
	_, err = svc.Text(ctx, root, "nope.txt", 1, 0)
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
		_, err := svc.Text(ctx, root, p, 1, 0)
		wantCode(t, p, err, fs.CodeInvalidPath)
	}
	_, err := svc.List(ctx, root, "..")
	wantCode(t, "list ..", err, fs.CodeInvalidPath)

	// A provider reporting a link anywhere on the path is refused, on any OS.
	linky := wsfiles.New(linkAt{FS: local.New(), name: "sub"}, wsfiles.Config{})
	_, err = linky.Text(ctx, root, "sub/x.txt", 1, 0)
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

// An Outside reader names an absolute path the backend may read, outside the
// session's directory too, and still refuses a final link; relative names,
// listing and search stay fenced.
func TestAnOutsideReaderNamesAbsolutePaths(t *testing.T) {
	base := t.TempDir()
	root, outside := filepath.Join(base, "root"), filepath.Join(base, "outside")
	write(t, root, "ok.txt", "ok")
	write(t, outside, "notes.txt", "one\ntwo\n")
	abs := filepath.Join(outside, "notes.txt")
	svc := wsfiles.New(local.New(), wsfiles.Config{}).Outside()
	ctx := context.Background()

	page, err := svc.Text(ctx, root, abs, 2, 0)
	if err != nil || page.Total != 2 || page.Lines[0].Text != "two" || page.Path != abs {
		t.Fatalf("outside preview = %+v, %v", page, err)
	}
	d, err := svc.Open(ctx, root, abs)
	if err != nil || d.Name != "notes.txt" {
		t.Fatalf("outside download = %+v, %v", d, err)
	}
	_, err = svc.Text(ctx, root, filepath.Join(outside, "gone.txt"), 1, 0)
	wantCode(t, "a missing outside file", err, fs.CodeNotFound)
	_, err = svc.Text(ctx, root, "../outside/notes.txt", 1, 0)
	wantCode(t, "a relative climb", err, fs.CodeInvalidPath)
	_, err = svc.List(ctx, root, outside)
	wantCode(t, "an outside listing", err, fs.CodeInvalidPath)
	if res, err := svc.Search(ctx, root, "two", wsfiles.SearchOptions{}); err != nil || len(res.Hits) != 0 {
		t.Fatalf("search left the directory: %+v, %v", res, err)
	}
	if _, err := wsfiles.New(local.New(), wsfiles.Config{}).Text(ctx, root, abs, 1, 0); herr.Kind(err) != fs.CodeInvalidPath {
		t.Fatalf("the default reader named an outside path: %v", err)
	}

	linky := wsfiles.New(linkAt{FS: local.New(), name: abs}, wsfiles.Config{}).Outside()
	_, err = linky.Open(ctx, root, abs)
	wantCode(t, "a final link", err, fs.CodeNotRegularFile)
	if err := os.Symlink(abs, filepath.Join(base, "ln")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	_, err = svc.Text(ctx, root, filepath.Join(base, "ln"), 1, 0)
	wantCode(t, "a real final link", err, fs.CodeNotRegularFile)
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

// A giant line reads in segments: each page holds at most MaxBytes, cuts at a
// rune boundary, and NextLine/NextCol resume it, so the pages rebuild every
// line exactly; a col inside a rune backs up to its first byte.
func TestGiantLineResumesInSegments(t *testing.T) {
	root := t.TempDir()
	giant := strings.Repeat("aé€😀", 25) // 1-, 2-, 3- and 4-byte runes
	write(t, root, "giant.txt", "head\n"+giant+"\ntail\n")
	const maxBytes = 7
	svc := wsfiles.New(local.New(), wsfiles.Config{MaxLines: 50, MaxBytes: maxBytes})
	ctx := context.Background()

	got := map[int]*strings.Builder{}
	line, col, pages := 1, 0, 0
	for more := true; more; pages++ {
		if pages > len(giant) {
			t.Fatal("the segments do not advance")
		}
		page, err := svc.Text(ctx, root, "giant.txt", line, col)
		if err != nil {
			t.Fatal(err)
		}
		size := 0
		for _, l := range page.Lines {
			size += len(l.Text)
			if !utf8.ValidString(l.Text) {
				t.Fatalf("segment %q splits a rune", l.Text)
			}
			if got[l.N] == nil {
				got[l.N] = &strings.Builder{}
			}
			if l.Col != got[l.N].Len() {
				t.Fatalf("line %d resumed at col %d after %d bytes", l.N, l.Col, got[l.N].Len())
			}
			got[l.N].WriteString(l.Text)
		}
		if size > maxBytes || len(page.Lines) == 0 {
			t.Fatalf("page %d holds %d bytes in %d lines, want 1..%d bytes", pages, size, len(page.Lines), maxBytes)
		}
		more, line, col = page.More, page.NextLine, page.NextCol
	}
	for n, want := range []string{"head", giant, "tail"} {
		if got[n+1] == nil || got[n+1].String() != want {
			t.Fatalf("line %d rebuilt wrong in %d pages", n+1, pages)
		}
	}
	if pages < len(giant)/maxBytes {
		t.Fatalf("%d pages for a %d-byte line", pages, len(giant))
	}
	// col 2 falls inside é (bytes 1..2): the segment starts at its first byte.
	if mid, _ := svc.Text(ctx, root, "giant.txt", 2, 2); len(mid.Lines) == 0 || mid.Lines[0].Col != 1 || !strings.HasPrefix(mid.Lines[0].Text, "é") {
		t.Fatalf("a col inside a rune = %+v", mid)
	}
}

// failing fails ReadDir and Open for the paths (relative to the root) it names.
type failing struct {
	fs.FS
	dirs  map[string]bool
	files map[string]bool
}

func (f failing) ReadDir(ctx context.Context, r fs.Ref, limit int) ([]fs.DirEntry, bool, error) {
	if f.dirs[r.Path] {
		return nil, false, herr.Newf(fs.CodePermission, "%s: permission denied", r.Path)
	}
	return f.FS.ReadDir(ctx, r, limit)
}

func (f failing) Open(ctx context.Context, r fs.Ref) (io.ReadCloser, fs.Info, error) {
	if f.files[r.Path] {
		return nil, fs.Info{}, herr.Newf(fs.CodeIO, "%s: i/o error", r.Path)
	}
	return f.FS.Open(ctx, r)
}

// A search whose root cannot be read fails with the provider's error instead
// of answering a complete empty result; an unreadable directory or file below
// it is counted in Unread and the rest is still searched.
func TestSearchReportsWhatItCouldNotRead(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "needle")
	write(t, root, "locked/b.txt", "needle")
	write(t, root, "broken.txt", "needle")
	ctx := context.Background()

	_, err := wsfiles.New(failing{FS: local.New(), dirs: map[string]bool{".": true}}, wsfiles.Config{}).
		Search(ctx, root, "needle", wsfiles.SearchOptions{})
	wantCode(t, "an unreadable root", err, fs.CodePermission)

	svc := wsfiles.New(failing{FS: local.New(), dirs: map[string]bool{"locked": true},
		files: map[string]bool{"broken.txt": true}}, wsfiles.Config{})
	res, err := svc.Search(ctx, root, "needle", wsfiles.SearchOptions{})
	if err != nil || res.Unread != 2 || len(res.Hits) != 1 || res.Hits[0].Path != "a.txt" {
		t.Fatalf("partial search = %+v, %v; want a.txt with 2 unread", res, err)
	}
}

// sizeGate is a provider whose Stat of a.txt reports size. Once the test marks
// Watch as returned, a Stat of a.txt waits for changed, which the test closes
// after storing the new size: a baseline taken after Watch answers can then only
// read the changed size, never the one before it.
type sizeGate struct {
	fs.FS
	size     atomic.Int64
	returned atomic.Bool
	changed  chan struct{}
}

func (f *sizeGate) Stat(ctx context.Context, r fs.Ref) (fs.Info, error) {
	info, err := f.FS.Stat(ctx, r)
	if err != nil || r.Path != "a.txt" {
		return info, err
	}
	if f.returned.Load() {
		select {
		case <-f.changed:
		case <-ctx.Done():
			return info, ctx.Err()
		}
	}
	info.Size = f.size.Load()
	return info, nil
}

// A change made as soon as Watch returns, before the caller's first read, is
// reported: the polling baseline is taken before Watch answers. A baseline taken
// later would already include the change and miss it.
func TestAChangeRightAfterWatchReturnsIsReported(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "one\n")
	f := &sizeGate{FS: local.New(), changed: make(chan struct{})}
	f.size.Store(1)
	svc := wsfiles.New(f, wsfiles.Config{Poll: 5 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changes, err := svc.Watch(ctx, root, "a.txt")
	f.returned.Store(true)
	if err != nil {
		t.Fatal(err)
	}
	f.size.Store(2)
	close(f.changed)
	select {
	case _, ok := <-changes:
		if !ok {
			t.Fatal("the watch ended instead of reporting the change")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a change made right after Watch returned was never reported")
	}
}

// statDenied is a provider whose Stat of a.txt is refused while denied is set,
// as Windows refuses a file deleted while another handle still holds it.
type statDenied struct {
	fs.FS
	denied atomic.Bool
}

func (f *statDenied) Stat(ctx context.Context, r fs.Ref) (fs.Info, error) {
	if r.Path == "a.txt" && f.denied.Load() {
		return fs.Info{}, herr.New(fs.CodePermission, "access is denied: a.txt is being deleted")
	}
	return f.FS.Stat(ctx, r)
}

// A Stat refused while polling is reported as a change and the watch goes on,
// so the removal that follows is reported too: a watch that ended at the
// refusal left a removed file's preview stale instead of saying it was gone
// (TestAPreviewThatCannotFollowSaysSo on the Windows lane).
func TestARefusedStatIsAChangeAndTheWatchGoesOn(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "one\n")
	f := &statDenied{FS: local.New()}
	svc := wsfiles.New(f, wsfiles.Config{Poll: 5 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	changes, err := svc.Watch(ctx, root, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	next := func(what string) {
		t.Helper()
		select {
		case _, ok := <-changes:
			if !ok {
				t.Fatalf("the watch ended instead of reporting %s", what)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s was never reported", what)
		}
	}
	f.denied.Store(true)
	next("the refused Stat")
	if err := os.Remove(filepath.Join(root, "a.txt")); err != nil {
		t.Fatal(err)
	}
	f.denied.Store(false)
	next("the removal")
}

// A page budget under one rune is refused by Validate, and a service built
// with one answers a rune over it with an explicit error, never more bytes
// than the budget; an ASCII line still pages within it.
func TestABudgetUnderOneRuneIsRefused(t *testing.T) {
	root := t.TempDir()
	write(t, root, "emoji.txt", "😀\n")
	write(t, root, "ascii.txt", "abcd\n")
	ctx := context.Background()
	for budget := int64(1); budget < utf8.UTFMax; budget++ {
		cfg := wsfiles.Config{MaxBytes: budget}
		if cfg.Validate() == nil {
			t.Errorf("Validate accepted maxBytes %d", budget)
		}
		svc := wsfiles.New(local.New(), cfg)
		page, err := svc.Text(ctx, root, "emoji.txt", 1, 0)
		wantCode(t, "a 4-byte rune on a small budget", err, fs.CodeTooLarge)
		if len(page.Lines) != 0 {
			t.Fatalf("budget %d answered %+v", budget, page)
		}
		page, err = svc.Text(ctx, root, "ascii.txt", 1, 0)
		if err != nil || len(page.Lines) != 1 || int64(len(page.Lines[0].Text)) > budget || !page.More {
			t.Fatalf("budget %d on ascii: %+v, %v", budget, page, err)
		}
	}
	for _, ok := range []int64{0, utf8.UTFMax} {
		if err := (wsfiles.Config{MaxBytes: ok}).Validate(); err != nil {
			t.Errorf("Validate refused maxBytes %d: %v", ok, err)
		}
	}
}

// rewriting rewrites the file it opens right after the provider read it, as a
// writer racing a streamed read.
type rewriting struct {
	fs.FS
	file, body string
}

func (r rewriting) Open(ctx context.Context, ref fs.Ref) (io.ReadCloser, fs.Info, error) {
	rc, info, err := r.FS.Open(ctx, ref)
	if err == nil && r.file != "" {
		err = os.WriteFile(r.file, []byte(r.body), 0o644)
	}
	return rc, info, err
}

// A file changed under a read is marked changed with the version it ended at,
// and its download carries no ETag; an undisturbed read is not marked.
func TestAChangeDuringAReadIsMarked(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "one\n")
	ctx := context.Background()
	plain := wsfiles.New(local.New(), wsfiles.Config{})
	still, err := plain.Text(ctx, root, "a.txt", 1, 0)
	if err != nil || still.Changed {
		t.Fatalf("an undisturbed read: %+v, %v", still, err)
	}
	if d, err := plain.Open(ctx, root, "a.txt"); err != nil || d.Changed || d.ETag == "" {
		t.Fatalf("an undisturbed download: %+v, %v", d, err)
	}

	racing := wsfiles.New(rewriting{FS: local.New(), file: filepath.Join(root, "a.txt"), body: "two, longer\n"}, wsfiles.Config{})
	page, err := racing.Text(ctx, root, "a.txt", 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !page.Changed || page.Lines[0].Text != "one" || page.Version == "" || page.Version == still.Version {
		t.Fatalf("a read raced by a write: %+v, want changed, the read's lines and the version it ended at", page)
	}
	// The download's writer writes other bytes than the read's: the file already
	// holds "two, longer\n", and rewriting it with the same bytes changes neither
	// its content nor its size, only perhaps its modification time, which a
	// coarse clock (Windows) can leave unchanged; such a download is rightly
	// not marked changed.
	racing = wsfiles.New(rewriting{FS: local.New(), file: filepath.Join(root, "a.txt"), body: "three, longest\n"}, wsfiles.Config{})
	d, err := racing.Open(ctx, root, "a.txt")
	if err != nil || !d.Changed || d.ETag != "" {
		t.Fatalf("a download raced by a write: %+v, %v", d, err)
	}
}

// statFailsAfterOpen opens and reads normally, then fails every Stat once the
// file was opened, as a provider that loses the file's metadata mid-read.
type statFailsAfterOpen struct {
	fs.FS
	opened *atomic.Bool
	err    error
}

func (f statFailsAfterOpen) Open(ctx context.Context, r fs.Ref) (io.ReadCloser, fs.Info, error) {
	f.opened.Store(true)
	return f.FS.Open(ctx, r)
}

func (f statFailsAfterOpen) Stat(ctx context.Context, r fs.Ref) (fs.Info, error) {
	if f.opened.Load() {
		return fs.Info{}, f.err
	}
	return f.FS.Stat(ctx, r)
}

// A read whose closing Stat fails is an error, not an answer that looks
// verified: a coded failure keeps its code, any other is fs/io.
func TestAFailedCheckAfterAReadIsAnError(t *testing.T) {
	root := t.TempDir()
	write(t, root, "a.txt", "one\n")
	ctx := context.Background()
	for _, c := range []struct {
		err  error
		code herr.Reason
	}{
		{herr.Newf(fs.CodePermission, "denied"), fs.CodePermission},
		{io.ErrUnexpectedEOF, fs.CodeIO},
		{context.Canceled, fs.CodeIO},
	} {
		svc := wsfiles.New(statFailsAfterOpen{FS: local.New(), opened: &atomic.Bool{}, err: c.err}, wsfiles.Config{})
		page, err := svc.Text(ctx, root, "a.txt", 1, 0)
		wantCode(t, "a preview whose check failed", err, c.code)
		if len(page.Lines) != 0 || page.Version != "" {
			t.Fatalf("a preview whose check failed answered %+v", page)
		}
		svc = wsfiles.New(statFailsAfterOpen{FS: local.New(), opened: &atomic.Bool{}, err: c.err}, wsfiles.Config{})
		d, err := svc.Open(ctx, root, "a.txt")
		wantCode(t, "a download whose check failed", err, c.code)
		if d.ETag != "" || d.Body != nil {
			t.Fatalf("a download whose check failed answered %+v", d)
		}
	}
}

package launcher

import (
	"io/fs"
	"maps"
	"slices"
	"testing"
	"testing/fstest"
)

// brokenFS answers fail[name] where name is opened.
type brokenFS struct {
	fstest.MapFS
	fail map[string]error
}

func (b brokenFS) Open(name string) (fs.File, error) {
	if err := b.fail[name]; err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return b.MapFS.Open(name)
}

func (b brokenFS) ReadFile(name string) ([]byte, error) {
	if err := b.fail[name]; err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return b.MapFS.ReadFile(name)
}

func (b brokenFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if err := b.fail[name]; err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return b.MapFS.ReadDir(name)
}

func TestSaved(t *testing.T) {
	const zip = "PK-content"
	file := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	base := fstest.MapFS{"Default/Cookies": file("0123456789"), "Default/Reporting and NEL": file("x"), "Lock": {Data: []byte("0123456789"), Mode: fs.ModeSymlink}}
	with := func(more fstest.MapFS) fstest.MapFS {
		all := maps.Clone(base)
		maps.Copy(all, more)
		return all
	}
	for _, c := range []struct {
		name  string
		fs    fstest.MapFS
		fail  map[string]error
		want  []string
		fails bool
	}{
		{name: "nothing saved", fs: base},
		{name: "by name, part and content", fs: with(fstest.MapFS{"a/Report.zip": file(""), "b/1.crdownload": file(""), "c/f_0001": file(zip)}),
			want: []string{"a/Report.zip", "b/1.crdownload", "c/f_0001"}},
		{name: "file gone meanwhile", fs: base, fail: map[string]error{"Default/Cookies": fs.ErrNotExist}},
		{name: "directory gone meanwhile", fs: base, fail: map[string]error{"Default": fs.ErrNotExist}},
		{name: "file unreadable", fs: base, fail: map[string]error{"Default/Cookies": fs.ErrPermission}, fails: true},
		{name: "directory unreadable", fs: base, fail: map[string]error{"Default": fs.ErrPermission}, fails: true},
		{name: "root missing", fs: base, fail: map[string]error{".": fs.ErrNotExist}, fails: true},
		{name: "no file", fs: fstest.MapFS{"Default": {Mode: fs.ModeDir}}, fails: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := saved(brokenFS{c.fs, c.fail}, "report.zip", []byte(zip))
			if (err != nil) != c.fails || (!c.fails && !slices.Equal(got, c.want)) {
				t.Errorf("saved %q, %v; want %q, an error %v", got, err, c.want, c.fails)
			}
		})
	}
}

// A profile whose owner cannot be read is still a profile, and a directory that
// cannot be read is not an empty one.
func TestProfiles(t *testing.T) {
	const owner = "/dsh-owner.json"
	run := fstest.MapFS{
		"browser-cdp-1/p-1" + owner: {Data: []byte(`{"pid":7}`)},
		"browser-cdp-1/p-2" + owner: {Data: []byte(`{"pid":`)},
		"browser-cdp-1/p-3" + owner: {Data: []byte(`{"pid":9}`)},
		"browser-cdp-2/p-4/Default": {},
		"other/p-5" + owner:         {Data: []byte(`{"pid":8}`)},
	}
	got, err := profiles(brokenFS{run, map[string]error{"browser-cdp-1/p-3" + owner: fs.ErrPermission}})
	want := map[string]int{"browser-cdp-1/p-1": 7, "browser-cdp-1/p-2": 0, "browser-cdp-1/p-3": 0, "browser-cdp-2/p-4": 0}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("profiles %v, %v; want %v", got, err, want)
	}
	if got, err := profiles(brokenFS{run, map[string]error{".": fs.ErrNotExist}}); err != nil || len(got) != 0 {
		t.Errorf("with no run directory: %v, %v", got, err)
	}
	for _, dir := range []string{".", "browser-cdp-1"} {
		if got, err := profiles(brokenFS{run, map[string]error{dir: fs.ErrPermission}}); err == nil {
			t.Errorf("with %s unreadable: %v and no error", dir, got)
		}
	}
}

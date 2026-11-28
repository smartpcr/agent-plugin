package local_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var bg = context.Background()

func mkdir(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func newBrowser(t *testing.T, roots ...string) *local.Browser {
	t.Helper()
	b, err := local.New(local.Options{Config: dirbrowse.Config{Roots: roots}})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func resolved(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// dirLink makes a directory link at name to target: a symlink, or on Windows,
// where that needs a privilege, a junction. It skips the test when neither works.
func dirLink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err == nil {
		return
	}
	if runtime.GOOS == "windows" {
		out, err := exec.Command("cmd", "/c", "mklink", "/J", name, target).CombinedOutput()
		if err == nil {
			return
		}
		t.Skipf("no directory link: %v %s", err, out)
	}
	t.Skip("no directory link")
}

// TC-06s: a symlink out of the root and root/../outside are both outside the
// roots, and Create(root, "new") makes the directory on disk.
//
//dsh:test DH-T-HOST-25
func TestSymlinkAndDotDotEscapeRefused(t *testing.T) {
	base := t.TempDir()
	root := mkdir(t, filepath.Join(base, "root"))
	outside := mkdir(t, filepath.Join(base, "outside"))
	mkdir(t, filepath.Join(outside, "secret"))
	link := filepath.Join(root, "link")
	dirLink(t, outside, link)
	b := newBrowser(t, root)

	for _, p := range []string{link, root + string(filepath.Separator) + ".." + string(filepath.Separator) + "outside", filepath.Join(link, "secret")} {
		if _, err := b.List(bg, p, dirbrowse.Window{}); herr.Kind(err) != dirbrowse.ReasonOutsideRoots {
			t.Errorf("List(%s) = %v, want %s", p, err, dirbrowse.ReasonOutsideRoots)
		}
		if _, err := b.Create(bg, p, "x"); herr.Kind(err) != dirbrowse.ReasonOutsideRoots {
			t.Errorf("Create(%s) = %v, want %s", p, err, dirbrowse.ReasonOutsideRoots)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "x")); !os.IsNotExist(err) {
		t.Errorf("a refused Create wrote outside the root: %v", err)
	}

	made, err := b.Create(bg, root, "new")
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(root, "new")); err != nil || !st.IsDir() {
		t.Fatalf("new is not a directory on disk: %v", err)
	}
	if made != filepath.Join(resolved(t, root), "new") {
		t.Errorf("Create returned %s", made)
	}

	// The root lists the new directory and not the escaping link.
	l, err := b.List(bg, root, dirbrowse.Window{})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Entries) != 1 || l.Entries[0].Name != "new" || l.Entries[0].Path != made || l.Parent != "" {
		t.Errorf("listing = %+v", l)
	}
}

// Create refuses an existing name, a name with a separator and the dot names; a
// missing parent is not found; a relative path is invalid.
//
//dsh:test DH-T-HOST-26
func TestCreateRefusals(t *testing.T) {
	root := mkdir(t, filepath.Join(t.TempDir(), "root"))
	mkdir(t, filepath.Join(root, "taken"))
	b := newBrowser(t, root)
	for _, tc := range []struct {
		name string
		want herr.Reason
	}{
		{"taken", dirbrowse.ReasonExists},
		{"a/b", dirbrowse.ReasonInvalid},
		{"a" + string(filepath.Separator) + "b", dirbrowse.ReasonInvalid},
		{"", dirbrowse.ReasonInvalid},
		{".", dirbrowse.ReasonInvalid},
		{"..", dirbrowse.ReasonInvalid},
	} {
		if _, err := b.Create(bg, root, tc.name); herr.Kind(err) != tc.want {
			t.Errorf("Create(%q) = %v, want %s", tc.name, err, tc.want)
		}
	}
	if _, err := b.Create(bg, filepath.Join(root, "missing"), "x"); herr.Kind(err) != dirbrowse.ReasonNotFound {
		t.Errorf("missing parent: %v", err)
	}
	if _, err := b.List(bg, "relative", dirbrowse.Window{}); herr.Kind(err) != dirbrowse.ReasonInvalid {
		t.Errorf("relative path: %v", err)
	}
	if _, err := b.List(bg, filepath.Join(root, "missing"), dirbrowse.Window{}); herr.Kind(err) != dirbrowse.ReasonNotFound {
		t.Errorf("missing path: %v", err)
	}
}

// "" is the roots level; a nested listing carries its parent and the ancestor
// chain from the root; a workspace root is served from the moment it is listed.
//
//dsh:test DH-T-HOST-26
func TestRootsLevelAndAncestors(t *testing.T) {
	base := t.TempDir()
	a := mkdir(t, filepath.Join(base, "a"))
	deep := mkdir(t, filepath.Join(a, "x", "y"))
	ws := mkdir(t, filepath.Join(base, "ws"))
	var workspaces []string
	b, err := local.New(local.Options{Config: dirbrowse.Config{Roots: []string{a, filepath.Join(base, "gone")}},
		Workspaces: func(context.Context) ([]string, error) { return workspaces, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Roots(); !slices.Equal(got, []string{resolved(t, a)}) {
		t.Errorf("roots = %v", got)
	}
	if _, err := b.List(bg, ws, dirbrowse.Window{}); herr.Kind(err) != dirbrowse.ReasonOutsideRoots {
		t.Errorf("unregistered workspace: %v", err)
	}
	workspaces = []string{ws}
	top, err := b.List(bg, "", dirbrowse.Window{})
	if err != nil || len(top.Entries) != 2 || top.Path != "" {
		t.Fatalf("roots level = %+v %v", top, err)
	}
	if _, err := b.List(bg, ws, dirbrowse.Window{}); err != nil {
		t.Errorf("registered workspace: %v", err)
	}
	l, err := b.List(bg, deep, dirbrowse.Window{})
	if err != nil {
		t.Fatal(err)
	}
	ra := resolved(t, a)
	if l.Parent != filepath.Join(ra, "x") || !slices.Equal(l.Ancestors, []string{ra, filepath.Join(ra, "x")}) {
		t.Errorf("parent %s, ancestors %v", l.Parent, l.Ancestors)
	}
	if _, err := local.New(local.Options{Config: dirbrowse.Config{Roots: []string{"relative"}}}); herr.Kind(err) != dirbrowse.ReasonInvalid {
		t.Errorf("relative root: %v", err)
	}
}

// A link outside every root that points into one is refused by the fence as
// written, before its target is looked at; a configured root that is itself a
// link is still reached through its own path and through its target's.
//
//dsh:test DH-T-HOST-25
func TestOutsideLinkIntoARootRefused(t *testing.T) {
	base := t.TempDir()
	root := mkdir(t, filepath.Join(base, "root"))
	mkdir(t, filepath.Join(root, "sub"))
	outside := mkdir(t, filepath.Join(base, "outside"))
	in := filepath.Join(outside, "in")
	dirLink(t, filepath.Join(root, "sub"), in)
	b := newBrowser(t, root)
	for _, p := range []string{in, filepath.Join(in, ".")} {
		if _, err := b.List(bg, p, dirbrowse.Window{}); herr.Kind(err) != dirbrowse.ReasonOutsideRoots {
			t.Errorf("List(%s) = %v, want %s", p, err, dirbrowse.ReasonOutsideRoots)
		}
		if _, err := b.Create(bg, p, "x"); herr.Kind(err) != dirbrowse.ReasonOutsideRoots {
			t.Errorf("Create(%s) = %v, want %s", p, err, dirbrowse.ReasonOutsideRoots)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "sub", "x")); !os.IsNotExist(err) {
		t.Errorf("a refused Create wrote through the link: %v", err)
	}

	real := mkdir(t, filepath.Join(base, "real"))
	mkdir(t, filepath.Join(real, "kid"))
	linkRoot := filepath.Join(base, "linkroot")
	dirLink(t, real, linkRoot)
	lb := newBrowser(t, linkRoot)
	for _, p := range []string{linkRoot, filepath.Join(linkRoot, "kid"), filepath.Join(resolved(t, real), "kid")} {
		if _, err := lb.List(bg, p, dirbrowse.Window{}); err != nil {
			t.Errorf("List(%s) under a link root: %v", p, err)
		}
	}
}

// An offset near math.MaxInt is past the end of a directory and of the roots
// level; neither panics nor reports more.
//
//dsh:test DH-T-HOST-25
func TestHugeOffsetIsAnEmptyPage(t *testing.T) {
	root := mkdir(t, filepath.Join(t.TempDir(), "root"))
	mkdir(t, filepath.Join(root, "a"))
	b := newBrowser(t, root)
	for _, p := range []string{root, ""} {
		for _, off := range []int{math.MaxInt, math.MaxInt - 1} {
			l, err := b.List(bg, p, dirbrowse.Window{Offset: off, Limit: 10})
			if err != nil || len(l.Entries) != 0 || l.More {
				t.Errorf("List(%q, offset %d) = %+v %v", p, off, l, err)
			}
		}
	}

	// A configured maximum of math.MaxInt lets the limit saturate the window's
	// end from a small offset; the directory and the roots level still list.
	big, err := local.New(local.Options{Config: dirbrowse.Config{MaxEntries: math.MaxInt, Roots: []string{root}}})
	if err != nil {
		t.Fatal(err)
	}
	mkdir(t, filepath.Join(root, "b"))
	for _, tc := range []struct {
		path string
		off  int
		want []string
	}{
		{root, 0, []string{"a", "b"}},
		{root, 1, []string{"b"}},
		{"", 0, []string{resolved(t, root)}},
	} {
		l, err := big.List(bg, tc.path, dirbrowse.Window{Offset: tc.off, Limit: math.MaxInt})
		var names []string
		for _, e := range l.Entries {
			names = append(names, e.Name)
		}
		if err != nil || l.More || l.Window.Limit != math.MaxInt || !slices.Equal(names, tc.want) {
			t.Errorf("List(%q, offset %d) = %v more=%v window %+v %v, want %v", tc.path, tc.off, names, l.More, l.Window, err, tc.want)
		}
	}
}

// A failing workspace registry fails List, Create and the roots level instead of
// shrinking the roots, so a registered workspace never reads as outside the
// roots; Roots, which has no error, reports it through Warn and is empty.
//
//dsh:test DH-T-HOST-26
func TestWorkspaceRegistryFailureSurfaces(t *testing.T) {
	root := mkdir(t, filepath.Join(t.TempDir(), "root"))
	boom := errors.New("registry unavailable")
	var warned []string
	b, err := local.New(local.Options{Config: dirbrowse.Config{Roots: []string{root}},
		Workspaces: func(context.Context) ([]string, error) { return nil, boom },
		Warn:       func(f string, a ...any) { warned = append(warned, fmt.Sprintf(f, a...)) }})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", root} {
		if _, err := b.List(bg, p, dirbrowse.Window{}); !errors.Is(err, boom) {
			t.Errorf("List(%q) = %v, want the registry's error", p, err)
		}
	}
	if _, err := b.Create(bg, root, "x"); !errors.Is(err, boom) {
		t.Errorf("Create = %v, want the registry's error", err)
	}
	if got := b.Roots(); len(got) != 0 || len(warned) != 1 || !strings.Contains(warned[0], boom.Error()) {
		t.Errorf("Roots = %v, warned %q", got, warned)
	}
}

// A root that cannot be read is denied, never outside the roots and never
// silently dropped: on Unix its parent is made untraversable, so resolving the
// root itself fails; on Windows a deny entry refuses opening it.
//
//dsh:test DH-T-HOST-26
func TestDeniedRootIsDenied(t *testing.T) {
	base := t.TempDir()
	parent := mkdir(t, filepath.Join(base, "parent"))
	root := mkdir(t, filepath.Join(parent, "root"))
	other := mkdir(t, filepath.Join(base, "other"))
	b := newBrowser(t, root, other)
	deny(t, parent, root)
	if _, err := b.List(bg, root, dirbrowse.Window{}); herr.Kind(err) != dirbrowse.ReasonDenied {
		t.Errorf("List(root) = %v, want %s", err, dirbrowse.ReasonDenied)
	}
	if _, err := b.Create(bg, root, "x"); herr.Kind(err) != dirbrowse.ReasonDenied {
		t.Errorf("Create(root) = %v, want %s", err, dirbrowse.ReasonDenied)
	}
	if runtime.GOOS != "windows" {
		if _, err := b.List(bg, "", dirbrowse.Window{}); herr.Kind(err) != dirbrowse.ReasonDenied {
			t.Errorf("roots level = %v, want %s", err, dirbrowse.ReasonDenied)
		}
	}
}

// deny takes the caller's access away: on Unix from parent (no search, so
// nothing under it resolves), on Windows from root. It is restored at cleanup.
func deny(t *testing.T, parent, root string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("icacls", root, "/deny", "*S-1-1-0:(F)").CombinedOutput(); err != nil {
			t.Skipf("icacls deny: %v %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("icacls", root, "/remove:d", "*S-1-1-0").Run() })
		return
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
}

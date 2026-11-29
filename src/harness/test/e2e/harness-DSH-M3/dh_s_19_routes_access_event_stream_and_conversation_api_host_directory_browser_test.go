//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cucumber/godog"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse"
	"github.com/smartpcr/agent-plugin/src/harness/internal/host/dirbrowse/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

var hdbBG = context.Background()

// hdbOuterT is the test running the suite; scenario temp dirs come from it.
var hdbOuterT *testing.T

type hdbState struct {
	// Window is bounded and sorted.
	fsys    fstest.MapFS
	dirs    []string
	window  dirbrowse.Window
	entries []dirbrowse.Entry
	more    bool
	scanErr error

	// Symlink and dot-dot escape refused.
	root, outside, link string
	linkKind            string
	browser             *local.Browser
	refusals            map[string]error
}

// ---------------------------------------------------------------- Given

// mapFS plants 300 entries: 200 directories whose names alternate letter case
// (so byte order and case-folded order differ) and 100 regular files between them.
func (s *hdbState) mapFS(n int) error {
	if n != 300 {
		return fmt.Errorf("the fixture is built for 300 entries, not %d", n)
	}
	s.fsys = fstest.MapFS{}
	for i := 0; i < 200; i++ {
		l := rune('a' + i%26)
		if i%2 == 1 {
			l -= 'a' - 'A'
		}
		name := fmt.Sprintf("%c-dir-%03d", l, i)
		s.fsys[name] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
		s.dirs = append(s.dirs, name)
	}
	for i := 0; i < 100; i++ {
		l := rune('a' + (i*7)%26)
		if i%3 == 0 {
			l -= 'a' - 'A'
		}
		s.fsys[fmt.Sprintf("%c-file-%03d.txt", l, i)] = &fstest.MapFile{Data: []byte("x"), Mode: 0o644}
	}
	if len(s.fsys) != 300 {
		return fmt.Errorf("planted %d entries, want 300", len(s.fsys))
	}
	return nil
}

// dirLink makes a directory link at name to target: a symlink, or on Windows,
// where that needs a privilege, a junction. Unlike the unit test it never skips:
// a missing link means service:tempfs could not be provisioned.
func hdbDirLink(target, name string) (string, error) {
	serr := os.Symlink(target, name)
	if serr == nil {
		return "symlink", nil
	}
	if runtime.GOOS == "windows" {
		out, err := exec.Command("cmd", "/c", "mklink", "/J", name, target).CombinedOutput()
		if err == nil {
			return "junction", nil
		}
		return "", fmt.Errorf("no directory link: symlink %v; junction %v %s", serr, err, out)
	}
	return "", fmt.Errorf("no directory link: %w", serr)
}

func (s *hdbState) tempRootWithLink() error {
	base := hdbOuterT.TempDir()
	s.root = filepath.Join(base, "root")
	s.outside = filepath.Join(base, "outside")
	for _, d := range []string{s.root, s.outside, filepath.Join(s.outside, "secret")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	s.link = filepath.Join(s.root, "link")
	kind, err := hdbDirLink(s.outside, s.link)
	if err != nil {
		return err
	}
	s.linkKind = kind
	hdbOuterT.Logf("service:tempfs directory link is a %s", kind)
	b, err := local.New(local.Options{Config: dirbrowse.Config{Roots: []string{s.root}}})
	if err != nil {
		return fmt.Errorf("new browser: %w", err)
	}
	s.browser = b
	return nil
}

// ----------------------------------------------------------------- When

func (s *hdbState) listWindow(limit, offset int) error {
	s.window = dirbrowse.Window{Offset: offset, Limit: limit}.Bounded(dirbrowse.DefaultMaxEntries)
	if s.window.Limit != limit || s.window.Offset != offset {
		return fmt.Errorf("bounded window is %+v, want offset %d limit %d", s.window, offset, limit)
	}
	s.entries, s.more, s.scanErr = dirbrowse.Scan(hdbBG, s.fsys, ".", s.window)
	return s.scanErr
}

func (s *hdbState) listEscapes() error {
	sep := string(filepath.Separator)
	s.refusals = map[string]error{}
	for _, p := range []string{s.link, s.root + sep + ".." + sep + "outside"} {
		l, err := s.browser.List(hdbBG, p, dirbrowse.Window{})
		if err == nil {
			s.refusals[p] = fmt.Errorf("listed %d entries: %+v", len(l.Entries), l)
			continue
		}
		s.refusals[p] = err
	}
	return nil
}

// ----------------------------------------------------------------- Then

func (s *hdbState) directoriesInFoldedOrder(n int) error {
	if len(s.entries) != n {
		return fmt.Errorf("%d entries, want %d", len(s.entries), n)
	}
	want := slices.Clone(s.dirs)
	slices.SortFunc(want, func(a, b string) int {
		if c := strings.Compare(strings.ToLower(a), strings.ToLower(b)); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	bytewise := slices.Clone(s.dirs)
	slices.Sort(bytewise)
	if slices.Equal(want[50:150], bytewise[50:150]) {
		return errors.New("the fixture does not tell case-folded order from byte order")
	}
	want = want[s.window.Offset:s.window.End()]
	for i, e := range s.entries {
		if !strings.Contains(e.Name, "-dir-") {
			return fmt.Errorf("entry %d %q is not a directory", i, e.Name)
		}
		if e.Name != want[i] {
			return fmt.Errorf("entry %d is %q, want %q (case-folded order)", i, e.Name, want[i])
		}
	}
	return nil
}

func (s *hdbState) moreMarker() error {
	if !s.more {
		return fmt.Errorf("no More marker after window %+v of %d directories", s.window, len(s.dirs))
	}
	return nil
}

func (s *hdbState) bothOutsideRoots() error {
	if len(s.refusals) != 2 {
		return fmt.Errorf("%d paths listed, want 2", len(s.refusals))
	}
	for p, err := range s.refusals {
		if got := herr.Kind(err); got != dirbrowse.ReasonOutsideRoots {
			return fmt.Errorf("List(%s) via %s = %v (reason %q), want %s", p, s.linkKind, err, got, dirbrowse.ReasonOutsideRoots)
		}
	}
	return nil
}

func (s *hdbState) createOnDisk(name string) error {
	made, err := s.browser.Create(hdbBG, s.root, name)
	if err != nil {
		return fmt.Errorf("Create(%s, %q): %w", s.root, name, err)
	}
	st, err := os.Stat(filepath.Join(s.root, name))
	if err != nil {
		return fmt.Errorf("%s is not on disk: %w", name, err)
	}
	if !st.IsDir() {
		return fmt.Errorf("%s on disk is not a directory", name)
	}
	real, err := filepath.EvalSymlinks(s.root)
	if err != nil {
		return err
	}
	if made != filepath.Join(real, name) {
		return fmt.Errorf("Create returned %s, want %s", made, filepath.Join(real, name))
	}
	if _, err := os.Stat(filepath.Join(s.outside, name)); !os.IsNotExist(err) {
		return fmt.Errorf("Create wrote outside the root: %v", err)
	}
	l, err := s.browser.List(hdbBG, s.root, dirbrowse.Window{})
	if err != nil {
		return fmt.Errorf("List(root): %w", err)
	}
	if len(l.Entries) != 1 || l.Entries[0].Name != name || l.Entries[0].Path != made {
		return fmt.Errorf("root lists %+v, want only %s (not the escaping link)", l.Entries, name)
	}
	return nil
}

func InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_host_directory_browser(ctx *godog.ScenarioContext) {
	var s *hdbState
	ctx.Before(func(c context.Context, _ *godog.Scenario) (context.Context, error) {
		if hdbOuterT == nil {
			return c, errors.New("no outer *testing.T; run through TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_host_directory_browser")
		}
		s = &hdbState{}
		return c, nil
	})

	ctx.Step(`^an fstest\.MapFS with (\d+) entries mixing files and directories$`, func(n int) error { return s.mapFS(n) })
	ctx.Step(`^List asks for a window of (\d+) from offset (\d+)$`, func(limit, offset int) error { return s.listWindow(limit, offset) })
	ctx.Step(`^it returns (\d+) directory entries in case-folded order$`, func(n int) error { return s.directoriesInFoldedOrder(n) })
	ctx.Step(`^the listing carries a More marker$`, func() error { return s.moreMarker() })
	ctx.Step(`^a root in a temp dir containing a directory link to an outside directory$`, func() error { return s.tempRootWithLink() })
	ctx.Step(`^List is called on the link and on root/\.\./outside$`, func() error { return s.listEscapes() })
	ctx.Step(`^both return dirbrowse/outside-roots$`, func() error { return s.bothOutsideRoots() })
	ctx.Step(`^Create of "([^"]+)" under the root makes the directory on disk$`, func(name string) error { return s.createOnDisk(name) })
}

func TestE2E_dh_s_19_routes_access_event_stream_and_conversation_api_host_directory_browser(t *testing.T) {
	hdbOuterT = t
	t.Cleanup(func() { hdbOuterT = nil })
	suite := godog.TestSuite{
		ScenarioInitializer: InitializeScenario_dh_s_19_routes_access_event_stream_and_conversation_api_host_directory_browser,
		Options: &godog.Options{
			Format:   "pretty",
			Paths:    []string{"dh_s_19_routes_access_event_stream_and_conversation_api_host_directory_browser.feature"},
			TestingT: t,
			Strict:   true,
		},
	}
	if suite.Run() != 0 {
		t.Fatal("non-zero status returned, failed to run feature tests")
	}
}

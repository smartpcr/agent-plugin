//go:build scenario

package scenarios

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// host5Children is the size of the large directory: past the 1,000 the row names.
const host5Children = 1001

// TestChooseADirectoryAtTheMachineAndAwayFromIt is DH-E-HOST-5 (Stage 11.2,
// step 58.3; M5-ENV-7): a directory of the host machine is chosen in a browser
// at the machine, and in one on another machine through SSH.
//
// Given a directory with a hidden child (dot-named, and attribute-hidden on
// Windows), a link to a directory and a child with more than 1,000 children;
// on Windows a directory on a second drive. When the owner browses to it,
// crossing drives on Windows, and creates a child, locally and then in the
// second machine's browser over a forwarded port. Then each listing matches
// the file system, flags the hidden entries and says the large level is
// incomplete, and each created directory exists.
//
// TEC-3 preflight: chromium (browser.Require's checks) and
// second-machine-browser (its browser loads the host's sign-in page). An input
// the run lacks records "dropped (environment unavailable: <service>)", a
// failing check "fail (preflight: <service>)"; neither skips.
//
// Cleanup: DSH_SCENARIO_HOST5_CLEANUP (over {keep}) ends the second machine's
// SSH session. Every directory the run browses or creates is under a directory
// of its own (scenario.S), the one on the second drive too, and is removed with
// it; nothing else in DSH_SCENARIO_HOST5_DRIVE is touched.
//
// Inputs: DSH_BROWSER, DSH_SCENARIO_HOST2_BROWSER, DSH_SCENARIO_M5_SSH_HOST,
// DSH_SCENARIO_HOST5_CLEANUP and, on Windows, DSH_SCENARIO_HOST5_DRIVE (an
// existing directory on a second drive).
//
//dsh:scenario DH-E-HOST-5
func TestChooseADirectoryAtTheMachineAndAwayFromIt(t *testing.T) {
	scenario.Run(t, "DH-E-HOST-5", scenario.Needs{Bin: true, Deadline: 30 * time.Minute}, func(s *scenario.S) {
		m5Cleanup(t, s, "DSH_SCENARIO_HOST5_CLEANUP", "ends the second machine's SSH session; {keep} is true when the scenario failed")
		drive := m5Chromium(t, s)
		remote := m5SecondMachine(t, s)

		root := realDir(t, s.Workspace)
		hidden := host5Tree(t, root)
		roots := []string{root}
		if runtime.GOOS == "windows" {
			second := realDir(t, s.TempDirIn(need(t, "DSH_SCENARIO_HOST5_DRIVE", "an existing directory on a second drive")))
			if samePath(filepath.VolumeName(second), filepath.VolumeName(root)) {
				t.Fatalf("DSH_SCENARIO_HOST5_DRIVE %s is on the drive of %s", second, root)
			}
			roots = append(roots, second)
		}
		layer := chooserRoots(t, roots...)

		h, origin := m5Launch(t, s, drive, nil, writeLayer(t, layer))
		host5Browse(t, drive, origin, roots, hidden, "made-here")
		stopHost(t, h)

		origin = m5OverSSH(t, s, remote, writeLayer(t, s19NoOpen+layer))
		host5Browse(t, remote, origin, roots, hidden, "made-away")
	})
}

// host5Tree fills root and returns its hidden children.
func host5Tree(t *testing.T, root string) []string {
	t.Helper()
	mkdir := func(elem ...string) string {
		dir := filepath.Join(append([]string{root}, elem...)...)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	hidden := []string{mkdir(".hidden")}
	target := mkdir("plain")
	link := filepath.Join(root, "link")
	if runtime.GOOS == "windows" {
		attr := mkdir("attribute-hidden")
		hidden = append(hidden, attr)
		if out, err := shell(t, fmt.Sprintf(`attrib +h "%s" && mklink /J "%s" "%s"`, attr, link, target)); err != nil {
			t.Fatalf("hiding a directory and linking one: %v\n%s", err, out)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for i := range host5Children {
		mkdir("large", fmt.Sprintf("child-%04d", i))
	}
	return hidden
}

// host5Browse browses every root in c and creates the directory name in each.
func host5Browse(t *testing.T, c *chromium, origin string, roots, hidden []string, name string) {
	t.Helper()
	top, _ := chooserLevel(t, c, origin, "")
	for _, root := range roots {
		if _, ok := lists(top, root); !ok {
			t.Errorf("the roots level %+v lacks %s", top, root)
		}
	}
	root := roots[0]
	got, _ := chooserLevel(t, c, origin, root)
	want, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Errorf("%s lists %d folders %+v, the file system %d", root, len(got), got, len(want))
	}
	for _, e := range want {
		path := filepath.Join(root, e.Name())
		f, ok := lists(got, path)
		isHidden := false
		for _, h := range hidden {
			isHidden = isHidden || samePath(h, path)
		}
		if !ok || f.Hidden != isHidden {
			t.Errorf("%s: listed %v, flagged hidden %v; want hidden %v", path, ok, f.Hidden, isHidden)
		}
	}
	if large, windows := chooserLevel(t, c, origin, filepath.Join(root, "large")); windows < 2 || len(large) != host5Children {
		t.Errorf("the large level came in %d windows holding %d folders, want more than one window and %d", windows, len(large), host5Children)
	}
	for _, r := range roots {
		chooserCreate(t, c, origin, r, name)
	}
}

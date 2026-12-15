//go:build windows

package fsprovider_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/fsprovider"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
)

// On Windows, where a symbolic link needs a privilege the lane may lack, a
// directory junction is the link that leaves the project: a project skill
// directory that is a junction to a directory outside the project root is
// refused with fs/sandbox-denied, and its siblings still list.
//
//dsh:test DH-T-CONTEXT-20
func TestAJunctionOutOfTheProjectIsRefused(t *testing.T) {
	project, wd, _ := homes(t)
	outside := t.TempDir()
	put(t, filepath.Join(outside, "SKILL.md"), skillMD("outside"))
	skills := filepath.Join(project, ".agents", "skills")
	put(t, filepath.Join(skills, "lint.md"), skillMD("project lint"))
	link := filepath.Join(skills, "escape")
	if out, err := exec.Command(`C:\Windows\System32\cmd.exe`, "/d", "/c", "mklink", "/J", link, outside).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
	cfg := fsprovider.Default()
	cfg.IncludeUserRoots = false
	r := registry(t, cfg)

	cat, err := r.Snapshot(context.Background(), skill.View{Dir: wd})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(cat.Skipped, func(s skill.Skipped) bool { return s.Name == "escape" })
	if i < 0 || !strings.HasPrefix(cat.Skipped[i].Reason, string(fs.CodeSandboxDenied)) || cat.Skipped[i].Transient {
		t.Fatalf("a junction out of the project was not refused: %+v", cat.Skipped)
	}
	if _, ok := cat.Lookup("escape"); ok {
		t.Fatal("the skill behind the junction was listed")
	}
	if _, ok := cat.Lookup("lint"); !ok {
		t.Fatalf("a sibling of the refused junction is missing: %+v", cat.Entries)
	}
}

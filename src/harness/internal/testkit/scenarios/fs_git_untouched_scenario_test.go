//go:build scenario

package scenarios

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// TestTurnChangesLeaveTheRepositoryUntouched is the DH-E-FS-4 scenario
// (docs/harness/areas/filesystem.md; DH-D-FS-9; run in DH-S-27 step 27.8): a turn
// that changes files with real Git underneath leaves the user's repository as it
// was.
//
// Given the built dsh, real git and git-lfs, a scratch home whose headless
// profile layer (DSH_SCENARIO_FS4_LAYER) selects a real model, and four scratch
// directories: a plain repository, one with core.splitIndex on, one using git-lfs
// with a tracked large file (each with ignored.log in its .gitignore), and one
// that is not a repository; a hash listing of each .git (guardRepository),
// When in each directory one dsh headless turn changes README.md with edit, adds
// patched.txt with apply_patch, and with a shell command copies a file above
// the text tools' 32 MiB maxFileBytes to large.dat and writes ignored.log; the
// session's history is then read twice, each time by a fresh host (a restart),
// Then each .git hashes the same as before (no new sharedindex.* and nothing new
// under .git/lfs); the workspace/changes summary lists the tool changes (source
// tool) and the shell change (source other) with git or manifest coverage in a
// repository and manifest coverage, uncompared, outside one; the restarted host
// serves the same summary and hunks reference; and no dsh-changes-* scratch
// directory the run made is left once the session closed.
// Cleanup: each guard lists .git, the work tree and the home again and logs the
// differences as evidence; scenario.Run removes the directories and the home.
//
// Inputs: DSH_SCENARIO_FS4_LAYER, a layer template file ({workspace}) on a real
// model that can call edit, apply_patch and the shell.
//
//dsh:scenario DH-E-FS-4
func TestTurnChangesLeaveTheRepositoryUntouched(t *testing.T) {
	scenario.Run(t, "DH-E-FS-4", scenario.Needs{
		Bin: true, Deadline: 60 * time.Minute,
		Env: []string{"DSH_SCENARIO_FS4_LAYER"}, Programs: []string{"git", "git-lfs"},
	}, func(s *scenario.S) {
		large := filepath.Join(s.TempDir(), "large.src")
		if err := os.WriteFile(large, bytes.Repeat([]byte("a line of a file above maxFileBytes\n"), (33<<20)/36+1), 0o644); err != nil {
			t.Fatal(err)
		}
		dirs := []struct {
			label, dir string
			repo       bool
		}{
			{"plain", s.Workspace, true},
			{"splitIndex", s.TempDir(), true},
			{"lfs", s.TempDir(), true},
			{"not a repository", s.TempDir(), false},
		}
		for _, d := range dirs {
			switch d.label {
			case "plain":
				scratchRepo(t, d.dir)
			case "splitIndex":
				scratchRepo(t, d.dir, "core.splitIndex", "true")
			case "lfs":
				scratchRepo(t, d.dir)
				git(t, d.dir, "lfs", "install", "--local")
				git(t, d.dir, "lfs", "track", "*.bin")
				writeFile(t, filepath.Join(d.dir, "tracked.bin"), bytes.Repeat([]byte{0x5a}, 2<<20))
				git(t, d.dir, "add", ".gitattributes", "tracked.bin")
				git(t, d.dir, "commit", "-q", "-m", "an lfs file")
			default:
				writeFile(t, filepath.Join(d.dir, "README.md"), []byte("a scratch directory of a guarded scenario\n"))
			}
			if d.repo {
				writeFile(t, filepath.Join(d.dir, ".gitignore"), []byte("ignored.log\n"))
				git(t, d.dir, "add", ".gitignore")
				git(t, d.dir, "commit", "-q", "-m", "ignore")
			}
		}

		env := []string{"DSH_HOME=" + s.Home}
		task := "In the current directory: (1) with your edit tool, change the word scratch in README.md to edited; " +
			"(2) with apply_patch, add a file patched.txt holding the line patched; " +
			"(3) with one shell command, copy the file " + large + " to large.dat here and write the line ignored to ignored.log. " +
			"Do not run git. Then answer done."
		for _, d := range dirs {
			label := "DH-E-FS-4 " + d.label
			guardRepository(t, s, label, d.dir, "README.md")
			profileLayer(t, s.Home, "headless", layerInput(t, "DSH_SCENARIO_FS4_LAYER", "a headless layer on a real model", map[string]string{"workspace": d.dir}))
			scratchBefore := changeScratches(t)
			r := dshAt(t, s, d.dir, 15*time.Minute, env, "headless", task)
			if r.code != 0 {
				t.Fatalf("%s: dsh headless exited %d\nstderr:\n%s", label, r.code, r.stderr)
			}
			if left := slices.DeleteFunc(changeScratches(t), func(p string) bool { return slices.Contains(scratchBefore, p) }); len(left) > 0 {
				t.Errorf("%s: the closed session left its change scratch directories: %v", label, left)
			}

			session := newestSession(t, s, s.Home)
			first := ofType(storedHistory(t, s, s.Home, session), fs4ChangesType)
			if len(first) == 0 {
				t.Fatalf("%s: the turn recorded no %s summary", label, fs4ChangesType)
			}
			p := changesOf(t, first[len(first)-1])
			t.Logf("evidence: %s summary: coverage %s, hunks %q, files %s", label, p.Coverage, p.Hunks, describeFiles(p.Files))
			switch {
			case d.repo && p.Coverage != "git" && p.Coverage != "manifest":
				t.Errorf("%s: coverage %q, want git or manifest (%s)", label, p.Coverage, p.Reason)
			case !d.repo && p.Coverage != "manifest":
				t.Errorf("%s: coverage %q outside a repository, want manifest (%s)", label, p.Coverage, p.Reason)
			}
			for path, source := range map[string]string{"README.md": "tool", "patched.txt": "tool", "large.dat": "other"} {
				i := slices.IndexFunc(p.Files, func(f fs4File) bool { return f.Path == path })
				switch {
				case i < 0:
					t.Errorf("%s: the summary does not list %s", label, path)
				case p.Files[i].Source != source:
					t.Errorf("%s: %s is listed from %q, want %q", label, path, p.Files[i].Source, source)
				case !d.repo && path == "large.dat" && !p.Files[i].Uncompared:
					t.Errorf("%s: the shell change outside a repository is listed with a comparison", label)
				}
			}

			again := ofType(storedHistory(t, s, s.Home, session), fs4ChangesType)
			if len(again) != len(first) {
				t.Errorf("%s: the restarted host serves %d summaries, want %d", label, len(again), len(first))
			}
			for i := range min(len(first), len(again)) {
				if first[i].Seq != again[i].Seq || !bytes.Equal(first[i].Data, again[i].Data) {
					t.Errorf("%s: summary seq %d differs after the restart:\n%s\n%s", label, first[i].Seq, first[i].Data, again[i].Data)
				}
			}
		}
	})
}

// dshAt is dshIn with dir, not the scenario's workspace, as dsh's working
// directory.
func dshAt(t *testing.T, s *scenario.S, dir string, within time.Duration, env []string, args ...string) dshRun {
	t.Helper()
	p := s.Program(env, append([]string{"--home", s.Home}, args...)...)
	p.Dir = dir
	h, err := launcher.Run(t, within, p)
	if err != nil {
		t.Fatalf("dsh %v in %s: %v within %s\nstdout:\n%s\nstderr:\n%s", args, dir, err, within, h.Stdout.String(), h.Stderr.String())
	}
	return dshRun{stdout: h.Stdout.String(), stderr: h.Stderr.String(), code: h.Process.ExitCode(), took: time.Since(h.Started)}
}

// changeScratches lists the change recorder's scratch directories
// (the change recorder's dsh-changes-* in the temporary directory).
func changeScratches(t *testing.T) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(os.TempDir(), "dsh-changes-*"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// fs4ChangesType is the changed-files summary event of DH-D-FS-9.
const fs4ChangesType = "workspace/changes"

// fs4Changes is the part of a workspace/changes payload (world/fs/changes
// Payload) the scenario reads; a scenario imports no internal package.
type fs4Changes struct {
	Coverage string    `json:"coverage"`
	Reason   string    `json:"reason"`
	Hunks    string    `json:"hunks"`
	Files    []fs4File `json:"files"`
}

// fs4File is one listed file of a summary.
type fs4File struct {
	Path       string `json:"path"`
	Status     string `json:"status"`
	Source     string `json:"source"`
	Uncompared bool   `json:"uncompared"`
}

// changesOf decodes a workspace/changes event.
func changesOf(t *testing.T, ev protocol.Event) fs4Changes {
	t.Helper()
	var p fs4Changes
	if err := json.Unmarshal(ev.Data, &p); err != nil {
		t.Fatalf("%s seq %d: %v\n%s", ev.Type, ev.Seq, err, ev.Data)
	}
	return p
}

// describeFiles is files as "path status source[ uncompared]" items.
func describeFiles(files []fs4File) string {
	var b strings.Builder
	for i, f := range files {
		if i > 0 {
			b.WriteString("; ")
		}
		fmt.Fprintf(&b, "%s %s %s", f.Path, f.Status, f.Source)
		if f.Uncompared {
			b.WriteString(" uncompared")
		}
	}
	return b.String()
}

// writeFile writes data to path or fails the scenario.
func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

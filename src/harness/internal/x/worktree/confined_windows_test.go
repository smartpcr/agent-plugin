package worktree_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/kv"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/winacl"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/x/worktree"
)

// realBackend confines the rig's Git under the real restricted tokens. The
// start-up probe and each start get a minute, as the operator may set: every Git
// run starts this test binary again as its stage, which on a loaded Windows host
// can pass the 5 s defaults (sandbox/launch-failed "wait for the stage").
func (r *rig) realBackend(t *testing.T) {
	t.Helper()
	must(kv.DBKey.Provide(r.root, kv.DB(r.st)))
	f := must(r.root.Use(local.Component, local.Config{ProbeTimeout: time.Minute, LaunchTimeout: time.Minute}))
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	r.box.Service = must(sandbox.ServiceKey.Get(r.root))
}

// A workspace-write session whose repository its owner prepared (`dsh sandbox
// prepare`) creates, leaves, enters and restores worktrees with every Git run
// under its own restricted token. A repository nobody prepared is refused.
func TestWorkspaceWriteUnderTheRealBackend(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	r.realBackend(t)
	r.res.Network = true // a restricted token cannot deny it
	h := r.session(t)
	_, err := r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"})
	wantReason(t, err, sandbox.CodeConsentDenied)

	j := must(winacl.Open(bg, r.st, winacl.System{}))
	must(j.Apply(bg, []winacl.Root{{Path: must(winacl.System{}.Canonical(r.repo)), Owner: winacl.OwnerRoot}}))
	r.box.before = func(p sandbox.Policy, argv []string) error {
		if p.Mode() != sandbox.WorkspaceWrite {
			t.Errorf("%q planned in %s", argv, p.Mode())
		}
		return nil
	}
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	if b, err := os.ReadFile(filepath.Join(p.Path, "a.txt")); err != nil || string(b) != "one\n" || r.at(t, h.ID()) != p.Path {
		t.Fatalf("the session is at %s, a.txt is %q: %v", r.at(t, h.ID()), b, err)
	}
	must(r.Exit(bg, h.ID()))
	must(r.Enter(bg, h.ID(), "tree"))
	must(r.Exit(bg, h.ID()))
	if err := r.Cleanup(bg, h.ID(), worktree.CauseArchive); err != nil || exists(p.Path) {
		t.Fatalf("archive: %v, present %v", err, exists(p.Path))
	}
	if got, err := r.Restore(bg, h.ID(), r.told[len(r.told)-1].Op); err != nil || !got.Completed || !exists(filepath.Join(p.Path, "a.txt")) {
		t.Fatalf("restore: %+v %v", got, err)
	}
	if s := git(t, p.Path, "status", "--porcelain"); s != "" {
		t.Fatalf("the restored checkout is dirty: %s", s)
	}

	// Its owner prepared the repository only, so a checkout somebody removed while
	// the session was in it comes back under that grant.
	must(r.Enter(bg, h.ID(), "tree"))
	if err := os.RemoveAll(p.Path); err != nil {
		t.Fatal(err)
	}
	gone := must(r.Removed(bg, h.ID()))
	if len(gone) != 1 {
		t.Fatalf("removed operations %+v, want one", gone)
	}
	if got, err := r.Restore(bg, h.ID(), gone[0].ID); err != nil || !got.Completed || !exists(filepath.Join(p.Path, "a.txt")) || r.at(t, h.ID()) != p.Path {
		t.Fatalf("restore from inside the removed checkout: %+v %v, the session at %s", got, err, r.at(t, h.ID()))
	}
	if err := os.RemoveAll(p.Path); err != nil {
		t.Fatal(err)
	}
	if err := r.res.SetMode(bg, h.ID(), sandbox.ReadOnly); err != nil {
		t.Fatal(err)
	}
	_, err = r.Restore(bg, h.ID(), gone[0].ID)
	wantReason(t, err, worktree.CodeOutsideRoots)
	if exists(p.Path) {
		t.Error("the refused restore left a directory behind")
	}
}

// Under the real restricted tokens a cleanup removes a clean checkout and names
// a dirty one, and leaves nothing it was granted behind.
func TestCleanupUnderTheRealBackend(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	r.realBackend(t)
	h := r.session(t)
	if err := r.res.SetMode(bg, h.ID(), sandbox.DangerFullAccess); err != nil {
		t.Fatal(err)
	}
	clean := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "clean"}))
	must(r.Exit(bg, h.ID()))
	dirty := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "dirty"}))
	file := filepath.Join(dirty.Path, "unsaved.txt")
	write(t, file, "not committed\n")
	r.box.before = func(p sandbox.Policy, argv []string) error {
		if p.Mode() == sandbox.DangerFullAccess {
			t.Errorf("%q planned unconfined", argv)
		}
		return nil
	}
	r.remove(t, h)
	ps := must(r.Pending(bg, h.ID()))
	if exists(clean.Path) || len(ps) != 1 || ps[0].Path != dirty.Path || ps[0].Reason != worktree.ReasonDirty {
		t.Fatalf("the clean checkout is present %v, pending %+v; want it gone and the other kept as dirty", exists(clean.Path), ps)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "not committed\n" {
		t.Fatalf("the uncommitted file is %q: %v", b, err)
	}
	if b := branches(t, r.repo); !slices.Contains(b, clean.Branch) || !slices.Contains(b, dirty.Branch) {
		t.Fatalf("branches %v: a cleanup removes none", b)
	}
	if exists(filepath.Join(r.repo, ".git", "worktrees", "clean")) {
		t.Fatal("the clean worktree's registration is left")
	}
}

// gitBash is the Bash of the Git installation that runs the tests' Git.
func gitBash(t *testing.T, dir string) string {
	t.Helper()
	at := filepath.FromSlash(git(t, dir, "--exec-path"))
	for d := at; d != filepath.Dir(d); d = filepath.Dir(d) {
		if p := filepath.Join(d, "bin", "bash.exe"); exists(p) && exists(filepath.Join(d, "usr", "bin", "msys-2.0.dll")) {
			return p
		}
	}
	t.Fatalf("no Git Bash above %s", at)
	return ""
}

// What the token of a session in a worktree lets its commands write, the owner
// having prepared the repository, the checkout and the common Git directory. A
// native command writes the checkout and is refused the source checkout. Git Bash
// writes both: the last case pins that known limit (operator decision
// msys-shells-under-token), so it fails, and the limit's text in
// areas/x-forge-worktree.md is to be removed, once the source checkout is refused.
func TestSourceCheckoutUnderAWorktreeSessionsToken(t *testing.T) {
	t.Parallel()
	r := newRig(t, worktree.Config{})
	r.realBackend(t)
	r.res.Network = true // a restricted token cannot deny it
	h := r.session(t)
	sys := winacl.System{}
	j := must(winacl.Open(bg, r.st, sys))
	prepare := func(dirs ...string) {
		t.Helper()
		var roots []winacl.Root
		for _, d := range dirs {
			roots = append(roots, winacl.Root{Path: must(sys.Canonical(d)), Owner: winacl.OwnerRoot})
		}
		must(j.Apply(bg, roots))
	}
	prepare(r.repo)
	p := must(r.Create(bg, h.ID(), worktree.CreateRequest{Name: "tree"}))
	prepare(p.Path, p.CommonDir)
	policy := must(r.res.Resolve(bg, sandbox.Request{Session: h.ID()}))
	for _, w := range policy.WriteRoots() {
		if strings.EqualFold(w.Path, must(sys.Canonical(r.repo))) {
			t.Fatalf("write roots %v hold the source checkout", policy.WriteRoots())
		}
	}

	cmd := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	bash := gitBash(t, r.repo)
	for _, tc := range []struct {
		name, dir string
		argv      func(file string) []string
		refused   bool
	}{
		{"cmd in the checkout", p.Path, func(f string) []string { return []string{cmd, "/d", "/c", "echo x> " + f} }, false},
		{"cmd in the source checkout", r.repo, func(f string) []string { return []string{cmd, "/d", "/c", "echo x> " + f} }, true},
		{"Git Bash in the checkout", p.Path, func(f string) []string { return []string{bash, "-c", "echo x > '" + f + "'"} }, false},
		{"Git Bash in the source checkout", r.repo, func(f string) []string { return []string{bash, "-c", "echo x > '" + f + "'"} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(tc.dir, "tried-"+strings.Fields(tc.name)[0]+".txt")
			argv := tc.argv(file)
			l, err := r.box.Service.Prepare(bg, policy, argv)
			if err != nil {
				t.Fatal(err)
			}
			res, err := subprocess.Run(bg, subprocess.Spec{Argv: argv, Dir: p.Path, Launch: l,
				Env: subprocess.Env{"SystemRoot=" + os.Getenv("SystemRoot")}}, subprocess.RunOptions{Timeout: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			if res.Confinement.Backend != sandbox.BackendRestrictedToken {
				t.Fatalf("ran under %+v, want the restricted token", res.Confinement)
			}
			code, said := 0, ""
			if tc.refused {
				code, said = 1, "Access is denied."
			}
			if got := string(res.Stderr.Bytes); res.ExitCode != code || !strings.Contains(got, said) || exists(file) == tc.refused {
				t.Fatalf("exit %d, stderr %q, the file is there %v; want exit %d, stderr with %q, the file there %v", res.ExitCode, got, exists(file), code, said, !tc.refused)
			}
		})
	}
}

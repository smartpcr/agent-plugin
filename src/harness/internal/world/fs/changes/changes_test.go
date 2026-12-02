package changes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	sstore "github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/changes"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

var bg = context.Background()

// seam is a sandbox seam that records each policy it plans and starts the
// command unconfined, standing in for a probed backend.
type seam struct {
	sandbox.Service
	mu       sync.Mutex
	policies []sandbox.Policy
}

func (s *seam) Prepare(_ context.Context, p sandbox.Policy, argv []string) (sandbox.Launch, error) {
	s.mu.Lock()
	s.policies = append(s.policies, p)
	s.mu.Unlock()
	return sandbox.Untrusted("changes test: the probed backend's stand-in"), nil
}

// helperOnly fails t unless every git start was planned as a git helper whose
// one write root is a scratch directory outside the working directory dir.
func helperOnly(t *testing.T, res *sandboxtest.Resolver, s *seam, dir string) {
	t.Helper()
	hs := res.Helpers()
	if len(hs) == 0 || len(hs) != len(s.policies) {
		t.Fatalf("%d helper requests, %d plans; want one each per git start", len(hs), len(s.policies))
	}
	for i, h := range hs {
		roots := s.policies[i].WriteRoots()
		if h.Kind != changes.HelperKind || h.Unconfined || len(h.WriteRoots) != 1 || s.policies[i].Mode() != sandbox.WorkspaceWrite ||
			len(roots) != 1 || roots[0].Path != h.WriteRoots[0] || strings.HasPrefix(h.WriteRoots[0], dir) {
			t.Fatalf("git start %d planned as %+v under %s %+v; want a confined git helper writing only its scratch", i, h, s.policies[i].Mode(), roots)
		}
	}
}

// gitIn runs the real git in the user's repository dir, as the user would.
func gitIn(t *testing.T, g changes.Git, dir string, args ...string) string {
	t.Helper()
	argv := append([]string{g.Path, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.autocrlf=false"}, args...)
	res, err := subprocess.Run(bg, subprocess.Spec{Argv: argv, Dir: dir, Env: subprocess.Env(os.Environ()),
		Launch: sandbox.Trusted("changes test: the user's git")}, subprocess.RunOptions{Timeout: time.Minute})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("git %v: %v %s", args, err, res.Stderr.Bytes)
	}
	return string(res.Stdout.Bytes)
}

func records(t *testing.T, st *sqlite.Store, id string) []sstore.Record {
	t.Helper()
	rd, err := st.OpenRead(bg, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close(bg)
	recs, err := rd.Read(bg, 0, 0, sstore.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

// Plan 24.4 scenario "Changed files recorded from real Git": in a temporary
// repository with a committed file, a turn modifies that file and adds one; the
// turn's workspace/changes lists exactly those two paths, M and A, leaves the
// user's repository (index and status) as it was, and survives a store reopen
// unchanged. A tracked file a .gitignore matches is still seen; an ignored
// untracked one is not. Every git start is a confined helper.
func TestChangedFilesFromRealGitSurviveReopen(t *testing.T) {
	g, err := changes.LookupGit()
	if err != nil {
		t.Fatalf("the scenario needs the lane's git binary: %v", err)
	}
	dir := t.TempDir()
	gitIn(t, g, dir, "init", "-q")
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "same.txt"), []byte("kept\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("gen.txt\n*.log\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "gen.txt"), []byte("v1\n"), 0o644))
	gitIn(t, g, dir, "add", "-A")
	gitIn(t, g, dir, "add", "-f", "gen.txt")
	gitIn(t, g, dir, "commit", "-q", "-m", "base")
	index := func() []byte { b, _ := os.ReadFile(filepath.Join(dir, ".git", "index")); return b }
	indexBefore := index()

	root := cordis.New()
	t.Cleanup(root.Dispose)
	layout := home.New(t.TempDir())
	must(t, home.Ensure(layout))
	st, err := sqlite.OpenHome(bg, layout)
	must(t, err)
	h, err := session.NewService(root, st, session.Config{Folder: views.New()}).
		Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-changes"}})
	must(t, err)

	res, sb := &sandboxtest.Resolver{}, &seam{}
	rec := &changes.Recorder{Git: g, Resolver: res, Sandbox: sb}
	rec.Begin(bg, h.ID(), 1, dir)
	rec.Begin(bg, h.ID(), 1, dir) // the second step of the turn keeps the start
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "b.txt"), []byte("new\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "gen.txt"), []byte("v2\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "x.log"), []byte("noise\n"), 0o644))
	must(t, rec.End(bg, h, 1))
	must(t, rec.End(bg, h, 1)) // an ended turn is not recorded twice
	helperOnly(t, res, sb, dir)

	want := []changes.File{{Path: "a.txt", Status: "M"}, {Path: "b.txt", Status: "A"}, {Path: "gen.txt", Status: "M"}}
	got := func(recs []sstore.Record) []changes.Payload {
		var out []changes.Payload
		for _, r := range recs {
			if r.Type == changes.ChangesType.Name() {
				var p changes.Payload
				must(t, json.Unmarshal([]byte(r.Payload), &p))
				out = append(out, p)
			}
		}
		return out
	}
	must(t, h.Close(bg))
	must(t, st.Flush(bg))
	before := records(t, st, "s-changes")
	ps := got(before)
	if len(ps) != 1 || ps[0].Turn != 1 || ps[0].Coverage != changes.CoverageGit || !reflect.DeepEqual(ps[0].Files, want) {
		t.Fatalf("workspace/changes %+v, want one turn-1 git event with %+v", ps, want)
	}
	if !bytes.Equal(index(), indexBefore) {
		t.Fatal("the recorder wrote the user's index")
	}
	if s := gitIn(t, g, dir, "status", "--porcelain"); s != " M a.txt\n M gen.txt\n?? b.txt\n" {
		t.Fatalf("user's status %q, want a.txt and gen.txt modified and b.txt untracked", s)
	}

	must(t, st.Close(bg))
	st, err = sqlite.OpenHome(bg, layout)
	must(t, err)
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	after := records(t, st, "s-changes")
	if len(after) != len(before) {
		t.Fatalf("reopen: %d records, before %d", len(after), len(before))
	}
	for i := range before {
		if !before[i].Equal(after[i]) {
			t.Fatalf("record %d changed on reopen", i)
		}
	}
	if ps := got(after); len(ps) != 1 || !reflect.DeepEqual(ps[0].Files, want) {
		t.Fatalf("reopened workspace/changes %+v", ps)
	}
}

// Without Git the turn's changes come from a manifest of the working directory
// taken at both ends: a modified, b added, c deleted, the .git directory not
// walked; the event (coverage manifest) survives a store reopen byte-equal.
func TestChangedFilesFromAManifestWithoutGit(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "c.txt"), []byte("gone\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "same.txt"), []byte("kept\n"), 0o644))
	must(t, os.MkdirAll(filepath.Join(dir, ".git"), 0o755))

	root := cordis.New()
	t.Cleanup(root.Dispose)
	layout := home.New(t.TempDir())
	must(t, home.Ensure(layout))
	st, err := sqlite.OpenHome(bg, layout)
	must(t, err)
	h, err := session.NewService(root, st, session.Config{Folder: views.New()}).
		Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-manifest"}})
	must(t, err)

	rec := &changes.Recorder{GitErr: os.ErrNotExist}
	rec.Begin(bg, h.ID(), 1, dir)
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one, two\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "b.txt"), []byte("new\n"), 0o644))
	must(t, os.Remove(filepath.Join(dir, "c.txt")))
	must(t, os.WriteFile(filepath.Join(dir, ".git", "index"), []byte("noise"), 0o644))
	must(t, rec.End(bg, h, 1))

	want := []changes.File{{Path: "a.txt", Status: "M"}, {Path: "b.txt", Status: "A"}, {Path: "c.txt", Status: "D"}}
	payloads := func(recs []sstore.Record) []changes.Payload {
		var out []changes.Payload
		for _, r := range recs {
			if r.Type == changes.ChangesType.Name() {
				var p changes.Payload
				must(t, json.Unmarshal([]byte(r.Payload), &p))
				out = append(out, p)
			}
		}
		return out
	}
	must(t, h.Close(bg))
	must(t, st.Flush(bg))
	before := records(t, st, "s-manifest")
	if ps := payloads(before); len(ps) != 1 || ps[0].Coverage != changes.CoverageManifest || !reflect.DeepEqual(ps[0].Files, want) {
		t.Fatalf("workspace/changes %+v, want one manifest event with %+v", ps, want)
	}
	must(t, st.Close(bg))
	st, err = sqlite.OpenHome(bg, layout)
	must(t, err)
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	after := records(t, st, "s-manifest")
	if len(after) != len(before) {
		t.Fatalf("reopen: %d records, before %d", len(after), len(before))
	}
	for i := range before {
		if !before[i].Equal(after[i]) {
			t.Fatalf("record %d changed on reopen", i)
		}
	}
}

// Without Git and without a readable working directory, or without a sandbox
// seam to confine Git, the turn is still recorded, with coverage none and the
// reason; git never starts unconfined.
func TestChangedFilesWithoutGit(t *testing.T) {
	root := cordis.New()
	t.Cleanup(root.Dispose)
	layout := home.New(t.TempDir())
	must(t, home.Ensure(layout))
	st, err := sqlite.OpenHome(bg, layout)
	must(t, err)
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	h, err := session.NewService(root, st, session.Config{Folder: views.New()}).
		Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-nogit"}})
	must(t, err)
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	rec := &changes.Recorder{GitErr: os.ErrNotExist}
	rec.Begin(bg, h.ID(), 2, filepath.Join(t.TempDir(), "missing"))
	must(t, rec.End(bg, h, 2))
	if g, err := changes.LookupGit(); err == nil {
		unconfined := &changes.Recorder{Git: g}
		unconfined.Begin(bg, h.ID(), 3, t.TempDir())
		must(t, unconfined.End(bg, h, 3))
	}
	evs, err := h.Read(bg, 0, 0)
	must(t, err)
	var ps []changes.Payload
	for _, e := range evs {
		if p, err := changes.ChangesType.As(e); err == nil {
			ps = append(ps, p)
		}
	}
	if len(ps) == 0 {
		t.Fatal("no workspace/changes")
	}
	for _, p := range ps {
		if p.Coverage != changes.CoverageNone || p.Reason == "" || len(p.Files) != 0 {
			t.Fatalf("workspace/changes %+v, want coverage none with a reason", p)
		}
	}
	if len(ps) == 2 && !strings.Contains(ps[1].Reason, "no sandbox") {
		t.Fatalf("reason %q, want git refused without a sandbox plan", ps[1].Reason)
	}
}

// refusing is a seam that plans every git start but the ls-files of the
// user's repository, which it refuses.
type refusing struct{ seam }

func (s *refusing) Prepare(ctx context.Context, p sandbox.Policy, argv []string) (sandbox.Launch, error) {
	if slices.Contains(argv, "ls-files") {
		return sandbox.Launch{}, errors.New("ls-files refused by the test")
	}
	return s.seam.Prepare(ctx, p, argv)
}

// A dir in no repository has no tracked paths to add and keeps coverage git;
// any other failure to list them (here a refused sandbox plan) records the
// turn with coverage none and the reason, never a git list that may miss
// tracked files.
func TestTrackedPathFailureIsNotCoverage(t *testing.T) {
	g, err := changes.LookupGit()
	if err != nil {
		t.Fatalf("the scenario needs the lane's git binary: %v", err)
	}
	root := cordis.New()
	t.Cleanup(root.Dispose)
	layout := home.New(t.TempDir())
	must(t, home.Ensure(layout))
	st, err := sqlite.OpenHome(bg, layout)
	must(t, err)
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	h, err := session.NewService(root, st, session.Config{Folder: views.New()}).
		Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-tracked"}})
	must(t, err)
	t.Cleanup(func() { _ = h.Close(context.Background()) })

	plain := t.TempDir()
	ok := &changes.Recorder{Git: g, Resolver: &sandboxtest.Resolver{}, Sandbox: &seam{}}
	ok.Begin(bg, h.ID(), 1, plain)
	must(t, os.WriteFile(filepath.Join(plain, "n.txt"), []byte("n\n"), 0o644))
	must(t, ok.End(bg, h, 1))

	repo := t.TempDir()
	gitIn(t, g, repo, "init", "-q")
	refused := &changes.Recorder{Git: g, Resolver: &sandboxtest.Resolver{}, Sandbox: &refusing{}}
	refused.Begin(bg, h.ID(), 2, repo)
	must(t, refused.End(bg, h, 2))

	evs, err := h.Read(bg, 0, 0)
	must(t, err)
	var ps []changes.Payload
	for _, e := range evs {
		if p, err := changes.ChangesType.As(e); err == nil {
			ps = append(ps, p)
		}
	}
	if len(ps) != 2 || ps[0].Coverage != changes.CoverageGit || !reflect.DeepEqual(ps[0].Files, []changes.File{{Path: "n.txt", Status: "A"}}) {
		t.Fatalf("workspace/changes %+v, want turn 1 git [n.txt A]", ps)
	}
	if p := ps[1]; p.Coverage != changes.CoverageNone || len(p.Files) != 0 || !strings.Contains(p.Reason, "ls-files refused") {
		t.Fatalf("turn 2 %+v, want coverage none naming the refused ls-files", p)
	}
}

type oneSession struct{ s session.Session }

func (o oneSession) Get(id session.ID) (session.Session, bool) { return o.s, id == o.s.ID() }

// DH-D-FS-9 capture: a file tool's change to an ignored, untracked file (one
// no snapshot covers) is listed from the copy taken at its first
// fs.BeforeMutation of the turn: modified M, created A, deleted D; a change
// reverted within the turn is not listed (only the first mutation captures),
// and an ignored file no tool mutated is not listed.
func TestCaptureListsIgnoredToolOutput(t *testing.T) {
	g, err := changes.LookupGit()
	if err != nil {
		t.Fatalf("the scenario needs the lane's git binary: %v", err)
	}
	dir := t.TempDir()
	gitIn(t, g, dir, "init", "-q")
	must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.out\n"), 0o644))
	gitIn(t, g, dir, "add", "-A")
	gitIn(t, g, dir, "commit", "-q", "-m", "base")
	for _, n := range []string{"old.out", "gone.out", "rev.out", "noise.out"} {
		must(t, os.WriteFile(filepath.Join(dir, n), []byte("v1\n"), 0o644))
	}
	canon, err := filepath.EvalSymlinks(dir)
	must(t, err)

	root := cordis.New()
	t.Cleanup(root.Dispose)
	layout := home.New(t.TempDir())
	must(t, home.Ensure(layout))
	st, err := sqlite.OpenHome(bg, layout)
	must(t, err)
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	h, err := session.NewService(root, st, session.Config{Folder: views.New()}).
		Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-capture"}})
	must(t, err)
	t.Cleanup(func() { _ = h.Close(context.Background()) })

	rec := &changes.Recorder{Git: g, Resolver: &sandboxtest.Resolver{}, Sandbox: &seam{}}
	must(t, rec.Mount(root, oneSession{h}, nil, t.Logf))
	rec.Begin(bg, h.ID(), 1, dir)
	tool := func(name string, body []byte) {
		must(t, fs.BeforeMutation.Emit(root, fs.Mutation{Session: h.ID(), CallID: "c", Op: fs.OpWrite,
			Target: fs.Target{Display: filepath.Join(canon, name)}}))
		if body == nil {
			must(t, os.Remove(filepath.Join(dir, name)))
			return
		}
		must(t, os.WriteFile(filepath.Join(dir, name), body, 0o644))
	}
	tool("old.out", []byte("v2\n"))
	tool("new.out", []byte("made\n"))
	tool("gone.out", nil)
	tool("rev.out", []byte("v2\n"))
	tool("rev.out", []byte("v1\n"))
	must(t, os.WriteFile(filepath.Join(dir, "noise.out"), []byte("outside\n"), 0o644))
	must(t, rec.End(bg, h, 1))

	evs, err := h.Read(bg, 0, 0)
	must(t, err)
	var ps []changes.Payload
	for _, e := range evs {
		if p, err := changes.ChangesType.As(e); err == nil {
			ps = append(ps, p)
		}
	}
	want := []changes.File{{Path: "gone.out", Status: "D"}, {Path: "new.out", Status: "A"}, {Path: "old.out", Status: "M"}}
	if len(ps) != 1 || ps[0].Coverage != changes.CoverageGit || !reflect.DeepEqual(ps[0].Files, want) {
		t.Fatalf("workspace/changes %+v, want git %+v", ps, want)
	}
}

// DH-D-FS-9 capture keeps the snapshot authoritative: a path the start
// snapshot covers keeps its turn-start state even when a shell changed it
// before a file tool's first mutation captured it. A shell turns a.txt to
// "mid" and a file tool restores "old"; a shell creates c.txt and a file tool
// deletes it: neither is listed. An ignored path only the capture covers is,
// judged by the ignore rules of turn start, not those a shell left at its end.
func TestCaptureKeepsTheSnapshotOfCoveredPaths(t *testing.T) {
	g, err := changes.LookupGit()
	if err != nil {
		t.Fatalf("the scenario needs the lane's git binary: %v", err)
	}
	dir := t.TempDir()
	gitIn(t, g, dir, "init", "-q")
	must(t, os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("*.out\n*.keep\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("old\n"), 0o644))
	gitIn(t, g, dir, "add", "-A")
	gitIn(t, g, dir, "commit", "-q", "-m", "base")
	must(t, os.WriteFile(filepath.Join(dir, "d.out"), []byte("v1\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "k.keep"), []byte("v1\n"), 0o644))
	canon, err := filepath.EvalSymlinks(dir)
	must(t, err)

	root := cordis.New()
	t.Cleanup(root.Dispose)
	layout := home.New(t.TempDir())
	must(t, home.Ensure(layout))
	st, err := sqlite.OpenHome(bg, layout)
	must(t, err)
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	h, err := session.NewService(root, st, session.Config{Folder: views.New()}).
		Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-covered"}})
	must(t, err)
	t.Cleanup(func() { _ = h.Close(context.Background()) })

	rec := &changes.Recorder{Git: g, Resolver: &sandboxtest.Resolver{}, Sandbox: &seam{}}
	must(t, rec.Mount(root, oneSession{h}, nil, t.Logf))
	rec.Begin(bg, h.ID(), 1, dir)
	shell := func(name, body string) { must(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644)) }
	tool := func(name string, body []byte) {
		must(t, fs.BeforeMutation.Emit(root, fs.Mutation{Session: h.ID(), CallID: "c", Op: fs.OpWrite,
			Target: fs.Target{Display: filepath.Join(canon, name)}}))
		if body == nil {
			must(t, os.Remove(filepath.Join(dir, name)))
			return
		}
		must(t, os.WriteFile(filepath.Join(dir, name), body, 0o644))
	}
	shell("a.txt", "mid\n")
	tool("a.txt", []byte("old\n"))
	shell("c.txt", "made\n")
	tool("c.txt", nil)
	tool("d.out", []byte("v2\n"))
	// A shell stops ignoring *.keep mid-turn: k.keep, ignored at turn start,
	// keeps its captured start state, not the end-of-turn rules' (M, not A).
	shell(".gitignore", "*.out\n")
	tool("k.keep", []byte("v2\n"))
	must(t, rec.End(bg, h, 1))

	evs, err := h.Read(bg, 0, 0)
	must(t, err)
	var ps []changes.Payload
	for _, e := range evs {
		if p, err := changes.ChangesType.As(e); err == nil {
			ps = append(ps, p)
		}
	}
	want := []changes.File{{Path: ".gitignore", Status: "M"}, {Path: "d.out", Status: "M"}, {Path: "k.keep", Status: "M"}}
	if len(ps) != 1 || ps[0].Coverage != changes.CoverageGit || !reflect.DeepEqual(ps[0].Files, want) {
		t.Fatalf("workspace/changes %+v, want git %+v", ps, want)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

package changes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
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
// untracked one is not. A file added with bytes git counts no lines of is
// listed as binary: a path's status and its counts come from one git start,
// so the scenario holds a path of each kind. Every git start is a confined
// helper.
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
	blobs, err := blob.New(layout)
	must(t, err)
	rec := &changes.Recorder{Git: g, Resolver: res, Sandbox: sb, Blobs: blobs}
	rec.Begin(bg, h.ID(), 1, dir)
	rec.Begin(bg, h.ID(), 1, dir) // the second step of the turn keeps the start
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "b.txt"), []byte("new\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{0, 1, 2}, 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "gen.txt"), []byte("v2\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "x.log"), []byte("noise\n"), 0o644))
	must(t, rec.End(bg, h, 1))
	must(t, rec.End(bg, h, 1)) // an ended turn is not recorded twice
	helperOnly(t, res, sb, dir)

	want := []changes.File{{Path: "a.txt", Status: "M", Source: "other", Added: 1, Deleted: 1}, {Path: "b.txt", Status: "A", Source: "other", Added: 1},
		{Path: "bin.dat", Status: "A", Source: "other", Binary: true}, {Path: "gen.txt", Status: "M", Source: "other", Added: 1, Deleted: 1}}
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
	if s := gitIn(t, g, dir, "status", "--porcelain"); s != " M a.txt\n M gen.txt\n?? b.txt\n?? bin.dat\n" {
		t.Fatalf("user's status %q, want a.txt and gen.txt modified and b.txt and bin.dat untracked", s)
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
	ps = got(after)
	if len(ps) != 1 || !reflect.DeepEqual(ps[0].Files, want) {
		t.Fatalf("reopened workspace/changes %+v", ps)
	}
	if hunks := readHunks(t, blobs, ps[0]); !strings.Contains(hunks, "-one\n+two\n") || !strings.Contains(hunks, "+new\n") ||
		!strings.Contains(hunks, "-v1\n+v2\n") || strings.Contains(hunks, "noise") {
		t.Fatalf("reopened hunks %q, want a.txt, b.txt and gen.txt and not x.log", hunks)
	}
}

// readHunks is the text of p's hunks object, which p's BlobRefs cites.
func readHunks(t *testing.T, blobs *blob.Store, p changes.Payload) string {
	t.Helper()
	ref, ok := p.HunksRef()
	if !ok || ref.Kind != blob.KindData || !reflect.DeepEqual(p.BlobRefs(), []string{ref.String()}) {
		t.Fatalf("hunks %q (refs %v, reason %q), want a cited data object", p.Hunks, p.BlobRefs(), p.HunksReason)
	}
	rc, err := blobs.Open(bg, ref)
	must(t, err)
	defer rc.Close()
	var b bytes.Buffer
	_, err = b.ReadFrom(rc)
	must(t, err)
	return b.String()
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

	want := []changes.File{{Path: "a.txt", Status: "M", Source: "other", Uncompared: true}, {Path: "b.txt", Status: "A", Source: "other", Uncompared: true}, {Path: "c.txt", Status: "D", Source: "other", Uncompared: true}}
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

// Without Git and without a readable working directory the turn is still
// recorded, with coverage none and the reason; without a sandbox seam to
// confine Git, git never starts and the turn falls back to the manifest.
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
	if len(ps) == 0 || ps[0].Coverage != changes.CoverageNone || ps[0].Reason == "" || len(ps[0].Files) != 0 {
		t.Fatalf("workspace/changes %+v, want coverage none with a reason first", ps)
	}
	if len(ps) == 2 && (ps[1].Coverage != changes.CoverageManifest || !strings.Contains(ps[1].Reason, "no sandbox")) {
		t.Fatalf("turn 3 %+v, want the manifest, git refused without a sandbox plan", ps[1])
	}
}

// refusing is a seam that plans every git start but those naming cmd, which
// it refuses.
type refusing struct {
	seam
	cmd string
}

func (s *refusing) Prepare(ctx context.Context, p sandbox.Policy, argv []string) (sandbox.Launch, error) {
	if slices.Contains(argv, s.cmd) {
		return sandbox.Launch{}, errors.New(s.cmd + " refused by the test")
	}
	return s.seam.Prepare(ctx, p, argv)
}

// DH-D-FS-9 degradation: a dir in no repository has no tracked paths to add
// and keeps coverage git; any git failure, at turn start (the tracked-path
// listing refused) or at turn end (the diff refused), records the turn from
// the turn-start manifest with coverage manifest and the git failure as its
// reason, never a git list that may miss files and never an empty list.
func TestGitFailureFallsBackToTheManifest(t *testing.T) {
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

	for n, cmd := range []string{"ls-files", "diff-tree"} {
		repo := t.TempDir()
		gitIn(t, g, repo, "init", "-q")
		must(t, os.WriteFile(filepath.Join(repo, "old.txt"), []byte("v1\n"), 0o644))
		refused := &changes.Recorder{Git: g, Resolver: &sandboxtest.Resolver{}, Sandbox: &refusing{cmd: cmd}}
		refused.Begin(bg, h.ID(), n+2, repo)
		must(t, os.WriteFile(filepath.Join(repo, "n.txt"), []byte("n\n"), 0o644))
		must(t, os.Remove(filepath.Join(repo, "old.txt")))
		must(t, refused.End(bg, h, n+2))
	}

	evs, err := h.Read(bg, 0, 0)
	must(t, err)
	var ps []changes.Payload
	for _, e := range evs {
		if p, err := changes.ChangesType.As(e); err == nil {
			ps = append(ps, p)
		}
	}
	if len(ps) != 3 || ps[0].Coverage != changes.CoverageGit || !reflect.DeepEqual(ps[0].Files, []changes.File{{Path: "n.txt", Status: "A", Source: "other", Added: 1}}) {
		t.Fatalf("workspace/changes %+v, want turn 1 git [n.txt A]", ps)
	}
	want := []changes.File{{Path: "n.txt", Status: "A", Source: "other", Uncompared: true}, {Path: "old.txt", Status: "D", Source: "other", Uncompared: true}}
	for i, cmd := range []string{"ls-files", "diff-tree"} {
		if p := ps[i+1]; p.Coverage != changes.CoverageManifest || !reflect.DeepEqual(p.Files, want) || !strings.Contains(p.Reason, cmd+" refused") || p.Hunks != "" {
			t.Fatalf("turn %d %+v, want the manifest's %+v naming the refused %s", i+2, p, want, cmd)
		}
	}
}

// DH-D-FS-9 budget: hunks past DiffBytes are kept file by file in path order;
// a file whose hunks do not fit is listed, with its counts, as uncompared.
func TestHunksPastTheBudgetLeaveFilesUncompared(t *testing.T) {
	g, err := changes.LookupGit()
	if err != nil {
		t.Fatalf("the scenario needs the lane's git binary: %v", err)
	}
	dir := t.TempDir()
	gitIn(t, g, dir, "init", "-q")
	root := cordis.New()
	t.Cleanup(root.Dispose)
	layout := home.New(t.TempDir())
	must(t, home.Ensure(layout))
	st, err := sqlite.OpenHome(bg, layout)
	must(t, err)
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	h, err := session.NewService(root, st, session.Config{Folder: views.New()}).
		Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-budget"}})
	must(t, err)
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	blobs, err := blob.New(layout)
	must(t, err)

	rec := &changes.Recorder{Git: g, Resolver: &sandboxtest.Resolver{}, Sandbox: &seam{}, Blobs: blobs, DiffBytes: 1024}
	rec.Begin(bg, h.ID(), 1, dir)
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("small\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "b.txt"), bytes.Repeat([]byte("a long line of the big file\n"), 100), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "c.txt"), []byte("tail\n"), 0o644))
	must(t, rec.End(bg, h, 1))

	evs, err := h.Read(bg, 0, 0)
	must(t, err)
	var ps []changes.Payload
	for _, e := range evs {
		if p, err := changes.ChangesType.As(e); err == nil {
			ps = append(ps, p)
		}
	}
	want := []changes.File{{Path: "a.txt", Status: "A", Source: "other", Added: 1}, {Path: "b.txt", Status: "A", Source: "other", Added: 100, Uncompared: true}, {Path: "c.txt", Status: "A", Source: "other", Added: 1}}
	if len(ps) != 1 || ps[0].Coverage != changes.CoverageGit || !reflect.DeepEqual(ps[0].Files, want) || !strings.Contains(ps[0].HunksReason, "1024") {
		t.Fatalf("workspace/changes %+v, want git %+v over a 1024-byte budget", ps, want)
	}
	if hunks := readHunks(t, blobs, ps[0]); !strings.Contains(hunks, "+small\n") || !strings.Contains(hunks, "+tail\n") || strings.Contains(hunks, "big file") || len(hunks) > 1024 {
		t.Fatalf("hunks %q, want a.txt and c.txt only, within the budget", hunks)
	}
}

// DH-D-FS-9 fallback with captures and attribution: without Git, and with
// Git whose diff fails at turn end, a file tool's changes keep their status,
// line counts and hunks from the captured copies (modified, created, deleted,
// and a reverted one dropped), labelled tool; a shell's change and a child
// agent's tool change (another session's mutation) are listed from the
// manifest, labelled other and uncompared. The events and the hunks they cite
// read back unchanged after a store reopen.
func TestFallbackKeepsCapturedComparisonsAndLabels(t *testing.T) {
	g, gerr := changes.LookupGit()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	layout := home.New(t.TempDir())
	must(t, home.Ensure(layout))
	st, err := sqlite.OpenHome(bg, layout)
	must(t, err)
	h, err := session.NewService(root, st, session.Config{Folder: views.New()}).
		Create(bg, nil, session.CreateOptions{Header: session.Header{ID: "s-fallback"}})
	must(t, err)
	blobs, err := blob.New(layout)
	must(t, err)

	recs := []*changes.Recorder{{GitErr: os.ErrNotExist, Blobs: blobs}}
	if gerr == nil {
		recs = append(recs, &changes.Recorder{Git: g, Resolver: &sandboxtest.Resolver{}, Sandbox: &refusing{cmd: "diff-tree"}, Blobs: blobs})
	}
	for i, rec := range recs {
		n := i + 1
		dir := t.TempDir()
		must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo\n"), 0o644))
		must(t, os.WriteFile(filepath.Join(dir, "gone.txt"), []byte("bye\n"), 0o644))
		must(t, os.WriteFile(filepath.Join(dir, "rev.txt"), []byte("same\n"), 0o644))
		canon, err := filepath.EvalSymlinks(dir)
		must(t, err)
		sub := cordis.New()
		t.Cleanup(sub.Dispose)
		must(t, rec.Mount(sub, oneSession{h}, nil, t.Logf))
		rec.Begin(bg, h.ID(), n, dir)
		tool := func(id session.ID, name string, body []byte) {
			must(t, fs.BeforeMutation.Emit(sub, fs.Mutation{Session: id, CallID: "c", Op: fs.OpWrite,
				Target: fs.Target{Display: filepath.Join(canon, name)}}))
			if body == nil {
				must(t, os.Remove(filepath.Join(dir, name)))
				return
			}
			must(t, os.WriteFile(filepath.Join(dir, name), body, 0o644))
		}
		tool(h.ID(), "a.txt", []byte("one\nTWO\n"))
		tool(h.ID(), "new.txt", []byte("made\n"))
		tool(h.ID(), "gone.txt", nil)
		tool(h.ID(), "rev.txt", []byte("changed\n"))
		tool(h.ID(), "rev.txt", []byte("same\n"))
		tool("s-child", "child.txt", []byte("from a child\n"))
		must(t, os.WriteFile(filepath.Join(dir, "shell.txt"), []byte("from a shell\n"), 0o644))
		must(t, rec.End(bg, h, n))
	}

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
	before := records(t, st, "s-fallback")
	must(t, st.Close(bg))
	st, err = sqlite.OpenHome(bg, layout)
	must(t, err)
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	after := records(t, st, "s-fallback")
	if len(after) != len(before) {
		t.Fatalf("reopen: %d records, before %d", len(after), len(before))
	}
	for i := range before {
		if !before[i].Equal(after[i]) {
			t.Fatalf("record %d changed on reopen", i)
		}
	}
	want := []changes.File{
		{Path: "a.txt", Status: "M", Source: "tool", Added: 1, Deleted: 1},
		{Path: "child.txt", Status: "A", Source: "other", Uncompared: true},
		{Path: "gone.txt", Status: "D", Source: "tool", Deleted: 1},
		{Path: "new.txt", Status: "A", Source: "tool", Added: 1},
		{Path: "shell.txt", Status: "A", Source: "other", Uncompared: true},
	}
	ps := payloads(after)
	if len(ps) != len(recs) {
		t.Fatalf("%d workspace/changes after reopen, want %d", len(ps), len(recs))
	}
	for i, p := range ps {
		if p.Coverage != changes.CoverageManifest || p.Reason == "" || !reflect.DeepEqual(p.Files, want) {
			t.Fatalf("turn %d %+v, want the manifest with captures %+v", i+1, p, want)
		}
		hunks := readHunks(t, blobs, p)
		for _, part := range []string{"--- a/a.txt\n+++ b/a.txt\n", "-two\n+TWO\n", "--- /dev/null\n+++ b/new.txt\n", "+made\n", "--- a/gone.txt\n+++ /dev/null\n", "-bye\n"} {
			if !strings.Contains(hunks, part) {
				t.Fatalf("turn %d hunks %q, want %q", i+1, hunks, part)
			}
		}
		if strings.Contains(hunks, "shell") || strings.Contains(hunks, "child") || strings.Contains(hunks, "rev.txt") {
			t.Fatalf("turn %d hunks %q compare an uncaptured or reverted file", i+1, hunks)
		}
	}
	if gerr == nil && !strings.Contains(ps[1].Reason, "diff-tree refused") {
		t.Fatalf("turn 2 reason %q, want the refused diff-tree", ps[1].Reason)
	}
}

// fallbackTurn runs turn n of h in dir on rec (mounted fresh), with act
// mutating files through tool (a file tool of h: fs.BeforeMutation, then the
// write; nil body deletes), and returns the turn's workspace/changes.
func fallbackTurn(t *testing.T, rec *changes.Recorder, h session.Handle, n int, dir string, act func(tool func(name string, body []byte))) changes.Payload {
	t.Helper()
	canon, err := filepath.EvalSymlinks(dir)
	must(t, err)
	sub := cordis.New()
	t.Cleanup(sub.Dispose)
	must(t, rec.Mount(sub, oneSession{h}, nil, t.Logf))
	rec.Begin(bg, h.ID(), n, dir)
	act(func(name string, body []byte) {
		must(t, fs.BeforeMutation.Emit(sub, fs.Mutation{Session: h.ID(), CallID: "c", Op: fs.OpWrite,
			Target: fs.Target{Display: filepath.Join(canon, name)}}))
		if body == nil {
			must(t, os.Remove(filepath.Join(dir, name)))
			return
		}
		must(t, os.WriteFile(filepath.Join(dir, name), body, 0o644))
	})
	must(t, rec.End(bg, h, n))
	evs, err := h.Read(bg, 0, 0)
	must(t, err)
	for i := len(evs) - 1; i >= 0; i-- {
		if p, err := changes.ChangesType.As(evs[i]); err == nil && p.Turn == n {
			return p
		}
	}
	t.Fatalf("turn %d appended no workspace/changes", n)
	return changes.Payload{}
}

func fallbackSession(t *testing.T, id string) (session.Handle, *blob.Store) {
	t.Helper()
	root := cordis.New()
	t.Cleanup(root.Dispose)
	layout := home.New(t.TempDir())
	must(t, home.Ensure(layout))
	st, err := sqlite.OpenHome(bg, layout)
	must(t, err)
	t.Cleanup(func() { _ = st.Close(context.Background()) })
	h, err := session.NewService(root, st, session.Config{Folder: views.New()}).
		Create(bg, nil, session.CreateOptions{Header: session.Header{ID: id}})
	must(t, err)
	t.Cleanup(func() { _ = h.Close(context.Background()) })
	blobs, err := blob.New(layout)
	must(t, err)
	return h, blobs
}

// DH-D-FS-9 budget on the fallback: each file's whole patch, its diff --git
// header included, counts against turnDiffBytes. One byte under the two files'
// patches, the first is kept and stored, the second listed uncompared with the
// reason; at exactly their length both are stored.
func TestFallbackHunksCountTheWholePatch(t *testing.T) {
	h, blobs := fallbackSession(t, "s-fallback-budget")
	n := 0
	run := func(budget int, files ...string) changes.Payload {
		n++
		return fallbackTurn(t, &changes.Recorder{GitErr: os.ErrNotExist, Blobs: blobs, DiffBytes: budget}, h, n, t.TempDir(), func(tool func(string, []byte)) {
			for _, f := range files {
				tool(f, []byte("x\n"))
			}
		})
	}
	one := run(0, "a.txt")
	both := run(0, "a.txt", "b.txt")
	if one.HunksBytes == 0 || both.HunksBytes <= one.HunksBytes {
		t.Fatalf("hunks of a.txt %d bytes, of a.txt and b.txt %d", one.HunksBytes, both.HunksBytes)
	}
	exact := run(int(both.HunksBytes), "a.txt", "b.txt")
	if exact.HunksReason != "" || exact.Files[0].Uncompared || exact.Files[1].Uncompared {
		t.Fatalf("at the budget %+v, want both compared", exact)
	}
	under := run(int(both.HunksBytes)-1, "a.txt", "b.txt")
	want := []changes.File{{Path: "a.txt", Status: "A", Source: "tool", Added: 1}, {Path: "b.txt", Status: "A", Source: "tool", Added: 1, Uncompared: true}}
	if !reflect.DeepEqual(under.Files, want) || !strings.Contains(under.HunksReason, fmt.Sprint(both.HunksBytes-1)) || under.HunksBytes != one.HunksBytes {
		t.Fatalf("one byte under %+v, want %+v with a.txt's %d-byte hunks", under, want, one.HunksBytes)
	}
	if hunks := readHunks(t, blobs, under); !strings.HasPrefix(hunks, "diff --git a/a.txt b/a.txt\n") || strings.Contains(hunks, "b.txt") {
		t.Fatalf("hunks %q, want a.txt only", hunks)
	}
}

// DH-D-FS-9 fallback: a capture taken after a shell changed the path in the
// turn is not the turn-start state, so the manifest's status stands: a file a
// shell created and a tool then edited stays A (not M), one the tool rewrote
// with the shell's bytes stays A, and an existing file a shell changed and the
// tool rewrote with the shell's bytes stays M (not dropped); none of them is
// compared. A tool edit of an untouched file is still compared.
func TestFallbackKeepsTheTurnStartStatus(t *testing.T) {
	h, blobs := fallbackSession(t, "s-fallback-start")
	dir := t.TempDir()
	past := time.Now().Add(-time.Hour)
	for name, body := range map[string]string{"m.txt": "a\n", "f.txt": "1\n"} {
		path := filepath.Join(dir, name)
		must(t, os.WriteFile(path, []byte(body), 0o644))
		must(t, os.Chtimes(path, past, past))
	}
	shell := func(name, body string) {
		path := filepath.Join(dir, name)
		must(t, os.WriteFile(path, []byte(body), 0o644))
		must(t, os.Chtimes(path, past.Add(time.Minute), past.Add(time.Minute)))
	}
	p := fallbackTurn(t, &changes.Recorder{GitErr: os.ErrNotExist, Blobs: blobs}, h, 1, dir, func(tool func(string, []byte)) {
		shell("s.txt", "x\n")
		tool("s.txt", []byte("y\n"))
		shell("same.txt", "z\n")
		tool("same.txt", []byte("z\n"))
		shell("m.txt", "b\n")
		tool("m.txt", []byte("b\n"))
		tool("f.txt", []byte("2\n"))
	})
	want := []changes.File{
		{Path: "f.txt", Status: "M", Source: "tool", Added: 1, Deleted: 1},
		{Path: "m.txt", Status: "M", Source: "tool", Uncompared: true},
		{Path: "s.txt", Status: "A", Source: "tool", Uncompared: true},
		{Path: "same.txt", Status: "A", Source: "tool", Uncompared: true},
	}
	if p.Coverage != changes.CoverageManifest || !reflect.DeepEqual(p.Files, want) {
		t.Fatalf("workspace/changes %+v, want the manifest %+v", p, want)
	}
	if hunks := readHunks(t, blobs, p); !strings.Contains(hunks, "-1\n+2\n") || strings.Contains(hunks, "s.txt") || strings.Contains(hunks, "m.txt") || strings.Contains(hunks, "same.txt") {
		t.Fatalf("hunks %q, want f.txt only", hunks)
	}
}

// DH-D-FS-9 fallback, Unix: a file tool rewrites a file with its own bytes
// and the file is then made executable; the manifest's M survives the
// byte-equal capture, with Git's old/new mode lines as its hunks. A tool
// rewrite with the same bytes and mode is still dropped.
func TestFallbackKeepsAModeOnlyChange(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the executable bit is a Unix file mode")
	}
	h, blobs := fallbackSession(t, "s-fallback-mode")
	dir := t.TempDir()
	past := time.Now().Add(-time.Hour)
	for _, name := range []string{"run.sh", "same.txt"} {
		path := filepath.Join(dir, name)
		must(t, os.WriteFile(path, []byte("echo hi\n"), 0o644))
		must(t, os.Chtimes(path, past, past))
	}
	p := fallbackTurn(t, &changes.Recorder{GitErr: os.ErrNotExist, Blobs: blobs}, h, 1, dir, func(tool func(string, []byte)) {
		tool("run.sh", []byte("echo hi\n"))
		must(t, os.Chmod(filepath.Join(dir, "run.sh"), 0o755))
		tool("same.txt", []byte("echo hi\n"))
	})
	want := []changes.File{{Path: "run.sh", Status: "M", Source: "tool"}}
	if p.Coverage != changes.CoverageManifest || !reflect.DeepEqual(p.Files, want) {
		t.Fatalf("workspace/changes %+v, want the manifest %+v", p, want)
	}
	if hunks := readHunks(t, blobs, p); hunks != "diff --git a/run.sh b/run.sh\nold mode 100644\nnew mode 100755\n" {
		t.Fatalf("hunks %q, want run.sh's mode change only", hunks)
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
	want := []changes.File{{Path: "gone.out", Status: "D", Source: "tool", Deleted: 1}, {Path: "new.out", Status: "A", Source: "tool", Added: 1}, {Path: "old.out", Status: "M", Source: "tool", Added: 1, Deleted: 1}}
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
	want := []changes.File{{Path: ".gitignore", Status: "M", Source: "other", Deleted: 1}, {Path: "d.out", Status: "M", Source: "tool", Added: 1, Deleted: 1}, {Path: "k.keep", Status: "M", Source: "tool", Added: 1, Deleted: 1}}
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

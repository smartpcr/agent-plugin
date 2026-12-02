package changes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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

// Without Git, or without a sandbox seam to confine it, the turn is still
// recorded, with coverage none and the reason; git never starts unconfined.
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
	rec.Begin(bg, h.ID(), 2, t.TempDir())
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

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

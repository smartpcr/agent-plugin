package changes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

var bg = context.Background()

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
// unchanged.
func TestChangedFilesFromRealGitSurviveReopen(t *testing.T) {
	g, err := changes.LookupGit()
	if err != nil {
		t.Fatalf("the scenario needs the lane's git binary: %v", err)
	}
	dir := t.TempDir()
	gitIn(t, g, dir, "init", "-q")
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "same.txt"), []byte("kept\n"), 0o644))
	gitIn(t, g, dir, "add", "-A")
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

	rec := &changes.Recorder{Git: g}
	rec.Begin(bg, h.ID(), 1, dir)
	rec.Begin(bg, h.ID(), 1, dir) // the second step of the turn keeps the start
	must(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("two\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "b.txt"), []byte("new\n"), 0o644))
	must(t, rec.End(bg, h, 1))
	must(t, rec.End(bg, h, 1)) // an ended turn is not recorded twice

	want := []changes.File{{Path: "a.txt", Status: "M"}, {Path: "b.txt", Status: "A"}}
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
	if s := gitIn(t, g, dir, "status", "--porcelain"); s != " M a.txt\n?? b.txt\n" {
		t.Fatalf("user's status %q, want a.txt modified and b.txt untracked", s)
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

// Without Git the turn is still recorded, with coverage none and the reason.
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
	evs, err := h.Read(bg, 0, 0)
	must(t, err)
	var ps []changes.Payload
	for _, e := range evs {
		if p, err := changes.ChangesType.As(e); err == nil {
			ps = append(ps, p)
		}
	}
	if len(ps) != 1 || ps[0].Coverage != changes.CoverageNone || ps[0].Reason == "" || len(ps[0].Files) != 0 {
		t.Fatalf("workspace/changes %+v, want coverage none with a reason", ps)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

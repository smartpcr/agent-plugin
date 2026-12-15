package retention_test

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store/sqlite"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/attachments"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
)

var bg = context.Background()

// image is a user message at seq, stamped at, attaching ref: an image block,
// or a stored file named in its text.
func image(t *testing.T, seq store.Seq, at time.Time, ref blob.Ref) store.Record {
	t.Helper()
	b := vocab.ImageBlock("image/png", ref.String())
	if ref.Kind == blob.KindFile {
		b = vocab.TextBlock("attached " + ref.String())
	}
	msg, err := vocab.RestoreMessage("m", vocab.RoleUser, nil, vocab.TextBlock("see"), b)
	if err != nil {
		t.Fatal(err)
	}
	d, err := event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: msg})
	if err != nil {
		t.Fatal(err)
	}
	r, err := d.Stamp(seq, at.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// spilled is a tool result at seq whose output went to spill file id, which
// the store logs as a blob_refs row.
func spilled(t *testing.T, seq store.Seq, at time.Time, id string) store.Record {
	t.Helper()
	msg, err := vocab.RestoreMessage("r", vocab.RoleTool, nil, vocab.ToolResultBlock("c0", false, vocab.TextPart("head")))
	if err != nil {
		t.Fatal(err)
	}
	d, err := event.ToolResult.Draft(event.Append(), event.ToolResultPayload{CallID: "c0", Message: msg, Spill: &event.Spill{Path: id, Bytes: 9}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := d.Stamp(seq, at.UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func put(t *testing.T, bs *blob.Store, text string) blob.Ref {
	t.Helper()
	ref, err := bs.Put(bg, blob.KindImage, strings.NewReader(text), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func write(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("spilled!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	age(t, path, mtime)
}

func age(t *testing.T, path string, mtime time.Time) {
	t.Helper()
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

// fixture is a home whose store holds a live session attaching blob a, a
// fresh fork of an expired parent that attached blob p, and an expired session
// that alone attached blob x; the expired sessions are retired.
type fixture struct {
	l       home.Layout
	db      string
	s       *sqlite.Store
	bs      *blob.Store
	now     time.Time
	a, p, x blob.Ref
}

func setup(t *testing.T) *fixture {
	t.Helper()
	l := temphome.New(t)
	f := &fixture{l: l, db: l.DB(), now: time.Now().Add(48 * time.Hour)}
	var err error
	if f.bs, err = blob.New(l); err != nil {
		t.Fatal(err)
	}
	// Without WithSpillDir the store leaves spill files to the collector.
	if f.s, err = sqlite.Open(bg, f.db, sqlite.WithClock(func() time.Time { return f.now })); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.s.Close(bg) })
	f.a, f.p = put(t, f.bs, "attachment"), put(t, f.bs, "fork parent")
	as, err := attachments.New(f.bs, attachments.Config{})
	if err != nil {
		t.Fatal(err)
	}
	fr, err := as.SaveFile(bg, "notes.txt", strings.NewReader("expired"))
	if err != nil {
		t.Fatal(err)
	}
	f.x = fr.Ref
	fresh, old := f.now.Add(-time.Hour), f.now.Add(-30*24*time.Hour)
	seed := func(id string, at time.Time, recs ...store.Record) {
		if err := f.s.Seed(bg, store.Header{ID: id, CreatedAt: at}, recs); err != nil {
			t.Fatal(err)
		}
	}
	seed("live", fresh, image(t, 0, fresh, f.a), spilled(t, 1, fresh, "live/kept.txt"), spilled(t, 2, fresh, "live/expired.txt"))
	seed("parent", old, image(t, 0, old, f.p))
	seed("gone", old, image(t, 0, old, f.x), spilled(t, 1, old, "gone/out.txt"))
	w, err := f.s.Create(bg, store.Header{ID: "fork"}, store.CreateOptions{ForkOf: &store.ForkOf{ID: "parent", Through: 0}})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Append(bg, store.Batch{First: 1, Records: []store.Record{spilled(t, 1, fresh, "fork/new.txt")}}); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(bg); err != nil {
		t.Fatal(err)
	}
	gone, err := f.s.Retire(bg, 7*24*time.Hour)
	if err != nil || strings.Join(gone, ",") != "gone,parent" && strings.Join(gone, ",") != "parent,gone" {
		t.Fatalf("Retire = %v, %v; want gone and parent", gone, err)
	}
	return f
}

func (f *fixture) collector(t *testing.T, cfg retention.Config) *retention.Collector {
	t.Helper()
	c, err := retention.New(f.l, f.bs, cfg, []retention.Source{f.s}, retention.WithClock(func() time.Time { return f.now }))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *fixture) object(t *testing.T, ref blob.Ref) string {
	t.Helper()
	p, ok := f.bs.Path(ref)
	if !ok {
		t.Fatalf("no path for %s", ref)
	}
	return p
}

// DH-T-STORAGE-13 / DH-D-STORAGE-9: of three old objects, the one a live
// message attaches and the one a retired parent attached, which its fork's
// copied events still cite, stay; only the one an expired, retired session
// alone cited goes, file, name links and all, and nothing the store holds
// names it. The store reopens consistent, and a second run removes nothing.
func TestCollectorRemovesOnlyTheUnreferencedObject(t *testing.T) {
	f := setup(t)
	ref, err := f.s.Referenced(bg, f.x.String())
	if err != nil || ref {
		t.Fatalf("Referenced(expired) = %v, %v; want false after retirement", ref, err)
	}
	cfg := retention.DefaultConfig()
	cfg.Batch = 2 // the three objects span two holds of gc.lock
	rep, err := f.collector(t, cfg).Run(bg)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Objects != 1 {
		t.Fatalf("Report.Objects = %d; want 1 (%+v)", rep.Objects, rep)
	}
	if !exists(f.object(t, f.a)) || !exists(f.object(t, f.p)) {
		t.Fatal("a referenced object was removed")
	}
	if exists(f.object(t, f.x)) {
		t.Fatal("the unreferenced expired object is still on disk")
	}
	if exists(filepath.Join(f.bs.Dir(), attachments.NamesDir, f.x.Digest[:2], f.x.Digest)) {
		t.Fatal("the removed object's name links are left, keeping its bytes")
	}
	if rc, err := f.bs.Open(bg, f.p); err != nil {
		t.Fatalf("the fork's inherited attachment does not open: %v", err)
	} else {
		_ = rc.Close()
	}

	if err := f.s.Close(bg); err != nil {
		t.Fatal(err)
	}
	if f.s, err = sqlite.Open(bg, f.db, sqlite.WithClock(func() time.Time { return f.now })); err != nil {
		t.Fatal(err)
	}
	chk, err := f.s.Check(bg)
	if err != nil || !chk.Clean() {
		t.Fatalf("Check after collection = %+v, %v", chk, err)
	}
	for _, r := range []blob.Ref{f.a, f.p} {
		if ok, err := f.s.Referenced(bg, r.String()); err != nil || !ok {
			t.Fatalf("Referenced(%s) after reopen = %v, %v", r, ok, err)
		}
	}
	if ok, _ := f.s.Referenced(bg, f.x.String()); ok {
		t.Fatal("a row or event still names the collected object")
	}
	again, err := f.collector(t, cfg).Run(bg)
	if err != nil || again.Objects != 0 {
		t.Fatalf("second run = %+v, %v; want nothing removed", again, err)
	}
}

// Spill files: a referenced one stays until MaxAge, an unreferenced one goes
// after the grace period with its emptied directory; a young unreferenced
// object, a fresh staging file and a file the store did not create stay;
// an old staging file goes; a symbolic link is neither followed nor deleted.
func TestCollectorSpillStagingAndLinks(t *testing.T) {
	f := setup(t)
	spill := f.l.Spill()
	made := time.Now()
	write(t, filepath.Join(spill, "live", "kept.txt"), made)
	write(t, filepath.Join(spill, "live", "expired.txt"), f.now.Add(-31*24*time.Hour))
	write(t, filepath.Join(spill, "gone", "out.txt"), made)
	age(t, filepath.Join(spill, "gone"), made)
	write(t, filepath.Join(spill, "fork", "new.txt"), made)
	young := put(t, f.bs, "young")
	age(t, f.object(t, young), f.now.Add(-time.Hour))
	tmp := filepath.Join(f.l.Blobs(), blob.TmpDir)
	write(t, filepath.Join(tmp, fsx.StagePrefix+"dead"), made)
	write(t, filepath.Join(tmp, fsx.StagePrefix+"live"), f.now)
	write(t, filepath.Join(tmp, "foreign"), made)

	outside := filepath.Join(t.TempDir(), "victim")
	write(t, outside, made)
	link := filepath.Join(filepath.Dir(f.object(t, f.x)), strings.Repeat("0", 64))
	linked := os.Symlink(outside, link) == nil

	var ran []string
	c := f.collector(t, retention.DefaultConfig())
	if err := c.Register("tasks", func(context.Context) error { ran = append(ran, "tasks"); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := c.Register("tasks", func(context.Context) error { return nil }); err == nil {
		t.Fatal("a step registered twice")
	}
	rep, err := c.Run(bg)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		filepath.Join(spill, "live", "kept.txt"):    true,
		filepath.Join(spill, "fork", "new.txt"):     true,
		filepath.Join(spill, "live", "expired.txt"): false,
		filepath.Join(spill, "gone"):                false,
		f.object(t, young):                          true,
		filepath.Join(tmp, fsx.StagePrefix+"dead"):  false,
		filepath.Join(tmp, fsx.StagePrefix+"live"):  true,
		filepath.Join(tmp, "foreign"):               true,
		outside:                                     true,
	} {
		if exists(path) != want {
			t.Errorf("%s exists = %v; want %v", path, !want, want)
		}
	}
	if linked && !exists(link) {
		t.Error("the collector deleted a symbolic link")
	}
	if rep.Spill != 2 || rep.Dirs != 1 || rep.Staging != 1 || strings.Join(rep.Steps, ",") != "tasks" || len(ran) != 1 {
		t.Fatalf("Report = %+v, steps ran %v", rep, ran)
	}
	if b, _ := os.ReadFile(outside); !bytes.Equal(b, []byte("spilled!!")) {
		t.Fatal("the link's target changed")
	}
}

// A linked ancestor directory is not walked: with blobs/v1/data and spill/<dir>
// pointing outside the home at files named like old, unreferenced objects and
// spill files, the collector reads and deletes nothing through them.
func TestCollectorSkipsLinkedAncestorDirectories(t *testing.T) {
	f := setup(t)
	old := f.now.Add(-30 * 24 * time.Hour)
	outside := t.TempDir()
	digest := strings.Repeat("ab", 32)
	victim := filepath.Join(outside, digest[:2], digest)
	write(t, victim, old)
	spillVictim := filepath.Join(outside, "out.txt")
	write(t, spillVictim, old)

	kdir := filepath.Join(f.bs.Dir(), string(blob.KindData))
	if err := os.Remove(kdir); err != nil && !os.IsNotExist(err) {
		t.Fatalf("data kind directory is not empty: %v", err)
	}
	if err := linkDir(outside, kdir); err != nil {
		t.Fatal(err)
	}
	if err := linkDir(outside, filepath.Join(f.l.Spill(), "linked")); err != nil {
		t.Fatal(err)
	}
	rep, err := f.collector(t, retention.DefaultConfig()).Run(bg)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{victim, spillVictim, kdir, filepath.Join(f.l.Spill(), "linked")} {
		if !exists(p) {
			t.Errorf("%s was deleted through a linked directory", p)
		}
	}
	if rep.Objects != 1 || rep.Spill != 0 {
		t.Fatalf("Report = %+v; want only the expired object", rep)
	}
}

// The attachment-name cleanup removes neither a linked digest directory nor,
// through a linked names/<2 hex> ancestor, an empty directory outside the home;
// the expired object itself still goes.
func TestCollectorKeepsLinkedAttachmentNameDirectories(t *testing.T) {
	for _, tc := range []struct {
		name string
		link func(f *fixture) (at string)
	}{
		{"digest", func(f *fixture) string {
			return filepath.Join(f.bs.Dir(), attachments.NamesDir, f.x.Digest[:2], f.x.Digest)
		}},
		{"ancestor", func(f *fixture) string {
			return filepath.Join(f.bs.Dir(), attachments.NamesDir, f.x.Digest[:2])
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			at := tc.link(f)
			unlock := func(path string, _ fs.DirEntry, _ error) error { _ = os.Chmod(path, 0o700); return nil }
			_ = filepath.WalkDir(at, unlock)
			if err := os.RemoveAll(at); err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			empty := outside // the digest link's target
			if tc.name == "ancestor" {
				empty = filepath.Join(outside, f.x.Digest)
				if err := os.Mkdir(empty, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := linkDir(outside, at); err != nil {
				t.Fatal(err)
			}
			rep, err := f.collector(t, retention.DefaultConfig()).Run(bg)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Objects != 1 || exists(f.object(t, f.x)) {
				t.Fatalf("Report = %+v; want the expired object removed", rep)
			}
			if !exists(at) {
				t.Errorf("the linked names directory %s was removed", at)
			}
			if !exists(empty) {
				t.Errorf("%s outside the home was removed through a link", empty)
			}
		})
	}
}

func TestConfigValidate(t *testing.T) {
	for _, c := range []retention.Config{
		{UnreferencedGrace: time.Minute, Batch: 1},
		{UnreferencedGrace: time.Hour, Batch: 0},
		{UnreferencedGrace: time.Hour, Batch: 1, SpillMaxAge: -1},
	} {
		if c.Validate() == nil {
			t.Errorf("Validate(%+v) = nil", c)
		}
	}
	if err := retention.DefaultConfig().Validate(); err != nil {
		t.Fatal(err)
	}
}

// New refuses an invalid config and a missing blob store; Register refuses a
// step without a name; a failing step stops the run, naming the step, and the
// steps after it do not run.
func TestCollectorRefusesAndStopsAtAFailingStep(t *testing.T) {
	l := temphome.New(t)
	bs, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := retention.New(l, bs, retention.Config{}, nil); err == nil {
		t.Error("New accepted an invalid config")
	}
	if _, err := retention.New(l, nil, retention.DefaultConfig(), nil); err == nil {
		t.Error("New accepted no blob store")
	}
	c, err := retention.New(l, bs, retention.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Register("", func(context.Context) error { return nil }); err == nil {
		t.Error("a step without a name was registered")
	}
	boom := errors.New("boom")
	after := false
	if err := c.Register("fails", func(context.Context) error { return boom }); err != nil {
		t.Fatal(err)
	}
	if err := c.Register("after", func(context.Context) error { after = true; return nil }); err != nil {
		t.Fatal(err)
	}
	rep, err := c.Run(bg)
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), `"fails"`) || len(rep.Steps) != 0 || after {
		t.Fatalf("Run = %+v, %v; after ran %v", rep, err, after)
	}
}

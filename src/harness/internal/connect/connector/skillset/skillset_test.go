package skillset_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector"
	"github.com/smartpcr/agent-plugin/src/harness/internal/connect/connector/skillset"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/retention"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/temphome"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

type entry struct {
	name string
	typ  byte
	mode int64
	body string
}

// archive writes a .tar.gz of entries into dir.
func archive(t *testing.T, dir string, entries ...entry) string {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: e.mode, Size: int64(len(e.body))}
		if e.typ == 0 {
			h.Typeflag, h.Mode = tar.TypeReg, max(e.mode, 0o644)
		}
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		if h.Typeflag == tar.TypeSymlink {
			h.Linkname = "/etc/passwd"
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "set.tar.gz")
	if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

var good = []entry{
	{name: "vendor-skills-abc/", typ: tar.TypeDir},
	{name: "vendor-skills-abc/guide/SKILL.md", body: "# Guide\n"},
	{name: "vendor-skills-abc/bin/run.sh", mode: 0o755, body: "#!/bin/sh\necho ok\n"},
}

// M5-TC-17 "Skill set only from a local directory".
func TestSkillSetOnlyFromLocalDirectory(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "skills")
	s := skillset.New(root)
	pin := "sha256:" + strings.Repeat("0", 64)
	for _, src := range []string{"https://codeload.github.com/vendor/skills/tar.gz/abc", "file:///tmp/set.tar.gz"} {
		if err := s.Register(skillset.Set{Name: "vendor", Source: src, Digest: pin}); !herr.Has(err, skillset.ReasonRemoteSkillset) {
			t.Fatalf("source %s = %v, want %s", src, err, skillset.ReasonRemoteSkillset)
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("a refused set wrote under the root: %v", err)
	}

	src := archive(t, t.TempDir(), good...)
	inspected, err := skillset.Inspect(ctx, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Register(skillset.Set{Name: "vendor", Source: src, Digest: inspected.Digest}); err != nil {
		t.Fatal(err)
	}
	if v := s.Accounts(ctx); len(v) != 1 || v[0].Phase != connector.Off {
		t.Fatalf("before install: %+v, want off", v)
	}
	if _, err := s.Install(ctx, "vendor"); err != nil {
		t.Fatal(err)
	}
	dir, m, err := s.Load(ctx, "vendor")
	if err != nil {
		t.Fatal(err)
	}
	if m.Digest != inspected.Digest || len(m.Files) != 2 {
		t.Fatalf("manifest = %+v, want the pinned digest and 2 files", m)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "guide", "SKILL.md")); err != nil || string(b) != "# Guide\n" {
		t.Fatalf("loaded SKILL.md = %q, %v", b, err)
	}
	if st, err := os.Stat(filepath.Join(dir, "bin", "run.sh")); err != nil || runtime.GOOS != "windows" && st.Mode()&0o100 == 0 {
		t.Fatalf("run.sh = %v, %v; want it kept executable", st, err)
	}
	if v := s.Accounts(ctx); v[0].Phase != connector.Connected {
		t.Fatalf("after install: %+v, want connected", v)
	}

	if err := os.WriteFile(filepath.Join(dir, "guide", "SKILL.md"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Load(ctx, "vendor"); !herr.Has(err, skillset.ReasonDigestMismatch) {
		t.Fatalf("load after tampering = %v, want %s", err, skillset.ReasonDigestMismatch)
	}
	if v := s.Accounts(ctx); v[0].Phase != connector.Failed || v[0].Problem != string(skillset.ReasonDigestMismatch) {
		t.Fatalf("after tampering: %+v, want failed with %s", v, skillset.ReasonDigestMismatch)
	}
}

// A manifest edited to misdescribe the installed files (a path or a size
// changed, its count and digest kept) fails Verify and Load.
func TestTamperedManifestIsRefused(t *testing.T) {
	ctx := context.Background()
	for name, edit := range map[string]func(*skillset.Manifest){
		"path": func(m *skillset.Manifest) { m.Files[0].Path = "guide/OTHER.md" },
		"size": func(m *skillset.Manifest) { m.Files[0].Size++ },
		"name": func(m *skillset.Manifest) { m.Name = "other" },
	} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "skills")
			s := skillset.New(root)
			src := archive(t, t.TempDir(), good...)
			in, err := skillset.Inspect(ctx, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Register(skillset.Set{Name: "vendor", Source: src, Digest: in.Digest}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Install(ctx, "vendor"); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(root, "vendor", skillset.ManifestName)
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			var m skillset.Manifest
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			edit(&m)
			if b, err = json.Marshal(m); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, b, 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Verify(ctx, "vendor"); !herr.Has(err, skillset.ReasonDigestMismatch) {
				t.Fatalf("verify of a manifest with a changed %s = %v, want %s", name, err, skillset.ReasonDigestMismatch)
			}
			if _, _, err := s.Load(ctx, "vendor"); err == nil {
				t.Fatal("load returned the tampered manifest")
			}
		})
	}
}

// A pin that does not match writes nothing and leaves the installed set as
// it was; a local directory is a source too.
func TestDigestMismatchWritesNothing(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "skills")
	s := skillset.New(root)
	srcDir := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(srcDir, "guide"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "guide", "SKILL.md"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := skillset.Inspect(ctx, srcDir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Register(skillset.Set{Name: "vendor", Source: srcDir, Digest: m.Digest}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Install(ctx, "vendor"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "guide", "SKILL.md"), []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Install(ctx, "vendor"); !herr.Has(err, skillset.ReasonDigestMismatch) {
		t.Fatalf("install of a changed source = %v, want %s", err, skillset.ReasonDigestMismatch)
	}
	if _, _, err := s.Load(ctx, "vendor"); err != nil {
		t.Fatalf("the installed set was disturbed: %v", err)
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 1 || entries[0].Name() != "vendor" {
		t.Fatalf("root holds %v, want only the installed set", entries)
	}
}

// DH-T-TAR-1: each unsafe or unexpected archive is refused and nothing is
// written.
func TestBadArchivesAreRefused(t *testing.T) {
	top := entry{name: "set/", typ: tar.TypeDir}
	cases := map[string][]entry{
		"dot-dot":       {top, {name: "set/../escape.md", body: "x"}},
		"absolute":      {{name: "/etc/set/x.md", body: "x"}},
		"backslash":     {top, {name: `set/a\..\b.md`, body: "x"}},
		"two-tops":      {top, {name: "set/a.md", body: "x"}, {name: "other/b.md", body: "x"}},
		"top-file":      {{name: "README.md", body: "x"}},
		"symlink":       {top, {name: "set/link", typ: tar.TypeSymlink}},
		"repeated-path": {top, {name: "set/a.md", body: "x"}, {name: "set/a.md", body: "y"}},
		"over-the-cap":  {top, {name: "set/big.md", body: strings.Repeat("x", 65)}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "skills")
			s := skillset.New(root)
			src := archive(t, t.TempDir(), entries...)
			if err := s.Register(skillset.Set{Name: "vendor", Source: src, Digest: "sha256:" + strings.Repeat("0", 64), MaxBytes: 64}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Install(context.Background(), "vendor"); !herr.Has(err, skillset.ReasonBadArchive) {
				t.Fatalf("install = %v, want %s", err, skillset.ReasonBadArchive)
			}
			if entries, _ := os.ReadDir(root); len(entries) != 0 {
				t.Fatalf("a refused archive wrote %v", entries)
			}
		})
	}
}

// M5-TC-17 through the registrant: connector.skillset installs the pinned
// local archive and its skills reach skill.registry; a changed installed copy
// is not loaded, and a set from a URL fails the component.
func TestRegistrantLoadsCheckedSkills(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	reg := skill.New(skill.Default(), nil)
	if _, err := skill.Key.Provide(root, reg); err != nil {
		t.Fatal(err)
	}
	src := archive(t, t.TempDir(), entry{name: "set/guide/SKILL.md", body: "---\ndescription: The vendor guide\n---\nRead the guide.\n"})
	in, err := skillset.Inspect(ctx, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "skills")
	use := func(sets ...skillset.Set) error {
		f, err := root.Use(skillset.Component, skillset.Config{Root: dir, Sets: sets})
		if err == nil {
			t.Cleanup(f.Dispose)
			err = f.Wait()
		}
		return err
	}
	if err := use(skillset.Set{Name: "remote", Source: "https://example.com/set.tar.gz", Digest: in.Digest}); !herr.Has(err, skillset.ReasonRemoteSkillset) {
		t.Fatalf("a URL set = %v, want %s", err, skillset.ReasonRemoteSkillset)
	}
	if err := use(skillset.Set{Name: "vendor", Source: src, Digest: in.Digest}); err != nil {
		t.Fatal(err)
	}
	cat, err := reg.Snapshot(ctx, skill.View{})
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := cat.Lookup("guide"); !ok || e.Description != "The vendor guide" || e.Provider != skillset.ComponentName+".vendor" {
		t.Fatalf("catalogue %+v; want the set's guide skill", cat)
	}
	d, err := reg.Load(ctx, skill.View{}, "guide", skill.ByModel)
	if err != nil || !strings.Contains(d.Body.Text, "Read the guide.") {
		t.Fatalf("load = %+v, %v", d, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vendor", "guide", "SKILL.md"), []byte("---\ndescription: x\n---\ntampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if d, err := reg.Load(ctx, skill.View{}, "guide", skill.ByModel); err == nil {
		t.Fatalf("a tampered skill loaded: %q", d.Body.Text)
	}
}

// The registrant's retention step removes, once stale, the installed sets no
// longer configured and an interrupted install's staging copies; a configured
// set is kept whatever its age, as are recent and foreign entries. The step
// goes when the registrant unloads.
func TestRetentionSweepsUnconfiguredSets(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	if _, err := skill.Key.Provide(root, skill.New(skill.Default(), nil)); err != nil {
		t.Fatal(err)
	}
	l := temphome.New(t)
	bs, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	c, err := retention.New(l, bs, retention.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := retention.Key.Provide(root, c); err != nil {
		t.Fatal(err)
	}
	src := archive(t, t.TempDir(), entry{name: "set/guide/SKILL.md", body: "---\ndescription: d\n---\nbody\n"})
	in, err := skillset.Inspect(ctx, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "skills")
	for _, d := range []string{"gone", ".vendor-123", ".vendor-456.old", "fresh", "Foreign"} {
		if err := os.MkdirAll(filepath.Join(dir, d, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f, err := root.Use(skillset.Component, skillset.Config{Root: dir, Sets: []skillset.Set{{Name: "vendor", Source: src, Digest: in.Digest}}})
	if err == nil {
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-2 * skillset.StaleAfter)
	for _, d := range []string{"vendor", "gone", ".vendor-123", ".vendor-456.old", "Foreign"} {
		if err := os.Chtimes(filepath.Join(dir, d), stale, stale); err != nil {
			t.Fatal(err)
		}
	}
	r, err := c.Run(ctx)
	if err != nil || !slices.Contains(r.Steps, skillset.ComponentName+":"+dir) {
		t.Fatalf("run = %+v, %v; want the registrant's step", r, err)
	}
	var left []string
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		left = append(left, e.Name())
	}
	if want := []string{"Foreign", "fresh", "vendor"}; !slices.Equal(left, want) {
		t.Fatalf("left %v; want %v", left, want)
	}
	f.Dispose()
	if r, err := c.Run(ctx); err != nil || len(r.Steps) != 0 {
		t.Fatalf("after unload run = %+v, %v; want no step", r, err)
	}
}

// Sessions on one home share the install root, and the retention duty runs in
// whichever of them holds the lease, judging "configured" by its own sets. A
// set another live session uses is kept, since each use refreshes it; one
// swept while that session was idle is reinstalled from its pinned source at
// its next use.
func TestSweepSparesAnotherSessionsSet(t *testing.T) {
	ctx := context.Background()
	src := archive(t, t.TempDir(), entry{name: "set/guide/SKILL.md", body: "# Guide\n"})
	in, err := skillset.Inspect(ctx, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "skills")
	user, sweeper := skillset.New(root), skillset.New(root)
	if err := user.Register(skillset.Set{Name: "vendor", Source: src, Digest: in.Digest}); err != nil {
		t.Fatal(err)
	}
	if _, err := user.Install(ctx, "vendor"); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(root, "vendor")
	stale := time.Now().Add(-2 * skillset.StaleAfter)
	if err := os.Chtimes(installed, stale, stale); err != nil {
		t.Fatal(err)
	}
	if _, _, err := user.Load(ctx, "vendor"); err != nil {
		t.Fatal(err)
	}
	if n, err := sweeper.Sweep(ctx, time.Now().Add(-skillset.StaleAfter)); err != nil || n != 0 {
		t.Fatalf("sweep after a use removed %d, %v; want the set kept", n, err)
	}

	if err := os.Chtimes(installed, stale, stale); err != nil {
		t.Fatal(err)
	}
	if n, err := sweeper.Sweep(ctx, time.Now().Add(-skillset.StaleAfter)); err != nil || n != 1 {
		t.Fatalf("sweep of an idle set removed %d, %v; want 1", n, err)
	}
	dir, m, err := user.Load(ctx, "vendor")
	if err != nil || m.Digest != in.Digest {
		t.Fatalf("load after the sweep = %+v, %v; want the set reinstalled", m, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "guide", "SKILL.md")); err != nil || string(b) != "# Guide\n" {
		t.Fatalf("reinstalled SKILL.md = %q, %v", b, err)
	}
}
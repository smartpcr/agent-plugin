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
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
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

// newService is a Service over root that releases its references when t ends,
// before root is removed.
func newService(t *testing.T, root string) *skillset.Service {
	s := skillset.New(root)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// installed is where root keeps the version digest of set name.
func installed(root, name, digest string) string {
	return filepath.Join(root, name, strings.TrimPrefix(digest, "sha256:"))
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
	s := newService(t, root)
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
			s := newService(t, root)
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
			p := filepath.Join(installed(root, "vendor", in.Digest), skillset.ManifestName)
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
	s := newService(t, root)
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
	entries = slices.DeleteFunc(entries, func(e os.DirEntry) bool { return e.Name() == ".refs" })
	if len(entries) != 1 || entries[0].Name() != "vendor" {
		t.Fatalf("root holds %v, want only the installed set", entries)
	}
	if vers, _ := os.ReadDir(filepath.Join(root, "vendor")); len(vers) != 1 || vers[0].Name() != filepath.Base(installed(root, "vendor", m.Digest)) {
		t.Fatalf("the set holds %v, want only the pinned version", vers)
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
		"manifest-name": {top, {name: "set/a.md", body: "x"}, {name: "set/" + skillset.ManifestName, body: "{}"}},
		"manifest-case": {top, {name: "set/a.md", body: "x"}, {name: "set/.SkillSet.JSON", body: "{}"}},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "skills")
			s := newService(t, root)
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

// A source directory holding a top-level file named as the manifest is
// refused: installing it would overwrite the manifest, so the install would
// succeed and every later Verify and Load fail. The name is fine below the top.
func TestDirectoryWithManifestNameIsRefused(t *testing.T) {
	ctx := context.Background()
	srcDir := filepath.Join(t.TempDir(), "src")
	if err := os.MkdirAll(filepath.Join(srcDir, "guide"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "guide", skillset.ManifestName), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := skillset.Inspect(ctx, srcDir, 0); err != nil {
		t.Fatalf("a nested %s = %v, want it accepted", skillset.ManifestName, err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, skillset.ManifestName), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := skillset.Inspect(ctx, srcDir, 0); !herr.Has(err, skillset.ReasonBadArchive) {
		t.Fatalf("inspect = %v, want %s", err, skillset.ReasonBadArchive)
	}
	root := filepath.Join(t.TempDir(), "skills")
	s := newService(t, root)
	if err := s.Register(skillset.Set{Name: "vendor", Source: srcDir, Digest: "sha256:" + strings.Repeat("0", 64)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Install(ctx, "vendor"); !herr.Has(err, skillset.ReasonBadArchive) {
		t.Fatalf("install = %v, want %s", err, skillset.ReasonBadArchive)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("a refused set wrote %v", entries)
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
	if s, ok := skillset.Key.Lookup(root); !ok {
		t.Fatal("the registrant provides no service")
	} else if v := s.Accounts(ctx); len(v) != 1 || v[0].Connector != "vendor" || v[0].Phase != connector.Connected {
		t.Fatalf("accounts %+v; want vendor, connected", v)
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
	if err := os.WriteFile(filepath.Join(installed(dir, "vendor", in.Digest), "guide", "SKILL.md"), []byte("---\ndescription: x\n---\ntampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if d, err := reg.Load(ctx, skill.View{}, "guide", skill.ByModel); err == nil {
		t.Fatalf("a tampered skill loaded: %q", d.Body.Text)
	}
}

// newCollector is a retention collector over a fresh home.
func newCollector(t *testing.T) *retention.Collector {
	t.Helper()
	l := temphome.New(t)
	bs, err := blob.New(l)
	if err != nil {
		t.Fatal(err)
	}
	c, err := retention.New(l, bs, retention.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// loads is signalled each time a fiber under root becomes active.
func loads(t *testing.T, root *cordis.Context) <-chan struct{} {
	ch := make(chan struct{}, 1)
	t.Cleanup(root.Internal().OnStatus(func(_ *cordis.Fiber, _, next cordis.FiberState) {
		if next == cordis.Active {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}))
	return ch
}

// runsStep reports whether a run of c runs step, running c again after each
// load under root until the registrant's injection has settled.
func runsStep(t *testing.T, c *retention.Collector, step string, loaded <-chan struct{}) bool {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		r, err := c.Run(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(r.Steps, step) {
			return true
		}
		select {
		case <-loaded:
		case <-timeout:
			return false
		}
	}
}

// writeManifest makes dir look like publish wrote it for version digest of
// set.
func writeManifest(t *testing.T, dir, set, digest string) {
	t.Helper()
	b, err := json.Marshal(skillset.Manifest{Name: set, Digest: digest})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, skillset.ManifestName), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// The registrant's retention step follows the collector: registered when one
// is provided after the registrant loaded and moved to one that replaces it.
// Once stale it removes what publish wrote and nothing references: a set no
// longer configured and an interrupted install's staging copies. A
// configured set is kept whatever its age, as are recent entries and those
// publish did not write, lowercase or not. The step goes when the registrant
// unloads.
func TestRetentionSweepsUnconfiguredSets(t *testing.T) {
	ctx := context.Background()
	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	if _, err := skill.Key.Provide(root, skill.New(skill.Default(), nil)); err != nil {
		t.Fatal(err)
	}
	src := archive(t, t.TempDir(), entry{name: "set/guide/SKILL.md", body: "---\ndescription: d\n---\nbody\n"})
	in, err := skillset.Inspect(ctx, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "skills")
	hx, other := strings.TrimPrefix(in.Digest, "sha256:"), strings.Repeat("a", 64)
	pinned := "sha256:" + other
	// By set: an unconfigured set, an interrupted install's two staging
	// copies, a pin vendor no longer has, a recent set, and three that
	// publish did not write: an upper-case name, a version without a
	// manifest beside a person's notes, and a manifest naming another set.
	fixtures := map[string][2]string{
		"gone/" + other:              {"gone", pinned},
		"vendor/." + hx + "-123":     {"vendor", in.Digest},
		"vendor/." + hx + "-456.old": {},
		"vendor/" + other:            {"vendor", pinned},
		"fresh/" + other:             {"fresh", pinned},
		"Foreign/" + other:           {"Foreign", pinned},
		"notes/" + other:             {},
		"mislabelled/" + other:       {"other", pinned},
	}
	for d, m := range fixtures {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if m[0] != "" {
			writeManifest(t, filepath.Join(dir, d), m[0], m[1])
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "notes", "todo.md"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}

	f, err := root.Use(skillset.Component, skillset.Config{Root: dir, Sets: []skillset.Set{{Name: "vendor", Source: src, Digest: in.Digest}}})
	if err == nil {
		t.Cleanup(f.Dispose)
		err = f.Wait()
	}
	if err != nil {
		t.Fatal(err)
	}
	step := skillset.ComponentName + ":" + dir
	loaded := loads(t, root)
	first, second := newCollector(t), newCollector(t)
	h, err := retention.Key.Provide(root, first)
	if err != nil {
		t.Fatal(err)
	}
	if !runsStep(t, first, step, loaded) {
		t.Fatal("a collector provided after the registrant loaded never ran its step")
	}
	h.Dispose()
	if _, err := retention.Key.Provide(root, second); err != nil {
		t.Fatal(err)
	}
	if !runsStep(t, second, step, loaded) {
		t.Fatal("the replacing collector never ran the registrant's step")
	}
	if r, err := first.Run(ctx); err != nil || slices.Contains(r.Steps, step) {
		t.Fatalf("the replaced collector ran %+v, %v; want the step gone", r, err)
	}

	stale := time.Now().Add(-2 * skillset.StaleAfter)
	for d := range fixtures {
		if !strings.HasPrefix(d, "fresh/") {
			if err := os.Chtimes(filepath.Join(dir, d), stale, stale); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Chtimes(installed(dir, "vendor", in.Digest), stale, stale); err != nil {
		t.Fatal(err)
	}
	if !runsStep(t, second, step, loaded) {
		t.Fatal("the step did not run")
	}
	var left []string
	all, _ := filepath.Glob(filepath.Join(dir, "*", "*"))
	for _, p := range all {
		if rel, _ := filepath.Rel(dir, p); !strings.HasPrefix(rel, ".refs") {
			left = append(left, filepath.ToSlash(rel))
		}
	}
	slices.Sort(left)
	want := []string{"Foreign/" + other, "fresh/" + other, "mislabelled/" + other, "notes/" + other, "notes/todo.md", "vendor/" + hx}
	if !slices.Equal(left, want) {
		t.Fatalf("left %v; want %v", left, want)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "notes", "todo.md")); err != nil || string(b) != "mine" {
		t.Fatalf("a directory publish did not write was disturbed: %q, %v", b, err)
	}
	f.Dispose()
	if r, err := second.Run(ctx); err != nil || len(r.Steps) != 0 {
		t.Fatalf("after unload run = %+v, %v; want no step", r, err)
	}
}

// Sessions on one home share the install root, and the retention duty runs in
// whichever holds the lease, knowing only its own sets. A set another live
// service installed is referenced home-wide, so a sweep keeps it however
// idle; once that service closes, the set is no one's and goes.
func TestSweepSparesAnotherSessionsSet(t *testing.T) {
	ctx := context.Background()
	src := archive(t, t.TempDir(), entry{name: "set/guide/SKILL.md", body: "# Guide\n"})
	in, err := skillset.Inspect(ctx, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "skills")
	user, sweeper := newService(t, root), newService(t, root)
	if err := user.Register(skillset.Set{Name: "vendor", Source: src, Digest: in.Digest}); err != nil {
		t.Fatal(err)
	}
	if _, err := user.Install(ctx, "vendor"); err != nil {
		t.Fatal(err)
	}
	// The archive moves away: the installed copy is now the only one.
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	inst := installed(root, "vendor", in.Digest)
	stale := time.Now().Add(-2 * skillset.StaleAfter)
	if err := os.Chtimes(inst, stale, stale); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Now().Add(-skillset.StaleAfter)
	if n, err := sweeper.Sweep(ctx, cutoff); err != nil || n != 0 {
		t.Fatalf("sweep of another service's idle set removed %d, %v; want it kept", n, err)
	}
	if _, _, err := user.Load(ctx, "vendor"); err != nil {
		t.Fatalf("load after another service's sweep = %v", err)
	}

	if err := user.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(inst, stale, stale); err != nil {
		t.Fatal(err)
	}
	if n, err := sweeper.Sweep(ctx, cutoff); err != nil || n != 1 {
		t.Fatalf("sweep of a set no service references removed %d, %v; want 1", n, err)
	}
	if _, err := os.Stat(inst); !os.IsNotExist(err) {
		t.Fatalf("the unreferenced set is still installed: %v", err)
	}
}

// Two live services on one home pin one name to different versions. Each
// installs its own copy; neither install disturbs the other's, a sweep keeps
// both while they are referenced, and a service that moves to a new pin
// releases the old one.
func TestTwoPinsOfOneNameCoexist(t *testing.T) {
	ctx := context.Background()
	srcA := archive(t, t.TempDir(), entry{name: "set/guide/SKILL.md", body: "# A\n"})
	srcB := archive(t, t.TempDir(), entry{name: "set/guide/SKILL.md", body: "# B\n"})
	inA, err := skillset.Inspect(ctx, srcA, 0)
	if err != nil {
		t.Fatal(err)
	}
	inB, err := skillset.Inspect(ctx, srcB, 0)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "skills")
	a, b, sweeper := newService(t, root), newService(t, root), newService(t, root)
	if err := a.Register(skillset.Set{Name: "vendor", Source: srcA, Digest: inA.Digest}); err != nil {
		t.Fatal(err)
	}
	if err := b.Register(skillset.Set{Name: "vendor", Source: srcB, Digest: inB.Digest}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Install(ctx, "vendor"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Install(ctx, "vendor"); err != nil {
		t.Fatal(err)
	}
	read := func(s *skillset.Service, want string) {
		t.Helper()
		dir, _, err := s.Load(ctx, "vendor")
		if err != nil {
			t.Fatalf("load of the %s pin = %v", want, err)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "guide", "SKILL.md")); err != nil || string(got) != want {
			t.Fatalf("loaded %q, %v; want %q", got, err, want)
		}
	}
	read(a, "# A\n")
	read(b, "# B\n")

	stale := time.Now().Add(-2 * skillset.StaleAfter)
	for _, d := range []string{inA.Digest, inB.Digest} {
		if err := os.Chtimes(installed(root, "vendor", d), stale, stale); err != nil {
			t.Fatal(err)
		}
	}
	cutoff := time.Now().Add(-skillset.StaleAfter)
	if n, err := sweeper.Sweep(ctx, cutoff); err != nil || n != 0 {
		t.Fatalf("sweep of two referenced pins removed %d, %v; want both kept", n, err)
	}
	read(a, "# A\n")
	read(b, "# B\n")

	// a moves to b's pin: its old version is no one's and goes.
	if err := a.Register(skillset.Set{Name: "vendor", Source: srcB, Digest: inB.Digest}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Install(ctx, "vendor"); err != nil {
		t.Fatal(err)
	}
	read(a, "# B\n")
	if n, err := sweeper.Sweep(ctx, cutoff); err != nil || n != 1 {
		t.Fatalf("sweep after a left its pin removed %d, %v; want 1", n, err)
	}
	if _, err := os.Stat(installed(root, "vendor", inA.Digest)); !os.IsNotExist(err) {
		t.Fatalf("the released pin is still installed: %v", err)
	}
	read(b, "# B\n")
}

// Installing a pin whose copy was damaged replaces the copy, a copy that is
// gone is reinstalled by Load from the pinned source, and a set never
// registered is refused by each.
func TestDamagedOrGoneCopyIsReplaced(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "skills")
	s := newService(t, root)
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
	dir := installed(root, "vendor", in.Digest)
	skillMD := filepath.Join(dir, "guide", "SKILL.md")
	if err := os.WriteFile(skillMD, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Install(ctx, "vendor"); err != nil {
		t.Fatalf("install over a damaged copy: %v", err)
	}
	if b, err := os.ReadFile(skillMD); err != nil || string(b) != "# Guide\n" {
		t.Fatalf("SKILL.md after the reinstall = %q, %v", b, err)
	}
	if ents, err := os.ReadDir(filepath.Join(root, "vendor")); err != nil || len(ents) != 1 {
		t.Fatalf("set directory holds %v, %v; want only the version", ents, err)
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	got, m, err := s.Load(ctx, "vendor")
	if err != nil || got != dir || m.Digest != in.Digest {
		t.Fatalf("load of a gone copy = %s, %+v, %v; want it reinstalled", got, m, err)
	}
	if b, err := os.ReadFile(skillMD); err != nil || string(b) != "# Guide\n" {
		t.Fatalf("SKILL.md after the load = %q, %v", b, err)
	}

	if _, err := s.Install(ctx, "other"); err == nil {
		t.Error("installed a set never registered")
	}
	if _, _, err := s.Load(ctx, "other"); err == nil {
		t.Error("loaded a set never registered")
	}
	if _, err := s.Verify(ctx, "other"); err == nil {
		t.Error("verified a set never registered")
	}
}

// With no root configured the sets install under the home, and the registry
// lists only the set's directories that hold a SKILL.md; with no home either,
// the component fails.
func TestRegistrantInstallsUnderTheHome(t *testing.T) {
	ctx := context.Background()
	if it := skillset.Item(); it.Name != skillset.ComponentName || it.Component != skillset.Component || it.Config == nil {
		t.Fatalf("item %+v", it)
	}
	bare := cordis.New()
	bare.Loggers().ClearExporters()
	t.Cleanup(bare.Dispose)
	if _, err := skill.Key.Provide(bare, skill.New(skill.Default(), nil)); err != nil {
		t.Fatal(err)
	}
	f, err := bare.Use(skillset.Component, skillset.Config{})
	if err == nil {
		t.Cleanup(f.Dispose)
		err = f.Wait()
	}
	if !herr.Has(err, skillset.ReasonBadSkillset) {
		t.Fatalf("no root and no home = %v, want %s", err, skillset.ReasonBadSkillset)
	}

	root := cordis.New()
	root.Loggers().ClearExporters()
	t.Cleanup(root.Dispose)
	reg := skill.New(skill.Default(), nil)
	if _, err := skill.Key.Provide(root, reg); err != nil {
		t.Fatal(err)
	}
	l := temphome.New(t)
	if _, err := home.Key.Provide(root, l); err != nil {
		t.Fatal(err)
	}
	src := archive(t, t.TempDir(),
		entry{name: "set/README.md", body: "not a skill\n"},
		entry{name: "set/notes/todo.txt", body: "no SKILL.md here\n"},
		entry{name: "set/guide/SKILL.md", body: "---\ndescription: The vendor guide\n---\nRead the guide.\n"})
	in, err := skillset.Inspect(ctx, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	f, err = root.Use(skillset.Component, skillset.Config{Sets: []skillset.Set{{Name: "vendor", Source: src, Digest: in.Digest}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Dispose)
	if err := f.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(installed(filepath.Join(l.Root(), "connectors", "skillsets"), "vendor", in.Digest)); err != nil {
		t.Fatalf("not installed under the home: %v", err)
	}
	cat, err := reg.Snapshot(ctx, skill.View{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Entries) != 1 || cat.Entries[0].Name != "guide" {
		t.Fatalf("catalogue %+v; want only the guide skill", cat.Entries)
	}
}

// Register refuses a relative source, a bad name and a bad pin; Inspect
// refuses a directory that holds no file, more bytes than its limit or a
// source that does not exist, and a cancelled read.
func TestBadSetsAreRefused(t *testing.T) {
	ctx := context.Background()
	s := newService(t, filepath.Join(t.TempDir(), "skills"))
	abs := t.TempDir()
	pin := "sha256:" + strings.Repeat("0", 64)
	for name, set := range map[string]skillset.Set{
		"relative": {Name: "vendor", Source: "set.tar.gz", Digest: pin},
		"name":     {Name: "Vendor_1", Source: abs, Digest: pin},
		"pin":      {Name: "vendor", Source: abs, Digest: "sha256:abc"},
	} {
		if err := s.Register(set); !herr.Has(err, skillset.ReasonBadSkillset) {
			t.Errorf("register with a bad %s = %v, want %s", name, err, skillset.ReasonBadSkillset)
		}
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.MkdirAll(filepath.Join(empty, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := skillset.Inspect(ctx, empty, 0); !herr.Has(err, skillset.ReasonBadArchive) {
		t.Errorf("inspect of an empty directory = %v, want %s", err, skillset.ReasonBadArchive)
	}
	big := t.TempDir()
	if err := os.WriteFile(filepath.Join(big, "a.md"), []byte(strings.Repeat("x", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := skillset.Inspect(ctx, big, 10); !herr.Has(err, skillset.ReasonBadArchive) {
		t.Errorf("inspect over the limit = %v, want %s", err, skillset.ReasonBadArchive)
	}
	if _, err := skillset.Inspect(ctx, filepath.Join(abs, "missing"), 0); err == nil {
		t.Error("inspected a source that does not exist")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := skillset.Inspect(cancelled, big, 0); err == nil {
		t.Error("inspected with a cancelled context")
	}
}

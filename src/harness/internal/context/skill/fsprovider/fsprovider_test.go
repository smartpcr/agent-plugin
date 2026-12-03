package fsprovider_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/fsprovider"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
)

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func skillMD(desc string, extra ...string) string {
	return "---\ndescription: " + desc + "\n" + strings.Join(extra, "\n") + "\n---\n# Body of " + desc + "\n"
}

// homes is a temp project (with a .git marker and a nested working
// directory) and a temp harness home.
func homes(t *testing.T) (project, wd, home string) {
	t.Helper()
	project, home = t.TempDir(), t.TempDir()
	wd = filepath.Join(project, "src", "pkg")
	if err := os.MkdirAll(filepath.Join(project, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wd, 0o755); err != nil {
		t.Fatal(err)
	}
	return project, wd, home
}

// registry mounts the filesystem providers over the local seam, beside an
// embedded provider, the Office skills and the held-open plugin seam.
func registry(t *testing.T, cfg fsprovider.Config, embedded ...skill.Definition) *skill.Service {
	t.Helper()
	c := cordis.New()
	t.Cleanup(c.Dispose)
	r := skill.New(skill.Default(), nil)
	f, err := fsprovider.New(local.New(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, reg := range f.Registrations() {
		if _, err := r.RegisterProvider(c, reg.Provider, reg.Options); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []struct {
		p skill.Provider
		o skill.ProviderOptions
	}{
		{skill.Static(embedded...), skill.ProviderOptions{Name: "skill.builtin", Class: skill.ClassEmbedded, Rank: 1}},
		{office.Provider{}, office.Options()},
		{skill.NoPlugins{}, skill.ProviderOptions{Name: "skill.plugins", Class: skill.ClassPlugin}},
	} {
		if _, err := r.RegisterProvider(c, p.p, p.o); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// split parts a catalogue's entries into the ones under test and the embedded
// Office skills.
func split(cat skill.Catalogue) (entries, officeSkills []skill.Entry) {
	for _, e := range cat.Entries {
		if e.Provider == office.Name {
			officeSkills = append(officeSkills, e)
		} else {
			entries = append(entries, e)
		}
	}
	return entries, officeSkills
}

// Scenario: Project skill overrides user and binary skill -- a temp project
// and user directory each hold skill `review` and the binary holds `review`:
// one `review` is listed, with source project, and the others are shadowed.
// The Office provider lists its four embedded skills (H-11, closed at 36.5)
// beside them; the plugin seam lists nothing (H-12).
//
//dsh:test DH-T-CONTEXT-19
func TestProjectSkillOverridesUserAndBinary(t *testing.T) {
	project, wd, home := homes(t)
	put(t, filepath.Join(project, ".dsh", "skills", "review", "SKILL.md"), skillMD("project review"))
	put(t, filepath.Join(project, ".dsh", "skills", "review", "checklist.md"), "- one\n")
	put(t, filepath.Join(home, "skills", "review.md"), skillMD("user review"))
	cfg := fsprovider.Default()
	cfg.HarnessHome = home
	bin := skill.Definition{Entry: skill.Entry{Candidate: skill.Candidate{Name: "review", Description: "binary review", ModelInvocable: true}}}
	r := registry(t, cfg, bin)

	cat, err := r.Snapshot(context.Background(), skill.View{Dir: wd})
	if err != nil {
		t.Fatal(err)
	}
	entries, officeSkills := split(cat)
	if len(entries) != 1 || entries[0].Name != "review" || entries[0].Class != skill.ClassProject {
		t.Fatalf("entries = %+v", entries)
	}
	if len(officeSkills) != 4 {
		t.Fatalf("Office skills = %+v, want 4", officeSkills)
	}
	var shadowed []skill.Class
	for _, e := range cat.Shadowed {
		shadowed = append(shadowed, e.Class)
	}
	if !slices.Equal(shadowed, []skill.Class{skill.ClassUser, skill.ClassEmbedded}) {
		t.Fatalf("shadowed = %v", shadowed)
	}
	if cat.Incomplete || len(cat.Skipped) != 0 {
		t.Fatalf("incomplete %v, skipped %+v", cat.Incomplete, cat.Skipped)
	}
	d, err := r.Load(context.Background(), skill.View{Dir: wd}, "review", skill.ByModel)
	if err != nil {
		t.Fatal(err)
	}
	if d.Body.Text != "# Body of project review\n" || d.Body.Digest == "" || !slices.Equal(d.Body.Resources, []string{"checklist.md"}) {
		t.Fatalf("loaded %+v", d.Body)
	}
}

// The front-matter grammar: strict booleans, whenToUse, a name the front
// matter gives; one level only; a bad entry is skipped with its reason and
// does not hide its siblings; authority-claiming keys are ignored with a
// diagnostic; a missing root appears later.
//
//dsh:test DH-T-CONTEXT-20
func TestFrontMatterAndOneLevel(t *testing.T) {
	_, wd, home := homes(t)
	root := filepath.Join(home, "skills")
	put(t, filepath.Join(root, "people", "SKILL.md"), skillMD("people only", "disable-model-invocation: true", "whenToUse: when asked"))
	put(t, filepath.Join(root, "quiet.md"), skillMD("not for users", "user-invocable: false", "allowed-tools: [shell]"))
	put(t, filepath.Join(root, "renamed.md"), skillMD("renamed", "name: other"))
	put(t, filepath.Join(root, "yes.md"), skillMD("loose bool", "user-invocable: yes"))
	put(t, filepath.Join(root, "broken.md"), "---\ndescription: [unclosed\n---\n")
	put(t, filepath.Join(root, "deep", "nested", "SKILL.md"), skillMD("too deep"))
	put(t, filepath.Join(root, "notes.txt"), "ignored")
	cfg := fsprovider.Default()
	cfg.HarnessHome = home
	agents := filepath.Join(t.TempDir(), "later")
	cfg.AgentsHome = agents
	r := registry(t, cfg)
	v := skill.View{Dir: wd}

	cat, err := r.Snapshot(context.Background(), v)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]skill.Entry{}
	entries, _ := split(cat)
	for _, e := range entries {
		got[e.Name] = e
	}
	if len(got) != 3 {
		t.Fatalf("entries = %+v", entries)
	}
	if p := got["people"]; p.ModelInvocable || !p.UserInvocable || p.WhenToUse != "when asked" {
		t.Errorf("people = %+v", p)
	}
	if q := got["quiet"]; !q.ModelInvocable || q.UserInvocable || len(q.Diagnostics) != 1 || !strings.Contains(q.Diagnostics[0], "allowed-tools") {
		t.Errorf("quiet = %+v", q)
	}
	if _, ok := got["other"]; !ok {
		t.Errorf("the front matter's name was not used: %+v", got)
	}
	var skipped []string
	for _, s := range cat.Skipped {
		skipped = append(skipped, s.Name)
		if !strings.HasPrefix(s.Reason, "skill/invalid-front-matter") {
			t.Errorf("%s skipped for %q", s.Name, s.Reason)
		}
	}
	if !slices.Equal(skipped, []string{"broken", "yes"}) {
		t.Fatalf("skipped = %v", skipped)
	}

	put(t, filepath.Join(agents, "skills", "late.md"), skillMD("appeared later"))
	r = registry(t, cfg)
	if cat, _ = r.Snapshot(context.Background(), v); !slices.ContainsFunc(cat.Entries, func(e skill.Entry) bool { return e.Name == "late" }) {
		t.Fatalf("a root created later is not read: %+v", cat.Entries)
	}
}

// A project skill whose link leaves the project root is refused with
// fs/sandbox-denied; a body over the read bound is refused at load with its
// size and path, never truncated.
//
//dsh:test DH-T-CONTEXT-20
func TestContainmentAndSize(t *testing.T) {
	project, wd, _ := homes(t)
	outside := filepath.Join(t.TempDir(), "secret.md")
	put(t, outside, skillMD("outside"))
	skills := filepath.Join(project, ".agents", "skills")
	put(t, filepath.Join(skills, "big.md"), skillMD("big")+strings.Repeat("x", fsprovider.MaxFileBytes))
	cfg := fsprovider.Default()
	cfg.IncludeUserRoots = false
	linked := os.Symlink(outside, filepath.Join(skills, "escape.md")) == nil
	r := registry(t, cfg)
	v := skill.View{Dir: wd}

	cat, err := r.Snapshot(context.Background(), v)
	if err != nil {
		t.Fatal(err)
	}
	if linked {
		i := slices.IndexFunc(cat.Skipped, func(s skill.Skipped) bool { return s.Name == "escape" })
		if i < 0 || !strings.HasPrefix(cat.Skipped[i].Reason, string(fs.CodeSandboxDenied)) {
			t.Fatalf("a link out of the project was not refused: %+v", cat.Skipped)
		}
	} else {
		t.Log("symlinks are not permitted here; the containment half is not exercised")
	}
	_, err = r.Load(context.Background(), v, "big", skill.ByModel)
	if herr.Kind(err) != skill.CodeTooLarge || !strings.Contains(err.Error(), filepath.Join(skills, "big.md")) {
		t.Fatalf("big: %v", err)
	}
}

// flaky is the local seam with reads of the paths under down failing as I/O
// errors, as a dropped network share or a permission flicker would.
type flaky struct {
	*local.FS
	down []string
}

func (f *flaky) fail(p string) error {
	for _, d := range f.down {
		if p == d || strings.HasPrefix(p, d+string(filepath.Separator)) {
			return herr.Newf(fs.CodeIO, "%s: input/output error", p)
		}
	}
	return nil
}

func (f *flaky) Stat(ctx context.Context, r fs.Ref) (fs.Info, error) {
	if err := f.fail(r.Path); err != nil {
		return fs.Info{}, err
	}
	return f.FS.Stat(ctx, r)
}

func (f *flaky) ReadDir(ctx context.Context, r fs.Ref, limit int) ([]fs.DirEntry, bool, error) {
	if err := f.fail(r.Path); err != nil {
		return nil, false, err
	}
	return f.FS.ReadDir(ctx, r, limit)
}

// A filesystem failure after a good listing keeps the last-good skill: an
// unreadable project root or a single unreadable skill file never lets the
// user's `review` take the name; the provider turns stale and says why, and
// a sibling skill still lists. A skill refused for its content is dropped.
//
//dsh:test DH-T-CONTEXT-19
func TestReadFailureKeepsLastGood(t *testing.T) {
	project, wd, home := homes(t)
	root := filepath.Join(project, ".dsh", "skills")
	put(t, filepath.Join(root, "review", "SKILL.md"), skillMD("project review"))
	put(t, filepath.Join(root, "lint.md"), skillMD("project lint"))
	put(t, filepath.Join(root, "gone.md"), skillMD("project gone"))
	put(t, filepath.Join(home, "skills", "review.md"), skillMD("user review"))
	cfg := fsprovider.Default()
	cfg.HarnessHome = home
	seam := &flaky{FS: local.New()}
	f, err := fsprovider.New(seam, cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := cordis.New()
	t.Cleanup(c.Dispose)
	clock := time.Unix(1_000, 0)
	r := skill.New(skill.Default(), func() time.Time { return clock })
	for _, reg := range f.Registrations() {
		if _, err := r.RegisterProvider(c, reg.Provider, reg.Options); err != nil {
			t.Fatal(err)
		}
	}
	snap := func() skill.Catalogue {
		t.Helper()
		clock = clock.Add(fsprovider.MaxAge)
		cat, err := r.Snapshot(context.Background(), skill.View{Dir: wd})
		if err != nil {
			t.Fatal(err)
		}
		return cat
	}
	winner := func(cat skill.Catalogue, name string) skill.Class {
		e, _ := cat.Lookup(name)
		return e.Class
	}
	project0 := func(cat skill.Catalogue) skill.ProviderStatus {
		for _, p := range cat.Providers {
			if p.Class == skill.ClassProject {
				return p
			}
		}
		t.Fatal("no project provider")
		return skill.ProviderStatus{}
	}
	if cat := snap(); winner(cat, "review") != skill.ClassProject || cat.Incomplete {
		t.Fatalf("first listing = %+v", cat)
	}

	// One skill file is unreadable; its sibling lists afresh.
	seam.down = []string{filepath.Join(root, "review")}
	put(t, filepath.Join(root, "gone.md"), "---\ndescription: [not text]\n---\n")
	cat := snap()
	if winner(cat, "review") != skill.ClassProject || winner(cat, "lint") != skill.ClassProject {
		t.Fatalf("an unreadable file let review go: %+v", cat.Entries)
	}
	if _, ok := cat.Lookup("gone"); ok {
		t.Fatal("a skill refused for its content kept its last-good value")
	}
	st := project0(cat)
	if !cat.Incomplete || st.State != skill.StateStale || !strings.Contains(st.Error, "review") {
		t.Fatalf("status = %+v incomplete=%v", st, cat.Incomplete)
	}
	if !slices.ContainsFunc(cat.Skipped, func(s skill.Skipped) bool { return s.Name == "review" && s.Transient }) {
		t.Fatalf("no transient diagnostic for review: %+v", cat.Skipped)
	}

	// The whole project root is unreadable.
	seam.down = []string{root}
	cat = snap()
	if winner(cat, "review") != skill.ClassProject || winner(cat, "lint") != skill.ClassProject {
		t.Fatalf("an unreadable root let review go: %+v", cat.Entries)
	}
	// gone was refused by the listing before; an older listing does not bring it back.
	if e, ok := cat.Lookup("gone"); ok {
		t.Fatalf("the refused gone came back from an older listing: %+v", e)
	}
	if st := project0(cat); st.State != skill.StateStale {
		t.Fatalf("status = %+v", st)
	}

	// It recovers; a skill deleted meanwhile is gone.
	seam.down = nil
	if err := os.Remove(filepath.Join(root, "lint.md")); err != nil {
		t.Fatal(err)
	}
	cat = snap()
	if _, ok := cat.Lookup("lint"); ok || cat.Incomplete || project0(cat).State != skill.StateOK {
		t.Fatalf("after recovery = %+v", cat)
	}
}

// Within one provider the roots keep their order through a failure: with
// review in both .dsh/skills and .agents/skills, an unreadable .dsh root keeps
// the .dsh review (last-good) ahead of the readable .agents one, and an
// unreadable .agents root never lifts its last-good copy above the fresh .dsh
// one. The two user roots behave the same.
//
//dsh:test DH-T-CONTEXT-19
func TestReadFailureKeepsRootOrderWithinAProvider(t *testing.T) {
	project, wd, home := homes(t)
	agents := t.TempDir()
	dsh, dot := filepath.Join(project, ".dsh", "skills"), filepath.Join(project, ".agents", "skills")
	put(t, filepath.Join(dsh, "review.md"), skillMD("dsh review"))
	put(t, filepath.Join(dot, "review.md"), skillMD("agents review"))
	put(t, filepath.Join(home, "skills", "lint.md"), skillMD("home lint"))
	put(t, filepath.Join(agents, "skills", "lint.md"), skillMD("agents-home lint"))
	cfg := fsprovider.Default()
	cfg.HarnessHome, cfg.AgentsHome = home, agents
	seam := &flaky{FS: local.New()}
	f, err := fsprovider.New(seam, cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := cordis.New()
	t.Cleanup(c.Dispose)
	clock := time.Unix(1_000, 0)
	r := skill.New(skill.Default(), func() time.Time { return clock })
	for _, reg := range f.Registrations() {
		if _, err := r.RegisterProvider(c, reg.Provider, reg.Options); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step, name, want string, stale bool) {
		t.Helper()
		clock = clock.Add(fsprovider.MaxAge)
		cat, err := r.Snapshot(context.Background(), skill.View{Dir: wd})
		if err != nil {
			t.Fatal(err)
		}
		e, ok := cat.Lookup(name)
		if !ok || e.Description != want {
			t.Fatalf("%s: %s = %+v, want %q (shadowed %+v)", step, name, e, want, cat.Shadowed)
		}
		if !slices.ContainsFunc(cat.Shadowed, func(s skill.Entry) bool { return s.Name == name && s.Class == e.Class }) {
			t.Fatalf("%s: the other %s is not shadowed within its class: %+v", step, name, cat.Shadowed)
		}
		if cat.Incomplete != stale {
			t.Fatalf("%s: incomplete = %v", step, cat.Incomplete)
		}
	}
	check("first", "review", "dsh review", false)
	check("first", "lint", "home lint", false)
	seam.down = []string{dsh}
	check(".dsh down", "review", "dsh review", true)
	seam.down = []string{dot}
	check(".agents down", "review", "dsh review", true)
	seam.down = []string{filepath.Join(home, "skills")}
	check("harness home down", "lint", "home lint", true)
	seam.down = []string{filepath.Join(agents, "skills")}
	check("agents home down", "lint", "home lint", true)
	seam.down = nil
	check("recovered", "review", "dsh review", false)
}

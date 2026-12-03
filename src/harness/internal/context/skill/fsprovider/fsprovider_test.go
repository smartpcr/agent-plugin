package fsprovider_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
// embedded provider and the held-open Office and plugin seams.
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

// Scenario: Project skill overrides user and binary skill -- a temp project
// and user directory each hold skill `review` and the binary holds `review`:
// one `review` is listed, with source project, and the others are shadowed.
// The Office and plugin seams list nothing (H-11, H-12).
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
	if len(cat.Entries) != 1 || cat.Entries[0].Name != "review" || cat.Entries[0].Class != skill.ClassProject {
		t.Fatalf("entries = %+v", cat.Entries)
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
	for _, e := range cat.Entries {
		got[e.Name] = e
	}
	if len(got) != 3 {
		t.Fatalf("entries = %+v", cat.Entries)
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

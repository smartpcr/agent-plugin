package harnessdocs_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/harnessdocs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The harness-docs skill ships embedded (DH-D-BUNDLE-10): the registry lists
// it once under the provider's name, the model and the user may load it, and
// its body is skills/harness-docs.md byte for byte with that text's digest.
func TestHarnessDocsSkillShips(t *testing.T) {
	want, err := os.ReadFile("skills/" + harnessdocs.SkillName + ".md")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(want)
	c := cordis.New()
	t.Cleanup(c.Dispose)
	r := skill.New(skill.Default(), nil)
	if _, err := r.RegisterProvider(c, harnessdocs.Provider{}, harnessdocs.Options()); err != nil {
		t.Fatal(err)
	}
	cat, err := r.Snapshot(t.Context(), skill.View{})
	if err != nil {
		t.Fatal(err)
	}
	if len(cat.Entries) != 1 || cat.Entries[0].Name != harnessdocs.SkillName {
		t.Fatalf("listed %+v, want only %s", cat.Entries, harnessdocs.SkillName)
	}
	if e := cat.Entries[0]; e.Provider != harnessdocs.Name || e.Description == "" || e.WhenToUse == "" {
		t.Errorf("entry %+v: want provider %s with a description and when-to-use", e, harnessdocs.Name)
	}
	for _, by := range []skill.Invoker{skill.ByModel, skill.ByUser} {
		d, err := r.Load(t.Context(), skill.View{}, harnessdocs.SkillName, by)
		if err != nil {
			t.Fatalf("load by %v: %v", by, err)
		}
		if d.Body.Text != string(want) || d.Body.Bytes != len(want) || d.Body.Digest != hex.EncodeToString(sum[:]) {
			t.Errorf("load by %v: %d bytes sha256:%s, want %d bytes sha256:%x", by, d.Body.Bytes, d.Body.Digest, len(want), sum)
		}
	}
	if o := harnessdocs.Options(); o.Name != harnessdocs.Name || o.Class != skill.ClassEmbedded {
		t.Errorf("options %+v, want %s embedded", o, harnessdocs.Name)
	}
}

// A skill the provider does not hold is not found, never another skill's text.
func TestHarnessDocsLoadsNoOtherSkill(t *testing.T) {
	b, err := (harnessdocs.Provider{}).Load(t.Context(), skill.Lookup{}, skill.Candidate{Name: "harness-docs-2"})
	if herr.Kind(err) != skill.CodeNotFound || b.Text != "" {
		t.Fatalf("an unknown skill = %q, %v; want %s", b.Text, err, skill.CodeNotFound)
	}
}

package office_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/go/cordis"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/skill/office"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// The Office skills ship embedded (H-11): the registry lists the four, each
// loads for the model and the user, and the catalogue and text match
// testdata/skill/office.golden.
func TestOfficeSkillsShip(t *testing.T) {
	c := cordis.New()
	t.Cleanup(c.Dispose)
	r := skill.New(skill.Default(), nil)
	if _, err := r.RegisterProvider(c, office.Provider{}, office.Options()); err != nil {
		t.Fatal(err)
	}
	cat, err := r.Snapshot(t.Context(), skill.View{})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range cat.Entries {
		d, err := r.Load(t.Context(), skill.View{}, e.Name, skill.ByModel)
		if err != nil {
			t.Fatalf("load %s: %v", e.Name, err)
		}
		if _, err := r.Load(t.Context(), skill.View{}, e.Name, skill.ByUser); err != nil {
			t.Fatalf("load %s by the user: %v", e.Name, err)
		}
		fmt.Fprintf(&b, "== %s (%s, %s) %d bytes sha256:%s\ndescription: %s\nwhenToUse: %s\n\n%s\n",
			e.Name, e.Class, e.Provider, d.Body.Bytes, d.Body.Digest, e.Description, e.WhenToUse, d.Body.Text)
		if !strings.Contains(d.Body.Text, "office_render") {
			t.Errorf("%s does not name office_render", e.Name)
		}
	}
	if len(cat.Entries) != 4 {
		t.Fatalf("listed %d Office skills, want 4", len(cat.Entries))
	}
	golden.Assert(t, "skill/office", b.String())

	if _, err := (office.Provider{}).Load(t.Context(), skill.Lookup{}, skill.Candidate{Name: "office-vsdx"}); herr.Kind(err) != skill.CodeNotFound {
		t.Fatalf("an unknown Office skill = %v, want %s", err, skill.CodeNotFound)
	}
}

package surface

import (
	"reflect"
	"slices"
	"testing"
)

const harness = "github.com/smartpcr/agent-plugin/src/harness"

// TestFileReadsThePlantedFixture reads testdata/fixture, a stub dsh module with
// four planted C242 violations, and checks the declarations each rule consumes:
// rule 5 the gh pr merge verb (github) and the unresolved gh pr view (raw),
// rule 9 the llm.fake-signin component, rule 10 the path from
// boot/plugins/tool.Run to config.Service.Apply through a method value.
func TestFileReadsThePlantedFixture(t *testing.T) {
	p := loadFixture(t, "fixture")
	if p.Module != harness {
		t.Fatalf("Module = %q, want %q", p.Module, harness)
	}
	f := p.File()

	forge := harness + "/internal/x/forge/"
	wantVerbs := []Verb{
		{Package: forge + "github", Program: "gh", Args: []string{"pr", "merge", NonConstant}},
		{Package: forge + "github", Program: "gh", Args: []string{"pr", "view", NonConstant}},
		{Package: forge + "gitlab", Program: "glab", Args: []string{"mr", "list"}},
		{Package: forge + "gitlab", Program: "glab", Args: []string{"mr", "list", "--label", NonConstant}},
		{Package: forge + "gitlab", Program: "glab", Args: []string{"mr", "view"}},
		{Package: forge + "raw", Program: Unresolved, Args: []string{"pr", "view"}},
	}
	if !reflect.DeepEqual(f.Verbs, wantVerbs) {
		t.Errorf("Verbs =\n%v\nwant\n%v", f.Verbs, wantVerbs)
	}

	fake := harness + "/internal/llm/provider/fake"
	wantRegs := []Registration{
		{Package: fake, Kind: SignInComponent, Name: "llm.fake-signin"},
		{Package: fake, Kind: CredentialKind, Name: "fake-token"},
	}
	if !reflect.DeepEqual(f.Registrations, wantRegs) {
		t.Errorf("Registrations = %v, want %v", f.Registrations, wantRegs)
	}

	wantComponents := map[string]string{
		"llm.fake-signin": fake,
		"host.files":      harness + "/internal/host/routes/files",
	}
	if !reflect.DeepEqual(f.Components, wantComponents) {
		t.Errorf("Components = %v, want %v", f.Components, wantComponents)
	}

	wantRegistrars := []Registrar{
		{Package: harness + "/internal/host/routes/files", Names: []string{"host.files"}},
		{Package: harness + "/internal/x/status", Names: []string{}},
	}
	if !reflect.DeepEqual(f.Registrars, wantRegistrars) {
		t.Errorf("Registrars = %v, want %v", f.Registrars, wantRegistrars)
	}

	tool, apply := harness+"/internal/boot/plugins/tool", harness+"/internal/boot/config.Service.Apply"
	// methodOf's a.Apply is a bound method value, named by its method.
	wantPath := []string{tool + ".Run", tool + ".applier.Apply", apply}
	if got := path(f.Calls, tool+".Run", apply); !slices.Equal(got, wantPath) {
		t.Errorf("path from tool.Run to Service.Apply = %v, want %v", got, wantPath)
	}
}

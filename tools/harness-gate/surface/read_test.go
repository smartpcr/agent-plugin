package surface

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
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
		// One verb per call site: no "pr view" or "repo list" from mixing them.
		{Package: forge + "pair", Program: "gh", Args: []string{"pr", "list"}},
		{Package: forge + "pair", Program: "gh", Args: []string{"repo", "view"}},
		{Package: forge + "raw", Program: Unresolved, Args: []string{"pr", "view"}},
	}
	if !reflect.DeepEqual(f.Verbs, wantVerbs) {
		t.Errorf("Verbs =\n%v\nwant\n%v", f.Verbs, wantVerbs)
	}

	fake := harness + "/internal/llm/provider/fake"
	wantRegs := []Registration{
		{Package: fake, Kind: SignInComponent, Name: "llm.fake-signin"},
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
		// Its raw mux registration keeps an empty set beside the named one.
		{Package: harness + "/internal/host/routes/files", Names: []string{}},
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

	// Past a bound the Spec adds an Unresolved verb, never a silently truncated
	// list: github's store is read in three contexts (none, View's, Merge's),
	// and one vector per context passes a bound of zero.
	t.Run("bounds fail closed", func(t *testing.T) {
		for _, c := range []struct {
			name         string
			vectors, ctx int
		}{{"contexts", 64, 2}, {"vectors", 0, 1024}} {
			defer func(v, n int) { maxVectors, maxContexts = v, n }(maxVectors, maxContexts)
			maxVectors, maxContexts = c.vectors, c.ctx
			var got []Verb
			for _, v := range p.File().Verbs {
				if v.Package == forge+"github" {
					got = append(got, v)
				}
			}
			// Verbs read before the bound stay; the Unresolved one fails rule 5.
			if !slices.ContainsFunc(got, func(v Verb) bool { return v.Program == Unresolved && len(v.Args) == 0 }) {
				t.Errorf("%s bound: github verbs = %v, want an %s verb", c.name, got, Unresolved)
			}
		}
	})
}

// The argv a Spec runs is read through slice bounds and recursive callers
// (testdata/argv): a[3:] of {gh pr view gh pr merge} runs gh pr merge, never
// the whole array's gh pr view; a bound that is not a constant, and a caller
// whose recursion changes the arguments, keep a verb that fails rule 5 rather
// than none. So does a write the stores of a literal, a field or a package
// variable do not show: an element overwritten through a slice, an append or
// a callee (alias...), an element stored again on one branch (cond), a program stored through an address taken of the
// variable or field holding it (escape...).
func TestFileReadsArgvThroughBoundsAndRecursion(t *testing.T) {
	f := loadFixture(t, "argv").File()
	forge := harness + "/internal/x/forge/"
	want := []Verb{
		{Package: forge + "alias", Program: "gh", Args: []string{"pr", NonConstant}},
		{Package: forge + "alias", Program: "gh", Args: []string{"pr", "view"}},
		{Package: forge + "aliasappend", Program: "gh", Args: []string{"pr", NonConstant}},
		{Package: forge + "aliascall", Program: "gh", Args: []string{"pr", NonConstant}},
		{Package: forge + "cond", Program: "gh", Args: []string{"pr", NonConstant}},
		{Package: forge + "cycle", Program: "gh", Args: []string{NonConstant}},
		{Package: forge + "cycle", Program: "gh", Args: []string{"pr", "view"}},
		{Package: forge + "escape", Program: Unresolved, Args: []string{"pr", "merge"}},
		{Package: forge + "escapefield", Program: Unresolved, Args: []string{"pr", "merge"}},
		{Package: forge + "lone", Program: "gh", Args: []string{NonConstant}},
		{Package: forge + "selfrec", Program: "gh", Args: []string{NonConstant}},
		{Package: forge + "selfrec", Program: "gh", Args: []string{"pr", "view"}},
		{Package: forge + "slice", Program: Unresolved, Args: []string{}},
		{Package: forge + "slice", Program: "gh", Args: []string{"pr", "merge"}},
		{Package: forge + "slice", Program: "gh", Args: []string{"pr", "view"}},
	}
	if !reflect.DeepEqual(f.Verbs, want) {
		t.Errorf("Verbs =\n%v\nwant\n%v", f.Verbs, want)
	}

	// The real rule 5 refuses each hidden write; alias.View's read passes.
	// The one route the helper's route file names needs its component.
	f.Components["host.files"] = harness + "/internal/host/routes/files"
	_, violations, out := archcheck(t, f)
	refused := map[string]bool{}
	for _, v := range violations {
		if !strings.HasPrefix(v, "M5 rule 5:") {
			continue
		}
		for _, pkg := range []string{"alias", "aliasappend", "aliascall", "cond", "escape", "escapefield"} {
			if strings.Contains(v, forge+pkg+" runs ") {
				refused[pkg] = true
			}
		}
		if strings.Contains(v, forge+"alias runs \"gh pr view\"") {
			t.Errorf("rule 5 refuses the read %q", v)
		}
	}
	if len(refused) != 6 {
		t.Errorf("rule 5 refuses %v, want alias, aliasappend, aliascall, cond, escape and escapefield; archcheck:\n%s", refused, out)
	}
}

// TestPlantedFixtureFailsTheSurfaceRules is the stage 1.3 scenario "Reader
// finds planted surface violations in source": the fixture's File, evaluated by
// the real archtest.SurfaceRules in the built archcheck (whose module this one
// cannot import), reports exactly four violations, and the Lookup-resolved
// reads (gh pr view, glab mr view, the pair's gh pr list and gh repo view)
// pass.
func TestPlantedFixtureFailsTheSurfaceRules(t *testing.T) {
	code, violations, out := archcheck(t, loadFixture(t, "fixture").File())
	tool := harness + "/internal/boot/plugins/tool"
	want := []struct{ rule, names string }{
		{"M5 rule 5:", harness + "/internal/x/forge/github runs \"gh pr merge"},
		{"M5 rule 5:", harness + "/internal/x/forge/raw runs \"" + Unresolved + " pr view\""},
		{"M5 rule 9:", "llm.fake-signin"},
		{"M5 rule 10:", tool + ".Run -> " + tool + ".applier.Apply -> " + harness + "/internal/boot/config.Service.Apply"},
	}
	if code != 1 || len(violations) != len(want) {
		t.Fatalf("archcheck: exit %d, violations\n%s\nwant exit 1 and exactly %d", code, out, len(want))
	}
	for i, w := range want {
		if !strings.HasPrefix(violations[i], w.rule) || !strings.Contains(violations[i], w.names) {
			t.Errorf("violation %d = %q, want %s naming %q", i, violations[i], w.rule, w.names)
		}
	}
}

// archcheck evaluates f by the real archtest.SurfaceRules in the built
// archcheck: its exit code, the violations other than registrars not linked
// into cmd/dsh, and its output. Its route file is one web route of host.files.
func archcheck(t *testing.T, f File) (int, []string, string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	surf := write("surface.json", data)
	// cmd/dsh links none of the fixture's registrars (P-28): the rules see
	// the File's declarations, not route coverage.
	graph := write("deps.json", []byte(`{"ImportPath": "`+harness+`/cmd/dsh", "Imports": ["time/tzdata"]}
{"ImportPath": "time/tzdata", "Standard": true}
`))
	routeFile := write("routes.json", []byte(`[{"profile": "web", "hostWeb": true, "components": ["host.files"],
  "routes": [{"component": "host.files", "method": "GET", "pattern": "/api/files", "name": "file.list"}]}]`))

	bin := filepath.Join(dir, "archcheck")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	src, err := filepath.Abs(filepath.Join("..", "..", "..", "src", "harness"))
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "-C", src, "build", "-o", bin, "./internal/testkit/archcheck")
	build.Env = append(os.Environ(), "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build archcheck: %v\n%s", err, out)
	}
	var stdout, stderr strings.Builder
	cmd := exec.Command(bin, "-graph="+graph, "-surface="+surf, "-routes="+routeFile)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		ee := (*exec.ExitError)(nil)
		if !errors.As(err, &ee) {
			t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	var violations []string
	for _, line := range strings.Split(strings.TrimSpace(stdout.String()), "\n") {
		if line != "" && !strings.Contains(line, ": not linked into cmd/dsh") {
			violations = append(violations, line)
		}
	}
	return code, violations, stdout.String() + "\nstderr " + stderr.String()
}

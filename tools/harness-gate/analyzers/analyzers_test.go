package analyzers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

// parse parses src as filename, without type information, as the gate's in-process
// scenarios do (TC-01a).
func parse(t *testing.T, filename, src string) (*token.FileSet, *ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution|parser.ParseComments)
	if err != nil {
		t.Fatalf("parse %s: %v", filename, err)
	}
	return fset, file
}

func TestNoSleepFlagsSleepInTestFile(t *testing.T) {
	const src = `package x

import (
	"testing"
	"time"
)

func TestX(t *testing.T){ time.Sleep(1) }
`
	fset, file := parse(t, "x_test.go", src)
	got := NoSleepFindings("x_test.go", file, nil)
	if len(got) != 1 {
		t.Fatalf("got %d findings, want exactly 1: %v", len(got), got)
	}
	var call *ast.CallExpr
	ast.Inspect(file, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && call == nil {
			call = c
		}
		return true
	})
	if got[0].Pos != call.Pos() {
		t.Errorf("finding at %v, want the call at %v", fset.Position(got[0].Pos), fset.Position(call.Pos()))
	}

	if got := NoSleepFindings("x.go", file, nil); len(got) != 0 {
		t.Errorf("non-test file: got %d findings, want 0", len(got))
	}
}

func TestPredicatesOnInMemorySource(t *testing.T) {
	tests := []struct {
		name     string
		decide   predicate
		filename string
		src      string
		want     int
	}{
		{"nosleep", NoSleepFindings, "x_test.go", "package x\nimport (\"testing\"; \"time\")\nfunc TestX(t *testing.T){ time.Sleep(1) }", 1},
		{"nosleep dot import", NoSleepFindings, "x_test.go", "package x\nimport (\"testing\"; . \"time\")\nfunc TestX(t *testing.T){ Sleep(1) }", 1},
		{"nosleep no time import", NoSleepFindings, "x_test.go", "package x\nfunc TestX(){ time.Sleep(1) }", 0},
		{"onespawn outside", OneSpawnFindings, "internal/tools/a.go", "package tools\nimport \"os/exec\"", 1},
		{"onespawn inside", OneSpawnFindings, "internal/world/subprocess/a.go", "package subprocess\nimport \"os/exec\"", 0},
		{"onespawn windows path", OneSpawnFindings, `C:\repo\src\harness\internal\world\subprocess\a.go`, "package subprocess\nimport \"os/exec\"", 0},
		{"onespawn windows path outside", OneSpawnFindings, `C:\repo\src\harness\internal\tools\a.go`, "package tools\nimport \"os/exec\"", 1},
		{"onespawn lookalike", OneSpawnFindings, "internal/world/subprocessx/a.go", "package subprocessx\nimport \"os/exec\"", 1},
		{"onespawn spec without launch", OneSpawnFindings, "internal/tools/a.go", "package tools\nimport \"example.com/m/internal/world/subprocess\"\nvar s = subprocess.Spec{Argv: nil}", 1},
		{"onespawn spec with launch", OneSpawnFindings, "internal/tools/a.go", "package tools\nimport \"example.com/m/internal/world/subprocess\"\nvar s = subprocess.Spec{Argv: nil, Launch: l}", 0},
		{"onespawn renamed import", OneSpawnFindings, "internal/tools/a.go", "package tools\nimport sp \"example.com/m/internal/world/subprocess\"\nvar s = sp.Spec{}", 1},
		{"onespawn spec in a test", OneSpawnFindings, "internal/tools/a_test.go", "package tools\nimport \"example.com/m/internal/world/subprocess\"\nvar s = subprocess.Spec{}", 0},
		{"onespawn spec of a lookalike", OneSpawnFindings, "internal/tools/a.go", "package tools\nimport \"example.com/m/internal/world/subprocessx\"\nvar s = subprocessx.Spec{}", 0},
		{"onespawn bare spec inside", OneSpawnFindings, "internal/world/subprocess/a.go", "package subprocess\nvar s = Spec{Argv: nil}", 1},
		{"onespawn bare spec elsewhere", OneSpawnFindings, "internal/cli/a.go", "package cli\nvar s = Spec{Argv: nil}", 0},
		{"onespawn detach outside the allow-list", OneSpawnFindings, "internal/x/oar/a.go", "package oar\nimport \"example.com/m/internal/world/subprocess\"\nvar s = subprocess.Spec{Launch: l, Detach: true}", 1},
		{"onespawn detach in openpath", OneSpawnFindings, "internal/host/openpath/a.go", "package openpath\nimport \"example.com/m/internal/world/subprocess\"\nvar s = subprocess.Spec{Launch: l, Detach: true}", 0},
		{"onespawn detach in the browser opener windows path", OneSpawnFindings, `C:\r\src\harness\internal\host\launch\open.go`, "package launch\nimport \"example.com/m/internal/world/subprocess\"\nvar s = subprocess.Spec{Launch: l, Detach: true}", 0},
		{"onespawn detach in the test packages", OneSpawnFindings, "internal/testkit/scenariodriver/a.go", "package scenariodriver\nimport \"example.com/m/internal/world/subprocess\"\nvar s = subprocess.Spec{Launch: l, Detach: on}", 0},
		{"onespawn detach false", OneSpawnFindings, "internal/x/oar/a.go", "package oar\nimport \"example.com/m/internal/world/subprocess\"\nvar s = subprocess.Spec{Launch: l, Detach: false}", 0},
		{"onespawn detach assigned", OneSpawnFindings, "internal/x/oar/a.go", "package oar\nimport \"example.com/m/internal/world/subprocess\"\nfunc f(s subprocess.Spec) { s.Detach = (true) }", 1},
		{"onespawn detach lookalike dir", OneSpawnFindings, "internal/host/openpathx/a.go", "package openpathx\nimport \"example.com/m/internal/world/subprocess\"\nvar s = subprocess.Spec{Launch: l, Detach: true}", 1},
		{"onespawn detach in a test", OneSpawnFindings, "internal/x/oar/a_test.go", "package oar\nimport \"example.com/m/internal/world/subprocess\"\nvar s = subprocess.Spec{Launch: l, Detach: true}", 0},
		{"onespawn detach of another type", OneSpawnFindings, "internal/x/oar/a.go", "package oar\nfunc f(w struct{ Detach bool }) { w.Detach = true }", 0},
		{"scenarioimport internal", ScenarioImportFindings, "s_test.go", "package s\nimport (\"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario\"; \"github.com/smartpcr/agent-plugin/src/harness/internal/agent\")", 1},
		{"scenarioimport allowed", ScenarioImportFindings, "s_test.go", "package s\nimport (\"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario\"; \"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/launcher\"; \"github.com/smartpcr/agent-plugin/src/sdk/sdk\"; \"os\")", 0},
		{"scenarioimport bare internal", ScenarioImportFindings, "s_test.go", "package s\nimport (\"internal/testkit/scenario\"; \"internal/agent\"; \"internal/testkit/scenariox\")", 2},
		{"scenarioimport unit test without helper", ScenarioImportFindings, "s_test.go", "package s\nimport \"github.com/smartpcr/agent-plugin/src/harness/internal/agent\"", 0},
		{"scenarioimport tagged without helper", ScenarioImportFindings, "s_test.go", "//go:build scenario\n\npackage s\nimport \"github.com/smartpcr/agent-plugin/src/harness/internal/agent\"", 1},
		{"scenarioimport tag expression without helper", ScenarioImportFindings, "s_test.go", "//go:build linux && (scenario || bench)\n\npackage s\nimport \"github.com/smartpcr/agent-plugin/src/harness/internal/agent\"", 1},
		{"scenarioimport other tag", ScenarioImportFindings, "s_test.go", "//go:build replay\n\npackage s\nimport \"github.com/smartpcr/agent-plugin/src/harness/internal/agent\"", 0},
		{"scenarioimport scenarios dir slash path", ScenarioImportFindings, "/r/src/harness/internal/testkit/scenarios/watch_scenario_test.go", "package scenarios\nimport \"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch\"", 1},
		{"scenarioimport scenarios dir without helper", ScenarioImportFindings, `C:\r\src\harness\internal\testkit\scenarios\new_scenario_test.go`, "package scenarios\nimport \"github.com/smartpcr/agent-plugin/src/harness/internal/agent\"", 1},
		{"scenarioimport other module internal", ScenarioImportFindings, "s_test.go", "package s\nimport (\"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario\"; \"github.com/smartpcr/agent-plugin/src/go/internal/x\")", 0},
		{"cleanup missing", CleanupFindings, "y_test.go", "package y\nimport \"testing\"\nfunc TestY(t *testing.T){ go func(){}() }", 1},
		{"cleanup registered", CleanupFindings, "y_test.go", "package y\nimport \"testing\"\nfunc TestY(t *testing.T){ t.Cleanup(func(){}); go func(){}() }", 0},
		{"cleanup other receiver", CleanupFindings, "y_test.go", "package y\nimport \"testing\"\nfunc TestY(t *testing.T){ u := t; u.Cleanup(func(){}); go func(){}() }", 1},
		{"cleanup listener", CleanupFindings, "y_test.go", "package y\nimport (\"net\"; \"testing\")\nfunc TestY(t *testing.T){ net.Listen(\"tcp\", \":0\") }", 1},
		{"cleanup child", CleanupFindings, "y_test.go", "package y\nimport (\"os/exec\"; \"testing\")\nfunc TestY(t *testing.T){ exec.Command(\"go\").Start() }", 1},
		{"cleanup non-test file", CleanupFindings, "y.go", "package y\nimport \"testing\"\nfunc TestY(t *testing.T){ go func(){}() }", 0},
		{"cleanup not a test", CleanupFindings, "y_test.go", "package y\nfunc helper(){ go func(){}() }", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, file := parse(t, tt.filename, tt.src)
			if got := tt.decide(tt.filename, file, nil); len(got) != tt.want {
				t.Errorf("got %d findings, want %d: %v", len(got), tt.want, got)
			}
		})
	}
}

// TestAnalyzersOnFixtures loads the committed fixture packages through the
// toolchain's package loader and checks every "// want" diagnostic, and no extra
// one (TC-01b).
func TestAnalyzersOnFixtures(t *testing.T) {
	dir := analysistest.TestData()
	analysistest.Run(t, dir, NoSleep, "nosleep")
	analysistest.Run(t, dir, OneSpawn, "onespawn", "internal/world/subprocess", "internal/host/openpath")
	analysistest.Run(t, dir, Cleanup, "cleanup")
	analysistest.Run(t, dir, FuzzCheck, "fuzzcheck/...")
	analysistest.Run(t, dir, ScenarioImport, "scenarioimport", "internal/testkit/scenarios")
}

// TestCleanupFieldAssignedListener is the stage 13.1 scenario "Field-assigned
// listener is released": cs.Server = httptest.NewServer(...) released by
// t.Cleanup(cs.Close) has no diagnostic, and with the cleanup removed there is
// exactly one "listener started ... (QG-5)" (M1-G-GATE-5; DH-T-TOOLCHAIN-8). The
// typed case is the fixture cleanup/field_test.go, run by TestAnalyzersOnFixtures.
func TestCleanupFieldAssignedListener(t *testing.T) {
	const head = "package y\nimport (\"net/http\"; \"net/http/httptest\"; \"testing\")\n" +
		"type countingServer struct{ *httptest.Server }\n" +
		"func TestY(t *testing.T) {\n\tcs := &countingServer{}\n\tcs.Server = httptest.NewServer(http.NotFoundHandler())\n"
	released := head + "\tt.Cleanup(cs.Close)\n}\n"
	removed := head + "}\n"

	_, file := parse(t, "y_test.go", released)
	if got := CleanupFindings("y_test.go", file, nil); len(got) != 0 {
		t.Errorf("released: got %v, want no finding", got)
	}
	_, file = parse(t, "y_test.go", removed)
	got := CleanupFindings("y_test.go", file, nil)
	if len(got) != 1 {
		t.Fatalf("cleanup removed: got %d findings, want exactly 1: %v", len(got), got)
	}
	if !strings.HasPrefix(got[0].Message, "listener started") || !strings.HasSuffix(got[0].Message, "(QG-5)") {
		t.Errorf("message = %q, want \"listener started ... (QG-5)\"", got[0].Message)
	}
}

// parsePackage parses the in-memory files of one package, in the order given.
func parsePackage(t *testing.T, files ...string) []PackageFile {
	t.Helper()
	var out []PackageFile
	for i := 0; i < len(files); i += 2 {
		_, f := parse(t, files[i], files[i+1])
		out = append(out, PackageFile{Name: files[i], File: f})
	}
	return out
}

const (
	markedParser = "// Package p decodes frames from the network.\n//\n//dsh:untrusted-parser frames\npackage p\n\nfunc Decode(b []byte) error { return nil }\n"
	plainTest    = "package p\n\nimport \"testing\"\n\nfunc TestDecode(t *testing.T) {}\n"
)

// TestFuzzCheckMissingTargetIsReported is the stage scenario: a marked package without
// a Fuzz* function has exactly one finding, at the marker; adding
// func FuzzDecode(f *testing.F), seeded in seeds_test.go, clears it.
func TestFuzzCheckMissingTargetIsReported(t *testing.T) {
	fset, _ := parse(t, "p.go", markedParser)
	pkg := parsePackage(t, "p.go", markedParser, "p_test.go", plainTest)
	got := FuzzCheckFindings(pkg)
	if len(got) != 1 {
		t.Fatalf("got %d findings, want exactly 1: %v", len(got), got)
	}
	if pos := fset.Position(got[0].Pos); pos.Line != 3 || pos.Column != 1 {
		t.Errorf("finding at %v, want the marker at 3:1", pos)
	}
	if !strings.Contains(got[0].Message, "no fuzz target") {
		t.Errorf("message = %q", got[0].Message)
	}

	const seeds = "package p\n\nimport \"testing\"\n\nvar decodeSeeds = [][]byte{[]byte(\"{}\"), []byte(\"[\")}\n\n" +
		"func FuzzDecode(f *testing.F) {\n\tfor _, s := range decodeSeeds {\n\t\tf.Add(s)\n\t}\n\tf.Fuzz(func(t *testing.T, b []byte) { Decode(b) })\n}\n"
	pkg = parsePackage(t, "p.go", markedParser, "p_test.go", plainTest, "seeds_test.go", seeds)
	if got := FuzzCheckFindings(pkg); len(got) != 0 {
		t.Errorf("with FuzzDecode: got %v, want no finding", got)
	}
}

func TestFuzzCheckRules(t *testing.T) {
	const (
		fuzzNoAdd      = "package p\nimport \"testing\"\nfunc FuzzDecode(f *testing.F) { f.Fuzz(func(t *testing.T, b []byte) {}) }\n"
		fuzzSeeded     = "package p\nimport \"testing\"\nfunc FuzzDecode(f *testing.F) { f.Add([]byte(\"x\")) }\n"
		fuzzViaHelper  = "package p\nimport \"testing\"\nfunc FuzzDecode(f *testing.F) { addDecodeSeeds(f) }\n"
		helperSeeds    = "package p\nimport (_ \"embed\"; \"testing\")\n//go:embed testdata/seed.bin\nvar seed []byte\nfunc addDecodeSeeds(f *testing.F) { f.Add(seed) }\n"
		helperNoAdd    = "package p\nimport \"testing\"\nfunc addDecodeSeeds(f *testing.F) {}\n"
		seedsReadsDisk = "package p\nimport (\"os\"; \"testing\")\nfunc FuzzDecode(f *testing.F) { b, _ := os.ReadFile(\"seed\"); f.Add(b) }\n"
		seedsIoutil    = "package p\nimport (\"io/ioutil\"; \"testing\")\nfunc FuzzDecode(f *testing.F) { b, _ := ioutil.ReadFile(\"seed\"); f.Add(b) }\n"
		dotTesting     = "package p\nimport . \"testing\"\nfunc FuzzDecode(f *F) { f.Add(1) }\n"
		notFuzzSig     = "package p\nimport \"testing\"\nfunc FuzzDecode(t *testing.T) {}\nfunc Fuzzy(f *testing.F) {}\nfunc FuzzTwo(f, g *testing.F) {}\n"
		unnamedParam   = "package p\nimport \"testing\"\nfunc FuzzDecode(*testing.F) {}\n"
		blankParam     = "package p\nimport \"testing\"\nfunc FuzzDecode(_ *testing.F) { addDecodeSeeds(_) }\n"
		otherAdd       = "package p\nimport \"testing\"\nfunc FuzzDecode(f *testing.F) { var g *testing.F; g.Add(1) }\n"
		unmarked       = "package p\n\n// dsh:untrusted-parser is not the marker; neither is //dsh:untrusted-parsers\n//dsh:untrusted-parsers\nfunc Decode() {}\n"
		markerInTest   = "package p\n//dsh:untrusted-parser\nimport \"testing\"\nfunc TestX(t *testing.T) {}\n"
	)
	tests := []struct {
		name  string
		files []string
		want  []string // a substring of each finding, in order
	}{
		{"unmarked package", []string{"p.go", unmarked, "p_test.go", plainTest}, nil},
		{"marker only in a test file", []string{"p.go", "package p\n", "p_test.go", markerInTest}, nil},
		{"no test files", []string{"p.go", markedParser}, []string{"no fuzz target"}},
		{"wrong signatures are not targets", []string{"p.go", markedParser, "seeds_test.go", notFuzzSig}, []string{"no fuzz target"}},
		{"no seeds file", []string{"p.go", markedParser, "fuzz_test.go", fuzzSeeded}, []string{"has no seeds_test.go"}},
		{"seeded in seeds_test.go", []string{"p.go", markedParser, "seeds_test.go", fuzzSeeded}, nil},
		{"seeds file in a directory path", []string{`C:\m\p\p.go`, markedParser, `C:\m\p\seeds_test.go`, fuzzSeeded}, nil},
		{"seeded through a seeds_test.go helper", []string{"p.go", markedParser, "fuzz_test.go", fuzzViaHelper, "seeds_test.go", helperSeeds}, nil},
		{"helper adds nothing", []string{"p.go", markedParser, "fuzz_test.go", fuzzViaHelper, "seeds_test.go", helperNoAdd}, []string{"FuzzDecode registers no seeds"}},
		{"target adds outside seeds_test.go", []string{"p.go", markedParser, "fuzz_test.go", fuzzSeeded, "seeds_test.go", helperSeeds}, []string{"f.Add outside seeds_test.go", "FuzzDecode registers no seeds"}},
		{"target never calls Add", []string{"p.go", markedParser, "seeds_test.go", fuzzNoAdd}, []string{"FuzzDecode registers no seeds"}},
		{"Add on another F", []string{"p.go", markedParser, "seeds_test.go", otherAdd}, []string{"FuzzDecode registers no seeds"}},
		{"unnamed parameter", []string{"p.go", markedParser, "seeds_test.go", unnamedParam}, []string{"FuzzDecode registers no seeds"}},
		{"blank parameter", []string{"p.go", markedParser, "fuzz_test.go", blankParam, "seeds_test.go", helperSeeds}, []string{"FuzzDecode registers no seeds"}},
		{"seeds read from disk", []string{"p.go", markedParser, "seeds_test.go", seedsReadsDisk}, []string{"seeds_test.go imports os", "f.Add argument b is not compiled in"}},
		{"seeds read with ioutil", []string{"p.go", markedParser, "seeds_test.go", seedsIoutil}, []string{"seeds_test.go imports io/ioutil", "f.Add argument b is not compiled in"}},
		{"dot-imported testing", []string{"p.go", markedParser, "seeds_test.go", dotTesting}, nil},
		{"bare Fuzz name", []string{"p.go", markedParser, "seeds_test.go", strings.Replace(fuzzSeeded, "FuzzDecode", "Fuzz", 1)}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FuzzCheckFindings(parsePackage(t, tt.files...))
			if len(got) != len(tt.want) {
				t.Fatalf("got %d findings, want %d: %v", len(got), len(tt.want), got)
			}
			for i, w := range tt.want {
				if !strings.Contains(got[i].Message, w) {
					t.Errorf("finding %d = %q, want it to contain %q", i, got[i].Message, w)
				}
			}
		})
	}
}

// TestFuzzCheckSeedProvenance checks that every f.Add argument in seeds_test.go is
// compiled in: a helper of another file that reads the disk, a local or package
// variable filled at run time, or a seed variable written elsewhere is reported at
// the argument.
func TestFuzzCheckSeedProvenance(t *testing.T) {
	const (
		head = "package p\nimport (\"testing\"; \"bytes\"; \"fmt\"; \"strconv\"; \"strings\"; \"math\"; _ \"embed\")\n" +
			"var _, _, _, _ = bytes.Clone, fmt.Sprint, strconv.Quote, strings.Repeat\nvar _ = math.Pi\n"
		stringer = "package p\nimport \"os\"\ntype seedText struct{}\nfunc (seedText) String() string { b, _ := os.ReadFile(\"seed\"); return string(b) }\n"
		bytesOut = "package p\nfunc init() { _ = len(decodeSeeds); _ = cap(decodeSeeds) }\n"
		shadowFn = "package p\nfunc string(b []byte) []byte { return b }\n"
		readSeed = "package p\nimport \"os\"\nfunc readSeed() []byte { b, _ := os.ReadFile(\"seed\"); return b }\n"
		fillSeed = "package p\nfunc init() { decodeSeeds = [][]byte{readSeed()} }\nfunc readSeed() []byte { return nil }\n"
		addrSeed = "package p\nfunc init() { p := &decodeSeeds; _ = p }\n"
		copySeed = "package p\nvar disk []byte\nfunc init() { copy(decodeSeeds, [][]byte{disk}) }\n"
		shadowOK = "package p\nimport \"testing\"\nfunc TestX(t *testing.T) { decodeSeeds := 1; decodeSeeds = 2; _ = decodeSeeds }\n"
	)
	fuzz := func(body string) string {
		return head + "var decodeSeeds = [][]byte{[]byte(\"{}\"), nil}\n//go:embed testdata/seed.bin\nvar embedded []byte\nconst limit = 3\n" +
			"func FuzzDecode(f *testing.F) {\n" + body + "\n}\n"
	}
	tests := []struct {
		name  string
		files []string
		want  []string
	}{
		{"literal, slice, embed, const and pure std", []string{"seeds_test.go", fuzz(
			"f.Add([]byte(\"x\"), 1)\nfor _, s := range decodeSeeds { f.Add(s, limit) }\nf.Add(embedded[:2], len(embedded))\n" +
				"b := []byte(strings.Repeat(\"a\", 64))\nb = append(b, '}')\nf.Add(b, math.MaxInt8)\nvar z []byte\nf.Add(z, -1)")}, nil},
		{"pure std call on range and local variables", []string{"seeds_test.go", fuzz(
			"for _, s := range decodeSeeds { f.Add(bytes.Clone(s)) }\nb := []byte(\"x\")\nf.Add(bytes.Clone(b))\n" +
				"for _, q := range []string{\"a\", \"b\"} { f.Add([]byte(strconv.Quote(q))) }\nw := \"w\"\nf.Add([]byte(strconv.Quote(w)))")}, nil},
		{"len and cap elsewhere are not writes", []string{"seeds_test.go", fuzz("f.Add(decodeSeeds[0])"), "len_test.go", bytesOut}, nil},
		{"fmt dispatches to a Stringer that reads the disk", []string{"seeds_test.go", fuzz("f.Add(fmt.Sprint(seedText{}))"), "text_test.go", stringer},
			[]string{"f.Add argument fmt.Sprint(seedText{}) is not compiled in"}},
		{"named composite literal", []string{"seeds_test.go", fuzz("f.Add([]byte(strings.Repeat(seedText{}.String(), 1)))"), "text_test.go", stringer},
			[]string{"is not compiled in"}},
		{"zero value of a named type", []string{"seeds_test.go", fuzz("var s seedText\nf.Add([]byte(s.String()))"), "text_test.go", stringer},
			[]string{"is not compiled in"}},
		{"pure call overwritten by a helper", []string{"seeds_test.go", fuzz("b := []byte(\"x\")\nb = append(b[:0], readSeed()...)\nf.Add(b)"), "read_test.go", readSeed},
			[]string{"(calls readSeed)"}},
		{"conversion shadowed in another file", []string{"seeds_test.go", fuzz("f.Add(string(nil))"), "shadow_test.go", shadowFn},
			[]string{"is not compiled in"}},
		{"copy into an alias of a local", []string{"seeds_test.go", fuzz("b := []byte(\"x\")\nalias := b\ncopy(alias, readSeed())\nf.Add(b)"), "read_test.go", readSeed},
			[]string{"(calls readSeed)"}},
		{"write through a subslice", []string{"seeds_test.go", fuzz("b := []byte(\"xy\")\nalias := b[1:]\nalias[0] = readSeed()[0]\nf.Add(b)"), "read_test.go", readSeed},
			[]string{"(calls readSeed)"}},
		{"append into a shared array", []string{"seeds_test.go", fuzz("b := make([]byte, 0, 8)\ny := append(b[:0], readSeed()...)\n_ = y\nf.Add(b[:1])"), "read_test.go", readSeed},
			[]string{"(calls readSeed)"}},
		{"range alias of a seed slice", []string{"seeds_test.go", fuzz("for _, s := range decodeSeeds { copy(s, readSeed()) }\nf.Add(decodeSeeds[0])"), "read_test.go", readSeed},
			[]string{"(calls readSeed)"}},
		{"alias of a seed slice written in another file", []string{"seeds_test.go", fuzz("f.Add(decodeSeeds[0])"), "copy_test.go",
			"package p\nvar disk []byte\nfunc init() { s := decodeSeeds[0]; copy(s, disk) }\n"},
			[]string{"(decodeSeeds shares storage with s, which is written in copy_test.go)"}},
		{"aliases that are only read", []string{"seeds_test.go", fuzz("b := []byte(\"x\")\nalias := b\nf.Add(alias)\nf.Add(b)"), "len_test.go",
			"package p\nfunc init() { for _, s := range decodeSeeds { n := len(s); _ = string(s); _ = n } }\n"}, nil},
		{"independent allocations stay independent", []string{"seeds_test.go", fuzz("b := []byte(\"x\")\nscratch := []byte(\"y\")\n_ = &scratch\nf.Add(b)")}, nil},
		{"detached copies stay independent", []string{"seeds_test.go", fuzz("b := []byte(\"x\")\nc := bytes.Clone(b)\ncopy(c, readSeed())\n" +
			"scratch := make([]byte, 1)\ncopy(scratch, b)\ncopy(scratch, readSeed())\nd := append([]byte(nil), b...)\nd[0] = readSeed()[0]\nf.Add(b)"), "read_test.go", readSeed}, nil},
		{"scalar and string dependencies stay independent", []string{"seeds_test.go", fuzz("b := []byte(\"x\")\nn := len(b)\n_ = &n\n" +
			"s := string(b)\n_ = &s\nc := b[0]\n_ = &c\nfor _, r := range b { _ = &r }\nf.Add(b)")}, nil},
		{"copy of nested slices shares the inner arrays", []string{"seeds_test.go", fuzz("bs := [][]byte{[]byte(\"x\")}\nout := make([][]byte, 1)\n" +
			"copy(out, bs)\ncopy(out[0], readSeed())\nf.Add(bs[0])"), "read_test.go", readSeed}, []string{"(calls readSeed)"}},
		{"package-level alias written in seeds_test.go", []string{"seeds_test.go", fuzz("f.Add(seed)") +
			"var seed = []byte(\"x\")\nvar alias = seed\nfunc init() { copy(alias, readSeed()) }\n", "read_test.go", readSeed},
			[]string{"(calls readSeed)"}},
		{"package-level alias in another file", []string{"seeds_test.go", fuzz("f.Add(seed)") + "var seed = []byte(\"x\")\n", "other_test.go",
			readSeed + "var other = seed[1:]\nfunc init() { copy(other, readSeed()) }\n"}, []string{"(other is written in other_test.go)"}},
		{"package variables joined through a local", []string{"seeds_test.go", fuzz("f.Add(seed)") +
			"var seed = []byte(\"x\")\nvar alias []byte\nfunc init() { x := seed; alias = x }\n", "other_test.go",
			readSeed + "func init() { copy(alias, readSeed()) }\n"}, []string{"(alias is written in other_test.go)"}},
		{"package-level alias only read", []string{"seeds_test.go", fuzz("f.Add(seed)") + "var seed = []byte(\"x\")\n", "other_test.go",
			"package p\nvar other = seed\nfunc init() { _ = len(other) }\n"}, nil},
		{"scalar and string value copies are no aliases", []string{"seeds_test.go", fuzz("seed := 1\ncopied := seed\n_ = &copied\n"+
			"s := \"x\"\nt2 := s\n_ = &t2\nc := limit\n_ = &c\nm := num\n_ = &m\nvar z int\nzc := z\n_ = &zc\nf.Add([]byte(s), seed, limit, num, z)") +
			"var num = 7\n"}, nil},
		{"same name in another scope is another variable", []string{"seeds_test.go", fuzz(
			"for _, b := range decodeSeeds { f.Add(b) }\nf.Fuzz(func(t *testing.T, b []byte) { b[0] = 1; _ = &b })\n" +
				"s := []byte(\"x\")\nf.Add(s)\n{ s := readSeed(); _ = &s }\n{ decodeSeeds := readSeed(); _ = decodeSeeds }\nf.Add(decodeSeeds[0])"),
			"read_test.go", readSeed}, nil},
		{"a captured seed written in the callback", []string{"seeds_test.go", fuzz(
			"b := []byte(\"x\")\nf.Add(b)\nf.Fuzz(func(t *testing.T, in []byte) { copy(b, readSeed()) })"), "read_test.go", readSeed},
			[]string{"f.Add argument b is not compiled in (calls readSeed)"}},
		{"an inner f is not the target's f", []string{"seeds_test.go", fuzz(
			"g := func(f *testing.F) { f.Add([]byte(\"x\")) }\n_ = g")}, []string{"FuzzDecode registers no seeds"}},
		{"slice copies stay aliases", []string{"seeds_test.go", fuzz("b := []byte(\"x\")\nc := b\n_ = &c\nf.Add(b)")},
			[]string{"(the address of c is taken)"}},
		{"multi-hop package alias only read", []string{"seeds_test.go", fuzz("f.Add(seed)") + "var seed = []byte(\"x\")\n", "other_test.go",
			"package p\nvar a = seed\nvar b = a\nvar c = b[1:]\nfunc init() { _ = len(c) }\n"}, nil},
		{"multi-hop package alias written", []string{"seeds_test.go", fuzz("f.Add(seed)") + "var seed = []byte(\"x\")\n", "other_test.go",
			readSeed + "var a = seed\nvar b = a\nvar c = b[1:]\nfunc init() { copy(c, readSeed()) }\n"}, []string{"(c is written in other_test.go)"}},
		{"package alias initializer writes", []string{"seeds_test.go", fuzz("f.Add(seed)") + "var seed = []byte(\"x\")\n", "other_test.go",
			readSeed + "var a = seed\nvar b = append(a[:0], readSeed()...)\n"}, []string{"f.Add argument seed is not compiled in"}},
		{"foreign variable is still no seed source", []string{"seeds_test.go", fuzz("f.Add(a)") + "var seed = []byte(\"x\")\n", "other_test.go",
			"package p\nvar a = seed\n"}, []string{"(a is not declared in seeds_test.go)"}},
		{"helper of another file reads the disk", []string{"seeds_test.go", fuzz("f.Add(readSeed())"), "read_test.go", readSeed},
			[]string{"f.Add argument readSeed() is not compiled in (calls readSeed)"}},
		{"local assigned from a helper", []string{"seeds_test.go", fuzz("b := []byte(\"x\")\nb = readSeed()\nf.Add(b)"), "read_test.go", readSeed},
			[]string{"(calls readSeed)"}},
		{"range over a helper result", []string{"seeds_test.go", fuzz("for _, s := range readAll() { f.Add(s) }"), "read_test.go", readSeed},
			[]string{"(calls readAll)"}},
		{"variable of another file", []string{"seeds_test.go", fuzz("f.Add(disk)"), "copy_test.go", copySeed},
			[]string{"(disk is not declared in seeds_test.go)"}},
		{"seed slice filled by another file", []string{"seeds_test.go", fuzz("for _, s := range decodeSeeds { f.Add(s) }"), "fill_test.go", fillSeed},
			[]string{"(decodeSeeds is written in fill_test.go)"}},
		{"seed slice address taken elsewhere", []string{"seeds_test.go", fuzz("f.Add(decodeSeeds[0])"), "addr_test.go", addrSeed},
			[]string{"(decodeSeeds is written in addr_test.go)"}},
		{"seed slice copied into elsewhere", []string{"seeds_test.go", fuzz("f.Add(decodeSeeds[0])"), "copy_test.go", copySeed},
			[]string{"(decodeSeeds is written in copy_test.go)"}},
		{"local shadow elsewhere is not a write", []string{"seeds_test.go", fuzz("f.Add(decodeSeeds[0])"), "x_test.go", shadowOK}, nil},
		{"seed init in seeds_test.go from a helper", []string{"seeds_test.go", fuzz("f.Add(decodeSeeds[0])") +
			"func init() { decodeSeeds[0] = readSeed() }\n", "read_test.go", readSeed}, []string{"(calls readSeed)"}},
		{"package initializer calls a helper", []string{"seeds_test.go", strings.Replace(fuzz("f.Add(decodeSeeds[0])"),
			"[][]byte{[]byte(\"{}\"), nil}", "[][]byte{readSeed()}", 1), "read_test.go", readSeed}, []string{"(calls readSeed)"}},
		{"local passed to a helper", []string{"seeds_test.go", fuzz("b := make([]byte, 8)\nfill(b)\nf.Add(b)")},
			[]string{"(b is passed to fill)"}},
		{"address of a local", []string{"seeds_test.go", fuzz("b := []byte(\"x\")\nf.Add(&b)")}, []string{"(uses &b)"}},
		{"shadowed conversion", []string{"seeds_test.go", fuzz("string := func(b []byte) []byte { return b }\nf.Add(string(nil))")},
			[]string{"(calls string)"}},
		{"fuzz parameter", []string{"seeds_test.go", fuzz("f.Fuzz(func(t *testing.T, b []byte) { f.Add(b) })")},
			[]string{"(b is a parameter)"}},
		{"seeder parameter", []string{"seeds_test.go", fuzz("add(f, nil)") + "func add(g *testing.F, b []byte) { g.Add(b) }\n"},
			[]string{"g.Add argument b is not compiled in (b is a parameter)"}},
	}
	for _, name := range []string{"nil", "true", "false", "iota"} {
		tests = append(tests,
			struct {
				name  string
				files []string
				want  []string
			}{name + " declared in another file", []string{"seeds_test.go", fuzz("f.Add(" + name + ")"), "read_test.go",
				readSeed + "var " + name + " = readSeed()\n"}, []string{"(" + name + " is not declared in seeds_test.go)"}},
			struct {
				name  string
				files []string
				want  []string
			}{name + " declared in seeds_test.go", []string{"seeds_test.go", fuzz("f.Add("+name+")") + "var " + name + " = readSeed()\n",
				"read_test.go", readSeed}, []string{"(calls readSeed)"}},
			struct {
				name  string
				files []string
				want  []string
			}{name + " declared locally", []string{"seeds_test.go", fuzz(name + " := readSeed()\nf.Add(" + name + ")"), "read_test.go", readSeed},
				[]string{"(calls readSeed)"}},
		)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := append([]string{"p.go", markedParser}, tt.files...)
			got := FuzzCheckFindings(parsePackage(t, files...))
			if len(got) != len(tt.want) {
				t.Fatalf("got %d findings, want %d: %v", len(got), len(tt.want), got)
			}
			for i, w := range tt.want {
				if !strings.Contains(got[i].Message, w) {
					t.Errorf("finding %d = %q, want it to contain %q", i, got[i].Message, w)
				}
			}
		})
	}
}

// TestFuzzCheckSeederBinding checks that a seeds_test.go helper seeds the target only
// through the *testing.F parameter it calls Add on: the target's f must be passed at
// that position.
func TestFuzzCheckSeederBinding(t *testing.T) {
	const twoF = "package p\nimport \"testing\"\nfunc addSeeds(unused, seeded *testing.F) { seeded.Add([]byte(\"x\")) }\n" +
		"func chain(g *testing.F) { addSeeds(nil, g) }\nfunc reset(f *testing.F) { f = new(testing.F); f.Add(1) }\n"
	target := func(body string) string {
		return "package p\nimport \"testing\"\nfunc FuzzDecode(f *testing.F) { " + body + " }\n"
	}
	tests := []struct {
		name string
		body string
		want []string
	}{
		{"f at the seeded position", "addSeeds(new(testing.F), f)", nil},
		{"f at the unused position", "addSeeds(f, new(testing.F))", []string{"FuzzDecode registers no seeds"}},
		{"f through a chain of seeders", "chain(f)", nil},
		{"helper reassigns its parameter", "reset(f)", []string{"FuzzDecode registers no seeds"}},
		{"target reassigns f", "f = new(testing.F); addSeeds(nil, f)", []string{"FuzzDecode registers no seeds"}},
		{"local helper shadows the seeder", "addSeeds := func(_, _ *testing.F) {}; addSeeds(nil, f); f.Fuzz(func(t *testing.T, b []byte) {})",
			[]string{"FuzzDecode registers no seeds"}},
		{"local variable shadows the seeder", "var chain func(*testing.F); chain(f)", []string{"FuzzDecode registers no seeds"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := FuzzCheckFindings(parsePackage(t, "p.go", markedParser, "fuzz_test.go", target(tt.body), "seeds_test.go", twoF))
			if len(got) != len(tt.want) {
				t.Fatalf("got %d findings, want %d: %v", len(got), len(tt.want), got)
			}
			for i, w := range tt.want {
				if !strings.Contains(got[i].Message, w) {
					t.Errorf("finding %d = %q, want it to contain %q", i, got[i].Message, w)
				}
			}
		})
	}
}

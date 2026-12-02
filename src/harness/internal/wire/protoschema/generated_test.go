package protoschema

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

// repoRoot is the repository root, relative to this package.
var repoRoot = filepath.Join("..", "..", "..", "..", "..")

func load(t *testing.T) File {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(SchemaFile)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := Load(data)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// The reference page and the TypeScript client regenerated from the committed
// schema file equal their committed copies, and the page names every method, type
// and error reason of the file.
//
//dsh:test DH-T-SDK-24
func TestGeneratedFilesMatchTheSchema(t *testing.T) {
	f := load(t)
	ref := string(Reference(f))
	for name, got := range map[string]string{ReferenceFile: ref, TypeScriptFile: string(TypeScript(f))} {
		want, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(name)))
		if err != nil {
			t.Fatalf("%s: %v (run %s)", name, err, Regenerate)
		}
		if string(want) != got {
			t.Errorf("%s differs from what %s renders (run %s)\n%s", name, SchemaFile, Regenerate, golden.Diff(string(want), got))
		}
	}
	if len(f.Methods) == 0 || len(f.Errors) == 0 || len(f.Defs) == 0 {
		t.Fatalf("the schema file has %d methods, %d errors, %d types", len(f.Methods), len(f.Errors), len(f.Defs))
	}
	for _, m := range f.Methods {
		if !strings.Contains(ref, "| `"+m.Name+"` |") {
			t.Errorf("the reference has no row for method %s", m.Name)
		}
	}
	for _, e := range f.Errors {
		if !strings.Contains(ref, "| `"+e.Reason+"` | "+strconv.Itoa(e.Code)+" |") {
			t.Errorf("the reference has no row for error %s", e.Reason)
		}
	}
	for _, d := range f.Defs {
		if !strings.Contains(ref, "\n### "+d.Name+"\n") {
			t.Errorf("the reference has no section for type %s", d.Name)
		}
	}
}

// The renderers refuse a schema construct they do not know and a dangling
// reference, rather than dropping either from the outputs.
func TestLoadIsStrict(t *testing.T) {
	for name, doc := range map[string]string{
		"unknown keyword": `{"methods":[],"errors":[],"$defs":{"A":{"type":"string","oneOf":[]}}}`,
		"dangling ref":    `{"methods":[{"name":"m","params":{"$ref":"#/$defs/Gone"}}],"errors":[],"$defs":{}}`,
	} {
		if _, err := Load([]byte(doc)); err == nil {
			t.Errorf("%s: Load accepted it", name)
		}
	}
}

// Each schema shape renders to the TypeScript type and reference cell a reader
// expects, and method names become camel-case members.
func TestShapes(t *testing.T) {
	lo, hi := 1.0, 5000.0
	for _, c := range []struct {
		s      Schema
		ts, md string
	}{
		{Schema{Ref: "#/$defs/ModelRoute"}, "ModelRoute", "[ModelRoute](#modelroute)"},
		{Schema{Type: "string", Enum: []string{"keep", "discard"}}, `"keep" | "discard"`, "`\"keep\"` \\| `\"discard\"`"},
		{Schema{Type: "array", Items: &Schema{Type: "integer"}}, "number[]", "integer array"},
		{Schema{Type: "array", Items: &Schema{Enum: []string{"a", "b"}}}, `("a" | "b")[]`, "`\"a\"` \\| `\"b\"` array"},
		{Schema{Type: "integer", Minimum: &lo, Maximum: &hi}, "number", "integer (1..5000)"},
		{Schema{}, "unknown", "any"},
		{Schema{Type: "object", AdditionalProperties: []byte(`{"type":"string"}`)}, "Record<string, string>", "object"},
		{Schema{Type: "object", AdditionalProperties: []byte(`false`)}, "Record<string, never>", "object"},
	} {
		if got := tsType(&c.s); got != c.ts {
			t.Errorf("tsType(%+v) = %s, want %s", c.s, got, c.ts)
		}
		if got := mdType(&c.s); got != c.md {
			t.Errorf("mdType(%+v) = %s, want %s", c.s, got, c.md)
		}
	}
	for in, want := range map[string]string{"initialize": "initialize", "session/working-directory/get": "sessionWorkingDirectoryGet", "$/cancel": "cancel"} {
		if got := ident(in); got != want {
			t.Errorf("ident(%q) = %q, want %q", in, got, want)
		}
	}
}

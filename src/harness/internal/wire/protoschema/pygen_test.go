package protoschema

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

// Given the protocol schema, when the generator runs, then the generated module
// equals testdata/pysdk/wire.py.golden and the committed module of the Python
// client, and every method of the schema's table has a stub or a host-method row
// (TC-25).
//
//dsh:test DH-T-PYSDK-7
func TestGeneratedPythonStable(t *testing.T) {
	f := load(t)
	got, err := Python(f)
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "pysdk/wire.py", got)
	committed, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(PythonFile)))
	if err != nil {
		t.Fatalf("%s: %v (run %s)", PythonFile, err, Regenerate)
	}
	if string(committed) != string(got) {
		t.Errorf("%s differs from what %s renders (run %s)\n%s", PythonFile, SchemaFile, Regenerate, golden.Diff(string(committed), string(got)))
	}
	src := string(got)
	for _, m := range f.Methods {
		want := "    def " + pyMethod(m.Name) + "(self, params: " + refName(m.Params.Ref)
		if m.Direction == "host-to-client" {
			want = "    " + strconv.Quote(m.Name) + ": HostMethod("
		}
		if !strings.Contains(src, want) {
			t.Errorf("method %s has no stub (want %q)", m.Name, want)
		}
	}
	for _, d := range f.Defs {
		if !strings.Contains(src, "\nclass "+d.Name+"(_Message):\n") {
			t.Errorf("type %s has no dataclass", d.Name)
		}
	}
	for _, e := range f.Errors {
		if !strings.Contains(src, strconv.Quote(e.Reason)+": "+strconv.Itoa(e.Code)+",") {
			t.Errorf("error %s has no code", e.Reason)
		}
	}
}

// A schema construct outside the generator's subset fails generation naming its
// path, rather than becoming an untyped field.
func TestPythonRefusesUnsupportedSchema(t *testing.T) {
	for name, c := range map[string]struct{ doc, path string }{
		"inline object": {`{"methods":[],"errors":[],"$defs":{"A":{"type":"object","properties":{"b":{"type":"object","properties":{"c":{"type":"string"}}}}}}}`, "A.b"},
		"unknown type":  {`{"methods":[],"errors":[],"$defs":{"A":{"type":"object","properties":{"b":{"type":"null"}}}}}`, "A.b"},
		"bare array":    {`{"methods":[],"errors":[],"$defs":{"A":{"type":"object","properties":{"b":{"type":"array"}}}}}`, "A.b"},
		"integer enum":  {`{"methods":[],"errors":[],"$defs":{"A":{"type":"object","properties":{"b":{"type":"integer","enum":["1"]}}}}}`, "A.b"},
		"scalar def":    {`{"methods":[],"errors":[],"$defs":{"A":{"type":"string"}}}`, "A"},
		"inline params": {`{"methods":[{"name":"m","direction":"client-to-host","kind":"request","params":{"type":"object"},"result":{"$ref":"#/$defs/A"}}],"errors":[],"$defs":{"A":{"type":"object","properties":{}}}}`, "m"},
		"name clash":    {`{"methods":[],"errors":[],"$defs":{"A":{"type":"object","properties":{"aB":{"type":"string"},"a_b":{"type":"string"}}}}}`, "A.a_b"},
		"reserved type": {`{"methods":[],"errors":[],"$defs":{"Transport":{"type":"object","properties":{}}}}`, "Transport"},
		"base member":   {`{"methods":[],"errors":[],"$defs":{"A":{"type":"object","properties":{"toWire":{"type":"string"}}}}}`, "A.toWire"},
	} {
		f, err := Load([]byte(c.doc))
		if err != nil {
			t.Fatalf("%s: Load: %v", name, err)
		}
		if _, err := Python(f); err == nil || !strings.Contains(err.Error(), c.path+":") {
			t.Errorf("%s: Python = %v, want a failure naming %s", name, err, c.path)
		}
	}
}

// Wire names become snake-case fields and method names snake-case stubs; a Python
// keyword gets a trailing underscore.
func TestPythonNames(t *testing.T) {
	for in, want := range map[string]string{
		"rootSessionId": "root_session_id", "mimeType": "mime_type", "id": "id", "type": "type",
		"protocolVersions": "protocol_versions", "sessionID": "session_id", "from": "from_",
	} {
		if got := pyField(in); got != want {
			t.Errorf("pyField(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"session/working-directory/get": "session_working_directory_get", "$/cancel": "cancel", "session/model/set": "session_model_set",
	} {
		if got := pyMethod(in); got != want {
			t.Errorf("pyMethod(%q) = %q, want %q", in, got, want)
		}
	}
}

package tsgen

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

// repoRoot is the repository root, relative to this package.
var repoRoot = filepath.Join("..", "..", "..", "..", "..")

// tsgen run into a temporary directory from the schema at HEAD writes every file
// of the checked-in client byte for byte, and the checked-in directory holds
// nothing else but the hand-written transport.
//
//dsh:test DH-T-SDK-26
func TestGeneratedClientIsCheckedIn(t *testing.T) {
	f, err := Load(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	if err := WriteTo(f, tmp); err != nil {
		t.Fatal(err)
	}
	generated := names(t, tmp)
	if len(generated) == 0 {
		t.Fatal("tsgen wrote no files")
	}
	dir := filepath.Join(repoRoot, filepath.FromSlash(Dir))
	for _, name := range generated {
		got, err := os.ReadFile(filepath.Join(tmp, name))
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("%s/%s: %v (run %s)", Dir, name, err, Regenerate)
			continue
		}
		if string(want) != string(got) {
			t.Errorf("%s/%s differs from what tsgen renders (run %s)\n%s", Dir, name, Regenerate, golden.Diff(string(want), string(got)))
		}
	}
	expect := slices.Sorted(slices.Values(append(slices.Clone(generated), HandWritten...)))
	if have := names(t, dir); !slices.Equal(have, expect) {
		t.Errorf("%s holds %v, want the generated files and the hand-written ones %v", Dir, have, expect)
	}
}

// The stubs carry one typed call per client-to-host method and one dispatch case
// per host-to-client method, import every definition they name and nothing the
// declarations lack; a regenerated client is identical, so the output is stable.
func TestStubsCoverTheSchema(t *testing.T) {
	f, err := Load(repoRoot)
	if err != nil {
		t.Fatal(err)
	}
	out := Generate(f)
	client, decl := string(out["client.ts"]), string(out["protocol.ts"])
	for _, m := range f.Methods {
		var want string
		if m.Direction == "host-to-client" {
			want = "    case \"" + m.Name + "\":\n"
		} else {
			want = "\"" + m.Name + "\", params)"
		}
		if !strings.Contains(client, want) {
			t.Errorf("client.ts has no %q for %s", want, m.Name)
		}
	}
	imports := client[strings.Index(client, "import type {")+len("import type {") : strings.Index(client, "} from \"./protocol\"")]
	for _, n := range strings.Fields(strings.ReplaceAll(imports, ",", " ")) {
		if !strings.Contains(decl, "export interface "+n+" ") && !strings.Contains(decl, "export type "+n+" ") {
			t.Errorf("client.ts imports %s, which protocol.ts does not declare", n)
		}
	}
	again := Generate(f)
	for name, b := range out {
		if string(again[name]) != string(b) {
			t.Errorf("%s is not stable across runs", name)
		}
	}
}

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

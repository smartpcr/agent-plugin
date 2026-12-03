package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/output"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/golden"
)

func TestMain(m *testing.M) { dshbin.Main(m) }

// surfaceJSON is the published surface as `dsh help --all --json` prints it.
func surfaceJSON(t *testing.T) string {
	t.Helper()
	r := dispatch(t, nil, "help", "--all", "--json")
	if r.status != output.OK {
		t.Fatalf("help --all --json: %+v", r)
	}
	return r.stdout
}

// INV-12: the published command surface is the tree's, and the committed golden
// holds it; regenerate with -update.
func TestSurfaceIsCurrent(t *testing.T) {
	got := surfaceJSON(t)
	golden.Assert(t, "cli/surface", got)

	var doc SurfaceDocument
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("the surface is not JSON: %v", err)
	}
	admin := map[string]string{}
	for _, c := range doc.Commands {
		admin[c.Name] = c.Admin
	}
	for name, want := range map[string]string{
		"dsh session list": "write", "dsh session delete": "write", "dsh store check": "write",
		"dsh sandbox status": "read", "dsh secret set": "write", "dsh help": "",
	} {
		if got, ok := admin[name]; !ok || got != want {
			t.Errorf("%s: admin %q (listed %v), want %q", name, got, ok, want)
		}
	}
}

// `dsh help --all` in text lists every command once; --all with a command and
// --json without --all are usage errors.
func TestHelpAll(t *testing.T) {
	r := dispatch(t, nil, "help", "--all")
	if r.status != output.OK {
		t.Fatalf("help --all: %+v", r)
	}
	doc := SurfaceDoc()
	lines := strings.Split(strings.TrimSuffix(r.stdout, "\n"), "\n")
	if len(lines) != len(doc.Commands) {
		t.Errorf("help --all printed %d lines for %d commands", len(lines), len(doc.Commands))
	}
	if !strings.Contains(r.stdout, "dsh session delete") || !strings.Contains(r.stdout, "[admin write]") {
		t.Errorf("help --all lacks the admin commands:\n%s", r.stdout)
	}
	for _, args := range [][]string{{"help", "--all", "session"}, {"help", "--json"}} {
		if r := dispatch(t, nil, args...); r.status != output.Usage {
			t.Errorf("dsh %v: %+v", args, r)
		}
	}
}

// TC-26 with the built binary: `dsh help --all --json` equals the committed
// surface golden.
//
//dsh:test DH-T-CLI-3
func TestBinarySurfaceEqualsGolden(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the dsh binary")
	}
	r := dshProcess(t, dshbin.Path(t), "", "help", "--all", "--json")
	if r.status != output.OK {
		t.Fatalf("dsh help --all --json: %+v", r)
	}
	want, err := os.ReadFile(golden.Path("cli/surface"))
	if err != nil {
		t.Fatalf("read the surface golden: %v", err)
	}
	if r.stdout != string(want) {
		t.Errorf("the binary's surface differs from testdata/cli/surface.golden; run TestSurfaceIsCurrent with -update")
	}
}

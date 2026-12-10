package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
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
	t.Parallel()
	got := surfaceJSON(t)
	golden.Assert(t, "cli/surface", got)

	var doc SurfaceDocument
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatalf("the surface is not JSON: %v", err)
	}
	admin := map[string]string{}
	for _, c := range doc.Commands {
		admin[c.Name] = c.Admin
		if c.Name == "dsh status" {
			// DH-D-JOBS-4: the published status documents the zone data line and
			// the zoneData field.
			if s := fmt.Sprint(c.Options); !strings.Contains(s, "zone data line") || !strings.Contains(s, "zoneData") {
				t.Errorf("dsh status options %s do not document the zone data line and zoneData", s)
			}
		}
	}
	for name, want := range map[string]string{
		"dsh session list": "read", "dsh session delete": "write", "dsh store check": "read",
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
	t.Parallel()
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
	t.Parallel()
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

// Every command's published usage is the usage line its own help prints, a
// group's with the command path it requires.
func TestSurfaceUsageIsTheHelpUsage(t *testing.T) {
	t.Parallel()
	doc := SurfaceDoc()
	i := 1 // doc.Commands[0] is the launcher
	newTree().walk(func(c *command) {
		sc := doc.Commands[i]
		i++
		var b bytes.Buffer
		if err := c.help(&b); err != nil {
			t.Fatalf("%s help: %v", c.spec.Name, err)
		}
		if !strings.Contains(b.String(), sc.Usage+"\n") {
			t.Errorf("%s: published usage %q is not in its help:\n%s", c.spec.Name, sc.Usage, b.String())
		}
		if len(c.children) > 0 && (sc.Args == nil || sc.Args.Min != 1 || !strings.Contains(sc.Usage, "<command>")) {
			t.Errorf("%s: a group's published usage %q does not require its command", c.spec.Name, sc.Usage)
		}
	})
}

// The session and store admin commands DH-D-CLI-7 delivers (app-cli §6.2.2),
// with their admin class, written out here rather than read from the tree, so a
// command dropped from the tree fails this test instead of leaving the golden.
func TestSurfaceHasTheStoreAdminCommands(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"dsh session list": "read", "dsh session show": "read", "dsh session export": "read",
		"dsh session import": "write", "dsh session delete": "write",
		"dsh store check": "read", "dsh store rebuild": "write",
	}
	got := map[string]string{}
	for _, c := range SurfaceDoc().Commands {
		if (strings.HasPrefix(c.Name, "dsh session ") || strings.HasPrefix(c.Name, "dsh store ")) && !c.Group {
			got[c.Name] = c.Admin
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("session and store commands = %v, want %v", got, want)
	}
}

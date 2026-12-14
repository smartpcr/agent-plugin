package tsgen

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The hand-written transport answers every host request with its id, also when
// the handler throws synchronously or rejects, stays usable after a failing
// handler, and once closed fails waiting and later requests at once without
// writing: testdata/transport_probe.mjs runs those checks against
// clients/typescript/transport.ts in a node that strips TypeScript types
// (22.18 or later, 23.6 or later), which also proves the file uses only
// erasable syntax.
func TestTransportBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node on PATH to run the TypeScript transport")
	}
	out, err := exec.Command(node, "--version").Output()
	if err != nil {
		t.Fatalf("node --version: %v", err)
	}
	if !stripsTypes(string(out)) {
		t.Skipf("node %s does not strip TypeScript types (22.18 or 23.6 and later do)", strings.TrimSpace(string(out)))
	}
	transport, err := filepath.Abs(filepath.Join(repoRoot, filepath.FromSlash(Dir), "transport.ts"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "--no-warnings", filepath.Join("testdata", "transport_probe.mjs"), transport)
	got, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(got)) != "ok" {
		t.Fatalf("transport_probe.mjs: %v\n%s", err, got)
	}
}

// stripsTypes reports whether the node of version v (as `node --version`
// prints it) runs .ts files without a flag.
func stripsTypes(v string) bool {
	m := regexp.MustCompile(`^v(\d+)\.(\d+)\.`).FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major > 23 || major == 23 && minor >= 6 || major == 22 && minor >= 18
}

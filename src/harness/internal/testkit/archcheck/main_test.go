package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/archtest"
)

func writeGraph(t *testing.T, pkgs ...archtest.Package) string {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, p := range pkgs {
		if err := enc.Encode(p); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(t.TempDir(), "deps.json")
	if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

// The tagged graph that imports the AWS SDK only from its provider passes; the
// same import from an untagged package fails naming it; an unknown tag and an
// empty or missing graph are refused.
func TestRunEvaluatesTheTaggedRules(t *testing.T) {
	aws := "github.com/aws/aws-sdk-go-v2/config"
	tagged := writeGraph(t, archtest.Package{ImportPath: archtest.BedrockPackage, Imports: []string{aws}}, archtest.Package{ImportPath: aws})
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-tag", "dsh_bedrock", "-graph", tagged}, &stdout, &stderr); code != 0 || stdout.Len() != 0 {
		t.Fatalf("dsh_bedrock graph: exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
	route := archtest.HarnessModule + "/internal/llm/route"
	misplaced := writeGraph(t, archtest.Package{ImportPath: route, Imports: []string{aws}})
	if code := run([]string{"-tag", "dsh_bedrock", "-graph", misplaced}, &stdout, &stderr); code != 1 {
		t.Fatalf("misplaced import: exit %d, want 1", code)
	}
	if lines := strings.Split(strings.TrimSpace(stdout.String()), "\n"); len(lines) != 1 || !strings.Contains(lines[0], route+" imports "+aws) {
		t.Fatalf("misplaced import: %q, want one violation naming %s", lines, route)
	}
	empty := writeGraph(t)
	for _, args := range [][]string{{"-tag", "dsh_unknown", "-graph", tagged}, {"-graph", empty}, {"-graph", filepath.Join(t.TempDir(), "none")}, {"-bogus"}} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("run(%q) exit %d, want 2", args, code)
		}
	}
}

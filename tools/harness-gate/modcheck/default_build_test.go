package modcheck

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/default_cloud_modules.golden from the default build's module list")

// defaultCloudHeader is the first line of the default build's cloud-module golden.
const defaultCloudHeader = "# cloud vendor modules in the default build"

// cloudModules is the sorted, unique module paths of paths that CloudVendorOf
// gives a vendor, rendered one per line under defaultCloudHeader.
func cloudModules(paths []string) string {
	var kept []string
	for _, p := range paths {
		if _, ok := CloudVendorOf(p); ok {
			kept = append(kept, p)
		}
	}
	slices.Sort(kept)
	var b strings.Builder
	b.WriteString(defaultCloudHeader + "\n")
	for _, p := range slices.Compact(kept) {
		b.WriteString(p + "\n")
	}
	return b.String()
}

// TestDefaultBuildHasNoCloudModule is M5-TC-14 (INV-M5-6): the untagged dsh
// command's dependency graph holds no module of any cloud vendor in
// CloudVendors, matched under its path-boundary rule, and the rendering equals
// the committed golden, which holds only the header line.
func TestDefaultBuildHasNoCloudModule(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("the go command is required to list the default build: %v", err)
	}
	cmd := exec.Command(gobin, "list", "-deps", "-f", "{{with .Module}}{{.Path}}{{end}}", "./cmd/dsh")
	cmd.Dir = filepath.Join(repoRoot, "src", "harness")
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("go list -deps ./cmd/dsh: %v\n%s", err, stderr)
	}
	got := cloudModules(strings.Fields(string(out)))
	golden := filepath.Join("testdata", "default_cloud_modules.golden")
	if *update {
		if os.Getenv("CI") != "" {
			t.Fatal("-update is refused under CI")
		}
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != strings.ReplaceAll(string(want), "\r\n", "\n") {
		t.Errorf("the default build's cloud modules differ from %s (rerun with -update after checking the change):\n%s", golden, got)
	}
}

// TestDefaultBuildFilterUsesTheRegistry pins the filter to the whole
// CloudVendors registry and its path-boundary rule: every Google prefix counts,
// and a bare string prefix ("github.com/awslabs") does not.
func TestDefaultBuildFilterUsesTheRegistry(t *testing.T) {
	got := cloudModules([]string{
		"golang.org/x/oauth2",
		"google.golang.org/api/option",
		"github.com/googleapis/gax-go/v2",
		"github.com/aws/smithy-go",
		"github.com/awslabs/x",
		"golang.org/x/sync",
	})
	want := defaultCloudHeader + "\n" +
		"github.com/aws/smithy-go\n" +
		"github.com/googleapis/gax-go/v2\n" +
		"golang.org/x/oauth2\n" +
		"google.golang.org/api/option\n"
	if got != want {
		t.Errorf("filtered list:\n%s\nwant:\n%s", got, want)
	}
}

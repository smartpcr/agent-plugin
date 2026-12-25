package update_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
)

// A new program that does not start, or whose --version fails, reports no
// version. This test binary is such a program: it knows no --version flag.
func TestAProgramThatCannotReportItsVersionIsRefused(t *testing.T) {
	if v, err := update.ProbeVersion(context.Background(), filepath.Join(t.TempDir(), "gone")); err == nil {
		t.Fatalf("a missing program reported %q", v)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if v, err := update.ProbeVersion(context.Background(), self); err == nil || !strings.Contains(err.Error(), "--version exited with 2") {
		t.Fatalf("probe = %q, %v; want its exit code", v, err)
	}
}

func TestOnlyADshVersionLineNamesAVersion(t *testing.T) {
	if v, err := update.ParseVersionLine("dsh 1.4.0 (abc123, go1.27.5)\n"); err != nil || v != "1.4.0" {
		t.Fatalf("version = %q, %v", v, err)
	}
	for _, out := range []string{"", "dsh\n", "node v22.1.0\n", "usage: dsh 1.4.0\n"} {
		if v, err := update.ParseVersionLine(out); err == nil {
			t.Errorf("%q named version %q", out, v)
		}
	}
}

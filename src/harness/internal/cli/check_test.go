package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/cli/cmdline"
)

// Check reads a command line as Main does and refuses with Main's usage error, but
// never runs the command or launches the profile.
func TestCheckParsesWithoutRunning(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	out := filepath.Join(home, "s.dshx.gz")
	for _, args := range [][]string{
		{"version"}, {"web"}, {"--safe", "web"}, {"--home", home, "web"}, {"--profile", "sdk", "--anything"},
		{"--home", home, "session", "export", "01J9Z3K7Q8", "--out", out}, {"sandbox", "status", "--json"},
		{"help", "catalog", "commands"}, {"sandbox", "status", "--help"},
	} {
		if err := Check(args); err != nil {
			t.Errorf("Check(%q) = %v", args, err)
		}
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Check ran session export: %s exists (%v)", out, err)
	}
	for _, args := range [][]string{
		{}, {"--home"}, {"session", "export"}, {"sandbox", "status", "unexpected"}, {"session", "export", "1", "--out"},
		{"sandbox"}, {"--nope", "web"}, {"--safe", "status"}, {"--version", "--profile", "web"},
	} {
		var u *cmdline.UsageError
		if err := Check(args); !errors.As(err, &u) {
			t.Errorf("Check(%q) = %v, want a usage error", args, err)
		}
	}
	if err := Check([]string{"upgrade"}); err == nil {
		t.Error("Check accepts the unknown profile upgrade")
	}
}

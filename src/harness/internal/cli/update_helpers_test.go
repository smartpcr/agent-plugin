package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/launch"
)

type updateRun struct {
	run
	exe string
}

// dispatchUpdate runs `dsh update` against feed with a program file of its own.
func dispatchUpdate(t *testing.T, feed string, args ...string) updateRun {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "dsh")
	if err := os.WriteFile(exe, []byte("old program"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	env := Env{
		Request: launch.Request{Args: append([]string{"dsh", "update"}, args...),
			Build: launch.BuildIdentity{Version: "1.0.0"}, Environ: []string{FeedEnv + "=" + feed}},
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, executable: exe,
	}
	status := Main(context.Background(), env)
	return updateRun{run{status, out.String(), errOut.String()}, exe}
}

func fileSum(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

var oldProgramSum = func() string { s := sha256.Sum256([]byte("old program")); return hex.EncodeToString(s[:]) }()

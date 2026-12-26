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

// reportsVersion is a probe standing in for running the new program: the
// test archives hold text, not a program.
func reportsVersion(v string) func(context.Context, string) (string, error) {
	return func(context.Context, string) (string, error) { return v, nil }
}

// dispatchUpdate runs `dsh update` against feed with a program file of its own;
// the new program's probe reports 2.0.0, the test feeds' version.
func dispatchUpdate(t *testing.T, feed string, args ...string) updateRun {
	t.Helper()
	return dispatchUpdateProbed(t, reportsVersion("2.0.0"), feed, args...)
}

// dispatchUpdateProbed is dispatchUpdate with the given probe; nil is the
// production probe, which runs the new file.
func dispatchUpdateProbed(t *testing.T, probe func(context.Context, string) (string, error), feed string, args ...string) updateRun {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "dsh")
	if err := os.WriteFile(exe, []byte("old program"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	env := Env{
		Request: launch.Request{Args: append([]string{"dsh", "update"}, args...),
			Build: launch.BuildIdentity{Version: "1.0.0"}, Environ: []string{FeedEnv + "=" + feed}},
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, executable: exe, updateProbe: probe,
		// The test programs are text, which holds no Authenticode signature:
		// both name one stand-in signer, as two signed releases would.
		updatePublisher: func(string) (string, error) { return "CN=dsh", nil },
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

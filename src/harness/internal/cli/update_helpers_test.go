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
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/updatefeed"
	"github.com/smartpcr/agent-plugin/src/harness/internal/update"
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

// feedRoot trusts the test feeds: the compiled keys in a dsh_testupdatekey build,
// the test key handed in where none is compiled in.
func feedRoot() *update.TrustRoot {
	if !update.Compiled().Empty() {
		return nil
	}
	r := updatefeed.TrustRoot()
	return &r
}

// dispatchUpdate runs `dsh update` against feed with a program file of its own;
// the new program's probe reports 2.0.0, the test feeds' version.
func dispatchUpdate(t *testing.T, feed string, args ...string) updateRun {
	t.Helper()
	return dispatchUpdateRooted(t, feedRoot(), reportsVersion("2.0.0"), feed, args...)
}

// dispatchUpdateProbed is dispatchUpdate with the given probe; nil is the
// production probe, which runs the new file.
func dispatchUpdateProbed(t *testing.T, probe func(context.Context, string) (string, error), feed string, args ...string) updateRun {
	t.Helper()
	return dispatchUpdateRooted(t, feedRoot(), probe, feed, args...)
}

// dispatchUpdateRooted is dispatchUpdateProbed trusting root; nil is the keys
// this build compiled in.
func dispatchUpdateRooted(t *testing.T, root *update.TrustRoot, probe func(context.Context, string) (string, error), feed string, args ...string) updateRun {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "dsh")
	if err := os.WriteFile(exe, []byte("old program"), 0o755); err != nil {
		t.Fatal(err)
	}
	return dispatchUpdateOf(t, exe, root, probe, feed, args...)
}

// dispatchUpdateOf is dispatchUpdateRooted for the program file exe; empty is
// this process's own, so only --check may be asked of it.
func dispatchUpdateOf(t *testing.T, exe string, root *update.TrustRoot, probe func(context.Context, string) (string, error), feed string, args ...string) updateRun {
	t.Helper()
	var out, errOut bytes.Buffer
	env := Env{
		Request: launch.Request{Args: append([]string{"dsh", "update"}, args...),
			Build: launch.BuildIdentity{Version: "1.0.0"}, Environ: []string{FeedEnv + "=" + feed}},
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, executable: exe, updateProbe: probe, updateRoot: root,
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

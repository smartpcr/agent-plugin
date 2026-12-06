package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/publish"
)

// tagOnlyClient is a release host on which every tag points at commit and nothing
// else may be called.
type tagOnlyClient struct {
	publish.Client
	commit string
}

func (c tagOnlyClient) TagCommit(context.Context, string) (string, bool, error) {
	return c.commit, true, nil
}

// The publish and retire-draft commands refuse a usage error with exit 2 and a refused
// release with exit 1 naming why, before any build or release-host call.
func TestPublishCommands(t *testing.T) {
	sha := strings.Repeat("a", 40)
	t.Setenv("GITHUB_REPOSITORY", "o/r")
	for _, tc := range []struct {
		name string
		args []string
		sign bool
		code int
		want string
	}{
		{"no version", []string{"publish", "--commit", sha, "--out", t.TempDir()}, true, 2, "are required"},
		{"short commit", []string{"publish", "--version", "1.2.3", "--commit", "abc", "--out", t.TempDir()}, true, 2, "are required"},
		{"no certificate", []string{"publish", "--version", "1.2.3", "--commit", sha, "--out", t.TempDir()}, false, 2, "DSH_SIGN_THUMBPRINT"},
		{"not a release checkout", []string{"publish", "--root", t.TempDir(), "--version", "1.2.3", "--commit", sha, "--out", t.TempDir(), "--dist", t.TempDir()}, true, 1, "FAILED"},
		{"retire usage", []string{"retire-draft", "--version", "1.2.3"}, false, 2, "are required"},
		{"retire outside a checkout", []string{"retire-draft", "--root", t.TempDir(), "--version", "1.2.3", "--draft", "dsh-acceptance-v1.2.3"}, false, 1, "retire-draft: FAILED"},
	} {
		if tc.sign {
			t.Setenv(signThumbprintEnv, strings.Repeat("0", 40))
			t.Setenv(signTimestampEnv, "https://timestamp.example.com")
		} else {
			t.Setenv(signThumbprintEnv, "")
		}
		var out, errOut strings.Builder
		if code := run(t.Context(), tc.args, &out, &errOut); code != tc.code || !strings.Contains(out.String()+errOut.String(), tc.want) {
			t.Errorf("%s: exit %d, want %d naming %q:\n%s%s", tc.name, code, tc.code, tc.want, out.String(), errOut.String())
		}
	}

	// A clean checkout of the tagged release commit whose DH-S-39 record does not
	// admit the wheels is refused before the GoReleaser build runs.
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "LICENSE"), []byte("MIT License\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "LICENSE")
	git("commit", "-q", "-m", "LICENSE")
	head := git("rev-parse", "HEAD")
	built := false
	client, build := publishClient, publishBuild
	t.Cleanup(func() { publishClient, publishBuild = client, build })
	publishClient = func(string) publish.Client { return tagOnlyClient{commit: head} }
	publishBuild = func(context.Context, io.Writer, string, string, string) error {
		built = true
		return nil
	}
	t.Setenv(signThumbprintEnv, strings.Repeat("0", 40))
	t.Setenv(signTimestampEnv, "https://timestamp.example.com")
	outDir := filepath.Join(t.TempDir(), "out")
	var out, errOut strings.Builder
	code := run(t.Context(), []string{"publish", "--root", dir, "--version", "1.2.3", "--commit", head, "--out", outDir}, &out, &errOut)
	if code != 1 || !strings.Contains(out.String(), "FAILED: v1.2.3 not built") {
		t.Errorf("refused provenance: exit %d:\n%s%s", code, out.String(), errOut.String())
	}
	if built {
		t.Error("the GoReleaser build ran for a release whose provenance is refused")
	}
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		t.Errorf("a refused release wrote %s: %v", outDir, err)
	}
}

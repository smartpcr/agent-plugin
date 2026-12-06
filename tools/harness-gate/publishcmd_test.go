package main

import (
	"strings"
	"testing"
)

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
}

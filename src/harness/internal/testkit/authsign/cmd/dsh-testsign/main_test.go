package main

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/authsign"
)

const (
	thumb = "0123456789ABCDEF0123456789ABCDEF01234567"
	tool  = `C:\sdk\signtool.exe`
	exe   = `C:\x\dsh.exe`
)

// The command signs without a timestamp, prints only the subject of a valid signature,
// and says why it failed; no output holds the thumbprint.
func TestSignAndVerify(t *testing.T) {
	for _, tc := range []struct {
		name, thumb string
		args        []string
		toolErr     error
		code        int
		out, err    string
		tool        []string // signtool's arguments, when it ran
	}{
		{name: "no arguments", thumb: thumb, code: 2, err: "usage: "},
		{name: "unknown verb", thumb: thumb, args: []string{"timestamp", exe}, code: 2, err: "usage: "},
		{name: "empty path", thumb: thumb, args: []string{"sign", ""}, code: 2, err: "usage: "},
		{name: "no thumbprint", args: []string{"sign", exe}, code: 1, err: authsign.ThumbprintEnv + " is unset"},
		{name: "sign", thumb: thumb, args: []string{"sign", exe}, tool: []string{"sign", "/sha1", thumb, "/fd", "sha256", exe}},
		{name: "verify", thumb: thumb, args: []string{"verify", exe}, out: "CN=dsh test\n", tool: []string{"verify", "/pa", exe}},
		{name: "not signed", thumb: thumb, args: []string{"verify", exe}, toolErr: errors.New("no signature"), code: 1, err: "no signature", tool: []string{"verify", "/pa", exe}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ran []string
			o := authsign.Options{Tool: tool, GOOS: "windows", Getenv: func(string) string { return tc.thumb },
				Run: func(_ context.Context, argv, _ []string) (string, error) {
					switch {
					case argv[0] == tool:
						ran = argv[1:]
						return "", tc.toolErr
					case strings.Contains(argv[len(argv)-1], "Get-AuthenticodeSignature"):
						return "Valid|" + thumb + "|CN=dsh test", nil
					}
					return thumb + "|True|1.3.6.1.5.5.7.3.3|CN=dsh test", nil
				}}
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), o, tc.args, &stdout, &stderr)
			if code != tc.code || stdout.String() != tc.out || !strings.Contains(stderr.String(), tc.err) || tc.err == "" && stderr.Len() > 0 {
				t.Errorf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
			}
			if !slices.Equal(ran, tc.tool) {
				t.Errorf("signtool ran with %q, want %q", ran, tc.tool)
			}
			if strings.Contains(stdout.String()+stderr.String(), thumb) {
				t.Error("the output holds the thumbprint")
			}
		})
	}
}

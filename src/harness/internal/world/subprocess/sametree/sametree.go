// Package sametree starts a test binary again as a child in its caller's own
// process tree, for a fixture that plays a program with a child of its own.
package sametree

import (
	"errors"
	"os"
	"testing"
)

// inTest reports whether this process is a test binary; a test replaces it.
var inTest = testing.Testing

// Reexec starts the running binary again with exactly env and no standard
// streams, and returns its pid. It sets no process group, session, control group
// or job, so whatever ends the caller's tree ends the child. Outside a test
// binary it starts nothing and fails: subprocess.Start is how the product starts
// a program.
func Reexec(env []string) (int, error) {
	if !inTest() {
		return 0, errors.New("sametree: only a test binary may start itself again")
	}
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	// Windows refuses a list of fewer than three files.
	p, err := os.StartProcess(exe, []string{exe}, &os.ProcAttr{Env: env, Files: []*os.File{nil, nil, nil}})
	if err != nil {
		return 0, err
	}
	return p.Pid, nil
}

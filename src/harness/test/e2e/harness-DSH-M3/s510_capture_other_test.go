//go:build e2e && !windows && !linux

package e2e

import (
	"errors"
	"runtime"
)

func s510Procs() (map[uint32]s510Proc, error) {
	return nil, errors.New("no process-tree egress capture on " + runtime.GOOS)
}

func s510TCP() ([]s510Sock, error) {
	return nil, errors.New("no process-tree egress capture on " + runtime.GOOS)
}

func s510Created(uint32) (uint64, bool) { return 0, false }

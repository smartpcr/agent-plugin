//go:build !linux && !windows

package main

import (
	"context"
	"fmt"
	"io"
	"runtime"
)

// superviseLane is lanerun without --lock, the Linux supervisor of P-44 (2) (e).
// Outside Linux and Windows it is a set-up error: no lane runs its tree there.
func superviseLane(_ context.Context, l *laneLog, _ laneSupervisor, _ []string, _, _ io.Writer) int {
	l.printf("lanerun: set-up error: supervisor: %s", fmt.Sprintf("no supervisor on %s", runtime.GOOS))
	return laneExitSetup
}

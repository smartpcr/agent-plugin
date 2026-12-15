//go:build testhook

package upstreamimport

import (
	"fmt"
	"os"
	"time"
)

// init arms the CrashAfterBlobsEnv fault: Run reports the named session's
// stored attachments and stops before its events, until the test kills the
// process (the source rules keep os.Exit in cmd/dsh). No release build
// compiles it.
func init() {
	id := os.Getenv(CrashAfterBlobsEnv)
	if id == "" {
		return
	}
	afterBlobs = func(s string) {
		if s != id {
			return
		}
		fmt.Fprintln(os.Stderr, "upstreamimport: testhook crash after blobs", s)
		// A sleep, not select {}: a CLI process may have no other goroutine,
		// and the runtime would end it as deadlocked before the kill.
		for {
			time.Sleep(time.Hour)
		}
	}
}

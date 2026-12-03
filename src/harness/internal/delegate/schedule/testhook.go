//go:build testhook

package schedule

import (
	"fmt"
	"os"
)

// init arms the CrashAfterSendEnv fault: the firing goroutine reports the
// durable send and stops before its receipt, holding its claim, until the
// test kills the process (the source rules keep os.Exit in cmd/dsh). No
// release build compiles it.
func init() {
	if os.Getenv(CrashAfterSendEnv) == "" {
		return
	}
	defaultAfterSend = func(l Lease) error {
		fmt.Fprintln(os.Stderr, "schedule: testhook crash after send", l.MessageID)
		select {}
	}
}

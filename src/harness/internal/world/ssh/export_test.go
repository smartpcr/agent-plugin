package ssh

import "time"

// SetStopWait shortens how long a cancelled Run waits for the helper's stop
// confirmation, for the duration of a test.
func SetStopWait(d time.Duration) (restore func()) {
	old := stopWait
	stopWait = d
	return func() { stopWait = old }
}

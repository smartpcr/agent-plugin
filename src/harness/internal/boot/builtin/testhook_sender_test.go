//go:build testhook

package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/telemetry/otlplog"
)

// TestSenderNumbersAndLogsRequests drives runSender through its request file:
// records are numbered from 1 with the channel's sequence, the range is logged,
// a malformed request is logged and dropped, the withdrawal is logged once and
// a record the closed channel refuses is logged refused and not numbered.
func TestSenderNumbersAndLogsRequests(t *testing.T) {
	dir := t.TempDir()
	log := &senderLog{path: filepath.Join(dir, "outcomes.log")}
	var seq uint64
	var got []string
	var closed atomic.Bool
	emit := func(r otlplog.Record) (uint64, bool) {
		if closed.Load() {
			return 0, false
		}
		seq++
		got = append(got, r.Body)
		return seq, true
	}
	stop, withdrawn, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() { defer close(done); runSender(stop, withdrawn, dir, emit, log) }()
	read := func() string { b, _ := os.ReadFile(log.path); return string(b) }
	waitFor := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(read(), want) {
			if time.Now().After(deadline) {
				t.Fatalf("the log lacks %q:\n%s", want, read())
			}
			<-time.After(senderPoll)
		}
	}
	request := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "emit"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	request("3\n")
	waitFor("emitted 1 3\n")
	request("x")
	waitFor("bad-request")
	request("2")
	waitFor("emitted 4 5\n")
	close(withdrawn)
	waitFor("withdrawn ")
	closed.Store(true)
	request("1")
	waitFor("refused 6\n")
	close(stop)
	<-done

	if strings.Join(got, ",") != "record 1,record 2,record 3,record 4,record 5" {
		t.Errorf("emitted bodies %v", got)
	}
	if n := strings.Count(read(), "withdrawn "); n != 1 {
		t.Errorf("the withdrawal is logged %d times:\n%s", n, read())
	}
	log.outcome(otlplog.Outcome{First: 1, Last: 5, Records: 5, Status: otlplog.Delivered})
	if !strings.Contains(read(), "delivered 1 5 5 0 ") {
		t.Errorf("the outcome line is missing:\n%s", read())
	}
}

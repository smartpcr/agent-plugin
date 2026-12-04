//go:build scenario

package scenarios

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestStuckCleanupIsNamedAndTheProcessEnds: a cleanup that never returns is named,
// and the process still ends (areas/boot.md DH-E-BOOT-4; DH-D-BOOT-8, DH-D-BOOT-5,
// DH-ADR-BOOT-9). Executed in DH-S-39 (step 39.13) on Windows 11 and on Linux;
// authored in DH-S-39.
//
// Given a scenario build of dsh with one probe component whose effect cleanup
// blocks while {marker} exists, DH-E-BOOT-2's control hook and a short
// ShutdownTimeout, profile headless with the probe mounted and its task read from
// a standard input kept open, when (1) it starts and reaches readiness, (2) the
// probe is disabled through the control hook and (3) the termination signal is
// sent, then after (2) the hook's result is failed and names the probe's entry id
// and effect label, the log repeats it and the other entries keep serving; after
// (3) the process exits 124 within the bound plus two seconds and standard error
// lists the same entry and label with a goroutine dump. Cleanup removes the
// marker; a process still running is killed and its log kept.
//
// Inputs are shell command lines over {home}, {marker} and {stderr}:
// DSH_SCENARIO_BOOT4_START runs the scenario build's `dsh headless` on {home} in
// the foreground with its standard input kept open, its probe blocking on
// {marker} and its standard error written to {stderr}, exiting with dsh's status;
// DSH_SCENARIO_BOOT4_READY exits 0 once the host is ready; DSH_SCENARIO_BOOT4_DISABLE
// disables the probe through the control hook and prints its result;
// DSH_SCENARIO_BOOT4_SERVING exits 0 when every other entry answers;
// DSH_SCENARIO_BOOT4_LOG prints the host's log; DSH_SCENARIO_BOOT4_TERM sends the
// termination signal (SIGTERM, or closing the console on Windows);
// DSH_SCENARIO_BOOT4_KILL kills the host. DSH_SCENARIO_BOOT4_ENTRY and
// DSH_SCENARIO_BOOT4_LABEL name the probe's entry id and effect label;
// DSH_SCENARIO_BOOT4_BOUND is the build's ShutdownTimeout (a Go duration).
//
//dsh:scenario DH-E-BOOT-4
func TestStuckCleanupIsNamedAndTheProcessEnds(t *testing.T) {
	startT := need(t, "DSH_SCENARIO_BOOT4_START", "command running the scenario build's dsh headless on {home}")
	readyT := need(t, "DSH_SCENARIO_BOOT4_READY", "command exiting 0 once the host is ready")
	disableT := need(t, "DSH_SCENARIO_BOOT4_DISABLE", "command disabling the probe through the control hook")
	servingT := need(t, "DSH_SCENARIO_BOOT4_SERVING", "command exiting 0 when the other entries answer")
	logT := need(t, "DSH_SCENARIO_BOOT4_LOG", "command printing the host's log")
	termT := need(t, "DSH_SCENARIO_BOOT4_TERM", "command sending the host the termination signal")
	killT := need(t, "DSH_SCENARIO_BOOT4_KILL", "command killing the host")
	entry := need(t, "DSH_SCENARIO_BOOT4_ENTRY", "the probe's entry id")
	label := need(t, "DSH_SCENARIO_BOOT4_LABEL", "the probe's effect label")
	bound, err := time.ParseDuration(need(t, "DSH_SCENARIO_BOOT4_BOUND", "the build's ShutdownTimeout, a Go duration"))
	if err != nil {
		t.Fatalf("DSH_SCENARIO_BOOT4_BOUND: %v", err)
	}
	dir := t.TempDir()
	v := map[string]string{
		"home":   filepath.Join(dir, "home"),
		"marker": filepath.Join(dir, "marker"),
		"stderr": filepath.Join(dir, "stderr.txt"),
	}
	if err := os.WriteFile(v["marker"], []byte("block\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// (1)
	host := startShell(t, expand(startT, v))
	t.Cleanup(func() {
		_ = os.Remove(v["marker"])
		select {
		case <-host.done:
		default:
			out, _ := storeStep(t, "kill the host", expand(killT, v))
			log, _ := storeStep(t, "keep the host's log", expand(logT, v))
			t.Logf("the host was still running at cleanup and was killed (%s); its log:\n%s", out, log)
		}
	})
	waitUntil(t, 60*time.Second, "the host's readiness", func() bool {
		_, err := storeStep(t, "readiness", expand(readyT, v))
		return err == nil
	})

	// (2)
	res, _ := storeStep(t, "disable the probe", expand(disableT, v))
	if !regexp.MustCompile(`(?i)\bfailed\b`).MatchString(res) {
		t.Errorf("disabling the probe: the hook's result is not failed:\n%s", res)
	}
	for _, p := range boot4Named(res, entry, label, false) {
		t.Errorf("disabling the probe: the hook's result %s", p)
	}
	for _, p := range boot4Named(s39Step(t, "the host's log", expand(logT, v)), entry, label, false) {
		t.Errorf("the log %s", p)
	}
	s39Step(t, "the other entries serve", expand(servingT, v))

	// (3) One deadline covers delivering the signal and the host's exit: the
	// helper runs alongside, so a helper that blocks while the host exits late
	// cannot move the start of the bound.
	limit := bound + 2*time.Second
	sent := time.Now()
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	term := startShell(t, expand(termT, v))
	select {
	case <-host.done:
	case <-deadline.C:
		t.Fatalf("the host did not exit within %s of sending the termination signal", limit)
	}
	took := time.Since(sent)
	for _, p := range boot4Exit(s39Exit(host.err), took, limit) {
		t.Errorf("after the termination signal %s (%v)", p, host.err)
	}
	select {
	case <-term.done:
		if term.err != nil {
			t.Errorf("sending the termination signal: %v\n%s", term.err, term.out)
		}
	case <-deadline.C:
		t.Errorf("the termination helper was still running %s after it started", limit)
	}
	stderr, err := os.ReadFile(v["stderr"])
	if err != nil {
		t.Fatalf("the host's standard error: %v", err)
	}
	for _, p := range boot4Named(string(stderr), entry, label, true) {
		t.Errorf("standard error %s", p)
	}
}

// boot4GoroutineDump matches a goroutine header of runtime.Stack's dump.
var boot4GoroutineDump = regexp.MustCompile(`(?m)^goroutine \d+ \[`)

// boot4Exit is what keeps an exit with code, took after the signal was sent,
// from being the watchdog's: status 124 within limit (the bound plus two seconds).
func boot4Exit(code int, took, limit time.Duration) []string {
	var out []string
	if code != 124 {
		out = append(out, fmt.Sprintf("the host exited %d, want 124", code))
	}
	if took > limit {
		out = append(out, fmt.Sprintf("the host exited %s after the signal was sent, past the %s bound", took, limit))
	}
	return out
}

// boot4Named is what text fails to say of the stuck cleanup: a line naming both
// the entry id and the effect label, and with dump a goroutine dump.
func boot4Named(text, entry, label string, dump bool) []string {
	var out []string
	named := false
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, entry) && strings.Contains(l, label) {
			named = true
			break
		}
	}
	if !named {
		out = append(out, fmt.Sprintf("names no line with entry %q and effect label %q", entry, label))
	}
	if dump && !boot4GoroutineDump.MatchString(text) {
		out = append(out, "holds no goroutine dump")
	}
	return out
}

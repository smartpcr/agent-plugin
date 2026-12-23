//go:build windows

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// hookTreeKill sets treeKillListed for the rest of the test.
func hookTreeKill(t *testing.T, hook func() error) {
	t.Helper()
	saved := treeKillListed
	t.Cleanup(func() { treeKillListed = saved })
	treeKillListed = hook
}

// TestHoldTreeKillRefusesANewProcess: a member of the tree that starts a process
// after the kill has listed the job, and before it terminates it, starts none, so
// no process the kill does not wait for holds the working directory.
func TestHoldTreeKillRefusesANewProcess(t *testing.T) {
	const rounds = 20
	script := filepath.Join(t.TempDir(), "spawn.cmd")
	// %FLAGS% is the directory of the flag files. The loops start no process.
	body := "@echo off\r\n" +
		"echo ready>\"%FLAGS%\\ready\"\r\n" +
		":wait\r\n" +
		"if not exist \"%FLAGS%\\go\" goto wait\r\n" +
		"cmd /c \"echo made>\"%FLAGS%\\made\"\"\r\n" +
		"echo tried>\"%FLAGS%\\tried\"\r\n" +
		":run\r\n" +
		"goto run\r\n"
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ran, unremoved := 0, 0
	var lastMade string
	var lastRemoval error
	for range rounds {
		made, rerr := killSpawningRound(t, script)
		if made != "" {
			ran++
			lastMade = made
		}
		if rerr != nil {
			unremoved++
			lastRemoval = rerr
		}
	}
	if ran > 0 {
		t.Errorf("in %d of %d rounds the process \"cmd /c echo made\" that the tree started during the kill ran (last: it wrote %s)", ran, rounds, lastMade)
	}
	if unremoved > 0 {
		t.Errorf("in %d of %d rounds the working directory could not be removed when the kill returned (last: %v)", unremoved, rounds, lastRemoval)
	}
}

// killSpawningRound runs script in a fresh directory and kills it, letting it
// try to start a process between the kill's first listing and the termination. It
// returns the file that process wrote, if it ran, and the error of removing the
// directory right after the kill.
func killSpawningRound(t *testing.T, script string) (made string, removal error) {
	t.Helper()
	dir, flags := filepath.Join(t.TempDir(), "work"), t.TempDir()
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	exists := func(flag string) bool {
		_, err := os.Stat(filepath.Join(flags, flag))
		return err == nil
	}
	cmd := exec.Command(script)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "FLAGS="+flags)
	var hookErr error
	hookTreeKill(t, func() error {
		if hookErr = os.WriteFile(filepath.Join(flags, "go"), nil, 0o600); hookErr == nil {
			waitUntil(func() bool { return exists("tried") })
		}
		return nil
	})
	kill := startTree(t, cmd)
	defer cmd.Wait()
	ready := waitUntil(func() bool { return exists("ready") })
	kerr := kill()
	removal = os.Remove(dir)
	switch {
	case !ready:
		t.Fatalf("the script wrote no ready within %s", treeTestWait)
	case kerr != nil:
		t.Fatalf("kill: %v", kerr)
	case hookErr != nil:
		t.Fatal(hookErr)
	case !exists("tried"):
		t.Fatalf("the script did not try to start a process within %s of the kill's listing", treeTestWait)
	}
	if exists("made") {
		made = filepath.Join(flags, "made")
	}
	return made, removal
}

// TestHoldTreeKillReportsItsErrorToEveryCall: the kill runs once, a call made
// meanwhile waits for it, and every call returns its error, so a run past its
// deadline, whose first kill is the deadline's own, reports it.
func TestHoldTreeKillReportsItsErrorToEveryCall(t *testing.T) {
	planted := errors.New("planted")

	t.Run("calls", func(t *testing.T) {
		var ran atomic.Int32
		entered, release := make(chan struct{}, 1), make(chan struct{})
		letGo := sync.OnceFunc(func() { close(release) })
		hookTreeKill(t, func() error {
			if ran.Add(1) == 1 {
				entered <- struct{}{}
			}
			select {
			case <-release:
			case <-time.After(treeTestWait):
			}
			return planted
		})
		cmd := exec.Command("ping", "-n", "60", "127.0.0.1")
		kill := startTree(t, cmd)
		var calls sync.WaitGroup
		t.Cleanup(func() {
			letGo()
			_ = kill()
			calls.Wait()
			_ = cmd.Wait()
		})
		call := func() <-chan error {
			got := make(chan error, 1)
			calls.Go(func() { got <- kill() })
			return got
		}

		first := call()
		select {
		case <-entered:
		case <-time.After(treeTestWait):
			t.Fatalf("the kill did not reach its hook within %s", treeTestWait)
		}
		second := call()
		select {
		case err := <-first:
			t.Fatalf("the first call returned %v while the kill was running", err)
		case err := <-second:
			t.Fatalf("a concurrent call returned %v while the kill was running", err)
		case <-time.After(200 * time.Millisecond):
		}
		letGo()
		for _, c := range []struct {
			name string
			got  <-chan error
		}{{"first", first}, {"concurrent", second}, {"later", call()}} {
			select {
			case err := <-c.got:
				if !errors.Is(err, planted) {
					t.Errorf("the %s call returned %v, want the planted error", c.name, err)
				}
			case <-time.After(treeTestWait):
				t.Fatalf("the %s call did not return within %s", c.name, treeTestWait)
			}
		}
		if n := ran.Load(); n != 1 {
			t.Errorf("the hook ran %d times, want once", n)
		}
	})

	t.Run("deadline", func(t *testing.T) {
		hookTreeKill(t, func() error { return planted })
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err := runTree(ctx, t.TempDir(), os.Environ(), io.Discard, "ping", "-n", "60", "127.0.0.1")
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, planted) {
			t.Errorf("runTree past its deadline = %v, want the deadline and the planted error", err)
		}
	})
}

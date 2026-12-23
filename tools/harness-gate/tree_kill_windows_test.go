//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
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
	// Only os.ErrNotExist says that a flag is absent.
	exists := func(flag string) (bool, error) {
		_, err := os.Stat(filepath.Join(flags, flag))
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	}
	var statErr error
	appears := func(flag string) bool {
		return waitUntil(func() bool {
			var ok bool
			ok, statErr = exists(flag)
			return ok || statErr != nil
		}) && statErr == nil
	}
	cmd := exec.Command(script)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "FLAGS="+flags)
	var hookErr error
	hookTreeKill(t, func() error {
		if hookErr = os.WriteFile(filepath.Join(flags, "go"), nil, 0o600); hookErr == nil && !appears("tried") {
			hookErr = fmt.Errorf("the script did not try to start a process within %s of the kill's listing (last stat: %v)", treeTestWait, statErr)
		}
		return nil
	})
	kill := startTree(t, cmd)
	if !appears("ready") {
		_ = kill()
		t.Fatalf("the script wrote no ready within %s (last stat: %v)", treeTestWait, statErr)
	}
	kerr := kill()
	removal = os.Remove(dir)
	if err := errors.Join(kerr, hookErr); err != nil {
		t.Fatalf("kill: %v", err)
	}
	if tried, err := exists("tried"); !tried || err != nil {
		t.Fatalf("tried exists = %v, %v after the kill, want it to exist", tried, err)
	}
	ran, err := exists("made")
	if err != nil {
		t.Fatalf("whether the process that the tree started ran is unknown: %v", err)
	}
	if ran {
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
			if !returns(func() { _ = kill(); calls.Wait() }) {
				t.Errorf("the calls of the kill did not return within %s", treeTestWait)
			}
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
		check := func(name string, got <-chan error) {
			t.Helper()
			select {
			case err := <-got:
				if !errors.Is(err, planted) {
					t.Errorf("the %s call returned %v, want the planted error", name, err)
				}
			case <-time.After(treeTestWait):
				t.Fatalf("the %s call did not return within %s", name, treeTestWait)
			}
		}
		check("first", first)
		check("concurrent", second)
		check("later", call()) // made once both others have returned
		if n := ran.Load(); n != 1 {
			t.Errorf("the hook ran %d times, want once", n)
		}
	})

	t.Run("deadline", func(t *testing.T) {
		hookTreeKill(t, func() error { return planted })
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		dir := t.TempDir()
		var err error
		if !returns(func() { err = runTree(ctx, dir, os.Environ(), io.Discard, "ping", "-n", "60", "127.0.0.1") }) {
			t.Fatalf("runTree did not return within %s", treeTestWait)
		}
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, planted) {
			t.Errorf("runTree past its deadline = %v, want the deadline and the planted error", err)
		}
	})
}

// TestHoldTreeKillNamesWhatOutlivesItsLimit: past its deadline the wait returns at
// once with an error naming a process of the job that still runs, whether it holds
// that process already or first sees it then.
func TestHoldTreeKillNamesWhatOutlivesItsLimit(t *testing.T) {
	for name, listed := range map[string]bool{"held": true, "first seen": false} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("ping", "-n", "60", "127.0.0.1")
			ownTree(cmd)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { reap(t, cmd) })
			j, err := newJobTree(cmd)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = j.close() })
			held := map[int]windows.Handle{}
			if listed {
				if _, err := j.hold(held, time.Time{}); err != nil || len(held) == 0 {
					t.Fatalf("hold = %v with %d processes held", err, len(held))
				}
			}
			err = j.awaitEnd(held, time.Now())
			if err == nil || !strings.Contains(err.Error(), strconv.Itoa(cmd.Process.Pid)) {
				t.Errorf("the wait past its deadline = %v, want an error naming %d", err, cmd.Process.Pid)
			}
		})
	}
}

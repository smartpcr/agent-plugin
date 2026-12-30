//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// TestHoldTreeOwnsAnImmediateGrandchild: a child that starts a grandchild as
// its first act and exits runs nothing before holdTree has put it in its job,
// and the grandchild dies with the job although its parent is gone.
func TestHoldTreeOwnsAnImmediateGrandchild(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	started, late := filepath.Join(dir, "started"), filepath.Join(dir, "late")
	script := filepath.Join(dir, "spawn.cmd")
	body := "@start /b \"\" cmd /c \"ping -n 4 127.0.0.1 >nul & echo alive>late\"\r\n@echo started>started\r\n"
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script)
	cmd.Dir = dir
	ownTree(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := os.Stat(started); err == nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal("the child ran before holdTree assigned it to the job")
	}
	kill, err := holdTree(cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child: %v", err)
	}
	if _, err := os.Stat(started); err != nil {
		t.Fatalf("the resumed child did not run: %v", err)
	}
	if err := kill(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Second)
	if _, err := os.Stat(late); err == nil {
		t.Fatal("the grandchild started before assignment outlived the job")
	}
}

// treeTestWait bounds every wait of the tests of holdTree's kill.
const treeTestWait = 30 * time.Second

// TestHoldTreeKillWaitsForTheTree: when the kill returns, every process of the
// tree has ended, so the directory they ran in can be removed at once.
func TestHoldTreeKillWaitsForTheTree(t *testing.T) {
	t.Parallel()
	const rounds = 20
	script := filepath.Join(t.TempDir(), "tree.cmd")
	body := "@start /b \"\" cmd /c \"ping -n 60 127.0.0.1 >nul & rem\"\r\n@ping -n 60 127.0.0.1 >nul\r\n"
	if err := os.WriteFile(script, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	ending, unremoved := 0, 0
	var last error
	for range rounds {
		running, rerr := killTreeRound(t, script)
		if running > 0 {
			ending++
		}
		if rerr != nil {
			unremoved++
			last = rerr
		}
	}
	if ending > 0 || unremoved > 0 {
		t.Errorf("of %d rounds, %d had a process of the tree still ending when the kill returned and %d could not remove its working directory (last: %v)", rounds, ending, unremoved, last)
	}
}

// killTreeRound runs script's tree of four processes in a fresh directory, kills
// it, and returns how many of the four had not ended when the kill returned and
// the error of removing the directory right after it.
func killTreeRound(t *testing.T, script string) (running int, removal error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "work")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script)
	cmd.Dir = dir
	kill := startTree(t, cmd)
	tree, err := openTree(uint32(cmd.Process.Pid), map[string]int{"cmd.exe": 2, "ping.exe": 2})
	defer func() {
		for _, h := range tree {
			// What a failed round left must end before the test removes its directory.
			_, _ = windows.WaitForSingleObject(h, uint32(treeTestWait.Milliseconds()))
			_ = windows.CloseHandle(h)
		}
	}()
	if err != nil {
		_ = kill()
		t.Fatal(err)
	}

	kerr := kill()
	for _, h := range tree {
		if ev, err := windows.WaitForSingleObject(h, 0); err != nil || ev != windows.WAIT_OBJECT_0 {
			running++
		}
	}
	removal = os.Remove(dir)
	if kerr != nil {
		t.Fatalf("kill: %v", kerr)
	}
	return running, removal
}

// startTree starts cmd in the job of holdTree and returns the job's kill. The
// test's clean-up reaps the child, also when a later step fails.
func startTree(t *testing.T, cmd *exec.Cmd) (kill func() error) {
	t.Helper()
	ownTree(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reap(t, cmd) })
	kill, err := holdTree(cmd)
	if err != nil {
		t.Fatal(err)
	}
	return kill
}

// returns runs f and reports whether it returned within treeTestWait.
func returns(f func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
		return true
	case <-time.After(treeTestWait):
		return false
	}
}

// reap ends the child of cmd, if the kill of its tree did not, and waits for it.
func reap(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	_ = cmd.Process.Kill()
	if !returns(func() { _ = cmd.Wait() }) {
		t.Errorf("the child %d did not end within %s", cmd.Process.Pid, treeTestWait)
	}
}

// waitUntil polls cond until it holds, and reports whether it did within
// treeTestWait.
func waitUntil(cond func() bool) bool {
	limit := time.After(treeTestWait)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-tick.C:
		case <-limit:
			return false
		}
	}
	return true
}

// openTree waits until the tree under the process root holds exactly the named
// programs, want giving how many of each, and opens each for waiting. The caller
// closes the handles, also those returned with an error.
func openTree(root uint32, want map[string]int) (tree []windows.Handle, err error) {
	total := 0
	for _, n := range want {
		total += n
	}
	var seen string
	ok := waitUntil(func() bool {
		var found map[string]int
		if tree, found, err = openDescendants(root, want); err != nil {
			return true
		}
		seen = fmt.Sprint(found)
		if len(tree) == total && reflect.DeepEqual(found, want) {
			return true
		}
		for _, h := range tree {
			_ = windows.CloseHandle(h)
		}
		tree = nil
		return false
	})
	if !ok {
		return nil, fmt.Errorf("the tree did not start within %s: it runs %s, want %v", treeTestWait, seen, want)
	}
	return tree, err
}

// openDescendants opens root and every process under it whose program is named
// in want, and counts them by program. The console host that Windows may add is
// not named, so it is not counted.
func openDescendants(root uint32, want map[string]int) (tree []windows.Handle, found map[string]int, err error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("CreateToolhelp32Snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)
	names, children := map[uint32]string{}, map[uint32][]uint32{}
	var e windows.ProcessEntry32
	e.Size = uint32(reflect.TypeOf(e).Size())
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		names[e.ProcessID] = strings.ToLower(windows.UTF16ToString(e.ExeFile[:]))
		children[e.ParentProcessID] = append(children[e.ParentProcessID], e.ProcessID)
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, nil, fmt.Errorf("Process32Next: %w", err)
	}
	found = map[string]int{}
	var walk func(pid uint32, since int64)
	walk = func(pid uint32, since int64) {
		h, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
		if err != nil {
			return
		}
		var made, exited, kernel, user windows.Filetime
		// A process older than its parent only names a dead process whose pid the
		// parent now has.
		if err := windows.GetProcessTimes(h, &made, &exited, &kernel, &user); err != nil || made.Nanoseconds() < since {
			_ = windows.CloseHandle(h)
			return
		}
		if want[names[pid]] > 0 {
			tree = append(tree, h)
			found[names[pid]]++
		} else {
			_ = windows.CloseHandle(h)
		}
		for _, child := range children[pid] {
			if child != pid {
				walk(child, made.Nanoseconds())
			}
		}
	}
	walk(root, 0)
	return tree, found, nil
}

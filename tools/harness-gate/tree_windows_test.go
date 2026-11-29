//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestHoldTreeOwnsAnImmediateGrandchild: a child that starts a grandchild as
// its first act and exits runs nothing before holdTree has put it in its job,
// and the grandchild dies with the job although its parent is gone.
func TestHoldTreeOwnsAnImmediateGrandchild(t *testing.T) {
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

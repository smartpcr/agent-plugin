//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"sync"
	"syscall"
)

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = kernel32.NewProc("TerminateJobObject")
)

// ownTree needs nothing before Start on Windows: holdTree puts the child in a
// job object.
func ownTree(*exec.Cmd) {}

// holdTree puts the started cmd's child in a new job object, which every
// process it starts joins, and returns the kill of the whole job; the first
// call also closes the job. A child that starts a process before it is assigned
// (microseconds after Start) would leave that one outside the job.
func holdTree(cmd *exec.Cmd) (kill func() error, err error) {
	job, _, cerr := procCreateJobObjectW.Call(0, 0)
	if job == 0 {
		return nil, fmt.Errorf("CreateJobObject: %w", cerr)
	}
	const access = 0x0001 | 0x0100 // PROCESS_TERMINATE | PROCESS_SET_QUOTA
	p, err := syscall.OpenProcess(access, false, uint32(cmd.Process.Pid))
	if err != nil {
		syscall.CloseHandle(syscall.Handle(job))
		return nil, fmt.Errorf("OpenProcess: %w", err)
	}
	defer syscall.CloseHandle(p)
	if ok, _, aerr := procAssignProcessToJobObject.Call(job, uintptr(p)); ok == 0 {
		syscall.CloseHandle(syscall.Handle(job))
		return nil, fmt.Errorf("AssignProcessToJobObject: %w", aerr)
	}
	var once sync.Once
	return func() (err error) {
		once.Do(func() {
			if ok, _, terr := procTerminateJobObject.Call(job, 1); ok == 0 {
				err = fmt.Errorf("TerminateJobObject: %w", terr)
			}
			syscall.CloseHandle(syscall.Handle(job))
		})
		return err
	}, nil
}

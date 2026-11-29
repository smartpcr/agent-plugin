//go:build windows

package main

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"syscall"
	//lint:ignore typeassert Thread32First and Thread32Next take a THREADENTRY32 pointer, passed as unsafe.Pointer
	"unsafe"
)

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = kernel32.NewProc("TerminateJobObject")
	procThread32First            = kernel32.NewProc("Thread32First")
	procThread32Next             = kernel32.NewProc("Thread32Next")
	procOpenThread               = kernel32.NewProc("OpenThread")
	procResumeThread             = kernel32.NewProc("ResumeThread")
)

const (
	createSuspended     = 0x00000004
	th32csSnapThread    = 0x00000004
	threadSuspendResume = 0x0002
)

// threadEntry32 is THREADENTRY32.
type threadEntry32 struct {
	Size, Usage, ThreadID, OwnerProcessID uint32
	BasePri, DeltaPri                     int32
	Flags                                 uint32
}

// ownTree creates cmd's child suspended, so it runs no code, and starts no
// process, before holdTree has put it in its job.
func ownTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createSuspended}
}

// holdTree puts the started, still suspended child of cmd in a new job object,
// which every process it starts joins, then resumes it, and returns the kill of
// the whole job; the first call also closes the job.
func holdTree(cmd *exec.Cmd) (kill func() error, err error) {
	job, _, cerr := procCreateJobObjectW.Call(0, 0)
	if job == 0 {
		return nil, fmt.Errorf("CreateJobObject: %w", cerr)
	}
	var once sync.Once
	kill = func() (err error) {
		once.Do(func() {
			if ok, _, terr := procTerminateJobObject.Call(job, 1); ok == 0 {
				err = fmt.Errorf("TerminateJobObject: %w", terr)
			}
			syscall.CloseHandle(syscall.Handle(job))
		})
		return err
	}
	const access = 0x0001 | 0x0100 // PROCESS_TERMINATE | PROCESS_SET_QUOTA
	p, err := syscall.OpenProcess(access, false, uint32(cmd.Process.Pid))
	if err != nil {
		return nil, errors.Join(fmt.Errorf("OpenProcess: %w", err), kill())
	}
	defer syscall.CloseHandle(p)
	if ok, _, aerr := procAssignProcessToJobObject.Call(job, uintptr(p)); ok == 0 {
		return nil, errors.Join(fmt.Errorf("AssignProcessToJobObject: %w", aerr), kill())
	}
	if err := resumeThreads(uint32(cmd.Process.Pid)); err != nil {
		return nil, errors.Join(err, kill())
	}
	return kill, nil
}

// resumeThreads resumes every thread of the suspended process pid.
func resumeThreads(pid uint32) error {
	snap, err := syscall.CreateToolhelp32Snapshot(th32csSnapThread, 0)
	if err != nil {
		return fmt.Errorf("CreateToolhelp32Snapshot: %w", err)
	}
	defer syscall.CloseHandle(snap)
	te := threadEntry32{Size: uint32(unsafe.Sizeof(threadEntry32{}))}
	resumed := 0
	ok, _, nerr := procThread32First.Call(uintptr(snap), uintptr(unsafe.Pointer(&te)))
	for ; ok != 0; ok, _, nerr = procThread32Next.Call(uintptr(snap), uintptr(unsafe.Pointer(&te))) {
		if te.OwnerProcessID != pid {
			continue
		}
		th, _, oerr := procOpenThread.Call(threadSuspendResume, 0, uintptr(te.ThreadID))
		if th == 0 {
			return fmt.Errorf("OpenThread: %w", oerr)
		}
		r, _, rerr := procResumeThread.Call(th)
		syscall.CloseHandle(syscall.Handle(th))
		if int32(r) == -1 {
			return fmt.Errorf("ResumeThread: %w", rerr)
		}
		resumed++
	}
	if !errors.Is(nerr, syscall.ERROR_NO_MORE_FILES) {
		return fmt.Errorf("Thread32Next: %w", nerr)
	}
	if resumed == 0 {
		return errors.New("no thread of the suspended child was found")
	}
	return nil
}

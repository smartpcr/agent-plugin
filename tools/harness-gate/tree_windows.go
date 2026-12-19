//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"syscall"

	"golang.org/x/sys/windows"

	//lint:ignore typeassert Thread32First and Thread32Next take a THREADENTRY32 pointer, and the job queries their structures, passed as unsafe.Pointer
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
// the whole job; the first call also closes the job. The job is kill-on-close, so
// the tree also dies if this process dies before calling the kill.
func holdTree(cmd *exec.Cmd) (kill func() error, err error) {
	j, err := newJobTree(cmd)
	if err != nil {
		return nil, err
	}
	var once sync.Once
	return func() (err error) {
		once.Do(func() { err = errors.Join(j.kill(), j.close()) })
		return err
	}, nil
}

// holdLaneTree is holdTree for lanerun, which also asks which processes of the
// job are still alive before it closes it (P-44 (2) (c)).
func holdLaneTree(cmd *exec.Cmd) (laneTree, error) {
	return newJobTree(cmd)
}

// jobTree is a kill-on-close job object holding a child and every process it
// starts.
type jobTree struct {
	job  windows.Handle
	once sync.Once
}

// newJobTree creates a kill-on-close job, assigns the started, still suspended
// child of cmd to it and resumes the child.
func newJobTree(cmd *exec.Cmd) (*jobTree, error) {
	job, _, cerr := procCreateJobObjectW.Call(0, 0)
	if job == 0 {
		return nil, fmt.Errorf("CreateJobObject: %w", cerr)
	}
	j := &jobTree{job: windows.Handle(job)}
	fail := func(err error) (*jobTree, error) {
		return nil, errors.Join(err, j.kill(), j.close())
	}
	limit := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limit.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(j.job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limit)), uint32(unsafe.Sizeof(limit))); err != nil {
		return fail(fmt.Errorf("SetInformationJobObject: %w", err))
	}
	const access = 0x0001 | 0x0100 // PROCESS_TERMINATE | PROCESS_SET_QUOTA
	p, err := syscall.OpenProcess(access, false, uint32(cmd.Process.Pid))
	if err != nil {
		return fail(fmt.Errorf("OpenProcess: %w", err))
	}
	defer syscall.CloseHandle(p)
	if ok, _, aerr := procAssignProcessToJobObject.Call(uintptr(j.job), uintptr(p)); ok == 0 {
		return fail(fmt.Errorf("AssignProcessToJobObject: %w", aerr))
	}
	if err := resumeThreads(uint32(cmd.Process.Pid)); err != nil {
		return fail(err)
	}
	return j, nil
}

// kill terminates every process of the job.
func (j *jobTree) kill() error {
	if ok, _, terr := procTerminateJobObject.Call(uintptr(j.job), 1); ok == 0 {
		return fmt.Errorf("TerminateJobObject: %w", terr)
	}
	return nil
}

// alive lists the processes still in the job.
func (j *jobTree) alive() ([]int, error) {
	var list struct {
		Assigned, InList uint32
		IDs              [512]uintptr
	}
	err := windows.QueryInformationJobObject(j.job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil)
	if err != nil && !errors.Is(err, windows.ERROR_MORE_DATA) {
		return nil, fmt.Errorf("QueryInformationJobObject: %w", err)
	}
	pids := make([]int, 0, list.InList)
	for _, id := range list.IDs[:min(int(list.InList), len(list.IDs))] {
		pids = append(pids, int(id))
	}
	return pids, nil
}

// close closes the job, which kills whatever is left in it; later calls do
// nothing.
func (j *jobTree) close() (err error) {
	j.once.Do(func() { err = windows.CloseHandle(j.job) })
	return err
}

// processAlive reports whether a process with pid exists and has not exited.
func processAlive(pid int) bool {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	const stillActive = 259
	return code == stillActive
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

// superviseLane is lanerun without --lock, the Linux supervisor of P-44 (2) (e);
// on Windows it is a set-up error, since the Windows side always takes the lock.
func superviseLane(_ context.Context, l *laneLog, _ laneSupervisor, _ []string, _, _ io.Writer) int {
	l.printf("lanerun: set-up error: supervisor: lanerun without --lock runs only inside a Linux distribution")
	return laneExitSetup
}

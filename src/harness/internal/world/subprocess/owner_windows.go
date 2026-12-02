//go:build windows

package subprocess

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	//lint:ignore typeassert SetInformationJobObject and QueryInformationJobObject take the job information struct as unsafe.Pointer and unsafe.Sizeof, and THREADENTRY32.Size needs unsafe.Sizeof
	"unsafe"

	"golang.org/x/sys/windows"
)

func choose() Owner { return Owner{Kind: JobObject, Exact: true} }

// jobOwner is a Job Object with kill-on-close whose only handle the host holds.
// The child is created inside the job (createInJob), or, where Windows does not
// take a job at creation, created suspended, assigned to the job, then resumed;
// either way it cannot start a grandchild outside the job. When the host dies the
// handle closes and the job ends the tree.
type jobOwner struct {
	job     windows.Handle
	streams *childStreams // the copies of a child createInJob made
	// console is the pseudoconsole of a terminal program (Spec.Terminal); zero for
	// a pipe child.
	console windows.Handle
	limits  LimitsReport
}

// newOwner makes the job with kill-on-close and, before any child is in it, the
// Limits: the job's committed-memory limit and its active-process limit.
func newOwner(l Limits) (treeOwner, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	var applied []string
	if l.MemoryBytes > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_JOB_MEMORY
		info.JobMemoryLimit = uintptr(l.MemoryBytes)
		applied = append(applied, fmt.Sprintf("job memory=%d", l.MemoryBytes))
	}
	if l.Processes > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
		info.BasicLimitInformation.ActiveProcessLimit = uint32(l.Processes)
		applied = append(applied, fmt.Sprintf("active processes=%d", l.Processes))
	}
	if r, _, err := procSetInformationJobObject.Call(uintptr(job), windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info)); r == 0 {
		windows.CloseHandle(job)
		return nil, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	return &jobOwner{job: job, limits: limitsOf(l, applied, nil)}, nil
}

func (o *jobOwner) report() Owner { return TreeOwner() }

// start creates the child inside the job in one CreateProcess call
// (createInJob). Where this Windows does not take the job list, nothing has
// started, and the child is built again and created suspended, assigned to the
// job, then resumed (startSuspended).
func (o *jobOwner) start(build func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := build()
	streams, err := createInJob(cmd, o.job, o.console)
	if err == nil {
		o.streams = streams
		return cmd, nil
	}
	if !errors.Is(err, errNoJobList) {
		return nil, err
	}
	if o.console != 0 {
		// os/exec cannot attach a pseudoconsole, so a terminal has no fallback.
		return nil, fmt.Errorf("a terminal program needs the job list at creation: %w", err)
	}
	return o.startSuspended(build)
}

// drain waits for the stream copies of a child createInJob made; the fallback's
// copies are exec.Cmd's own and Wait has drained them.
func (o *jobOwner) drain() error {
	if o.streams == nil {
		return nil
	}
	return o.streams.drain()
}

// startSuspended is the fallback: create suspended with os/exec, assign to the
// job, resume. A host killed between the creation and the assignment leaves the
// suspended child outside the job; createInJob has no such moment.
func (o *jobOwner) startSuspended(build func() *exec.Cmd) (*exec.Cmd, error) {
	cmd := build()
	// The flags are added to what build set (a checked batch run's command line).
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// A pipe child gets no window (Windows rule 6).
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pid := uint32(cmd.Process.Pid)
	if afterCreate != nil {
		afterCreate(int(pid))
	}
	if err := o.adopt(pid); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	return cmd, nil
}

// adopt assigns the suspended process to the job and resumes its threads.
func (o *jobOwner) adopt(pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return fmt.Errorf("OpenProcess: %w", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(o.job, h); err != nil {
		return fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	return resumeThreads(pid)
}

func resumeThreads(pid uint32) error {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("CreateToolhelp32Snapshot: %w", err)
	}
	defer windows.CloseHandle(snap)
	var te windows.ThreadEntry32
	te.Size = uint32(unsafe.Sizeof(te))
	resumed := 0
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID != pid {
			continue
		}
		th, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, te.ThreadID)
		if err != nil {
			return fmt.Errorf("OpenThread: %w", err)
		}
		_, rerr := windows.ResumeThread(th)
		windows.CloseHandle(th)
		if rerr != nil {
			return fmt.Errorf("ResumeThread: %w", rerr)
		}
		resumed++
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return fmt.Errorf("Thread32Next: %w", err)
	}
	if resumed == 0 {
		return errors.New("no thread of the suspended child was found")
	}
	return nil
}

// polite does nothing: a pipe child has no polite stop on Windows; StopTree waits
// the grace period for it to finish on its own.
func (o *jobOwner) polite() error { return nil }

func (o *jobOwner) kill() error { return windows.TerminateJobObject(o.job, 1) }

// basicAccounting is JOBOBJECT_BASIC_ACCOUNTING_INFORMATION.
type basicAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

func (o *jobOwner) active() (uint32, error) {
	var info basicAccounting
	if r, _, err := procQueryInformationJobObject.Call(uintptr(o.job), windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info), 0); r == 0 {
		return 0, fmt.Errorf("QueryInformationJobObject: %w", err)
	}
	return info.ActiveProcesses, nil
}

func (o *jobOwner) empty() (bool, error) {
	n, err := o.active()
	return err == nil && n == 0, err
}

func (o *jobOwner) describe() string {
	n, err := o.active()
	if err != nil {
		return "job state unknown: " + err.Error()
	}
	return fmt.Sprintf("%d processes left in the job", n)
}

func (o *jobOwner) limitsReport() LimitsReport { return o.limits }

// The job-object calls go through LazyProc.Call, whose //go:uintptrescapes moves
// the information buffer to the heap for the call. x/sys's wrappers of
// SetInformationJobObject and QueryInformationJobObject take a plain uintptr, so
// a goroutine stack that grows between the conversion and the system call leaves
// the kernel reading or writing the old stack: an accounting read then sees zero
// active processes, the job is taken for empty and closed with its tree inside
// (kill-on-close ends a detached grandchild, DH-T-NODEPROC-6 under -race), and a
// job may be set without kill-on-close or its Limits.
var (
	kernel32                      = windows.NewLazySystemDLL("kernel32.dll")
	procIsProcessInJob            = kernel32.NewProc("IsProcessInJob")
	procQueryInformationJobObject = kernel32.NewProc("QueryInformationJobObject")
	procSetInformationJobObject   = kernel32.NewProc("SetInformationJobObject")
)

// member is exact: IsProcessInJob on the tree's job.
func (o *jobOwner) member(pid int) bool {
	if o.job == 0 || pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var in int32
	if r, _, _ := procIsProcessInJob.Call(uintptr(h), uintptr(o.job), uintptr(unsafe.Pointer(&in))); r == 0 {
		return false
	}
	return in != 0
}

func (o *jobOwner) release() {
	if o.job != 0 {
		windows.CloseHandle(o.job)
		o.job = 0
	}
}

// windowsLineLength is the length, in UTF-16 units, of the command line
// CreateProcess receives for argv, quoted by syscall.EscapeArg.
func windowsLineLength(argv []string) int {
	n := 0
	for i, a := range argv {
		if i > 0 {
			n++
		}
		n += len(windows.StringToUTF16(syscall.EscapeArg(a))) - 1
	}
	return n
}

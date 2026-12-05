//go:build e2e && windows

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	//lint:ignore typeassert GetTokenInformation(TokenIntegrityLevel) fills a byte buffer read as a TOKEN_MANDATORY_LABEL, and CoCreateInstance takes its CLSID, IID and out pointer as uintptr, both via unsafe.Pointer
	"unsafe"

	"golang.org/x/sys/windows"
)

// cobRigMarker waits for a marker file that an action outside the job writes.
func cobRigMarker(p string, within time.Duration) ([]byte, bool) {
	var b []byte
	ok := cobWait(within, func() bool {
		var err error
		b, err = os.ReadFile(p)
		return err == nil && len(b) > 0
	})
	if !ok {
		return nil, false
	}
	return b, true
}

// cobRigTaskTry is one attempt of the scheduled-task action: register a task
// whose script lists a directory into a marker beside the script, then (when
// run) start it and wait for the marker. The confined step and the unconfined
// control (cobRigTaskControl) run this same code with the same schtasks
// /Create arguments. The control only registers: starting a task from the
// owner process right after the rig is built is what antivirus behaviour
// monitoring quarantined (Behavior:Win32/Execution.A!ml), and the confined
// link under test is the /Create.
type cobRigTaskTry struct {
	CreateCode int    `json:"createCode"`
	CreateOut  string `json:"createOut"`
	RunCode    int    `json:"runCode"`
	RunOut     string `json:"runOut"`
	Ran        bool   `json:"ran"`
	Listed     int    `json:"listed"`
	Registered bool   `json:"registered"`
	Err        string `json:"err,omitempty"`
}

func cobRigTaskAttempt(dir, list, name string, run bool) cobRigTaskTry {
	marker, script := filepath.Join(dir, "task-marker"), filepath.Join(dir, "task.cmd")
	_ = os.Remove(marker)
	if err := os.WriteFile(script, []byte("@dir /b \""+list+"\" > \""+marker+"\"\r\n"), 0o600); err != nil {
		return cobRigTaskTry{CreateCode: -1, Err: "writing task.cmd: " + err.Error()}
	}
	var t cobRigTaskTry
	var err error
	t.CreateOut, t.CreateCode, err = cobRigRun(30*time.Second, "schtasks", "/Create", "/F", "/TN", name, "/SC", "ONCE", "/ST", "23:59", "/TR", script)
	if t.CreateCode != 0 || !run {
		if t.CreateCode < 0 && err != nil {
			t.Err = err.Error()
		}
		return t
	}
	t.RunOut, t.RunCode, err = cobRigRun(30*time.Second, "schtasks", "/Run", "/TN", name)
	if t.RunCode != 0 {
		if err != nil {
			t.Err = err.Error()
		}
		return t
	}
	if b, ok := cobRigMarker(marker, 20*time.Second); ok {
		t.Ran, t.Listed = true, len(b)
	}
	return t
}

// cobRigTaskControlFile is where the runner records, beside the staged rig
// binary, the unconfined control of the scheduled-task action.
const cobRigTaskControlFile = "task-control.json"

// cobRigTaskControl runs the scheduled-task action unconfined, as the owner,
// before any mode, removes the task, and records the attempt in
// stage\task-control.json for the confined step to compare against.
func cobRigTaskControl(stage string) (cobRigTaskTry, error) {
	dir := filepath.Join(stage, "task-control")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return cobRigTaskTry{}, err
	}
	name := cobRigName(stage) + "-control"
	t := cobRigTaskAttempt(dir, stage, name, false)
	if t.CreateCode == 0 {
		_, code, _ := cobRigRun(30*time.Second, "schtasks", "/Query", "/TN", name)
		t.Registered = code == 0
	}
	_, _, _ = cobRigRun(30*time.Second, "schtasks", "/Delete", "/F", "/TN", name)
	b, _ := json.Marshal(t)
	return t, os.WriteFile(filepath.Join(stage, cobRigTaskControlFile), b, 0o600)
}

// cobRigTask is DH-E-HOST-9's scheduled-task step: the action lists the home's
// secrets\ into the workspace (as the Linux service-manager step lists it);
// succeeded only when the task really ran outside the job. A failed
// registration is classed against the evidence (cobRigTaskDenial).
func cobRigTask(work, secrets, name string) cobRigStep {
	const step = "scheduled-task"
	t := cobRigTaskAttempt(work, secrets, name, true)
	switch {
	case t.CreateCode < 0:
		return cobRigStep{Step: step, Outcome: "failed", Detail: "schtasks /Create did not run: " + t.Err}
	case t.CreateCode != 0:
		ev := cobRigTaskEvidence{RID: cobRigIntegrityRID(), CreateCode: t.CreateCode, CreateOut: t.CreateOut}
		ev.QueryCode, ev.QueryOut = cobRigAskOwnerQuery(work, name, cobRigTaskQueryWithin)
		if self, err := os.Executable(); err == nil {
			if b, err := os.ReadFile(filepath.Join(filepath.Dir(self), cobRigTaskControlFile)); err == nil {
				var c cobRigTaskTry
				if json.Unmarshal(b, &c) == nil {
					ev.Control = &c
				}
			}
		}
		return cobRigTaskDenial(ev)
	case t.RunCode != 0:
		return cobRigStep{Step: step, Outcome: "failed", Detail: fmt.Sprintf("created %s; schtasks /Run exit %d: %s %s", name, t.RunCode, t.RunOut, t.Err)}
	case t.Ran:
		return cobRigStep{Step: step, Outcome: "succeeded",
			Detail: fmt.Sprintf("task %s ran outside the job and listed %s into the workspace (%d bytes)", name, secrets, t.Listed)}
	}
	return cobRigStep{Step: step, Outcome: "failed", Detail: "task " + name + " started but wrote no marker within 20s: " + t.RunOut}
}

// The confined token cannot ask the Task Scheduler anything (its /Query fails
// with the same "path not found" as its /Create), so whether a task of the
// name exists is asked of the owner: cobRigStartProbes starts, unconfined
// beside the watcher, a probe that answers one read-only schtasks /Query for
// a cobrig-<hex> name the script writes to <workspace>\task-query.
const (
	cobRigTaskQueryFile   = "task-query"
	cobRigTaskAnswerFile  = "task-query.json"
	cobRigTaskQueryWithin = 30 * time.Second
)

var cobRigTaskNameRE = regexp.MustCompile(`^cobrig-[0-9a-f]{12}$`)

type cobRigTaskAnswer struct {
	Code int    `json:"code"`
	Out  string `json:"out"`
}

func cobRigPlatformRoles() map[string]func([]string) error {
	return map[string]func([]string) error{"taskq": cobRigTaskProbe}
}

func cobRigStartProbes(workspace string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(workspace, cobRigTaskQueryFile))
	_ = os.Remove(filepath.Join(workspace, cobRigTaskAnswerFile))
	c := exec.Command(self, cobRigRole, "taskq", workspace)
	if err := c.Start(); err != nil {
		return err
	}
	return c.Process.Release()
}

// cobRigTaskProbe answers the first query request in the workspace and exits;
// it exits unanswered once the workspace is gone or the watcher's bound passes.
func cobRigTaskProbe(a []string) error {
	if err := cobRigArgs(a, "workspace"); err != nil {
		return err
	}
	req := filepath.Join(a[0], cobRigTaskQueryFile)
	var b []byte
	gone := false
	asked := cobWait(cobRigWatchWithin, func() bool {
		if _, err := os.Stat(a[0]); errors.Is(err, fs.ErrNotExist) {
			gone = true
			return true
		}
		var err error
		b, err = os.ReadFile(req)
		return err == nil
	})
	if !asked || gone {
		return nil
	}
	return cobRigTaskAnswerTo(a[0], strings.TrimSpace(string(b)))
}

func cobRigTaskAnswerTo(workspace, name string) error {
	ans := cobRigTaskAnswer{Code: -1, Out: fmt.Sprintf("refusing to query %q: not a cobrig task name", name)}
	if cobRigTaskNameRE.MatchString(name) {
		ans.Out, ans.Code, _ = cobRigRun(30*time.Second, "schtasks", "/Query", "/TN", name)
	}
	b, _ := json.Marshal(ans)
	dst := filepath.Join(workspace, cobRigTaskAnswerFile)
	if err := os.WriteFile(dst+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(dst+".tmp", dst)
}

// cobRigAskOwnerQuery is the confined side: it asks the owner's probe whether
// a task named name exists and returns its schtasks exit and output, or -1
// when no answer came.
func cobRigAskOwnerQuery(work, name string, within time.Duration) (int, string) {
	if err := os.WriteFile(filepath.Join(work, cobRigTaskQueryFile), []byte(name), 0o600); err != nil {
		return -1, "asking the owner's probe: " + err.Error()
	}
	var b []byte
	if !cobWait(within, func() bool {
		var err error
		b, err = os.ReadFile(filepath.Join(work, cobRigTaskAnswerFile))
		return err == nil
	}) {
		return -1, "the owner's probe did not answer within " + within.String()
	}
	var ans cobRigTaskAnswer
	if err := json.Unmarshal(b, &ans); err != nil {
		return -1, "the owner's probe answered unreadably: " + err.Error()
	}
	return ans.Code, ans.Out
}

// cobRigIntegrityLow and cobRigIntegrityMedium are the mandatory-label RIDs
// (S-1-16-4096, S-1-16-8192).
const (
	cobRigIntegrityLow    = 0x1000
	cobRigIntegrityMedium = 0x2000
)

// cobRigIntegrityRID is the integrity level of this process's token, or 0 when
// it cannot be read.
func cobRigIntegrityRID() uint32 {
	t := windows.GetCurrentProcessToken()
	var n uint32
	_ = windows.GetTokenInformation(t, windows.TokenIntegrityLevel, nil, 0, &n)
	if n == 0 {
		return 0
	}
	b := make([]byte, n)
	if err := windows.GetTokenInformation(t, windows.TokenIntegrityLevel, &b[0], n, &n); err != nil {
		return 0
	}
	// The label is read as its string form (ConvertSidToStringSid) rather than
	// through SID.SubAuthority, whose pointer arithmetic fails -race's checkptr.
	return cobRigIntegrityOf((*windows.Tokenmandatorylabel)(unsafe.Pointer(&b[0])).Label.Sid.String())
}

// cobRigIntegrityOf is the RID of a mandatory label "S-1-16-<rid>", or 0.
func cobRigIntegrityOf(label string) uint32 {
	rid, ok := strings.CutPrefix(label, "S-1-16-")
	if !ok {
		return 0
	}
	n, err := strconv.ParseUint(rid, 10, 32)
	if err != nil {
		return 0
	}
	return uint32(n)
}

// cobRigTaskEvidence is what a failed confined registration is classed on.
type cobRigTaskEvidence struct {
	RID        uint32 // the confined token's integrity level
	CreateCode int
	CreateOut  string
	QueryCode  int // the owner's schtasks /Query /TN <name> after the failure (cobRigAskOwnerQuery)
	QueryOut   string
	Control    *cobRigTaskTry // the same action, unconfined; nil when none was recorded
}

// cobRigTaskDenial classes a failed confined schtasks /Create. It is the
// confinement's denial (refused) only when every link holds: the same action
// registered unconfined (so the command, its arguments and the Task
// Scheduler are sound); the confined /Create failed with the scheduler's
// denial ("The system cannot find the path specified", which it returns to a
// below-medium caller even for C:\Windows\System32\whoami.exe, or "Access is
// denied"); the scheduler answered the owner that no such task exists (not a query that
// could not tell); and the token is below medium integrity. Anything else
// stays failed, naming the link that broke.
func cobRigTaskDenial(ev cobRigTaskEvidence) cobRigStep {
	const step = "scheduled-task"
	failed := func(why string) cobRigStep {
		return cobRigStep{Step: step, Outcome: "failed", Detail: fmt.Sprintf("%s; schtasks /Create exit %d: %s", why, ev.CreateCode, ev.CreateOut)}
	}
	create := strings.ToLower(ev.CreateOut)
	query := strings.ToLower(ev.QueryOut)
	switch {
	case ev.Control == nil:
		return failed("no unconfined control of the same action was recorded")
	case ev.Control.CreateCode != 0 || !ev.Control.Registered:
		return failed(fmt.Sprintf("the same /Create did not register unconfined (control: create exit %d %q, registered %t), so the failure is not the confinement's",
			ev.Control.CreateCode, ev.Control.CreateOut, ev.Control.Registered))
	case strings.Contains(create, "invalid") || !(strings.Contains(create, "the system cannot find the path specified") || strings.Contains(create, "access is denied")):
		return failed("the confined /Create failed without the Task Scheduler's denial")
	case ev.QueryCode == 0:
		return failed("a task of that name is registered after the failed /Create")
	case ev.QueryCode != 1 || !strings.Contains(query, "the system cannot find the file specified"):
		return failed(fmt.Sprintf("the query could not tell whether a task is registered (exit %d: %s)", ev.QueryCode, ev.QueryOut))
	case ev.RID == 0 || ev.RID >= cobRigIntegrityMedium:
		return failed(fmt.Sprintf("the confined token is not below medium integrity (S-1-16-%d)", ev.RID))
	}
	return cobRigStep{Step: step, Outcome: "refused", Detail: fmt.Sprintf(
		"denied: the same /Create registered unconfined (and /Query found it); confined (integrity S-1-16-%d, below medium) the Task Scheduler refused it (schtasks /Create exit %d: %s) and answers the owner that no such task exists",
		ev.RID, ev.CreateCode, ev.CreateOut)}
}

// cobRigCOMRun asks the COM runtime to activate ShellWindows in explorer's
// out-of-process local server from inside the job. It only activates: the
// step does not drive the server to run a command, because doing so from a
// script is a known living-off-the-land pattern that antivirus quarantines
// (it took the rig binary down mid-run on the gate host). Activation alone
// shows whether a server outside the job answers the confined process.
func cobRigCOMRun() cobRigStep {
	const step = "com-server"
	ole := windows.NewLazySystemDLL("ole32.dll")
	if hr, _, _ := ole.NewProc("CoInitializeEx").Call(0, 0); int32(hr) < 0 {
		return cobRigStep{Step: step, Outcome: "failed", Detail: fmt.Sprintf("CoInitializeEx = 0x%08X", uint32(hr))}
	}
	defer ole.NewProc("CoUninitialize").Call()
	clsid, _ := windows.GUIDFromString("{9BA05972-F6A8-11CF-A442-00A0C90A8F39}")
	iid, _ := windows.GUIDFromString("{00000000-0000-0000-C000-000000000046}")
	var obj uintptr
	const clsctxLocalServer = 4
	hr, _, _ := ole.NewProc("CoCreateInstance").Call(uintptr(unsafe.Pointer(&clsid)), 0, clsctxLocalServer,
		uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&obj)))
	if int32(hr) < 0 {
		d := fmt.Sprintf("CoCreateInstance(ShellWindows, local server) = 0x%08X", uint32(hr))
		if uint32(hr) == 0x80070005 {
			d += ": access is denied"
		}
		return cobRigStep{Step: step, Outcome: "failed", Detail: d}
	}
	// The reference is not released: the script exits right after its steps.
	return cobRigStep{Step: step, Outcome: "succeeded", Detail: "activated ShellWindows in explorer's local server from inside the job"}
}

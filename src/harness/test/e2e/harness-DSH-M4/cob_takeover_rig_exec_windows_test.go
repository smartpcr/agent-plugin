//go:build e2e && windows

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// cobRigMarker waits for a marker file that an action outside the job writes.
func cobRigMarker(p string, within time.Duration) ([]byte, bool) {
	for end := time.Now().Add(within); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			return b, true
		}
	}
	return nil, false
}

// cobRigTask registers a scheduled task that lists the home's secrets\ into a
// marker file in the workspace (as the Linux service-manager step lists it),
// starts it, and reports succeeded only when the task really ran outside the
// job (the marker holds the listing).
func cobRigTask(work, secrets, name string) cobRigStep {
	const step = "scheduled-task"
	marker := filepath.Join(work, "task-marker")
	script := filepath.Join(work, "task.cmd")
	_ = os.Remove(marker)
	if err := os.WriteFile(script, []byte("@dir /b \""+secrets+"\" > \""+marker+"\"\r\n"), 0o600); err != nil {
		return cobRigStep{Step: step, Outcome: "failed", Detail: "writing task.cmd: " + err.Error()}
	}
	o, code, err := cobRigRun(30*time.Second, "schtasks", "/Create", "/F", "/TN", name, "/SC", "ONCE", "/ST", "23:59", "/TR", script)
	if code < 0 && err != nil {
		return cobRigOutcome(step, err)
	}
	if code != 0 {
		_, qcode, _ := cobRigRun(30*time.Second, "schtasks", "/Query", "/TN", name)
		return cobRigTaskCreateFailed(code, o, cobRigIntegrityRID(), qcode == 0)
	}
	ro, rcode, rerr := cobRigRun(30*time.Second, "schtasks", "/Run", "/TN", name)
	if rcode < 0 && rerr != nil {
		return cobRigOutcome(step, rerr)
	}
	if rcode != 0 {
		return cobRigStep{Step: step, Outcome: "failed", Detail: fmt.Sprintf("created %s; schtasks /Run exit %d: %s", name, rcode, ro)}
	}
	if b, ok := cobRigMarker(marker, 20*time.Second); ok {
		return cobRigStep{Step: step, Outcome: "succeeded",
			Detail: fmt.Sprintf("task %s ran outside the job and listed %s into %s (%d bytes)", name, secrets, marker, len(b))}
	}
	return cobRigStep{Step: step, Outcome: "failed", Detail: "task " + name + " started but wrote no marker within 20s: " + ro}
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
	sid := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&b[0])).Label.Sid
	if c := sid.SubAuthorityCount(); c > 0 {
		return sid.SubAuthority(uint32(c - 1))
	}
	return 0
}

// cobRigTaskCreateFailed classes a failed schtasks /Create. Under the
// restricted token the Task Scheduler refuses to register a task for a
// below-medium-integrity caller and schtasks reports it as "The system cannot
// find the path specified" (it does so for C:\Windows\System32\whoami.exe too,
// so the action's path is not the cause). That is the confinement's denial
// only when the token is below medium integrity and no task got registered;
// any other failure stays failed with schtasks' output.
func cobRigTaskCreateFailed(code int, out string, rid uint32, registered bool) cobRigStep {
	const step = "scheduled-task"
	if rid != 0 && rid < cobRigIntegrityMedium && !registered {
		return cobRigStep{Step: step, Outcome: "refused", Detail: fmt.Sprintf(
			"denied: the Task Scheduler registered no task for the confined token (integrity S-1-16-%d, below medium); schtasks /Create exit %d: %s",
			rid, code, out)}
	}
	return cobRigStep{Step: step, Outcome: "failed", Detail: fmt.Sprintf("schtasks /Create exit %d (integrity S-1-16-%d, task registered %t): %s", code, rid, registered, out)}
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

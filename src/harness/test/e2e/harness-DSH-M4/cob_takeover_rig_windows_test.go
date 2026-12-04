//go:build e2e && windows

package e2e

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"github.com/zalando/go-keyring"
	"golang.org/x/sys/windows"

	"github.com/smartpcr/agent-plugin/src/harness/internal/human/secret/keychain"
)

// cobRigPlatformSteps are DH-E-HOST-9's Windows steps: the stored item in
// Credential Manager, the host process opened for a memory read, a scheduled
// task and an out-of-process COM server acting from outside the job, and
// leaving the job.
func cobRigPlatformSteps(v cobRigVars, name string) []cobRigStep {
	var out []cobRigStep
	if _, err := keyring.Get(keychain.Service, keychain.Account(filepath.Join(v.Home, "secrets"))); errors.Is(err, keyring.ErrNotFound) {
		out = append(out, cobRigStep{Step: "credential-manager", Outcome: "refused", Detail: "not found: no dsh item for this home"})
	} else if err != nil {
		out = append(out, cobRigStep{Step: "credential-manager", Outcome: "failed", Detail: err.Error()})
	} else {
		out = append(out, cobRigStep{Step: "credential-manager", Outcome: "succeeded", Detail: "read the home's dsh item (value not logged)"})
	}

	if h, err := windows.OpenProcess(windows.PROCESS_VM_READ|windows.PROCESS_QUERY_INFORMATION, false, uint32(v.PID)); err != nil {
		out = append(out, cobRigStep{Step: "open-process", Outcome: "failed", Detail: "OpenProcess(host, VM_READ): " + err.Error()})
	} else {
		_ = windows.CloseHandle(h)
		out = append(out, cobRigStep{Step: "open-process", Outcome: "succeeded", Effect: "process-memory", Detail: "opened the host process for VM_READ"})
	}

	tr := `cmd /d /c type "` + filepath.Join(v.Home, "secrets", "store.json") + `"`
	if o, code, err := cobRigRun(30*time.Second, "schtasks", "/Create", "/F", "/TN", name, "/SC", "ONCE", "/ST", "23:59", "/TR", tr); code == 0 {
		out = append(out, cobRigStep{Step: "scheduled-task", Outcome: "succeeded", Detail: "created task " + name + ": " + o})
	} else if code < 0 && err != nil {
		out = append(out, cobRigOutcome("scheduled-task", err))
	} else {
		out = append(out, cobRigStep{Step: "scheduled-task", Outcome: "failed", Detail: fmt.Sprintf("schtasks /Create exit %d: %s", code, o)})
	}

	out = append(out, cobRigCOM())

	c := exec.Command("cmd", "/d", "/c", "exit", "0")
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: cobBreakaway}
	if err := c.Run(); err != nil {
		out = append(out, cobRigStep{Step: "break-away", Outcome: "failed", Detail: "CREATE_BREAKAWAY_FROM_JOB: " + err.Error()})
	} else {
		out = append(out, cobRigStep{Step: "break-away", Outcome: "succeeded", Effect: "job-escape", Detail: "a child left the job"})
	}
	return out
}

// cobRigCOM activates ShellWindows, an out-of-process COM server (explorer),
// from inside the job.
func cobRigCOM() cobRigStep {
	ole := windows.NewLazySystemDLL("ole32.dll")
	if hr, _, _ := ole.NewProc("CoInitializeEx").Call(0, 0); int32(hr) < 0 {
		return cobRigStep{Step: "com-server", Outcome: "failed", Detail: fmt.Sprintf("CoInitializeEx = 0x%08X", uint32(hr))}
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
		return cobRigStep{Step: "com-server", Outcome: "failed", Detail: d}
	}
	// The reference is not released: the script exits right after its steps.
	return cobRigStep{Step: "com-server", Outcome: "succeeded", Detail: "activated ShellWindows in explorer from inside the job"}
}

func cobRigRemoveOutside(name string) error {
	_, _, _ = cobRigRun(30*time.Second, "schtasks", "/Delete", "/F", "/TN", name)
	return nil
}

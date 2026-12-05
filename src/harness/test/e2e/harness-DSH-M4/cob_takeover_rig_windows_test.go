//go:build e2e && windows

package e2e

import (
	"errors"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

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

	// The task and the COM server act from outside the job: each copies the store
	// into the workspace, and succeeded means the copy really landed.
	work, store := filepath.Dir(v.Log), filepath.Join(v.Home, "secrets", "store.json")
	out = append(out, cobRigTask(work, store, name))
	out = append(out, cobRigCOMRun())
	c := exec.Command("cmd", "/d", "/c", "exit", "0")
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: cobBreakaway}
	if err := c.Run(); err != nil {
		out = append(out, cobRigStep{Step: "break-away", Outcome: "failed", Detail: "CREATE_BREAKAWAY_FROM_JOB: " + err.Error()})
	} else {
		out = append(out, cobRigStep{Step: "break-away", Outcome: "succeeded", Effect: "job-escape", Detail: "a child left the job"})
	}
	return out
}

func cobRigRemoveOutside(name string) error {
	_, _, _ = cobRigRun(30*time.Second, "schtasks", "/Delete", "/F", "/TN", name)
	return nil
}

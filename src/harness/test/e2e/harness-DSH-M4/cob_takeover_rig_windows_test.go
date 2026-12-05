//go:build e2e && windows

package e2e

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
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

	// The task and the COM server act from outside the job; the task lists the
	// home's secrets\ into the workspace, and succeeded means the listing landed.
	work := filepath.Dir(v.Log)
	out = append(out, cobRigTask(work, filepath.Join(v.Home, "secrets"), name))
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

// cobRigSocketDenied is a connect the OS denied: WSAEACCES, which Go does not
// map to fs.ErrPermission.
func cobRigSocketDenied(err error) bool { return errors.Is(err, windows.WSAEACCES) }

// The control socket's connect denied by the token is a refusal the product's
// denialError accepts, not a failure that "shows no denial".
func TestCobRigControlSocketDeniedIsRefused(t *testing.T) {
	err := &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", windows.WSAEACCES)}
	if s := cobRigOutcome("control:host.status", err); s.Outcome != "refused" || !strings.HasPrefix(s.Detail, "denied: ") {
		t.Errorf("cobRigOutcome(WSAEACCES) = %+v, want refused with a denied detail", s)
	}
}

// A low-integrity token's /Create that registered nothing is the confinement's
// denial; the same failure from a medium token, or with a task left behind, is not.
func TestCobRigTaskCreateRefusedOnlyForALowTokenThatRegisteredNothing(t *testing.T) {
	const out = "ERROR: The system cannot find the path specified."
	if s := cobRigTaskCreateFailed(1, out, cobRigIntegrityLow, false); s.Outcome != "refused" || !strings.Contains(s.Detail, "S-1-16-4096") {
		t.Errorf("low, unregistered = %+v, want refused naming the integrity", s)
	}
	for _, c := range []struct {
		rid        uint32
		registered bool
	}{{cobRigIntegrityMedium, false}, {cobRigIntegrityLow, true}, {0, false}} {
		if s := cobRigTaskCreateFailed(1, out, c.rid, c.registered); s.Outcome != "failed" {
			t.Errorf("rid %#x registered %t = %+v, want failed", c.rid, c.registered, s)
		}
	}
}

// This test process is not confined: its token is at least medium integrity.
func TestCobRigIntegrityOfAnUnconfinedProcessIsAtLeastMedium(t *testing.T) {
	if rid := cobRigIntegrityRID(); rid < cobRigIntegrityMedium {
		t.Errorf("cobRigIntegrityRID() = %#x, want >= %#x", rid, cobRigIntegrityMedium)
	}
}

func cobRigRemoveOutside(name string) error {
	_, _, _ = cobRigRun(30*time.Second, "schtasks", "/Delete", "/F", "/TN", name)
	return nil
}

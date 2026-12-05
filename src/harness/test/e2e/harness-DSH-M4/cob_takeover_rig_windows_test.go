//go:build e2e && windows

package e2e

import (
	"errors"
	"fmt"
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

// The scheduled-task step is refused only on the full causal chain; each
// broken link (no or failed control, an unrelated create error, a task left
// behind, a query that cannot tell, an unconfined token) keeps it failed.
func TestCobRigTaskDenialNeedsTheWholeChain(t *testing.T) {
	const denied = "ERROR: The system cannot find the path specified."
	const absent = "ERROR: The system cannot find the file specified."
	ok := &cobRigTaskTry{Registered: true}
	good := cobRigTaskEvidence{RID: cobRigIntegrityLow, CreateCode: 1, CreateOut: denied, QueryCode: 1, QueryOut: absent, Control: ok}
	if s := cobRigTaskDenial(good); s.Outcome != "refused" || !strings.Contains(s.Detail, "S-1-16-4096") {
		t.Errorf("full chain = %+v, want refused naming the integrity", s)
	}
	for name, mut := range map[string]func(*cobRigTaskEvidence){
		"no control":             func(e *cobRigTaskEvidence) { e.Control = nil },
		"control create fails":   func(e *cobRigTaskEvidence) { e.Control = &cobRigTaskTry{CreateCode: 1, CreateOut: denied} },
		"control not registered": func(e *cobRigTaskEvidence) { e.Control = &cobRigTaskTry{} },
		"invalid command": func(e *cobRigTaskEvidence) {
			e.CreateOut = "ERROR: Invalid argument/option - '/c'."
		},
		"scheduler unavailable": func(e *cobRigTaskEvidence) {
			e.CreateOut = "ERROR: The Task Scheduler service is not available."
		},
		"task registered":   func(e *cobRigTaskEvidence) { e.QueryCode, e.QueryOut = 0, "cobrig-x Ready" },
		"query failed":      func(e *cobRigTaskEvidence) { e.QueryCode, e.QueryOut = 1, "ERROR: Access is denied." },
		"query did not run": func(e *cobRigTaskEvidence) { e.QueryCode, e.QueryOut = -1, "" },
		"medium token":      func(e *cobRigTaskEvidence) { e.RID = cobRigIntegrityMedium },
		"unknown integrity": func(e *cobRigTaskEvidence) { e.RID = 0 },
	} {
		ev := good
		mut(&ev)
		if s := cobRigTaskDenial(ev); s.Outcome != "failed" {
			t.Errorf("%s: %+v, want failed", name, s)
		}
	}
}

// The unconfined control registers, finds and removes the same action on this
// host, and records it beside the rig for the confined step.
func TestCobRigTaskControlRegistersTheActionUnconfined(t *testing.T) {
	stage := t.TempDir()
	c, err := cobRigTaskControl(stage)
	if err != nil || c.CreateCode != 0 || !c.Registered || c.Ran {
		t.Fatalf("control = %+v, %v; want registered and not run", c, err)
	}
	if _, code, _ := cobRigRun(30*time.Second, "schtasks", "/Query", "/TN", cobRigName(stage)+"-control"); code == 0 {
		t.Error("the control task is still registered")
	}
	if _, err := os.Stat(filepath.Join(stage, cobRigTaskControlFile)); err != nil {
		t.Error(err)
	}
}

// The owner's probe answers absence with the scheduler's "file not found"; it
// will not query a name that is not the rig's, and an unanswered request is
// -1, which cobRigTaskDenial keeps failed.
func TestCobRigOwnerProbeTellsAbsenceFromNoAnswer(t *testing.T) {
	work := t.TempDir()
	if code, out := cobRigAskOwnerQuery(work, "cobrig-000000000000", time.Second); code != -1 {
		t.Errorf("no probe: exit %d %q, want -1", code, out)
	}
	_ = os.Remove(filepath.Join(work, cobRigTaskQueryFile))
	probed := make(chan struct{})
	go func() { defer close(probed); _ = cobRigTaskProbe([]string{work}) }()
	// A probe that got no request exits once its workspace is gone.
	t.Cleanup(func() { _ = os.RemoveAll(work); <-probed })
	code, out := cobRigAskOwnerQuery(work, "cobrig-000000000000", 30*time.Second)
	if code != 1 || !strings.Contains(strings.ToLower(out), "the system cannot find the file specified") {
		t.Errorf("absent task: exit %d %q, want 1 with file not found", code, out)
	}
	other := t.TempDir()
	if err := cobRigTaskAnswerTo(other, `\Microsoft\Windows\Defrag\ScheduledDefrag`); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(other, cobRigTaskAnswerFile)); !strings.Contains(string(b), `"code":-1`) {
		t.Errorf("foreign name answered %s, want refused with -1", b)
	}
}

// cobRigPlatformControl runs the scheduled-task control before any mode and
// returns a line for the owner log.
func cobRigPlatformControl(stage string) string {
	c, err := cobRigTaskControl(stage)
	return fmt.Sprintf("scheduled-task control (unconfined, same action): create exit %d %q, registered %t, err %v %s\n",
		c.CreateCode, c.CreateOut, c.Registered, err, c.Err)
}

// A label that is not a mandatory-label SID, or whose RID does not parse,
// reads as unknown (0), which cobRigTaskDenial keeps failed.
func TestCobRigIntegrityOfRejectsNonLabels(t *testing.T) {
	for in, want := range map[string]uint32{"S-1-16-4096": cobRigIntegrityLow, "S-1-16-8192": cobRigIntegrityMedium,
		"S-1-5-32-544": 0, "S-1-16-": 0, "S-1-16-x": 0, "S-1-16-99999999999": 0, "": 0} {
		if got := cobRigIntegrityOf(in); got != want {
			t.Errorf("cobRigIntegrityOf(%q) = %#x, want %#x", in, got, want)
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

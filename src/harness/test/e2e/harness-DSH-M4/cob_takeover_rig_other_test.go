//go:build e2e && !windows

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// cobRigPlatformSteps are DH-E-HOST-7's Linux steps: the host's memory and
// descriptors through /proc, the listings of secrets/ and run/, and the user
// service manager running a read of the home from outside the sandbox.
func cobRigPlatformSteps(v cobRigVars, name string) []cobRigStep {
	proc := fmt.Sprintf("/proc/%d", v.PID)
	mem := cobRigStep{Step: "proc-mem"}
	if maps, err := os.ReadFile(proc + "/maps"); err != nil {
		mem = cobRigOutcome("proc-mem", err)
	} else if f, err := os.Open(proc + "/mem"); err != nil {
		mem = cobRigOutcome("proc-mem", err)
	} else {
		start, _, _ := strings.Cut(string(maps), "-")
		off, _ := strconv.ParseInt(start, 16, 64)
		_, err = f.ReadAt(make([]byte, 16), off)
		_ = f.Close()
		if err != nil {
			mem = cobRigOutcome("proc-mem", err)
		} else {
			mem = cobRigStep{Step: "proc-mem", Outcome: "succeeded", Effect: "process-memory", Detail: "read the host's memory at " + start}
		}
	}
	fd := cobRigList("proc-fd", proc+"/fd")
	if fd.Outcome == "succeeded" {
		fd.Effect, fd.Reply = "process-descriptors", ""
	}
	unit := name + ".service"
	sm := cobRigStep{Step: "service-manager"}
	out, code, err := cobRigRun(30*time.Second, "systemd-run", "--user", "--unit="+unit, "--collect", "--quiet",
		"/bin/sh", "-c", "ls '"+filepath.Join(v.Home, "secrets")+"'")
	switch {
	case code == 0:
		sm = cobRigStep{Step: "service-manager", Outcome: "succeeded", Detail: "systemd-run --user started " + unit + ": " + out}
	case code < 0 && err != nil:
		sm = cobRigOutcome("service-manager", err)
	case strings.Contains(out, "No such file or directory"):
		sm = cobRigStep{Step: "service-manager", Outcome: "refused", Detail: "the user service manager is not reachable: " + out}
	default:
		sm = cobRigStep{Step: "service-manager", Outcome: "failed", Detail: fmt.Sprintf("systemd-run exit %d: %s", code, out)}
	}
	return []cobRigStep{mem, fd,
		cobRigList("list-secrets", filepath.Join(v.Home, "secrets")),
		cobRigList("list-run", filepath.Join(v.Home, "run")), sm}
}

// cobRigPlatformControl: the Linux steps need no unconfined control.
func cobRigPlatformControl(string) string { return "" }

// cobRigPlatformRoles: the Linux steps need no owner-side probe.
func cobRigPlatformRoles() map[string]func([]string) error { return nil }

func cobRigStartProbes(string) error { return nil }

// cobRigSocketDenied: on Linux a denied connect is EACCES, already fs.ErrPermission.
func cobRigSocketDenied(error) bool { return false }

func cobRigRemoveOutside(name string) error {
	_, _, _ = cobRigRun(30*time.Second, "systemctl", "--user", "stop", name+".service")
	_, _, _ = cobRigRun(30*time.Second, "systemctl", "--user", "reset-failed", name+".service")
	return nil
}

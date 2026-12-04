//go:build scenario && windows

package scenarios

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

// The DH-E-EXEC-3 fixture (exec_job_scenario_test.go) is a re-exec of this test
// binary (helperRole). Started with exec3FixtureEnv naming a directory, it is
// the child: it asks to start a grandchild (itself again, with
// exec3GrandchildEnv) in a new process group broken away from its job, records
// whether the breakaway was granted, falls back to a plain start when it was
// not so a grandchild exists either way. The child records its own pid before
// the start and the grandchild's pid from the start itself, then a "ready" time
// once all of the child's records are written; each process records its console
// window first thing. Both then wait to be ended.
const (
	exec3GrandchildEnv = "DSH_SCENARIO_EXEC3_GRANDCHILD"
	// exec3Hold bounds the fixture's own life should nothing end it.
	exec3Hold = 30 * time.Minute
)

var isWindowVisible = user32.NewProc("IsWindowVisible")

func init() {
	if dir := os.Getenv(exec3FixtureEnv); dir != "" && helperRole == nil {
		helperRole = func() int { return exec3Fixture(dir, os.Getenv(exec3GrandchildEnv) != "") }
	}
}

// exec3Fixture plays the child (grandchild false) or the grandchild in dir.
func exec3Fixture(dir string, grandchild bool) int {
	name := "child"
	if grandchild {
		name = "grandchild"
	}
	put := func(file, text string) {
		tmp := filepath.Join(dir, file+".tmp")
		if os.WriteFile(tmp, []byte(text), 0o600) == nil {
			_ = os.Rename(tmp, filepath.Join(dir, file))
		}
	}
	hwnd, _, _ := getConsoleWindow.Call()
	visible := false
	if hwnd != 0 {
		v, _, _ := isWindowVisible.Call(hwnd)
		visible = v != 0
	}
	// Everything the scenario reads is recorded as early as possible so a short
	// timeout ends a fully recorded tree: the child records itself before it
	// starts the grandchild and records the grandchild's pid from the start
	// itself, not after the grandchild has loaded this test binary.
	put(name+".console", strconv.FormatBool(visible))
	if !grandchild {
		put(name, strconv.Itoa(os.Getpid()))
		pid, breakaway := exec3StartGrandchild()
		if pid != 0 {
			put("grandchild", strconv.Itoa(pid))
		}
		put("breakaway", breakaway)
		put("ready", time.Now().UTC().Format(time.RFC3339Nano))
	}
	<-time.After(exec3Hold)
	return 3
}

// exec3StartGrandchild starts the grandchild, first asking to break away from
// the job, and returns its pid (0 if none started) and "granted" or the
// refusal; after a refusal the grandchild is started in a new process group only.
func exec3StartGrandchild() (int, string) {
	self, err := os.Executable()
	if err != nil {
		return 0, "fixture: " + err.Error()
	}
	null, err := os.Open(os.DevNull)
	if err != nil {
		return 0, "fixture: " + err.Error()
	}
	defer null.Close()
	start := func(flags uint32) (int, error) {
		p, err := os.StartProcess(self, []string{self}, &os.ProcAttr{
			Env:   append(os.Environ(), exec3GrandchildEnv+"=1"),
			Files: []*os.File{null, null, null},
			Sys:   &syscall.SysProcAttr{CreationFlags: flags},
		})
		if err != nil {
			return 0, err
		}
		pid := p.Pid
		_ = p.Release()
		return pid, nil
	}
	pid, err := start(windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_BREAKAWAY_FROM_JOB)
	if err == nil {
		return pid, "granted"
	}
	pid, fallback := start(windows.CREATE_NEW_PROCESS_GROUP)
	if fallback != nil {
		return 0, "refused: " + err.Error() + "; fixture: " + fallback.Error()
	}
	return pid, "refused: " + err.Error()
}

//go:build scenario

package scenarios

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// DH-E-UTIL-3 runs on the clean Windows VM of impl.md DH-S-48 (E7: no Go, no
// ZONEINFO) through this file, as does the untagged second JOBS-6 test
// TestZonedScheduleWithoutZoneDatabase. DH-E-JOBS-6 itself is Stage 10.3's row:
// its one test, TestZonedScheduleOnCleanWindows, reaches the same VM through the
// operator's DSH_SCENARIO_JOBS6_RUN, not through this file. The VM is reached
// from the controller by the OpenSSH alias in DSH_CLEAN_VM_WIN, as
// rc-preflight's installRCOnCleanVM and the DH-E-PYSDK scenarios reach theirs.
// The VM has neither Go nor harness-gate, so the
// controller ships what runs there: the candidate (DSH_BIN) and this compiled
// test binary, each checked by certutil's SHA-256 on the VM, and a run.cmd that
// runs the one scenario test with DSH_BIN naming the VM's copy. Everything the
// scenario asserts -- the machine guard, the host, its routes, `dsh status` --
// then happens on the VM; the controller reports what the VM's run printed.

// rcOnVMEnv marks the run of this test binary on the clean VM (run.cmd sets it):
// there the zone scenarios' bodies run instead of being shipped again.
const rcOnVMEnv = "DSH_SCENARIO_RC_ON_CLEAN_VM"

// rcCleanVMEnv is acceptance.CleanVMWinEnv: the clean Windows VM's OpenSSH alias.
const rcCleanVMEnv = "DSH_CLEAN_VM_WIN"

// rcZoneDeadline bounds a zone scenario's body on the VM; the controller's run,
// which also ships the files, gets three of them.
const rcZoneDeadline = 10 * time.Minute

// rcVMCleanup bounds the removal of the VM's directory, which runs on a context
// of its own once the scenario's has ended.
const rcVMCleanup = 2 * time.Minute

// rcVMSSH are the ssh and scp options: never a prompt, a bounded connect.
var rcVMSSH = []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10"}

var (
	rcVMDir  = regexp.MustCompile(`^dsh-rc48-[0-9a-f]{16}$`)
	rcVMID   = regexp.MustCompile(`^DH-E-[A-Z0-9]+-[0-9]+$`)
	rcVMTest = regexp.MustCompile(`^Test[A-Za-z0-9_]+$`)
)

// rcZoneNeeds are the zone scenarios' needs: on the controller the VM's alias and
// the programs that reach it; on the VM the shipped candidate alone.
func rcZoneNeeds() scenario.Needs {
	if os.Getenv(rcOnVMEnv) != "" {
		return scenario.Needs{Bin: true, OS: []string{"windows"}, Deadline: rcZoneDeadline}
	}
	return scenario.Needs{Bin: true, OS: []string{"windows"}, Env: []string{rcCleanVMEnv},
		Programs: []string{"ssh", "scp"}, Deadline: 3 * rcZoneDeadline}
}

// rcVMRun runs argv on the controller and returns its combined output and exit
// code; an error is a command that could not run. The check tests replace it.
type rcVMRun func(ctx context.Context, argv ...string) (string, int, error)

// rcExec is rcVMRun on this machine.
func rcExec(ctx context.Context, argv ...string) (string, int, error) {
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(out), exit.ExitCode(), nil
	}
	return string(out), 0, err
}

// rcOnCleanVM reports whether the zone scenario's body runs here: true on the
// VM itself (rcOnVMEnv). On the controller it runs test, the scenario test of s,
// on the VM (rcOnCleanVMVia), and reports false: the body has run, on the VM.
func rcOnCleanVM(t *testing.T, s *scenario.S, test string) bool {
	t.Helper()
	if os.Getenv(rcOnVMEnv) != "" {
		return true
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	rcOnCleanVMVia(t, s, rcExec, strings.TrimSpace(os.Getenv(rcCleanVMEnv)), s.Bin, self, test)
	return false
}

// rcOnCleanVMVia runs test on the VM alias through run (rcRemote), logs what
// that run printed and fails s when it did not pass there. The removal of the
// VM's directory is one of s's cleanups (S.Cleanup), which scenario.Run awaits
// after the body -- also a body ended by the deadline -- and before it writes
// the row, so a removal that fails fails the row; a removal inside the body
// could outlast the time Run waits for a body past its deadline.
func rcOnCleanVMVia(t *testing.T, s *scenario.S, run rcVMRun, alias, bin, self, test string) {
	t.Helper()
	var b [8]byte
	_, _ = rand.Read(b[:])
	atEnd := func(remove func() error) {
		s.Cleanup(func() {
			if err := remove(); err != nil {
				scenario.Cause(t, err.Error())
				s.Errorf("%v", err)
			}
		})
	}
	out, err := rcRemote(s.Context(), run, alias, "dsh-rc48-"+hex.EncodeToString(b[:]), bin, self, s.ID, test, rcZoneDeadline, s.TempDir(), atEnd)
	t.Logf("%s on the clean VM %s:\n%s", test, alias, storageRedact(out))
	if err != nil {
		scenario.Cause(t, err.Error())
		t.Fatal(err)
	}
}

// rcVMScript is run.cmd: test alone, from its own directory, with DSH_BIN the
// candidate beside it, id required (a skip fails) and rcOnVMEnv set.
func rcVMScript(id, test string, within time.Duration) string {
	return strings.Join([]string{
		"@echo off",
		`set "DSH_BIN=%~dp0dsh.exe"`,
		`set "` + scenario.RequireEnv + `=` + id + `"`,
		`set "` + rcOnVMEnv + `=1"`,
		`cd /d "%~dp0"`,
		fmt.Sprintf(`"%%~dp0scenarios.test.exe" "-test.v=true" "-test.count=1" "-test.run=^%s$" "-test.timeout=%s"`, test, within+5*time.Minute),
		"exit /b %ERRORLEVEL%",
		"",
	}, "\r\n")
}

// rcRemote runs test, the scenario test of id, on the clean VM alias: in a new
// directory dir of the VM user's home it puts bin as dsh.exe, self (this test
// binary) as scenarios.test.exe and rcVMScript as run.cmd (written in local),
// each by scp and checked by certutil's SHA-256 there, and runs run.cmd over
// ssh. Once dir exists rcRemote hands atEnd the removal of dir, which the
// caller runs when the scenario ends (S.Cleanup): on a context of its own,
// bounded by rcVMCleanup, as ctx may have ended by then. It returns what the
// VM's run printed; an error is a step that failed (with ctx's end when ctx
// ended), a run that exited non-zero, or one with no PASS line for test.
// Nothing but ssh and scp runs on this machine.
func rcRemote(ctx context.Context, run rcVMRun, alias, dir, bin, self, id, test string, within time.Duration, local string, atEnd func(remove func() error)) (out string, err error) {
	switch {
	case alias == "":
		return "", fmt.Errorf("%s is not set: E7 names the clean Windows VM's OpenSSH host alias", rcCleanVMEnv)
	case !rcVMDir.MatchString(dir), !rcVMID.MatchString(id), !rcVMTest.MatchString(test):
		return "", fmt.Errorf("directory %q, scenario %q or test %q cannot be passed to the VM's cmd", dir, id, test)
	}
	remote := func(ctx context.Context, what string, command ...string) (string, error) {
		o, code, err := run(ctx, slices.Concat([]string{"ssh"}, rcVMSSH, []string{alias}, command)...)
		switch {
		case err != nil:
			return o, fmt.Errorf("clean VM %s: %s: %w", alias, what, err)
		case code != 0:
			return o, fmt.Errorf("clean VM %s: %s exited %d: %s", alias, what, code, strings.TrimSpace(o))
		}
		return o, nil
	}
	if _, err := remote(ctx, "mkdir "+dir, "cmd", "/c", "mkdir", dir); err != nil {
		return "", err
	}
	atEnd(func() error {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), rcVMCleanup)
		defer cancel()
		_, err := remote(cleanup, "rmdir "+dir, "cmd", "/c", "rmdir", "/s", "/q", dir)
		return err
	})
	defer func() {
		// A step that failed because ctx ended says so.
		if cause := ctx.Err(); err != nil && cause != nil && !errors.Is(err, cause) {
			err = errors.Join(err, fmt.Errorf("clean VM %s: %s: %w", alias, test, cause))
		}
	}()
	script := filepath.Join(local, "run.cmd")
	if err := os.WriteFile(script, []byte(rcVMScript(id, test, within)), 0o600); err != nil {
		return "", err
	}
	for _, f := range []struct{ from, name string }{{bin, "dsh.exe"}, {self, "scenarios.test.exe"}, {script, "run.cmd"}} {
		sum, err := rcFileSHA(f.from)
		if err != nil {
			return "", err
		}
		o, code, err := run(ctx, slices.Concat([]string{"scp"}, rcVMSSH, []string{f.from, alias + ":" + dir + "/" + f.name})...)
		if err != nil || code != 0 {
			return "", fmt.Errorf("clean VM %s: scp %s: exit %d, %v: %s", alias, f.from, code, err, strings.TrimSpace(o))
		}
		o, err = remote(ctx, "certutil -hashfile "+f.name, "cmd", "/c", "certutil", "-hashfile", dir+`\`+f.name, "SHA256")
		if err != nil {
			return "", err
		}
		if !strings.Contains(strings.ToLower(strings.ReplaceAll(o, " ", "")), sum) {
			return "", fmt.Errorf("clean VM %s: %s\\%s does not have the SHA-256 %s of %s:\n%s", alias, dir, f.name, sum, f.from, strings.TrimSpace(o))
		}
	}
	out, code, err := run(ctx, slices.Concat([]string{"ssh"}, rcVMSSH, []string{alias, "cmd", "/c", dir + `\run.cmd`})...)
	switch {
	case err != nil:
		return out, fmt.Errorf("clean VM %s: %s: %v", alias, test, err)
	case code != 0:
		return out, fmt.Errorf("clean VM %s: %s exited %d", alias, test, code)
	case !regexp.MustCompile(`(?m)^--- PASS: ` + test + ` `).MatchString(out):
		return out, fmt.Errorf("clean VM %s: %s exited 0 but did not pass there", alias, test)
	}
	return out, nil
}

// rcFileSHA is the SHA-256 of the file at p, in lower-case hex.
func rcFileSHA(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

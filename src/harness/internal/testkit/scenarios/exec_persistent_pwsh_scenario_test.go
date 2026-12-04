//go:build scenario

package scenarios

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

const (
	// exec6Close is the deadline session/close must return within.
	exec6Close = 30 * time.Second
	// exec6Text is the non-ASCII text a native program prints.
	exec6Text = "héllo wörld 日本語"
)

var exec6Pid = regexp.MustCompile(`(?:shell|after)=(\d+)`)

// TestExecPersistentPwshOnTheConsoleHost is the DH-E-EXEC-6 scenario
// (docs/harness/areas/execution.md; tech-spec sec. 4.5: authored and run in
// DH-S-39, step 39.6): on Windows a persistent PowerShell runs on the system
// console host, keeps its shell through an interrupt and a redefined prompt,
// and is closed with no shell or console host left.
//
// Given Windows 11 or Windows Server 2022 (or Windows 10 22H2) with no console
// host files beside the dsh binary; pwsh 7 and, separately, Windows PowerShell
// 5.1; and once more pwsh 7 under the read-only mode,
// When seven commands run in one session (print the shell's pid; print 500
// lines so the prompt is repainted; write a string holding a raw ESC to a file;
// print non-ASCII text from cmd.exe, a native program; Start-Sleep 600 with a
// 2 s timeout; redefine prompt; print the shell's pid and prompt again) and the session is
// closed,
// Then every command but the interrupted one settles on its end line with exit
// 0; the ESC
// and the non-ASCII text arrive intact; the interrupt keeps the shell; the
// redefined prompt is in force (prompt reads CUSTOM>) and does not break completion; close returns within exec6Close
// and leaves neither the shell nor the console host it ran on. In read-only
// mode the bootstrap succeeds and a command completes.
//
// Inputs: DSH_SCENARIO_EXEC6_LAYER, a layer over {endpoint}, {program} and
// {rundir} registering DSH_SCENARIO_EXEC6_ROUTE on {endpoint} with a
// scenario-local key and mounting the persistent pwsh tool
// (shellexec.tools-persistent, backend pwsh) on {program} with runDir {rundir};
// DSH_SCENARIO_EXEC6_MODEL; DSH_SCENARIO_EXEC6_PWSH7 and
// DSH_SCENARIO_EXEC6_PWSH51, the two programs. Cleanup ends the recorded pids.
//
//dsh:scenario DH-E-EXEC-6
func TestExecPersistentPwshOnTheConsoleHost(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Fatalf("DH-E-EXEC-6 runs on Windows, not %s", runtime.GOOS)
	}
	layerT := need(t, "DSH_SCENARIO_EXEC6_LAYER", "a layer over {endpoint}, {program} and {rundir} mounting the persistent pwsh tool on {program}")
	route := &protocol.ModelRoute{
		Provider: need(t, "DSH_SCENARIO_EXEC6_ROUTE", "the route the layer registers on the scripted endpoint"),
		Model:    need(t, "DSH_SCENARIO_EXEC6_MODEL", "a model of that route"),
	}
	bin := dshBinary(t)
	for _, f := range []string{"conhost.exe", "OpenConsole.exe", "conpty.dll"} {
		if fileExists(filepath.Join(filepath.Dir(bin), f)) {
			t.Fatalf("fixture: %s lies beside %s; the scenario runs on the system console host", f, bin)
		}
	}
	start := func(t *testing.T, program, mode string) (*sdkHost, *scriptedModel, string, string) {
		m := startScriptedModel(t)
		runDir := filepath.Join(t.TempDir(), "run")
		layer := writeLayer(t, expand(layerT, map[string]string{"endpoint": m.URL, "program": program, "rundir": runDir}))
		h := startSDK(t, bin, nil, []string{"--layer", layer})
		return h, m, h.createIn(t, route, t.TempDir(), mode), runDir
	}

	editions := []struct{ name, program string }{
		{"pwsh7", need(t, "DSH_SCENARIO_EXEC6_PWSH7", "the pwsh 7 program")},
		{"pwsh51", need(t, "DSH_SCENARIO_EXEC6_PWSH51", "the Windows PowerShell 5.1 program")},
	}
	for _, ed := range editions {
		t.Run(ed.name, func(t *testing.T) {
			h, m, session, runDir := start(t, ed.program, "danger-full-access")
			before := exec6ConsoleHosts(t, h.Process.Pid())
			escFile := filepath.Join(t.TempDir(), "esc.txt")
			const esc = "a\x1b[31mred\x1b[0mb"
			r := runPersistent(t, h, m, session,
				persistentCall("pwsh", `"shell=$PID"`, 0),
				persistentCall("pwsh", `1..500 | ForEach-Object { "line $_" }`, 0),
				persistentCall("pwsh", "[IO.File]::WriteAllText('"+escFile+"', '"+esc+"')", 0),
				persistentCall("pwsh", "cmd.exe /d /c echo "+exec6Text, 0),
				persistentCall("pwsh", "Start-Sleep 600", 2000),
				persistentCall("pwsh", "function prompt { 'CUSTOM> ' }", 0),
				persistentCall("pwsh", `"after=$PID prompt=$(prompt)"`, 0),
			)
			for i, res := range r {
				t.Logf("DH-E-EXEC-6 %s call %d: outcome %s, exit %d, shell %s", ed.name, i+1, res.Outcome, res.ExitCode, res.ShellState)
				if i != 4 && (!res.completed() || res.ExitCode != 0) {
					t.Errorf("%s call %d did not settle on its end line with exit 0: %+v", ed.name, i+1, res)
				}
			}
			first, last := exec6Pid.FindStringSubmatch(r[0].Output), exec6Pid.FindStringSubmatch(r[6].Output)
			if first == nil || last == nil {
				t.Fatalf("the pid lines are missing: %q, %q", r[0].Output, r[6].Output)
			}
			shellPid, _ := strconv.Atoi(first[1])
			var hosts []int
			for _, pid := range exec6ConsoleHosts(t, h.Process.Pid()) {
				if !slices.Contains(before, pid) {
					hosts = append(hosts, pid)
				}
			}
			t.Cleanup(func() {
				for _, pid := range append([]int{shellPid}, hosts...) {
					if pidAlive(t, pid) {
						_, _ = shell(t, "taskkill /F /PID "+strconv.Itoa(pid))
					}
				}
			})
			if !strings.Contains(r[1].Output, "line 500") {
				t.Errorf("%s: the 500-line command's output ends %q; want line 500", ed.name, exec6Tail(r[1].Output))
			}
			if got, err := os.ReadFile(escFile); err != nil || string(got) != esc {
				t.Errorf("%s: the raw ESC command wrote %q (%v); want %q", ed.name, got, err, esc)
			}
			intact := strings.Contains(r[3].Output, exec6Text)
			t.Logf("DH-E-EXEC-6 %s: non-ASCII native output intact: %v (%q)", ed.name, intact, exec6Tail(r[3].Output))
			if !intact {
				t.Errorf("%s: cmd.exe's non-ASCII output arrived as %q; want %q", ed.name, r[3].Output, exec6Text)
			}
			if r[4].Outcome != "timed-out" || r[4].ShellState != "kept" {
				t.Errorf("%s: Start-Sleep 600 with a 2 s timeout: outcome %s, shell %s; want timed-out with the shell kept", ed.name, r[4].Outcome, r[4].ShellState)
			}
			if last[1] != first[1] || r[6].ShellState != "kept" {
				t.Errorf("%s: after the redefined prompt the shell is %s (%s); want the same shell %s, kept", ed.name, last[1], r[6].ShellState, first[1])
			}
			if !strings.Contains(r[6].Output, "prompt=CUSTOM> ") {
				t.Errorf("%s: the shell's prompt after the redefinition reads %q; want CUSTOM> (the redefined prompt was not in force)", ed.name, exec6Tail(r[6].Output))
			}

			took := closeSession(t, h, session)
			t.Logf("DH-E-EXEC-6 %s: session/close returned in %s; console hosts the shell opened %v", ed.name, took, hosts)
			if len(hosts) == 0 {
				t.Errorf("%s: no console host appeared under dsh for the shell; the system console host was not found", ed.name)
			}
			if took > exec6Close {
				t.Errorf("%s: session/close took %s, over its %s deadline", ed.name, took, exec6Close)
			}
			goneWithin(t, shellPid, ed.name+"'s persistent shell", exec6Close)
			for _, pid := range hosts {
				goneWithin(t, pid, ed.name+"'s console host", exec6Close)
			}
			noCommandFilesWithin(t, ed.name+" after the close", runDir, exec6Close)
		})
	}

	t.Run("read-only", func(t *testing.T) {
		h, m, session, _ := start(t, editions[0].program, "read-only")
		r := runPersistent(t, h, m, session, persistentCall("pwsh", `"shell=$PID"`, 0))
		t.Logf("DH-E-EXEC-6 read-only: outcome %s, exit %d, shell %s", r[0].Outcome, r[0].ExitCode, r[0].ShellState)
		if !r[0].completed() || r[0].ExitCode != 0 || exec6Pid.FindStringSubmatch(r[0].Output) == nil {
			t.Errorf("under read-only the shell's bootstrap or first command failed: %+v", r[0])
		}
		closeSession(t, h, session)
	})
}

// exec6ConsoleHosts lists the console host processes (conhost.exe,
// OpenConsole.exe) whose parent is pid: the pseudoconsoles dsh created.
func exec6ConsoleHosts(t *testing.T, pid int) []int {
	t.Helper()
	ps := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	out := mustShell(t, `"`+ps+`" -NoProfile -NonInteractive -Command "Get-CimInstance Win32_Process -Filter 'ParentProcessId=`+strconv.Itoa(pid)+`' | Where-Object { $_.Name -in 'conhost.exe','OpenConsole.exe' } | ForEach-Object { $_.ProcessId }"`)
	var pids []int
	for _, f := range strings.Fields(out) {
		if n, err := strconv.Atoi(f); err == nil && !slices.Contains(pids, n) {
			pids = append(pids, n)
		}
	}
	return pids
}

// exec6Tail is the last 200 bytes of s.
func exec6Tail(s string) string { return s[max(0, len(s)-200):] }

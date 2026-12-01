package subprocess_test

import (
	"os"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// shellSpec runs script in PowerShell 7 (pwsh) when it is on PATH, else in
// Windows PowerShell, with -NoProfile.
func shellSpec(t *testing.T, script string) subprocess.Spec {
	t.Helper()
	env := subprocess.Env(os.Environ())
	sh, err := subprocess.Lookup("pwsh", env)
	if err != nil {
		if sh, err = subprocess.Lookup("powershell", env); err != nil {
			t.Fatal(err)
		}
	}
	return subprocess.Spec{Argv: []string{sh, "-NoLogo", "-NoProfile", "-Command", script}, Env: env, Launch: subprocesstest.Launch}
}

// sizeProbe reports its console size, waits for the width to change and reports
// the new size.
func sizeProbe(t *testing.T) subprocess.Spec {
	return shellSpec(t, `$r = $Host.UI.RawUI; $w = $r.WindowSize; "ready"; "size=$($w.Width)x$($w.Height)"
while ($r.WindowSize.Width -eq $w.Width) { Start-Sleep -Milliseconds 50 }
$w = $r.WindowSize; "size=$($w.Width)x$($w.Height)"`)
}

func sleeper(t *testing.T) subprocess.Spec {
	return shellSpec(t, `"ready"; Start-Sleep -Seconds 60`)
}

// markerSpec creates the file path when it runs.
func markerSpec(t *testing.T, path string) subprocess.Spec {
	return shellSpec(t, `New-Item -ItemType File -Path '`+strings.ReplaceAll(path, "'", "''")+`' | Out-Null`)
}

// A pseudoconsole has no TERM: the console host speaks VT to the host.
func checkTerminalType(*testing.T, *screenLog) {}

// Only an interrupt reaches a Windows console program.
//
//dsh:test DH-T-NODEPTY-5
func TestTerminalSignalsOtherThanInterruptAreUnsupported(t *testing.T) {
	term := startTerminal(t, sleeper(t), proc.Size{Cols: 80, Rows: 24})
	for _, sig := range []subprocess.TermSignal{subprocess.Terminate, subprocess.Hangup} {
		if err := term.Signal(sig); !herr.Has(err, proc.ReasonUnsupported) {
			t.Errorf("Signal(%d) = %v; want %s", sig, err, proc.ReasonUnsupported)
		}
	}
	if _, err := term.ForegroundGroup(); !herr.Has(err, proc.ReasonUnsupported) {
		t.Errorf("ForegroundGroup = %v; want %s", err, proc.ReasonUnsupported)
	}
}

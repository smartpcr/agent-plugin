package cli

import (
	"os/exec"
	"syscall"
	"testing"
)

// procStartHost starts `<exe> --home home web --port 0 --no-open` with its
// standard error on a pseudo-terminal and signs in with the launch link it
// printed there; stop sends it SIGTERM.
func procStartHost(t *testing.T, exe, home string) *procHost {
	t.Helper()
	ptm, pts := openPTY(t)
	var screen, out lockedBuffer
	read := make(chan struct{})
	go func() {
		defer close(read)
		buf := make([]byte, 4096)
		for {
			n, err := ptm.Read(buf)
			_, _ = screen.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	cmd := exec.Command(exe, "--home", home, "web", "--port", "0", "--no-open")
	cmd.Dir = t.TempDir()
	cmd.Stdout, cmd.Stderr = &out, pts
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { defer close(exited); _ = cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
		_, _ = pts.Close(), ptm.Close()
		<-read
	})
	p := &procHost{t: t, exited: exited, end: func() error { return cmd.Process.Signal(syscall.SIGTERM) }}
	p.signIn(screen.String, out.String)
	return p
}

// Scenario "Running host keeps its image (off Windows, P-27)": `dsh update
// --yes` from the copy a running host was started from swaps the file; the
// host still reports N with RestartPending, and once restarted reports N+1.
func TestARunningHostKeepsItsImageUntilRestarted(t *testing.T) {
	procSwapKeepsTheImage(t, procBuild(t, procN), procBuild(t, procNext), procStartHost)
}

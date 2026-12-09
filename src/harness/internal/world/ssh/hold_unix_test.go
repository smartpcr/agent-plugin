//go:build unix

package ssh_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The fake's hold program says "ready" only once it has counted, so a test that
// stops it on "ready" (TestNextConnectionReportsTheLostInstance) always finds a
// count. Its stdout is a pipe filled to capacity, so saying "ready" blocks: the
// count must appear while "ready" is still unread, and "ready" follows it.
func TestHoldCountsBeforeItSaysReady(t *testing.T) {
	var p [2]int
	if err := syscall.Pipe(p[:]); err != nil {
		t.Fatal(err)
	}
	r, w := os.NewFile(uintptr(p[0]), "stdout-r"), os.NewFile(uintptr(p[1]), "stdout-w")
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	filled := fill(t, p[1])

	count := filepath.Join(t.TempDir(), "count")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.Command(fake, "fake-hold", count)
	cmd.Stdout = w
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	_ = w.Close()

	for {
		if b, _ := os.ReadFile(count); len(b) > 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("hold never counted while its \"ready\" was unread: it says ready before it counts")
		case <-time.After(10 * time.Millisecond):
		}
	}
	br := bufio.NewReader(r)
	if _, err := io.CopyN(io.Discard, br, int64(filled)); err != nil {
		t.Fatal(err)
	}
	if line, err := br.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("hold's first line = %q, %v; want ready", line, err)
	}
}

// fill writes to the pipe's write end fd until the pipe is full and returns the
// bytes written; the descriptor is left blocking, as a child's stdout is.
func fill(t *testing.T, fd int) int {
	t.Helper()
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	chunk := make([]byte, 512) // under PIPE_BUF, so each write is all or nothing
	n := 0
	for len(chunk) > 0 {
		k, err := syscall.Write(fd, chunk)
		if errors.Is(err, syscall.EAGAIN) {
			chunk = chunk[:len(chunk)/2] // top off down to single bytes
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		n += k
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		t.Fatal(err)
	}
	return n
}

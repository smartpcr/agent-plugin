//go:build scenario && windows

package scenarios

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Closing the terminal host's console reaches the binary on the pseudoconsole as
// its termination signal, and the host returns the binary's own exit: dsh web
// shuts down and exits 0. A host that never handles the close is ended by Windows
// five seconds later with STATUS_CONTROL_C_EXIT instead.
func TestTerminalHostForwardsGracefulTermination(t *testing.T) {
	bin := dshBinary(t)
	// The unix control socket under the home must fit its short path limit, which
	// a t.TempDir path can exceed.
	dir, err := os.MkdirTemp("", "tth")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	h := startDshOnTerminal(t, nil, bin, "--home", filepath.Join(dir, "home"), "--layer", writeLayer(t, s19NoOpen), "web")
	h.waitFor(t, time.Minute, "the launch link on the terminal", func(out string) string {
		return launchLink.FindString(plainText(out))
	})
	at := time.Now()
	if err := terminate(t, h); err != nil {
		t.Fatal(err)
	}
	if !h.await(30 * time.Second) {
		t.Fatalf("the host did not exit within 30s of the close:\n%s", h.Stderr.String())
	}
	if code := uint32(h.code()); code != 0 {
		t.Fatalf("exit %#x %s after the close, want 0:\n%s", code, time.Since(at).Round(time.Millisecond), h.Stderr.String())
	}
}

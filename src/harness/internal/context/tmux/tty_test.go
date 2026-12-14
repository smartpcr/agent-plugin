package tmux

import "testing"

func TestIsTTYPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/dev/pts/3": true, "/dev/tty1": true, "/dev/pts/ptmx": false,
		"/dev/null": false, "pipe:[123]": false, "/dev/tty": false, "/tmp/pts/3": false,
	} {
		if got := isTTYPath(p); got != want {
			t.Fatalf("isTTYPath(%q) = %v", p, got)
		}
	}
	_ = linuxTTY()
}

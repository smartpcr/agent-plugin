package launcher

import (
	"net"
	"os"
	"slices"
	"strconv"
	"testing"
)

// The probe a test proves "no port" with does see a port: this process's own,
// and not once it is closed.
func TestListeningSeesAPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	want := strconv.Itoa(os.Getpid()) + " " + ln.Addr().String()
	if got := Listening(t, []int{os.Getpid()}); !slices.Contains(got, want) {
		t.Errorf("listening %q, want %q among them", got, want)
	}
	if got := Listening(t, []int{os.Getppid()}); slices.Contains(got, want) {
		t.Errorf("the port is another process's: %q", got)
	}
	ln.Close()
	if got := Listening(t, []int{os.Getpid()}); slices.Contains(got, want) {
		t.Errorf("a closed port is still listed: %q", got)
	}
}

func TestTree(t *testing.T) {
	if got := Tree(Processes(t), os.Getppid()); !slices.Contains(got, os.Getpid()) {
		t.Errorf("the parent's tree %v lacks this process %d", got, os.Getpid())
	}
	ps := []Proc{{PID: 2, Parent: 1}, {PID: 3, Parent: 2}, {PID: 4, Parent: 9}, {PID: 1, Parent: 3}}
	if got := Tree(ps, 1); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("tree %v, want [1 2 3]", got)
	}
}

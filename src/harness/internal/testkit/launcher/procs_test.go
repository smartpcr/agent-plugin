package launcher

import (
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The probe a test proves "no port" with does see a port: this process's own,
// and not once it is closed.
func TestListeningSeesAPort(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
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
	// 5 was started by an earlier process 2.
	ps = []Proc{{PID: 2, Parent: 1, Started: 20}, {PID: 5, Parent: 2, Started: 10}, {PID: 6, Parent: 5, Started: 11}, {PID: 7, Parent: 2, Started: 20}}
	if got := Tree(ps, 2); !slices.Equal(got, []int{2, 7}) {
		t.Errorf("tree %v, want [2 7]: a process older than its parent's pid is another's child", got)
	}
}

// An error of one object ends a PowerShell query with a failure, not with a list
// that lacks it.
func TestPowershellQueryFailsOnAnError(t *testing.T) {
	if os.Getenv("SystemRoot") == "" {
		t.Skip("PowerShell queries are the Windows probe")
	}
	h, err := Run(t, queryWithin, Program{Argv: powershell(`Get-Item 'Z:\no\such' ; "0 0 done"`)})
	if err != nil {
		t.Fatal(err)
	}
	if h.Process.ExitCode() == 0 {
		t.Errorf("a query with a nonterminating error passed with %q", h.Stdout.String())
	}
}

func TestListsThatCannotBeReadAreErrors(t *testing.T) {
	if got, err := ownedLines("4 0.0.0.0:445\r\n7 [::1]:80\r\n", []int{7}); err != nil || !slices.Equal(got, []string{"7 [::1]:80"}) {
		t.Errorf("owned %q, %v", got, err)
	}
	for _, list := range []string{"", "Access is denied.\r\n", "4 0.0.0.0:445\r\nx y\r\n"} {
		if got, err := ownedLines(list, []int{7}); err == nil {
			t.Errorf("the list %q names %q and no error", list, got)
		}
	}
	if got, err := lsofListeners("p7\nn*:80\np8\nn*:81\n", []int{7}); err != nil || !slices.Equal(got, []string{"7 *:80"}) {
		t.Errorf("lsof %q, %v", got, err)
	}
	if got, err := lsofListeners("p?\nn*:80\n", []int{7}); err == nil {
		t.Errorf("an unreadable lsof line names %q and no error", got)
	}
	if got, err := parseProcesses("1 0 a\nb c\n2 1 d\n"); err != nil || !slices.Equal(got, []Proc{{PID: 1, Args: "a b c"}, {PID: 2, Parent: 1, Args: "d"}}) {
		t.Errorf("processes %+v, %v", got, err)
	}
	if got, err := parseProcesses("1 0@5 a\n2 1@7\n"); err != nil || !slices.Equal(got, []Proc{{PID: 1, Started: 5, Args: "a"}, {PID: 2, Parent: 1, Started: 7}}) {
		t.Errorf("dated processes %+v, %v", got, err)
	}
	if got, err := parseProcesses("1 0@x a\n"); err == nil {
		t.Errorf("an unreadable start names %+v and no error", got)
	}
	if got, err := parseProcesses("Access is denied.\n"); err == nil {
		t.Errorf("an unreadable list names %+v and no error", got)
	}
}

// On Linux a process or descriptor that has gone holds no port; one that cannot
// be read is an error.
func TestProcListeners(t *testing.T) {
	const row = "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 42 1\n"
	for _, c := range []struct {
		name  string
		links map[string]any // descriptor of process 7: its link, or the error of reading it
		stat  string
		tcp   string
		want  []string
		fails bool
	}{
		{name: "listener", links: map[string]any{"3": "socket:[42]", "4": "/dev/null"}, tcp: row, want: []string{"7 127.0.0.1:8080"}},
		{name: "process gone", tcp: row},
		{name: "descriptor gone", links: map[string]any{"3": fs.ErrNotExist}, tcp: row},
		{name: "process gone meanwhile", links: map[string]any{"3": syscall.ESRCH}, tcp: row},
		{name: "descriptor unreadable", links: map[string]any{"3": fs.ErrPermission}, stat: "7 (a) b) S 1", tcp: row, fails: true},
		{name: "ended, not reaped", links: map[string]any{"3": fs.ErrPermission}, stat: "7 (a) b) Z 1", tcp: row},
		{name: "descriptor broken", links: map[string]any{"3": syscall.EIO}, stat: "7 (a) Z 1", tcp: row, fails: true},
		{name: "no table", links: map[string]any{"3": "socket:[42]"}, fails: true},
		{name: "table unreadable", links: map[string]any{"3": "socket:[42]"}, tcp: row + "garbage\n", fails: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			proc := t.TempDir()
			write := func(name, text string) {
				p := filepath.Join(proc, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for fd := range c.links {
				write("7/fd/"+fd, "")
			}
			if c.stat != "" {
				write("7/stat", c.stat)
			}
			if c.tcp != "" {
				write("net/tcp", c.tcp)
			}
			got, err := procListeners(proc, func(p string) (string, error) {
				if !strings.HasPrefix(p, filepath.Join(proc, "7", "fd")) {
					t.Errorf("read %s", p)
				}
				switch l := c.links[filepath.Base(p)].(type) {
				case error:
					return "", &fs.PathError{Op: "readlink", Path: p, Err: l}
				case string:
					return l, nil
				}
				return "", fs.ErrInvalid
			}, []int{7})
			if (err != nil) != c.fails || !slices.Equal(got, c.want) {
				t.Errorf("listeners %q, %v; want %q, an error %v", got, err, c.want, c.fails)
			}
		})
	}
}

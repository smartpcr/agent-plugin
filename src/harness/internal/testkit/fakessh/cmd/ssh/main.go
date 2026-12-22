// Command ssh is the test kit's fake OpenSSH client (service:fake-ssh, TC-14):
// it takes ssh's command line, ignores the options, and runs the remote command
// itself. The helper command runs the helper in this process over the fake's
// own standard streams, so a test drives the real host side -- subprocess,
// pipes, yamux, JSON-RPC -- without a network or an sshd. It is never shipped.
//
// FAKE_SSH_* variables steer it (see package fakessh). `ssh fake-echo` is the
// terminal program of the scenarios; `ssh fake-hold FILE` runs until stopped,
// counting in FILE every 20ms so a test can see that it was stopped; ssh
// fake-lock LOCK MARK holds LOCK's kernel lock until killed. With
// FAKE_SSH_ROOT set, other remote lines run in a small shell over that directory.
// Like dsh, it serves the sandbox launch stage first, so the in-process helper
// confines a bounded start with this binary as its stage.
package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/helper"
)

func main() {
	if code, ok := launch.ServeIfAsked(os.Args[1:], os.Stderr); ok {
		os.Exit(code)
	}
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) > 0 && args[0] == "fake-echo" {
		return echo()
	}
	if len(args) > 2 && args[0] == "fake-lock" {
		return lockAndWait(args[1], args[2])
	}
	if len(args) > 1 && args[0] == "fake-hold" {
		return hold(args[1])
	}
	if v := os.Getenv("FAKE_SSH_HOLD"); v != "" {
		waitWhile(v)
	}
	record("start")
	defer record("exit")
	if msg := os.Getenv("FAKE_SSH_REFUSE"); msg != "" {
		fmt.Fprintln(os.Stderr, msg)
		return 255
	}
	_, remote, ok := split(args)
	if !ok {
		fmt.Fprintln(os.Stderr, "fake ssh: usage: ssh [options] [--] host command")
		return 255
	}
	words := fields(remote)
	if len(words) >= 2 && words[1] == ssh.HelperMode {
		return serve(words)
	}
	if root := os.Getenv("FAKE_SSH_ROOT"); root != "" {
		return shell(root, words)
	}
	fmt.Fprintf(os.Stderr, "fake ssh: unknown remote command %q\n", remote)
	return 127
}

// split finds the destination and the remote command after ssh's options.
func split(args []string) (host, remote string, ok bool) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			if i+1 >= len(args) {
				return "", "", false
			}
			return args[i+1], strings.Join(args[i+2:], " "), true
		case a == "-o" || a == "-e" || a == "-p" || a == "-l" || a == "-i" || a == "-F":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return a, strings.Join(args[i+1:], " "), true
		}
	}
	return "", "", false
}

// fields splits a POSIX shell line of single-quoted and bare words.
func fields(s string) []string {
	var out []string
	var b strings.Builder
	in, word := false, false
	for _, r := range s {
		switch {
		case r == '\'':
			in, word = !in, true
		case !in && (r == ' ' || r == '\t'):
			if word {
				out = append(out, b.String())
				b.Reset()
				word = false
			}
		default:
			b.WriteRune(r)
			word = true
		}
	}
	if word {
		out = append(out, b.String())
	}
	return out
}

// serve runs the helper over the fake's standard streams.
func serve(words []string) int {
	o := helper.Options{}
	for i := 2; i+1 < len(words); i++ {
		switch words[i] {
		case "--workspace":
			o.Workspace = words[i+1]
		case "--locks":
			// Under the stand-in for the remote's /, as the install lines run.
			o.Locks = words[i+1]
			if root := os.Getenv("FAKE_SSH_ROOT"); root != "" {
				o.Locks = filepath.Join(root, filepath.FromSlash(words[i+1]))
			}
		}
	}
	if v := os.Getenv("FAKE_SSH_PROTOCOL"); v != "" {
		o.Protocol, _ = strconv.Atoi(v)
	}
	o.Digest = os.Getenv("FAKE_SSH_DIGEST")
	o.NoWatch = os.Getenv("FAKE_SSH_NO_WATCH") != ""
	o.NoWatchMethod = os.Getenv("FAKE_SSH_OLD_HELPER") != ""
	if v := os.Getenv("FAKE_SSH_STOP_FAULT"); v != "" {
		o.StopFault = errors.New(v)
	}
	// FAKE_SSH_LOCKS stands for the account's default when no --locks is named.
	if v := os.Getenv("FAKE_SSH_LOCKS"); v != "" && o.Locks == "" {
		o.Locks = v
	}
	// Cleanup receipts go where the test says, never into the real home.
	o.Receipts = os.Getenv("FAKE_SSH_RECEIPTS")
	if o.Receipts == "" {
		o.Receipts = "-"
	}
	if o.Digest == "" {
		// The digest of the "installed" helper when the path names a file.
		if d, err := ssh.FileDigest(words[0]); err == nil {
			o.Digest = d
		}
	}
	var out io.WriteCloser = os.Stdout
	if v := os.Getenv("FAKE_SSH_EXIT_AFTER"); v != "" {
		n, _ := strconv.ParseInt(v, 10, 64)
		out = &cutoff{w: os.Stdout, left: n}
	}
	if v := os.Getenv("FAKE_SSH_DROP"); v != "" {
		g := &gate{w: out}
		out = g
		go dropOn(v, g)
	}
	if err := helper.Serve(context.Background(), helper.Pipe(os.Stdin, out), o); err != nil {
		fmt.Fprintln(os.Stderr, "fake ssh: helper:", err)
		return 1
	}
	return 0
}

// cutoff passes the first left bytes, then ends the process as a dropped
// connection does: abruptly, with ssh's 255.
type cutoff struct {
	mu   sync.Mutex
	w    io.WriteCloser
	left int64
}

func (c *cutoff) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if int64(len(b)) < c.left {
		c.left -= int64(len(b))
		return c.w.Write(b)
	}
	_, _ = c.w.Write(b[:c.left])
	record("cut")
	record("exit")
	os.Exit(255)
	return 0, nil
}

func (c *cutoff) Close() error { return c.w.Close() }

// gate passes writes through until dropOn shuts it for good.
type gate struct {
	mu sync.Mutex
	w  io.WriteCloser
}

func (g *gate) Write(b []byte) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.w.Write(b)
}

func (g *gate) Close() error { return g.w.Close() }

// shut blocks every later write, so nothing more reaches the host.
func (g *gate) shut() { g.mu.Lock() }

// dropOn ends the process as a dropped connection once it removed the file
// path; only one fake wins the removal, so the redial is served. The output is
// shut before "cut" is recorded: a test that saw the cut knows no reply was
// served after it, so the next call cannot succeed on the dropped connection.
func dropOn(path string, out *gate) {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for range tick.C {
		if os.Remove(path) == nil {
			out.shut()
			record("cut")
			record("exit")
			os.Exit(255)
		}
	}
}

// waitWhile waits, at most a minute, while the file path exists: a remote not
// reachable yet, so a test can order what happens before a redial is served.
func waitWhile(path string) {
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return
		}
	}
}

// record appends one line to FAKE_SSH_RECORD.
func record(event string) {
	path := os.Getenv("FAKE_SSH_RECORD")
	if path == "" {
		return
	}
	f, err := os.OpenFile(filepath.Clean(path), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %d\n", event, os.Getpid())
}

// echo is the terminal program of the scenarios: each line comes back as
// "echo: <line>" until "exit".
func echo() int {
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "exit" {
			fmt.Print("bye\r\n")
			return 0
		}
		fmt.Printf("echo: %s\r\n", line)
	}
	return 0
}

// hold says ready, then writes a rising count to path until it is stopped or a
// minute passes.
// lockAndWait takes the kernel lock on path (fsx.Lock), writes mark and waits
// to be killed: a lock holder that dies.
func lockAndWait(path, mark string) int {
	l, err := fsx.Lock(context.Background(), path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer l.Unlock()
	if err := os.WriteFile(mark, nil, 0o600); err != nil {
		return 1
	}
	time.Sleep(time.Minute)
	return 0
}

// hold appends a count to path every 20ms until stopped. It says "ready" only
// once the first count is written, and appends rather than rewrites, so a kill
// at any instruction never leaves the file empty (as #608 for the tree test).
func hold(path string) int {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer f.Close()
	for i := 0; i < 3000; i++ {
		_, _ = f.WriteString(strconv.Itoa(i) + "\n")
		if i == 0 {
			fmt.Println("ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	return 0
}

// shell runs the remote lines `dsh ssh install` sends against root, which stands
// for the remote's /: `A && B` lists of `A || B` choices of uname, mkdir -p,
// cat > FILE (cut to FAKE_SSH_TRUNCATE bytes when set), chmod, rm -f, mv -f and
// sha256sum, with 2>/dev/null ignored. A command word named in FAKE_SSH_STALL
// (comma separated) hangs instead, as a remote that stopped answering.
func shell(root string, words []string) int {
	at := func(p string) string { return filepath.Join(root, filepath.FromSlash(p)) }
	var step func(w []string) int
	step = func(w []string) int {
		for i, x := range w {
			if x == "||" {
				if step(w[:i]) == 0 {
					return 0
				}
				return step(w[i+1:])
			}
		}
		w = slices.DeleteFunc(slices.Clone(w), func(x string) bool { return x == "2>/dev/null" })
		if len(w) > 0 && slices.Contains(strings.Split(os.Getenv("FAKE_SSH_STALL"), ","), w[0]) {
			if addr := os.Getenv("FAKE_SSH_STALL_NOTIFY"); addr != "" {
				if c, err := net.Dial("tcp", addr); err == nil {
					_, _ = io.WriteString(c, w[0]+"\n")
					_ = c.Close()
				}
			}
			time.Sleep(time.Hour)
		}
		var err error
		switch {
		case slices.Equal(w, []string{"uname", "-s", "-m"}):
			u := os.Getenv("FAKE_SSH_UNAME")
			if u == "" {
				u = "Linux x86_64"
			}
			fmt.Println(u)
		case len(w) == 3 && w[0] == "mkdir" && w[1] == "-p":
			err = os.MkdirAll(at(w[2]), 0o755)
		case len(w) == 3 && w[0] == "cat" && w[1] == ">":
			var b []byte
			if b, err = io.ReadAll(os.Stdin); err == nil {
				if n, _ := strconv.Atoi(os.Getenv("FAKE_SSH_TRUNCATE")); n > 0 && n < len(b) {
					b = b[:n]
				}
				err = os.WriteFile(at(w[2]), b, 0o600)
			}
		case len(w) == 3 && w[0] == "chmod":
			err = os.Chmod(at(w[2]), 0o700)
		case len(w) == 3 && w[0] == "rm" && w[1] == "-f":
			if err = os.Remove(at(w[2])); os.IsNotExist(err) {
				err = nil
			}
		case len(w) == 4 && w[0] == "mv" && w[1] == "-f":
			err = os.Rename(at(w[2]), at(w[3]))
		case len(w) == 2 && w[0] == "sha256sum":
			var b []byte
			if b, err = os.ReadFile(at(w[1])); err == nil {
				fmt.Printf("%x  %s\n", sha256.Sum256(b), w[1])
			}
		default:
			fmt.Fprintf(os.Stderr, "sh: %q: not found\n", strings.Join(w, " "))
			return 127
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	start := 0
	for i := 0; i <= len(words); i++ {
		if i == len(words) || words[i] == "&&" {
			if code := step(words[start:i]); code != 0 {
				return code
			}
			start = i + 1
		}
	}
	return 0
}

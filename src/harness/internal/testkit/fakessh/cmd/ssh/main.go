// Command ssh is the test kit's fake OpenSSH client (service:fake-ssh, TC-14):
// it takes ssh's command line, ignores the options, and runs the remote command
// itself. The helper command runs the helper in this process over the fake's
// own standard streams, so a test drives the real host side -- subprocess,
// pipes, yamux, JSON-RPC -- without a network or an sshd. It is never shipped.
//
// FAKE_SSH_* variables steer it (see package fakessh). `ssh fake-echo` is the
// terminal program of the scenarios.
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh/helper"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) > 0 && args[0] == "fake-echo" {
		return echo()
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
		if words[i] == "--workspace" {
			o.Workspace = words[i+1]
		}
	}
	if v := os.Getenv("FAKE_SSH_PROTOCOL"); v != "" {
		o.Protocol, _ = strconv.Atoi(v)
	}
	o.Digest = os.Getenv("FAKE_SSH_DIGEST")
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

//go:build scenario

package scenarios

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// xfRequester is a request to a code host and the program whose process sent it, ""
// when that could not be read.
type xfRequester struct{ program, host string }

// xfFront is a forwarding proxy before the recording one, whose capture does not name
// the process of a request. It reads from the system which program holds the
// connection of each request before it passes the request on, and changes nothing.
type xfFront struct {
	addr string // http://127.0.0.1:port

	mu    sync.Mutex
	asked []xfRequester
}

// newXFFront starts a front of the proxy at upstream, http://host:port.
func newXFFront(t *testing.T, upstream string) *xfFront {
	t.Helper()
	up, err := url.Parse(upstream)
	if err != nil || up.Scheme != "http" || up.Port() == "" || up.User != nil {
		t.Fatalf("the proxy %q is not http://host:port: %v", upstream, err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	f := &xfFront{addr: "http://" + ln.Addr().String()}
	plain := &httputil.ReverseProxy{
		Rewrite:   func(*httputil.ProxyRequest) {},
		Transport: &http.Transport{Proxy: http.ProxyURL(up)},
	}
	srv := &http.Server{ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u := (&url.URL{Scheme: "https", Host: r.Host}); len(xfHostsAsked([]*url.URL{u}, "github.com", "gitlab.com")) != 0 {
			program, err := xfPeer(r.RemoteAddr, ln.Addr().String())
			if err != nil {
				t.Logf("the program that asked %s: %v", r.Host, err)
			}
			f.mu.Lock()
			f.asked = append(f.asked, xfRequester{program, u.Hostname()})
			f.mu.Unlock()
		}
		if r.Method != http.MethodConnect {
			plain.ServeHTTP(w, r)
			return
		}
		if err := xfTunnel(w, r, up.Host); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
		}
	})}
	served := make(chan struct{})
	go func() { defer close(served); _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close(); <-served })
	return f
}

// xfTunnel hands the connection of a CONNECT request to the proxy at upstream, which
// answers it. An error is one from before the connection was taken over.
func xfTunnel(w http.ResponseWriter, r *http.Request, upstream string) error {
	up, err := (&net.Dialer{Timeout: 30 * time.Second}).DialContext(r.Context(), "tcp", upstream)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(up, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", r.Host, r.Host); err != nil {
		return errors.Join(err, up.Close())
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		return errors.Join(errors.New("the connection cannot be taken over"), up.Close())
	}
	down, buffered, err := hijacker.Hijack()
	if err != nil {
		return errors.Join(err, up.Close())
	}
	go xfPipe(up, buffered.Reader, down)
	go xfPipe(down, bufio.NewReader(up), up)
	return nil
}

// xfPipe copies from to to, then closes both ends of the tunnel.
func xfPipe(to net.Conn, from *bufio.Reader, source net.Conn) {
	_, _ = io.Copy(to, from)
	_, _ = to.Close(), source.Close()
}

// since are the requests to a code host after the first n.
func (f *xfFront) since(n int) []xfRequester {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked[n:])
}

// xfProgram is the name of a program's file without .exe, in lower case.
func xfProgram(path string) string {
	return strings.TrimSuffix(strings.ToLower(filepath.Base(strings.TrimSuffix(path, " (deleted)"))), ".exe")
}

// xfDirect are the requests that the program bin sent itself. One whose program could
// not be read is among them, since it may be bin's.
func xfDirect(asked []xfRequester, bin string) []string {
	var out []string
	for _, r := range asked {
		if r.program == "" || r.program == xfProgram(bin) {
			out = append(out, fmt.Sprintf("%s by %q", r.host, r.program))
		}
	}
	return out
}

// xfPrograms are the programs of asked, each once.
func xfPrograms(asked []xfRequester) []string {
	var out []string
	for _, r := range asked {
		out = append(out, r.program)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// xfPeer is the program holding the client's end, at client, of a connection to the
// listener at server. The connection has to be open, so that its process still runs.
func xfPeer(client, server string) (string, error) {
	_, from, err := net.SplitHostPort(client)
	if err != nil {
		return "", err
	}
	_, to, err := net.SplitHostPort(server)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		return xfPeerWindows(from, to)
	}
	return xfPeerLinux(from, to)
}

func xfPeerLinux(from, to string) (string, error) {
	hex := func(port string) string { n, _ := strconv.Atoi(port); return fmt.Sprintf(":%04X", n) }
	var inode string
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		raw, err := os.ReadFile(table)
		if err != nil {
			continue // a system without IPv6 has no tcp6
		}
		for line := range strings.Lines(string(raw)) {
			if c := strings.Fields(line); len(c) > 9 && strings.HasSuffix(c[1], hex(from)) && strings.HasSuffix(c[2], hex(to)) {
				inode = c[9]
			}
		}
	}
	if inode == "" {
		return "", fmt.Errorf("no socket from port %s to %s", from, to)
	}
	files, err := filepath.Glob("/proc/[0-9]*/fd/*")
	if err != nil {
		return "", err
	}
	for _, fd := range files {
		if to, err := os.Readlink(fd); err == nil && to == "socket:["+inode+"]" {
			exe, err := os.Readlink(filepath.Join(filepath.Dir(filepath.Dir(fd)), "exe"))
			return xfProgram(exe), err
		}
	}
	return "", fmt.Errorf("no process holds socket %s", inode)
}

func xfPeerWindows(from, to string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "netstat", "-ano", "-p", "TCP").Output()
	if err != nil {
		return "", err
	}
	for line := range strings.Lines(string(out)) {
		c := strings.Fields(line)
		if len(c) < 5 || !strings.HasSuffix(c[1], ":"+from) || !strings.HasSuffix(c[2], ":"+to) {
			continue
		}
		out, err := exec.CommandContext(ctx, "tasklist", "/FI", "PID eq "+c[len(c)-1], "/FO", "CSV", "/NH").Output()
		if err != nil {
			return "", err
		}
		name, _, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(string(out)), `"`), `"`)
		if !ok {
			return "", fmt.Errorf("no process %s: %s", c[len(c)-1], out)
		}
		return xfProgram(name), nil
	}
	return "", fmt.Errorf("no connection from port %s to %s", from, to)
}

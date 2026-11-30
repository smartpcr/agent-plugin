//go:build e2e

package e2e

// The Stage 5.10 suite's own egress capture, apart from the recording proxy: the
// proxy sees only the traffic a process sends through it, so while the bridged
// run goes the suite samples the system's TCP table and keeps every connection
// to a non-loopback address held by a process of the run's tree (this test's
// descendants: the go tool, the scenario, dsh, the claude child, Chromium and
// the recorder). Only the recorder may hold one, and only to an address of the
// model route's allowed hosts; a connection of any other process went around
// the proxy. A connection that opens and closes between two samples is missed;
// the sampling interval bounds that.

import (
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const s510Interval = 50 * time.Millisecond

type s510Proc struct {
	parent uint32
	exe    string
}

type s510Sock struct {
	pid, state uint32
	remote     netip.AddrPort
}

// s510Conn is one off-loopback connection the capture saw.
type s510Conn struct {
	pid    uint32
	exe    string
	remote netip.AddrPort
}

type s510Capture struct {
	stop, done chan struct{}
	mu         sync.Mutex
	tree       map[uint32]string // pid -> image name, once seen in the tree
	conns      map[s510Conn]bool
	samples    int
	err        error
}

// s510StartCapture samples every s510Interval until Stop, the tree rooted at root.
func s510StartCapture(root uint32) (*s510Capture, error) {
	c := &s510Capture{stop: make(chan struct{}), done: make(chan struct{}), tree: map[uint32]string{root: ""}, conns: map[s510Conn]bool{}}
	if err := c.sample(); err != nil {
		return nil, fmt.Errorf("the egress capture cannot read the process or TCP table: %w", err)
	}
	go func() {
		defer close(c.done)
		t := time.NewTicker(s510Interval)
		defer t.Stop()
		for {
			select {
			case <-c.stop:
				_ = c.sample()
				return
			case <-t.C:
				if err := c.sample(); err != nil {
					c.mu.Lock()
					c.err = err
					c.mu.Unlock()
					return
				}
			}
		}
	}()
	return c, nil
}

// sample grows the tree from the process table, then records the tree's
// off-loopback connections. A pid whose image name changed was reused by
// another process and leaves the tree.
func (c *s510Capture) sample() error {
	procs, err := s510Procs()
	if err != nil {
		return err
	}
	socks, err := s510TCP()
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.samples++
	for pid, name := range c.tree {
		if p, ok := procs[pid]; ok && name != "" && p.exe != name {
			delete(c.tree, pid)
		} else if ok && name == "" {
			c.tree[pid] = p.exe
		}
	}
	for grew := true; grew; {
		grew = false
		for pid, p := range procs {
			if _, in := c.tree[pid]; in || pid == 0 || pid == p.parent {
				continue
			}
			if _, in := c.tree[p.parent]; in {
				c.tree[pid], grew = p.exe, true
			}
		}
	}
	for _, s := range socks {
		name, in := c.tree[s.pid]
		a := s.remote.Addr()
		if !in || !a.IsValid() || a.IsUnspecified() || a.IsLoopback() {
			continue
		}
		c.conns[s510Conn{pid: s.pid, exe: name, remote: s.remote}] = true
	}
	return nil
}

// Stop ends the capture and returns what it saw, ordered.
func (c *s510Capture) Stop() ([]s510Conn, int, error) {
	close(c.stop)
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]s510Conn, 0, len(c.conns))
	for k := range c.conns {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].exe != out[j].exe {
			return out[i].exe < out[j].exe
		}
		return out[i].remote.String() < out[j].remote.String()
	})
	return out, c.samples, c.err
}

// s510Resolve is every address the allowed hosts resolve to; a "*.suffix"
// entry names no one host and resolves to nothing.
func s510Resolve(hosts []string, into map[netip.Addr]bool) {
	for _, h := range hosts {
		if strings.HasPrefix(h, "*.") {
			continue
		}
		addrs, err := net.LookupHost(h)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ip, err := netip.ParseAddr(a); err == nil {
				into[ip.Unmap()] = true
			}
		}
	}
}

// s510Judge is the capture's verdict: no connection by a process other than
// the recorder (image name recorder, matched without extension and case), the
// recorder seen reaching out at least once, and, when every allowed host is a
// plain name, every recorder connection to one of their addresses.
func s510Judge(conns []s510Conn, recorder string, hosts []string, addrs map[netip.Addr]bool) []string {
	base := func(exe string) string {
		exe = strings.ToLower(filepath.Base(exe))
		return strings.TrimSuffix(exe, ".exe")
	}
	plain := !slices.ContainsFunc(hosts, func(h string) bool { return strings.HasPrefix(h, "*.") })
	var problems []string
	seen := false
	for _, c := range conns {
		switch {
		case base(c.exe) != base(recorder):
			problems = append(problems, fmt.Sprintf("%s (pid %d) connected to %s directly, around the recording proxy", c.exe, c.pid, c.remote))
		case plain && !addrs[c.remote.Addr()]:
			problems = append(problems, fmt.Sprintf("the recorder connected to %s, an address of none of %v", c.remote, hosts))
		default:
			seen = true
		}
	}
	if !seen {
		problems = append(problems, "the capture saw no connection of the recorder to the model route: it did not observe the run's egress")
	}
	return problems
}

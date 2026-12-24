package hooks

import (
	"bytes"
	"sync"
)

// reportRoom bounds what the shell's reports may add to a stream. A line with
// thousands of missing commands outgrows it, and then fails as oversize.
const reportRoom = 64 << 10

// capture keeps one output stream of a hook and calls over once, at the first of
// the hook's bytes past bound. What bash reports under name is counted apart.
type capture struct {
	bound int
	name  string
	over  func()

	mu       sync.Mutex
	buf      []byte
	seen     int // the bytes of buf already counted
	hook     int // the hook's own among them
	reports  int
	exceeded bool
}

// Write never fails: once the stream is over its bound the rest is dropped while
// the process is stopped.
func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for rest := p; len(rest) > 0 && !c.exceeded; {
		// In pieces, so one large write does not grow the buffer past the bound.
		n := min(len(rest), 4096)
		c.buf, rest = append(c.buf, rest[:n]...), rest[n:]
		c.count()
		if c.hook > c.bound || c.reports > reportRoom {
			c.exceeded = true
			c.over()
		}
	}
	return len(p), nil
}

// count judges the new bytes. A tail that may be the start of name waits for the
// next write, and a report for the end of its line.
func (c *capture) count() {
	name := []byte(c.name)
	for {
		rest := c.buf[c.seen:]
		i := -1
		if c.name != "" {
			i = bytes.Index(rest, name)
		}
		if i < 0 {
			held := min(len(rest), max(len(name)-1, 0))
			for held > 0 && !bytes.HasPrefix(name, rest[len(rest)-held:]) {
				held--
			}
			c.took(len(rest)-held, len(rest)-held)
			return
		}
		c.took(i, i)
		after := rest[i+len(name):]
		if len(after) == 0 {
			return
		}
		if after[0] != '!' {
			// A message of bash itself, which is shown under that name.
			c.took(len(name), len("bash"))
			continue
		}
		end := bytes.IndexByte(after, '\n')
		if end < 0 {
			if len(after) > reportRoom {
				c.reports += len(after)
			}
			return
		}
		c.reports += len(name) + end + 1
		c.took(len(name)+end+1, 0)
	}
}

func (c *capture) took(n, hook int) {
	c.seen += n
	c.hook += hook
}

// done is the stream once the process has ended, and whether it outgrew its bound.
func (c *capture) done() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return bytes.Clone(c.buf), c.exceeded || c.hook+len(c.buf)-c.seen > c.bound
}

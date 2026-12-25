package hooks

import (
	"strings"
	"testing"
)

// Only the hook's bytes count, however the stream is cut into writes: a report of
// the shell is free, and its name in a message counts as the word it is shown as.
func TestCaptureCountsTheHooksBytes(t *testing.T) {
	const name = "dsh-hook-ABC"
	for _, c := range []struct {
		in    string
		hooks int
	}{
		{"plain", 5},
		{"dsh-hook-AB", 11},
		{"text" + name + "!own\n", 4},
		{name + "!lost\n" + name + ": line 1: x\n" + name + "!last x\n", len("bash: line 1: x\n")},
	} {
		for _, step := range []int{1, 7, len(c.in)} {
			for _, bound := range []int{c.hooks, c.hooks - 1} {
				stopped := 0
				w := &capture{bound: bound, name: name, over: func() { stopped++ }}
				for rest := c.in; rest != ""; {
					n := min(step, len(rest))
					if _, err := w.Write([]byte(rest[:n])); err != nil {
						t.Fatal(err)
					}
					rest = rest[n:]
				}
				got, over := w.done()
				if over != (bound < c.hooks) || stopped > 1 || !over && string(got) != c.in {
					t.Errorf("%q by %d, bound %d: over %v, stopped %d times, kept %q", c.in, step, bound, over, stopped, got)
				}
			}
		}
	}
}

// Past the bound a flood is dropped, and reports have a bound of their own.
func TestCaptureKeepsNoFlood(t *testing.T) {
	for name, in := range map[string]string{"the hook's": strings.Repeat("x", 1<<20), "reports": strings.Repeat("N!lost\n", 1<<18), "one report": "N!" + strings.Repeat("x", 1<<20)} {
		stopped := 0
		w := &capture{bound: 100, name: "N", over: func() { stopped++ }}
		if n, err := w.Write([]byte(in)); n != len(in) || err != nil {
			t.Fatal(n, err)
		}
		if got, over := w.done(); !over || stopped != 1 || len(got) > 2*reportRoom {
			t.Errorf("%s: over %v, stopped %d times, kept %d bytes", name, over, stopped, len(got))
		}
	}
}

//go:build scenario

package scenarios

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// closerFunc is an io.Closer standing in for a recorded page.
type closerFunc func() error

func (f closerFunc) Close() error { return f() }

// The driver's cleanup closes every page newest first while its context is
// still live (testing has cancelled t.Context by then), and a recording fault
// of any page fails the scenario instead of passing on incomplete evidence.
func TestChromiumCleanupReportsRecordingFaults(t *testing.T) {
	var order, failures []string
	live := true
	t.Run("scenario", func(t *testing.T) {
		c := chromiumOn(t, "")
		c.fail = func(format string, args ...any) { failures = append(failures, fmt.Sprintf(format, args...)) }
		page := func(name string, err error) closerFunc {
			return func() error {
				live = live && c.ctx.Err() == nil
				order = append(order, name)
				return err
			}
		}
		c.opened = append(c.opened,
			page("normal", nil),
			page("tab", errors.New("the final drain of the page failed: context canceled")),
			page("private", errors.New("browser: stop: broken pipe")))
	})
	if got := strings.Join(order, ","); got != "private,tab,normal" {
		t.Errorf("cleanup closed %s, want private,tab,normal", got)
	}
	if !live {
		t.Errorf("a page was closed after the driver's context ended: its drain could not run")
	}
	if len(failures) != 1 || !strings.Contains(failures[0], "final drain") || !strings.Contains(failures[0], "broken pipe") {
		t.Errorf("cleanup reported %q, want one failure naming both faults", failures)
	}
}

// A driver whose pages all close cleanly reports nothing.
func TestChromiumCleanupPassesCleanPages(t *testing.T) {
	var failures []string
	t.Run("scenario", func(t *testing.T) {
		c := chromiumOn(t, "")
		c.fail = func(format string, args ...any) { failures = append(failures, fmt.Sprintf(format, args...)) }
		c.opened = append(c.opened, closerFunc(func() error { return nil }))
	})
	if len(failures) != 0 {
		t.Errorf("clean pages reported %q", failures)
	}
}

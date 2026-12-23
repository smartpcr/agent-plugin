package web

import (
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hostlaunch "github.com/smartpcr/agent-plugin/src/harness/internal/host/launch"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
)

// maxLaunchBase is the longest temp base a launch home may sit under. dsh web
// binds <base>/dl<r>/home/run/web-<12 hex>.sock: separator 1, "dl" 2, <r> at most
// 10 (os.MkdirTemp's uint32 suffix), "/home/run/web-" 14, 12 hex and ".sock" 5,
// so len(base)+44 bytes, and Go refuses an AF_UNIX path of 108 bytes or more
// (sun_path needs its NUL).
const maxLaunchBase = 63

// checkLaunchBase refuses a base whose worst-case socket path passes 107 bytes.
func checkLaunchBase(base string) error {
	if len(base) > maxLaunchBase {
		return fmt.Errorf("launch home: temp base %s is %d bytes, over the %d that keep dsh web's socket path within 107 bytes", base, len(base), maxLaunchBase)
	}
	return nil
}

// shortLaunchHome makes a created, checked home (as temphome.New makes one) in a
// fresh directory directly under base, so the socket dsh web binds in its run
// directory stays within the AF_UNIX path limit under a long TMP. The caller
// removes filepath.Dir(home).
func shortLaunchHome(base string) (string, error) {
	if err := checkLaunchBase(base); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(base, "dl")
	if err != nil {
		return "", err
	}
	root := filepath.Join(dir, "home")
	if err := home.Ensure(home.New(root)); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return root, nil
}

// removeTries and removeGap are temphome's retry: 40 tries 50 ms apart.
const (
	removeTries = 40
	removeGap   = 50 * time.Millisecond
)

// removeLaunchHome removes the directory shortLaunchHome made, with temphome's
// retry (Windows releases a stopped process's handles shortly after it is gone),
// and fails the test when it survives. The handles belong to another process,
// so no in-process signal says they are gone: each try after the first waits
// for the next tick, as procwait.Poll does.
func removeLaunchHome(t testing.TB, dir string) {
	t.Helper()
	tick := time.NewTicker(removeGap)
	defer tick.Stop()
	var err error
	for i := range removeTries {
		if i > 0 {
			<-tick.C
		}
		if err = os.RemoveAll(dir); err == nil {
			break
		}
	}
	if err != nil {
		t.Errorf("launch home: removing %s: %v", dir, err)
		return
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("launch home: %s survives the test (%v)", dir, err)
	}
}

// TestLaunchHomeKeepsTheSocketShortUnderALongTemp: the home TestBudgetLaunchToURL
// starts dsh web on keeps its socket path within 107 bytes at the 63-byte bound,
// refuses a longer base before making anything, and binds under the runner's temp
// directory.
func TestLaunchHomeKeepsTheSocketShortUnderALongTemp(t *testing.T) {
	const origin = "http://127.0.0.1:0"

	t.Run("63-byte base", func(t *testing.T) {
		base := strings.Repeat("x", 63)
		if err := checkLaunchBase(base); err != nil {
			t.Fatalf("a 63-byte base is refused: %v", err)
		}
		sock := hostlaunch.PathsFor(filepath.Join(base, "dl4294967295", "home", "run"), origin).Socket
		if len(sock) != 107 {
			t.Errorf("worst-case socket %s is %d bytes, want 107", sock, len(sock))
		}
	})

	t.Run("64-byte base", func(t *testing.T) {
		base := strings.Repeat("x", 64)
		h, err := shortLaunchHome(base)
		if err == nil {
			t.Fatalf("a 64-byte base gave the home %s", h)
		}
		for _, n := range []string{"64", "63"} {
			if !strings.Contains(err.Error(), n) {
				t.Errorf("the error %q does not name %s", err, n)
			}
		}
		if _, serr := os.Stat(base); !errors.Is(serr, fs.ErrNotExist) {
			t.Errorf("the refused base %s was made (%v)", base, serr)
		}
	})

	t.Run("runner temp", func(t *testing.T) {
		base := os.TempDir()
		h, err := shortLaunchHome(base)
		if len(base) > maxLaunchBase {
			if err == nil {
				removeLaunchHome(t, filepath.Dir(h))
				t.Fatalf("the %d-byte temp %s gave the home %s", len(base), base, h)
			}
			if !strings.Contains(err.Error(), fmt.Sprint(len(base))) || !strings.Contains(err.Error(), "63") {
				t.Errorf("the error %q does not name %d and 63", err, len(base))
			}
			return
		}
		if err != nil {
			t.Fatalf("the %d-byte temp %s: %v", len(base), base, err)
		}
		t.Cleanup(func() { removeLaunchHome(t, filepath.Dir(h)) })
		run := home.New(h).Run()
		if fi, err := os.Stat(run); err != nil || !fi.IsDir() {
			t.Fatalf("the home's run directory %s: %v", run, err)
		}
		sock := hostlaunch.PathsFor(run, origin).Socket
		if len(sock) > 107 {
			t.Errorf("socket %s is %d bytes, over 107", sock, len(sock))
		}
		if filepath.Dir(sock) != run {
			t.Errorf("socket %s is not in the run directory %s", sock, run)
		}
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatalf("binding %s (%d bytes): %v", sock, len(sock), err)
		}
		// Registered after the home's removal, so it runs first: the socket is
		// closed before its directory goes.
		t.Cleanup(func() {
			if err := ln.Close(); err != nil {
				t.Errorf("closing %s: %v", sock, err)
			}
		})
	})
}

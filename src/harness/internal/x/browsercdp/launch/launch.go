// Package launch finds, starts, stops and sweeps the Chrome that x/browsercdp
// drives (DH-D-XCUA-2, C204, x-cua-browser-voice.md §6.1): the installed stable
// Chrome over --remote-debugging-pipe, never a port, on a private profile that
// is removed when it stops. It speaks no DevTools protocol; the provider does,
// over Chrome.Pipe.
package launch

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/media/browser"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

const (
	// stopGrace is the wait after the pipe closes, and again after the
	// terminate request, before the kill.
	stopGrace = 3 * time.Second
	// removeWithin bounds the removal of a profile: on Windows its files stay
	// open for a moment after the last process has gone.
	removeWithin = 10 * time.Second
	// stderrTail is how much of Chrome's standard error a failed start shows.
	stderrTail = 4 << 10
	// profilePrefix names a session's profile in a Root.
	profilePrefix = "p-"
)

// Find is the stable Chrome to start: path when it is set, else the first
// well-known place of an installed one that exists. It looks for no other
// browser and downloads nothing; with none it is browser/unavailable.
func Find(path string) (string, error) { return find(path, places(runtime.GOOS, os.Getenv)) }

func find(path string, places []string) (string, error) {
	if path != "" {
		if !filepath.IsAbs(path) {
			return "", browser.Unavailable(fmt.Sprintf("the configured Chrome path %q is not absolute", path))
		}
		if !isFile(path) {
			return "", browser.Unavailable(fmt.Sprintf("the configured Chrome path %q is not a file", path))
		}
		return path, nil
	}
	for _, p := range places {
		if isFile(p) {
			return p, nil
		}
	}
	return "", browser.Unavailable("stable Google Chrome is not installed (looked at " + strings.Join(places, ", ") + ")")
}

func isFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// places are the fixed places stable Chrome installs to on goos.
func places(goos string, getenv func(string) string) []string {
	switch goos {
	case "windows":
		var out []string
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if d := getenv(env); d != "" {
				out = append(out, filepath.Join(d, "Google", "Chrome", "Application", "chrome.exe"))
			}
		}
		return out
	case "darwin":
		return []string{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}
	}
	return []string{"/opt/google/chrome/chrome", "/usr/bin/google-chrome-stable", "/usr/bin/google-chrome"}
}

// Options say how to start one Chrome.
type Options struct {
	// Path is the Chrome binary (Find).
	Path string
	// Profiles is the directory the private profile is made in (Root.Dir).
	Profiles string
	// Env is the whole environment of the browser (subprocess.BuildEnv).
	Env subprocess.Env
	// Launch is the browser's launch plan.
	Launch sandbox.Launch
	// Headed shows the window.
	Headed bool
	// HostRules is --host-resolver-rules, for a test that serves its fixture
	// hosts on loopback. No configuration reaches it.
	HostRules string
}

// Args are Chrome's arguments, in order. There is never a debugging port, a
// remote-allow-origins or an unsafe debugging flag among them; ioPipes names the
// inherited pipe handles where the system has no descriptors 3 and 4 (Windows).
func Args(o Options, profile, ioPipes string) []string {
	args := []string{"--remote-debugging-pipe"}
	if ioPipes != "" {
		args = append(args, "--remote-debugging-io-pipes="+ioPipes)
	}
	args = append(args,
		"--user-data-dir="+profile,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-breakpad",
		"--disable-component-update",
		"--disable-default-apps",
		"--disable-extensions",
		"--disable-sync",
		"--password-store=basic",
		"--use-mock-keychain",
	)
	if !o.Headed {
		args = append(args, "--headless=new", "--hide-scrollbars", "--mute-audio")
	}
	if o.HostRules != "" {
		args = append(args, "--host-resolver-rules="+o.HostRules)
	}
	return append(args, "about:blank")
}

// Chrome is one started browser, its process tree and its profile.
type Chrome struct {
	proc    *subprocess.Process
	pipe    *pipe
	profile string
	stderr  *tail

	mu      sync.Mutex
	stopped bool
}

// Start makes a fresh owner-only profile and starts Chrome on it, in a tree the
// host owns. The browser outlives ctx, which bounds the start alone; Stop ends
// it. On an error nothing runs and the profile is gone.
func Start(ctx context.Context, o Options) (*Chrome, error) {
	profile := filepath.Join(o.Profiles, profilePrefix+strings.ToLower(rand.Text()))
	if err := home.EnsurePrivateDir(profile); err != nil {
		return nil, fmt.Errorf("launch: the profile: %w", err)
	}
	c, err := start(ctx, o, profile)
	if err != nil {
		return nil, errors.Join(err, removeAll(profile))
	}
	return c, nil
}

func start(ctx context.Context, o Options, profile string) (*Chrome, error) {
	childR, parentW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("launch: the command pipe: %w", err)
	}
	defer childR.Close()
	parentR, childW, err := os.Pipe()
	if err != nil {
		parentW.Close()
		return nil, fmt.Errorf("launch: the answer pipe: %w", err)
	}
	defer childW.Close()
	c := &Chrome{pipe: &pipe{r: parentR, w: parentW}, profile: profile, stderr: &tail{}}
	extra := []subprocess.Channel{{File: childR}, {File: childW}}
	ioPipes := ""
	if runtime.GOOS == "windows" {
		ioPipes = strconv.FormatUint(uint64(subprocess.ChildFD(extra, 0)), 10) + "," + strconv.FormatUint(uint64(subprocess.ChildFD(extra, 1)), 10)
	}
	c.proc, err = subprocess.Start(context.WithoutCancel(ctx), subprocess.Spec{
		Argv:   append([]string{o.Path}, Args(o, profile, ioPipes)...),
		Dir:    profile,
		Env:    o.Env,
		Stderr: c.stderr,
		Launch: o.Launch,
		Extra:  extra,
		Drain:  time.Second,
		// Chrome exits by itself when its debugging pipe closes.
		Stop: subprocess.StopPlan{Grace: stopGrace, Ask: func(context.Context) error { return c.pipe.Close() }},
	})
	if err != nil {
		c.pipe.Close()
		return nil, err
	}
	if err := writeOwner(profile, c.proc.Pid()); err != nil {
		return nil, errors.Join(err, c.proc.Stop(context.WithoutCancel(ctx), err))
	}
	return c, nil
}

// Pipe is the DevTools pipe: reads are the browser's messages, writes the
// commands. Closing it asks the browser to exit.
func (c *Chrome) Pipe() (io.ReadCloser, io.WriteCloser) { return c.pipe.r, c.pipe.w }

// Pid is the browser process.
func (c *Chrome) Pid() int { return c.proc.Pid() }

// Profile is the browser's private profile directory.
func (c *Chrome) Profile() string { return c.profile }

// Stderr is the end of what Chrome wrote to its standard error.
func (c *Chrome) Stderr() string { return c.stderr.String() }

// Stop closes the pipe, runs the stop ladder until every process of the tree
// has gone, then removes the profile. It is idempotent; after an error (an exit
// not confirmed, a profile not removed) a later call tries again.
func (c *Chrome) Stop(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return nil
	}
	c.pipe.Close()
	if err := c.proc.Stop(ctx, nil); err != nil {
		return fmt.Errorf("launch: Chrome (pid %d) was not seen to exit: %w", c.Pid(), err)
	}
	if err := removeAll(c.profile); err != nil {
		return fmt.Errorf("launch: the profile %s was not removed: %w", c.profile, err)
	}
	c.stopped = true
	return nil
}

// removeAll removes dir, trying again while the system still holds a file of it.
func removeAll(dir string) error {
	deadline := time.Now().Add(removeWithin)
	for {
		err := os.RemoveAll(dir)
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// pipe is the host's two ends, closed once.
type pipe struct {
	r, w *os.File
	once sync.Once
	err  error
}

func (p *pipe) Close() error {
	p.once.Do(func() { p.err = errors.Join(ignoreClosed(p.w.Close()), ignoreClosed(p.r.Close())) })
	return p.err
}

// ignoreClosed drops the error of an end the transport has already closed.
func ignoreClosed(err error) error {
	if errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
}

// tail keeps the last stderrTail bytes written to it.
type tail struct {
	mu  sync.Mutex
	buf []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if n := len(t.buf) - stderrTail; n > 0 {
		t.buf = append(t.buf[:0], t.buf[n:]...)
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

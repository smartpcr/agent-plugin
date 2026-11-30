//go:build scenario

package scenarios

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestFailedLaunchFailsLoudlyAndServingOneServes: a launch that cannot serve fails
// loudly, and one that can serve does, ending with the UI's first page requested
// with the launch token (areas/boot.md DH-E-BOOT-1; DH-D-BOOT-5, DH-D-BOOT-3).
// Executed in DH-S-22 (step 22.3) on Windows 11 and on Linux; authored in DH-S-6.
//
// Given the binary built from this checkout, an empty temporary home, profile web,
// a second program holding the HTTP port the profile uses and an overlay that
// gives one optional tool entry an invalid config value, when (1) dsh launches
// with the overlay while the port is held, (2) the port is released and it
// launches again, (3) the UI's first page is opened with the launch token in
// headless Chromium (internal/testkit/browser; the preflight runs first and fails
// the run without a browser) and
// (4) the termination signal is sent, then in (1) the process exits 78 within the
// start-up bound, standard error names the HTTP entry as required with the bind
// error, names the optional entry with the overlay's file, line and column and
// gives the diagnostic file's path, standard output is empty and no child process
// remains; in (2) it reaches readiness with one warning naming the optional entry;
// (3) succeeds; after (4) it exits 0 and the port is free. Cleanup: the port holder
// is stopped and the home deleted; a surviving process is killed with its output
// logged.
//
// Inputs: DSH_SCENARIO_BOOT1_LAYER is the overlay text over {port}, binding the web
// entry to {port} and giving one optional tool entry an invalid value;
// DSH_SCENARIO_BOOT1_HTTP and DSH_SCENARIO_BOOT1_OPTIONAL name the HTTP entry and
// that optional entry; DSH_SCENARIO_BOOT1_BOUND is the start-up bound (a Go
// duration); DSH_SCENARIO_BOOT1_CHILDREN is a shell command line over {pid} that
// prints the pids of {pid}'s live descendants, nothing when there are none.
//
//dsh:scenario DH-E-BOOT-1
func TestFailedLaunchFailsLoudlyAndServingOneServes(t *testing.T) {
	layerT := need(t, "DSH_SCENARIO_BOOT1_LAYER", "overlay over {port} with one invalid optional tool entry")
	httpEntry := need(t, "DSH_SCENARIO_BOOT1_HTTP", "name of the profile's HTTP entry")
	optional := need(t, "DSH_SCENARIO_BOOT1_OPTIONAL", "name of the optional entry the overlay breaks")
	bound, err := time.ParseDuration(need(t, "DSH_SCENARIO_BOOT1_BOUND", "start-up bound, a Go duration"))
	if err != nil {
		t.Fatalf("DSH_SCENARIO_BOOT1_BOUND: %v", err)
	}
	children := need(t, "DSH_SCENARIO_BOOT1_CHILDREN", "command printing {pid}'s live descendants")
	drive := newChromium(t)
	bin := dshBinary(t)
	dir := t.TempDir()
	root := filepath.Join(dir, "home")
	holder, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	port := strconv.Itoa(holder.Addr().(*net.TCPAddr).Port)
	overlay := filepath.Join(dir, "overlay.yml")
	if err := os.WriteFile(overlay, []byte(expand(layerT, map[string]string{"port": port})), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--home", root, "--layer", overlay, "web"}

	// (1) The port is held.
	host := startDsh(t, nil, bin, args...)
	pid := host.pid()
	if !host.await(bound) {
		t.Fatalf("the held-port launch did not exit within %s:\n%s", bound, host.Stderr.String())
	}
	if code := host.code(); code != 78 {
		t.Errorf("the held-port launch ended with exit %d after %s, want exit status 78", code, time.Since(host.Started))
	}
	text := host.Stderr.String()
	for _, want := range []string{httpEntry, "required", port, optional, overlay, root} {
		if !strings.Contains(text, want) {
			t.Errorf("standard error does not name %q:\n%s", want, text)
		}
	}
	if !regexp.MustCompile(regexp.QuoteMeta(overlay) + `:\d+:\d+`).MatchString(text) {
		t.Errorf("standard error gives no line and column in %s:\n%s", overlay, text)
	}
	if out := host.Stdout.String(); out != "" {
		t.Errorf("standard output is not empty:\n%s", out)
	}
	// The launcher owns the whole tree (cgroup, Job Object or process group), so a
	// leaked child is caught even after it was reparented away from the dead pid.
	treeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := host.Process.TreeGone(treeCtx); err != nil {
		t.Errorf("child processes remain after the failed launch: %v", err)
	}
	if out, _ := shell(t, expand(children, map[string]string{"pid": strconv.Itoa(pid)})); strings.TrimSpace(out) != "" {
		t.Errorf("child processes remain after the failed launch: %s", out)
	}

	// (2) The port is released.
	if err := holder.Close(); err != nil {
		t.Fatal(err)
	}
	// On a terminal of its own (the host prints a launch link only to a terminal,
	// never to a pipe) and with s19NoOpen, so it prints the link instead of
	// opening the system browser.
	host = startDshOnTerminal(t, nil, bin, append(args[:len(args)-1:len(args)-1], "--layer", writeLayer(t, s19NoOpen), "web")...)
	page := host.waitFor(t, bound, "readiness with a launch token", func(out string) string { return launchLink.FindString(plainText(out)) })
	warnings := 0
	for _, line := range strings.Split(plainText(host.Stderr.String()), "\n") {
		if strings.Contains(strings.ToLower(line), "warn") && strings.Contains(line, optional) {
			warnings++
		}
	}
	if warnings != 1 {
		t.Errorf("%d warnings name %s, want 1:\n%s", warnings, optional, host.Stderr.String())
	}

	// (3) The first page, opened in Chromium with the launch token.
	first := drive.step(t, "chromium", "open", page)
	if first.Status != http.StatusOK || !strings.Contains(drive.html(t), "<body") {
		t.Errorf("Chromium opening the first page: %d at %s", first.Status, first.URL)
	}

	// (4) The termination signal: SIGTERM on POSIX, closing the console on Windows.
	if err := terminate(t, host); err != nil {
		t.Fatalf("the termination signal: %v", err)
	}
	if !host.await(bound) {
		t.Fatalf("the host did not exit within %s of the termination signal", bound)
	}
	if code := host.code(); code != 0 {
		t.Errorf("after the termination signal the host ended with exit %d, want exit 0", code)
	}
	free, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%s", port))
	if err != nil {
		t.Errorf("port %s is not free after exit: %v", port, err)
	} else {
		t.Cleanup(func() { _ = free.Close() })
	}
}

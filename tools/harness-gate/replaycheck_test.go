package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeDsh writes a stand-in for the host's dsh that prints its arguments and
// environment and exits with code.
func fakeDsh(t *testing.T, name string, code int) string {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		p := filepath.Join(dir, name+".cmd")
		body := "@echo args: %*\r\n@set\r\n@exit /b " + string(rune('0'+code)) + "\r\n"
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := filepath.Join(dir, name)
	body := "#!/bin/sh\necho \"args: $*\"\nenv\nexit " + string(rune('0'+code)) + "\n"
	if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestReplayCheckRunsTheRehearsalKeyless is scenario "TOOLCHAIN-2 replay clause no
// longer OPEN" (Stage 1.2, K9): with ReplayCheck = replayCheckAt(root) the clause
// runs only the host-matching binary on the committed rehearsal scenario, with
// fresh homes and no model key, and reports its pass or its failure, never OPEN.
func TestReplayCheckRunsTheRehearsalKeyless(t *testing.T) {
	saved := ReplayCheck
	t.Cleanup(func() { ReplayCheck = saved })
	t.Setenv("ANTHROPIC_API_KEY", "planted-gate-key")
	t.Setenv("DEEPSEEK_API_KEY", "planted-gate-key")
	root := t.TempDir()
	ReplayCheck = replayCheckAt(root)
	cfg := &Config{}
	other := Artifact{GOOS: "plan9", GOARCH: "amd64", Path: filepath.Join(t.TempDir(), "absent-other")}

	ok := Artifact{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Path: fakeDsh(t, "dsh-ok", 0)}
	var out bytes.Buffer
	if err := cfg.replay(context.Background(), &out, []Artifact{other, ok}); err != nil {
		t.Fatalf("replay: %v\n%s", err, out.String())
	}
	text := out.String()
	want := filepath.Join(root, filepath.FromSlash(RehearsalReplayDir))
	for _, s := range []string{"args: headless --replay " + want, "replay of " + ok.Name() + " passed"} {
		if !strings.Contains(text, s) {
			t.Errorf("output lacks %q:\n%s", s, text)
		}
	}
	for _, s := range []string{"OPEN, not built", "planted-gate-key"} {
		if strings.Contains(text, s) {
			t.Errorf("output has %q:\n%s", s, text)
		}
	}
	for _, name := range replayHomes {
		line := lineOf(text, name+"=")
		if !strings.Contains(line, "harness-gate-replay-") {
			t.Errorf("%s is not a fresh directory: %q", name, line)
		}
	}

	bad := Artifact{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, Path: fakeDsh(t, "dsh-bad", 1)}
	out.Reset()
	err := cfg.replay(context.Background(), &out, []Artifact{bad, other})
	if err == nil || !strings.Contains(err.Error(), "replay of "+bad.Name()) || strings.Contains(out.String(), "OPEN, not built") {
		t.Errorf("replay of a failing binary = %v:\n%s", err, out.String())
	}
}

// lineOf is the first line of text that starts with prefix, case-insensitively
// (Windows prints its variable names as stored).
func lineOf(text, prefix string) string {
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(strings.ToUpper(l), strings.ToUpper(prefix)) {
			return l
		}
	}
	return ""
}

// TestReplayCheckStopsTheTree: the replay run is bounded with its whole process
// tree. A dsh that hangs past replayWithin fails, and one that exits 0 at once
// passes, each well before the descendant it leaves holding its output for a
// minute would exit, and that descendant is killed with it.
func TestReplayCheckStopsTheTree(t *testing.T) {
	saved := replayWithin
	t.Cleanup(func() { replayWithin = saved })
	// The descendant holds the output, writes marker after about three seconds
	// unless it was killed, and then holds the output for a minute.
	script := func(name, marker string, hang bool) string {
		p := filepath.Join(t.TempDir(), name)
		var body string
		if runtime.GOOS == "windows" {
			p += ".cmd"
			body = "@echo off\r\nstart /b \"\" cmd /c \"ping -n 4 127.0.0.1 >nul & echo alive>" + marker + " & ping -n 60 127.0.0.1\"\r\n"
			if hang {
				body += "ping -n 60 127.0.0.1 >nul\r\n"
			}
		} else {
			body = "#!/bin/sh\n(sleep 3; echo alive > '" + marker + "'; sleep 60) &\n"
			if hang {
				body += "sleep 60\n"
			}
		}
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// The exit's deadline is past the drain, so only the drain can end its wait.
	for name, hang := range map[string]bool{"hangs": true, "exits": false} {
		t.Run(name, func(t *testing.T) {
			replayWithin = 2 * time.Second
			if !hang {
				replayWithin = 40 * time.Second
			}
			var out bytes.Buffer
			marker := filepath.Join(t.TempDir(), "alive")
			start := time.Now()
			err := replayCheckAt(t.TempDir())(context.Background(), &out, script("dsh-"+name, marker, hang))
			if took := time.Since(start); took > 20*time.Second {
				t.Errorf("the check returned after %s; the descendant kept it waiting", took)
			}
			if hang != (err != nil) {
				t.Errorf("check of a dsh that %s = %v\n%s", name, err, out.String())
			}
			time.Sleep(time.Until(start.Add(6 * time.Second)))
			if _, err := os.Stat(marker); err == nil {
				t.Error("the descendant outlived the check")
			}
		})
	}
}

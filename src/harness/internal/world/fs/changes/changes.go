// Package changes records the files a turn changed (DH-D-FS-9, plan 24.4): a
// Git snapshot of the working directory when the turn starts and when it ends,
// both taken by the git binary through world/subprocess, and the paths that
// differ appended as the durable, log-only workspace/changes event.
//
// Git runs with a private repository (GIT_DIR, index and objects in a scratch
// directory of the turn), the working directory as its work tree, no system,
// global or repository configuration and no inherited GIT_* variable, so the
// user's repository is never written and nothing in it (hooks, fsmonitor,
// filter drivers) can run a program. The work tree's .gitignore files apply.
//
// Not yet built (iter-notes): line counts, hunks in a blob, the capture of
// files a tool changes and the manifest fallback without Git.
package changes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
)

// File is one changed path, relative to the working directory with forward
// slashes; Status is Git's: A added, M modified, D deleted, T type changed.
type File struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// Coverage says how the event's list was taken.
const (
	CoverageGit  = "git"
	CoverageNone = "none"
)

// Payload is workspace/changes: the files turn Turn changed in Dir.
type Payload struct {
	Turn     int    `json:"turn"`
	Dir      string `json:"dir"`
	Files    []File `json:"files"`
	Coverage string `json:"coverage"`
	// Reason says why Coverage is none.
	Reason string `json:"reason,omitempty"`
}

// ChangesType is the durable, log-only event of a turn's changed files.
var ChangesType = event.MustDefine(event.Default(), event.Spec[Payload]{Name: "workspace/changes", Version: 1,
	Validate: func(p Payload) error {
		if p.Turn < 1 || p.Dir == "" || (p.Coverage != CoverageGit && p.Coverage != CoverageNone) {
			return fmt.Errorf("workspace/changes: turn, dir and a coverage of git or none are required")
		}
		return nil
	}})

// Git runs the git binary at Path (absolute, as subprocess.Lookup returns).
type Git struct {
	Path    string
	Timeout time.Duration
}

// LookupGit finds git on the host's PATH.
func LookupGit() (Git, error) {
	p, err := subprocess.Lookup("git", subprocess.Env(os.Environ()))
	if err != nil {
		return Git{}, err
	}
	return Git{Path: p, Timeout: time.Minute}, nil
}

// run runs git in the private repository of scratch over the work tree dir.
func (g Git) run(ctx context.Context, scratch, dir string, args ...string) ([]byte, error) {
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{
		Deny: []string{"GIT_*"},
		Entries: []string{
			"GIT_DIR=" + filepath.Join(scratch, "git"),
			"GIT_WORK_TREE=" + dir,
			"GIT_INDEX_FILE=" + filepath.Join(scratch, "index"),
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_TERMINAL_PROMPT=0",
			"GIT_OPTIONAL_LOCKS=0",
		},
	})
	argv := append([]string{g.Path, "-c", "core.fsmonitor=false", "-c", "core.splitIndex=false",
		"-c", "core.autocrlf=false", "-c", "core.hooksPath=" + os.DevNull}, args...)
	res, err := subprocess.Run(ctx, subprocess.Spec{
		Argv: argv, Dir: dir, Env: env,
		Launch: sandbox.Trusted("world/fs/changes: git reads the working directory as data, in a private repository with no ambient configuration"),
	}, subprocess.RunOptions{Timeout: g.Timeout, MaxOutput: 16 << 20})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, fmt.Errorf("git %s: exit %d: %s", args[0], res.ExitCode, strings.TrimSpace(string(res.Stderr.Bytes)))
	}
	return res.Stdout.Bytes, nil
}

// Snapshot writes the work tree dir into the private repository of scratch and
// returns its tree id.
func (g Git) Snapshot(ctx context.Context, scratch, dir string) (string, error) {
	if _, err := os.Stat(filepath.Join(scratch, "git")); errors.Is(err, os.ErrNotExist) {
		if _, err := g.run(ctx, scratch, dir, "init", "-q"); err != nil {
			return "", err
		}
	}
	_ = os.Remove(filepath.Join(scratch, "index"))
	if _, err := g.run(ctx, scratch, dir, "add", "-A", "--", "."); err != nil {
		return "", err
	}
	out, err := g.run(ctx, scratch, dir, "write-tree")
	return strings.TrimSpace(string(out)), err
}

// Diff lists the paths that differ between trees a and b of scratch, by path.
func (g Git) Diff(ctx context.Context, scratch, dir, a, b string) ([]File, error) {
	out, err := g.run(ctx, scratch, dir, "diff-tree", "-r", "-z", "--no-renames", "--name-status", a, b)
	if err != nil {
		return nil, err
	}
	files := []File{}
	if fields := bytes.Split(bytes.TrimSuffix(out, []byte{0}), []byte{0}); len(out) > 0 {
		for i := 0; i+1 < len(fields); i += 2 {
			files = append(files, File{Status: string(fields[i]), Path: string(fields[i+1])})
		}
	}
	slices.SortFunc(files, func(x, y File) int { return strings.Compare(x.Path, y.Path) })
	return files, nil
}

// Recorder keeps each session's open turn: its directory, scratch and start
// tree.
type Recorder struct {
	Git Git
	// GitErr, when set, is why there is no Git: every turn is then recorded
	// with coverage none and the reason.
	GitErr error
	mu     sync.Mutex
	open   map[session.ID]*turn
}

type turn struct {
	n            int
	dir, scratch string
	start        string
	startErr     error
}

// Begin takes the start snapshot of turn n of session id in dir, once per turn.
func (r *Recorder) Begin(ctx context.Context, id session.ID, n int, dir string) {
	r.mu.Lock()
	if r.open == nil {
		r.open = map[session.ID]*turn{}
	}
	old, ok := r.open[id]
	if ok && old.n == n {
		r.mu.Unlock()
		return
	}
	t := &turn{n: n, dir: dir}
	r.open[id] = t
	r.mu.Unlock()
	if ok && old.scratch != "" {
		_ = os.RemoveAll(old.scratch)
	}
	if t.startErr = r.GitErr; t.startErr == nil {
		if t.scratch, t.startErr = os.MkdirTemp("", "dsh-changes-"); t.startErr == nil {
			t.start, t.startErr = r.Git.Snapshot(ctx, t.scratch, dir)
		}
	}
}

// End takes the end snapshot of turn n of sess and appends workspace/changes;
// a turn Begin did not see is not recorded.
func (r *Recorder) End(ctx context.Context, sess session.Session, n int) error {
	r.mu.Lock()
	t, ok := r.open[sess.ID()]
	if ok && t.n == n {
		delete(r.open, sess.ID())
	}
	r.mu.Unlock()
	if !ok || t.n != n {
		return nil
	}
	if t.scratch != "" {
		defer os.RemoveAll(t.scratch)
	}
	p := Payload{Turn: n, Dir: filepath.ToSlash(t.dir), Files: []File{}, Coverage: CoverageGit}
	err := t.startErr
	if err == nil {
		var end string
		if end, err = r.Git.Snapshot(ctx, t.scratch, t.dir); err == nil {
			p.Files, err = r.Git.Diff(ctx, t.scratch, t.dir, t.start, end)
		}
	}
	if err != nil {
		p.Files, p.Coverage, p.Reason = []File{}, CoverageNone, err.Error()
	}
	d, err := ChangesType.Draft(p)
	if err == nil {
		_, err = sess.Append(ctx, d)
	}
	return err
}

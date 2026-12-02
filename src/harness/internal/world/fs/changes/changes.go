// Package changes records the files a turn changed (DH-D-FS-9, plan 24.4): a
// Git snapshot of the working directory when the turn starts and when it ends,
// both taken by the git binary through world/subprocess, and the paths that
// differ appended as the durable, log-only workspace/changes event.
//
// Git runs with a private repository (GIT_DIR, index and objects in a scratch
// directory of the turn), the working directory as its work tree, no system,
// global or repository configuration and no inherited GIT_* variable, so the
// user's repository is never written and nothing in it (hooks, fsmonitor,
// filter drivers) can run a program. Every git start is a helper child: its
// policy comes from the resolver's ForHelper with the scratch directory as the
// only write root and the sandbox seam plans it; it is never a trusted launch.
// The work tree's .gitignore files apply, except to the paths the user's own
// repository tracks, which are added whether ignored or not.
//
// Mount drives the recorder from the agent loop: the first step of a turn takes
// the start snapshot before any tool of the turn runs, and each committed
// turn/end takes the end snapshot and appends the event off the deliverer.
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

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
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
		if p.Turn < 1 || (p.Coverage != CoverageGit && p.Coverage != CoverageNone) || (p.Coverage == CoverageGit && p.Dir == "") {
			return fmt.Errorf("workspace/changes: turn and a coverage of git or none (with its dir) are required")
		}
		return nil
	}})

// HelperKind is the helper kind git starts under (sandbox.HelperRequest).
const HelperKind = "git"

// Planner plans one git start of argv whose only writable directory is
// scratch.
type Planner func(ctx context.Context, scratch string, argv []string) (sandbox.Launch, error)

// Git runs the git binary at Path (absolute, as subprocess.Lookup returns),
// each start planned by Plan; a Git with no Plan starts nothing.
type Git struct {
	Path    string
	Timeout time.Duration
	Plan    Planner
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
	return g.start(ctx, scratch, dir, []string{
		"GIT_DIR=" + filepath.Join(scratch, "git"),
		"GIT_WORK_TREE=" + dir,
		"GIT_INDEX_FILE=" + filepath.Join(scratch, "index"),
	}, args)
}

// start runs one git command in dir with the isolating environment plus
// extra.
func (g Git) start(ctx context.Context, scratch, dir string, extra, args []string) ([]byte, error) {
	if g.Plan == nil {
		return nil, errors.New("git has no sandbox plan; it is never started as a trusted child")
	}
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{
		Deny: []string{"GIT_*"},
		Entries: append([]string{
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_TERMINAL_PROMPT=0",
			"GIT_OPTIONAL_LOCKS=0",
			"GIT_LITERAL_PATHSPECS=1",
		}, extra...),
	})
	argv := append([]string{g.Path, "-c", "core.fsmonitor=false", "-c", "core.splitIndex=false",
		"-c", "core.autocrlf=false", "-c", "core.hooksPath=" + os.DevNull}, args...)
	l, err := g.Plan(ctx, scratch, argv)
	if err != nil {
		return nil, fmt.Errorf("git %s: no sandbox plan: %w", args[0], err)
	}
	res, err := subprocess.Run(ctx, subprocess.Spec{Argv: argv, Dir: dir, Env: env, Launch: l},
		subprocess.RunOptions{Timeout: g.Timeout, MaxOutput: 16 << 20})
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
	if err := g.addTracked(ctx, scratch, dir); err != nil {
		return "", err
	}
	out, err := g.run(ctx, scratch, dir, "write-tree")
	return strings.TrimSpace(string(out)), err
}

// addTracked adds to the private index the paths below dir that the user's
// own repository tracks, so a tracked file a .gitignore matches is still seen.
// The user's repository is only read (ls-files with optional locks off); a dir
// in no repository has nothing to add.
func (g Git) addTracked(ctx context.Context, scratch, dir string) error {
	out, err := g.start(ctx, scratch, dir, nil, []string{"ls-files", "-z", "--cached"})
	if err != nil {
		return nil
	}
	var list []byte
	for _, p := range bytes.Split(out, []byte{0}) {
		if len(p) == 0 {
			continue
		}
		// A tracked path deleted from disk is not in the end tree either way.
		if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(string(p)))); err == nil {
			list = append(append(list, p...), 0)
		}
	}
	if len(list) == 0 {
		return nil
	}
	from := filepath.Join(scratch, "tracked")
	if err := os.WriteFile(from, list, 0o600); err != nil {
		return err
	}
	_, err = g.run(ctx, scratch, dir, "add", "-f", "--pathspec-from-file="+from, "--pathspec-file-nul")
	return err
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
	// Resolver issues each git start's helper policy and Sandbox plans it.
	Resolver sandbox.Resolver
	Sandbox  sandbox.Service
	mu       sync.Mutex
	open     map[session.ID]*turn
	// ending is the session's End in flight, which its next Begin waits for.
	ending map[session.ID]chan struct{}
}

type turn struct {
	n            int
	git          Git
	dir, scratch string
	start        string
	startErr     error
}

// plan is the Planner of session id's git starts: a helper policy writable
// only in scratch, prepared by the sandbox seam.
func (r *Recorder) plan(id session.ID) Planner {
	return func(ctx context.Context, scratch string, argv []string) (sandbox.Launch, error) {
		if r.Resolver == nil || r.Sandbox == nil {
			return sandbox.Launch{}, errors.New("no sandbox resolver and seam are mounted to confine git")
		}
		p, err := r.Resolver.ForHelper(ctx, sandbox.HelperRequest{Session: id, Kind: HelperKind, WriteRoots: []string{scratch}})
		if err != nil {
			return sandbox.Launch{}, err
		}
		return r.Sandbox.Prepare(ctx, p, argv)
	}
}

// Begin takes the start snapshot of turn n of session id in dir, once per turn.
func (r *Recorder) Begin(ctx context.Context, id session.ID, n int, dir string) {
	r.begin(ctx, id, n, dir, nil)
}

func (r *Recorder) begin(ctx context.Context, id session.ID, n int, dir string, dirErr error) {
	r.mu.Lock()
	if r.open == nil {
		r.open = map[session.ID]*turn{}
	}
	old, ok := r.open[id]
	if ok && old.n == n {
		r.mu.Unlock()
		return
	}
	g := r.Git
	g.Plan = r.plan(id)
	t := &turn{n: n, git: g, dir: dir, startErr: dirErr}
	r.open[id] = t
	r.mu.Unlock()
	if ok && old.scratch != "" {
		_ = os.RemoveAll(old.scratch)
	}
	if t.startErr == nil {
		t.startErr = r.GitErr
	}
	if t.startErr == nil {
		if t.scratch, t.startErr = os.MkdirTemp("", "dsh-changes-"); t.startErr == nil {
			t.start, t.startErr = g.Snapshot(ctx, t.scratch, dir)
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
		if end, err = t.git.Snapshot(ctx, t.scratch, t.dir); err == nil {
			p.Files, err = t.git.Diff(ctx, t.scratch, t.dir, t.start, end)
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

// Sessions finds a live session; session.Service is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// Mount drives r from the agent loop under ctx. Each step's PreStep begins its
// turn (once per turn, so the first step's snapshot precedes every tool of the
// turn) in the working directory dirs gives; each committed turn/end ends it
// on its own goroutine, since a Committed listener must not append, and the
// session's next Begin waits for that End.
func (r *Recorder) Mount(ctx *cordis.Context, sessions Sessions, dirs workdir.Lookup, warn func(string, ...any)) error {
	if _, err := agent.PreStep.On(ctx, func(_ *cordis.Context, req agent.PreStepRequest, next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
		c := req.Ctx
		if c == nil {
			c = context.Background()
		}
		r.wait(c, req.Agent.Session)
		dir, err := workDir(dirs, req.Agent.Session)
		r.begin(c, req.Agent.Session, req.Turn, dir, err)
		return next(req)
	}); err != nil {
		return err
	}
	_, err := session.Committed.On(ctx, func(_ *cordis.Context, a session.CommittedArgs) error {
		if a.Event.Type() != event.TurnEndType.Name() {
			return nil
		}
		te, err := event.TurnEndType.Decode(a.Event.Record())
		if err != nil {
			return nil
		}
		id, done := a.Session.ID(), make(chan struct{})
		r.mu.Lock()
		if r.ending == nil {
			r.ending = map[session.ID]chan struct{}{}
		}
		r.ending[id] = done
		r.mu.Unlock()
		go func() {
			defer func() {
				r.mu.Lock()
				if r.ending[id] == done {
					delete(r.ending, id)
				}
				r.mu.Unlock()
				close(done)
			}()
			sess, ok := sessions.Get(id)
			if !ok {
				r.drop(id, te.Turn)
				return
			}
			if err := r.End(context.Background(), sess, te.Turn); err != nil && warn != nil {
				warn("fs.changes: session %s turn %d: %v", id, te.Turn, err)
			}
		}()
		return nil
	})
	return err
}

// wait blocks until session id's End in flight, if any, has appended.
func (r *Recorder) wait(ctx context.Context, id session.ID) {
	r.mu.Lock()
	done := r.ending[id]
	r.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
}

// drop forgets turn n of session id, which ended where nothing can append.
func (r *Recorder) drop(id session.ID, n int) {
	r.mu.Lock()
	t, ok := r.open[id]
	if ok && t.n == n {
		delete(r.open, id)
	}
	r.mu.Unlock()
	if ok && t.n == n && t.scratch != "" {
		_ = os.RemoveAll(t.scratch)
	}
}

func workDir(dirs workdir.Lookup, id session.ID) (string, error) {
	if dirs == nil {
		return "", errors.New("no working-directory service is mounted")
	}
	a, err := dirs.Access(id)
	if err != nil {
		return "", err
	}
	return a.Path()
}

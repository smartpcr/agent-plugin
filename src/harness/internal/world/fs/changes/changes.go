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
// Before the first mutation of a path in a turn (fs.BeforeMutation), the
// recorder copies the file into the turn's scratch, or notes that it was
// absent; at the end the copies replace the start tree's entries and the paths
// are added to the end tree whether a .gitignore matches them or not, so a
// file tool's change to an ignored, untracked file is listed too.
//
// A captured copy stands for a path's turn-start state only where an ignore
// rule hid the path from the start snapshot; elsewhere the snapshot is
// authoritative. Without Git, a manifest of the working directory (paths,
// types, sizes, modification times) is taken at both ends instead, and the
// event's coverage is manifest.
//
// Not yet built (iter-notes): line counts and hunks in a blob.
package changes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/workdir"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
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
	CoverageGit      = "git"
	CoverageManifest = "manifest"
	CoverageNone     = "none"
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
		if p.Turn < 1 || !slices.Contains([]string{CoverageGit, CoverageManifest, CoverageNone}, p.Coverage) || (p.Coverage != CoverageNone && p.Dir == "") {
			return fmt.Errorf("workspace/changes: turn and a coverage of git, manifest or none (git and manifest with its dir) are required")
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
			"LC_ALL=C",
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
		return nil, &ExitError{Command: args[0], Code: res.ExitCode, Stderr: strings.TrimSpace(string(res.Stderr.Bytes))}
	}
	return res.Stdout.Bytes, nil
}

// ExitError is a git command that ran and exited non-zero.
type ExitError struct {
	Command string
	Code    int
	Stderr  string
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("git %s: exit %d: %s", e.Command, e.Code, e.Stderr)
}

// notARepository reports that err is git saying its directory is in no
// repository (exit 128, in the C locale start sets).
func notARepository(err error) bool {
	var ee *ExitError
	return errors.As(err, &ee) && ee.Code == 128 && strings.Contains(ee.Stderr, "not a git repository")
}

// MaxCapture bounds one captured file; a larger one records the turn with
// coverage none.
const MaxCapture = 16 << 20

// Snapshot writes the work tree dir into the private repository of scratch and
// returns its tree id.
func (g Git) Snapshot(ctx context.Context, scratch, dir string) (string, error) {
	return g.snapshot(ctx, scratch, dir, nil)
}

// snapshot is Snapshot with the paths force added as well (relative, with
// forward slashes), whether a .gitignore matches them or not.
func (g Git) snapshot(ctx context.Context, scratch, dir string, force []string) (string, error) {
	if _, err := os.Stat(filepath.Join(scratch, "git")); errors.Is(err, os.ErrNotExist) {
		if _, err := g.run(ctx, scratch, dir, "init", "-q"); err != nil {
			return "", err
		}
	}
	_ = os.Remove(filepath.Join(scratch, "index"))
	if _, err := g.run(ctx, scratch, dir, "add", "-A", "--", "."); err != nil {
		return "", err
	}
	if err := g.addTracked(ctx, scratch, dir, force); err != nil {
		return "", err
	}
	out, err := g.run(ctx, scratch, dir, "write-tree")
	return strings.TrimSpace(string(out)), err
}

// addTracked adds to the private index the paths below dir that the user's
// own repository tracks, and the paths force, so a tracked or captured file a
// .gitignore matches is still seen.
// The user's repository is only read (ls-files with optional locks off); a dir
// in no repository has nothing to add. Any other failure (no sandbox plan, a
// timeout, too much output, an unreadable index) fails the snapshot, so the
// turn is recorded with coverage none rather than a partial git list.
func (g Git) addTracked(ctx context.Context, scratch, dir string, force []string) error {
	out, err := g.start(ctx, scratch, dir, nil, []string{"ls-files", "-z", "--cached"})
	if notARepository(err) {
		out, err = nil, nil
	}
	if err != nil {
		return fmt.Errorf("the paths the user's repository tracks: %w", err)
	}
	for _, p := range force {
		out = append(append(out, 0), p...)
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

// captured is the state of a path before its first mutation in the turn: the
// copy in scratch, or absent.
type captured struct {
	copy string
	mode string
}

// amend returns the tree start with each captured path the start snapshot
// did not cover replaced by its copy (or removed when it was absent), built in
// a separate private index. The snapshot did not cover only the paths an
// ignore rule hid from it at turn start (ignored, from ignoredAt); every other
// path's turn-start state is the snapshot's (held, or absent), not a capture a
// shell may have changed mid-turn, whatever the ignore rules are by now.
func (g Git) amend(ctx context.Context, scratch, dir, start string, caps map[string]captured, ignored []string) (string, error) {
	env := []string{"GIT_DIR=" + filepath.Join(scratch, "git"), "GIT_WORK_TREE=" + dir, "GIT_INDEX_FILE=" + filepath.Join(scratch, "amend")}
	run := func(args ...string) ([]byte, error) { return g.start(ctx, scratch, dir, env, args) }
	paths := slices.DeleteFunc(slices.Sorted(maps.Keys(caps)), func(p string) bool { return !hidden(p, ignored) })
	if len(paths) == 0 {
		return start, nil
	}
	if _, err := run("read-tree", start); err != nil {
		return "", err
	}
	var copies, gone []string
	for _, p := range paths {
		if caps[p].copy != "" {
			copies = append(copies, caps[p].copy)
		} else {
			gone = append(gone, p)
		}
	}
	update := []string{"update-index", "--add"}
	if len(copies) > 0 {
		out, err := run(append([]string{"hash-object", "-w", "--no-filters", "--"}, copies...)...)
		if err != nil {
			return "", err
		}
		ids := strings.Fields(string(out))
		if len(ids) != len(copies) {
			return "", fmt.Errorf("git hash-object: %d ids for %d captured files", len(ids), len(copies))
		}
		i := 0
		for _, p := range paths {
			if c := caps[p]; c.copy != "" {
				update = append(update, "--cacheinfo", c.mode+","+ids[i]+","+p)
				i++
			}
		}
	}
	if len(gone) > 0 {
		update = append(append(update, "--force-remove", "--"), gone...)
	}
	if _, err := run(update...); err != nil {
		return "", err
	}
	out, err := run("write-tree")
	return strings.TrimSpace(string(out)), err
}

// ignoredAt lists what an ignore rule hides from the snapshot just taken in
// scratch: the untracked, ignored paths below dir, an ignored directory as one
// entry ending in a slash.
func (g Git) ignoredAt(ctx context.Context, scratch, dir string) ([]string, error) {
	out, err := g.run(ctx, scratch, dir, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return nil, fmt.Errorf("the paths ignored at turn start: %w", err)
	}
	var list []string
	for _, p := range bytes.Split(out, []byte{0}) {
		if len(p) > 0 {
			list = append(list, string(p))
		}
	}
	return list, nil
}

// hidden reports that path is one of ignored, or below an ignored directory.
func hidden(path string, ignored []string) bool {
	for _, i := range ignored {
		if path == i || strings.HasSuffix(i, "/") && strings.HasPrefix(path, i) {
			return true
		}
	}
	return false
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
// tree. A turn is ended once, by whoever claims it first: the committed
// turn/end, or the session's next turn, which ends the previous one itself
// before its start snapshot when that turn/end has not been delivered yet, so a
// lagging delivery never loses a turn.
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
	// pending holds each session's summaries whose append failed, oldest
	// first; the session's next finish appends them before its own.
	pending map[session.ID][]Payload
	// warn (set by Mount) reports a turn a lagging end could not record.
	warn func(string, ...any)
}

type turn struct {
	id           session.ID
	n            int
	git          Git
	dir, scratch string
	start        string
	startErr     error
	// ignored is what an ignore rule hid from the start snapshot (ignoredAt).
	ignored []string
	// manifest, without Git, stands in for the start snapshot.
	manifest Manifest
	// claimed is set under mu by the one ender; done closes once it finished.
	claimed bool
	done    chan struct{}
	// canon is dir with its links resolved, as fs targets name paths; caps
	// (under capMu) holds each mutated path's state before its first mutation,
	// capErr why one could not be captured.
	canon  string
	capMu  sync.Mutex
	caps   map[string]captured
	capErr error
}

// capture keeps the state of display (a canonical host path) before its first
// mutation in session id's open turn, when it is below the turn's directory.
func (r *Recorder) capture(id session.ID, display string) {
	r.mu.Lock()
	t := r.open[id]
	if t == nil || t.claimed || t.startErr != nil || t.manifest != nil {
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	rel, ok := within(t.canon, display)
	if !ok {
		return
	}
	t.capMu.Lock()
	defer t.capMu.Unlock()
	if _, seen := t.caps[rel]; seen || t.capErr != nil {
		return
	}
	fi, err := os.Lstat(display)
	switch {
	case errors.Is(err, os.ErrNotExist):
		t.caps[rel] = captured{}
		return
	case err != nil:
		t.capErr = fmt.Errorf("capture %s: %w", rel, err)
		return
	case !fi.Mode().IsRegular():
		return
	case fi.Size() > MaxCapture:
		t.capErr = fmt.Errorf("capture %s: %d bytes exceeds %d", rel, fi.Size(), MaxCapture)
		return
	}
	b, err := os.ReadFile(display)
	if err == nil {
		c := captured{copy: filepath.Join(t.scratch, "capture", fmt.Sprint(len(t.caps))), mode: "100644"}
		if fi.Mode()&0o111 != 0 {
			c.mode = "100755"
		}
		if err = os.MkdirAll(filepath.Dir(c.copy), 0o700); err == nil {
			if err = os.WriteFile(c.copy, b, 0o600); err == nil {
				t.caps[rel] = c
			}
		}
	}
	if err != nil {
		t.capErr = fmt.Errorf("capture %s: %w", rel, err)
	}
}

// within is path relative to dir with forward slashes, when it is below dir;
// names compare case-folded where the filesystem folds case.
func within(dir, path string) (string, bool) {
	dir = strings.TrimRight(dir, `/\`)
	l := len(dir)
	if len(path) <= l+1 || !os.IsPathSeparator(path[l]) {
		return "", false
	}
	if fold := runtime.GOOS == "windows" || runtime.GOOS == "darwin"; fold && !strings.EqualFold(path[:l], dir) || !fold && path[:l] != dir {
		return "", false
	}
	return filepath.ToSlash(path[l+1:]), true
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

// Begin takes the start snapshot of turn n of session id in dir, once per
// turn; a previous turn still open is dropped unrecorded.
func (r *Recorder) Begin(ctx context.Context, id session.ID, n int, dir string) {
	r.begin(ctx, id, n, dir, nil, nil)
}

// begin opens turn n of session id. A different turn still open is ended
// first: one claimed by its End is waited for; an unclaimed one, whose turn/end
// is not delivered yet, is ended here and recorded in the session sessions
// gives.
func (r *Recorder) begin(ctx context.Context, id session.ID, n int, dir string, dirErr error, sessions Sessions) {
claim:
	for {
		r.mu.Lock()
		if r.open == nil {
			r.open = map[session.ID]*turn{}
		}
		old, ok := r.open[id]
		switch {
		case ok && old.n == n:
			r.mu.Unlock()
			return
		case ok && old.claimed:
			r.mu.Unlock()
			select {
			case <-old.done:
			case <-ctx.Done():
				return
			}
			continue
		case ok:
			old.claimed = true
			r.mu.Unlock()
			var sess session.Session
			if sessions != nil {
				var live bool
				if sess, live = sessions.Get(id); !live {
					sess = nil
					r.report("fs.changes: session %s turn %d: the session is not live; the turn is not recorded", id, old.n)
				}
			}
			if err := r.finish(ctx, old, sess); err != nil {
				r.report("fs.changes: session %s turn %d: %v", id, old.n, err)
			}
			continue
		}
		r.mu.Unlock()
		break claim
	}
	g := r.Git
	g.Plan = r.plan(id)
	t := &turn{id: id, n: n, git: g, dir: dir, startErr: dirErr, done: make(chan struct{}), canon: dir, caps: map[string]captured{}}
	if c, err := filepath.EvalSymlinks(dir); err == nil {
		t.canon = c
	}
	if t.startErr == nil && r.GitErr != nil {
		if t.manifest, t.startErr = manifestOf(dir); t.startErr != nil {
			t.startErr = fmt.Errorf("%w; %w", r.GitErr, t.startErr)
		}
	} else if t.startErr == nil {
		if t.scratch, t.startErr = os.MkdirTemp("", "dsh-changes-"); t.startErr == nil {
			if t.start, t.startErr = g.Snapshot(ctx, t.scratch, dir); t.startErr == nil {
				t.ignored, t.startErr = g.ignoredAt(ctx, t.scratch, dir)
			}
		}
	}
	r.mu.Lock()
	r.open[id] = t
	r.mu.Unlock()
}

// claim takes turn n of session id for its one ender; nil when it is not the
// open turn or another ender has it.
func (r *Recorder) claim(id session.ID, n int) *turn {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.open[id]
	if !ok || t.n != n || t.claimed {
		return nil
	}
	t.claimed = true
	return t
}

// End takes the end snapshot of turn n of sess and appends workspace/changes;
// a turn Begin did not see, or one already ended, is not recorded.
func (r *Recorder) End(ctx context.Context, sess session.Session, n int) error {
	t := r.claim(sess.ID(), n)
	if t == nil {
		return nil
	}
	return r.finish(ctx, t, sess)
}

func (r *Recorder) report(format string, args ...any) {
	if r.warn != nil {
		r.warn(format, args...)
	}
}

// finish ends the claimed turn t: with sess, it appends t's workspace/changes,
// after any of the session's earlier summaries whose append failed; a summary
// that fails to append is kept for the next finish. It always removes t's
// scratch, closes it and releases a waiting begin.
func (r *Recorder) finish(ctx context.Context, t *turn, sess session.Session) error {
	defer func() {
		if t.scratch != "" {
			_ = os.RemoveAll(t.scratch)
		}
		r.mu.Lock()
		if r.open[t.id] == t {
			delete(r.open, t.id)
		}
		r.mu.Unlock()
		close(t.done)
	}()
	if sess == nil {
		return nil
	}
	p := Payload{Turn: t.n, Dir: filepath.ToSlash(t.dir), Files: []File{}, Coverage: CoverageGit}
	t.capMu.Lock()
	defer t.capMu.Unlock()
	err := t.startErr
	if err == nil && t.manifest != nil {
		var end Manifest
		if end, err = manifestOf(t.dir); err == nil {
			p.Files, p.Coverage = diffManifests(t.manifest, end), CoverageManifest
		}
	} else if err == nil {
		err = t.capErr
	}
	if err == nil && t.manifest == nil {
		start, end := t.start, ""
		if len(t.caps) > 0 {
			start, err = t.git.amend(ctx, t.scratch, t.dir, start, t.caps, t.ignored)
		}
		if err == nil {
			if end, err = t.git.snapshot(ctx, t.scratch, t.dir, slices.Sorted(maps.Keys(t.caps))); err == nil {
				p.Files, err = t.git.Diff(ctx, t.scratch, t.dir, start, end)
			}
		}
	}
	if err != nil {
		p.Files, p.Coverage, p.Reason = []File{}, CoverageNone, err.Error()
	}
	r.mu.Lock()
	queue := append(r.pending[t.id], p)
	delete(r.pending, t.id)
	r.mu.Unlock()
	for i, q := range queue {
		d, err := ChangesType.Draft(q)
		if err == nil {
			_, err = sess.Append(ctx, d)
		}
		if err != nil {
			r.mu.Lock()
			if r.pending == nil {
				r.pending = map[session.ID][]Payload{}
			}
			r.pending[t.id] = append(queue[i:len(queue):len(queue)], r.pending[t.id]...)
			r.mu.Unlock()
			return fmt.Errorf("turn %d summary kept for the next turn: %w", q.Turn, err)
		}
	}
	return nil
}

// Sessions finds a live session; session.Service is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// Mount drives r from the agent loop under ctx. Each step's PreStep begins its
// turn (once per turn, so the first step's snapshot precedes every tool of the
// turn) in the working directory dirs gives, ending the previous turn first
// when its committed turn/end has not been delivered yet; each committed
// turn/end ends its turn, if still open, on its own goroutine, since a
// Committed listener must not append.
func (r *Recorder) Mount(ctx *cordis.Context, sessions Sessions, dirs workdir.Lookup, warn func(string, ...any)) error {
	r.warn = warn
	if _, err := agent.PreStep.On(ctx, func(_ *cordis.Context, req agent.PreStepRequest, next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
		c := req.Ctx
		if c == nil {
			c = context.Background()
		}
		dir, err := workDir(dirs, req.Agent.Session)
		r.begin(c, req.Agent.Session, req.Turn, dir, err, sessions)
		return next(req)
	}); err != nil {
		return err
	}
	if _, err := fs.BeforeMutation.On(ctx, func(_ *cordis.Context, m fs.Mutation) error {
		r.capture(m.Session, m.Target.Display)
		return nil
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
		id := a.Session.ID()
		t := r.claim(id, te.Turn)
		if t == nil {
			return nil
		}
		go func() {
			sess, _ := sessions.Get(id)
			if err := r.finish(context.Background(), t, sess); err != nil && warn != nil {
				warn("fs.changes: session %s turn %d: %v", id, te.Turn, err)
			}
		}()
		return nil
	})
	return err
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

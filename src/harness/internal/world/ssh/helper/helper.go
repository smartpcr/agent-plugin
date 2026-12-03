// Package helper is the remote end of the SSH world (DH-D-SANDBOX-8, C119): the
// hidden `dsh ssh-helper` mode of the one binary (DH-ADR-SANDBOX-8). It serves the
// multiplexer the host's ssh child carries over its standard streams: stream 1 is
// JSON-RPC 2.0 (src/sdk/jsonrpc); every file body, program output and terminal
// is a stream the host opened and a request names by id.
//
// hello reports the protocol number and the SHA-256 of the helper's own binary;
// the host refuses a mismatch. The helper holds a lease the host renews with
// heartbeat; when no request arrives for a lease, or the host closes, or its
// input ends, it stops every program it started and exits. Programs start
// through internal/world/subprocess, as everywhere else.
package helper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// claimTimeout bounds the wait for the stream a request names.
const claimTimeout = 10 * time.Second

// closeLinger bounds how long a closed helper waits for the host to hang up.
const closeLinger = time.Second

// Options configure one helper instance.
type Options struct {
	// Protocol is the number hello reports; zero is ssh.Protocol. Only a test
	// fake announces another.
	Protocol int
	// Digest is what hello reports; empty is the SHA-256 of os.Executable().
	Digest string
	// Workspace is the directory relative paths and programs start in; empty is
	// the working directory.
	Workspace string
	// Instance names this instance; empty is "<pid>-<start nanoseconds>".
	Instance string
	// Receipts is the directory cleanup receipts are written to and read from
	// (DH-ADR-SANDBOX-10); empty is ~/.dsh/ssh/receipts, "-" writes none.
	Receipts string
}

// cleanupBound bounds the wait for an ending instance's handlers.
const cleanupBound = 30 * time.Second

// maxReceiptBytes bounds one receipt file a hello reads.
const maxReceiptBytes = 4 << 10

// ServeIfAsked serves the helper when args name its mode, over stdin and stdout,
// and returns its exit status; ok is false for any other args.
func ServeIfAsked(args []string, stdin io.ReadCloser, stdout io.WriteCloser, stderr io.Writer) (code int, ok bool) {
	if len(args) == 0 || args[0] != ssh.HelperMode {
		return 0, false
	}
	fl := flag.NewFlagSet(ssh.HelperMode, flag.ContinueOnError)
	fl.SetOutput(stderr)
	want := fl.Int("protocol", ssh.Protocol, "the protocol the host speaks")
	ws := fl.String("workspace", "", "the remote workspace")
	receipts := fl.String("receipts", "", "the cleanup receipt directory")
	if err := fl.Parse(args[1:]); err != nil {
		return 2, true
	}
	// A host of another protocol still gets hello, which names both numbers.
	_ = *want
	if err := Serve(context.Background(), Pipe(stdin, stdout), Options{Workspace: *ws, Receipts: *receipts}); err != nil {
		fmt.Fprintln(stderr, "dsh ssh-helper:", err)
		return 1, true
	}
	return 0, true
}

// Pipe joins a reader and a writer into the byte channel Serve takes.
func Pipe(r io.ReadCloser, w io.WriteCloser) io.ReadWriteCloser { return pipe{r, w} }

type pipe struct {
	r io.ReadCloser
	w io.WriteCloser
}

func (p pipe) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p pipe) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p pipe) Close() error                { return errors.Join(p.w.Close(), p.r.Close()) }

// server is one helper instance.
type server struct {
	o    Options
	mux  *ssh.Mux
	run  context.Context
	stop context.CancelFunc

	mu    sync.Mutex
	lease time.Duration
	seen  time.Time
	terms map[uint32]*subprocess.Terminal
	// sizes holds a resize that arrived before its terminal started.
	sizes map[uint32]proc.Size
	wg    sync.WaitGroup
	// live counts programs and terminals running now.
	live    int
	started time.Time

	closeReq chan struct{}
	once     sync.Once
}

// Serve runs one helper instance over rwc until the host closes, the channel
// ends, the lease lapses or ctx ends; every program it started is stopped first.
func Serve(ctx context.Context, rwc io.ReadWriteCloser, o Options) error {
	if o.Protocol == 0 {
		o.Protocol = ssh.Protocol
	}
	if o.Digest == "" {
		if exe, err := os.Executable(); err == nil {
			o.Digest, _ = ssh.FileDigest(exe)
		}
	}
	if o.Instance == "" {
		o.Instance = strconv.Itoa(os.Getpid()) + "-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	if o.Receipts == "" {
		if home, err := os.UserHomeDir(); err == nil {
			o.Receipts = filepath.Join(home, ".dsh", "ssh", "receipts")
		}
	}
	mux, err := ssh.ServerMux(rwc, ssh.MuxOptions{})
	if err != nil {
		return err
	}
	defer mux.Close()
	run, stop := context.WithCancel(ctx)
	defer stop()
	s := &server{o: o, mux: mux, run: run, stop: stop, lease: ssh.DefaultLease, seen: time.Now(), started: time.Now(),
		terms: map[uint32]*subprocess.Terminal{}, sizes: map[uint32]proc.Size{}, closeReq: make(chan struct{})}
	ctl, err := mux.Control(ctx)
	if err != nil {
		return err
	}
	conn := jsonrpc.Serve(run, ctl, ctl, jsonrpc.Options{MaxFrameBytes: ssh.DefaultMaxMessageBytes, MaxPending: ssh.DefaultMaxPending, Methods: s.methods()})
	defer conn.Close()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.closeReq:
			// closeReq is raised inside the close handler, before its reply is
			// queued: give the host time to read the reply and hang up, then
			// flush whatever is left.
			select {
			case <-conn.Done():
			case <-mux.Done():
			case <-ctx.Done():
			case <-time.After(closeLinger):
			}
			bctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			_ = conn.Barrier(bctx)
			cancel()
			s.end("close")
			return nil
		case <-conn.Done():
			s.end("channel-ended")
			return nil
		case <-mux.Done():
			s.end("channel-ended")
			return nil
		case <-ctx.Done():
			s.end("cancelled")
			return context.Cause(ctx)
		case <-tick.C:
			if s.lapsed() {
				s.end("lease-lapsed")
				return herr.New(ssh.ReasonConnectionLost, "the host's lease lapsed")
			}
		}
	}
}

// end stops every program of the instance, waits (bounded) for their handlers
// and writes the instance's cleanup receipt for the next connection to read.
func (s *server) end(why string) {
	s.mu.Lock()
	live := s.live
	s.mu.Unlock()
	s.stop()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	clean := true
	select {
	case <-done:
	case <-time.After(cleanupBound):
		clean = false
	}
	s.writeReceipt(ssh.CleanupReceipt{Instance: s.o.Instance, Pid: os.Getpid(), Started: s.started,
		Ended: time.Now(), Why: why, Stopped: live, Clean: clean})
}

// writeReceipt writes r under the receipt directory through a temporary name,
// so a reader never sees half a receipt. It is best effort: the instance is
// ending and has no one left to tell.
func (s *server) writeReceipt(r ssh.CleanupReceipt) {
	if s.o.Receipts == "" || s.o.Receipts == "-" || filepath.Base(r.Instance) != r.Instance {
		return
	}
	b, err := json.Marshal(r)
	if err != nil || os.MkdirAll(s.o.Receipts, 0o700) != nil {
		return
	}
	final := filepath.Join(s.o.Receipts, r.Instance+".json")
	tmp := final + ".tmp"
	if os.WriteFile(tmp, b, 0o600) != nil || os.Rename(tmp, final) != nil {
		_ = os.Remove(tmp)
	}
}

// lost reads, and removes, at most ssh.MaxLostReceipts receipts of other
// instances, in name order; an unreadable receipt is removed unreported.
func (s *server) lost() []ssh.CleanupReceipt {
	if s.o.Receipts == "" || s.o.Receipts == "-" {
		return nil
	}
	ents, err := os.ReadDir(s.o.Receipts)
	if err != nil {
		return nil
	}
	var out []ssh.CleanupReceipt
	for _, e := range ents {
		if len(out) == ssh.MaxLostReceipts {
			break
		}
		name := e.Name()
		if e.IsDir() || filepath.Ext(name) != ".json" || name == s.o.Instance+".json" {
			continue
		}
		p := filepath.Join(s.o.Receipts, name)
		var r ssh.CleanupReceipt
		b, err := readBounded(p, maxReceiptBytes)
		if err == nil && json.Unmarshal(b, &r) == nil && r.Instance != "" {
			out = append(out, r)
		}
		_ = os.Remove(p)
	}
	return out
}

func readBounded(p string, n int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, n+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > n {
		return nil, errors.New("receipt too large")
	}
	return b, nil
}

// track counts one live program or terminal until the returned func runs.
func (s *server) track() func() {
	s.mu.Lock()
	s.live++
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.live--
		s.mu.Unlock()
	}
}

func (s *server) touch() {
	s.mu.Lock()
	s.seen = time.Now()
	s.mu.Unlock()
}

func (s *server) lapsed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Since(s.seen) > s.lease
}

// handler wraps h: every request renews the lease and is counted, so end waits.
func (s *server) handler(h jsonrpc.Handler) jsonrpc.Handler {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		s.touch()
		s.wg.Add(1)
		defer s.wg.Done()
		return h(ctx, params)
	}
}

func (s *server) methods() map[string]jsonrpc.Handler {
	m := map[string]jsonrpc.Handler{
		ssh.MethodHello:      s.hello,
		ssh.MethodHeartbeat:  func(context.Context, json.RawMessage) (any, error) { return struct{}{}, nil },
		ssh.MethodClose:      s.close,
		ssh.MethodRead:       s.read,
		ssh.MethodRun:        s.runProgram,
		ssh.MethodTermOpen:   s.termOpen,
		ssh.MethodTermResize: s.termResize,
	}
	for k, h := range m {
		m[k] = s.handler(h)
	}
	return m
}

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, herr.Wrap(jsonrpc.ReasonInvalidParams, err, "decode params")
	}
	return v, nil
}

func (s *server) hello(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.HelloParams](raw)
	if err != nil {
		return nil, err
	}
	if p.LeaseMillis > 0 {
		s.mu.Lock()
		s.lease = time.Duration(p.LeaseMillis) * time.Millisecond
		s.mu.Unlock()
	}
	return ssh.HelloResult{Protocol: s.o.Protocol, Digest: s.o.Digest, Instance: s.o.Instance, Pid: os.Getpid(), OS: runtime.GOOS, Arch: runtime.GOARCH, Lost: s.lost()}, nil
}

func (s *server) close(context.Context, json.RawMessage) (any, error) {
	s.once.Do(func() { close(s.closeReq) })
	return struct{}{}, nil
}

// path resolves p against the workspace.
func (s *server) path(p string) string {
	if p == "" || filepath.IsAbs(p) || s.o.Workspace == "" {
		return p
	}
	return filepath.Join(s.o.Workspace, p)
}

func (s *server) claim(ctx context.Context, id uint32) (ssh.Stream, error) {
	cctx, cancel := context.WithTimeout(ctx, claimTimeout)
	defer cancel()
	return s.mux.Claim(cctx, id)
}

func (s *server) read(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.ReadParams](raw)
	if err != nil {
		return nil, err
	}
	st, err := s.claim(ctx, p.Stream)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	f, err := os.Open(s.path(p.Path))
	if err != nil {
		return nil, fsError(p.Path, err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && !fi.Mode().IsRegular() {
		return nil, herr.Newf(wfs.CodeNotRegularFile, "%s is not a regular file", p.Path)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(st, h), f)
	if err != nil {
		return nil, herr.Wrap(wfs.CodeIO, err, "read "+p.Path)
	}
	return ssh.ReadResult{Size: n, Digest: hex.EncodeToString(h.Sum(nil))}, nil
}

func fsError(path string, err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return herr.Wrap(wfs.CodeNotFound, err, path+" does not exist")
	case errors.Is(err, fs.ErrPermission):
		return herr.Wrap(wfs.CodePermission, err, "open "+path)
	}
	return herr.Wrap(wfs.CodeIO, err, "open "+path)
}

// spec builds the start of argv in the workspace with the helper's environment
// plus env.
func (s *server) spec(argv []string, dir string, env []string) (subprocess.Spec, error) {
	if len(argv) == 0 {
		return subprocess.Spec{}, herr.New(subprocess.ReasonEmptyArgv, "no program")
	}
	e := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: env})
	prog := argv[0]
	if !filepath.IsAbs(prog) {
		p, err := subprocess.Lookup(prog, e)
		if err != nil {
			return subprocess.Spec{}, err
		}
		prog = p
	}
	if dir == "" {
		dir = s.o.Workspace
	} else {
		dir = s.path(dir)
	}
	return subprocess.Spec{
		Argv: append([]string{prog}, argv[1:]...), Dir: dir, Env: e, Grace: 2 * time.Second,
		// The remote sandbox seam (DH-D-SANDBOX-9) replaces this plan with the
		// remote machine's confining one; until a policy is sent the start is
		// reported unconfined, as data in the reply.
		Launch: sandbox.Untrusted("ssh helper: a remote command the host asked for"),
	}, nil
}

func (s *server) runProgram(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.RunParams](raw)
	if err != nil {
		return nil, err
	}
	st, err := s.claim(ctx, p.Stream)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	spec, err := s.spec(p.Argv, p.Dir, p.Env)
	if err != nil {
		return nil, err
	}
	spec.Stdout, spec.Stderr = st, st
	if p.Stdin != nil {
		spec.Stdin = subprocess.StdinData(p.Stdin)
	}
	// The program lives while both the request (ended by $/cancel) and the
	// helper live; either ending stops its whole tree, awaited before replying.
	life, cancel := context.WithCancelCause(s.run)
	defer cancel(nil)
	unhook := context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
	defer unhook()
	pr, err := subprocess.Start(life, spec)
	if err != nil {
		return nil, err
	}
	defer s.track()()
	_ = pr.Wait()
	if life.Err() != nil {
		sctx, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer done()
		if err := pr.Stop(sctx, context.Cause(life)); err != nil {
			return nil, err
		}
		return nil, context.Cause(life)
	}
	return ssh.RunResult{ExitCode: pr.ExitCode(), Confinement: pr.Confinement()}, nil
}

func (s *server) termOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.TermParams](raw)
	if err != nil {
		return nil, err
	}
	st, err := s.claim(ctx, p.Stream)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	spec, err := s.spec(p.Argv, p.Dir, p.Env)
	if err != nil {
		return nil, err
	}
	t, err := subprocess.StartTerminal(s.run, spec, proc.Size{Cols: p.Cols, Rows: p.Rows})
	if err != nil {
		return nil, err
	}
	defer s.track()()
	s.mu.Lock()
	s.terms[p.Stream] = t
	size, early := s.sizes[p.Stream]
	delete(s.sizes, p.Stream)
	s.mu.Unlock()
	if early {
		_ = t.Resize(size)
	}
	defer func() {
		s.mu.Lock()
		delete(s.terms, p.Stream)
		delete(s.sizes, p.Stream)
		s.mu.Unlock()
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = t.Close(cctx)
	}()
	// The host's keystrokes; a closed stream stops the program.
	go func() {
		_, _ = io.Copy(t, st)
		select {
		case <-t.Exited():
		default:
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_ = t.Process().Stop(sctx, nil)
		}
	}()
	_, _ = io.Copy(st, t)
	_ = t.Wait(s.run)
	return ssh.TermResult{ExitCode: t.Process().ExitCode()}, nil
}

func (s *server) termResize(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.ResizeParams](raw)
	if err != nil {
		return nil, err
	}
	size := proc.Size{Cols: p.Cols, Rows: p.Rows}
	if !size.Valid() {
		return nil, herr.Newf(jsonrpc.ReasonInvalidParams, "terminal size %dx%d", p.Cols, p.Rows)
	}
	s.mu.Lock()
	t := s.terms[p.Stream]
	if t == nil {
		// term.open and term.resize are concurrent requests: a size that comes
		// first waits for its terminal, within the pending bound.
		if _, held := s.sizes[p.Stream]; !held && len(s.sizes) >= ssh.DefaultMaxPending {
			s.mu.Unlock()
			return nil, herr.Newf(ssh.ReasonProtocol, "no terminal on stream %d", p.Stream)
		}
		s.sizes[p.Stream] = size
		s.mu.Unlock()
		return struct{}{}, nil
	}
	s.mu.Unlock()
	return struct{}{}, t.Resize(size)
}

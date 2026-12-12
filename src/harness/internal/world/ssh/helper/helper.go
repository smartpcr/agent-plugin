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
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/util/fsx"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/watch"
	wfs "github.com/smartpcr/agent-plugin/src/harness/internal/world/fs"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/fs/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	sblocal "github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/local"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/remote"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/ssh"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// claimTimeout bounds the wait for the stream a request names.
const claimTimeout = 10 * time.Second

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
	// (DH-ADR-SANDBOX-10); a connection passes ssh.ReceiptsDir, beside the
	// helper; empty is ~/.dsh/ssh/receipts, "-" writes none.
	Receipts string
	// Locks is the directory of the per-file mutation locks (ssh.Config.Locks);
	// empty is world/fs/local's per-user default, shared across installs.
	Locks string
	// StopFault, when set, is what every stop of a cancelled run reports after
	// stopping the tree: a stop that failed. Only a test fake sets it.
	StopFault error
	// NoWatch makes fs.watch answer ssh/unsupported-remote, as a helper whose
	// host cannot watch; only a test fake sets it.
	NoWatch bool
	// NoWatchMethod leaves fs.watch out of the method table, as a helper of
	// the same protocol built before fs.watch; only a test fake sets it.
	NoWatchMethod bool
	// BeforeReceipt, when set, runs once an ending instance's programs are
	// stopped and before its cleanup receipt is written, as a remote that is
	// slow to finish its cleanup; only a test fake sets it.
	BeforeReceipt func()
}

// runKeep is how long the record of an ended or never-started run stays for a
// late proc.stop.
const runKeep = time.Minute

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
	locks := fl.String("locks", "", "the mutation lock directory")
	if err := fl.Parse(args[1:]); err != nil {
		return 2, true
	}
	// A host of another protocol still gets hello, which names both numbers.
	_ = *want
	if err := Serve(context.Background(), Pipe(stdin, stdout), Options{Workspace: *ws, Receipts: *receipts, Locks: *locks}); err != nil {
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
	// runs are the proc.run requests proc.stop can reach, by stream.
	runs map[uint32]*runCtl
	wg   sync.WaitGroup
	// live counts programs and terminals running now.
	live    int
	started time.Time
	// owner is the receipt owner hello named.
	owner string
	// files stats and changes files; wsPol is the policy of every mutation,
	// pinned when the helper started, or wsErr why it makes none.
	files *local.FS
	wsPol sandbox.Policy
	wsErr error
	// wsDir is the workspace directory as pinned (its identity).
	wsDir os.FileInfo

	closeReq chan struct{}
	once     sync.Once

	// conf confines programs, made on first use (confiner).
	confOnce sync.Once
	conf     *sblocal.Service
	confErr  error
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
		terms: map[uint32]*subprocess.Terminal{}, sizes: map[uint32]proc.Size{}, runs: map[uint32]*runCtl{}, closeReq: make(chan struct{}), files: newFiles(o.Locks)}
	s.wsPol, s.wsErr = pinWorkspace(o.Workspace)
	if s.wsErr == nil {
		if s.wsDir, err = os.Lstat(s.wsPol.WriteRoots()[0].Path); err != nil {
			s.wsPol, s.wsErr = sandbox.Policy{}, herr.Wrap(wfs.CodeSandboxDenied, err, "the remote workspace "+o.Workspace)
		}
	}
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
			// flush whatever is left. The host waits for this helper to leave
			// for as long as these bounds and the cleanup's allow, so they are
			// the shared ones (ssh.HelperEndBudget).
			select {
			case <-conn.Done():
			case <-mux.Done():
			case <-ctx.Done():
			case <-time.After(ssh.HelperCloseLinger):
			}
			bctx, cancel := context.WithTimeout(ctx, ssh.HelperFlushBound)
			_ = conn.Barrier(bctx)
			cancel()
			return s.end("close")
		case <-conn.Done():
			return s.end("channel-ended")
		case <-mux.Done():
			return s.end("channel-ended")
		case <-ctx.Done():
			return errors.Join(context.Cause(ctx), s.end("cancelled"))
		case <-tick.C:
			if s.lapsed() {
				return errors.Join(herr.New(ssh.ReasonConnectionLost, "the host's lease lapsed"), s.end("lease-lapsed"))
			}
		}
	}
}

// end stops every program of the instance, waits (bounded) for their handlers
// and writes the instance's cleanup receipt for the next connection to read;
// it returns what kept the receipt from being written.
func (s *server) end(why string) error {
	s.mu.Lock()
	live := s.live
	s.mu.Unlock()
	s.stop()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	clean := true
	select {
	case <-done:
	case <-time.After(ssh.HelperCleanupBound):
		clean = false
	}
	// No confined start after this; the seam's canaries go with it.
	s.confOnce.Do(func() { s.confErr = herr.New(sandbox.CodeUnavailable, "the remote helper is ending") })
	if s.conf != nil && clean {
		_ = s.conf.Close()
	}
	if s.o.BeforeReceipt != nil {
		s.o.BeforeReceipt()
	}
	return s.writeReceipt(ssh.CleanupReceipt{Instance: s.o.Instance, Pid: os.Getpid(), Started: s.started,
		Ended: time.Now(), Why: why, Stopped: live, Clean: clean})
}

// receiptOwner is the owner hello named, or "_" before any hello.
func (s *server) receiptOwner() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner == "" {
		return "_"
	}
	return s.owner
}

func (s *server) receiptsOff() bool { return s.o.Receipts == "" || s.o.Receipts == "-" }

// receiptFile is the file of owner's instance: "<owner>~<instance>.json".
func receiptFile(owner, instance string) string { return owner + "~" + instance + ".json" }

// writeReceipt writes r under the receipt directory through a temporary name,
// so a reader never sees half a receipt. The directory keeps at most
// ssh.MaxRetainedReceipts files: the oldest are evicted first and counted in
// r.Evicted, so the loss itself is reported.
func (s *server) writeReceipt(r ssh.CleanupReceipt) error {
	if s.receiptsOff() {
		return nil
	}
	if !ssh.ValidOwner(r.Instance) {
		return fmt.Errorf("cleanup receipt: instance %q is not a file name", r.Instance)
	}
	if err := os.MkdirAll(s.o.Receipts, 0o700); err != nil {
		return fmt.Errorf("cleanup receipt: %w", err)
	}
	unlock, err := lockReceipts(s.o.Receipts)
	if err != nil {
		return err
	}
	defer unlock()
	n, err := s.evict(ssh.MaxRetainedReceipts - 1)
	r.Evicted = n
	b, merr := json.Marshal(r)
	if merr != nil {
		return errors.Join(err, merr)
	}
	final := filepath.Join(s.o.Receipts, receiptFile(s.receiptOwner(), r.Instance))
	tmp := final + ".tmp"
	if werr := os.WriteFile(tmp, b, 0o600); werr != nil {
		_ = os.Remove(tmp)
		return errors.Join(err, fmt.Errorf("cleanup receipt: %w", werr))
	}
	if rerr := os.Rename(tmp, final); rerr != nil {
		_ = os.Remove(tmp)
		return errors.Join(err, fmt.Errorf("cleanup receipt: %w", rerr))
	}
	return err
}

const (
	// receiptLock is the file whose kernel lock (fsx.Lock) serialises
	// eviction and publication across the helpers sharing a receipt
	// directory. The kernel drops it when its holder dies, so no liveness is
	// guessed from timestamps and no holder's lock is ever removed.
	receiptLock = ".lock"
	lockWait    = time.Minute
)

// lockReceipts takes the receipt directory's lock, waiting for another
// writer at most lockWait.
func lockReceipts(dir string) (func(), error) {
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	defer cancel()
	l, err := fsx.Lock(ctx, filepath.Join(dir, receiptLock))
	if err != nil {
		return nil, fmt.Errorf("cleanup receipt: lock %s: %w", dir, err)
	}
	return func() { _ = l.Unlock() }, nil
}

// retained reports whether name counts toward the retention bound: finished
// and quarantined receipts do; the lock and staging files do not.
func retained(name string) bool {
	return strings.HasSuffix(name, ".json") || strings.HasSuffix(name, ".corrupt")
}

// evict removes the oldest receipts of the directory until at most keep
// remain, and returns how many it removed. It runs under the lock, and
// writers stage only under it, so a staging file it sees is a dead writer's
// and is removed.
func (s *server) evict(keep int) (int, error) {
	ents, err := os.ReadDir(s.o.Receipts)
	if err != nil {
		return 0, fmt.Errorf("cleanup receipt: list %s: %w", s.o.Receipts, err)
	}
	type file struct {
		name string
		mod  time.Time
	}
	var files []file
	for _, e := range ents {
		if !e.Type().IsRegular() {
			continue
		}
		var mod time.Time
		if fi, err := e.Info(); err == nil {
			mod = fi.ModTime()
		}
		if !retained(e.Name()) {
			if strings.HasSuffix(e.Name(), ".tmp") {
				_ = os.Remove(filepath.Join(s.o.Receipts, e.Name()))
			}
			continue
		}
		files = append(files, file{e.Name(), mod})
	}
	if len(files) <= keep {
		return 0, nil
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].mod.Equal(files[j].mod) {
			return files[i].mod.Before(files[j].mod)
		}
		return files[i].name < files[j].name
	})
	n := 0
	var errs []error
	for _, f := range files[:len(files)-keep] {
		if err := os.Remove(filepath.Join(s.o.Receipts, f.name)); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("cleanup receipt: evict %s: %w", f.name, err))
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// lost reads at most ssh.MaxLostReceipts receipts of the owner's other
// instances, in name order, without removing them: the host acknowledges
// what it handled. A receipt that cannot be decoded is kept as ".corrupt"
// and reported once as a problem; one that cannot be read stays and is
// reported again.
func (s *server) lost(owner string) ([]ssh.CleanupReceipt, []string) {
	if s.receiptsOff() {
		return nil, nil
	}
	ents, err := os.ReadDir(s.o.Receipts)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []string{fmt.Sprintf("list the cleanup receipts: %v", err)}
	}
	var out []ssh.CleanupReceipt
	var problems []string
	for _, e := range ents {
		if len(out) == ssh.MaxLostReceipts {
			break
		}
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasPrefix(name, owner+"~") || !strings.HasSuffix(name, ".json") || name == receiptFile(owner, s.o.Instance) {
			continue
		}
		p := filepath.Join(s.o.Receipts, name)
		b, err := readBounded(p, maxReceiptBytes)
		if err != nil && !errors.Is(err, errTooLarge) {
			problems = append(problems, fmt.Sprintf("read the cleanup receipt %s: %v", name, err))
			continue
		}
		var r ssh.CleanupReceipt
		if err == nil {
			err = json.Unmarshal(b, &r)
		}
		if err == nil && r.Instance != strings.TrimSuffix(strings.TrimPrefix(name, owner+"~"), ".json") {
			err = errors.New("its instance does not match its name")
		}
		if err != nil {
			kept := p + ".corrupt"
			if rerr := os.Rename(p, kept); rerr != nil {
				problems = append(problems, fmt.Sprintf("the cleanup receipt %s is unreadable (%v) and could not be set aside: %v", name, err, rerr))
			} else {
				problems = append(problems, fmt.Sprintf("the cleanup receipt %s is unreadable (%v); kept as %s", name, err, filepath.Base(kept)))
			}
			continue
		}
		out = append(out, r)
	}
	return out, problems
}

var errTooLarge = errors.New("receipt too large")

// adopt re-files, under the directory's lock, the receipts of the former
// owners as owner's, so lost reports them and ack removes them. A receipt
// whose new name is taken stays and is reported.
func (s *server) adopt(owner string, former []string) []string {
	if s.receiptsOff() || len(former) == 0 {
		return nil
	}
	ents, err := os.ReadDir(s.o.Receipts)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return []string{fmt.Sprintf("list the cleanup receipts: %v", err)}
	}
	unlock, err := lockReceipts(s.o.Receipts)
	if err != nil {
		return []string{err.Error()}
	}
	defer unlock()
	var problems []string
	for _, e := range ents {
		name := e.Name()
		if !e.Type().IsRegular() || !strings.HasSuffix(name, ".json") {
			continue
		}
		for _, f := range former {
			rest, ok := strings.CutPrefix(name, f+"~")
			if !ok {
				continue
			}
			to := filepath.Join(s.o.Receipts, owner+"~"+rest)
			if _, err := os.Lstat(to); err == nil {
				problems = append(problems, fmt.Sprintf("the cleanup receipt %s of the former owner %s is kept: %s exists", name, f, filepath.Base(to)))
			} else if err := os.Rename(filepath.Join(s.o.Receipts, name), to); err != nil && !os.IsNotExist(err) {
				problems = append(problems, fmt.Sprintf("re-file the cleanup receipt %s: %v", name, err))
			}
			break
		}
	}
	return problems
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
		return nil, errTooLarge
	}
	return b, nil
}

// ack removes the owner's receipts the host handled.
func (s *server) ack(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.AckParams](raw)
	if err != nil {
		return nil, err
	}
	if s.receiptsOff() {
		return struct{}{}, nil
	}
	owner := s.receiptOwner()
	var errs []error
	for _, inst := range p.Instances {
		if !ssh.ValidOwner(inst) {
			return nil, herr.Newf(jsonrpc.ReasonInvalidParams, "instance %q is not a file name", inst)
		}
		if err := os.Remove(filepath.Join(s.o.Receipts, receiptFile(owner, inst))); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("remove acknowledged receipts: %w", err)
	}
	return struct{}{}, nil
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
		ssh.MethodStat:       s.stat,
		ssh.MethodList:       s.list,
		ssh.MethodWrite:      s.write,
		ssh.MethodDelete:     s.delete,
		ssh.MethodMove:       s.move,
		ssh.MethodWatch:      s.watch,
		ssh.MethodRun:        s.runProgram,
		ssh.MethodRunStop:    s.runStop,
		ssh.MethodTermOpen:   s.termOpen,
		ssh.MethodTermResize: s.termResize,
		ssh.MethodTermSignal: s.termSignal,
		ssh.MethodAckLost:    s.ack,
	}
	if s.o.NoWatchMethod {
		delete(m, ssh.MethodWatch)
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
	if p.Owner != "" && !ssh.ValidOwner(p.Owner) {
		return nil, herr.Newf(jsonrpc.ReasonInvalidParams, "receipt owner %q is not a file name", p.Owner)
	}
	if err := ssh.ValidFormer(p.Owner, p.Former); err != nil || (len(p.Former) > 0 && p.Owner == "") {
		return nil, herr.Newf(jsonrpc.ReasonInvalidParams, "former receipt owners %q of %q: %v", p.Former, p.Owner, err)
	}
	s.mu.Lock()
	if p.LeaseMillis > 0 {
		s.lease = time.Duration(p.LeaseMillis) * time.Millisecond
	}
	s.owner = p.Owner
	if p.Workspace != "" && s.wsErr == nil && s.wsPol.WriteRoots()[0].Path != p.Workspace {
		s.wsPol, s.wsErr = sandbox.Policy{}, herr.Newf(wfs.CodeSandboxDenied, "the remote workspace resolves to %s now, not %s as when the connection started", s.wsPol.WriteRoots()[0].Path, p.Workspace)
	}
	ws := ""
	if s.wsErr == nil {
		ws = s.wsPol.WriteRoots()[0].Path
	}
	s.mu.Unlock()
	problems := s.adopt(p.Owner, p.Former)
	lost, more := s.lost(s.receiptOwner())
	problems = append(problems, more...)
	return ssh.HelloResult{Protocol: s.o.Protocol, Digest: s.o.Digest, Instance: s.o.Instance, Pid: os.Getpid(), OS: runtime.GOOS, Arch: runtime.GOARCH,
		Lost: lost, ReceiptProblems: problems, Workspace: ws}, nil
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

// fileType names the type of m as the fs seam does.
func fileType(m fs.FileMode) string {
	switch {
	case m.IsRegular():
		return string(wfs.TypeFile)
	case m.IsDir():
		return string(wfs.TypeDir)
	case m&fs.ModeSymlink != 0:
		return string(wfs.TypeSymlink)
	}
	return string(wfs.TypeOther)
}

func (s *server) stat(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.StatParams](raw)
	if err != nil {
		return nil, err
	}
	path, err := filepath.Abs(s.path(p.Path))
	if err != nil {
		return nil, herr.Wrap(wfs.CodeInvalidPath, err, p.Path)
	}
	// The local provider's Stat, so its version token is the one a guard of a
	// mutation (made by the same provider) compares.
	in, err := s.files.Stat(ctx, wfs.Ref{Path: path, NoFollowFinal: p.NoFollow})
	if err != nil {
		return nil, err
	}
	res := ssh.StatResult{Path: in.Target.Display}
	if in.Exists {
		res.Exists, res.Type, res.Size, res.Meta = true, string(in.Type), in.Size, in.Version.Meta
	}
	return res, nil
}

func (s *server) list(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.ListParams](raw)
	if err != nil {
		return nil, err
	}
	return s.listDir(p)
}

// listDir lists p.Path's entries, at most p.Limit of them when it is positive.
func (s *server) listDir(p ssh.ListParams) (ssh.ListResult, error) {
	ents, err := os.ReadDir(s.path(p.Path))
	if err != nil {
		if fi, serr := os.Stat(s.path(p.Path)); serr == nil && !fi.IsDir() {
			return ssh.ListResult{}, herr.Newf(wfs.CodeNotDirectory, "%s is not a directory", p.Path)
		}
		return ssh.ListResult{}, fsError(p.Path, err)
	}
	res := ssh.ListResult{Entries: []ssh.ListEntry{}}
	for _, e := range ents {
		if p.Limit > 0 && len(res.Entries) == p.Limit {
			res.Truncated = true
			break
		}
		le := ssh.ListEntry{Name: e.Name(), Type: fileType(e.Type())}
		if fi, err := e.Info(); err == nil {
			le.Size, le.ModTime = fi.Size(), fi.ModTime().UTC()
		}
		res.Entries = append(res.Entries, le)
	}
	return res, nil
}

// watch writes p.Path's listing to the request's stream at once and after
// every change the shared watch service reports, until the host closes the
// stream or the request ends (DH-D-SANDBOX-10). A helper that cannot watch
// says ssh/unsupported-remote before claiming the stream, and the host polls.
func (s *server) watch(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.WatchParams](raw)
	if err != nil {
		return nil, err
	}
	if s.o.NoWatch {
		return nil, herr.New(ssh.ReasonUnsupportedRemote, "this helper cannot watch")
	}
	// A path that cannot be listed is refused with its own error, not taken
	// for a host that cannot watch.
	if _, err := s.listDir(ssh.ListParams{Path: p.Path, Limit: 1}); err != nil {
		return nil, err
	}
	svc := watch.New(watch.Options{})
	defer svc.Close()
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	kick := make(chan struct{}, 1)
	w, err := svc.Watch(wctx, watch.Target{Path: s.path(p.Path)}, func(error) {
		select {
		case kick <- struct{}{}:
		default:
		}
	})
	if err != nil {
		return nil, herr.Wrap(ssh.ReasonUnsupportedRemote, err, "watch "+p.Path)
	}
	defer w.Close()
	st, err := s.claim(ctx, p.Stream)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	go func() {
		// The host closing its end of the stream ends the watch.
		_, _ = io.Copy(io.Discard, st)
		cancel()
	}()
	enc := json.NewEncoder(st)
	for {
		// Listed after the watch is in place, so no change between is missed.
		l, err := s.listDir(ssh.ListParams{Path: p.Path, Limit: p.Limit})
		if err != nil {
			return nil, err
		}
		mode := "notify"
		if w.Mode() == watch.Poll {
			mode = "poll"
		}
		if enc.Encode(ssh.WatchListing{Mode: mode, Entries: l.Entries, Truncated: l.Truncated}) != nil {
			return struct{}{}, nil
		}
		select {
		case <-kick:
		case <-wctx.Done():
			return struct{}{}, nil
		}
	}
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
// plus env. An unbounded (danger-full-access) call runs it unconfined, reported
// as such; any other is confined on this host by the helper's own sandbox seam
// under the call's bounds, its write roots narrowed to the workspace, or
// refused (sandbox/unavailable when no backend here passed its probe), never
// run wider than it was granted.
func (s *server) spec(ctx context.Context, argv []string, dir string, env []string, unbounded bool, b ssh.Bounds) (subprocess.Spec, *pins, error) {
	if len(argv) == 0 {
		return subprocess.Spec{}, nil, herr.New(subprocess.ReasonEmptyArgv, "no program")
	}
	e := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{Entries: env})
	prog := argv[0]
	if !filepath.IsAbs(prog) {
		p, err := subprocess.Lookup(prog, e)
		if err != nil {
			return subprocess.Spec{}, nil, err
		}
		prog = p
	}
	argv = append([]string{prog}, argv[1:]...)
	var plan sandbox.Launch
	var pn *pins
	if unbounded {
		req, err := parseRequire(b.Require)
		if err != nil {
			return subprocess.Spec{}, nil, err
		}
		pol, err := remote.Unbounded()
		if err == nil && req == sandbox.RequireFull {
			err = herr.New(sandbox.CodeEnforcementInsufficient, "an unbounded remote command is not confined and the call requires full enforcement")
		}
		if err == nil {
			plan, err = sandbox.Helper(pol, "ssh remote command")
		}
		if err != nil {
			return subprocess.Spec{}, nil, err
		}
	} else {
		pol, p, err := s.bounded(b)
		if err != nil {
			return subprocess.Spec{}, nil, err
		}
		svc, err := s.confiner()
		if err == nil {
			plan, err = svc.Prepare(ctx, pol, argv)
		}
		if err != nil {
			p.end()
			return subprocess.Spec{}, nil, err
		}
		pn = p
	}
	if dir == "" {
		dir = s.o.Workspace
	} else {
		dir = s.path(dir)
	}
	// The confinement is reported as data in the reply.
	return subprocess.Spec{Argv: argv, Dir: dir, Env: e, Grace: 2 * time.Second, Launch: plan}, pn, nil
}

// bounded is the policy of a confined start: read-only, or workspace-write
// with the call's roots narrowed to the helper's workspace and pinned (pin.go),
// with the locks the start holds.
func (s *server) bounded(b ssh.Bounds) (sandbox.Policy, *pins, error) {
	mode, err := sandbox.ParseMode(b.Mode)
	if err != nil {
		return sandbox.Policy{}, nil, err
	}
	req, err := parseRequire(b.Require)
	if err != nil {
		return sandbox.Policy{}, nil, err
	}
	if mode != sandbox.WorkspaceWrite {
		pol, err := remote.Program(mode, b.Network, req)
		return pol, nil, err
	}
	ws, err := s.policy()
	if err != nil {
		return sandbox.Policy{}, nil, err
	}
	root := ws.WriteRoots()[0].Path
	keep, err := narrow(root, b.Roots)
	if err != nil {
		return sandbox.Policy{}, nil, err
	}
	// A root inside another is covered by it. The backend gets the same roots
	// as the locks and the walk, so it never opens a directory the locks do not
	// protect (another program sharing the outer root could swap an inner one).
	keep = outermost(keep)
	// Locks first, so the walk's answer holds until the backend binds.
	pn, err := pin(s.o.Locks, keep)
	if err != nil {
		return sandbox.Policy{}, nil, err
	}
	pol, err := remote.Program(mode, b.Network, req, keep...)
	if err == nil {
		err = pinned(root, s.wsDir, keep)
	}
	if err != nil {
		pn.end()
		return sandbox.Policy{}, nil, err
	}
	return pol, pn, nil
}

// parseRequire is the wire requirement r; empty is "any".
func parseRequire(r string) (sandbox.Require, error) {
	switch sandbox.Require(r) {
	case "", sandbox.RequireAny:
		return sandbox.RequireAny, nil
	case sandbox.RequireFull:
		return sandbox.RequireFull, nil
	}
	return "", herr.Newf(ssh.ReasonProtocol, "unknown enforcement requirement %q", r)
}

// confiner is the helper's own sandbox seam, made on the first confined start:
// this host's chain (bubblewrap, then Landlock), probed here, its launch stage
// this binary (dsh serves it before anything else). Only a Linux helper
// confines; a chain with no passing backend refuses every confined start.
func (s *server) confiner() (*sblocal.Service, error) {
	s.confOnce.Do(func() {
		if runtime.GOOS != "linux" {
			s.confErr = herr.Newf(sandbox.CodeUnavailable, "the remote helper confines programs only on Linux, not %s", runtime.GOOS)
			return
		}
		s.conf, s.confErr = sblocal.New(s.run, sblocal.Config{}, sblocal.Platform())
	})
	return s.conf, s.confErr
}

// runCtl is one proc.run as proc.stop sees it.
type runCtl struct {
	created time.Time
	stop    context.CancelCauseFunc // set once the run is registered
	asked   bool                    // a proc.stop arrived
	done    chan struct{}           // closed when the run has ended
	err     error                   // why the stop failed; set before done closes
	once    sync.Once
}

func (r *runCtl) end(err error) {
	r.once.Do(func() {
		r.err = err
		close(r.done)
	})
}

// runFor is the record of the run on stream, made when missing; s.mu is held.
// Records of ended runs and of stops whose run never came are dropped after
// runKeep.
func (s *server) runFor(stream uint32) *runCtl {
	if r := s.runs[stream]; r != nil {
		return r
	}
	for k, r := range s.runs {
		if time.Since(r.created) < runKeep {
			continue
		}
		select {
		case <-r.done:
			delete(s.runs, k)
		default:
			if r.stop == nil {
				r.end(nil)
				delete(s.runs, k)
			}
		}
	}
	r := &runCtl{created: time.Now(), done: make(chan struct{})}
	s.runs[stream] = r
	return r
}

// errStopAsked is the cause of a run proc.stop ended.
var errStopAsked = errors.New("the host asked to stop the program")

// errLeftovers is the stop cause of what a program left running when it exited.
var errLeftovers = errors.New("the program exited; what it left running is stopped with it")

// runStop stops the run on the stream and answers once it has ended: success
// only when its tree stopped or it had already ended.
func (s *server) runStop(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.RunStopParams](raw)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	r := s.runFor(p.Stream)
	r.asked = true
	if r.stop != nil {
		r.stop(errStopAsked)
	}
	s.mu.Unlock()
	select {
	case <-r.done:
		if r.err != nil {
			return nil, r.err
		}
		return struct{}{}, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func (s *server) runProgram(ctx context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.RunParams](raw)
	if err != nil {
		return nil, err
	}
	// The program lives while the request (ended by $/cancel), a proc.stop and
	// the helper all leave it; any of them ending stops its whole tree, awaited
	// before replying. A proc.stop waits for that and reports a failed stop.
	life, cancel := context.WithCancelCause(s.run)
	defer cancel(nil)
	s.mu.Lock()
	r := s.runFor(p.Stream)
	r.stop = cancel
	asked := r.asked
	s.mu.Unlock()
	var stopErr error
	defer func() { r.end(stopErr) }()
	if asked {
		return nil, errStopAsked
	}
	st, err := s.claim(ctx, p.Stream)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	spec, pn, err := s.spec(ctx, p.Argv, p.Dir, p.Env, p.Unbounded, p.Bounds)
	if err != nil {
		return nil, err
	}
	defer pn.end()
	spec.Stdout, spec.Stderr = st, st
	if p.Stdin != nil {
		spec.Stdin = subprocess.StdinData(p.Stdin)
	}
	unhook := context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
	defer unhook()
	pr, err := subprocess.Start(life, spec)
	pn.launched()
	if err != nil {
		return nil, err
	}
	defer s.track()()
	_ = pr.Wait()
	// Wait covers the direct child only. Whether it exited or was stopped, what
	// is left of its tree (a descendant with its own stdio) is stopped and
	// awaited before the run is reported or a proc.stop answered, as a local
	// one-shot command's is; a tree that will not go is outcome unknown.
	stopped := life.Err() != nil
	cause := context.Cause(life)
	if !stopped {
		cause = errLeftovers
	}
	sctx, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer done()
	stopErr = pr.Stop(sctx, cause)
	if stopErr == nil {
		stopErr = s.o.StopFault
	}
	if stopErr != nil {
		stopErr = herr.Wrap(ssh.ReasonOutcomeUnknown, stopErr, "the helper could not stop the program's tree")
		_ = st.Reset()
		return nil, stopErr
	}
	if stopped {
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
	spec, pn, err := s.spec(ctx, p.Argv, p.Dir, p.Env, p.Unbounded, p.Bounds)
	if err != nil {
		return nil, err
	}
	defer pn.end()
	t, err := subprocess.StartTerminal(s.run, spec, proc.Size{Cols: p.Cols, Rows: p.Rows})
	pn.launched()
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

// termSignal sends a signal to the program in the terminal on a stream.
func (s *server) termSignal(_ context.Context, raw json.RawMessage) (any, error) {
	p, err := decode[ssh.SignalParams](raw)
	if err != nil {
		return nil, err
	}
	sig, ok := ssh.ParseSignal(p.Signal)
	if !ok {
		return nil, herr.Newf(jsonrpc.ReasonInvalidParams, "signal %q", p.Signal)
	}
	s.mu.Lock()
	t := s.terms[p.Stream]
	s.mu.Unlock()
	if t == nil {
		return nil, herr.Newf(ssh.ReasonProtocol, "no terminal on stream %d", p.Stream)
	}
	return struct{}{}, t.Signal(sig)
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

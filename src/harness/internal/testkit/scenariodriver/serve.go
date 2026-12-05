//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/home"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
	"github.com/smartpcr/agent-plugin/src/sdk/sdk"
)

// ClaudeCodeItem is the testhook Claude Code route item serve --insert knows.
const ClaudeCodeItem = "llm.testkit-claude-code"

// TokenHeader carries the state file's token on every loopback call; a call
// without it is refused, so another local user cannot drive the serve.
const TokenHeader = "X-Dsh-Driver-Token"

// TurnWait bounds a verb's wait for its turn (run completion, turn/start).
const TurnWait = 45 * time.Second

// ServeOptions configure one serve.
type ServeOptions struct {
	Home, Proc string
	// Bin is the dsh binary; empty takes $DSH_BIN.
	Bin string
	// Layers are --layer files passed to dsh in order.
	Layers []string
	// Insert names catalogue items to insert with a driver-written config; only
	// ClaudeCodeItem, over the claude program on PATH, is known (STORE-2).
	Insert []string
	// Route and Model, when Route is set, name the model of every session the
	// serve creates or resumes.
	Route, Model string
	// Replay, when positive, adds a keyless llm.replay layer of that many
	// "Done." replies and, when Route is empty, selects it.
	Replay int
	// Script, when set, names an authored replay script in place of Replay's
	// "Done." replies: only Tools3Script (DH-E-TOOLS-3), whose serve also
	// allows every approval once.
	Script string
	// Answerer is Tools2Script's: "none" serves no approval handler, else the
	// handler answers as each tools2-call's answerer.
	Answerer string
	// Workspace, when set, is the dsh child's working directory and the cwd of
	// every session the serve creates (STORE-2); empty is the driver's own.
	Workspace string
	// Stderr receives dsh's diagnostics.
	Stderr io.Writer
	// Ready, when set, is called with the state once it is written.
	Ready func(State)
}

// server is one serve's live state.
type server struct {
	h     *sdk.Harness
	state State
	cwd   string
	model *protocol.ModelRoute
	// script is ServeOptions.Script.
	script string
	// answer is Tools2Script's current answerer; nil when the serve has none.
	answer *atomic.Pointer[string]
	// loop is Tools4Script's running loop session's directory.
	loop atomic.Pointer[string]

	mu       sync.Mutex
	sessions map[string]*sdk.Session
	// resuming holds the in-flight Resume per session id, so concurrent verbs
	// on one unheld session share a single Resume (and lease) instead of racing.
	resuming map[string]*resumeCall
}

// resumeCall is one in-flight Resume; done closes once ses or err is set.
type resumeCall struct {
	done chan struct{}
	ses  *sdk.Session
	err  error
}

// Serve runs dsh as its stdio child until the child exits or ctx ends, serving
// the verbs' API meanwhile. It returns nil when the child exited (killed or
// not): the STORE templates run serve in the foreground and judge the child.
func Serve(ctx context.Context, o ServeOptions) error {
	if err := CheckProc(o.Proc); err != nil {
		return err
	}
	if o.Home == "" {
		return Usagef("serve needs --home")
	}
	root, err := filepath.Abs(o.Home)
	if err != nil {
		return err
	}
	env := subprocess.BuildEnv(os.Environ(), subprocess.EnvOptions{})
	bin, err := resolveBin(o.Bin, env)
	if err != nil {
		return err
	}
	argv := []string{bin, "--home", root}
	for _, l := range o.Layers {
		argv = append(argv, "--layer", l)
	}
	for _, item := range o.Insert {
		var path string
		switch item {
		case ClaudeCodeItem:
			path, err = writeClaudeLayer(root, o.Proc, env)
		case UploadHoldItem:
			path, err = writeHoldLayer(root, o.Proc)
		default:
			return Usagef("serve --insert knows only %s and %s, not %q", ClaudeCodeItem, UploadHoldItem, item)
		}
		if err != nil {
			return err
		}
		argv = append(argv, "--layer", path)
	}
	var handlers sdk.Handlers
	var answer *atomic.Pointer[string]
	switch o.Script {
	case "":
	case Tools3Script:
		if o.Replay > 0 {
			return Usagef("serve --script and --replay exclude each other")
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		path, err := writeReplies(root, o.Proc, tools3Replies(exe, tools3PidsFile(root, o.Proc)))
		if err != nil {
			return err
		}
		shell, err := writeTools3Layer(root, o.Proc)
		if err != nil {
			return err
		}
		argv = append(argv, "--layer", path, "--layer", shell)
		if o.Route == "" {
			o.Route, o.Model = ReplayRoute, ReplayModel
		}
		handlers.Approval = allowOnce
	case Tools4Script:
		if o.Replay > 0 {
			return Usagef("serve --script and --replay exclude each other")
		}
		path, err := writeReplies(root, o.Proc, tools4Replies())
		if err != nil {
			return err
		}
		shell, err := writeTools4Layer(root, o.Proc)
		if err != nil {
			return err
		}
		argv = append(argv, "--layer", path, "--layer", shell)
		if o.Route == "" {
			o.Route, o.Model = ReplayRoute, ReplayModel
		}
		handlers.Approval = allowOnce
	case Ptc3Script:
		if o.Replay > 0 {
			return Usagef("serve --script and --replay exclude each other")
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		replies, member := ptc3Replies(exe, tools3PidsFile(root, o.Proc), bin)
		path, err := writeReplies(root, o.Proc, replies, member, member)
		if err != nil {
			return err
		}
		layer, err := writePtc3Layer(root, o.Proc)
		if err != nil {
			return err
		}
		argv = append(argv, "--layer", path, "--layer", layer)
		if o.Route == "" {
			o.Route, o.Model = ReplayRoute, ReplayModel
		}
		handlers.Approval = allowOnce
	case Ptc4Script:
		if o.Replay > 0 {
			return Usagef("serve --script and --replay exclude each other")
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		replies, members, err := ptc4Replies(root, o.Proc, exe, bin)
		if err != nil {
			return err
		}
		path, err := writeReplies(root, o.Proc, replies, members...)
		if err != nil {
			return err
		}
		layer, err := writePtcLayer(root, o.Proc, "ptc4", ptc4Budget)
		if err != nil {
			return err
		}
		argv = append(argv, "--layer", path, "--layer", layer)
		if o.Route == "" {
			o.Route, o.Model = ReplayRoute, ReplayModel
		}
		handlers.Approval = allowOnce
	case Ptc2Script, Ptc2NarrowScript:
		if o.Replay > 0 {
			return Usagef("serve --script and --replay exclude each other")
		}
		replies, members := ptc2Replies(o.Script == Ptc2NarrowScript)
		path, err := writeReplies(root, o.Proc, replies, members...)
		if err != nil {
			return err
		}
		layer, err := writePtc2Layer(root, o.Proc, o.Script == Ptc2NarrowScript)
		if err != nil {
			return err
		}
		argv = append(argv, "--layer", path, "--layer", layer)
		if o.Route == "" {
			o.Route, o.Model = ReplayRoute, ReplayModel
		}
		handlers.Approval = ptc2Answerer
	case Storage3Script:
		if o.Replay > 0 {
			return Usagef("serve --script and --replay exclude each other")
		}
		if o.Workspace == "" {
			o.Workspace = Storage3Workspace(root)
		}
		layer, stop, err := storage3Serve(root, o.Proc, o.Workspace, bin)
		if err != nil {
			return err
		}
		defer stop()
		argv = append(argv, "--layer", layer)
		if o.Route == "" {
			o.Route, o.Model = Storage3Route, Storage3Model
		}
		handlers.Approval = allowOnce
	case Jobs1Script:
		if o.Replay > 0 {
			return Usagef("serve --script and --replay exclude each other")
		}
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		layers, stop, err := jobs1Serve(root, o.Proc, exe)
		if err != nil {
			return err
		}
		defer stop()
		for _, l := range layers {
			argv = append(argv, "--layer", l)
		}
		if o.Route == "" {
			o.Route, o.Model = Storage3Route, Storage3Model
		}
		handlers.Approval = allowOnce
	case Cli3Script:
		if o.Replay > 0 {
			return Usagef("serve --script and --replay exclude each other")
		}
		file := cli3ScriptFile(root, o.Proc)
		if err := writeFile(file, []byte(cli3ScriptText())); err != nil {
			return err
		}
		path, err := writeReplies(root, o.Proc, cli3Replies(file))
		if err != nil {
			return err
		}
		shell, err := writeCli3Layer(root, o.Proc)
		if err != nil {
			return err
		}
		argv = append(argv, "--layer", path, "--layer", shell)
		if o.Route == "" {
			o.Route, o.Model = ReplayRoute, ReplayModel
		}
		handlers.Approval = allowOnce
	case Tools2Script:
		if o.Replay > 0 {
			return Usagef("serve --script and --replay exclude each other")
		}
		if o.Answerer != "" && o.Answerer != Tools2None {
			return Usagef("serve --answerer is %s or absent, not %q", Tools2None, o.Answerer)
		}
		path, err := writeReplies(root, o.Proc, tools2Replies())
		if err != nil {
			return err
		}
		shell, err := writeTools2Layer(root, o.Proc)
		if err != nil {
			return err
		}
		argv = append(argv, "--layer", path, "--layer", shell)
		if o.Route == "" {
			o.Route, o.Model = ReplayRoute, ReplayModel
		}
		if o.Answerer == "" {
			answer = &atomic.Pointer[string]{}
			handlers.Approval = tools2Answerer(answer)
		}
	default:
		return Usagef("serve --script knows only %s, %s, %s, %s, %s, %s, %s, %s, %s and %s, not %q", Tools3Script, Cli3Script, Tools2Script, Tools4Script, Ptc2Script, Ptc2NarrowScript, Ptc3Script, Ptc4Script, Storage3Script, Jobs1Script, o.Script)
	}
	if o.Answerer != "" && o.Script != Tools2Script {
		return Usagef("serve --answerer needs --script %s", Tools2Script)
	}
	if o.Replay > 0 {
		path, err := writeReplay(root, o.Proc, o.Replay)
		if err != nil {
			return err
		}
		argv = append(argv, "--layer", path)
		if o.Route == "" {
			o.Route, o.Model = ReplayRoute, ReplayModel
		}
	}
	argv = append(argv, "--profile", "sdk")

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	childIn, hostOut, err := os.Pipe()
	if err != nil {
		return err
	}
	hostIn, childOut, err := os.Pipe()
	if err != nil {
		_ = childIn.Close()
		_ = hostOut.Close()
		return err
	}
	stderr := o.Stderr
	if stderr == nil {
		stderr = subprocess.Discard
	}
	proc, err := subprocess.Start(ctx, subprocess.Spec{
		Argv: argv, Env: env, Dir: o.Workspace, Stdin: childIn, Stdout: childOut, Stderr: stderr,
		Launch: sandbox.Trusted("scenario driver: the dsh under test, run by a scenario on a scenario home"),
	})
	// The child holds its own copies of its ends; the driver keeps only its own.
	_ = childIn.Close()
	_ = childOut.Close()
	if err != nil {
		_ = hostOut.Close()
		_ = hostIn.Close()
		return fmt.Errorf("start %s: %w", bin, err)
	}
	defer func() { _ = hostIn.Close() }()
	h, err := sdk.Connect(ctx, sdk.Transport{In: hostIn, Out: hostOut}, sdk.Options{
		ClientInfo: protocol.Implementation{Name: "dsh-scenario-driver", Version: "1"},
		Handlers:   handlers,
	})
	if err != nil {
		_ = proc.Kill()
		_ = proc.Wait()
		return fmt.Errorf("connect to %s: %w", bin, err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = proc.Kill()
		_ = proc.Wait()
		return err
	}
	cwd := o.Workspace
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	srv := &server{h: h, cwd: cwd, model: o.route(), script: o.Script, answer: answer, sessions: map[string]*sdk.Session{}, resuming: map[string]*resumeCall{}, state: State{
		Proc: o.Proc, DriverPid: os.Getpid(), DshPid: proc.Pid(), DshPidStart: subprocess.PidStart(proc.Pid()), Addr: ln.Addr().String(),
		Token: newToken(), Home: root, StartedAt: time.Now().UTC(),
	}}
	if err := writeJSON(StatePath(root, o.Proc), srv.state); err != nil {
		_ = ln.Close()
		_ = proc.Kill()
		_ = proc.Wait()
		return err
	}
	if o.Ready != nil {
		o.Ready(srv.state)
	}
	hs := &http.Server{Handler: srv, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = hs.Serve(ln) }()

	select {
	case <-proc.Exited():
	case <-h.Done():
		// The SDK connection is gone but the child may live on: give it StopWait
		// to exit on its own (or ctx to end), then kill it.
		stopChild(ctx, proc)
	case <-ctx.Done():
		closeCtx, cancelClose := context.WithTimeout(context.WithoutCancel(ctx), StopWait)
		_ = h.Close(closeCtx)
		cancelClose()
		stopChild(context.Background(), proc)
	}
	_ = hs.Close()
	_ = proc.Wait()
	// A stale state file names a dead pid; kill is idempotent on it, and a new
	// serve for the same proc overwrites it.
	_ = os.Remove(StatePath(root, o.Proc))
	return nil
}

// StopWait bounds how long serve waits for its child to exit once the SDK
// connection is gone or serve is cancelled, before it kills the child.
const StopWait = 5 * time.Second

// stopChild waits up to StopWait (or until ctx ends) for proc to exit, then
// kills it and waits for the exit.
func stopChild(ctx context.Context, proc *subprocess.Process) {
	t := time.NewTimer(StopWait)
	defer t.Stop()
	select {
	case <-proc.Exited():
		return
	case <-t.C:
	case <-ctx.Done():
	}
	_ = proc.Kill()
	<-proc.Exited()
}

func resolveBin(bin string, env subprocess.Env) (string, error) {
	if bin == "" {
		bin = os.Getenv("DSH_BIN")
	}
	if bin == "" {
		return "", Usagef("serve needs --bin or $DSH_BIN")
	}
	if filepath.IsAbs(bin) {
		return bin, nil
	}
	if strings.ContainsAny(bin, `/\`) {
		return filepath.Abs(bin)
	}
	return subprocess.Lookup(bin, env)
}

func writeFile(path string, data []byte) error {
	if err := home.EnsurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// Call is one verb sent to serve.
type Call struct {
	Verb    string `json:"verb"`
	Session string `json:"session,omitempty"`
	Text    string `json:"text,omitempty"`
	// Image is a file the prompt carries inline after its text (DH-E-STORAGE-2);
	// serve reads it, so it is a path on serve's machine.
	Image string `json:"image,omitempty"`
	// Mode and Pids are tools3-call's: the mode (deadline or cancel) and the
	// directory the fixture records its pids under.
	Mode string `json:"mode,omitempty"`
	Pids string `json:"pids,omitempty"`
	// Work and File are tools2-call's: the run's work directory and target file.
	Work string `json:"work,omitempty"`
	File string `json:"file,omitempty"`
}

// Reply is serve's answer: Lines on success, or Code and Error on a refusal.
type Reply struct {
	Lines []string `json:"lines,omitempty"`
	Code  string   `json:"code,omitempty"`
	Error string   `json:"error,omitempty"`
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/call" {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get(TokenHeader) != s.state.Token {
		http.Error(w, "driver/token: the token does not match the state file", http.StatusForbidden)
		return
	}
	var c Call
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&c); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), TurnWait)
	defer cancel()
	lines, err := s.do(ctx, c)
	rep := Reply{Lines: lines}
	if err != nil {
		rep.Code, rep.Error = refusalCode(err), err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rep)
}

// refusalCode is the host's reason for an RPC refusal, else driver/failed.
func refusalCode(err error) string {
	var re *jsonrpc.Error
	if errors.As(err, &re) && re.Reason != "" {
		return re.Reason
	}
	var rf *Refusal
	if errors.As(err, &rf) {
		return rf.Code
	}
	return "driver/failed"
}

func (s *server) do(ctx context.Context, c Call) ([]string, error) {
	switch c.Verb {
	case "pid":
		return []string{fmt.Sprintf("pid=%d", s.state.DshPid)}, nil
	case "create":
		in, err := input(c)
		if err != nil {
			return nil, err
		}
		ses, err := s.h.Create(ctx, sdk.CreateOptions{Cwd: s.cwd, Model: s.model})
		if err != nil {
			return nil, err
		}
		s.keep(ses)
		lines := []string{"session=" + ses.ID}
		res, err := ses.Run(ctx, in)
		if err != nil {
			return lines, err
		}
		return append(lines, "finish="+res.FinishReason, "reply="+oneLine(res.FinalResponse)), nil
	case "resume":
		in, err := input(c)
		if err != nil {
			return nil, err
		}
		ses, err := s.session(ctx, c.Session)
		if err != nil {
			return nil, err
		}
		res, err := ses.Run(ctx, in)
		if err != nil {
			return nil, err
		}
		return []string{"session=" + ses.ID, "finish=" + res.FinishReason, "reply=" + oneLine(res.FinalResponse)}, nil
	case "acquire":
		ses, err := s.session(ctx, c.Session)
		if err != nil {
			return nil, err
		}
		return []string{"session=" + ses.ID}, nil
	case "begin":
		return s.begin(ctx, c)
	case "upload-begin":
		return s.uploadBegin(ctx, c)
	case "tools3-call":
		return s.tools3Call(ctx, c)
	case "cli3-call":
		return s.cli3Call(ctx, c)
	case "tools2-call":
		return s.tools2Call(ctx, c)
	case "tools4-call":
		return s.tools4Call(ctx, c)
	case "ptc2-call":
		return s.ptc2Call(ctx, c)
	case "ptc3-call":
		return s.ptc3Call(ctx, c)
	case "ptc4-call":
		return s.ptc4Call(ctx, c)
	case "jobs1-call":
		return s.jobs1Call(ctx, c)
	case "tools4-second":
		return s.tools4Second(ctx, c)
	case "log":
		return s.log(ctx, c)
	case "prompt":
		in, err := input(c)
		if err != nil {
			return nil, err
		}
		var ses *sdk.Session
		if c.Session == "" {
			ses, err = s.h.Create(ctx, sdk.CreateOptions{Cwd: s.cwd, Model: s.model})
			if err == nil {
				s.keep(ses)
			}
		} else {
			ses, err = s.session(ctx, c.Session)
		}
		if err != nil {
			return nil, err
		}
		rc, err := ses.Prompt(ctx, in)
		if err != nil {
			return nil, err
		}
		return []string{"session=" + ses.ID, "message=" + rc.MessageID}, nil
	case "close":
		s.mu.Lock()
		ses := s.sessions[c.Session]
		s.mu.Unlock()
		if ses == nil {
			return nil, Refusef("driver/not-held", "proc %s does not hold session %s", s.state.Proc, c.Session)
		}
		// A turn begin or prompt queued finishes first, so close releases an idle session.
		if err := ses.Wait(ctx); err != nil {
			return nil, err
		}
		if err := ses.Close(ctx); err != nil {
			// The host may still hold the lease: keep the session so close can be retried.
			return nil, err
		}
		s.mu.Lock()
		if s.sessions[c.Session] == ses {
			delete(s.sessions, c.Session)
		}
		s.mu.Unlock()
		return []string{"closed=" + c.Session}, nil
	}
	return nil, Usagef("serve has no verb %q", c.Verb)
}

// begin starts a turn on the session and returns once its turn/start is recorded.
func (s *server) begin(ctx context.Context, c Call) ([]string, error) {
	ses, err := s.session(ctx, c.Session)
	if err != nil {
		return nil, err
	}
	sub := ses.Events(256)
	defer sub.Close()
	rc, err := ses.Prompt(ctx, sdk.Input{Text: textOr(c.Text)})
	if err != nil {
		return nil, err
	}
	for {
		select {
		case ev, ok := <-sub.C():
			if !ok {
				return nil, fmt.Errorf("the event stream ended before turn/start: %v", sub.Err())
			}
			if ev.Type == "turn/start" {
				return []string{"session=" + ses.ID, "message=" + rc.MessageID, fmt.Sprintf("turn-start-seq=%d", ev.Seq)}, nil
			}
		case <-ctx.Done():
			return nil, fmt.Errorf("no turn/start within %s: %w", TurnWait, ctx.Err())
		}
	}
}

func (s *server) keep(ses *sdk.Session) {
	s.mu.Lock()
	s.sessions[ses.ID] = ses
	s.mu.Unlock()
}

// session is the held session id, resumed (taking its lease) when not held.
// Concurrent callers for one unheld id wait on a single in-flight Resume.
func (s *server) session(ctx context.Context, id string) (*sdk.Session, error) {
	if id == "" {
		return nil, Usagef("the verb needs --session")
	}
	s.mu.Lock()
	if ses := s.sessions[id]; ses != nil {
		s.mu.Unlock()
		return ses, nil
	}
	if rc := s.resuming[id]; rc != nil {
		s.mu.Unlock()
		select {
		case <-rc.done:
			return rc.ses, rc.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	rc := &resumeCall{done: make(chan struct{})}
	s.resuming[id] = rc
	s.mu.Unlock()

	rc.ses, rc.err = s.h.Resume(ctx, id, sdk.ResumeOptions{Model: s.model})
	s.mu.Lock()
	if rc.err == nil {
		s.sessions[id] = rc.ses
	}
	delete(s.resuming, id)
	s.mu.Unlock()
	close(rc.done)
	return rc.ses, rc.err
}

func textOr(t string) string {
	if t == "" {
		return "Say done."
	}
	return t
}

// input is c's prompt: its text, then c.Image inline as one image block whose
// type is sniffed from its bytes.
func input(c Call) (sdk.Input, error) {
	if c.Image == "" {
		return sdk.Input{Text: textOr(c.Text)}, nil
	}
	data, err := os.ReadFile(c.Image)
	if err != nil {
		return sdk.Input{}, Usagef("--image: %v", err)
	}
	return sdk.Input{Content: []protocol.ContentBlock{
		{Type: "text", Text: textOr(c.Text)},
		{Type: "image", MimeType: http.DetectContentType(data), Name: filepath.Base(c.Image), Data: base64.StdEncoding.EncodeToString(data)},
	}}, nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// route is the serve's model selection, nil when no --route was given.
func (o ServeOptions) route() *protocol.ModelRoute {
	if o.Route == "" {
		return nil
	}
	return &protocol.ModelRoute{Provider: o.Route, Model: o.Model}
}

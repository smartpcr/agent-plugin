package terminal

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	hsession "github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/proc"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/terminal/screen"
)

// promptMarker is the OSC 133;D sequence a controlled prompt prints before its text.
var promptMarker = []byte("\x1b]133;D")

// Readiness is why a Send returned (execution.md sec. 6.1), strongest first.
type Readiness string

const (
	// Completed: the request's Until matched the screen text (a bracketed
	// command's end line).
	Completed Readiness = "completed"
	// Prompt: the program printed its prompt and the cursor sits after it.
	Prompt Readiness = "prompt"
	// InferredIdle: output stopped for the idle silence.
	InferredIdle Readiness = "inferred_idle"
	// Timeout: the deadline passed first.
	Timeout Readiness = "timeout"
	// SessionExit: the program's output ended.
	SessionExit Readiness = "session_exit"
)

// SendRequest is one Send: the bytes to type and how to wait.
type SendRequest struct {
	Input []byte
	// Until reports completion from the screen text written since the send.
	Until   func(text string) bool
	Timeout time.Duration // zero: Options.SendTimeout
	Idle    time.Duration // zero: Options.IdleSilence
	// From, when set, is where Text starts instead of the row the send starts
	// on: a recovery Send reads the interrupted command's whole output.
	From Mark
}

// Result is a Send's outcome: the tier, the screen text from the row the send
// started on, and the last chunk seq it reflects.
type Result struct {
	Ready     Readiness
	Text      string
	Truncated bool
	Seq       uint64
}

// session is one terminal: its conn, screen and the pump that joins them.
type session struct {
	id, typ string
	owner   Owner
	sess    hsession.ID
	prompt  string
	conn    Conn
	opts    Options
	sendMu  sync.Mutex
	kill    context.CancelFunc // ends the program's lifetime context

	// mu is the pump's lock: screen writes, seq, size, attachments and markers.
	mu      sync.Mutex
	scr     screen.Screen
	seq     uint64
	size    proc.Size
	atts    map[*Attachment]struct{}
	markers int
	tail    []byte
	lastOut time.Time
	changed chan struct{} // closed and replaced after every chunk
	exited  bool
	done    chan struct{} // the pump has ended

	closeMu sync.Mutex
	closed  bool
}

func newSession(owner Owner, typ, prompt string, conn Conn, size proc.Size, opts Options) *session {
	s := &session{
		owner: owner, typ: typ, prompt: prompt, conn: conn, opts: opts, size: size,
		scr:     screen.New(screen.Options{Cols: size.Cols, Rows: size.Rows, History: opts.History}),
		atts:    map[*Attachment]struct{}{},
		changed: make(chan struct{}),
		done:    make(chan struct{}),
		lastOut: time.Now(),
	}
	go s.pump()
	return s
}

// pump is the session's one reader: PTY bytes go to the screen, the screen's
// replies (cursor reports, device attributes) go back to the PTY, and the chunk,
// numbered, is offered to every attachment. Viewers never answer queries.
func (s *session) pump() {
	defer close(s.done)
	buf := make([]byte, s.opts.ReadBytes)
	for {
		n, err := s.conn.Read(buf)
		if n > 0 {
			if replies := s.feed(buf[:n]); len(replies) > 0 {
				_, _ = s.conn.Write(replies)
			}
		}
		if err != nil {
			break
		}
	}
	s.mu.Lock()
	s.exited = true
	for a := range s.atts {
		a.end()
		delete(s.atts, a)
	}
	s.broadcast()
	s.mu.Unlock()
}

func (s *session) feed(p []byte) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	replies, _ := s.scr.Write(p)
	s.seq++
	joined := append(s.tail, p...)
	s.markers += bytes.Count(joined, promptMarker)
	if keep := len(promptMarker) - 1; len(joined) > keep {
		joined = joined[len(joined)-keep:]
	}
	s.tail = append([]byte(nil), joined...)
	s.lastOut = time.Now()
	chunk := append([]byte(nil), p...)
	for a := range s.atts {
		if !a.offer(Event{Seq: s.seq, Bytes: chunk}) {
			delete(s.atts, a)
		}
	}
	s.broadcast()
	return replies
}

func (s *session) broadcast() {
	close(s.changed)
	s.changed = make(chan struct{})
}

// screenErr is the screen's failure (broken emulator or released screen) as a
// terminal error, or nil. Its reads return nothing then, which must not pass
// for an empty screen. Caller holds mu.
func (s *session) screenErr() error {
	if err := s.scr.Err(); err != nil {
		return herr.Wrap(ReasonScreenFailed, err, "the terminal's screen cannot be read")
	}
	return nil
}

// atPrompt reports whether the cursor sits right after the prompt text. Caller
// holds mu.
func (s *session) atPrompt() bool {
	return s.prompt != "" && strings.HasSuffix(strings.TrimRight(s.scr.CursorPrefix(), " "), strings.TrimRight(s.prompt, " "))
}

// awaitPrompt waits for a prompting program's first prompt.
func (s *session) awaitPrompt(ctx context.Context, limit time.Duration) error {
	if s.prompt == "" {
		return nil
	}
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		ready, exited, ch, broken := s.seq > 0 && s.atPrompt(), s.exited, s.changed, s.screenErr()
		s.mu.Unlock()
		switch {
		case broken != nil:
			return herr.Wrap(ReasonSetupFailed, broken, "wait for the first prompt")
		case ready:
			return nil
		case exited:
			return herr.New(ReasonSetupFailed, "the terminal program ended before its first prompt")
		}
		select {
		case <-ch:
		case <-deadline.C:
			return herr.Newf(ReasonSetupFailed, "no prompt within %s", limit)
		case <-ctx.Done():
			return herr.Wrap(ReasonSetupFailed, context.Cause(ctx), "wait for the first prompt")
		}
	}
}

func (s *session) send(ctx context.Context, req SendRequest) (Result, error) {
	if !s.sendMu.TryLock() {
		return Result{}, herr.New(ReasonSendBusy, "another send is running on this terminal")
	}
	defer s.sendMu.Unlock()
	timeout, idle := req.Timeout, req.Idle
	if timeout <= 0 {
		timeout = s.opts.SendTimeout
	}
	if idle <= 0 {
		idle = s.opts.IdleSilence
	}
	s.mu.Lock()
	if err := s.screenErr(); err != nil {
		s.mu.Unlock()
		return Result{}, err
	}
	mark, seq0, markers0 := s.scr.Mark(), s.seq, s.markers
	if req.From.set {
		mark = req.From.at
	}
	s.mu.Unlock()
	start := time.Now()
	if len(req.Input) > 0 {
		if _, err := s.conn.Write(req.Input); err != nil {
			return Result{}, err
		}
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		if err := s.screenErr(); err != nil {
			s.mu.Unlock()
			return Result{Seq: s.seq}, err
		}
		lines, trunc := s.scr.Lines(mark)
		text := strings.Join(lines, "\n")
		res := Result{Text: text, Truncated: trunc, Seq: s.seq}
		quiet := time.Since(s.lastOut)
		if since := time.Since(start); since < quiet {
			quiet = since
		}
		// A marker after the send, or, when the PTY host dropped the OSC, the
		// prompt text alone once output has moved on.
		prompted := s.seq > seq0 && s.atPrompt() && (s.markers > markers0 || s.markers == 0)
		switch {
		case req.Until != nil && req.Until(text):
			res.Ready = Completed
		case prompted:
			res.Ready = Prompt
		case s.exited:
			res.Ready = SessionExit
		case quiet >= idle:
			res.Ready = InferredIdle
		}
		ch := s.changed
		s.mu.Unlock()
		if res.Ready != "" {
			return res, nil
		}
		idleTimer := time.NewTimer(idle - quiet)
		select {
		case <-ch:
		case <-idleTimer.C:
		case <-deadline.C:
			idleTimer.Stop()
			res.Ready = Timeout
			return res, nil
		case <-ctx.Done():
			idleTimer.Stop()
			return Result{}, context.Cause(ctx)
		}
		idleTimer.Stop()
	}
}

func (s *session) text() (string, uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.screenErr(); err != nil {
		return "", s.seq, err
	}
	lines, _ := s.scr.Lines(screen.Mark{})
	return strings.Join(lines, "\n"), s.seq, nil
}

func (s *session) mark() (Mark, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.screenErr(); err != nil {
		return Mark{}, err
	}
	return Mark{at: s.scr.Mark(), set: true}, nil
}

func (s *session) resize(size proc.Size) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.conn.Resize(size); err != nil {
		return err
	}
	if err := s.scr.Resize(size.Cols, size.Rows); err != nil {
		return err
	}
	s.size = size
	return nil
}

func (s *session) info() Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Info{ID: s.id, Type: s.typ, Owner: s.owner, Session: s.sess, Size: s.size, Seq: s.seq, Exited: s.exited, Alternate: s.scr.Alternate()}
}

func (s *session) attach(limit int) (*Attachment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.screenErr(); err != nil {
		return nil, err
	}
	a := newAttachment(s, Frame{Seq: s.seq, Size: s.size, Bytes: s.scr.Snapshot()}, limit)
	if s.exited {
		a.end()
	} else {
		s.atts[a] = struct{}{}
	}
	return a, nil
}

func (s *session) detach(a *Attachment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.atts[a]; ok {
		delete(s.atts, a)
		a.stop()
	}
}

// close stops the program, then awaits the pump; once both are done it releases
// the screen. A failed conn close is returned and may be retried.
func (s *session) close(ctx context.Context) error {
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if s.closed {
		return nil
	}
	if err := s.conn.Close(ctx); err != nil {
		return err
	}
	select {
	case <-s.done:
	case <-ctx.Done():
		return errors.Join(errors.New("terminal: the pump did not end"), context.Cause(ctx))
	}
	s.scr.Close()
	if s.kill != nil {
		s.kill()
	}
	s.closed = true
	return nil
}

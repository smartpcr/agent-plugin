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
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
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
	// Prompt: the program printed its prompt marker, the cursor sits after the
	// prompt text and, on POSIX, the shell holds the foreground group.
	Prompt Readiness = "prompt"
	// StdinWait (Linux only): the foreground group is provably blocked reading
	// the terminal: no member runnable, one asleep in read(2) on it.
	StdinWait Readiness = "stdin_wait"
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
	// UntilOnly: only Until, the deadline or the program's exit end the wait;
	// prompt, stdin_wait and inferred_idle do not.
	UntilOnly bool
}

// Foreground is a Conn that reports the process group holding its terminal
// (subprocess.Terminal on POSIX). A Conn without it, or one answering
// proc/unsupported (Windows), gets no foreground checks.
type Foreground interface {
	ForegroundGroup() (int, error)
}

// stdinSettle is how long output must be quiet before stdin_wait is probed,
// and stdinPoll how often it is probed while nothing else happens.
const (
	stdinSettle = 150 * time.Millisecond
	stdinPoll   = 100 * time.Millisecond
)

// exitDrain bounds how long, after the program exited, the pump is given to
// deliver its last output before the screen is read a final time. On POSIX the
// master reports EOF only once every holder of the slave is gone, so a
// background job that kept the terminal would otherwise hide the exit.
const exitDrain = 100 * time.Millisecond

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
	// shellGroup is the foreground group at the first prompt, the shell's;
	// a later prompt counts only while it holds the terminal. 0: unchecked.
	shellGroup int
	failed     bool // the screen's failure has been reported
	probeStdin bool // the conn reports its foreground group and stdin_wait is probed

	closeMu sync.Mutex
	closed  bool

	dir, title string
	shared     bool
	mode       sandbox.Mode
	control    control
	// writeMu orders typed bytes: none of the opener's follows a person's.
	writeMu sync.Mutex
}

// control is who may use a session: the opener until it released the terminal,
// and the person who took it over.
type control struct {
	mu       sync.Mutex
	person   Owner         // set once, by the take-over
	taken    chan struct{} // closed at the take-over
	released bool          // the opener let go of a taken terminal
	ending   int           // closes in flight: the terminal can no longer be taken
}

// allows reports whether owner may use the session.
func (s *session) allows(owner Owner) bool {
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	c := &s.control
	return (c.person != "" && owner == c.person) || (owner == s.owner && !c.released)
}

// lost reports whether owner opened the terminal and a person took it over.
func (s *session) lost(owner Owner) bool {
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	return s.control.person != "" && owner != s.control.person
}

func (s *session) takeOver(person Owner) error {
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	c := &s.control
	switch {
	case person == "" || !s.shared || (c.person != "" && c.person != person):
		return herr.Newf(ReasonForeignOwner, "terminal %q cannot be taken over", s.id)
	case c.person == person:
		return nil
	case c.ending > 0:
		return herr.Newf(ReasonNotFound, "terminal %q is closing", s.id)
	}
	c.person = person
	close(c.taken)
	return nil
}

// release lets go of a terminal a person took from owner and reports true;
// otherwise it claims the terminal for closing, until settleEnd.
func (s *session) release(owner Owner) bool {
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	if c := &s.control; c.person != "" && owner != c.person {
		c.released = true
		return true
	}
	s.control.ending++
	return false
}

func (s *session) settleEnd() {
	s.control.mu.Lock()
	s.control.ending--
	s.control.mu.Unlock()
}

// typeChunk is how much of an opener's input is written at a time: a take-over
// stops what is left.
const typeChunk = 1024

// typeAs writes p for owner in the background, so a program that does not read
// its terminal holds neither the caller nor a take-over. The answer comes on
// the channel; the terminal is send-busy until the write ends. Nothing more is
// typed once ctx ends or owner loses control: at most the chunk the program is
// taking then still arrives.
func (s *session) typeAs(ctx context.Context, owner Owner, p []byte) (<-chan error, error) {
	if !s.writeMu.TryLock() {
		if s.lost(owner) {
			return nil, personControl(s.id)
		}
		return nil, herr.New(ReasonSendBusy, "earlier input is still being typed into this terminal")
	}
	done := make(chan error, 1)
	go func() { // ends when the program takes the input, exits or is closed
		defer s.writeMu.Unlock()
		for len(p) > 0 {
			if s.lost(owner) {
				done <- personControl(s.id)
				return
			}
			if ctx.Err() != nil {
				done <- context.Cause(ctx)
				return
			}
			n := min(typeChunk, len(p))
			if _, err := s.conn.Write(p[:n]); err != nil {
				done <- err
				return
			}
			p = p[n:]
		}
		done <- nil
	}()
	return done, nil
}

func newSession(owner Owner, typ, prompt string, conn Conn, size proc.Size, opts Options) *session {
	s := &session{
		owner: owner, typ: typ, prompt: prompt, conn: conn, opts: opts, size: size,
		scr:     screen.New(screen.Options{Cols: size.Cols, Rows: size.Rows, History: opts.History}),
		atts:    map[*Attachment]struct{}{},
		changed: make(chan struct{}),
		done:    make(chan struct{}),
		lastOut: time.Now(),
		control: control{taken: make(chan struct{})},
	}
	_, fg := conn.(Foreground)
	s.probeStdin = canProbeStdin && fg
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
	replies, err := s.scr.Write(p)
	s.seq++
	if err != nil && !s.failed {
		// Once, with the chunk's number and never its bytes (xterm.md, Failure):
		// reads fail from now on, attachments keep getting the raw output.
		s.failed = true
		if s.opts.Warn != nil {
			s.opts.Warn("terminal %s of %v: the screen failed at chunk %d (%v); reads of it fail, the program and its attachments go on", s.typ, s.owner, s.seq, err)
		}
	}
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

// foregroundGroup is the group holding c's terminal; 0 when c cannot tell.
func foregroundGroup(c Conn) (int, error) {
	fg, ok := c.(Foreground)
	if !ok {
		return 0, nil
	}
	g, err := fg.ForegroundGroup()
	if herr.Has(err, proc.ReasonUnsupported) {
		return 0, nil
	}
	return g, err
}

// holdsForeground reports whether the shell holds the terminal, as a prompt
// needs (DH-ADR-EXEC-6): a foreground program can print the prompt's marker
// and text and still be running. Caller holds mu.
func (s *session) holdsForeground() bool {
	if s.shellGroup == 0 {
		return true
	}
	g, err := foregroundGroup(s.conn)
	return err == nil && g == s.shellGroup
}

// atPrompt reports whether the cursor sits right after the prompt text. Caller
// holds mu.
func (s *session) atPrompt() bool {
	return s.prompt != "" && strings.HasSuffix(strings.TrimRight(s.scr.CursorPrefix(), " "), strings.TrimRight(s.prompt, " "))
}

// programExited reports whether the program itself has ended, whether or not
// the pump has seen the end of its output.
func (s *session) programExited() bool {
	select {
	case <-s.conn.Exited():
		return true
	default:
		return false
	}
}

// drainExit, once the program has exited, gives the pump up to exitDrain to
// finish (or go quiet) so the caller's next screen read holds its last output.
func (s *session) drainExit() {
	t := time.NewTimer(exitDrain)
	defer t.Stop()
	for {
		s.mu.Lock()
		ch := s.changed
		s.mu.Unlock()
		quiet := time.NewTimer(exitDrain / 4)
		select {
		case <-s.done:
			quiet.Stop()
			return
		case <-t.C:
			quiet.Stop()
			return
		case <-quiet.C:
			return
		case <-ch:
			quiet.Stop()
		}
	}
}

// awaitPrompt waits for a prompting program's first prompt.
func (s *session) awaitPrompt(ctx context.Context, limit time.Duration) error {
	if s.prompt == "" {
		return nil
	}
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	drained := false
	for {
		s.mu.Lock()
		ready, exited, ch, broken := s.seq > 0 && s.atPrompt(), s.exited, s.changed, s.screenErr()
		s.mu.Unlock()
		if !exited && !ready && broken == nil && s.programExited() {
			if !drained {
				drained = true
				s.drainExit()
				continue
			}
			exited = true
		}
		switch {
		case broken != nil:
			return herr.Wrap(ReasonSetupFailed, broken, "wait for the first prompt")
		case ready:
			g, err := foregroundGroup(s.conn)
			if err != nil {
				return herr.Wrap(ReasonSetupFailed, err, "read the shell's foreground group")
			}
			s.mu.Lock()
			s.shellGroup = g
			s.mu.Unlock()
			return nil
		case exited:
			return herr.New(ReasonSetupFailed, "the terminal program ended before its first prompt")
		}
		select {
		case <-ch:
		case <-s.conn.Exited():
		case <-deadline.C:
			return herr.Newf(ReasonSetupFailed, "no prompt within %s", limit)
		case <-ctx.Done():
			return herr.Wrap(ReasonSetupFailed, context.Cause(ctx), "wait for the first prompt")
		}
	}
}

// typeWithin types a send's input: as one write into a terminal nobody can take
// over, else as typeAs does, for as long as the send may last. What is not typed
// when it returns is dropped, never typed later.
func (s *session) typeWithin(ctx context.Context, owner Owner, p []byte, taken <-chan struct{}, deadline <-chan time.Time) error {
	if !s.shared {
		_, err := s.conn.Write(p)
		return err
	}
	typing, stop := context.WithCancel(ctx)
	defer stop()
	done, err := s.typeAs(typing, owner, p)
	if err != nil {
		return err
	}
	select {
	case err := <-done:
		return err
	case <-taken:
		return personControl(s.id)
	case <-s.conn.Exited():
		return nil // the wait that follows reports the exit
	case <-deadline:
		return herr.New(ReasonSendBusy, "the program has not read its input in time; the rest was not typed")
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func (s *session) send(ctx context.Context, owner Owner, req SendRequest) (Result, error) {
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
	// taken ends the opener's send; the person's own sends never see it.
	var taken <-chan struct{}
	if s.shared && owner == s.owner {
		taken = s.control.taken
	}
	start := time.Now()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	if len(req.Input) > 0 {
		if err := s.typeWithin(ctx, owner, req.Input, taken, deadline.C); err != nil {
			return s.since(mark), err
		}
	}
	// drained: the program exited and the pump has had its chance to deliver
	// the last output; the next read is final.
	drained := false
	for {
		if !drained && s.programExited() {
			s.drainExit()
			drained = true
		}
		s.mu.Lock()
		if err := s.screenErr(); err != nil {
			seq := s.seq
			s.mu.Unlock()
			return Result{Seq: seq}, err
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
		prompted := !req.UntilOnly && s.seq > seq0 && s.atPrompt() && (s.markers > markers0 || s.markers == 0) && s.holdsForeground()
		switch {
		case req.Until != nil && req.Until(text):
			res.Ready = Completed
		case prompted:
			res.Ready = Prompt
		case s.exited || drained:
			res.Ready = SessionExit
		case !req.UntilOnly && quiet >= idle:
			res.Ready = InferredIdle
		}
		// stdin_wait is probed off the lock once output has settled after the
		// input was taken (it echoed, or there was none).
		probe := res.Ready == "" && !req.UntilOnly && s.probeStdin && quiet >= stdinSettle && (s.seq > seq0 || len(req.Input) == 0)
		ch := s.changed
		s.mu.Unlock()
		if probe && s.stdinWait() {
			s.mu.Lock()
			same := s.seq == res.Seq
			s.mu.Unlock()
			if same {
				res.Ready = StdinWait
			}
		}
		if s.lost(owner) {
			res.Ready = ""
			return res, personControl(s.id)
		}
		if res.Ready != "" {
			return res, nil
		}
		wait := idle - quiet
		if req.UntilOnly {
			wait = timeout
		}
		if s.probeStdin && wait > stdinPoll {
			wait = stdinPoll
		}
		idleTimer := time.NewTimer(wait)
		select {
		case <-taken:
		case <-ch:
		case <-s.conn.Exited():
		case <-idleTimer.C:
		case <-deadline.C:
			idleTimer.Stop()
			res.Ready = Timeout
			return res, nil
		case <-ctx.Done():
			idleTimer.Stop()
			return s.since(mark), context.Cause(ctx)
		}
		idleTimer.Stop()
	}
}

// since is what the screen shows after mark; a broken screen gives no text.
func (s *session) since(mark screen.Mark) Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.screenErr() != nil {
		return Result{Seq: s.seq}
	}
	lines, trunc := s.scr.Lines(mark)
	return Result{Text: strings.Join(lines, "\n"), Truncated: trunc, Seq: s.seq}
}

// stdinWait reports whether the terminal's foreground group is provably
// blocked reading it (Linux; false elsewhere).
func (s *session) stdinWait() bool {
	g, err := foregroundGroup(s.conn)
	return err == nil && g > 0 && readingTerminal(g)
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
	in := Info{ID: s.id, Type: s.typ, Owner: s.owner, Session: s.sess, Size: s.size, Seq: s.seq, Exited: s.exited, Alternate: s.scr.Alternate(), CursorKeys: s.scr.CursorKeys(), Activity: s.activity(),
		Dir: s.dir, Title: s.title, Shared: s.shared, Mode: s.mode, Control: ControlOwner}
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	if s.control.person != "" {
		in.Control = ControlPerson
	}
	if s.control.released {
		in.Owner = s.control.person
	}
	return in
}

// activity classifies what the program is doing. Caller holds mu.
func (s *session) activity() Activity {
	switch {
	case s.prompt == "" || s.exited || s.screenErr() != nil:
		return Unknown
	case s.seq > 0 && s.atPrompt() && !s.scr.Alternate() && s.holdsForeground():
		return Idle
	}
	return Busy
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

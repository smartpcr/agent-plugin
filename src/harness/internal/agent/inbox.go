package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
)

// List is one of the inbox's two queues: next-step input is taken at the next
// step boundary of the running turn, next-turn input opens a turn of its own.
type List string

// The lists.
const (
	ListNextStep List = "next-step"
	ListNextTurn List = "next-turn"
)

func (l List) valid() bool { return l == ListNextStep || l == ListNextTurn }

// The source kinds the core knows; others are open. SourceUser is set only by a
// carrier's entry point, never by a tool or a listener.
const (
	SourceUser     = "user"
	SourceQuestion = "question-answer"
	SourceCommand  = "command"
)

// InboxMessage is one input waiting in the inbox.
type InboxMessage struct {
	// ID is unique over the session's whole history; Send mints one when "".
	ID string `json:"id"`
	// Source is the kind of producer: user, question-answer, command, ...
	Source string `json:"source"`
	// By names who sent it: the principal of a carrier, a question's answerer.
	By string `json:"by,omitempty"`
	// Call is the tool call the message answers, "" for none.
	Call string `json:"call,omitempty"`
	// Client is what the carrier knows of the client it came from; zero for none.
	Client ClientRecord `json:"client,omitzero"`
	Text   string       `json:"text"`
	// Images are stored attachments sent with the text, in order, before it.
	Images []vocab.Image `json:"images,omitempty"`
}

// ClientRecord is the client record of a message: what its carrier knows of
// the user's client. The clock reads the zone from it before the user's
// setting (DH-D-CONTEXT-3, U-K2-5).
type ClientRecord struct {
	// TimeZone is the user's IANA zone, "" when the client gave none.
	TimeZone string `json:"timeZone,omitempty"`
}

// IsZero reports whether r records nothing.
func (r ClientRecord) IsZero() bool { return r == ClientRecord{} }

// sourceData is the data of the source a claimed message carries.
type sourceData struct {
	Call   string       `json:"call,omitempty"`
	Client ClientRecord `json:"client,omitzero"`
}

// Message is m as the user message a claim appends.
func (m InboxMessage) Message() (vocab.Message, error) {
	src := vocab.Source{Kind: m.Source, Producers: []string{orElse(m.By, m.Source)}}
	if m.Call != "" || !m.Client.IsZero() {
		data, _ := json.Marshal(sourceData{Call: m.Call, Client: m.Client})
		src.Data = data
	}
	blocks := make([]vocab.Block, 0, len(m.Images)+1)
	for _, im := range m.Images {
		blocks = append(blocks, vocab.ImageBlock(im.MediaType, im.Ref))
	}
	return vocab.RestoreMessage(m.ID, vocab.RoleUser, &src, append(blocks, vocab.TextBlock(m.Text))...)
}

// owned is m with its own Images: the inbox and its callers never share a
// backing array, so a caller's later change cannot alter queued input whose
// durable splice it does not match.
func (m InboxMessage) owned() InboxMessage {
	m.Images = slices.Clone(m.Images)
	return m
}

// ownedAll is ms copied, each message owned.
func ownedAll(ms []InboxMessage) []InboxMessage {
	if ms == nil {
		return nil
	}
	out := make([]InboxMessage, len(ms))
	for i, m := range ms {
		out[i] = m.owned()
	}
	return out
}

func orElse(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// SpliceOutcome is how messages left the inbox: claimed by a turn or discarded.
type SpliceOutcome struct {
	Kind  string `json:"kind"` // claimed | discarded
	Turn  int    `json:"turn,omitempty"`
	Cause string `json:"cause,omitempty"`
}

// The outcome kinds.
const (
	OutcomeClaimed   = "claimed"
	OutcomeDiscarded = "discarded"
)

// Splice is agent/inbox/spliced: at Position of List, Removed items left (with
// Outcome) and Inserted items arrived. A send inserts at the end; a claim or a
// discard removes.
type Splice struct {
	List     List           `json:"list"`
	Position int            `json:"position"`
	Removed  int            `json:"removed,omitempty"`
	Inserted []InboxMessage `json:"inserted,omitempty"`
	Outcome  *SpliceOutcome `json:"outcome,omitempty"`
}

func validSplice(s Splice) error {
	switch {
	case !s.List.valid():
		return fmt.Errorf("agent/inbox/spliced: list %q is not next-step or next-turn", s.List)
	case s.Position < 0 || s.Removed < 0:
		return errors.New("agent/inbox/spliced: position and removed are not negative")
	case s.Removed == 0 && len(s.Inserted) == 0:
		return errors.New("agent/inbox/spliced: a splice removes or inserts")
	case s.Removed > 0 && (s.Outcome == nil || (s.Outcome.Kind != OutcomeClaimed && s.Outcome.Kind != OutcomeDiscarded)):
		return errors.New("agent/inbox/spliced: a removal is claimed or discarded")
	case s.Removed > 0 && s.Outcome.Kind == OutcomeClaimed && s.Outcome.Turn <= 0:
		return errors.New("agent/inbox/spliced: a claim names its turn")
	}
	for _, m := range s.Inserted {
		if m.ID == "" || strings.TrimSpace(m.ID) != m.ID || m.Source == "" {
			return errors.New("agent/inbox/spliced: an inserted message has an id and a source")
		}
	}
	return nil
}

// SplicedType is the inbox's one log-only, state-carrying event type.
var SplicedType = event.MustDefine(event.Default(), event.Spec[Splice]{Name: "agent/inbox/spliced", Version: 1, Validate: validSplice})

// InboxLog is the session the inbox lives in.
type InboxLog interface {
	Append(ctx context.Context, d event.Draft) (event.Receipt, error)
	AppendGroup(ctx context.Context, ds []event.Draft) ([]event.Receipt, error)
	Flush(ctx context.Context) (event.Offset, error)
	Len() event.Offset
	Read(ctx context.Context, from event.Offset, limit int, opts ...session.ReadOption) ([]event.Event, error)
}

// Receipt proves admission: the message id and the seq of its splice. It is not
// an answer.
type Receipt struct {
	MessageID string
	Seq       event.Seq
}

// The inbox error codes.
const (
	CodeDuplicateMessage Code = "agent/duplicate-message"
	CodeInboxInvalid     Code = "agent/invalid-message"
)

// DuplicateError is a Send whose id the session has admitted before; First is
// that admission's receipt.
type DuplicateError struct{ First Receipt }

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("%s: message %q was admitted at seq %d", CodeDuplicateMessage, e.First.MessageID, e.First.Seq)
}

// Is matches ErrDuplicateMessage.
func (e *DuplicateError) Is(target error) bool { return target == ErrDuplicateMessage }

// ErrDuplicateMessage matches a refused duplicate send with errors.Is.
var ErrDuplicateMessage = &Error{Code: CodeDuplicateMessage}

// Inbox is an agent's logged input queue (DH-D-AGENT-2). Send is accepted at any
// time and is durable before it returns; items are taken only at a turn
// boundary (ClaimTurn) or a step boundary (ClaimStep); every change is one
// agent/inbox/spliced event, and the state is the fold of those events, so a
// claimed item is never claimed again, also after a crash and a resume.
type Inbox struct {
	log  InboxLog
	wake chan struct{}

	mu      sync.Mutex
	pending map[List][]InboxMessage
	// seen is the consumedWork fold: every id ever admitted, whatever became
	// of it, with its first receipt.
	seen map[string]Receipt
	// discarded is the input a turn claimed but never admitted, as found when
	// the inbox was opened.
	discarded []DiscardedMessage
	// claimers are called with the messages each claim takes; senders with
	// each message a send queues.
	claimers map[*func(List, []InboxMessage)]struct{}
	senders  map[*func(List, InboxMessage)]struct{}
	// dirty: a flush failed, so folded changes may not be durable yet; owed: a
	// next-turn admission among them has not signalled Wake. The next flush that
	// succeeds (any write, or Sync) clears both and pays the wake.
	dirty, owed bool
	// stepAt is the seq of the last splice that put input on next-step (a
	// send, a revision moved there); stepCh is closed and replaced at each.
	stepAt event.Seq
	stepCh chan struct{}
	// sealed: Seal found nothing waiting; every admission is refused after it.
	sealed bool
}

// Seal stops the inbox admitting input when neither list holds any, under the
// lock every admission takes: input is either queued before it (false, the
// inbox stays open) or refused with agent/closing after it (true), so nothing
// admitted is then discarded by a teardown.
func (b *Inbox) Seal() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.pending[ListNextTurn])+len(b.pending[ListNextStep]) > 0 {
		return false
	}
	b.sealed = true
	return true
}

// sealedLocked is the refusal of an admission after Seal; the caller holds mu.
func (b *Inbox) sealedLocked() error {
	if b.sealed {
		return errorf(CodeClosing, "the inbox is sealed: its agent is closing")
	}
	return nil
}

// OpenInbox folds log's splices into a fresh inbox. A resumed agent starts idle:
// restored input stays parked until a wake.
func OpenInbox(ctx context.Context, log InboxLog) (*Inbox, error) {
	if log == nil {
		return nil, errorf(CodeInboxInvalid, "an inbox needs its session")
	}
	b := &Inbox{log: log, wake: make(chan struct{}, 1), pending: map[List][]InboxMessage{}, seen: map[string]Receipt{},
		stepCh: make(chan struct{})}
	var claims []DiscardedMessage
	admitted := map[string]bool{}
	const page = 256
	for from, n := event.Offset(0), log.Len(); from < n; from += page {
		evs, err := log.Read(ctx, from, page)
		if err != nil {
			return nil, fmt.Errorf("agent: fold the inbox: %w", err)
		}
		for _, ev := range evs {
			switch ev.Type() {
			case event.UserMessage.Name():
				var p struct {
					Message struct {
						ID string `json:"id"`
					} `json:"message"`
				}
				if json.Unmarshal([]byte(ev.Raw()), &p) == nil && p.Message.ID != "" {
					admitted[p.Message.ID] = true
				}
				continue
			case SplicedType.Name():
			default:
				continue
			}
			s, err := SplicedType.As(ev)
			if err != nil {
				return nil, fmt.Errorf("agent: fold the inbox at seq %d: %w", ev.Seq(), err)
			}
			if s.Removed > 0 && s.Outcome != nil && s.Outcome.Kind == OutcomeClaimed {
				l := b.pending[s.List]
				pos := min(s.Position, len(l))
				for _, m := range l[pos:min(pos+s.Removed, len(l))] {
					claims = append(claims, DiscardedMessage{Message: m, Turn: s.Outcome.Turn, Cause: CauseUnadmitted})
				}
			}
			b.apply(s, ev.Seq())
		}
	}
	for _, c := range claims {
		if !admitted[c.Message.ID] {
			b.discarded = append(b.discarded, c)
		}
	}
	return b, nil
}

// CauseUnadmitted is the discard cause of input a turn claimed but never
// admitted: the turn ended (a crash closed it interrupted, a cancel, a failed
// model bind, a PreStep that replaced or rejected the batch) before the message
// reached the log as a user/message.
const CauseUnadmitted = "unadmitted"

// DiscardedMessage is one claimed message that never ran, reported discarded.
type DiscardedMessage struct {
	Message InboxMessage
	// Turn is the turn that claimed it.
	Turn  int
	Cause string
}

// Discarded is the input a turn claimed but never admitted, as found when the
// inbox was opened (a resume), in claim order (M1-D-LOOP-1 A). Each is
// discarded: its claim stays in the log, so it is never pending again and never
// runs twice, and its id stays taken. A claim still being admitted by a live
// driver is not reported until the session is reopened.
func (b *Inbox) Discarded() []DiscardedMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := slices.Clone(b.discarded)
	for i := range out {
		out[i].Message = out[i].Message.owned()
	}
	return out
}

// apply folds one splice; the caller holds mu or owns b.
func (b *Inbox) apply(s Splice, at event.Seq) {
	l := b.pending[s.List]
	pos := min(s.Position, len(l))
	end := min(pos+s.Removed, len(l))
	l = slices.Concat(l[:pos], s.Inserted, l[end:])
	b.pending[s.List] = l
	for _, m := range s.Inserted {
		if _, ok := b.seen[m.ID]; !ok {
			b.seen[m.ID] = Receipt{MessageID: m.ID, Seq: at}
		}
	}
	if s.List == ListNextStep && len(s.Inserted) > 0 {
		b.stepAt = at
		close(b.stepCh)
		b.stepCh = make(chan struct{})
	}
}

// StepInput is the log position of the last input put on next-step, whether
// next-step holds input now, and a channel closed when input next arrives
// there. A wait keyed on the position ends on new input and on a revision
// moved to next-step, and on nothing that only touches next-turn.
func (b *Inbox) StepInput() (at event.Seq, pending bool, next <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stepAt, len(b.pending[ListNextStep]) > 0, b.stepCh
}

// Wake signals when next-turn input arrives; the driver selects on it.
func (b *Inbox) Wake() <-chan struct{} { return b.wake }

// Pending is a copy of list's items in order.
func (b *Inbox) Pending(list List) []InboxMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	return ownedAll(b.pending[list])
}

// Seen is the first receipt of id, if the session ever admitted it.
func (b *Inbox) Seen(id string) (Receipt, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r, ok := b.seen[id]
	return r, ok
}

// Admitted reports whether a turn admitted the claimed message id: its
// user/message reached the log after its send. One claimed and not admitted
// is reported by Discarded once the session is reopened.
func (b *Inbox) Admitted(ctx context.Context, id string) (bool, error) {
	r, ok := b.Seen(id)
	if !ok {
		return false, nil
	}
	const page = 256
	for from, n := event.Offset(r.Seq), b.log.Len(); from < n; from += page {
		evs, err := b.log.Read(ctx, from, page)
		if err != nil {
			return false, fmt.Errorf("agent: read the log for %q: %w", id, err)
		}
		for _, ev := range evs {
			if ev.Type() != event.UserMessage.Name() {
				continue
			}
			var p struct {
				Message struct {
					ID string `json:"id"`
				} `json:"message"`
			}
			if json.Unmarshal([]byte(ev.Raw()), &p) == nil && p.Message.ID == id {
				return true, nil
			}
		}
	}
	return false, nil
}

// Send admits m to list and returns once its splice is durable. An id the
// session admitted before, pending or long since claimed, appends nothing and
// returns a *DuplicateError carrying the first receipt. Send opens no turn: a
// next-turn send signals Wake.
func (b *Inbox) Send(ctx context.Context, list List, m InboxMessage) (Receipt, error) {
	return b.SendWith(ctx, list, m)
}

// SendWith is Send whose splice and also are one group: all of them are in the
// log or none is, so a producer's own record of the send (an answer's
// question/answered) can never be cut from it by a crash.
func (b *Inbox) SendWith(ctx context.Context, list List, m InboxMessage, also ...event.Draft) (Receipt, error) {
	if !list.valid() {
		return Receipt{}, errorf(CodeInboxInvalid, "list %q", list)
	}
	m, err := b.admissible(m)
	if err != nil {
		return Receipt{}, err
	}
	var folded bool
	defer func() {
		if folded {
			b.sent(list, m)
		}
	}()
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.sealedLocked(); err != nil {
		return Receipt{}, err
	}
	if first, ok := b.seen[m.ID]; ok {
		return first, &DuplicateError{First: first}
	}
	s := Splice{List: list, Position: len(b.pending[list]), Inserted: []InboxMessage{m}}
	r, err := b.groupLocked(ctx, "send", []Splice{s}, also)
	_, folded = b.seen[m.ID]
	if list == ListNextTurn {
		if folded && err != nil {
			b.owed = true // admitted, not yet durable: wake once it is
		} else if err == nil {
			b.signal()
		}
	}
	if err != nil {
		return r, err
	}
	return Receipt{MessageID: m.ID, Seq: r.Seq}, nil
}

// Hand admits m and hands it straight to a caller waiting for it: the admission
// on next-step, its discard with cause and also are one group. The message is in
// the session's history of input (its id is taken) and never runs as a turn.
func (b *Inbox) Hand(ctx context.Context, m InboxMessage, cause string, also ...event.Draft) (Receipt, error) {
	m, err := b.admissible(m)
	if err != nil {
		return Receipt{}, err
	}
	if cause == "" {
		cause = "discarded"
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.sealedLocked(); err != nil {
		return Receipt{}, err
	}
	if first, ok := b.seen[m.ID]; ok {
		return first, &DuplicateError{First: first}
	}
	at := len(b.pending[ListNextStep])
	in := Splice{List: ListNextStep, Position: at, Inserted: []InboxMessage{m}}
	out := Splice{List: ListNextStep, Position: at, Removed: 1, Outcome: &SpliceOutcome{Kind: OutcomeDiscarded, Cause: cause}}
	r, err := b.groupLocked(ctx, "hand", []Splice{in, out}, also)
	if err != nil {
		return r, err
	}
	return Receipt{MessageID: m.ID, Seq: r.Seq}, nil
}

func (b *Inbox) admissible(m InboxMessage) (InboxMessage, error) {
	m = m.owned()
	if m.ID == "" {
		m.ID = mintMessageID()
	}
	if m.Source == "" {
		return m, errorf(CodeInboxInvalid, "message %q names no source", m.ID)
	}
	return m, nil
}

// groupLocked appends splices then also as one group, folds the splices and
// flushes; the receipt is the first splice's. A failed append folds nothing; a
// failed flush leaves the group appended and folded (the caller can tell by Seen).
func (b *Inbox) groupLocked(ctx context.Context, op string, splices []Splice, also []event.Draft) (Receipt, error) {
	group := make([]event.Draft, 0, len(splices)+len(also))
	for _, s := range splices {
		d, err := SplicedType.Draft(s)
		if err != nil {
			return Receipt{}, errorf(CodeInboxInvalid, "%v", err)
		}
		group = append(group, d)
	}
	group = append(group, also...)
	var rs []event.Receipt
	var err error
	if len(group) == 1 {
		var r event.Receipt
		r, err = b.log.Append(ctx, group[0])
		rs = []event.Receipt{r}
	} else {
		rs, err = b.log.AppendGroup(ctx, group)
	}
	if err != nil {
		return Receipt{}, fmt.Errorf("agent: %s: %w", op, err)
	}
	for i, s := range splices {
		b.apply(s, rs[i].Seq)
	}
	r := Receipt{Seq: rs[0].Seq}
	if err := b.flushLocked(ctx); err != nil {
		return r, fmt.Errorf("agent: %s: flush: %w", op, err)
	}
	return r, nil
}

// flushLocked makes every folded change durable. A failure marks the inbox
// dirty; the first later success clears it and pays an owed wake.
func (b *Inbox) flushLocked(ctx context.Context) error {
	if _, err := b.log.Flush(ctx); err != nil {
		b.dirty = true
		return err
	}
	b.dirty = false
	if b.owed {
		b.owed = false
		b.signal()
	}
	return nil
}

func (b *Inbox) signal() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// Sync completes the durability of changes a failed flush left behind and then
// delivers their owed wake; with nothing outstanding it does nothing. It never
// appends: an admitted message is admitted once.
func (b *Inbox) Sync(ctx context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.dirty {
		return nil
	}
	if err := b.flushLocked(ctx); err != nil {
		return fmt.Errorf("agent: sync: %w", err)
	}
	return nil
}

// Durable reports that no folded change is waiting for a flush.
func (b *Inbox) Durable() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.dirty
}

// ClaimTurn opens turn with the first next-turn item: turn/start and the claim
// are one group, durable before it returns. The item's user/message is not
// part of it: the driver admits the returned item at point 8, after the system
// prompt (M1-D-LOOP-1 A); an item claimed but never admitted is reported by
// Discarded once the session is reopened, and never runs. With nothing
// pending it appends nothing and returns false: a wake that finds nothing opens
// no turn.
//
// A claim whose append succeeds but whose flush fails is already taken: it
// returns the item and true together with the flush error. The driver owns that
// turn; it must retry Sync until the claim is durable and then run the item,
// because the item is no longer pending and is never handed out again. With
// false, nothing was claimed and the item is still pending.
func (b *Inbox) ClaimTurn(ctx context.Context, turn int) (m InboxMessage, ok bool, err error) {
	defer func() {
		if ok {
			b.claimed(ListNextTurn, []InboxMessage{m})
		}
	}()
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.pending[ListNextTurn]
	if len(l) == 0 {
		return InboxMessage{}, false, nil
	}
	m = l[0].owned()
	start, err := event.TurnStartType.Draft(event.TurnStart{Turn: turn})
	if err != nil {
		return InboxMessage{}, false, err
	}
	if claimed, err := b.claimLocked(ctx, ListNextTurn, 1, turn, start); err != nil {
		if claimed {
			return m, true, err
		}
		return InboxMessage{}, false, err
	}
	return m, true, nil
}

// ClaimStep takes every next-step item into the open turn at a step boundary:
// the claim splice, durable before it returns; the driver admits the returned
// items at the next step's point 8. With nothing pending it appends nothing.
//
// As with ClaimTurn, a failed flush after a successful append returns the
// claimed items together with the error: they are taken, so the driver must
// retry Sync and then run them. A nil slice with an error means nothing was
// claimed.
func (b *Inbox) ClaimStep(ctx context.Context, turn int) (out []InboxMessage, err error) {
	defer func() {
		if len(out) > 0 {
			b.claimed(ListNextStep, out)
		}
	}()
	b.mu.Lock()
	defer b.mu.Unlock()
	l := ownedAll(b.pending[ListNextStep])
	if len(l) == 0 {
		return nil, nil
	}
	if claimed, err := b.claimLocked(ctx, ListNextStep, len(l), turn); err != nil {
		if claimed {
			return l, err
		}
		return nil, err
	}
	return l, nil
}

// claimLocked appends and folds the claim of list's first n items, then
// flushes. The group is lead and the claim splice only: the claimed messages
// are returned to the driver, which admits them at point 8, after the system
// prompt (M1-D-LOOP-1 A). claimed reports that the claim was folded (the items
// left pending), which is true also when only the flush failed.
func (b *Inbox) claimLocked(ctx context.Context, list List, n, turn int, lead ...event.Draft) (claimed bool, err error) {
	s := Splice{List: list, Position: 0, Removed: n, Outcome: &SpliceOutcome{Kind: OutcomeClaimed, Turn: turn}}
	d, err := SplicedType.Draft(s)
	if err != nil {
		return false, err
	}
	for _, m := range b.pending[list][:n] {
		if _, err := m.Message(); err != nil {
			return false, fmt.Errorf("agent: claim %q: %w", m.ID, err)
		}
	}
	group := append(slices.Clone(lead), d)
	var rs []event.Receipt
	if len(group) == 1 {
		var r event.Receipt
		r, err = b.log.Append(ctx, d)
		rs = []event.Receipt{r}
	} else {
		rs, err = b.log.AppendGroup(ctx, group)
	}
	if err != nil {
		return false, fmt.Errorf("agent: claim: %w", err)
	}
	b.apply(s, rs[len(lead)].Seq)
	if err := b.flushLocked(ctx); err != nil {
		return true, fmt.Errorf("agent: claim: flush: %w", err)
	}
	return true, nil
}

// OnClaim calls fn with the messages each claim takes, once the claim is
// folded, outside the inbox's lock; a discarded message is never passed. stop
// unregisters fn.
func (b *Inbox) OnClaim(fn func([]InboxMessage)) (stop func()) {
	return b.OnClaimFrom(func(_ List, ms []InboxMessage) { fn(ms) })
}

// OnClaimFrom is OnClaim with the list the claim took from: next-turn for a
// ClaimTurn (a turn opens), next-step for a ClaimStep. A message Rouse moved
// is claimed from next-turn, whatever list it was sent on.
func (b *Inbox) OnClaimFrom(fn func(List, []InboxMessage)) (stop func()) {
	k := &fn
	b.mu.Lock()
	if b.claimers == nil {
		b.claimers = map[*func(List, []InboxMessage)]struct{}{}
	}
	b.claimers[k] = struct{}{}
	b.mu.Unlock()
	return func() { b.mu.Lock(); delete(b.claimers, k); b.mu.Unlock() }
}

// OnSend calls fn with each message a Send or SendWith queues, once it is
// folded, outside the inbox's lock (a steer watch, DH-ADR-JOBS-3). stop
// removes it.
func (b *Inbox) OnSend(fn func(List, InboxMessage)) (stop func()) {
	k := &fn
	b.mu.Lock()
	if b.senders == nil {
		b.senders = map[*func(List, InboxMessage)]struct{}{}
	}
	b.senders[k] = struct{}{}
	b.mu.Unlock()
	return func() { b.mu.Lock(); delete(b.senders, k); b.mu.Unlock() }
}

func (b *Inbox) sent(l List, m InboxMessage) {
	b.mu.Lock()
	fns := make([]func(List, InboxMessage), 0, len(b.senders))
	for k := range b.senders {
		fns = append(fns, *k)
	}
	b.mu.Unlock()
	for _, fn := range fns {
		fn(l, m.owned())
	}
}

func (b *Inbox) claimed(l List, ms []InboxMessage) {
	b.mu.Lock()
	fns := make([]func(List, []InboxMessage), 0, len(b.claimers))
	for k := range b.claimers {
		fns = append(fns, *k)
	}
	b.mu.Unlock()
	for _, fn := range fns {
		fn(l, ownedAll(ms))
	}
}

// Discard removes the pending item id from list with cause, logged; it never
// runs. False when id is not pending there.
func (b *Inbox) Discard(ctx context.Context, list List, id, cause string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.discardLocked(ctx, list, id, cause)
}

func (b *Inbox) discardLocked(ctx context.Context, list List, id, cause string) (bool, error) {
	i := slices.IndexFunc(b.pending[list], func(m InboxMessage) bool { return m.ID == id })
	if i < 0 {
		return false, nil
	}
	if cause == "" {
		cause = "discarded"
	}
	s := Splice{List: list, Position: i, Removed: 1, Outcome: &SpliceOutcome{Kind: OutcomeDiscarded, Cause: cause}}
	d, err := SplicedType.Draft(s)
	if err != nil {
		return false, err
	}
	r, err := b.log.Append(ctx, d)
	if err != nil {
		return false, fmt.Errorf("agent: discard: %w", err)
	}
	b.apply(s, r.Seq)
	if err := b.flushLocked(ctx); err != nil {
		return false, fmt.Errorf("agent: discard: flush: %w", err)
	}
	return true, nil
}

// CodeNotQueued is a revision or withdrawal of a message that is not waiting:
// claimed by a turn, withdrawn before, or never sent.
const CodeNotQueued Code = "agent/not-queued"

// ErrNotQueued matches a CodeNotQueued refusal with errors.Is.
var ErrNotQueued = &Error{Code: CodeNotQueued}

// The discard causes of a revision, a withdrawal and a rouse.
const (
	CauseRevised   = "revised"
	CauseWithdrawn = "withdrawn"
	CauseRoused    = "roused"
)

// Rouse is for an agent that is idle with steering input parked: every pending
// next-step message moves, in order and under its id, to the end of next-turn
// (their discard with CauseRoused and their arrival are one group, so a crash
// keeps one or the other), and Wake is signalled when next-turn holds input.
// Parked steering is otherwise taken only by a running turn, so input a turn
// left behind (a step limit, a crash) would wait for an unrelated wake. It
// returns how many messages moved.
func (b *Inbox) Rouse(ctx context.Context) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	steer := ownedAll(b.pending[ListNextStep])
	if len(steer) > 0 {
		out := Splice{List: ListNextStep, Removed: len(steer), Outcome: &SpliceOutcome{Kind: OutcomeDiscarded, Cause: CauseRoused}}
		in := Splice{List: ListNextTurn, Position: len(b.pending[ListNextTurn]), Inserted: steer}
		if _, err := b.groupLocked(ctx, "rouse", []Splice{out, in}, nil); err != nil {
			if len(b.pending[ListNextStep]) > 0 {
				return 0, err // the append failed: nothing moved
			}
			b.owed = true // moved, not yet durable: wake once it is
			return len(steer), err
		}
	}
	if len(b.pending[ListNextTurn]) > 0 {
		b.signal()
	}
	return len(steer), nil
}

// Revise replaces the queued next-turn message id: with text when text is not
// "", and on to's end when to is next-step (a move to steering), in its place
// otherwise. The old item leaves discarded with CauseRevised and the new one,
// under the same id, arrives in the same group, so a crash keeps one or the
// other. It runs under the lock a claim takes, so a message a turn has claimed
// is never revised: that, and any id not queued, is ErrNotQueued.
func (b *Inbox) Revise(ctx context.Context, id, text string, to List) (Receipt, error) {
	if to != ListNextTurn && to != ListNextStep {
		return Receipt{}, errorf(CodeInboxInvalid, "list %q", to)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	l := b.pending[ListNextTurn]
	i := slices.IndexFunc(l, func(m InboxMessage) bool { return m.ID == id })
	if i < 0 {
		return Receipt{}, errorf(CodeNotQueued, "message %q is not queued", id)
	}
	m := l[i].owned()
	if text != "" {
		m.Text = text
	}
	if _, err := m.Message(); err != nil {
		return Receipt{}, errorf(CodeInboxInvalid, "message %q: %v", id, err)
	}
	out := Splice{List: ListNextTurn, Position: i, Removed: 1, Outcome: &SpliceOutcome{Kind: OutcomeDiscarded, Cause: CauseRevised}}
	splices := []Splice{{List: ListNextTurn, Position: i, Removed: 1, Inserted: []InboxMessage{m}, Outcome: out.Outcome}}
	if to == ListNextStep {
		splices = []Splice{out, {List: ListNextStep, Position: len(b.pending[ListNextStep]), Inserted: []InboxMessage{m}}}
	}
	r, err := b.groupLocked(ctx, "revise", splices, nil)
	if err != nil {
		return r, err
	}
	return Receipt{MessageID: id, Seq: r.Seq}, nil
}

// Withdraw discards the waiting message id, from next-turn or next-step, with
// CauseWithdrawn; it never runs. As with Revise, a claimed or unknown id is
// ErrNotQueued.
func (b *Inbox) Withdraw(ctx context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, l := range []List{ListNextTurn, ListNextStep} {
		ok, err := b.discardLocked(ctx, l, id, CauseWithdrawn)
		if err != nil || ok {
			return err
		}
	}
	return errorf(CodeNotQueued, "message %q is not queued", id)
}

func mintMessageID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "in_" + hex.EncodeToString(b[:])
}

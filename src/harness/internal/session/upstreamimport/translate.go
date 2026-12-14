package upstreamimport

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
)

// Every imported message names its foreign source (event.AssistantMessagePayload):
// this kind, this producer, and data holding the upstream seq and the upstream
// fields the Go vocabulary has no place for.
const (
	SourceKind = "upstream-import"
	producer   = "upstream format 4"
)

// rule translates one upstream type: drop is a type upstream retired, which
// translates to nothing; surface types carry a surfaceOp, log-only ones none.
type rule struct {
	surface bool
	drop    bool
	build   func(t *translator, seq int64, data json.RawMessage, op event.Op, src []event.Seq) (event.Draft, error)
}

// table is the translation table: an upstream type it does not hold refuses the
// file, also when the event is ignorable (DH-ADR-STORE-11).
var table = map[string]rule{
	"turn/start":        {build: turnStart},
	"turn/end":          {build: turnEnd},
	"step/start":        {build: stepStart},
	"step/end":          {build: stepEnd},
	"system/message":    {surface: true, build: systemMessage},
	"user/message":      {surface: true, build: userMessage},
	"assistant/message": {surface: true, build: assistantMessage},
	"tool/call":         {build: toolCall},
	"tool/result":       {surface: true, build: toolResult},
	// Inert upstream: no writer, no reader (upstream/session-and-persistence.md §4).
	"schedule/change":                 {drop: true},
	"working-directory/change":        {drop: true},
	"subagent/model-selection-policy": {drop: true},
}

// attachment is an upstream attachment a session cites, already verified.
type attachment struct {
	digest string
	path   string
}

// translator turns the events of one upstream file into Go records.
type translator struct {
	root  string
	reg   *event.Registry
	seqs  []int64 // upstream seq -> Go seq, -1 for an event translated to nothing
	recs  []event.Record
	blobs []attachment
	seen  map[string]bool
	// size is the working set held so far: the export lines of the records, a
	// seq-map entry per upstream event and the cited seqs; limit bounds it.
	size, limit int64
	line        bytes.Buffer
}

// seqEntry is what one upstream event costs the working set, kept or dropped.
const seqEntry = 8

func (t *translator) add(line []byte) error {
	at := int64(len(t.seqs))
	if err := t.charge(seqEntry); err != nil {
		return err
	}
	var u upEvent
	if err := strict(line, &u, "event "+strconv.FormatInt(at, 10)); err != nil {
		return err
	}
	if u.Seq == nil || *u.Seq != at {
		return refuse(ReasonMalformed, fmt.Sprintf("line %d: seq %s where %d was expected", at+2, seqText(u.Seq), at))
	}
	if u.Time == nil || *u.Time < 0 {
		return refuse(ReasonMalformed, fmt.Sprintf("seq %d: no time", at))
	}
	r, ok := table[u.Type]
	if !ok {
		note := ""
		if u.Ignorable {
			note = " (ignorable types are refused too)"
		}
		return refuse(ReasonUnmapped, fmt.Sprintf("seq %d: event type %q has no translation%s", at, u.Type, note))
	}
	if r.drop {
		t.seqs = append(t.seqs, -1)
		return nil
	}
	if r.surface != (u.SurfaceOp != nil) {
		return refuse(ReasonMalformed, fmt.Sprintf("seq %d: %s with surfaceOp %v", at, u.Type, u.SurfaceOp != nil))
	}
	op, err := t.op(at, u.SurfaceOp)
	if err != nil {
		return err
	}
	src, err := t.sources(at, u.Sources)
	if err != nil {
		return err
	}
	d, err := r.build(t, at, u.Data, op, src)
	next := event.Seq(len(t.recs))
	var rec event.Record
	if err == nil {
		rec, err = d.Stamp(next, *u.Time)
	}
	if err != nil {
		if rf := (*refusal)(nil); errors.As(err, &rf) {
			return err
		}
		return refuse(ReasonUnmapped, fmt.Sprintf("seq %d: %s: %v", at, u.Type, err))
	}
	t.line.Reset()
	if err := encodeLine(&t.line, eventLine(rec)); err != nil {
		return err
	}
	if err := t.charge(int64(t.line.Len())); err != nil {
		return err
	}
	t.recs = append(t.recs, rec)
	t.seqs = append(t.seqs, int64(next))
	return nil
}

func seqText(s *int64) string {
	if s == nil {
		return "none"
	}
	return strconv.FormatInt(*s, 10)
}

// op maps a surface operation: a replaced upstream range becomes the Go range of
// the events in it that were kept.
func (t *translator) op(at int64, so *surfaceOp) (event.Op, error) {
	if so == nil {
		return event.Op{}, nil
	}
	switch so.Kind {
	case "append":
		if so.Start != nil || so.End != nil {
			return event.Op{}, refuse(ReasonMalformed, fmt.Sprintf("seq %d: an append names a range", at))
		}
		return event.Append(), nil
	case "replace":
		if so.Start == nil || so.End == nil || *so.Start < 0 || *so.Start > *so.End || *so.End >= at {
			return event.Op{}, refuse(ReasonMalformed, fmt.Sprintf("seq %d: a replace needs an earlier range start..end", at))
		}
		first, last := int64(-1), int64(-1)
		for s := *so.Start; s <= *so.End; s++ {
			if g := t.seqs[s]; g >= 0 {
				if first < 0 {
					first = g
				}
				last = g
			}
		}
		if first < 0 {
			return event.Op{}, refuse(ReasonUnmapped, fmt.Sprintf("seq %d: the replaced range %d..%d holds no imported event", at, *so.Start, *so.End))
		}
		return event.Replace(event.Seq(first), event.Seq(last)), nil
	}
	return event.Op{}, refuse(ReasonUnmapped, fmt.Sprintf("seq %d: surfaceOp kind %q", at, so.Kind))
}

// sources maps the cited upstream seqs; a cited event translated to nothing is
// left out. Every range is checked against at before it is expanded: an
// endpoint below 0 or not earlier than at refuses the file, and the seqs one
// event cites may number at most at (the events before it) and are charged to
// the session's budget, so no list expands past what the file could hold.
func (t *translator) sources(at int64, raw []json.RawMessage) ([]event.Seq, error) {
	var out []event.Seq
	var cited int64
	for _, r := range raw {
		lo, hi, err := sourceRange(r)
		if err != nil {
			return nil, err
		}
		if lo < 0 || hi >= at {
			return nil, refuse(ReasonMalformed, fmt.Sprintf("seq %d cites %s, which is not a range of earlier seqs", at, r))
		}
		n := hi - lo + 1
		if cited += n; cited > at {
			return nil, refuse(ReasonMalformed, fmt.Sprintf("seq %d cites %d seqs, more than the %d before it", at, cited, at))
		}
		if err := t.charge(n); err != nil {
			return nil, err
		}
		for s := lo; s <= hi; s++ {
			if g := t.seqs[s]; g >= 0 {
				out = append(out, event.Seq(g))
			}
		}
	}
	return out, nil
}

// charge adds n bytes to the session's working set and refuses the file once
// the set passes the limit the store's import reads (sqlite.ImportOptions.Limit).
func (t *translator) charge(n int64) error {
	if t.size += n; t.size > t.limit {
		return refuse(ReasonTooLarge, fmt.Sprintf("the translated session passes %d bytes", t.limit))
	}
	return nil
}

// message builds an imported message with a deterministic id and its source.
func (t *translator) message(seq int64, role vocab.Role, extra map[string]any, blocks ...vocab.Block) (vocab.Message, error) {
	data := map[string]any{"seq": seq}
	maps.Copy(data, extra)
	b, err := json.Marshal(data)
	if err != nil {
		return vocab.Message{}, err
	}
	src := vocab.Source{Kind: SourceKind, Producers: []string{producer}, Data: b}
	return vocab.RestoreMessage("upstream-"+strconv.FormatInt(seq, 10), role, &src, blocks...)
}

// part is one upstream content part.
type part struct {
	Type       string          `json:"type"`
	Text       *string         `json:"text,omitempty"`
	Thinking   *string         `json:"thinking,omitempty"`
	Signature  string          `json:"signature,omitempty"`
	MimeType   string          `json:"mimeType,omitempty"`
	Attachment string          `json:"attachment,omitempty"`
	ID         string          `json:"id,omitempty"`
	Name       string          `json:"name,omitempty"`
	Arguments  json.RawMessage `json:"arguments,omitempty"`
}

// blocks maps a content list; thinking and tool calls only from the assistant.
func (t *translator) blocks(seq int64, raw json.RawMessage, role vocab.Role) ([]vocab.Block, error) {
	var parts []json.RawMessage
	if err := json.Unmarshal(raw, &parts); err != nil || parts == nil {
		return nil, refuse(ReasonMalformed, fmt.Sprintf("seq %d: content is not a list", seq))
	}
	out := make([]vocab.Block, 0, len(parts))
	for i, pr := range parts {
		var p part
		if err := strict(pr, &p, fmt.Sprintf("seq %d content %d", seq, i)); err != nil {
			return nil, err
		}
		switch {
		case p.Type == "text" && p.Text != nil:
			out = append(out, vocab.TextBlock(*p.Text))
		case p.Type == "image" && p.MimeType != "":
			ref, err := t.attach(p.Attachment)
			if err != nil {
				return nil, err
			}
			out = append(out, vocab.ImageBlock(p.MimeType, ref))
		case p.Type == "thinking" && p.Thinking != nil && role == vocab.RoleAssistant:
			out = append(out, vocab.ReasoningBlock(*p.Thinking, p.Signature, false))
		case p.Type == "toolCall" && role == vocab.RoleAssistant:
			out = append(out, vocab.ToolUseBlock(p.ID, p.Name, p.Arguments))
		default:
			return nil, refuse(ReasonUnmapped, fmt.Sprintf("seq %d content %d: a %q part in a %s message", seq, i, p.Type, role))
		}
	}
	return out, nil
}

// attach verifies the attachment digest names and returns its Go reference; the
// object is stored only when the session is imported.
func (t *translator) attach(digest string) (string, error) {
	if b, err := hex.DecodeString(digest); err != nil || len(b) != sha256.Size || hex.EncodeToString(b) != digest {
		return "", refuse(ReasonMalformed, fmt.Sprintf("attachment %q is not a lower-case SHA-256", digest))
	}
	if !t.seen[digest] {
		path := filepath.Join(t.root, attachmentsDir, digest)
		got, err := fileDigest(path)
		if err != nil {
			return "", refuse(ReasonMissingBlob, fmt.Sprintf("attachment %s: %v", digest, err))
		}
		if got != digest {
			return "", refuse(ReasonMissingBlob, fmt.Sprintf("attachment %s: its bytes hash to %s", digest, got))
		}
		t.seen[digest] = true
		t.blobs = append(t.blobs, attachment{digest: digest, path: path})
	}
	return string(blob.KindImage) + ":" + digest, nil
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func turnStart(_ *translator, seq int64, data json.RawMessage, _ event.Op, src []event.Seq) (event.Draft, error) {
	var p struct {
		Turn  int    `json:"turn"`
		Agent string `json:"agent,omitempty"`
	}
	if err := strict(data, &p, fmt.Sprintf("seq %d", seq)); err != nil {
		return event.Draft{}, err
	}
	return event.TurnStartType.Draft(event.TurnStart{Turn: p.Turn, Agent: p.Agent}, src...)
}

// turnReasons are the upstream turn end reasons, which are the Go kinds.
var turnReasons = []string{event.ReasonCompleted, event.ReasonMaxTokens, event.ReasonBlocked, event.ReasonAborted,
	event.ReasonError, event.ReasonInterrupted, event.ReasonStop, event.ReasonBudget, event.ReasonRefusal}

func turnEnd(_ *translator, seq int64, data json.RawMessage, _ event.Op, src []event.Seq) (event.Draft, error) {
	var p struct {
		Turn   int    `json:"turn"`
		Reason string `json:"reason"`
	}
	if err := strict(data, &p, fmt.Sprintf("seq %d", seq)); err != nil {
		return event.Draft{}, err
	}
	if !slices.Contains(turnReasons, p.Reason) {
		return event.Draft{}, refuse(ReasonUnmapped, fmt.Sprintf("seq %d: turn end reason %q", seq, p.Reason))
	}
	return event.TurnEndType.Draft(event.TurnEnd{Turn: p.Turn, Reason: event.Reason{Kind: p.Reason}}, src...)
}

type stepData struct {
	Turn int `json:"turn"`
	Step int `json:"step"`
}

func stepStart(_ *translator, seq int64, data json.RawMessage, _ event.Op, src []event.Seq) (event.Draft, error) {
	var p stepData
	if err := strict(data, &p, fmt.Sprintf("seq %d", seq)); err != nil {
		return event.Draft{}, err
	}
	return event.StepStartType.Draft(event.StepStart{Turn: p.Turn, Step: p.Step}, src...)
}

func stepEnd(_ *translator, seq int64, data json.RawMessage, _ event.Op, src []event.Seq) (event.Draft, error) {
	var p stepData
	if err := strict(data, &p, fmt.Sprintf("seq %d", seq)); err != nil {
		return event.Draft{}, err
	}
	return event.StepEndType.Draft(event.StepEnd{Turn: p.Turn, Step: p.Step}, src...)
}

func systemMessage(t *translator, seq int64, data json.RawMessage, op event.Op, src []event.Seq) (event.Draft, error) {
	var p struct {
		Content string `json:"content"`
	}
	if err := strict(data, &p, fmt.Sprintf("seq %d", seq)); err != nil {
		return event.Draft{}, err
	}
	m, err := t.message(seq, vocab.RoleSystem, nil, vocab.TextBlock(p.Content))
	if err != nil {
		return event.Draft{}, err
	}
	return event.SystemMessage.Draft(op, event.MessagePayload{Message: m}, src...)
}

// userSources are the upstream user/message sources: a human prompt, injected
// context, or a goal continuation.
var userSources = []string{"prompt", "context", "goal"}

func userMessage(t *translator, seq int64, data json.RawMessage, op event.Op, src []event.Seq) (event.Draft, error) {
	var p struct {
		Content json.RawMessage `json:"content"`
		Source  string          `json:"source,omitempty"`
	}
	if err := strict(data, &p, fmt.Sprintf("seq %d", seq)); err != nil {
		return event.Draft{}, err
	}
	if p.Source != "" && !slices.Contains(userSources, p.Source) {
		return event.Draft{}, refuse(ReasonUnmapped, fmt.Sprintf("seq %d: user message source %q", seq, p.Source))
	}
	blocks, err := t.blocks(seq, p.Content, vocab.RoleUser)
	if err != nil {
		return event.Draft{}, err
	}
	var extra map[string]any
	if p.Source != "" {
		extra = map[string]any{"source": p.Source}
	}
	m, err := t.message(seq, vocab.RoleUser, extra, blocks...)
	if err != nil {
		return event.Draft{}, err
	}
	return event.UserMessage.Draft(op, event.UserMessagePayload{Message: m}, src...)
}

func assistantMessage(t *translator, seq int64, data json.RawMessage, op event.Op, src []event.Seq) (event.Draft, error) {
	var p struct {
		Provider string          `json:"provider"`
		Model    string          `json:"model"`
		Content  json.RawMessage `json:"content"`
		Usage    json.RawMessage `json:"usage,omitempty"`
	}
	if err := strict(data, &p, fmt.Sprintf("seq %d", seq)); err != nil {
		return event.Draft{}, err
	}
	blocks, err := t.blocks(seq, p.Content, vocab.RoleAssistant)
	if err != nil {
		return event.Draft{}, err
	}
	extra := map[string]any{"provider": p.Provider, "model": p.Model}
	if len(p.Usage) > 0 {
		extra["usage"] = p.Usage
	}
	m, err := t.message(seq, vocab.RoleAssistant, extra, blocks...)
	if err != nil {
		return event.Draft{}, err
	}
	return event.AssistantMessage.Draft(op, event.AssistantMessagePayload{Message: m}, src...)
}

func toolCall(_ *translator, seq int64, data json.RawMessage, _ event.Op, src []event.Seq) (event.Draft, error) {
	var p struct {
		CallID    string `json:"callId"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	if err := strict(data, &p, fmt.Sprintf("seq %d", seq)); err != nil {
		return event.Draft{}, err
	}
	return event.ToolCall.Draft(event.ToolCallPayload{CallID: p.CallID, Name: p.Name, Arguments: p.Arguments}, src...)
}

func toolResult(t *translator, seq int64, data json.RawMessage, op event.Op, src []event.Seq) (event.Draft, error) {
	var p struct {
		CallID  string          `json:"callId"`
		Content json.RawMessage `json:"content"`
		IsError bool            `json:"isError,omitempty"`
	}
	if err := strict(data, &p, fmt.Sprintf("seq %d", seq)); err != nil {
		return event.Draft{}, err
	}
	blocks, err := t.blocks(seq, p.Content, vocab.RoleTool)
	if err != nil {
		return event.Draft{}, err
	}
	parts := make([]vocab.Part, len(blocks))
	for i, b := range blocks {
		parts[i] = vocab.Part{Text: b.Text, Image: b.Image}
	}
	m, err := t.message(seq, vocab.RoleTool, nil, vocab.ToolResultBlock(p.CallID, p.IsError, parts...))
	if err != nil {
		return event.Draft{}, err
	}
	return event.ToolResult.Draft(op, event.ToolResultPayload{Message: m, CallID: p.CallID, IsError: p.IsError}, src...)
}

// storeHeader maps upstream's header.
func storeHeader(h header) (store.Header, error) {
	if h.Type != "session" || h.ID == "" || h.DelegationDepth < 0 {
		return store.Header{}, refuse(ReasonMalformed, "the header is not a session header with an id")
	}
	created, err := time.Parse(time.RFC3339Nano, h.CreatedAt)
	if err != nil {
		return store.Header{}, refuse(ReasonMalformed, "header createdAt: "+err.Error())
	}
	if h.IsSeeded {
		return store.Header{}, refuse(ReasonUnmapped, "a seeded session (a fork of an inherited history) is not imported by this build")
	}
	if h.Origin != "" && h.Origin != "subagent" {
		return store.Header{}, refuse(ReasonUnmapped, fmt.Sprintf("header origin %q", h.Origin))
	}
	return store.Header{ID: h.ID, CreatedAt: created.UTC(), Cwd: h.Cwd, Origin: h.Origin, Creator: h.ParentSession,
		DelegationDepth: h.DelegationDepth, Preset: h.AgentPreset}, nil
}

// finish refuses a translated log the store would not admit or whose brackets
// the session core refuses (an unanswered call in a closed step).
func (t *translator) finish() error {
	if err := store.CheckOpen(t.reg, t.recs); err != nil {
		return refuse(ReasonUnmapped, "the translated log is not admitted: "+err.Error())
	}
	if _, err := surface.Replay(t.reg, t.recs); err != nil {
		return refuse(ReasonUnbalanced, err.Error())
	}
	return nil
}

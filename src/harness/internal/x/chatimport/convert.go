package chatimport

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/store"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/title"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
)

// Every imported message names its source: this kind, this producer and, for one
// of the export, its id there.
const (
	SourceKind = "chat-import"
	producer   = "deepseek chat export"
)

const (
	roleUser      = "USER"
	roleAssistant = "ASSISTANT"
)

// The statuses of a reply or a tool that have a rule of their own.
const (
	statusFinished = "FINISHED"
	statusFiltered = "CONTENT_FILTER"
	statusRunning  = "WIP"
	statusFailed   = "FAILED"
)

// The reasons the error code of a turn (chatimport/reply-<reason>) gives for a
// reply the import leaves out. failedReply names the other statuses the export
// documents.
const (
	replyMissing    = "missing"
	replyEmpty      = "empty"
	replyTemplate   = "template"
	replyUnfinished = "unfinished"
)

var failedReply = map[string]string{
	statusFailed: "failed", "TIMEOUT": "timeout", "INCOMPLETE": "incomplete",
	"CONTEXT_LENGTH_EXCEEDED": "context-length-exceeded",
}

// imageFunc is the reference and media type an image of the export is stored
// under; ok is false for one that cannot be stored, which becomes a note.
type imageFunc func(entry string) (ref blob.Ref, mediaType string, ok bool, err error)

// citedImage is an entry of the export and the object the records cite it as.
type citedImage struct {
	entry string
	ref   blob.Ref
}

// converted is one conversation as the records of a session.
type converted struct {
	title   string
	created time.Time
	recs    []event.Record
	// images are the images the records cite, each once.
	images []citedImage
}

type converter struct {
	key   string
	image imageFunc
	out   converted
	cited map[string]vocab.Block
	time  int64
}

// round is one question and the replies that follow it on the branch.
type round struct {
	question *message
	replies  []*message
}

// convert turns c into the records of a session: one turn per question of the
// branch the site shows. It reads nothing but c and what image reads.
func convert(key string, c *conversation, image imageFunc, reg *event.Registry) (*converted, error) {
	rounds, err := c.rounds()
	if err != nil {
		return nil, err
	}
	v := &converter{key: key, image: image, cited: map[string]vocab.Block{}}
	turn := 0
	for _, r := range rounds {
		if r.filtered() {
			continue
		}
		turn++
		if err := v.turn(turn, r); err != nil {
			return nil, err
		}
	}
	if turn == 0 {
		return nil, malformed("the conversation has no question to import")
	}
	if v.out.title = cleanTitle(c.Title); v.out.title != "" {
		// Pinned: the harness does not rename a conversation the person knows.
		if err := v.add(title.TitleType.Draft(title.TitlePayload{Title: v.out.title, Source: title.SourceUser, Pinned: true})); err != nil {
			return nil, err
		}
	}
	v.out.created = time.UnixMilli(v.out.recs[0].Time).UTC()
	if err := store.CheckOpen(reg, v.out.recs); err != nil {
		return nil, malformed("the converted log is not admitted: %v", err)
	}
	if _, err := surface.Replay(reg, v.out.recs); err != nil {
		return nil, malformed("the converted log does not replay: %v", err)
	}
	return &v.out, nil
}

func cleanTitle(s *string) string { return title.Normalize(orEmpty(s), title.DefaultMaxTitleBytes) }

func (c *conversation) rounds() ([]round, error) {
	line, err := c.branch()
	if err != nil {
		return nil, err
	}
	var rounds []round
	for _, m := range line {
		switch m.Role {
		case roleUser:
			rounds = append(rounds, round{question: m})
		case roleAssistant:
			// A reply before any question answers nothing.
			if n := len(rounds); n > 0 {
				rounds[n-1].replies = append(rounds[n-1].replies, m)
			}
		default:
			return nil, malformed("message %d has the role %q", *m.ID, m.Role)
		}
	}
	return rounds, nil
}

// filtered reports a round the vendor's filter withdrew: the question goes with
// its reply, so the model never sees one without the other.
func (r round) filtered() bool {
	if r.question.Status == statusFiltered {
		return true
	}
	for _, m := range r.replies {
		if m.Status == statusFiltered {
			return true
		}
	}
	return false
}

func (v *converter) turn(n int, r round) error {
	if err := v.at(r.question); err != nil {
		return err
	}
	blocks, _, err := v.blocks(r.question)
	if err != nil {
		return err
	}
	if len(blocks) == 0 {
		blocks = []vocab.Block{vocab.TextBlock("[empty message]")}
	}
	question, err := v.message(r.question, vocab.RoleUser, blocks)
	if err != nil {
		return err
	}
	if err := v.add(event.TurnStartType.Draft(event.TurnStart{Turn: n})); err != nil {
		return err
	}
	if n == 1 {
		if err := v.holdPrompt(); err != nil {
			return err
		}
	}
	if err := v.add(event.UserMessage.Draft(event.Append(), event.UserMessagePayload{Message: question})); err != nil {
		return err
	}
	why, step := replyMissing, 0
	for _, reply := range r.replies {
		if err := v.at(reply); err != nil {
			return err
		}
		blocks, template, err := v.blocks(reply)
		if err != nil {
			return err
		}
		if why = leaveOut(reply.Status, template, len(blocks)); why != "" {
			continue
		}
		step++
		if err := v.step(n, step, reply, blocks); err != nil {
			return err
		}
	}
	end := event.Reason{Kind: event.ReasonCompleted}
	if why != "" {
		end = event.Reason{Kind: event.ReasonError, Detail: replyCodePrefix + why}
	}
	return v.add(event.TurnEndType.Draft(event.TurnEnd{Turn: n, Reason: end}))
}

// holdPrompt puts an empty system message at the first place of the history. The
// prompt of the agent that continues the session replaces it there; without it
// the prompt would be appended behind the imported history.
func (v *converter) holdPrompt() error {
	m, err := vocab.RestoreMessage(v.messageID("system"), vocab.RoleSystem, source(""), vocab.TextBlock(""))
	if err != nil {
		return err
	}
	return v.add(event.SystemMessage.Draft(event.Append(), event.MessagePayload{Message: m}))
}

// leaveOut is why a reply is left out, "" for one that is imported.
func leaveOut(status string, template bool, blocks int) string {
	switch {
	case template:
		return replyTemplate
	case failedReply[status] != "":
		return failedReply[status]
	case status != statusFinished:
		return replyUnfinished
	case blocks == 0:
		return replyEmpty
	}
	return ""
}

func (v *converter) step(turn, step int, reply *message, blocks []vocab.Block) error {
	m, err := v.message(reply, vocab.RoleAssistant, blocks)
	if err != nil {
		return err
	}
	if err := v.add(event.StepStartType.Draft(event.StepStart{Turn: turn, Step: step})); err != nil {
		return err
	}
	if err := v.add(event.AssistantMessage.Draft(event.Append(), event.AssistantMessagePayload{Message: m})); err != nil {
		return err
	}
	return v.add(event.StepEndType.Draft(event.StepEnd{Turn: turn, Step: step}))
}

// at moves the log's time to m's, never backwards.
func (v *converter) at(m *message) error {
	t, err := parseTime(m.Inserted)
	if err != nil {
		return malformed("message %d: inserted_at: %v", *m.ID, err)
	}
	v.time = max(v.time, t.UnixMilli())
	return nil
}

func (v *converter) add(d event.Draft, err error) error {
	if err != nil {
		return err
	}
	rec, err := d.Stamp(event.Seq(len(v.out.recs)), v.time)
	if err != nil {
		return err
	}
	v.out.recs = append(v.out.recs, rec)
	return nil
}

func source(data string) *vocab.Source {
	return &vocab.Source{Kind: SourceKind, Producers: []string{producer}, Data: []byte(data)}
}

func (v *converter) message(m *message, role vocab.Role, blocks []vocab.Block) (vocab.Message, error) {
	return vocab.RestoreMessage(v.messageID(fmt.Sprint(*m.ID)), role, source(fmt.Sprintf(`{"message_id":%d}`, *m.ID)), blocks...)
}

// messageID derives a message's id from where it came from, so the same export
// always converts to the same records.
func (v *converter) messageID(name string) string { return "msg_" + digest(v.key+"\x00"+name) }

// digest is 32 hex digits of s's SHA-256.
func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}

// blocks maps the fragments of m, in order. template reports a reply the vendor
// wrote in place of the model's.
func (v *converter) blocks(m *message) (out []vocab.Block, template bool, err error) {
	frags, err := m.decode()
	if err != nil {
		return nil, false, err
	}
	text := func(s string) {
		if s != "" {
			out = append(out, vocab.TextBlock(s))
		}
	}
	for _, f := range frags {
		switch f.Type {
		case fragTemplate:
			template = true
		case fragThink:
			if *f.Content != "" && m.Role == roleAssistant {
				out = append(out, vocab.ReasoningBlock(*f.Content, "", false))
			}
		case fragRequest, fragResponse:
			text(*f.Content)
		case fragSearch, fragOpen, fragReadLink:
			text(links(f))
		case fragFile:
			for _, file := range f.Files {
				b, err := v.file(file)
				if err != nil {
					return nil, false, err
				}
				out = append(out, b)
			}
		}
	}
	return out, template, nil
}

// file is an image whose bytes the export holds, or a note naming the file.
func (v *converter) file(f exportFile) (vocab.Block, error) {
	if f.IsImage && f.Path != nil {
		if b, ok := v.cited[*f.Path]; ok {
			return b, nil
		}
		ref, mediaType, ok, err := v.image(*f.Path)
		if err != nil {
			return vocab.Block{}, err
		}
		if ok {
			b := vocab.ImageBlock(mediaType, ref.String())
			v.cited[*f.Path] = b
			v.out.images = append(v.out.images, citedImage{*f.Path, ref})
			return b, nil
		}
	}
	name := title.Normalize(path.Base(strings.ReplaceAll(f.Name, `\`, "/")), 0)
	return vocab.TextBlock(fmt.Sprintf("[file: %s, %d bytes]", name, max(f.Size, 0))), nil
}

// links is a web search or an opened page as Markdown: what was asked for, then
// one line per page. One that never finished shows nothing.
func links(f fragment) string {
	status, failed := orEmpty(f.Status), ""
	if status == statusRunning {
		return ""
	}
	if status == statusFailed {
		failed = " (failed)"
	}
	var lines []string
	add := func(address, text *string) {
		if s := link(orEmpty(address), orEmpty(text)); s != "" {
			lines = append(lines, "- "+s)
		}
	}
	add(f.URL, f.Title)
	for _, r := range f.Results {
		add(r.URL, r.Title)
	}
	head := "Opened page" + failed + ":"
	if f.Type == fragSearch {
		var queries []string
		for _, q := range f.Queries {
			queries = append(queries, escape(q))
		}
		head = "Web search" + failed + ": " + strings.Join(queries, "; ")
	} else if len(lines) == 0 {
		return ""
	}
	if len(lines) == 0 {
		return head
	}
	return head + "\n\n" + strings.Join(lines, "\n")
}

// link is a Markdown link to an http or https address, or its text alone for
// any other one.
func link(address, text string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return escape(text)
	}
	if text = escape(text); text == "" {
		text = escape(u.String())
	}
	return "[" + text + "](<" + strings.NewReplacer("<", "%3C", ">", "%3E").Replace(u.String()) + ">)"
}

var markdown = strings.NewReplacer(`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "<", `\<`, ">", `\>`)

// escape is s on one line with no Markdown of its own.
func escape(s string) string { return markdown.Replace(title.Normalize(s, 0)) }

func orEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

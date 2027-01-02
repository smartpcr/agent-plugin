package transcript

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"strconv"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/host/access"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/chat/fileactions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/mask"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/remoteimage"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/render"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/usertext"
)

// The built-in node kinds of M3 (ui-conversation.md §6.3); C80 and C81
// register theirs through Register.
const (
	KindTurn      = "turn"
	KindUser      = "user"
	KindAssistant = "assistant"
)

type (
	nodeData struct {
		// ID is the element id, from the node key (domID).
		ID        string
		Kind      string
		Seq, Turn int64
		Shell     ui.SafeHTML
		// Failed is the event type of a node that could not be drawn.
		Failed string
		// OOB replaces the node on the page by its id.
		OOB bool
	}
	cursorData struct {
		After int64
		OOB   bool
	}
	earlierData struct {
		Session string
		Before  int64
	}
	earlierBox struct {
		E   *earlierData
		OOB bool
	}
	pageData struct {
		Session string
		Nodes   []nodeData
		Cursor  cursorData
		Earlier earlierBox
	}
	historyData struct {
		Session string
		Nodes   []nodeData
		More    bool
		Replace bool
		Earlier earlierBox
	}
	turnData struct {
		Turn   int
		Reason string
	}
	// liveData is the tail region: the in-flight attempt's reasoning, its
	// text drawn as markdown and its tool calls being prepared; empty, it
	// clears the region.
	liveData struct {
		Reasoning kit.Data
		Text      ui.SafeHTML
		Shown     bool
		Calls     []ui.SafeHTML
	}
)

var views = template.Must(kit.Template("transcript").Parse(
	`{{define "transcript/node"}}<article id="{{.ID}}" class="t-node{{if .Failed}} t-failed{{end}}" data-kind="{{.Kind}}" data-seq="{{.Seq}}" data-turn="{{.Turn}}"{{if .Failed}} data-type="{{.Failed}}"{{end}}{{if .OOB}} hx-swap-oob="true"{{end}}>` +
		`{{if .Failed}}<p class="t-failed-text">{{t "transcript.failed"}}</p>{{else}}{{.Shell.HTML}}{{end}}</article>{{end}}` +
		`{{define "transcript/append"}}<div hx-swap-oob="beforeend:#transcript">{{template "transcript/node" .}}</div>{{end}}` +
		`{{define "transcript/cursor"}}<div id="stream-cursor" hidden data-after="{{.After}}"{{if .OOB}} hx-swap-oob="true"{{end}}></div>{{end}}` +
		`{{define "transcript/earlier"}}<div id="transcript-earlier"{{if .OOB}} hx-swap-oob="true"{{end}}>{{with .E}}<a id="transcript-earlier-link" class="transcript-earlier" href="/sessions/{{.Session}}/events?before={{.Before}}" hx-get="/sessions/{{.Session}}/events?before={{.Before}}" hx-target="#transcript" hx-swap="afterbegin">{{t "transcript.earlier"}}</a>{{end}}</div>{{end}}` +
		`{{define "transcript/page"}}{{template "transcript/earlier" .Earlier}}<section id="transcript" class="transcript" data-session="{{.Session}}">{{range .Nodes}}{{template "transcript/node" .}}{{end}}</section><div id="transcript-live" class="transcript-live"></div>` +
		`{{template "transcript/cursor" .Cursor}}{{end}}` +
		`{{define "transcript/live"}}<div id="transcript-live" class="transcript-live" hx-swap-oob="true">{{if .Reasoning.Value}}<div class="t-live-reasoning">{{template "kit/data" .Reasoning}}</div>{{end}}{{if .Shown}}<div class="t-assistant t-live">{{.Text.HTML}}</div>{{end}}{{range .Calls}}<div class="t-live-call">{{.HTML}}</div>{{end}}</div>{{end}}` +
		`{{define "transcript/history"}}<div class="transcript-history" data-session="{{.Session}}"{{if .More}} data-more="true"{{end}}>{{range .Nodes}}{{template "transcript/node" .}}{{end}}</div>{{if .Replace}}{{template "transcript/earlier" .Earlier}}{{end}}{{end}}` +
		`{{define "transcript/user"}}<div class="t-user">{{.Body.HTML}}</div>{{end}}` +
		`{{define "transcript/assistant"}}<div class="t-assistant">{{.Body.HTML}}</div>{{end}}` +
		`{{define "transcript/main"}}{{.Body.HTML}}{{end}}` +
		`{{define "transcript/turn"}}<div class="t-turn" data-turn="{{.Turn}}"{{with .Reason}} data-reason="{{.}}"{{end}}></div>{{end}}`))

var (
	nodeView      = ui.Register[nodeData]("transcript/node", views)
	appendView    = ui.Register[nodeData]("transcript/append", views)
	cursorView    = ui.Register[cursorData]("transcript/cursor", views)
	pageView      = ui.Register[pageData]("transcript/page", views)
	historyView   = ui.Register[historyData]("transcript/history", views)
	userView      = ui.Register[Drawn]("transcript/user", views)
	assistantView = ui.Register[Drawn]("transcript/assistant", views)
	turnView      = ui.Register[turnData]("transcript/turn", views)
	mainView      = ui.Register[Drawn]("transcript/main", views)
	liveView      = ui.Register[liveData]("transcript/live", views)
)

// Drawn is markup the transcript drew, as a view's data: a struct so no view is
// instantiated at ui.SafeHTML itself (archtest TestNoHTMLConversionOutsideUI).
type Drawn struct{ Body ui.SafeHTML }

// Main is the view a route answers a drawn Page.Main or History with.
func Main() ui.View[Drawn] { return mainView }

func (s *Service) nodes(ctx context.Context, env ui.Req, rows []Row) []nodeData {
	out := make([]nodeData, 0, len(rows))
	feet := map[string]func(int64) (ui.SafeHTML, error){}
	for _, r := range rows {
		foot, ok := feet[r.Session]
		if !ok {
			foot = s.footer(env, r.Session)
			feet[r.Session] = foot
		}
		out = append(out, s.node(ctx, env, r, false, foot))
	}
	return out
}

// footer draws the footers of sid's assistant messages in one render; nil
// draws none.
func (s *Service) footer(env ui.Req, sid string) func(int64) (ui.SafeHTML, error) {
	if s.o.Footer == nil {
		return nil
	}
	return s.o.Footer(env, sid)
}

// domID is node key k as an element id: "t-" and k with every byte but
// [A-Za-z0-9-] written "_xx" in hex, so distinct keys have distinct ids.
func domID(k NodeKey) string {
	var b strings.Builder
	b.WriteString("t-")
	for i := 0; i < len(k); i++ {
		c := k[i]
		if c == '-' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "_%02x", c)
		}
	}
	return b.String()
}

func (s *Service) canLoadImage(env ui.Req, sid string) bool {
	return s.o.CanLoadImage == nil || s.o.CanLoadImage(env, sid)
}

// node is r drawn by its definition, an assistant message followed by what
// foot draws for it; a failed fold, a kind no longer registered or a View that
// panics is the one "could not render" row. ctx is the render's: what the
// node reads to draw (its reasoning region) stops with it.
func (s *Service) node(ctx context.Context, env ui.Req, r Row, oob bool, foot func(int64) (ui.SafeHTML, error)) (n nodeData) {
	n = nodeData{ID: domID(r.NodeKey), Kind: r.Kind, Seq: int64(r.Seq), Turn: int64(r.Turn), OOB: oob}
	if f, ok := isFailed(r.Body); ok {
		n.Failed = f.Failed
		return n
	}
	d, ok := s.reg.def(r.Kind)
	if !ok {
		n.Failed = r.Kind
		return n
	}
	defer func() {
		if p := recover(); p != nil {
			s.warn(fmt.Errorf("transcript: %s view of %s: %v", r.Kind, r.NodeKey, p))
			n.Shell, n.Failed = ui.SafeHTML{}, r.Kind
		}
	}()
	closed := false
	if d.Closed != nil {
		var c Node
		if c, closed = d.Closed(r.Body, BodyRef{Session: r.Session, Key: r.NodeKey, At: r.Last + 1}, env); closed {
			n.Shell = c.Shell
		}
	}
	if !closed {
		n.Shell = d.View(r.Body, env).Shell
	}
	// A node's attachments are drawn by the gallery partial after it
	// (DH-D-UICHAT-9): images open in the lightbox, files download, copy and
	// drag out, all on the session.attachment byte route, which answers only a
	// ref this session holds. A name is masked as sent text is; the text itself
	// is not, for a masked one no longer reads as a chip. Only the owner gets it:
	// a chip can name a ref the byte route refuses to anyone else, and such a
	// reader's page offers no control it may not use (DH-T-XSHARE-4); the chip in
	// the text still names the file.
	if d.Files != nil && env.Principal.Kind == access.KindOwner {
		if files := d.Files(r.Body); len(files) > 0 {
			for i := range files {
				files[i].Session, files[i].Name = r.Session, s.mask.Text(files[i].Name)
			}
			n.Shell = ui.Join(n.Shell, viewOf(fileactions.Gallery(env, n.ID+"-files", files)))
		}
	}
	// A model message's remote images wait for a click (DH-D-UICONV-5): one
	// slot each after the message, none of them an <img>.
	if r.Kind == KindAssistant {
		if rs := s.reasoning(ctx, env, r, decode[textState](r.Body)); !rs.IsZero() {
			n.Shell = ui.Join(rs, n.Shell)
		}
		if addrs := render.RemoteImages(Text(r)); len(addrs) > 0 {
			n.Shell = ui.Join(n.Shell, viewOf(remoteimage.Slots(env, r.Session, int64(r.Seq), addrs, s.canLoadImage(env, r.Session))))
		}
		if foot != nil {
			f, err := foot(int64(r.Seq))
			if err != nil {
				s.warn(fmt.Errorf("transcript: the footer of %s: %w", r.NodeKey, err))
			} else {
				n.Shell = ui.Join(n.Shell, f)
			}
		}
	}
	return n
}

// seqID matches every event of its type as the start of its own node.
func seqID(ev event.Event) (string, Role, bool, bool) {
	return strconv.FormatUint(uint64(ev.Seq()), 10), Start, false, true
}

// text is m's text blocks, a blank line apart.
func text(m vocab.Message) string {
	var parts []string
	for _, b := range m.Blocks() {
		if b.Kind == vocab.KindText && b.Text != nil {
			parts = append(parts, b.Text.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func encode(v any) State {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func decode[T any](s State) T {
	var v T
	if err := json.Unmarshal(s, &v); err != nil {
		panic(fmt.Sprintf("transcript: state: %v", err))
	}
	return v
}

// textState is the state of a user or assistant node; an assistant node also
// keeps the indexes of its settled reasoning blocks, not their text, and a user
// node the images of its message.
type textState struct {
	Text      string        `json:"text"`
	Reasoning []int         `json:"reasoning,omitempty"`
	Images    []vocab.Image `json:"images,omitempty"`
}

// Text is the text of a user or assistant node; "" for any other kind, and
// for an assistant message that only asks for tool calls.
func Text(r Row) string {
	if (r.Kind != KindUser && r.Kind != KindAssistant) || len(r.Body) == 0 {
		return ""
	}
	return decode[textState](r.Body).Text
}

// Ended reports whether r is a turn node whose turn has ended.
func Ended(r Row) bool {
	return r.Kind == KindTurn && len(r.Body) > 0 && decode[turnData](r.Body).Reason != ""
}

func builtins(m mask.Masker) []NodeDef {
	return []NodeDef{
		{
			Kind:  KindTurn,
			Types: []string{event.TurnStartType.Name(), event.TurnEndType.Name()},
			Match: func(ev event.Event) (string, Role, bool, bool) {
				if ev.Type() == event.TurnStartType.Name() {
					t, err := event.TurnStartType.As(ev)
					return strconv.Itoa(t.Turn), Start, false, err == nil
				}
				t, err := event.TurnEndType.As(ev)
				return strconv.Itoa(t.Turn), Update, false, err == nil
			},
			Fold: func(prev State, ev event.Event) State {
				if ev.Type() == event.TurnStartType.Name() {
					t, err := event.TurnStartType.As(ev)
					if err != nil {
						panic(err)
					}
					return encode(turnData{Turn: t.Turn})
				}
				t, err := event.TurnEndType.As(ev)
				if err != nil {
					panic(err)
				}
				return encode(turnData{Turn: t.Turn, Reason: t.Reason.Kind})
			},
			View: func(s State, env ui.Req) Node {
				return Node{Shell: viewOf(turnView.HTML(env, decode[turnData](s)))}
			},
		},
		{
			Kind: KindUser,
			// Version 1 keeps the message's images.
			Version: 1,
			Types:   []string{event.UserMessage.Name()},
			Match:   seqID,
			Fold: func(_ State, ev event.Event) State {
				p, err := event.UserMessage.As(ev)
				if err != nil {
					panic(err)
				}
				t := p.Display
				if t == "" {
					t = text(p.Message)
				}
				return encode(textState{Text: t, Images: images(p.Message)})
			},
			// H-8 closed (step 41.10): sent user text is drawn by the
			// user-text view, mentions as chips and credentials masked; it is
			// escaped, never Markdown.
			View: func(s State, env ui.Req) Node {
				return Node{Shell: viewOf(userView.HTML(env, Drawn{viewOf(usertext.HTML(env, decode[textState](s).Text, m))}))}
			},
			Files: stateFiles,
		},
		{
			Kind: KindAssistant,
			// Version 1 keeps the indexes of the settled reasoning blocks
			// (P-43); their text is read from the event when drawn.
			Version: 1,
			Types:   []string{event.AssistantMessage.Name()},
			Match:   seqID,
			Fold: func(_ State, ev event.Event) State {
				p, err := event.AssistantMessage.As(ev)
				if err != nil {
					panic(err)
				}
				return encode(textState{Text: text(p.Message), Reasoning: reasonings(p.Message)})
			},
			// Model text goes through the one sanitizer.
			View: func(s State, env ui.Req) Node {
				return Node{Shell: viewOf(assistantView.HTML(env, Drawn{render.Markdown(env, decode[textState](s).Text)}))}
			},
			Files: stateFiles,
		},
	}
}

// images are the image blocks of m. An imported message names them by no chip.
func images(m vocab.Message) []vocab.Image {
	var out []vocab.Image
	for _, b := range m.Blocks() {
		if b.Image != nil {
			out = append(out, *b.Image)
		}
	}
	return out
}

// stateFiles are the files the chips of a user or assistant node's text name, and
// the images its message carries beside them.
func stateFiles(s State) []fileactions.File {
	if len(s) == 0 {
		return nil
	}
	st := decode[textState](s)
	return fileactions.Carried(st.Text, st.Images)
}

// viewOf is h; a view that fails is a node that cannot be drawn.
func viewOf(h ui.SafeHTML, err error) ui.SafeHTML {
	if err != nil {
		panic(err)
	}
	return h
}

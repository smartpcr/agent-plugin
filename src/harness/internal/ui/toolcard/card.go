package toolcard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/chat/fileactions"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/kit"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/msg"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/render"
	"github.com/smartpcr/agent-plugin/src/harness/internal/ui/transcript"
)

// Kind is the transcript node kind of a tool card; its ids are call ids.
const Kind = "tool"

// Version is the card definition's behaviour version (transcript.NodeDef);
// 2 keeps the images of a result.
const Version = 2

// OutputHeadLines is how many lines of a result a card shows before it folds
// the rest away (ui-conversation.md §6.2; an unmeasured starting point).
const OutputHeadLines = 200

// Card is one call drawn: the call row (state, tool name, arguments), the
// result row (what decided a final state, or what the card is waiting on), and
// the folded, bounded output body.
type Card struct {
	Call   ui.SafeHTML
	Result ui.SafeHTML
	Body   ui.SafeHTML
}

type (
	callData struct {
		Badge   kit.Badge
		Name    kit.Data
		Args    ui.SafeHTML
		HasArgs bool
	}
	resultData struct {
		State      State
		Code       kit.Data
		By         kit.Data
		Decided    kit.Text
		HasDecided bool
		Late       kit.Text
		HasLate    bool
	}
	bodyData struct {
		Out       ui.SafeHTML
		Cut       kit.Text
		HasCut    bool
		Truncated bool
	}
	cardData struct {
		Facts Facts
		Card  Card
	}
)

var views = template.Must(kit.Template("toolcard").Parse(
	`{{define "toolcard/call"}}<header class="tc-call">{{template "kit/badge" .Badge}} <code class="tc-name">{{template "kit/data" .Name}}</code></header>` +
		`{{if .HasArgs}}<details class="tc-args"><summary>{{t "toolcard.arguments"}}</summary>{{.Args.HTML}}</details>{{end}}{{end}}` +
		`{{define "toolcard/result"}}{{if eq .State "waiting-approval"}}<p class="tc-hint">{{t "toolcard.waiting-approval.hint"}}</p>` +
		`{{else if eq .State "outcome-unknown"}}<p class="tc-warning" role="note">{{t "toolcard.outcome-unknown.hint"}}</p>{{end}}` +
		`{{if .Code.Value}}<p class="tc-code"><code>{{template "kit/data" .Code}}</code>{{if .By.Value}} <span class="tc-by">{{template "kit/data" .By}}</span>{{end}}</p>{{end}}` +
		`{{if .HasDecided}}<p class="tc-decision">{{template "kit/text" .Decided}}</p>{{end}}` +
		`{{if .HasLate}}<p class="tc-late" role="note">{{template "kit/text" .Late}}</p>{{end}}{{end}}` +
		`{{define "toolcard/body"}}{{if .Truncated}}<p class="tc-truncated" role="note">{{t "toolcard.truncated"}}</p>{{end}}` +
		`<details class="tc-output"{{if .Truncated}} data-truncated="true"{{end}}><summary>{{t "toolcard.output"}}</summary>{{.Out.HTML}}` +
		`{{if .HasCut}}<p class="tc-cut">{{template "kit/text" .Cut}}</p>{{end}}</details>{{end}}` +
		`{{define "toolcard/card"}}<div class="tc" data-call="{{.Facts.Call}}" data-state="{{.Facts.State}}"{{with .Facts.Parent}} data-parent="{{.}}"{{end}}` +
		`{{with .Facts.Decision}} data-decision="{{.}}"{{end}}{{with .Facts.Late}} data-late="{{if .OK}}ok{{else}}failed{{end}}"{{end}}>` +
		`{{.Card.Call.HTML}}{{.Card.Result.HTML}}{{.Card.Body.HTML}}</div>{{end}}`))

var (
	callView   = ui.Register[callData]("toolcard/call", views)
	resultView = ui.Register[resultData]("toolcard/result", views)
	bodyView   = ui.Register[bodyData]("toolcard/body", views)
	cardView   = ui.Register[cardData]("toolcard/card", views)
)

// labels and tones of the states; a final state that is not success is never
// drawn in the success tone.
var (
	labels = map[State]msg.Key{
		Preparing: msg.ToolcardPreparing, WaitingApproval: msg.ToolcardWaitingApproval, Running: msg.ToolcardRunning,
		Finished: msg.ToolcardFinished, Failed: msg.ToolcardFailed, Denied: msg.ToolcardDenied,
		Cancelled: msg.ToolcardCancelled, NotStarted: msg.ToolcardNotStarted, OutcomeUnknown: msg.ToolcardOutcomeUnknown,
	}
	tones = map[State]kit.Tone{
		Preparing: kit.ToneNeutral, WaitingApproval: kit.ToneWarning, Running: kit.ToneInfo,
		Finished: kit.ToneSuccess, Failed: kit.ToneError, Denied: kit.ToneError,
		Cancelled: kit.ToneNeutral, NotStarted: kit.ToneNeutral, OutcomeUnknown: kit.ToneWarning,
	}
	// decisions are the approval outcomes that let a call run, as the card
	// says them; a refusal is already the card's state and its result's code.
	decisions = map[approval.Outcome]msg.Key{
		approval.OutcomeAllowedOnce: msg.ToolcardAllowedOnce, approval.OutcomeAllowedByGrant: msg.ToolcardAllowedByGrant,
	}
)

// Draw is f as a card for env. Arguments and output are code text through
// ui/render, never Markdown; output past OutputHeadLines lines is cut with a
// note of how many lines are not shown.
func Draw(env ui.Req, f Facts) (Card, error) {
	label, ok := labels[f.State]
	if !ok {
		return Card{}, fmt.Errorf("toolcard: call %s has no state %q", f.Call, f.State)
	}
	name := f.Name
	if name == "" {
		name = f.Call
	}
	cd := callData{Badge: kit.Badge{Label: kit.Msg(label), Tone: tones[f.State]}, Name: kit.Data{Value: name}}
	if args := shorten(prettyJSON(f.Args), f.Cwd, f.Home); args != "" {
		cd.Args, cd.HasArgs = render.Code(env, args), true
	}
	var c Card
	var err error
	if c.Call, err = callView.HTML(env, cd); err != nil {
		return Card{}, err
	}
	rd := resultData{State: f.State}
	if r := f.Result; r != nil {
		rd.Code, rd.By = kit.Data{Value: r.Code}, kit.Data{Value: r.By}
	}
	if k, ok := decisions[f.Decision]; ok {
		rd.Decided, rd.HasDecided = kit.Msg(k), true
	}
	if l := f.Late; l != nil {
		rd.Late, rd.HasLate = kit.Msg(msg.ToolcardReturnedFailed), true
		if l.OK {
			rd.Late = kit.Msg(msg.ToolcardReturnedLater)
		}
	}
	if c.Result, err = resultView.HTML(env, rd); err != nil {
		return Card{}, err
	}
	if r := f.Result; r != nil && r.Text != "" {
		head, rest := headLines(shorten(r.Text, f.Cwd, f.Home), OutputHeadLines)
		bd := bodyData{Out: render.Code(env, head), Truncated: r.Truncated}
		if rest > 0 {
			bd.Cut, bd.HasCut = kit.Msg(msg.ToolcardLinesCut, rest), true
		}
		if c.Body, err = bodyView.HTML(env, bd); err != nil {
			return Card{}, err
		}
	}
	return c, nil
}

// HTML is f's card drawn as one element.
func HTML(env ui.Req, f Facts) (ui.SafeHTML, error) {
	c, err := Draw(env, f)
	if err != nil {
		return ui.SafeHTML{}, err
	}
	return cardView.HTML(env, cardData{Facts: f, Card: c})
}

// PartOutput is the lazy body part of a closed card: its output.
const PartOutput = "output"

type (
	closedData struct {
		URL       string
		Lines     kit.Text
		Truncated bool
	}
	pageData struct {
		Out  ui.SafeHTML
		URL  string
		More kit.Text
		Has  bool
	}
)

var lazy = template.Must(kit.Template("toolcard-lazy").Parse(
	`{{define "toolcard/closed"}}{{if .Truncated}}<p class="tc-truncated" role="note">{{t "toolcard.truncated"}}</p>{{end}}` +
		`<details class="tc-output" data-lazy="output"{{if .Truncated}} data-truncated="true"{{end}} hx-get="{{.URL}}" hx-trigger="toggle once" hx-target="find .tc-lazy" hx-swap="innerHTML">` +
		`<summary>{{t "toolcard.output"}} <span class="tc-lines">{{template "kit/text" .Lines}}</span></summary><div class="tc-lazy" aria-live="polite"></div></details>{{end}}` +
		`{{define "toolcard/page"}}{{.Out.HTML}}{{if .Has}}<button type="button" class="tc-more" hx-get="{{.URL}}" hx-target="this" hx-swap="outerHTML">{{template "kit/text" .More}}</button>{{end}}{{end}}`))

var (
	closedView = ui.Register[closedData]("toolcard/closed", lazy)
	pageView   = ui.Register[pageData]("toolcard/page", lazy)
)

// Closed is f's card closed (DH-D-UICONV-8): a settled call's output is not
// drawn; the card says how many lines it has and fetches them from ref when
// it is opened. A card with no output is not closed.
func Closed(env ui.Req, f Facts, ref transcript.BodyRef) (ui.SafeHTML, bool, error) {
	r := f.Result
	if r == nil || r.Text == "" {
		return ui.SafeHTML{}, false, nil
	}
	bare := f
	rr := *r
	rr.Text = ""
	bare.Result = &rr
	c, err := Draw(env, bare)
	if err != nil {
		return ui.SafeHTML{}, false, err
	}
	n := len(lines(shorten(r.Text, f.Cwd, f.Home)))
	if c.Body, err = closedView.HTML(env, closedData{URL: ref.URL(PartOutput, 0), Lines: kit.Msg(msg.ToolcardLines, n), Truncated: r.Truncated}); err != nil {
		return ui.SafeHTML{}, false, err
	}
	h, err := cardView.HTML(env, cardData{Facts: f, Card: c})
	return h, err == nil, err
}

// Body is page q.From of f's output: OutputHeadLines lines and, when more
// follow, a button fetching the next page in its place.
func Body(env ui.Req, f Facts, q transcript.BodyQuery) (ui.SafeHTML, error) {
	if q.Part != PartOutput || f.Result == nil || f.Result.Text == "" {
		return ui.SafeHTML{}, fmt.Errorf("%w: call %s has no %q", transcript.ErrNoBody, f.Call, q.Part)
	}
	all := lines(shorten(f.Result.Text, f.Cwd, f.Home))
	if q.From >= len(all) {
		return ui.SafeHTML{}, fmt.Errorf("%w: call %s has %d lines, not %d", transcript.ErrNoBody, f.Call, len(all), q.From)
	}
	end := min(q.From+OutputHeadLines, len(all))
	d := pageData{Out: render.Code(env, strings.Join(all[q.From:end], ""))}
	if rest := len(all) - end; rest > 0 {
		d.URL, d.More, d.Has = q.Ref.URL(PartOutput, end), kit.Msg(msg.ToolcardMore, rest), true
	}
	return pageView.HTML(env, d)
}

// lines are s's lines, each with its newline; a final empty line is none.
func lines(s string) []string {
	l := strings.SplitAfter(s, "\n")
	if l[len(l)-1] == "" {
		l = l[:len(l)-1]
	}
	return l
}

// prettyJSON is s indented when it is a JSON object or array, else s.
func prettyJSON(s string) string {
	var b bytes.Buffer
	if t := strings.TrimSpace(s); t == "" || json.Indent(&b, []byte(t), "", "  ") != nil {
		return s
	}
	return b.String()
}

// shorten writes the working directory as "." and the home as "~" in s. Only
// whole paths are rewritten: a match must start a path and end at a separator,
// quote, whitespace or the end of s, so "/home/me/repo2" is untouched by a cwd
// of "/home/me/repo". A root-only cwd or home ("/", `C:\`) is never rewritten.
func shorten(s, cwd, home string) string {
	s = replacePath(s, cwd, ".")
	return replacePath(s, home, "~")
}

// replacePath is s with each whole-path occurrence of dir written as short.
func replacePath(s, dir, short string) string {
	dir = strings.TrimRight(dir, `/\`)
	if dir == "" || (len(dir) == 2 && dir[1] == ':') {
		return s
	}
	var b strings.Builder
	for i := 0; ; {
		j := strings.Index(s[i:], dir)
		if j < 0 {
			b.WriteString(s[i:])
			return b.String()
		}
		start, end := i+j, i+j+len(dir)
		b.WriteString(s[i:start])
		if pathStart(s, start) && pathEnd(s, end) {
			b.WriteString(short)
		} else {
			b.WriteString(dir)
		}
		i = end
	}
}

// pathStart reports whether a path may begin at s[i]: it is not the middle of
// another path or word.
func pathStart(s string, i int) bool {
	if i == 0 {
		return true
	}
	c := s[i-1]
	return !(c == '/' || c == '\\' || c == '.' || c == '_' || c == '-' || c == '~' ||
		c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z')
}

// pathEnd reports whether a path may end just before s[i].
func pathEnd(s string, i int) bool {
	if i == len(s) {
		return true
	}
	switch s[i] {
	case '/', '\\', '"', '\'', '`', ' ', '\t', '\n', '\r':
		return true
	}
	return false
}

// headLines is s's first n lines and how many lines follow them.
func headLines(s string, n int) (string, int) {
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) <= n {
		return s, 0
	}
	return strings.Join(lines[:n], ""), len(lines) - n
}

// Def is the "tool" node definition: one card per call id, started by its
// tool/call (or by the tool/result of a call that never got one), moved by its
// approval and settled by its tool/result.
func Def() transcript.NodeDef {
	return transcript.NodeDef{
		Kind:      Kind,
		Version:   Version,
		Types:     Types,
		Preparing: preparing,
		Match: func(ev event.Event) (string, transcript.Role, bool, bool) {
			id, start, ok := Call(ev)
			if start {
				return id, transcript.Start, false, ok
			}
			return id, transcript.Update, false, ok
		},
		Fold: func(prev transcript.State, ev event.Event) transcript.State {
			var f Facts
			if prev != nil {
				if err := json.Unmarshal(prev, &f); err != nil {
					panic(fmt.Sprintf("toolcard: state: %v", err))
				}
			}
			f, err := Fold(f, ev)
			if err != nil {
				panic(err)
			}
			b, err := json.Marshal(f)
			if err != nil {
				panic(err)
			}
			return b
		},
		View: func(s transcript.State, env ui.Req) transcript.Node {
			h, err := HTML(env, facts(s))
			if err != nil {
				panic(err)
			}
			return transcript.Node{Shell: h}
		},
		Closed: func(s transcript.State, ref transcript.BodyRef, env ui.Req) (transcript.Node, bool) {
			h, closed, err := Closed(env, facts(s), ref)
			if err != nil {
				panic(err)
			}
			return transcript.Node{Shell: h}, closed
		},
		Body: func(s transcript.State, q transcript.BodyQuery, env ui.Req) (ui.SafeHTML, error) {
			return Body(env, facts(s), q)
		},
		// A result's images and attachment chips are drawn as the transcript's
		// gallery.
		Files: func(s transcript.State) []fileactions.File {
			if r := facts(s).Result; r != nil {
				return fileactions.Carried(r.Text, r.Images)
			}
			return nil
		},
	}
}

func facts(s transcript.State) Facts {
	var f Facts
	if err := json.Unmarshal(s, &f); err != nil {
		panic(fmt.Sprintf("toolcard: state: %v", err))
	}
	return f
}

// Name is the component's catalogue name.
const Name = "ui.toolcard"

// Component is ui.toolcard: it registers Def and TodoDef with the tree's
// transcript service (C79), so unloading it removes the kinds.
var Component = cordis.Define(Name, func(ctx *cordis.Context, _ struct{}) error {
	svc, err := transcript.Key.Get(ctx)
	if err != nil {
		return err
	}
	if err := svc.Register(ctx, Def()); err != nil {
		return err
	}
	return svc.Register(ctx, TodoDef())
}, cordis.WithInject(transcript.Key.Name()))

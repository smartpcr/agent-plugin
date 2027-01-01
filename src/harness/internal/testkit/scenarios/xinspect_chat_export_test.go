//go:build scenario

package scenarios

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// chatConversation is what DH-E-XINSPECT-4 needs of one conversation of the archive,
// read from the archive itself and not through the importer.
type chatConversation struct {
	ID, Title string
	Times     map[int64]bool // when the messages of the branch were written, in ms
	Question  string         // the letters its first question begins with
	Image     bool           // a question shows an image the archive holds
	Link      string         // a page a web search of a reply found
	// Shown and Other are letters of a reply the website shows and of one it
	// replaced by that, each absent from the other's side.
	Shown, Other string
	length       int
}

func chatHasImage(c chatConversation) bool { return c.Image }
func chatHasLink(c chatConversation) bool  { return c.Link != "" }

// chatHasBranch also asks for a first question to quote: a message is sent in it.
func chatHasBranch(c chatConversation) bool { return c.Other != "" && c.Question != "" }

// chatKind is the conversations of export kind holds of, the shortest first: a page
// shows a short one whole.
func chatKind(export map[string]chatConversation, kind func(chatConversation) bool) []chatConversation {
	var out []chatConversation
	for _, c := range export {
		if kind(c) {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b chatConversation) int {
		if a.length != b.length {
			return a.length - b.length
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

type chatMessage struct {
	ID        int64
	Parent    *int64 `json:"parent_id"`
	Role      string
	Status    string
	Inserted  time.Time `json:"inserted_at"`
	Fragments []struct {
		Type    string
		Status  string
		Content string
		Results []struct{ URL string }
		Files   []struct {
			IsImage bool    `json:"is_image"`
			Path    *string `json:"export_path"`
		}
	}
}

func (m chatMessage) text(kind string) string {
	var b strings.Builder
	for _, f := range m.Fragments {
		if f.Type == kind {
			b.WriteString(f.Content + "\n")
		}
	}
	return b.String()
}

// chatExport is the preflight of service:vendor-chat-export: file is a ZIP with the
// manifest and the index of an export, and its conversations hold one with an image,
// one with a web search and one with a regenerated reply. Its errors quote no text.
func chatExport(file string) (map[string]chatConversation, error) {
	z, err := zip.OpenReader(file)
	if err != nil {
		return nil, fmt.Errorf("the archive does not open as a ZIP: %w", err)
	}
	defer z.Close()
	entries := map[string]*zip.File{}
	for _, f := range z.File {
		entries[f.Name] = f
	}
	read := func(name string, into any) error {
		f := entries[name]
		if f == nil {
			return fmt.Errorf("the archive has no %s", name)
		}
		r, err := f.Open()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		defer r.Close()
		if err := json.NewDecoder(io.LimitReader(r, 256<<20)).Decode(into); err != nil {
			return fmt.Errorf("%s does not read as an export's file", name)
		}
		return nil
	}
	var manifest struct {
		Version json.Number `json:"export_format_version"`
	}
	if err := read("manifest.json", &manifest); err != nil {
		return nil, err
	}
	if manifest.Version != "3" {
		return nil, fmt.Errorf("the manifest has export format %q, want 3", manifest.Version)
	}
	var index []struct{ ID string }
	if err := read("chat_session_index.json", &index); err != nil {
		return nil, err
	}
	export := map[string]chatConversation{}
	for _, row := range index {
		var c struct {
			Title    *string
			Current  *int64 `json:"current_message_id"`
			Messages []chatMessage
		}
		// A conversation that does not read is the importer's to skip.
		if read("chat_sessions/"+row.ID+".json", &c) != nil {
			continue
		}
		got := chatRead(c.Messages, c.Current, func(name string) bool { return entries[name] != nil })
		if got.ID = row.ID; c.Title != nil {
			got.Title = *c.Title
		}
		export[row.ID] = got
	}
	for what, kind := range map[string]func(chatConversation) bool{"an image": chatHasImage, "a web search": chatHasLink, "a regenerated reply": chatHasBranch} {
		if len(chatKind(export, kind)) == 0 {
			err = errors.Join(err, fmt.Errorf("none of the archive's %d conversations has %s", len(export), what))
		}
	}
	return export, err
}

// chatRead reads the branch of msgs the website shows: the line of parents from the
// current message, or from the newest when current names none.
func chatRead(msgs []chatMessage, current *int64, holds func(string) bool) chatConversation {
	c := chatConversation{Times: map[int64]bool{}}
	byID := map[int64]chatMessage{}
	var leaf int64
	for _, m := range msgs {
		byID[m.ID] = m
		leaf = max(leaf, m.ID)
	}
	if current != nil {
		if _, ok := byID[*current]; ok {
			leaf = *current
		}
	}
	var branch []chatMessage
	for m, ok := byID[leaf]; ok && len(branch) < len(msgs); {
		branch = append(branch, m)
		if m.Parent == nil {
			break
		}
		m, ok = byID[*m.Parent]
	}
	slices.Reverse(branch)
	c.length = len(branch)
	page, filtered := "", false
	for _, m := range branch {
		c.Times[m.Inserted.UnixMilli()] = true
		page += chatLetters(m.text("REQUEST") + m.text("RESPONSE"))
		filtered = filtered || m.Status == "CONTENT_FILTER"
	}
	// The importer leaves out what the vendor withdrew, so such a conversation has
	// its dates checked and nothing else.
	if filtered {
		return c
	}
	for i, m := range branch {
		if m.Role == "USER" {
			if i == 0 {
				c.Question = chatRun(m.text("REQUEST"), "")
			}
			for _, f := range m.Fragments {
				for _, file := range f.Files {
					c.Image = c.Image || file.IsImage && file.Path != nil && holds(*file.Path)
				}
			}
			continue
		}
		if m.Status != "FINISHED" || m.Parent == nil {
			continue
		}
		for _, f := range m.Fragments {
			for _, r := range f.Results {
				if c.Link == "" && f.Type == "TOOL_SEARCH" && f.Status == "FINISHED" && strings.HasPrefix(r.URL, "https://") {
					c.Link = r.URL
				}
			}
		}
		for _, o := range msgs {
			if c.Other != "" || o.ID == m.ID || o.Role != m.Role || o.Parent == nil || *o.Parent != *m.Parent {
				continue
			}
			shown, other := chatRun(m.text("RESPONSE"), chatLetters(o.text("RESPONSE"))), chatRun(o.text("RESPONSE"), page)
			if shown != "" && other != "" {
				c.Shown, c.Other = shown, other
			}
		}
	}
	return c
}

// chatPlain matches a run of words that Markdown draws as they are written.
var chatPlain = regexp.MustCompile(`[\p{L} ,;!?]+`)

// chatRun is the letters of the longest plain run of text that not, itself letters,
// does not hold: at least 12 of them and at most 60, else none.
func chatRun(text, not string) string {
	best := ""
	for _, run := range chatPlain.FindAllString(text, -1) {
		r := []rune(chatLetters(run))
		if len(r) > 60 {
			r = r[:60]
		}
		if len(r) >= 12 && len(r) > len([]rune(best)) && (not == "" || !strings.Contains(not, string(r))) {
			best = string(r)
		}
	}
	return best
}

// chatLetters is s's letters and digits in lower case, so a page compares with the
// text it was drawn from.
func chatLetters(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return r
		}
		return -1
	}, strings.ToLower(s))
}

// chatHost is the web host of DH-E-XINSPECT-4 on the signed-in route. Its failures
// name what was awaited and quote neither the page nor the condition.
type chatHost struct {
	uisetHost
	c      *chromium
	origin string
}

func chatWeb(t *testing.T, s *scenario.S, c *chromium, model string) *chatHost {
	t.Helper()
	h := uisetWeb(t, s.Home, []string{"DSH_HOME=" + s.Home}, s.Bin, writeLayer(t, s19NoOpen), writeLayer(t,
		"- insert:\n    - id: claude\n      name: llm.claude-code\n- id: host.conversation\n  merge:\n    route: "+claudeCodeRoute.ID+"\n    models: ["+model+"]\n"))
	return &chatHost{uisetHost: h, c: c, origin: c.signIn(t, h.link)}
}

// workspace adds dir as a workspace, as the page does, and returns its id.
func (h *chatHost) workspace(t *testing.T, dir string) string {
	t.Helper()
	var made struct {
		Status int
		ID     string
	}
	h.c.eval(t, fmt.Sprintf(chromiumPostWorkspace, `'path=' + encodeURIComponent(`+jsString(dir)+`)`), &made)
	if made.Status < http.StatusOK || made.Status >= http.StatusMultipleChoices || made.ID == "" {
		t.Fatalf("adding the workspace answered %d with the id %q", made.Status, made.ID)
	}
	return made.ID
}

func (h *chatHost) holds(cond string) bool {
	ok, err := scenario.Eval[bool](h.c.tabs[len(h.c.tabs)-1], "!!("+cond+")")
	return err == nil && ok
}

func (h *chatHost) await(t *testing.T, what, cond string) {
	t.Helper()
	if !uisetPoll(t, time.Minute, func() bool { return h.holds(cond) }) {
		t.Fatalf("the page does not show %s within a minute", what)
	}
}

// chatModel chooses a model with the form body %[2]s on the path %[1]s, as the page's
// model picker does, and resolves to the status.
const chatModel = `fetch(%[1]s, { method: 'PUT', headers: { 'X-DSH-Token': ` + chromiumToken + `,
  'Content-Type': 'application/x-www-form-urlencoded', 'Accept': 'application/json' }, body: %[2]s }).then((r) => r.status)`

// ask chooses model for session sid, for an imported one names none, sends prompt
// from its page and returns the text of the answer and the version of the client
// that gave it.
func (h *chatHost) ask(t *testing.T, s *scenario.S, sid, model, prompt string) (answer, client string) {
	t.Helper()
	h.c.openSession(t, h.origin, sid)
	var status int
	h.c.eval(t, fmt.Sprintf(chatModel, jsString("/sessions/"+sid+"/model"), jsString(url.Values{"route": {claudeCodeRoute.ID}, "model": {model}}.Encode())), &status)
	if status != http.StatusOK {
		t.Fatalf("choosing the model answered %d", status)
	}
	last := int64(-1)
	for _, e := range storedHistory(t, s, s.Home, sid) {
		last = max(last, e.Seq)
	}
	h.c.openSession(t, h.origin, sid)
	b := h.c.active(t)
	tcWait(t, b, "the composer and the live stream", tcComposerReady)
	if !uisetEval[bool](t, b, fmt.Sprintf(attachFill, jsString(prompt))) {
		t.Fatal("the page has no composer")
	}
	h.await(t, "the prompt in the editor", fmt.Sprintf(attachDrawn, jsString(prompt[len(prompt)-20:])))
	if err := b.Click("#composer-send"); err != nil {
		t.Fatalf("sending the prompt: %v", err)
	}
	var evs []protocol.Event
	if !uisetPoll(t, attachTurn, func() bool {
		evs = slices.DeleteFunc(storedHistory(t, s, s.Home, sid), func(e protocol.Event) bool { return e.Seq <= last })
		// A reader of an open turn sees it repaired as interrupted.
		return len(ofType(evs, "turn/end")) > 0 && turnEnd(t, evs).Reason.Kind != "interrupted"
	}) {
		t.Fatalf("the turn did not end within %s; it has %d events", attachTurn, len(evs))
	}
	noteSignIn(t, evs)
	if end := turnEnd(t, evs); end.Reason.Kind != "completed" {
		t.Fatalf("the turn ended %s, want completed", end.Reason.Kind)
	}
	for _, e := range ofType(evs, "assistant/message") {
		m, err := store3Text(string(e.Data))
		if err != nil {
			t.Fatal("an answer of the turn does not read as a message")
		}
		answer += m.Text
		var by struct{ Client *wireInvocation }
		if json.Unmarshal(e.Data, &by) == nil && by.Client != nil {
			client = by.Client.Version
		}
	}
	if client == "" {
		t.Fatal("no answer of the turn names the client that gave it")
	}
	return answer, client
}

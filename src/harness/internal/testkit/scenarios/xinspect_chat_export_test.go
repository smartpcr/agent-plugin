//go:build scenario

package scenarios

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// chatConversation is what DH-E-XINSPECT-4 needs of one conversation of the archive,
// read from the archive itself and not through the importer. All but Times and Branch
// is of the rounds the importer keeps.
type chatConversation struct {
	ID, Title string
	Times     map[int64]bool // when the messages of the branch were written, in ms
	Branch    []int64        // the messages of the branch
	Image     bool           // a question names an image the archive holds
	Link      string         // a page a web search of a reply found
	// Shown is a reply the website shows in the place of another one, and ShownText
	// the first thing it says.
	Shown     int64
	ShownText string
	// Said is the first question, or the first reply when that has no text.
	Said    string
	ByModel bool
	length  int
}

func chatHasImage(c chatConversation) bool  { return c.Image }
func chatHasLink(c chatConversation) bool   { return c.Link != "" }
func chatHasBranch(c chatConversation) bool { return c.ShownText != "" }

// chatSkip is a conversation an import leaves out, by id and reason alone: the
// importer also gives its title, which no record may hold.
type chatSkip struct {
	Conversation string `json:"conversation"`
	Reason       string `json:"reason"`
}

// chatPlanned is a conversation an import would store, or already has.
type chatPlanned struct {
	Conversation, Status, Title string
	UpdatedAt                   time.Time
	Images                      int // how many images the importer admits
}

func (c chatPlanned) id(prefix, of string) string {
	sum := sha256.Sum256([]byte("deepseek-chat/" + c.Conversation + "@" + c.UpdatedAt.UTC().Format(time.RFC3339Nano) + of))
	return fmt.Sprintf("%s_%x", prefix, sum[:16])
}

// session is the id of the session that stores c: the importer derives it from the
// provenance it records, the conversation's id and when it last changed. So a list of
// sessions tells which conversations a home holds, where a title may name several.
func (c chatPlanned) session() string { return c.id("ses", "") }

// message is the id the importer gives the export's message n of c.
func (c chatPlanned) message(n int64) string { return c.id("msg", fmt.Sprintf("\x00%d", n)) }

// chatPlan is the plan of `dsh import chat --dry-run --json`.
type chatPlan struct {
	Conversations  []chatPlanned
	Skipped        []chatSkip
	OmittedByLimit int
}

// expected is E of P-284 (6), the conversations an import must store.
func (p chatPlan) expected() []chatPlanned {
	return slices.DeleteFunc(slices.Clone(p.Conversations), func(c chatPlanned) bool { return c.Status != "import" })
}

// chatStored is the record's entry of a conversation of E.
type chatStored struct {
	Conversation string    `json:"conversation"`
	UpdatedAt    time.Time `json:"updatedAt"`
	Session      string    `json:"session"`
}

// chatSessionsOf is the record's entries of e, and its sessions' ids, sorted.
func chatSessionsOf(e []chatPlanned) (entries []chatStored, ids []string) {
	for _, c := range e {
		entries = append(entries, chatStored{c.Conversation, c.UpdatedAt, c.session()})
		ids = append(ids, c.session())
	}
	slices.Sort(ids)
	return entries, ids
}

// chatChoice names three different conversations of a plan's E, one for each thing
// the scenario opens a session to see.
type chatChoice struct {
	Image       string `json:"image"`
	Search      string `json:"search"`
	Regenerated string `json:"regenerated"`
}

// chatChoose is the second half of the preflight of service:vendor-chat-export: the
// plan accounts for each of the listed conversations, export has each one of E, whose
// import the scenario could not check otherwise, and E holds three different ones, one with an image, one with a web search and one with a
// regenerated reply. One that has several of them stands for one only, so any choice
// that fits is looked for. An image the importer does not admit becomes a note, so the
// plan's count decides with the archive. Its error names the conversations export lacks,
// or what no conversation is left for.
func chatChoose(plan chatPlan, export map[string]chatConversation, listed int) (chatChoice, error) {
	e := plan.expected()
	if n := len(e) + len(plan.Skipped) + plan.OmittedByLimit; n != listed {
		return chatChoice{}, fmt.Errorf("the plan accounts for %d conversations, the index lists %d", n, listed)
	}
	stored := map[string]chatConversation{}
	var unread []string
	for _, p := range e {
		c, ok := export[p.Conversation]
		if !ok {
			unread = append(unread, p.Conversation)
			continue
		}
		c.Image = c.Image && p.Images > 0
		stored[c.ID] = c
	}
	if len(unread) > 0 {
		return chatChoice{}, fmt.Errorf("the preflight cannot read %d conversations the plan imports: %s", len(unread), strings.Join(unread, ", "))
	}
	whats := []string{"an image", "a web search", "a regenerated reply"}
	kinds := make([][]chatConversation, len(whats))
	for i, kind := range []func(chatConversation) bool{chatHasImage, chatHasLink, chatHasBranch} {
		// The other two take at most two of a kind, so its first three are enough.
		kinds[i] = chatKind(stored, kind)
		kinds[i] = kinds[i][:min(len(whats), len(kinds[i]))]
	}
	var best []string
	most := -1
	var choose func(i, n int, ids []string)
	choose = func(i, n int, ids []string) {
		if i == len(kinds) {
			if n > most {
				most, best = n, slices.Clone(ids)
			}
			return
		}
		for _, c := range kinds[i] {
			if !slices.Contains(ids, c.ID) {
				choose(i+1, n+1, append(slices.Clone(ids), c.ID))
			}
		}
		choose(i+1, n, append(slices.Clone(ids), ""))
	}
	choose(0, 0, nil)
	var err error
	for i, id := range best {
		if id == "" {
			err = errors.Join(err, fmt.Errorf("the %d conversations to import leave none with %s for a choice of three different ones", len(e), whats[i]))
		}
	}
	return chatChoice{Image: best[0], Search: best[1], Regenerated: best[2]}, err
}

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

// chatMessage is a message of the archive. Inserted and Raw stay as they are written
// until chatRead needs them: the importer reads neither of a message it does not convert.
type chatMessage struct {
	ID        int64
	Parent    *int64 `json:"parent_id"`
	Role      string
	Status    string
	Inserted  string            `json:"inserted_at"`
	Raw       []json.RawMessage `json:"fragments"`
	Fragments []chatFragment    `json:"-"` // those of Raw that decode knows
}

type chatFragment struct {
	Type    string
	Status  string
	Content string
	Results []struct{ URL string }
	Files   []struct {
		IsImage bool    `json:"is_image"`
		Path    *string `json:"export_path"`
	}
}

// decode fills m.Fragments with the fragments of the types used here. One of any other
// type may have any shape.
func (m *chatMessage) decode() error {
	for i, raw := range m.Raw {
		var kind struct{ Type string }
		if err := json.Unmarshal(raw, &kind); err != nil {
			return fmt.Errorf("message %d: fragment %d has no type", m.ID, i)
		}
		switch kind.Type {
		case "REQUEST", "RESPONSE", "TEMPLATE_RESPONSE", "TOOL_SEARCH", "FILE":
		default:
			continue
		}
		var f chatFragment
		if err := json.Unmarshal(raw, &f); err != nil {
			return fmt.Errorf("message %d: fragment %d does not read as a %s", m.ID, i, kind.Type)
		}
		m.Fragments = append(m.Fragments, f)
	}
	return nil
}

// kept reports a reply the importer stores and the page shows as text.
func (m chatMessage) kept() bool {
	return m.Status == "FINISHED" && strings.TrimSpace(m.text("RESPONSE")) != "" &&
		!slices.ContainsFunc(m.Fragments, func(f chatFragment) bool { return f.Type == "TEMPLATE_RESPONSE" })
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

// chatExport is the first half of the preflight of service:vendor-chat-export: file
// is a ZIP with the manifest and the index of an export, which lists at least one
// conversation. It returns those that read and how many different ones are listed.
// Its errors quote no text.
func chatExport(file string) (export map[string]chatConversation, listed int, err error) {
	z, err := zip.OpenReader(file)
	if err != nil {
		// A PathError would put the archive's path in the record.
		var at *fs.PathError
		if errors.As(err, &at) {
			err = at.Err
		}
		return nil, 0, fmt.Errorf("the archive does not open as a ZIP: %w", err)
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
		return nil, 0, err
	}
	if manifest.Version != "3" {
		return nil, 0, fmt.Errorf("the manifest has export format %q, want 3", manifest.Version)
	}
	var index []struct{ ID string }
	if err := read("chat_session_index.json", &index); err != nil {
		return nil, 0, err
	}
	if len(index) == 0 {
		return nil, 0, errors.New("the index lists no conversation")
	}
	export = map[string]chatConversation{}
	ids := map[string]bool{}
	for _, row := range index {
		ids[row.ID] = true
		var c struct {
			Title    *string
			Current  *int64 `json:"current_message_id"`
			Messages []chatMessage
		}
		// The importer skips a conversation that does not read. chatChoose refuses a
		// plan that imports one all the same.
		if read("chat_sessions/"+row.ID+".json", &c) != nil {
			continue
		}
		got, err := chatRead(c.Messages, c.Current, func(name string) bool { return entries[name] != nil })
		if err != nil {
			continue
		}
		if got.ID = row.ID; c.Title != nil {
			got.Title = *c.Title
		}
		export[row.ID] = got
	}
	return export, len(ids), nil
}

// chatRead reads the branch of msgs the website shows: the line of parents from the
// current message, or from the newest when current names none. It fails on a fragment of
// a round the importer keeps, and only there.
func chatRead(msgs []chatMessage, current *int64, holds func(string) bool) (chatConversation, error) {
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
	// A round is a question and the replies to it. The importer leaves out a round the
	// vendor withdrew any message of, and keeps the others.
	var rounds [][]chatMessage
	for _, m := range branch {
		// A withdrawn message may have no usable time; one the importer dates has.
		if at, err := time.Parse(time.RFC3339Nano, m.Inserted); err == nil {
			c.Times[at.UnixMilli()] = true
		}
		c.Branch = append(c.Branch, m.ID)
		if m.Role == "USER" {
			rounds = append(rounds, nil)
		}
		if n := len(rounds); n > 0 {
			rounds[n-1] = append(rounds[n-1], m)
		}
	}
	rounds = slices.DeleteFunc(rounds, func(r []chatMessage) bool {
		return slices.ContainsFunc(r, func(m chatMessage) bool { return m.Status == "CONTENT_FILTER" })
	})
	for i, r := range rounds {
		for j := range r {
			if err := r[j].decode(); err != nil {
				return chatConversation{}, err
			}
		}
		if text := r[0].text("REQUEST"); i == 0 && strings.TrimSpace(text) != "" {
			c.Said = text
		}
		for _, f := range r[0].Fragments {
			for _, file := range f.Files {
				c.Image = c.Image || file.IsImage && file.Path != nil && holds(*file.Path)
			}
		}
		for _, m := range r[1:] {
			if !m.kept() {
				continue
			}
			if c.Said == "" {
				c.Said, c.ByModel = m.text("RESPONSE"), true
			}
			for _, f := range m.Fragments {
				for _, r := range f.Results {
					if c.Link == "" && f.Type == "TOOL_SEARCH" && f.Status != "WIP" && chatLinks(r.URL) {
						c.Link = r.URL
					}
				}
			}
			if c.ShownText == "" && slices.ContainsFunc(msgs, func(o chatMessage) bool {
				return o.ID != m.ID && o.Role == m.Role && o.Parent != nil && *o.Parent == *m.Parent
			}) {
				c.Shown = m.ID
				for _, f := range m.Fragments {
					if c.ShownText == "" && f.Type == "RESPONSE" {
						c.ShownText = strings.TrimSpace(f.Content)
					}
				}
			}
		}
	}
	return c, nil
}

// chatLinks reports an address the importer makes a link of.
func chatLinks(address string) bool {
	u, err := url.Parse(address)
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

// chatLogged is a question or a reply of a stored session.
type chatLogged struct {
	ID, Text string
	Seq      int64
	Reply    bool
}

func chatLog(t *testing.T, evs []protocol.Event) (log []chatLogged) {
	t.Helper()
	for _, e := range evs {
		if e.Type != "user/message" && e.Type != "assistant/message" {
			continue
		}
		var of struct{ Message struct{ ID string } }
		m, err := store3Text(string(e.Data))
		if err = errors.Join(err, json.Unmarshal(e.Data, &of)); err != nil {
			t.Fatalf("the event at %d does not read as a message", e.Seq)
		}
		log = append(log, chatLogged{of.Message.ID, m.Text, e.Seq, e.Type == "assistant/message"})
	}
	return log
}

// shownAt is where log, that of the session of c as p plans it, has the reply the
// website shows in the place of another one: -1 for nowhere.
func (c chatConversation) shownAt(p chatPlanned, log []chatLogged) int64 {
	for _, m := range log {
		if m.Reply && m.ID == p.message(c.Shown) && strings.Contains(m.Text, c.ShownText) {
			return m.Seq
		}
	}
	return -1
}

// branchFaults is what makes log, and the page whose replies are at the seqs of page,
// another branch than the one the website shows. Messages are known by the ids of the
// export, so a reply counts however short it is and whatever the replaced one says.
func (c chatConversation) branchFaults(p chatPlanned, log []chatLogged, page []int64) (faults []string) {
	branch, at := map[string]bool{}, map[int64]bool{}
	for _, n := range c.Branch {
		branch[p.message(n)] = true
	}
	for _, m := range log {
		if !branch[m.ID] {
			faults = append(faults, fmt.Sprintf("the log holds message %s, which the website does not show", m.ID))
		} else if m.Reply {
			at[m.Seq] = true
		}
	}
	if seq := c.shownAt(p, log); seq < 0 {
		faults = append(faults, "the log lacks the regenerated reply the website shows")
	} else if !slices.Contains(page, seq) {
		faults = append(faults, "the page lacks the regenerated reply the website shows")
	}
	for _, seq := range page {
		if !at[seq] {
			faults = append(faults, fmt.Sprintf("the page shows a reply at %d, which the website does not show", seq))
		}
	}
	return faults
}

// chatLong is how many letters tell a text from any other one, so that an answer may
// have more around it; a shorter text has to be the whole answer.
const chatLong = 12

// chatAsked is the conversation of from whose history an answer shows best: the
// shortest one that says something long, else the one that says most. Each conversation
// with a regenerated reply says something, so a choice of chatChoose leaves one.
func chatAsked(from map[string]chatConversation) chatConversation {
	said := chatKind(from, func(c chatConversation) bool { return c.Said != "" })
	if len(said) == 0 {
		return chatConversation{}
	}
	letters := func(c chatConversation) int { return min(chatLong, len([]rune(chatLetters(c.Said)))) }
	return slices.MaxFunc(said, func(a, b chatConversation) int { return letters(a) - letters(b) })
}

// prompt asks for what only the history of c holds.
func (c chatConversation) prompt() string {
	what := "the first message I sent in this conversation"
	if c.ByModel {
		what = "the first answer you gave in this conversation, without its lists of searches and web pages"
	}
	return "Repeat " + what + ", word for word and in its own language, and write nothing else."
}

// repeated reports an answer to prompt that the history of c gave.
func (c chatConversation) repeated(answer string) bool {
	got, want := chatLetters(answer), []rune(chatLetters(c.Said))
	switch {
	case len(want) == 0:
		return strings.Join(strings.Fields(answer), " ") == strings.Join(strings.Fields(c.Said), " ")
	case len(want) < chatLong:
		return got == string(want)
	}
	return strings.Contains(got, string(want[:min(60, len(want))]))
}

// chatHidden matches what Markdown does not draw of a text, chatPlain a run of words it
// draws as they are written.
var (
	chatHidden = regexp.MustCompile("(?m)\\]\\([^)]*\\)|https?://\\S+|<[^>]*>|^\\s*(```|~~~).*$|^\\s*\\d+[.)]\\s")
	chatPlain  = regexp.MustCompile(`[\p{L}\p{N} ,;!?]+`)
)

// chatRun is the letters of the longest plain run of text, at most 60 of them.
func chatRun(text string) string {
	var best []rune
	for _, run := range chatPlain.FindAllString(chatHidden.ReplaceAllString(text, "\n"), -1) {
		if r := []rune(chatLetters(run)); len(r) > len(best) {
			best = r
		}
	}
	return string(best[:min(60, len(best))])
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

// chatTitleCut is the fewest bytes of a title the importer cut: it keeps at most 80, and
// gives up to 3 of them for a whole character and 1 for a space at the end.
const chatTitleCut = 80 - 3 - 1

// titled reports whether title, a stored or a planned one, is the one the website gives
// c. Only a title as long as a cut one may lack an end, so the first words of the first
// question, which a session without a title shows, do not pass for it.
func (c chatConversation) titled(title string) bool {
	// The importer drops what does not show and makes each run of spaces one.
	shown := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) || !unicode.IsGraphic(r) {
				return -1
			}
			return r
		}, s)
	}
	got, want := shown(title), shown(c.Title)
	return got == want || len(title) >= chatTitleCut && strings.HasPrefix(want, got)
}

// chatTitles is the stored title of each of the sessions ids in home, by session: that of
// its last title event, "" without one. `dsh session list` has no title, and the one of
// the SDK's session/list is a preview of the first question. No failure quotes a title.
func chatTitles(t *testing.T, s *scenario.S, home string, ids []string) map[string]string {
	t.Helper()
	c, stop := historyHost(t, s, home)
	titles := map[string]string{}
	for _, id := range ids {
		var page protocol.SessionHistoryResult
		if err := c.Call(s.Context(), "session/history", protocol.SessionHistoryParams{SessionID: id, Types: []string{"session/title"}}, &page); err != nil {
			t.Fatalf("the title of session %s: %v", id, err)
		}
		if page.More {
			t.Fatalf("session %s has more title events than a page holds", id)
		}
		var last struct{ Title string }
		if n := len(page.Events); n > 0 && json.Unmarshal(page.Events[n-1].Data, &last) != nil {
			t.Fatalf("the title event of session %s does not read", id)
		}
		titles[id] = last.Title
	}
	stop()
	return titles
}

// chatHost is the web host of DH-E-XINSPECT-4 on the signed-in route. Its failures
// name what was awaited and quote neither the page nor the condition.
type chatHost struct {
	uisetHost
	c      *chromium
	home   string
	origin string
}

// chatImportWithin bounds one import, its upload included.
const chatImportWithin = 20 * time.Minute

// chatWeb starts the host on home with the variables env and the import form turned
// on, as a user's layer does, and signs c in.
func chatWeb(t *testing.T, s *scenario.S, c *chromium, model, home string, env []string) *chatHost {
	t.Helper()
	bundle, err := os.ReadFile(filepath.FromSlash("../../boot/profile/bundles/x.chat-import.yml"))
	if err != nil {
		t.Fatal(err)
	}
	h := uisetWeb(t, home, append([]string{"DSH_HOME=" + home}, env...), s.Bin, writeLayer(t, string(bundle)), writeLayer(t, s19NoOpen+"- id: x.chat-import\n  disabled: false\n"), writeLayer(t,
		"- insert:\n    - id: claude\n      name: llm.claude-code\n- id: host.conversation\n  merge:\n    route: "+claudeCodeRoute.ID+"\n    models: ["+model+"]\n"))
	// The scenario's cleanups remove the home before the test's own stop the host.
	s.Cleanup(h.stop)
	return &chatHost{uisetHost: h, c: c, home: home, origin: c.signIn(t, h.link)}
}

// kill ends the host's whole tree with no grace, as a crash does: the signal to the
// terminal host alone would hang up the host's terminal, which it ends on in order.
func (h *chatHost) kill(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := h.h.Process.StopTree(ctx, 0); err != nil {
		t.Fatalf("killing the host: %v", err)
	}
}

// leave takes the tab off the host's page, which would go on asking a host that is gone.
func (h *chatHost) leave(t *testing.T) {
	t.Helper()
	if err := h.c.active(t).Navigate("about:blank"); err != nil {
		t.Fatalf("leaving the page: %v", err)
	}
}

// submit opens the import page, fills its form as the owner does and sends it.
func (h *chatHost) submit(t *testing.T, archive, workspace string) {
	t.Helper()
	b := h.c.active(t)
	if err := b.Navigate(h.origin + "/x/chat-import"); err != nil {
		t.Fatalf("opening the import page: %v", err)
	}
	h.await(t, "the import form", `document.readyState === 'complete' && window.htmx && document.querySelector('#chat-import-form') && document.querySelector('#chat-import-status').dataset.state === ''`)
	if err := b.ChooseFile("#chat-import-form input[name=file]", archive); err != nil {
		t.Fatal("the form does not take the archive")
	}
	h.await(t, "the chosen file and workspace", fmt.Sprintf(`(() => { const f = document.querySelector('#chat-import-form').elements;
  f.workspace.value = %[1]s; return f.workspace.value === %[1]s && f.file.files.length === 1; })()`, jsString(workspace)))
	if err := b.Click("#chat-import-form button[type=submit]"); err != nil {
		t.Fatalf("submitting the form: %v", err)
	}
}

// chatProgress is what the status page shows of an import once it has stored a
// conversation or ended. On a home that was empty Done counts stored conversations
// alone: one the importer skips gives its place to the next and is not counted.
type chatProgress struct {
	State, Alert string
	Done         int
}

// chatMoved reads the status page, more often than the page itself does, up to the
// first chatProgress.
const chatMoved = `(async () => { for (const end = Date.now() + %d; Date.now() < end; await new Promise((r) => setTimeout(r, 5))) {
  const page = await (await fetch('/x/chat-import', { headers: { 'Accept': 'text/html' } })).text();
  const s = new DOMParser().parseFromString(page, 'text/html').querySelector('#chat-import-status');
  const at = { State: s.dataset.state, Alert: s.querySelector('p[role=alert]')?.textContent.trim() || '', Done: s.querySelector('progress')?.value || 0 };
  if (at.Done > 0 || at.State === 'done' || at.State === 'failed') return at;
} throw new Error('the import neither ended nor progressed'); })()`

// partly reports whether the import has stored some of the n conversations of E and
// not all. An import that failed is an error and no try to repeat: only one that ended
// well, or is about to, was too quick for the kill.
func (p chatProgress) partly(n int) (bool, error) {
	if p.State == "failed" {
		return false, fmt.Errorf("the import failed before the kill: %s", p.Alert)
	}
	return p.State != "done" && p.Done > 0 && p.Done < n, nil
}

// moved waits for the import's first chatProgress.
func (h *chatHost) moved(t *testing.T) chatProgress {
	t.Helper()
	return uisetEval[chatProgress](t, h.c.active(t), fmt.Sprintf(chatMoved, chatImportWithin.Milliseconds()))
}

// chatReason finds the reason's code at the end of a skipped conversation's item.
var chatReason = regexp.MustCompile(`\(([a-z]+/[a-z-]+)\)$`)

// chatResult is what the page reports of a finished import.
type chatResult struct {
	State, Alert string
	Lines        []string // the sentences with its counts
	Sessions     []string
	Items        []string // the skipped conversations; private, for their titles
}

// result waits for the import's end and reads what the page reports.
func (h *chatHost) result(t *testing.T) chatResult {
	t.Helper()
	if !uisetPoll(t, chatImportWithin, func() bool {
		return h.holds(`['done', 'failed'].includes(document.querySelector('#chat-import-status')?.dataset.state)`)
	}) {
		t.Fatalf("the import did not end within %s", chatImportWithin)
	}
	var r chatResult
	h.c.eval(t, `(() => { const s = document.querySelector('#chat-import-status'), texts = (q) => [...s.querySelectorAll(q)].map((e) => e.textContent.trim());
  return { State: s.dataset.state, Alert: texts('p[role=alert]').join(' '), Lines: texts(':scope > p'), Sessions: texts('li a'),
    Items: [...s.querySelectorAll('li')].filter((e) => !e.querySelector('a')).map((e) => e.textContent.trim()) }; })()`, &r)
	return r
}

// check fails the test with each of r's faults.
func (r chatResult) check(t *testing.T, what string, plan chatPlan, want []string, already int) {
	t.Helper()
	for _, f := range r.faults(plan, want, already) {
		t.Errorf("%s: %s", what, f)
	}
	if t.Failed() {
		t.FailNow()
	}
}

// faults is how the page's report differs from what an import of plan owes: it stored
// exactly the sessions want, lists already others as imported before, and leaves out
// what the plan does. A conversation of the plan that it skipped is named by its id, as
// the one whose session is missing, and by the reasons the page gives beyond the
// plan's: the page names it by its title, which others may have and no record may hold.
func (r chatResult) faults(plan chatPlan, want []string, already int) []string {
	var out []string
	fault := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	if r.State != "done" || r.Alert != "" {
		fault("it ended %s: %s", r.State, r.Alert)
	}
	for _, c := range plan.expected() {
		if id := c.session(); slices.Contains(want, id) && !slices.Contains(r.Sessions, id) {
			fault("conversation %s, which the plan imports, was not stored", c.Conversation)
		}
	}
	for i, id := range r.Sessions {
		if !slices.Contains(want, id) || slices.Contains(r.Sessions[:i], id) {
			fault("session %s is listed twice or stores no conversation it had to import", id)
		}
	}
	reasons := map[string]int{} // how many more than the plan's the page gives
	for _, item := range r.Items {
		if at := chatReason.FindStringSubmatch(item); at != nil {
			reasons[at[1]]++
		} else {
			reasons["no reason given"]++
		}
	}
	for _, k := range plan.Skipped {
		reasons[k.Reason]--
	}
	for _, reason := range slices.Sorted(maps.Keys(reasons)) {
		if n := reasons[reason]; n != 0 {
			fault("it skipped %+d conversations against the plan for the reason %s", n, reason)
		}
	}
	count := func(label string) int {
		for _, l := range r.Lines {
			if n, ok := strings.CutPrefix(l, label+": "); ok {
				v, err := strconv.Atoi(n)
				if err != nil {
					fault("the page gives no number of %q", label)
				}
				return v
			}
		}
		return 0
	}
	got := [4]int{count("Conversations imported"), count("Conversations already imported before"), count("Conversations skipped"), count("Older conversations left out by the limit")}
	if owed := [4]int{len(want), already, len(plan.Skipped), plan.OmittedByLimit}; got != owed {
		fault("it reports %v imported, already imported, skipped and left out; want %v", got, owed)
	}
	return out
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

// awaitDrawn is await on the transcript, which loads the earlier part of a long session
// for as long as cond does not hold, each part once. Before htmx has the link, a click
// would leave the page.
func (h *chatHost) awaitDrawn(t *testing.T, what, cond string) {
	t.Helper()
	h.await(t, what, `((ok) => { const a = document.querySelector('#transcript-earlier-link');
  if (!ok && a?.['htmx-internal-data'] && window.chatEarlier !== a.href) { window.chatEarlier = a.href; a.click(); } return ok; })(`+cond+`)`)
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
	for _, e := range storedHistory(t, s, h.home, sid) {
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
	// A quick answer can end the turn while the browser is still on its way to the page
	// that Send leads to, and the caller's next navigation would meet that one.
	h.await(t, "the page that Send leads to", `!window.dshAttachFilled && `+tcComposerReady)
	var evs []protocol.Event
	if !uisetPoll(t, attachTurn, func() bool {
		evs = slices.DeleteFunc(storedHistory(t, s, h.home, sid), func(e protocol.Event) bool { return e.Seq <= last })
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

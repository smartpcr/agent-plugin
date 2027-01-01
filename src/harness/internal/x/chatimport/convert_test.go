package chatimport

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/blob"
)

// noImage is an export that holds no image.
func noImage(string) (blob.Ref, string, bool, error) { return blob.Ref{}, "", false, nil }

func convertText(text string) (*converted, error) {
	c, err := parseConversation([]byte(text))
	if err != nil {
		return nil, err
	}
	return convert("deepseek-chat/a@0", c, noImage, event.Default())
}

func reply(id, parent int, status, fragments string) string {
	return fmt.Sprintf(`{"id":%d,"parent_id":%d,"role":"ASSISTANT","status":%q,"inserted_at":"2025-01-01T00:00:00Z","fragments":[%s]}`, id, parent, status, fragments)
}

const answer = `{"type":"RESPONSE","content":"a"}`

// A turn whose last reply is left out ends with an error code, and the reply's
// words are nowhere in the session.
//
//dsh:test DH-T-XINSPECT-12
func TestLeftOutReplies(t *testing.T) {
	for _, tc := range []struct{ status, fragments, want string }{
		{"FINISHED", answer, `{"kind":"completed"}`},
		{"FINISHED", ``, "chatimport/reply-empty"},
		{"FINISHED", `{"type":"RESPONSE","content":""}`, "chatimport/reply-empty"},
		{"FINISHED", `{"type":"TEMPLATE_RESPONSE","content":"a"}`, "chatimport/reply-template"},
		{"FAILED", answer, "chatimport/reply-failed"},
		{"TIMEOUT", answer, "chatimport/reply-timeout"},
		{"INCOMPLETE", answer, "chatimport/reply-incomplete"},
		{"CONTEXT_LENGTH_EXCEEDED", answer, "chatimport/reply-context-length-exceeded"},
		{"WIP", answer, "chatimport/reply-unfinished"},
		{"A_NEW_ONE", answer, "chatimport/reply-unfinished"},
	} {
		c, err := convertText(chat("a", question, reply(2, 1, tc.status, tc.fragments)))
		if err != nil {
			t.Fatalf("%s: %v", tc.status, err)
		}
		end, replies := "", 0
		for _, r := range c.recs {
			switch r.Type {
			case event.TurnEndType.Name():
				end = r.Payload
			case event.AssistantMessage.Name():
				replies++
			}
		}
		if !strings.Contains(end, tc.want) || (replies == 1) != strings.Contains(tc.want, "completed") {
			t.Errorf("%s %s: %d replies and the end %s; want %s", tc.status, tc.fragments, replies, end, tc.want)
		}
	}
}

// Two replies to one question are two steps of its turn.
func TestTwoRepliesAreTwoSteps(t *testing.T) {
	c, err := convertText(chat("a", question, reply(2, 1, "FINISHED", answer), reply(3, 2, "FINISHED", answer)))
	if err != nil {
		t.Fatal(err)
	}
	steps := 0
	for _, r := range c.recs {
		if r.Type == event.StepEndType.Name() {
			steps++
		}
	}
	if steps != 2 {
		t.Errorf("%d steps", steps)
	}
}

//dsh:test DH-T-XINSPECT-12
func TestMalformedConversations(t *testing.T) {
	ask := func(old, new string) string {
		if !strings.Contains(question, old) {
			t.Fatalf("%s is not in the question", old)
		}
		return strings.Replace(question, old, new, 1)
	}
	for name, tc := range map[string]struct{ text, want string }{
		"no message":              {chat("a"), "no question"},
		"no question":             {chat("a", strings.Replace(reply(2, 1, "FINISHED", answer), `"parent_id":1`, `"parent_id":null`, 1)), "no question"},
		"a withdrawn question":    {chat("a", ask("FINISHED", "CONTENT_FILTER")), "no question"},
		"no id":                   {chat("a", ask(`"id":1,`, ``)), "has no id"},
		"an id used twice":        {chat("a", question, question), "two messages"},
		"a missing parent":        {chat("a", ask("null", "9")), "the parent 9"},
		"a cycle":                 {chat("a", ask("null", "2"), reply(2, 1, "FINISHED", answer)), "cycle"},
		"another role":            {chat("a", ask("USER", "TOOL")), "the role"},
		"no time":                 {chat("a", ask("2025-01-01T00:00:00Z", "today")), "inserted_at"},
		"a time before 1970":      {chat("a", ask("2025-", "1969-")), "before 1970"},
		"a time without a reply":  {chat("a", question, strings.Replace(reply(2, 1, "FINISHED", answer), "2025-", "", 1)), "inserted_at"},
		"a fragment of no type":   {chat("a", ask(`"type":"REQUEST",`, ``)), "has no type"},
		"a text without content":  {chat("a", ask(`,"content":"q"`, ``)), "has no content"},
		"a fragment of bad shape": {chat("a", question, reply(2, 1, "FINISHED", `{"type":"FILE","files":3}`)), "(FILE)"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := convertText(tc.text)
			if reasonOf(err) != ReasonMalformed || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("convert = %v; want a malformed conversation: %s", err, tc.want)
			}
		})
	}
}

// Searches and opened pages are text, never a tool call; a page is linked only
// when it is on the web, and its title cannot write Markdown.
//
//dsh:test DH-T-XINSPECT-12
func TestLinks(t *testing.T) {
	for _, tc := range []struct{ fragment, want string }{
		{`{"type":"TOOL_SEARCH","queries":["a","b*"],"results":[]}`, `Web search: a; b\*`},
		{`{"type":"TOOL_SEARCH","status":"FAILED","queries":["a"],"results":[]}`, `Web search (failed): a`},
		{`{"type":"TOOL_SEARCH","status":"WIP","queries":["a"],"results":[]}`, ``},
		{`{"type":"TOOL_OPEN","status":"FINISHED","url":null}`, ``},
		{`{"type":"TOOL_OPEN","status":"FAILED","url":"http://a.example/x"}`, "Opened page (failed):\n\n- [http://a.example/x](<http://a.example/x>)"},
		{`{"type":"READ_LINK","results":[{"url":"file:///etc/passwd","title":"a\nb](x)"},{"url":"https://a.example/<b>","title":"c"}]}`,
			"Opened page:\n\n- a b\\](x)\n- [c](<https://a.example/%3Cb%3E>)"},
	} {
		var f fragment
		if err := json.Unmarshal([]byte(tc.fragment), &f); err != nil {
			t.Fatal(err)
		}
		if got := links(f); got != tc.want {
			t.Errorf("links(%s) =\n%q; want\n%q", tc.fragment, got, tc.want)
		}
	}
}

// An image the export lacks or that is no image is a note with a plain name, and
// a question of nothing else still has words.
//
//dsh:test DH-T-XINSPECT-12
func TestFilesWithoutBytesAreNotes(t *testing.T) {
	src := exportOf("a", chat("a", strings.Replace(question, `{"type":"REQUEST","content":"q"}`,
		`{"type":"FILE","files":[{"file_name":"../a.png","file_size":3,"is_image":true,"export_path":"a.png"},`+
			`{"file_name":"b.png","is_image":true,"export_path":"none.png"}]}`, 1)), "b", chat("b", strings.Replace(question, `"content":"q"`, `"content":""`, 1)))
	src["a.png"] = src[manifestEntry]
	p := newPlace(t)
	if res, err := p.importer(Config{}).Run(t.Context(), src, p.options(), nil); err != nil || len(res.Sessions) != 2 {
		t.Fatalf("Run = %+v, %v", res, err)
	}
	got := p.sessions(t)
	for _, want := range []string{"[file: a.png, 3 bytes]", "[file: b.png, 0 bytes]", "[empty message]"} {
		if !strings.Contains(got, want) {
			t.Errorf("no session says %s:\n%s", want, got)
		}
	}
}

// FuzzConvert: any file either converts to a log the harness replays, whose times
// never decrease, or is refused as malformed.
func FuzzConvert(f *testing.F) {
	addConvertSeeds(f)
	f.Fuzz(func(t *testing.T, text string) {
		c, err := convertText(text)
		if err != nil {
			return
		}
		last := int64(0)
		for _, r := range c.recs {
			if r.Time < last {
				t.Fatalf("event %d is at %d, after one at %d", r.Seq, r.Time, last)
			}
			last = r.Time
		}
	})
}

// The committed fixture's conversations are seeds of FuzzConvert too, so they
// must stay convertible without their images.
func TestFixtureConverts(t *testing.T) {
	for _, id := range []string{"conv-turns", "conv-search", "conv-files"} {
		if _, err := convertText(string(must(os.ReadFile(fixture + "/" + conversationEntry(id))))); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
}

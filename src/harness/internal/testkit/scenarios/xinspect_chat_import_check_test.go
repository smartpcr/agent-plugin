//go:build scenario

package scenarios

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/scenario"
)

// chatFixture zips the importer's synthetic export with each entry of change in the
// place of its own; an empty one is left out.
func chatFixture(t *testing.T, file string, change map[string]string) {
	t.Helper()
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z := zip.NewWriter(f)
	src := os.DirFS(filepath.FromSlash("../../x/chatimport/testdata/export"))
	if err := fs.WalkDir(src, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(src, name)
		if text, ok := change[name]; ok {
			if b = []byte(text); text == "" {
				return nil
			}
		}
		w, werr := z.Create(name)
		if err == nil && werr == nil {
			_, err = w.Write(b)
		}
		if werr != nil {
			return werr
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
}

// DH-E-XINSPECT-4's preflight reads the conversations of an export, names what is
// wrong with a file that is none, and quotes none of its text.
func TestChatExportPreflight(t *testing.T) {
	const search = "chat_sessions/conv-search.json"
	file := filepath.Join(t.TempDir(), "export.zip")
	chatFixture(t, file, nil)
	export, listed, err := chatExport(file)
	if err != nil || len(export) != 3 || listed != 3 {
		t.Fatalf("the synthetic export reads as %d conversations of %d: %v", len(export), listed, err)
	}
	c := export["conv-search"]
	if c.Link != "https://tides.example/lisbon?d=1" || c.Shown != 3 || c.ShownText != "High tide is at 14:02." || chatLetters(c.Said) != "whenishightideinlisbon" || c.ByModel {
		t.Errorf("conv-search reads as %+v", c)
	}
	if !export["conv-files"].Image || export["conv-turns"].Image || chatLetters(export["conv-turns"].Said) != "firstquestion" {
		t.Errorf("conv-files reads as %+v, conv-turns as %+v", export["conv-files"], export["conv-turns"])
	}
	for name, tc := range map[string]struct {
		change map[string]string
		want   string
	}{
		"no manifest":         {map[string]string{"manifest.json": ""}, "no manifest.json"},
		"another format":      {map[string]string{"manifest.json": `{"export_format_version": 4}`}, `format "4"`},
		"no index":            {map[string]string{"chat_session_index.json": ""}, "no chat_session_index.json"},
		"an unreadable index": {map[string]string{"chat_session_index.json": `"private words"`}, "does not read"},
		"an empty index":      {map[string]string{"chat_session_index.json": `[]`}, "lists no conversation"},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "export.zip")
			chatFixture(t, file, tc.change)
			if _, _, err := chatExport(file); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "private words") {
				t.Errorf("the preflight says %v, want %q", err, tc.want)
			}
		})
	}
	// What does not read, or names an image the archive lacks, has no such feature.
	chatFixture(t, file, map[string]string{search: "private words", "chat_sessions/conv-files_files/f1_dot.png": ""})
	if export, listed, err := chatExport(file); err != nil || len(export) != 2 || listed != 3 || export["conv-files"].Image {
		t.Errorf("an export with a broken conversation reads as %d of %d, %v", len(export), listed, err)
	}
	if err := os.WriteFile(file, []byte("not an archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := chatExport(file); err == nil || !strings.Contains(err.Error(), "does not open as a ZIP") {
		t.Errorf("a file that is no ZIP: %v", err)
	}
	if _, _, err := chatExport(file + "-gone"); err == nil || strings.Contains(err.Error(), "-gone") {
		t.Errorf("a missing file: %v, want an error without its path", err)
	}
}

// The preflight reads each conversation the importer would store: what neither of them
// needs, a fragment of an unknown type or a message no import converts, may have any shape.
func TestChatExportReadsWhatTheImporterStores(t *testing.T) {
	const tip, replaced, withdrawn = `{"type":"TIP"}`, `"inserted_at":"2025-03-01T09:00:05Z","fragments":[]`, `"inserted_at":"2025-03-01T09:01:00Z","fragments":[]`
	const good = `{"id":"conv-search","title":"Tides","current_message_id":5,"messages":[
		{"id":1,"parent_id":null,"role":"USER","status":"FINISHED","inserted_at":"2025-03-01T09:00:00Z","fragments":[{"type":"REQUEST","content":"When?"}]},
		{"id":2,"parent_id":1,"role":"ASSISTANT","status":"FINISHED",` + replaced + `},
		{"id":3,"parent_id":1,"role":"ASSISTANT","status":"FINISHED","inserted_at":"2025-03-01T09:00:20Z","fragments":[` + tip + `,{"type":"RESPONSE","content":"At noon."}]},
		{"id":4,"parent_id":3,"role":"USER","status":"FINISHED",` + withdrawn + `},
		{"id":5,"parent_id":4,"role":"ASSISTANT","status":"CONTENT_FILTER","inserted_at":"2025-03-01T09:01:05Z","fragments":[]}]}`
	const odd = `"inserted_at":"soon","fragments":[{"type":"RESPONSE","content":{"text":"private words"}}]`
	for name, tc := range map[string]struct {
		from, to string
		stored   bool // whether the importer stores it
	}{
		"an unknown fragment of another shape": {tip, `{"type":"CANVAS","content":{"text":["a"]},"status":4,"results":"none","files":{}}`, true},
		"a reply the website does not show":    {replaced, odd, true},
		"a question the vendor withdrew":       {withdrawn, odd, true},
		"a shown reply of another shape":       {tip, `{"type":"RESPONSE","content":{"text":"private words"}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "export.zip")
			chatFixture(t, file, map[string]string{"chat_sessions/conv-search.json": strings.Replace(good, tc.from, tc.to, 1)})
			export, _, err := chatExport(file)
			c, read := export["conv-search"]
			if err != nil || read != tc.stored {
				t.Fatalf("the preflight reads it: %v, %v; want %v, as the importer", read, err, tc.stored)
			}
			if first := time.Date(2025, 3, 1, 9, 0, 0, 0, time.UTC); read && (!c.Times[first.UnixMilli()] || c.Shown != 3 || c.ShownText != "At noon.") {
				t.Errorf("it reads as %+v", c)
			}
		})
	}
}

// The preflight chooses three different conversations of the plan's E, one for each
// feature, or refuses and names the choice that is missing.
func TestChatExportChoice(t *testing.T) {
	export := func(of map[string]string) map[string]chatConversation {
		out := map[string]chatConversation{}
		for id, has := range of {
			c := chatConversation{ID: id, Image: strings.Contains(has, "i")}
			if strings.Contains(has, "s") {
				c.Link = "https://tides.example/"
			}
			if strings.Contains(has, "r") {
				c.Shown, c.ShownText = 3, "shown"
			}
			out[id] = c
		}
		return out
	}
	for name, tc := range map[string]struct {
		has     map[string]string // the features of each conversation: i, s and r
		skipped string
		noted   string // whose image the plan makes a note
		unread  string // one of E the preflight did not read
		listed  int
		want    chatChoice
		refused string
	}{
		"one feature each":                  {has: map[string]string{"a": "i", "b": "s", "c": "r"}, listed: 3, want: chatChoice{"a", "b", "c"}},
		"one with two features":             {has: map[string]string{"a": "is", "b": "i", "c": "r"}, listed: 3, want: chatChoice{"b", "a", "c"}},
		"two with all three":                {has: map[string]string{"a": "is", "b": "sr"}, listed: 2, refused: "a regenerated reply"},
		"only a skipped one has a search":   {has: map[string]string{"a": "i", "b": "s", "c": "r"}, skipped: "b", listed: 3, refused: "a web search"},
		"an invalid image and a valid one":  {has: map[string]string{"a": "i", "b": "i", "c": "s", "d": "r"}, noted: "a", listed: 4, want: chatChoice{"b", "c", "d"}},
		"only an invalid image":             {has: map[string]string{"a": "i", "b": "s", "c": "r"}, noted: "a", listed: 3, refused: "an image"},
		"one the plan does not account for": {has: map[string]string{"a": "i", "b": "s", "c": "r"}, listed: 4, refused: "the index lists 4"},
		"one the preflight did not read":    {has: map[string]string{"a": "i", "b": "s", "c": "r", "conv-odd": ""}, unread: "conv-odd", listed: 4, refused: "conv-odd"},
	} {
		t.Run(name, func(t *testing.T) {
			var plan chatPlan
			for _, id := range slices.Sorted(maps.Keys(tc.has)) {
				if id == tc.skipped {
					plan.Skipped = append(plan.Skipped, chatSkip{id, "chatimport/malformed"})
					continue
				}
				p := chatPlanned{Conversation: id, Status: "import"}
				if strings.Contains(tc.has[id], "i") && id != tc.noted {
					p.Images = 1
				}
				plan.Conversations = append(plan.Conversations, p)
			}
			read := export(tc.has)
			delete(read, tc.unread)
			got, err := chatChoose(plan, read, tc.listed)
			if tc.refused == "" && (err != nil || got != tc.want) {
				t.Errorf("the choice is %+v, %v; want %+v", got, err, tc.want)
			}
			if tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)) {
				t.Errorf("the choice is %+v, %v; want a refusal naming %q", got, err, tc.refused)
			}
		})
	}
}

// chatMade is the branch of a conversation with the messages of JSON, its current one 9.
func chatMade(t *testing.T, messages string) chatConversation {
	t.Helper()
	var msgs []chatMessage
	if err := json.Unmarshal([]byte(messages), &msgs); err != nil {
		t.Fatal(err)
	}
	current := int64(9)
	c, err := chatRead(msgs, &current, func(name string) bool { return name == "held.png" })
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The vendor withdraws a round, not a conversation: what the other rounds have counts,
// and what the withdrawn one has does not.
func TestChatRoundsAreReadOneByOne(t *testing.T) {
	const round = `{"id":%d,"parent_id":%s,"role":"USER","status":"FINISHED","fragments":[{"type":"REQUEST","content":"Ask %[1]d"},{"type":"FILE","files":[{"is_image":true,"export_path":"%[3]s"}]}]},
		{"id":%[4]d,"parent_id":%[1]d,"role":"ASSISTANT","status":"FINISHED","fragments":[{"type":"RESPONSE","content":"Old"}]},
		{"id":%[5]d,"parent_id":%[1]d,"role":"ASSISTANT","status":"%[6]s","fragments":[{"type":"TOOL_SEARCH","status":"FINISHED","results":[{"url":"%[7]s"}]},{"type":"RESPONSE","content":"New %[1]d"}]}`
	const rich, bare = "https://tides.example/", "javascript:alert(1)"
	join := func(first, second string) chatConversation { return chatMade(t, "["+first+","+second+"]") }
	kept := join(fmt.Sprintf(round, 1, "null", "", 2, 3, "CONTENT_FILTER", bare), fmt.Sprintf(round, 4, "3", "held.png", 5, 9, "FINISHED", rich))
	if !chatHasImage(kept) || kept.Link != rich || kept.Shown != 9 || strings.TrimSpace(kept.Said) != "Ask 4" {
		t.Errorf("the round after a withdrawn one reads as %+v", kept)
	}
	kept = join(fmt.Sprintf(round, 1, "null", "held.png", 2, 3, "FINISHED", rich), fmt.Sprintf(round, 4, "3", "", 5, 9, "CONTENT_FILTER", bare))
	if !chatHasImage(kept) || kept.Link != rich || kept.Shown != 3 || strings.TrimSpace(kept.Said) != "Ask 1" {
		t.Errorf("the round before a withdrawn one reads as %+v", kept)
	}
	gone := join(fmt.Sprintf(round, 1, "null", "", 2, 3, "INCOMPLETE", rich), fmt.Sprintf(round, 4, "3", "held.png", 5, 9, "CONTENT_FILTER", rich))
	if chatHasImage(gone) || chatHasLink(gone) || chatHasBranch(gone) {
		t.Errorf("what no import keeps reads as %+v", gone)
	}
}

// A regenerated reply is known by its message, however short it is and even when it says
// what the replaced one said, and an answer shows the history whatever that begins with.
func TestChatShortTextsAreEnough(t *testing.T) {
	const short = `[{"id":1,"parent_id":null,"role":"USER","status":"FINISHED","fragments":[{"type":"REQUEST","content":"%s"}]},
		{"id":2,"parent_id":1,"role":"ASSISTANT","status":"FINISHED","fragments":[{"type":"RESPONSE","content":"41"}]},
		{"id":9,"parent_id":1,"role":"ASSISTANT","status":"FINISHED","fragments":[{"type":"RESPONSE","content":"%s"}]}]`
	p := chatPlanned{Conversation: "conv-search", UpdatedAt: time.Date(2025, 3, 3, 9, 0, 0, 0, time.UTC)}
	if got := p.message(3); got != "msg_008e242a2d6be390c9d306eafb0eb29d" {
		t.Fatalf("message 3 of conv-search is %s, not the importer's", got)
	}
	question := chatLogged{ID: p.message(1), Text: "6*7?", Seq: 2}
	for _, text := range []string{"42", "41", "👍"} {
		c := chatMade(t, fmt.Sprintf(short, "6*7?", text))
		if !chatHasBranch(c) {
			t.Fatalf("a regenerated reply of %q is none", text)
		}
		shown, replaced := chatLogged{p.message(9), text, 4, true}, chatLogged{p.message(2), "41", 4, true}
		for name, tc := range map[string]struct {
			log   []chatLogged
			page  []int64
			fault string
		}{
			"the website's branch": {[]chatLogged{question, shown}, []int64{4}, ""},
			"the replaced reply":   {[]chatLogged{question, replaced}, []int64{4}, "the log lacks"},
			"both replies":         {[]chatLogged{question, replaced, {shown.ID, text, 7, true}}, []int64{4, 7}, "the page shows a reply at 4"},
			"not on the page":      {[]chatLogged{question, shown}, nil, "the page lacks"},
			"another text":         {[]chatLogged{question, {shown.ID, "0", 4, true}}, []int64{4}, "the log lacks"},
		} {
			got := strings.Join(c.branchFaults(p, tc.log, tc.page), "; ")
			if (got == "") != (tc.fault == "") || !strings.Contains(got, tc.fault) {
				t.Errorf("%q, %s: the faults are %q, want %q", text, name, got, tc.fault)
			}
		}
	}

	for name, tc := range map[string]struct {
		question, reply string
		byModel         bool
		yes, no         string
	}{
		"a short question":     {"Hi!", "Hello", false, "hi", "This is the first message."},
		"digits alone":         {"42?", "Yes", false, "42", "The answer is 42"},
		"no letter":            {"👍", "Yes", false, " 👍 ", "I see no earlier message."},
		"no text":              {" ", "A red dot on white paper", true, "You got: a red dot on white paper.", "I gave none."},
		"a long question":      {"When is high tide in Lisbon?", "Noon", false, "> When is **high tide** in Lisbon?", "When is it?"},
		"the length of a long": {"abcdefghijkl", "Noon", false, "It was abcdefghijkl", "abcdefghijk"},
	} {
		c := chatMade(t, fmt.Sprintf(short, tc.question, tc.reply))
		if c.ByModel != tc.byModel || !c.repeated(tc.yes) || c.repeated(tc.no) {
			t.Errorf("%s: read as %+v; %q shows the history: %v, %q: %v", name, c, tc.yes, c.repeated(tc.yes), tc.no, c.repeated(tc.no))
		}
	}
	if c := chatAsked(map[string]chatConversation{"a": {ID: "a", Said: "Hi", length: 1}, "b": {ID: "b", Said: "Hello", length: 2}}); c.ID != "b" {
		t.Errorf("among short ones %q is asked, want the one that says most", c.ID)
	}
	if c := chatAsked(map[string]chatConversation{"a": {ID: "a", Said: "Hi", length: 1}, "b": {ID: "b", Said: strings.Repeat("long ", 9), length: 9}, "c": {ID: "c", Said: "long enough to tell", length: 4}}); c.ID != "c" {
		t.Errorf("among long ones %q is asked, want the shortest conversation", c.ID)
	}
}

// A session has the website's title whole, or cut where the importer cuts a long one. One
// that is missing, of another conversation or only the first words of it is a fault.
func TestChatTitleIsTheWebsites(t *testing.T) {
	long := strings.Repeat("tide ", 30)
	for name, tc := range map[string]struct {
		website, stored string
		same            bool
	}{
		"the same":                   {"Tides in Lisbon", "Tides in Lisbon", true},
		"other spaces":               {" Tides\n in\u200e  Lisbon ", "Tides in Lisbon", true},
		"none on the website":        {"", "", true},
		"cut at the limit":           {long, long[:79], true},
		"cut before a character":     {strings.Repeat("潮", 40), strings.Repeat("潮", 26), true},
		"missing":                    {"Tides in Lisbon", "", false},
		"missing, without a letter":  {"👍", "", false},
		"only its first words":       {"When is high tide in Lisbon?", "When is high tide in", false},
		"cut long before the limit":  {long, long[:60], false},
		"another one":                {"Tides in Lisbon", "Four questions", false},
		"another one of that length": {long, strings.Repeat("wave ", 16), false},
		"one the website lacks":      {"", "Tides in Lisbon", false},
	} {
		if got := (chatConversation{Title: tc.website}).titled(tc.stored); got != tc.same {
			t.Errorf("%s: the title counts as the website's: %v, want %v", name, got, tc.same)
		}
	}
}

// Step (6) kills the host while some of E is stored and not all, however many others the
// plan skips: a skipped conversation is none of the progress. Only an import that ended
// well makes a try that does not count; one that failed ends the row with its reason.
func TestChatKillTrigger(t *testing.T) {
	plan := chatPlan{}
	for i := range 4 {
		plan.Conversations = append(plan.Conversations, chatPlanned{Conversation: fmt.Sprint("stored-", i), Status: "import"})
	}
	for i := range 9 {
		plan.Skipped = append(plan.Skipped, chatSkip{fmt.Sprint("skipped-", i), "chatimport/malformed"})
	}
	for name, tc := range map[string]struct {
		at     chatProgress
		partly bool
		failed string
	}{
		"before the first":      {at: chatProgress{State: "importing"}},
		"the first of four":     {at: chatProgress{State: "importing", Done: 1}, partly: true},
		"the last but one":      {at: chatProgress{State: "importing", Done: 3}, partly: true},
		"all, not yet ended":    {at: chatProgress{State: "importing", Done: 4}},
		"ended":                 {at: chatProgress{State: "done"}},
		"failed":                {at: chatProgress{State: "failed", Alert: "The disk is full (store/full)"}, failed: "The disk is full (store/full)"},
		"failed with some kept": {at: chatProgress{State: "failed", Alert: "It stopped (x/y)", Done: 2}, failed: "It stopped (x/y)"},
	} {
		t.Run(name, func(t *testing.T) {
			partly, err := tc.at.partly(len(plan.expected()))
			if partly != tc.partly || (err == nil) != (tc.failed == "") || err != nil && !strings.Contains(err.Error(), tc.failed) {
				t.Errorf("partly = %v, %v; want %v, an error with %q", partly, err, tc.partly, tc.failed)
			}
		})
	}
}

// The sessions an import must store are known by the importer's own ids, here those of
// its golden for the synthetic export, so neither the page's order nor a title that two
// conversations share matters, and one stored in the place of another is found.
func TestChatSessionsAreKnownByConversation(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	plan := chatPlan{Conversations: []chatPlanned{
		{Conversation: "conv-search", Status: "import", Title: "Same", UpdatedAt: at("2025-03-03T09:00:00Z")},
		{Conversation: "conv-turns", Status: "import", Title: "Same", UpdatedAt: at("2025-03-02T04:00:00.25+01:00")},
		{Conversation: "conv-files", Status: "import", Title: "Other", UpdatedAt: at("2025-03-01T08:30:00Z")},
	}, Skipped: []chatSkip{{"conv-broken", "chatimport/malformed"}}}
	const search, turns, files = "ses_98cc2339fdd17796e2f9463cfaaf022d", "ses_f4db78729668f8b35e84a9cc9b96f5bb", "ses_f7978f81e61d0bdbbd8b9e63fe1c4352"
	_, want := chatSessionsOf(plan.expected())
	if !slices.Equal(want, []string{search, turns, files}) {
		t.Fatalf("the sessions of E are %v, not the importer's", want)
	}
	const broken = "Same: It does not read (chatimport/malformed)" // titled as two of E are
	page := func(items []string, sessions ...string) chatResult {
		return chatResult{State: "done", Sessions: sessions, Items: items, Lines: []string{
			fmt.Sprint("Conversations imported: ", len(sessions)), fmt.Sprint("Conversations skipped: ", len(items))}}
	}
	failed := page([]string{broken}, turns)
	failed.State, failed.Alert = "failed", "The disk is full (store/full)"
	for name, tc := range map[string]struct {
		page  chatResult
		fault string
	}{
		"in another order":              {page([]string{broken}, files, turns, search), ""},
		"one in the place of another":   {page([]string{broken}, files, turns, "ses_0"), "conversation conv-search, which the plan imports, was not stored"},
		"one listed twice":              {page([]string{broken}, files, turns, turns), "conversation conv-search, which the plan imports, was not stored"},
		"one of E skipped":              {page([]string{broken, "Same: It is too large (chatimport/too-large)"}, files, turns), "+1 conversations against the plan for the reason chatimport/too-large"},
		"another reason for the broken": {page([]string{"Same: No (chatimport/other)"}, files, turns, search), "-1 conversations against the plan for the reason chatimport/malformed"},
		"an item without a reason":      {page([]string{"Same"}, files, turns, search), "for the reason no reason given"},
		"a failed import":               {failed, "it ended failed: The disk is full (store/full)"},
	} {
		t.Run(name, func(t *testing.T) {
			got := strings.Join(tc.page.faults(plan, want, 0), "; ")
			if (got == "") != (tc.fault == "") || !strings.Contains(got, tc.fault) || strings.Contains(got, "Same") {
				t.Errorf("the faults are %q, want %q and no title", got, tc.fault)
			}
		})
	}
}

// The list of an import home spans all its steps: a file written between two calls is
// in it, and so is one that an earlier call found and that is gone since.
func TestChatWatchLeavesNoGap(t *testing.T) {
	home := t.TempDir()
	s := &scenario.S{Home: t.TempDir(), Workspace: t.TempDir()}
	put := func(dir, name string) string {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(file)
	}
	put(home, "before")
	_, written := chatWatch(t, s, home)
	gone := put(home, "while-the-host-runs")
	written()
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	want := []string{gone, put(s.Workspace, "turn"), put(s.Home, "shutdown"), put(home, "second-import")}
	slices.Sort(want)
	if got := written(); !slices.Equal(got, want) {
		t.Errorf("written is %q, want %q", got, want)
	}
}

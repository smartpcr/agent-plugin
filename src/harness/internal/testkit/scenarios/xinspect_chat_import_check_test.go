//go:build scenario

package scenarios

import (
	"archive/zip"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
	if c.Link != "https://tides.example/lisbon?d=1" || c.Other != "anearlieranswerthepersonregenerated" || c.Question != "whenishightideinlisbon" || c.Shown == "" {
		t.Errorf("conv-search reads as %+v", c)
	}
	if !export["conv-files"].Image || export["conv-turns"].Image || export["conv-turns"].Question != "" {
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
				c.Shown, c.Other = "shown", "other"
			}
			out[id] = c
		}
		return out
	}
	for name, tc := range map[string]struct {
		has     map[string]string // the features of each conversation: i, s and r
		skipped string
		listed  int
		want    chatChoice
		refused string
	}{
		"one feature each":                  {has: map[string]string{"a": "i", "b": "s", "c": "r"}, listed: 3, want: chatChoice{"a", "b", "c"}},
		"one with two features":             {has: map[string]string{"a": "is", "b": "i", "c": "r"}, listed: 3, want: chatChoice{"b", "a", "c"}},
		"two with all three":                {has: map[string]string{"a": "is", "b": "sr"}, listed: 2, refused: "a regenerated reply"},
		"only a skipped one has a search":   {has: map[string]string{"a": "i", "b": "s", "c": "r"}, skipped: "b", listed: 3, refused: "a web search"},
		"one the plan does not account for": {has: map[string]string{"a": "i", "b": "s", "c": "r"}, listed: 4, refused: "the index lists 4"},
	} {
		t.Run(name, func(t *testing.T) {
			var plan chatPlan
			for _, id := range slices.Sorted(maps.Keys(tc.has)) {
				if id == tc.skipped {
					plan.Skipped = append(plan.Skipped, chatSkip{id, "chatimport/malformed"})
					continue
				}
				plan.Conversations = append(plan.Conversations, chatPlanned{Conversation: id, Status: "import"})
			}
			got, err := chatChoose(plan, export(tc.has), tc.listed)
			if tc.refused == "" && (err != nil || got != tc.want) {
				t.Errorf("the choice is %+v, %v; want %+v", got, err, tc.want)
			}
			if tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)) {
				t.Errorf("the choice is %+v, %v; want a refusal naming %q", got, err, tc.refused)
			}
		})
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

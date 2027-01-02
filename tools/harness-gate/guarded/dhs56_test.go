package guarded

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// Batch 56.10 runs the plan's ID on WSL alone, on the signed-in route, and starts
// nothing while nobody names an export.
func TestBatchOfDHS56(t *testing.T) {
	b := Batches["56.10"]
	if want := closure.M5GuardedBatches["56.10"]; !slices.Equal(b.IDs, want.Scenarios) || b.Step != want.Step {
		t.Errorf("56.10 runs %v at step %s, the closure gate asks for %v at %s", b.IDs, b.Step, want.Scenarios, want.Step)
	}
	if !b.RunsOn(WSL) || b.RunsOn(Windows) || !b.SecretScan {
		t.Errorf("56.10 lanes %v, secret scan %v; want WSL with the scan", b.Lanes, b.SecretScan)
	}
	if got := b.AccountClass("DH-E-XINSPECT-4"); got != "signed-in-route" {
		t.Errorf("DH-E-XINSPECT-4 runs on %q", got)
	}
	for value, dropped := range map[string]bool{"": true, "  ": true, "/data/export.zip": false} {
		missing := b.Missing(b.IDs, func(n string) (string, bool) { return value, n == VendorChatExportInput })
		if got := slices.Equal(missing["DH-E-XINSPECT-4"], []string{"vendor-chat-export"}); got != dropped {
			t.Errorf("input %q: missing %v, want dropped=%v", value, missing, dropped)
		}
	}
}

// The gate reads the batch record: testdata/DH-S-56-guarded-wsl.golden has the shape
// a passing run writes, and each departure from it is named.
func TestImportRecordOfDHS56(t *testing.T) {
	const id, test = "DH-E-XINSPECT-4", "TestVendorChatExportIsImportedTwice"
	golden, err := os.ReadFile(filepath.Join("testdata", "DH-S-56-guarded-wsl.golden"))
	if err != nil {
		t.Fatal(err)
	}
	// The entries of the golden's tries, as whole lines.
	var steps1End, try2 string
	for l := range strings.Lines(strings.ReplaceAll(string(golden), "\r\n", "\n")) {
		if strings.Contains(l, `"serves":"try 2"`) {
			try2 = l
		}
	}
	steps1End = "\n    x_test.go:8:"
	endedTry := func(n int) string {
		for l := range strings.Lines(strings.ReplaceAll(string(golden), "\r\n", "\n")) {
			if strings.Contains(l, `"serves":"try 1"`) {
				if n == 1 {
					return l
				}
				l = strings.Replace(l, `"try 1"`, fmt.Sprintf(`"try %d"`, n), 1)
				return strings.ReplaceAll(l, "/s/two/", fmt.Sprintf("/s/two-%d/", n))
			}
		}
		t.Fatal("the golden has no try 1")
		return ""
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"as written", "", "", ""},
		// The home rules of P-284 (6).
		{"a path outside every home", "/s/one/home/blobs/ab", "/s/one/home2/ab", `steps 1-5: "/s/one/home2/ab" is in no listed home`},
		{"a path that climbs out", "/s/one/home/blobs/ab", "/s/one/home/../staged/ab", "is in no listed home"},
		{"a path in another try's home", `"written":["/s/two/home/sessions.db"]`, `"written":["/s/three/home/sessions.db"]`, `try 1: "/s/three/home/sessions.db" is in the home of try 2`},
		{"no removal line", `import home removed: "/s/two/home"`, `import home kept: "/s/two/home"`, ListHomeRemoved + " (0 lines for the home of try 1)"},
		{"another home removed", `import home removed: "/s/two/home"`, `import home removed: "/s/four/home"`, `"/s/four/home" is no listed home`},
		{"a fourth try", try2, endedTry(2) + endedTry(3) + strings.Replace(try2, `"try 2"`, `"try 4"`, 1), "try 4: more than 3 tries"},
		{"no counted try", try2, "", "try 1: no try counted"},
		{"no try at all", endedTry(1) + try2, "", "steps 1-5: no try counted"},
		{"a try left out", endedTry(1), "", "try 2: listed in the place of try 1"},
		{"a try after the counted one", try2, try2 + endedTry(3), "try 2: a try follows the one that counted"},
		{"one home for two tries", `"path":"/s/three/home"`, `"path":"/s/two/home"`, "try 2: its home is not apart from that of try 1"},
		{"the root as home", `"path":"/s/one/home"`, `"path":"/"`, "steps 1-5: its path is malformed"},
		{"no path written", `["/s/one/home/sessions.db","/s/one/home/blobs/ab"]`, "[]", "steps 1-5: no path written"},
		// The set E and the session lists.
		{"too few to import", `,{"conversation":"conv-c","updatedAt":"2026-05-03T10:00:00Z","session":"ses_2"}]`, `]`, ListToImport + " (2 different ones of 2"},
		{"no list to import", `to import: [`, `to import: null [`, ListToImport + " (malformed)"},
		{"a planned conversation skipped", `{"conversation":"conv-d"`, `{"conversation":"conv-c"`, ListSkipped + ` ("conv-c"`},
		{"a skipped conversation's title", `{"conversation":"conv-d"`, `{"title":"words","conversation":"conv-d"`, ListSkipped + " (malformed)"},
		{"one conversation opened twice", `"regenerated":"conv-c"`, `"regenerated":"conv-a"`, ListOpened + " (want three different"},
		{"a first import one short", `"written":["/s/one/home/sessions.db","/s/one/home/blobs/ab"],"beforeFirst":[],"afterFirst":["ses_0",`, `"written":["/s/one/home/sessions.db","/s/one/home/blobs/ab"],"beforeFirst":[],"afterFirst":[`, "steps 1-5: the first import lists 2 sessions, want those of the 3"},
		{"another conversation in the place of one", `"written":["/s/one/home/sessions.db","/s/one/home/blobs/ab"],"beforeFirst":[],"afterFirst":["ses_0",`, `"written":["/s/one/home/sessions.db","/s/one/home/blobs/ab"],"beforeFirst":[],"afterFirst":["ses_9",`, "steps 1-5: the first import lists 3 sessions, want those of the 3"},
		{"two conversations of one session", `"session":"ses_1"`, `"session":"ses_0"`, ListToImport + " (want the id, the last change and a session of its own"},
		{"a conversation without its last change", `"updatedAt":"2026-05-02T10:00:00Z",`, "", ListToImport + " (want the id, the last change and a session of its own"},
		{"a second import that added one", `"afterSecond":["ses_0","ses_1","ses_2"]}` + steps1End, `"afterSecond":["ses_0","ses_1","ses_2","ses_3"]}` + steps1End, "steps 1-5: the session list changed"},
		{"a kill before the first conversation", `"afterFirst":["ses_0"],"afterRestart":["ses_0"]`, `"afterFirst":[],"afterRestart":[]`, "try 2: 0 sessions before the restart"},
		{"no list before the restart", `"afterFirst":["ses_0"],"afterRestart"`, `"afterRestart"`, "try 2: 0 sessions before the restart"},
		{"a kill after the last conversation", `"afterFirst":["ses_0"],"afterRestart"`, `"afterFirst":["ses_0","ses_1","ses_2"],"afterRestart"`, "try 2: 3 sessions before the restart"},
		{"an unplanned session before the restart", `"afterFirst":["ses_0"],"afterRestart"`, `"afterFirst":["ses_9"],"afterRestart"`, "try 2: 1 sessions before the restart"},
		{"a session lost over the restart", `"afterFirst":["ses_0"],"afterRestart"`, `"afterFirst":["ses_0","ses_1"],"afterRestart"`, "try 2: the session list changed over the restart"},
		{"no list after the restart", `"afterRestart":["ses_0"],`, "", "try 2: the session list changed over the restart"},
		{"a rest not imported", `"beforeSecond":["ses_0"],"afterSecond":["ses_0","ses_1","ses_2"]`, `"beforeSecond":["ses_0"],"afterSecond":["ses_0","ses_1"]`, "try 2: the second import did not add the rest"},
		{"no staging file", `"staging":["/s/three/home/chat-import-staging/k2.zip"],`, "", "try 2: want the one staging file"},
		{"a changed owner's home", "list after: 4 sessions", "list after: 5 sessions", ListOwnerAfter + " (differs from before)"},
		{"no owner's list", "evidence: " + ListOwnerAfter, "note: " + ListOwnerAfter, ListOwnerAfter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := strings.ReplaceAll(string(golden), "\r\n", "\n")
			if tc.old != "" {
				if strings.Count(record, tc.old) != 1 {
					t.Fatalf("the golden holds %q %d times", tc.old, strings.Count(record, tc.old))
				}
				record = strings.Replace(record, tc.old, tc.new, 1)
			}
			var lines []string
			for _, l := range strings.Split(record, "\n") {
				if _, ev, ok := strings.Cut(l, ": evidence: "); ok {
					lines = append(lines, test+": "+ev)
				}
			}
			got := Batches["56.10"].MissingListings(id, test, lines)
			if tc.want == "" && len(got) > 0 || tc.want != "" && !strings.Contains(strings.Join(got, "\n"), tc.want) {
				t.Errorf("the gate finds %q, want %q", got, tc.want)
			}
		})
	}
}

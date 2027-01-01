package guarded

import (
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
	for _, tc := range []struct{ name, old, new, want string }{
		{"as written", "", "", ""},
		{"a list grown by one too few", "conversations to import: 2", "conversations to import: 3", ListSessionsFirst + " (3 sessions after 1, want 3 more)"},
		{"an empty export", "conversations to import: 2", "conversations to import: 0", ListToImport + " (none)"},
		{"a second import that added one", `after the second import: ["ses_0","ses_1","ses_2"]`, `after the second import: ["ses_0","ses_1","ses_2","ses_3"]`, ListSessionsSecond + " (differs from before)"},
		{"a session lost between the imports", `before the second import: ["ses_0",`, `before the second import: [`, ListSessionsAgain + " (differs from after the first import)"},
		{"a path beside the home", "/s/home/blobs/ab", "/s/home2/ab", `"/s/home2/ab" is outside the scratch home`},
		{"a path that climbs out", "/s/home/blobs/ab", "/s/home/../staged/ab", "is outside the scratch home"},
		{"no path written", `["/s/home/sessions.db","/s/home/blobs/ab"]`, "[]", ListWritten + " (none)"},
		{"no list of paths", `["/s/home/sessions.db","/s/home/blobs/ab"]`, "null", ListWritten + " (malformed)"},
		{"the root as home", `"/s/home"`, `"/"`, ListScratchHome + " (malformed)"},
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

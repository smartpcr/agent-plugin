package guarded

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// VendorChatExportInput names the ZIP the tester exported from their own account on
// the vendor's chat website (harness:DSH-M5 e2e-scenarios.md "Phase 13"). It is
// private: no run copies it, its titles or its text into a record.
const VendorChatExportInput = "DSH_VENDOR_CHAT_EXPORT"

// The listings of batch 56.10, as its scenario logs them. A session list and the
// written paths are JSON arrays of strings, the scratch home a JSON string and the
// count a number; the owner's own sessions are only counted and digested.
const (
	ListScratchHome    = "scratch home"
	ListToImport       = "conversations to import"
	ListSessionsBefore = "session list before the first import"
	ListSessionsFirst  = "session list after the first import"
	ListSessionsAgain  = "session list before the second import"
	ListSessionsSecond = "session list after the second import"
	ListWritten        = "paths written by the imports"
	ListOwnerBefore    = "owner session list before"
	ListOwnerAfter     = "owner session list after"
)

// batch5610 is harness:DSH-M5 Stage 9.6's batch: a real export of the vendor's chat
// website imported twice into a scratch home, one conversation continued on the
// signed-in Claude Code route (D-M5-3).
var batch5610 = Batch{
	Step: "56.10", Story: closure.M5Story, Stage: "DH-S-56",
	IDs:           []string{"DH-E-XINSPECT-4"},
	Lanes:         []Lane{WSL},
	Environment:   "scratch home, pinned Chrome and the signed-in Claude Code route",
	SecretScan:    true,
	OwnPreflights: true,
	Provided: map[string]ProvidedService{
		"vendor-chat-export": {Input: VendorChatExportInput, IDs: []string{"DH-E-XINSPECT-4"}},
	},
	Listings: map[string][]string{
		"DH-E-XINSPECT-4": {
			ListScratchHome, ListToImport, ListSessionsBefore, ListSessionsFirst, ListSessionsAgain,
			ListSessionsSecond, ListWritten, ListOwnerBefore, ListOwnerAfter, ListVersions,
		},
	},
}

// importFaults names what the listings of a run that imports an export twice, one
// test's in logged, show to be wrong: a first import that did not add exactly the
// export's conversations to the list, a list the second import changed, a path
// written outside the scratch home, or a changed session list of the owner's home.
// A listing that is absent is the caller's to name.
func importFaults(want []string, logged map[string][]string, of string) []string {
	if !slices.Contains(want, ListWritten) {
		return nil
	}
	var faults []string
	read := func(l string, into any) bool {
		v := logged[l]
		if len(v) == 0 {
			return false
		}
		if len(v) > 1 {
			faults = append(faults, l+of+" (listed twice)")
			return false
		}
		if err := json.Unmarshal([]byte(v[0]), into); err != nil || v[0] == "null" {
			faults = append(faults, l+of+" (malformed)")
			return false
		}
		return true
	}
	var home string
	var count int
	var before, first, again, second, written []string
	okHome, okCount := read(ListScratchHome, &home), read(ListToImport, &count)
	okBefore, okFirst := read(ListSessionsBefore, &before), read(ListSessionsFirst, &first)
	okAgain, okSecond := read(ListSessionsAgain, &again), read(ListSessionsSecond, &second)
	okWritten := read(ListWritten, &written)

	if okCount && count < 1 {
		faults = append(faults, ListToImport+of+" (none)")
	}
	if okCount && okBefore && okFirst {
		added := slices.DeleteFunc(slices.Clone(first), func(id string) bool { return slices.Contains(before, id) })
		slices.Sort(added)
		if len(first)-len(before) != count || len(slices.Compact(added)) != count {
			faults = append(faults, fmt.Sprintf("%s%s (%d sessions after %d, want %d more)", ListSessionsFirst, of, len(first), len(before), count))
		}
	}
	if okFirst && okAgain && !sameSet(first, again) {
		faults = append(faults, ListSessionsAgain+of+" (differs from after the first import)")
	}
	if okAgain && okSecond && !sameSet(again, second) {
		faults = append(faults, ListSessionsSecond+of+" (differs from before)")
	}
	if okHome && okWritten {
		if !path.IsAbs(home) && !strings.Contains(home, ":/") || path.Clean(home) == "/" {
			faults = append(faults, ListScratchHome+of+" (malformed)")
		} else if len(written) == 0 {
			faults = append(faults, ListWritten+of+" (none)")
		}
		for _, p := range written {
			if !strings.HasPrefix(path.Clean(p), path.Clean(home)+"/") {
				faults = append(faults, fmt.Sprintf("%s%s (%q is outside the scratch home)", ListWritten, of, p))
			}
		}
	}
	if b, a := logged[ListOwnerBefore], logged[ListOwnerAfter]; len(b) > 0 && len(a) > 0 && !slices.Equal(b, a) {
		faults = append(faults, ListOwnerAfter+of+" (differs from before)")
	}
	return faults
}

// sameSet reports whether a and b hold the same strings, in any order.
func sameSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

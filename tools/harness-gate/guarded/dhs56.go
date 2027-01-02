package guarded

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/smartpcr/agent-plugin/tools/harness-gate/closure"
)

// VendorChatExportInput names the ZIP the tester exported from their own account on
// the vendor's chat website (harness:DSH-M5 e2e-scenarios.md "Phase 13"). It is
// private: no run copies it, its titles or its text into a record.
const VendorChatExportInput = "DSH_VENDOR_CHAT_EXPORT"

// The listings of batch 56.10, as its scenario logs them (P-284 (6)). E, the
// conversations the dry run plans to import, names the session of each (importPlanned);
// the three that were opened are ids and a skipped one is its id and reason
// (importSkip). Each import home has an entry
// (importHome) and, once it is gone, a line with its path. The owner's own sessions are
// only counted and digested.
const (
	ListToImport    = "conversations to import"
	ListSkipped     = "conversations skipped"
	ListOmitted     = "conversations left out by the limit"
	ListOpened      = "conversations opened"
	ListImportHome  = "import home"
	ListHomeRemoved = "import home removed"
	ListOwnerBefore = "owner session list before"
	ListOwnerAfter  = "owner session list after"
)

// What an import home served and how it ended. At most maxImportTries homes are tried
// for the kill of the host, "try 1" first, and only the last of them counts.
const (
	importSteps    = "steps 1-5"
	importCounted  = "counted"
	importNoKill   = "ended before the kill"
	maxImportTries = 3
)

// importPlanned is a conversation of E and the session that must store it, whose id
// comes from the conversation's id and when it last changed.
type importPlanned struct {
	Conversation string    `json:"conversation"`
	UpdatedAt    time.Time `json:"updatedAt"`
	Session      string    `json:"session"`
}

// importSkip is a conversation an import left out.
type importSkip struct {
	Conversation string `json:"conversation"`
	Reason       string `json:"reason"`
}

// importHome is the entry of one import home: the files written in it, the staging file
// found between the kill and the restart, and its session list around each import and
// after the restart. The list after a killed import is taken before the restart.
type importHome struct {
	Path         string   `json:"path"`
	Serves       string   `json:"serves"`
	Outcome      string   `json:"outcome"`
	Written      []string `json:"written"`
	Staging      []string `json:"staging"`
	BeforeFirst  []string `json:"beforeFirst"`
	AfterFirst   []string `json:"afterFirst"`
	AfterRestart []string `json:"afterRestart"`
	BeforeSecond []string `json:"beforeSecond"`
	AfterSecond  []string `json:"afterSecond"`
}

// batch5610 is harness:DSH-M5 Stage 9.6's batch: a real export of the vendor's chat
// website imported twice into a scratch home, by the web form and by the command, one
// conversation continued on the signed-in Claude Code route (D-M5-3), and a form import
// whose host is killed in a home of its own.
var batch5610 = Batch{
	Step: "56.10", Story: closure.M5Story, Stage: "DH-S-56",
	IDs:           []string{"DH-E-XINSPECT-4"},
	Lanes:         []Lane{WSL},
	Environment:   "scratch homes, pinned Chrome and the signed-in Claude Code route",
	SecretScan:    true,
	OwnPreflights: true,
	Provided: map[string]ProvidedService{
		"vendor-chat-export": {Input: VendorChatExportInput, IDs: []string{"DH-E-XINSPECT-4"}},
	},
	Listings: map[string][]string{
		"DH-E-XINSPECT-4": {
			ListToImport, ListSkipped, ListOmitted, ListOpened, ListImportHome, ListHomeRemoved,
			ListOwnerBefore, ListOwnerAfter, ListVersions,
		},
	},
}

// importFaults names what the listings of a run that imports an export twice, one
// test's in logged, show to be wrong (P-284 (6), (7)): an E of fewer than three
// conversations or an opened one outside it; a home whose lists are not what its imports
// owe; a path written outside the home of its own step or try; a home that is not
// listed as removed; tries that are too many, out of order or without a counted one; or
// a changed session list of the owner's home. A listing that is absent is the caller's
// to name.
func importFaults(want []string, logged map[string][]string, of string) []string {
	if !slices.Contains(want, ListImportHome) {
		return nil
	}
	var faults []string
	fault := func(l, format string, args ...any) {
		faults = append(faults, l+of+" ("+fmt.Sprintf(format, args...)+")")
	}
	// A field the record does not know could hold a title, so it is refused.
	read := func(l, v string, into any) bool {
		d := json.NewDecoder(strings.NewReader(v))
		d.DisallowUnknownFields()
		if err := d.Decode(into); err != nil || v == "null" || d.More() {
			fault(l, "malformed")
			return false
		}
		return true
	}
	once := func(l string, into any) bool {
		v := logged[l]
		if len(v) > 1 {
			fault(l, "listed twice")
		}
		return len(v) == 1 && read(l, v[0], into)
	}

	var planned []importPlanned
	okE := once(ListToImport, &planned)
	var e, sessions []string
	for _, p := range planned {
		e, sessions = append(e, p.Conversation), append(sessions, p.Session)
	}
	if okE && (len(e) < 3 || distinct(e) != len(e)) {
		fault(ListToImport, "%d different ones of %d, want at least 3 and no double", distinct(e), len(e))
	}
	if okE && (distinct(sessions) != len(e) || slices.ContainsFunc(planned, func(p importPlanned) bool {
		return p.Conversation == "" || p.Session == "" || p.UpdatedAt.IsZero()
	})) {
		fault(ListToImport, "want the id, the last change and a session of its own for each")
	}
	var skipped []importSkip
	if once(ListSkipped, &skipped) {
		for _, k := range skipped {
			if k.Conversation == "" || k.Reason == "" || slices.Contains(e, k.Conversation) {
				fault(ListSkipped, "%q for the reason %q", k.Conversation, k.Reason)
			}
		}
	}
	var omitted int
	if once(ListOmitted, &omitted) && omitted < 0 {
		fault(ListOmitted, "%d", omitted)
	}
	var opened struct{ Image, Search, Regenerated string }
	if once(ListOpened, &opened) && okE {
		three := []string{opened.Image, opened.Search, opened.Regenerated}
		if distinct(three) != 3 || slices.ContainsFunc(three, func(id string) bool { return !slices.Contains(e, id) }) {
			fault(ListOpened, "want three different conversations to import")
		}
	}

	var homes []importHome
	okHomes := len(logged[ListImportHome]) > 0
	for _, v := range logged[ListImportHome] {
		var h importHome
		if okHomes = read(ListImportHome, v, &h) && okHomes; okHomes {
			homes = append(homes, h)
		}
	}
	if okHomes && okE {
		faults = append(faults, homeFaults(homes, sessions, of)...)
	}
	if okHomes && len(logged[ListHomeRemoved]) > 0 {
		gone := map[string]int{}
		for _, v := range logged[ListHomeRemoved] {
			var home string
			if read(ListHomeRemoved, v, &home) {
				gone[home]++
			}
		}
		for _, h := range homes {
			if gone[h.Path] != 1 {
				fault(ListHomeRemoved, "%d lines for the home of %s", gone[h.Path], h.Serves)
			}
			delete(gone, h.Path)
		}
		for _, home := range slices.Sorted(maps.Keys(gone)) {
			fault(ListHomeRemoved, "%q is no listed home", home)
		}
	}
	if b, a := logged[ListOwnerBefore], logged[ListOwnerAfter]; len(b) > 0 && len(a) > 0 && !slices.Equal(b, a) {
		fault(ListOwnerAfter, "differs from before")
	}
	return faults
}

// homeFaults judges the entries of the import homes of a run that had to store the
// sessions all, one for each conversation of E. The home of steps 1 to 5 is listed
// first, then the tries in order. Every complete import lists exactly all.
func homeFaults(homes []importHome, all []string, of string) []string {
	var faults []string
	fault := func(h importHome, format string, args ...any) {
		faults = append(faults, ListImportHome+of+" ("+h.Serves+": "+fmt.Sprintf(format, args...)+")")
	}
	for i, h := range homes {
		serves := importSteps
		if i > 0 {
			serves = fmt.Sprintf("try %d", i)
		}
		if h.Serves != serves {
			fault(h, "listed in the place of %s", serves)
			continue
		}
		if i > maxImportTries {
			fault(h, "more than %d tries", maxImportTries)
		}
		if !path.IsAbs(h.Path) && !strings.Contains(h.Path, ":/") || path.Clean(h.Path) != h.Path || h.Path == "/" {
			fault(h, "its path is malformed")
			continue
		}
		for _, o := range homes[:i] {
			if o.Path == h.Path || within(h.Path, o.Path) || within(o.Path, h.Path) {
				fault(h, "its home is not apart from that of %s", o.Serves)
			}
		}
		if len(h.Written) == 0 {
			fault(h, "no path written")
		}
		for _, p := range slices.Concat(h.Written, h.Staging) {
			if within(p, h.Path) {
				continue
			}
			if at := slices.IndexFunc(homes, func(o importHome) bool { return within(p, o.Path) }); at >= 0 {
				fault(h, "%q is in the home of %s", p, homes[at].Serves)
			} else {
				fault(h, "%q is in no listed home", p)
			}
		}
		if h.BeforeFirst == nil || len(h.BeforeFirst) != 0 {
			fault(h, "its home did not begin with an empty session list")
		}
		switch {
		case i == 0:
			if h.Outcome != importCounted {
				fault(h, "the outcome %q", h.Outcome)
			}
			if !sameSet(all, h.AfterFirst) {
				fault(h, "the first import lists %d sessions, want those of the %d conversations to import", len(h.AfterFirst), len(all))
			}
			if !sameSet(all, h.BeforeSecond) || !sameSet(all, h.AfterSecond) {
				fault(h, "the session list changed after the first import")
			}
			if len(h.Staging)+len(h.AfterRestart) != 0 {
				fault(h, "a staging file or a restart, which belong to a try")
			}
		case h.Outcome == importNoKill:
			if !sameSet(all, h.AfterFirst) || len(h.AfterRestart)+len(h.BeforeSecond)+len(h.AfterSecond) != 0 {
				fault(h, "an import that ended lists all sessions and has no restart")
			}
			if i == len(homes)-1 {
				fault(h, "no try counted")
			}
		case h.Outcome == importCounted:
			if i != len(homes)-1 {
				fault(h, "a try follows the one that counted")
			}
			if len(h.Staging) != 1 || !within(h.Staging[0], h.Path+"/chat-import-staging") || !slices.Contains(h.Written, h.Staging[0]) {
				fault(h, "want the one staging file of the killed import, among the written paths")
			}
			left := h.AfterFirst
			if len(left) == 0 || len(left) >= len(all) || distinct(left) != len(left) || slices.ContainsFunc(left, func(id string) bool { return !slices.Contains(all, id) }) {
				fault(h, "%d sessions before the restart, want some of the %d and not all", len(left), len(all))
			}
			if !sameSet(left, h.AfterRestart) {
				fault(h, "the session list changed over the restart")
			}
			if !sameSet(left, h.BeforeSecond) || !sameSet(all, h.AfterSecond) {
				fault(h, "the second import did not add the rest")
			}
		default:
			fault(h, "the outcome %q", h.Outcome)
		}
	}
	if len(homes) == 1 {
		fault(homes[0], "no try counted")
	}
	return faults
}

// within reports whether p, however it is written, lies under the directory dir.
func within(p, dir string) bool { return strings.HasPrefix(path.Clean(p), dir+"/") }

func distinct(v []string) int { return len(slices.Compact(slices.Sorted(slices.Values(v)))) }

// sameSet reports whether a and b hold the same strings, in any order.
func sameSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

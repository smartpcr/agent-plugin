//go:build scenario

package scenarios

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

func TestUichat2Misses(t *testing.T) {
	pass := func() (uichat2Report, uichat2Report) {
		return uichat2Report{
			FirstShown: []int{1, 1}, QueueTabs: [][]uichat2Row{{{"m3", "steering"}, {"m2", "queued"}}, {{"m3", "steering"}, {"m2", "queued"}}},
			EditShown: true, EditSteered: true, QueuedAfterStop: 1,
			Chosen: "r/b", ChosenCommand: "r/b", PickerTabs: []string{"r/b", "r/b"},
			QueuedText: "later", DraftText: "typed",
		}, uichat2Report{
			RestartQueued: []string{"later"}, RestartDraft: "typed",
		}
	}
	if b, a := pass(); len(uichat2Misses(b, a)) != 0 {
		t.Fatalf("a passing report misses %q", uichat2Misses(b, a))
	}
	for name, breakIt := range map[string]func(b, a *uichat2Report){
		"shown twice in one tab": func(b, _ *uichat2Report) { b.FirstShown = []int{1, 2} },
		"tabs disagree":          func(b, _ *uichat2Report) { b.QueueTabs[1] = []uichat2Row{{"m2", "queued"}, {"m3", "steering"}} },
		"no steering row": func(b, _ *uichat2Report) {
			b.QueueTabs = [][]uichat2Row{{{"m3", "queued"}, {"m2", "queued"}}, {{"m3", "queued"}, {"m2", "queued"}}}
		},
		"unknown mode": func(b, _ *uichat2Report) {
			b.QueueTabs = [][]uichat2Row{{{"m3", "next"}, {"m2", "queued"}}, {{"m3", "next"}, {"m2", "queued"}}}
		},
		"a CSP violation":      func(_, a *uichat2Report) { a.Violations = []string{"img-src https://x"} },
		"one tab only":         func(b, _ *uichat2Report) { b.QueueTabs = b.QueueTabs[:1] },
		"edit not steered":     func(b, _ *uichat2Report) { b.EditSteered = false },
		"queue lost on Stop":   func(b, _ *uichat2Report) { b.QueuedAfterStop = 0 },
		"a tab shows another":  func(b, _ *uichat2Report) { b.PickerTabs[1] = "r/a" },
		"/model chose another": func(b, _ *uichat2Report) { b.ChosenCommand = "r/a" },
		"firefox crashed":      func(b, _ *uichat2Report) { b.Crashes = []string{"firefox"} },
		"queued row lost":      func(_, a *uichat2Report) { a.RestartQueued = nil },
		"draft changed":        func(_, a *uichat2Report) { a.RestartDraft = "typ" },
		"nothing queued":       func(b, a *uichat2Report) { b.QueuedText, a.RestartQueued = "", []string{""} },
	} {
		b, a := pass()
		breakIt(&b, &a)
		if len(uichat2Misses(b, a)) == 0 {
			t.Errorf("%s: no miss", name)
		}
	}
}

func TestUichat2LogMisses(t *testing.T) {
	ev := func(typ, data string) protocol.Event { return protocol.Event{Type: typ, Data: json.RawMessage(data)} }
	msg := func(id string) protocol.Event {
		return ev("user/message", `{"message":{"id":"`+id+`","role":"user","blocks":[{"kind":"text","text":{"text":"hi"}}],"source":{"kind":"user","producers":["owner"],"data":{"client":"web"}}}}`)
	}
	stop := ev("turn/end", `{"turn":1,"reason":{"kind":"aborted","cause":"user"}}`)
	header := func(route string) protocol.Event { return ev("request/header", `{"route":"`+route+`"}`) }
	for _, c := range []struct {
		name string
		evs  []protocol.Event
		miss int
	}{
		{"all held", []protocol.Event{header("r/a"), msg("m1"), stop, msg("resend"), header("r/b")}, 0},
		{"admitted twice", []protocol.Event{msg("resend"), stop, msg("resend"), header("r/b")}, 1},
		{"never admitted", []protocol.Event{msg("m1"), stop, header("r/b")}, 1},
		{"ended by the parent", []protocol.Event{msg("resend"), ev("turn/end", `{"reason":{"kind":"aborted","cause":"parent"}}`), header("r/b")}, 1},
		{"completed, not stopped", []protocol.Event{msg("resend"), ev("turn/end", `{"reason":{"kind":"completed"}}`), header("r/b")}, 1},
		{"last header the old route", []protocol.Event{msg("resend"), stop, header("r/b"), header("r/a")}, 1},
		{"no header", []protocol.Event{msg("resend"), stop}, 1},
	} {
		if got := uichat2LogMisses(t, c.evs, "resend", "r/b"); len(got) != c.miss {
			t.Errorf("%s: misses %q, want %d", c.name, got, c.miss)
		}
	}
	if got := uichat2LogMisses(t, []protocol.Event{msg(""), stop, header("")}, "", ""); len(got) != 2 {
		t.Errorf("an empty report: misses %q, want the resend and the route", got)
	}
}

func TestSentAttachments(t *testing.T) {
	for text, want := range map[string][]string{
		"see [attachment 1: a.png] and [attachment 2: b.txt]\n": {"a.png", "b.txt"},
		"no attachments\n": nil,
		"[attachment 2: b.txt] [attachment 1: a.png]": nil,
		"[attachment 1: a.png] [attachment 3: c.png]": nil,
	} {
		if got := sentAttachments(text); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

func TestUichat3Misses(t *testing.T) {
	refused := map[string]string{"oversized.bin": "attachment/too-large", "corrupt.png": "attachment/invalid-image", "folder": "@"}
	chip := func(name string) uichat3Chip { return uichat3Chip{name, true, true, true} }

	pass := func() (uichat3Report, uichat3Report, []string) {
		kept := []string{"small.png", "notes.txt"}
		return uichat3Report{
			Refusals: map[string]string{"oversized.bin": "attachment/too-large: over 512 MiB", "corrupt.png": "attachment/invalid-image", "folder": "folders are not attached; mention @folder"},
			Retried:  true, SendBlockedUpload: true, SendBlockedFail: true,
			Remaining: kept, ReloadChips: kept,
		}, uichat3Report{
			RestartChips: kept, BubbleChips: kept,
		}, kept
	}
	b, a, sent := pass()
	b.Added = append(b.Added, chip("small.png"), chip("notes.txt"), chip("pasted.png"))
	if got := uichat3Misses(b, a, refused, sent); len(got) != 0 {
		t.Fatalf("a passing report misses %q", got)
	}
	for name, breakIt := range map[string]func(b, a *uichat3Report, sent *[]string){
		"chip off the caret":       func(b, _ *uichat3Report, _ *[]string) { b.Added[1].AtCaret = false },
		"too few chips":            func(b, _ *uichat3Report, _ *[]string) { b.Added = b.Added[:2] },
		"refusal without a reason": func(b, _ *uichat3Report, _ *[]string) { b.Refusals["corrupt.png"] = "failed" },
		"folder accepted":          func(b, _ *uichat3Report, _ *[]string) { delete(b.Refusals, "folder") },
		"retry failed":             func(b, _ *uichat3Report, _ *[]string) { b.Retried = false },
		"send while failed":        func(b, _ *uichat3Report, _ *[]string) { b.SendBlockedFail = false },
		"reload reordered":         func(b, _ *uichat3Report, _ *[]string) { b.ReloadChips = []string{"notes.txt", "small.png"} },
		"restart lost one":         func(_, a *uichat3Report, _ *[]string) { a.RestartChips = []string{"small.png"} },
		"removed chip sent":        func(_, _ *uichat3Report, s *[]string) { *s = []string{"small.png", "removed.png", "notes.txt"} },
		"sent out of order":        func(_, _ *uichat3Report, s *[]string) { *s = []string{"notes.txt", "small.png"} },
		"bubble differs":           func(_, a *uichat3Report, _ *[]string) { a.BubbleChips = []string{"small.png"} },
		"a CSP violation":          func(b, _ *uichat3Report, _ *[]string) { b.Violations = []string{"connect-src ws://x"} },
		"nothing kept": func(b, a *uichat3Report, s *[]string) {
			b.Remaining, b.ReloadChips, a.RestartChips, a.BubbleChips, *s = nil, nil, nil, nil, nil
		},
	} {
		b, a, sent := pass()
		b.Added = append(b.Added, chip("small.png"), chip("notes.txt"), chip("pasted.png"))
		breakIt(&b, &a, &sent)
		if len(uichat3Misses(b, a, refused, sent)) == 0 {
			t.Errorf("%s: no miss", name)
		}
	}
}

func TestUichat4Misses(t *testing.T) {
	key := "ghp_" + strings.Repeat("a1", 18)
	dir := t.TempDir()
	page := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	pass := func() uichat4Report {
		pages := map[string]string{}
		for _, name := range uichat4Pages {
			pages[name] = page(name+".html", "<p>ghp_••••</p>")
		}
		return uichat4Report{Session: "s", Warned: true, Pages: pages, Revealed: key}
	}
	if got := uichat4Misses(pass(), key); len(got) != 0 {
		t.Fatalf("a passing report misses %q", got)
	}
	for name, breakIt := range map[string]func(r *uichat4Report){
		"no warning":           func(r *uichat4Report) { r.Warned = false },
		"key in the rail":      func(r *uichat4Report) { r.Pages["rail"] = page("rail-key.html", "<li>"+key+"</li>") },
		"key after the reload": func(r *uichat4Report) { r.Pages["reloaded"] = page("reloaded-key.html", key) },
		"list not saved":       func(r *uichat4Report) { delete(r.Pages, "list") },
		"empty page":           func(r *uichat4Report) { r.Pages["transcript"] = page("empty.html", "") },
		"reveal showed less":   func(r *uichat4Report) { r.Revealed = key[:10] },
		"a CSP violation":      func(r *uichat4Report) { r.Violations = []string{"script-src inline"} },
	} {
		r := pass()
		breakIt(&r)
		if len(uichat4Misses(r, key)) == 0 {
			t.Errorf("%s: no miss", name)
		}
	}
}

// Step 2's host order is a state the inbox fold held: rows both tabs agree on
// still miss when the host never held them that way.
func TestUichat2OrderMisses(t *testing.T) {
	send := func(list, id string) map[string]any {
		return map[string]any{"list": list, "position": 0, "inserted": []map[string]any{{"id": id, "source": "user"}}}
	}
	appendAt := func(list, id string, at int) map[string]any {
		return map[string]any{"list": list, "position": at, "inserted": []map[string]any{{"id": id, "source": "user"}}}
	}
	claim := map[string]any{"list": "next-turn", "position": 0, "removed": 1, "outcome": map[string]any{"kind": "claimed", "turn": 1}}
	evs := jobs2Log(t,
		"agent/inbox/spliced", send("next-turn", "m1"), "agent/inbox/spliced", claim,
		"agent/inbox/spliced", send("next-turn", "m2"), "agent/inbox/spliced", appendAt("next-turn", "m4", 1),
		"agent/inbox/spliced", send("next-step", "m3"),
	)
	states := inboxStates(t, evs)
	for _, c := range []struct {
		name string
		rows []uichat2Row
		miss bool
	}{
		{"the host's rows", []uichat2Row{{"m3", "steering"}, {"m2", "queued"}, {"m4", "queued"}}, false},
		{"an earlier state", []uichat2Row{{"m2", "queued"}, {"m4", "queued"}}, false},
		{"queued rows swapped", []uichat2Row{{"m3", "steering"}, {"m4", "queued"}, {"m2", "queued"}}, true},
		{"modes swapped", []uichat2Row{{"m2", "steering"}, {"m3", "queued"}, {"m4", "queued"}}, true},
		{"a claimed row", []uichat2Row{{"m1", "queued"}, {"m3", "steering"}}, true},
		{"unknown mode", []uichat2Row{{"m3", "next"}, {"m2", "queued"}, {"m4", "queued"}}, true},
		{"no rows", nil, true},
	} {
		if got := uichat2OrderMisses(c.rows, states); (len(got) > 0) != c.miss {
			t.Errorf("%s: misses %q, want a miss %v", c.name, got, c.miss)
		}
	}
}

func TestUichat3StoreMisses(t *testing.T) {
	const (
		keptA, keptB = "image:aa11", "file:bb22"
		gone1, gone2 = "image:cc33", "file:dd44"
		refused      = "ee55"
	)
	pass := func() (map[string]int64, []string, []string, string) {
		stored := map[string]int64{keptA: 10, keptB: 20, gone1: 30, gone2: 40}
		return stored, []string{keptA, keptB}, []string{keptA, keptB}, `{"images":["aa11"],"text":"[x](dsh-attachment:file:bb22)"}`
	}
	stored, kept, draft, log := pass()
	if got := uichat3StoreMisses(stored, []string{refused}, kept, []string{gone1, gone2}, draft, log); len(got) != 0 {
		t.Fatalf("a passing store misses %q", got)
	}
	for name, breakIt := range map[string]func(stored map[string]int64, removed, draft *[]string, log *string){
		"refusal left an object":  func(s map[string]int64, _, _ *[]string, _ *string) { s["image:"+refused] = 5 },
		"oversized bytes staged":  func(s map[string]int64, _, _ *[]string, _ *string) { s["tmp:ff66"] = uichat3Limit },
		"small refusal staged":    func(s map[string]int64, _, _ *[]string, _ *string) { s["tmp:"+refused] = 20 },
		"other bytes staged":      func(s map[string]int64, _, _ *[]string, _ *string) { s["tmp:ff66"] = 7 },
		"removed still in draft":  func(_ map[string]int64, _, d *[]string, _ *string) { *d = append(*d, gone1) },
		"removed cited by log":    func(_ map[string]int64, _, _ *[]string, l *string) { *l += `"cc33"` },
		"removed never stored":    func(s map[string]int64, _, _ *[]string, _ *string) { delete(s, gone2) },
		"one removal reported":    func(_ map[string]int64, r, _ *[]string, _ *string) { *r = (*r)[:1] },
		"kept dropped from draft": func(_ map[string]int64, _, d *[]string, _ *string) { *d = (*d)[:1] },
		"draft reordered":         func(_ map[string]int64, _, d *[]string, _ *string) { *d = []string{keptB, keptA} },
		"kept not cited":          func(_ map[string]int64, _, _ *[]string, l *string) { *l = strings.ReplaceAll(*l, "bb22", "") },
		"kept not stored":         func(s map[string]int64, _, _ *[]string, _ *string) { delete(s, keptA) },
	} {
		stored, kept, draft, log := pass()
		removed := []string{gone1, gone2}
		breakIt(stored, &removed, &draft, &log)
		if len(uichat3StoreMisses(stored, []string{refused}, kept, removed, draft, log)) == 0 {
			t.Errorf("%s: no miss", name)
		}
	}
}

// storedBlobs reads objects by their place in the store, staged files apart,
// and ignores the names directory.
func TestStoredBlobs(t *testing.T) {
	home := t.TempDir()
	for rel, size := range map[string]int{"blobs/v1/image/ab/abcd": 3, "blobs/tmp/stage-1": 2, "blobs/v1/names/x.png": 1, "blobs/v1/image/zz/abcd": 1} {
		path := filepath.Join(home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := storedBlobs(t, home)
	staged := sha256.Sum256(make([]byte, 2))
	if len(got) != 2 || got["image:abcd"] != 3 || got["tmp:"+hex.EncodeToString(staged[:])] != 2 {
		t.Errorf("stored %v, want image:abcd (3) and the staged file by its bytes' digest (2)", got)
	}
	if got := storedBlobs(t, t.TempDir()); len(got) != 0 {
		t.Errorf("an empty home stores %v", got)
	}
}

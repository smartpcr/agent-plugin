//go:build scenario

package scenarios

import (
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
			FirstShown: []int{1, 1}, QueueTabs: [][]string{{"steering", "queued"}, {"steering", "queued"}},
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
		"tabs disagree":          func(b, _ *uichat2Report) { b.QueueTabs[1] = []string{"queued", "steering"} },
		"no steering row":        func(b, _ *uichat2Report) { b.QueueTabs = [][]string{{"queued", "queued"}, {"queued", "queued"}} },
		"one tab only":           func(b, _ *uichat2Report) { b.QueueTabs = b.QueueTabs[:1] },
		"edit not steered":       func(b, _ *uichat2Report) { b.EditSteered = false },
		"queue lost on Stop":     func(b, _ *uichat2Report) { b.QueuedAfterStop = 0 },
		"a tab shows another":    func(b, _ *uichat2Report) { b.PickerTabs[1] = "r/a" },
		"/model chose another":   func(b, _ *uichat2Report) { b.ChosenCommand = "r/a" },
		"firefox crashed":        func(b, _ *uichat2Report) { b.Crashes = []string{"firefox"} },
		"queued row lost":        func(_, a *uichat2Report) { a.RestartQueued = nil },
		"draft changed":          func(_, a *uichat2Report) { a.RestartDraft = "typ" },
		"nothing queued":         func(b, a *uichat2Report) { b.QueuedText, a.RestartQueued = "", []string{""} },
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
		return ev("user/message", `{"message":{"id":"`+id+`","role":"user","blocks":[{"kind":"text","text":{"text":"hi"}}]}}`)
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
	} {
		r := pass()
		breakIt(&r)
		if len(uichat4Misses(r, key)) == 0 {
			t.Errorf("%s: no miss", name)
		}
	}
}
